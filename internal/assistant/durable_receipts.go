package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	// OutcomeNotExecuted indicates a committed intent has not yet crossed into side-effect execution.
	OutcomeNotExecuted = "not_executed"
	// OutcomeUnknown indicates an unsafe tool crossed launch boundary without authoritative settlement.
	OutcomeUnknown = "unknown"
	// OutcomeReturned indicates an authoritative execution outcome has been recorded.
	OutcomeReturned = "returned"

	// CleanupUnconfirmed indicates physical resource cleanup (PGID / ephemeral dir) has not been verified yet.
	CleanupUnconfirmed = "unconfirmed"
	// CleanupConfirmed indicates physical resources are verified cleaned.
	CleanupConfirmed = "confirmed"
	// CleanupFailed indicates automated cleanup reconciliation hit an error and needs attention.
	CleanupFailed = "failed"
)

// CleanupRef identifies physical resources owned by a step for crash-safe reconciliation.
type CleanupRef struct {
	PGID         int    `json:"pgid,omitempty"`
	EphemeralDir string `json:"ephemeral_dir,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	ExternalKey  string `json:"external_key,omitempty"`
}

// PendingCleanupStep represents a step whose physical cleanup is still unconfirmed.
type PendingCleanupStep struct {
	ID            int64      `json:"id"`
	RunID         string     `json:"run_id"`
	InboxEventID  int64      `json:"inbox_event_id,omitempty"`
	Round         int        `json:"round"`
	CallID        string     `json:"call_id"`
	ToolName      string     `json:"tool_name"`
	Outcome       string     `json:"outcome"`
	CleanupStatus string     `json:"cleanup_status"`
	Ref           CleanupRef `json:"ref"`
}

func outcomeRank(s string) int {
	switch s {
	case OutcomeNotExecuted:
		return 1
	case OutcomeUnknown:
		return 2
	case OutcomeReturned:
		return 3
	default:
		return 0
	}
}

func marshalCleanupRef(ref CleanupRef) string {
	b, err := json.Marshal(ref)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// MarkStepInFlight atomically marks an unsafe tool intent as outcome=unknown, cleanup_status=unconfirmed, evidence_pinned=1.
func (s *Store) MarkStepInFlight(runID string, round int, callID string, ref CleanupRef) error {
	if s == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_run_steps
		 SET outcome = CASE WHEN outcome IN ('', 'not_executed') THEN 'unknown' ELSE outcome END,
		     cleanup_status = CASE WHEN cleanup_status = 'confirmed' THEN 'unconfirmed' ELSE cleanup_status END,
		     cleanup_ref_json = CASE WHEN ? != '{}' THEN ? ELSE cleanup_ref_json END,
		     evidence_pinned = 1
		 WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
		marshalCleanupRef(ref), marshalCleanupRef(ref), runID, round, RunStepToolIntent, callID,
	)
	return err
}

// MarkStepReturned monotonically advances a step's outcome to returned and optionally confirms cleanup.
func (s *Store) MarkStepReturned(runID string, round int, callID string, confirmCleanup bool) error {
	if s == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	if confirmCleanup {
		_, err := s.db.Exec(
			`UPDATE assistant_run_steps
			 SET outcome = 'returned', cleanup_status = 'confirmed', evidence_pinned = 0
			 WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
			runID, round, RunStepToolIntent, callID,
		)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_run_steps
		 SET outcome = 'returned'
		 WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
		runID, round, RunStepToolIntent, callID,
	)
	return err
}

// MarkStepCleanup updates cleanup_status monotonically and releases evidence_pinned once outcome & cleanup settle.
func (s *Store) MarkStepCleanup(runID string, round int, callID, cleanupStatus, notBeforeISO string) error {
	if s == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return nil
	}
	st := strings.ToLower(strings.TrimSpace(cleanupStatus))
	if st != CleanupUnconfirmed && st != CleanupConfirmed && st != CleanupFailed {
		return fmt.Errorf("invalid cleanup status %q", cleanupStatus)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_run_steps
		 SET cleanup_status = ?,
		     cleanup_not_before = ?,
		     evidence_pinned = CASE WHEN ? = 'confirmed' AND outcome != 'unknown' THEN 0 ELSE 1 END
		 WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
		st, strings.TrimSpace(notBeforeISO), st, runID, round, RunStepToolIntent, callID,
	)
	return err
}

// ObserveStepOutcome appends an immutable outcome_observed receipt and monotonically resolves outcome=unknown -> returned.
func (s *Store) ObserveStepOutcome(runID string, round int, callID, source, summary string) error {
	if s == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return nil
	}
	payload, _ := json.Marshal(map[string]string{
		"source":  cmp.Or(strings.TrimSpace(source), "external"),
		"summary": truncateText(strings.TrimSpace(summary), 500),
		"at":      registry.NowISO(),
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var curOutcome string
	if err := tx.QueryRow(
		`SELECT outcome FROM assistant_run_steps WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
		runID, round, RunStepToolIntent, callID,
	).Scan(&curOutcome); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO assistant_run_steps(run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, outcome, cleanup_status, evidence_pinned, created_at)
		 VALUES (?, ?, 0, ?, ?, '', 'unsafe', ?, 'returned', 'confirmed', 0, ?)`,
		runID, round, RunStepOutcomeObserved, callID, string(payload), registry.NowISO(),
	); err != nil {
		return err
	}
	if outcomeRank(OutcomeReturned) > outcomeRank(curOutcome) {
		if _, err := tx.Exec(
			`UPDATE assistant_run_steps
			 SET outcome = 'returned',
			     evidence_pinned = CASE WHEN cleanup_status = 'confirmed' THEN 0 ELSE evidence_pinned END
			 WHERE run_id = ? AND round = ? AND kind = ? AND call_id = ?`,
			runID, round, RunStepToolIntent, callID,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListPendingCleanupSteps returns tool_intent rows needing cleanup reconciliation at or before nowISO.
func (s *Store) ListPendingCleanupSteps(nowISO string, limit int) ([]PendingCleanupStep, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	rows, err := s.db.Query(
		`SELECT st.id, st.run_id, COALESCE(r.inbox_event_id, 0), st.round, st.call_id, st.tool_name, st.outcome, st.cleanup_status, st.cleanup_ref_json
		 FROM assistant_run_steps st
		 LEFT JOIN assistant_runs r ON r.id = st.run_id
		 WHERE st.kind = ? AND st.cleanup_status = 'unconfirmed'
		   AND (st.cleanup_not_before = '' OR st.cleanup_not_before <= ?)
		 ORDER BY st.id ASC LIMIT ?`,
		RunStepToolIntent, nowISO, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PendingCleanupStep
	for rows.Next() {
		var p PendingCleanupStep
		var rawRef string
		if err := rows.Scan(&p.ID, &p.RunID, &p.InboxEventID, &p.Round, &p.CallID, &p.ToolName, &p.Outcome, &p.CleanupStatus, &rawRef); err != nil {
			return nil, err
		}
		if strings.TrimSpace(rawRef) != "" {
			_ = json.Unmarshal([]byte(rawRef), &p.Ref)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CountFailedCleanupSteps returns how many steps failed physical cleanup reconciliation.
func (s *Store) CountFailedCleanupSteps() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var cnt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_run_steps WHERE cleanup_status = 'failed'`).Scan(&cnt)
	return cnt
}

// PinnedEphemeralDirs returns ephemeral directory paths pinned by unsettled run steps.
func (s *Store) PinnedEphemeralDirs() map[string]bool {
	out := make(map[string]bool)
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(
		`SELECT cleanup_ref_json FROM assistant_run_steps WHERE evidence_pinned = 1 OR cleanup_status != 'confirmed'`,
	)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) == nil && raw != "" {
			var ref CleanupRef
			if json.Unmarshal([]byte(raw), &ref) == nil && ref.EphemeralDir != "" {
				out[ref.EphemeralDir] = true
			}
		}
	}
	_ = rows.Err()
	return out
}

func (e *Engine) stepCleanupStartHook(tctx *toolExecContext) func(pgid int, ephemeralDir string) {
	if e == nil || e.store == nil || tctx == nil || tctx.RunID == "" || tctx.ParentCallID == "" {
		return nil
	}
	runID := tctx.RunID
	round := tctx.RunRound
	callID := tctx.ParentCallID
	return func(pgid int, ephemeralDir string) {
		if pgid <= 0 && ephemeralDir == "" {
			return
		}
		_ = e.store.MarkStepInFlight(runID, round, callID, CleanupRef{
			PGID:         pgid,
			EphemeralDir: ephemeralDir,
		})
	}
}

// ObserveStepOutcomeBySession resolves unknown fleet_spawn_agent/fleet_follow_up intents whose
// cleanup_ref_json or topic session owner matches sessionID.
func (s *Store) ObserveStepOutcomeBySession(sessionID, source, summary string) int {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" {
		return 0
	}
	type candidate struct {
		runID  string
		round  int
		callID string
	}
	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return 0
	}
	var topicID string
	_ = s.db.QueryRow(
		`SELECT owner_id FROM assistant_session_owners WHERE session_id = ? AND owner_kind = ?`,
		sid, SessionOwnerKindTopic,
	).Scan(&topicID)
	rows, err := s.db.Query(
		`SELECT st.run_id, st.round, st.call_id, st.tool_name, st.cleanup_ref_json, r.topic_id
		 FROM assistant_run_steps st
		 JOIN assistant_runs r ON r.id = st.run_id
		 WHERE st.kind = ? AND st.outcome = 'unknown'
		   AND st.tool_name IN ('fleet_spawn_agent', 'fleet_follow_up')`,
		RunStepToolIntent,
	)
	var matches []candidate
	if err == nil {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var c candidate
			var toolName, rawRef, runTopic string
			if rows.Scan(&c.runID, &c.round, &c.callID, &toolName, &rawRef, &runTopic) != nil {
				continue
			}
			var ref CleanupRef
			if strings.TrimSpace(rawRef) != "" {
				_ = json.Unmarshal([]byte(rawRef), &ref)
			}
			if ref.SessionID == sid || (topicID != "" && runTopic == topicID && toolName == "fleet_spawn_agent") {
				matches = append(matches, c)
			}
		}
		_ = rows.Err()
		_ = rows.Close()
	}
	s.mu.Unlock()
	resolved := 0
	for _, m := range matches {
		if s.ObserveStepOutcome(m.runID, m.round, m.callID, source, summary) == nil {
			resolved++
		}
	}
	return resolved
}
