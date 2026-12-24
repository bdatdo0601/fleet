package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func applyBriefingWorkerAndActionPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if patch.WorkerStatus != "" {
		cur.WorkerStatus = strings.ToLower(strings.TrimSpace(patch.WorkerStatus))
		cur.WorkerUpdatedAt = registry.NowISO()
	}
	if patch.WorkerStep != "" || patch.WorkerStatus == WorkerStatusIdle {
		cur.WorkerStep = truncateText(strings.TrimSpace(patch.WorkerStep), 140)
	}
	if patch.WorkerRunID != "" || patch.WorkerStatus == WorkerStatusIdle {
		cur.WorkerRunID = strings.TrimSpace(patch.WorkerRunID)
	}
	if len(patch.ActionsTaken) > 0 {
		cur.ActionsTaken = mergeActionsTaken(cur.ActionsTaken, patch.ActionsTaken)
	}
	if patch.ReplaceSuggestedActions {
		cur.SuggestedActions = append([]BriefingSuggestedAction(nil), patch.SuggestedActions...)
	} else if len(patch.SuggestedActions) > 0 {
		cur.SuggestedActions = append([]BriefingSuggestedAction(nil), patch.SuggestedActions...)
	}
}

func mergeActionsTaken(existing, added []BriefingActionTaken) []BriefingActionTaken {
	out := make([]BriefingActionTaken, 0, len(existing)+len(added))
	seen := make(map[string]bool, len(existing)+len(added))
	addOne := func(a BriefingActionTaken) {
		key := a.ActionID + "|" + a.ToolID + "|" + a.ExecutedAt + "|" + a.Label
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, a)
	}
	for _, a := range existing {
		addOne(a)
	}
	for _, a := range added {
		addOne(a)
	}
	if len(out) > 12 {
		out = out[len(out)-12:]
	}
	return out
}

// MarkDigestsEnriching transitions sealed Digests into pre-surface enriching state with worker overlay metadata.
func (s *Store) MarkDigestsEnriching(ids []string, runID, step string) error {
	if s == nil || s.db == nil || len(ids) == 0 {
		return nil
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := s.db.Exec(
			`UPDATE assistant_digests
			 SET packet_state = ?, triage_outcome = ?, worker_status = ?, worker_run_id = ?, worker_step = ?, updated_at = ?
			 WHERE id = ?`,
			PacketStateEnriching, TriageOutcomeEnriching, WorkerStatusQueued,
			strings.TrimSpace(runID), truncateText(strings.TrimSpace(step), 140), nowISO, cleanID,
		); err != nil {
			return err
		}
	}
	return nil
}

// SetDigestWorkerOverlay updates worker progress text on an enriching Digest packet.
func (s *Store) SetDigestWorkerOverlay(id, status, step, runID string) error {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_digests SET worker_status = ?, worker_step = ?, worker_run_id = ?, updated_at = ? WHERE id = ?`,
		cmp.Or(strings.TrimSpace(status), WorkerStatusRunning),
		truncateText(strings.TrimSpace(step), 140),
		strings.TrimSpace(runID),
		registry.NowISO(),
		cleanID,
	)
	return err
}

// SetBriefingWorkerOverlay sets orthogonal worker progress state without altering Briefing domain state.
func (s *Store) SetBriefingWorkerOverlay(id, status, step, runID string) error {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET worker_status = ?, worker_step = ?, worker_run_id = ?, worker_updated_at = ?
		 WHERE id = ?`,
		cmp.Or(strings.TrimSpace(status), WorkerStatusIdle),
		truncateText(strings.TrimSpace(step), 140),
		strings.TrimSpace(runID),
		nowISO,
		cleanID,
	)
	return err
}

// ClearBriefingWorkerOverlay resets worker_status back to idle on a Briefing card.
func (s *Store) ClearBriefingWorkerOverlay(id string) error {
	return s.SetBriefingWorkerOverlay(id, WorkerStatusIdle, "", "")
}

// ReclaimStuckEnrichingDigests returns Digests stuck in enriching longer than maxAge back to collecting.
func (s *Store) ReclaimStuckEnrichingDigests(now time.Time, maxAge time.Duration) (int, error) {
	return s.reclaimStuckDigests(now, maxAge, PacketStateEnriching, "updated_at", true)
}

// ListEnrichingDigests returns currently enriching Digest packets for the Briefing drawer live strip.
func (s *Store) ListEnrichingDigests(limit int) ([]DigestPacket, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryDigestPacketsPageLocked(` WHERE packet_state = ?`, []any{PacketStateEnriching, limit}, limit)
}

// ListDeferredDigests returns deferred Digest summaries ordered by next wake time.
func (s *Store) ListDeferredDigests(limit int) ([]DeferredDigestSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, category, title, defer_wait_for, defer_until, defer_count, triage_reason, updated_at
		 FROM assistant_digests
		 WHERE packet_state = ?
		 ORDER BY defer_until ASC, updated_at DESC LIMIT ?`,
		PacketStateDeferred, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]DeferredDigestSummary, 0)
	for rows.Next() {
		var d DeferredDigestSummary
		if err := rows.Scan(&d.ID, &d.Category, &d.Title, &d.WaitFor, &d.DeferUntil, &d.DeferCount, &d.Reason, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListRecentAutoHandledDigests returns recent digest_only, rule-applied, and auto-resolved Digests.
func (s *Store) ListRecentAutoHandledDigests(limit int) ([]AutoHandledSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT d.id, d.category, d.title, d.triage_outcome, d.triage_actor, d.triage_reason,
		        COALESCE((SELECT bd.briefing_id FROM assistant_briefing_digests bd WHERE bd.digest_id = d.id ORDER BY bd.linked_at DESC LIMIT 1), ''),
		        d.updated_at
		 FROM assistant_digests d
		 WHERE d.packet_state = ?
		   AND (d.triage_outcome IN (?, ?) OR d.triage_rule_id != '' OR d.triage_actor LIKE 'rule:%')
		 ORDER BY d.updated_at DESC, d.id DESC LIMIT ?`,
		PacketStateTriaged, TriageOutcomeDigestOnly, TriageOutcomeResolvedBriefing, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]AutoHandledSummary, 0)
	for rows.Next() {
		var a AutoHandledSummary
		a.TargetType = "digest"
		if err := rows.Scan(&a.ID, &a.Category, &a.Title, &a.Outcome, &a.Actor, &a.Reason, &a.BriefingID, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func prefixSQLCols(colsCSV, alias string) string {
	parts := strings.Split(colsCSV, ",")
	for i, p := range parts {
		parts[i] = alias + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

// FindLiveBriefingByDigestID returns the newest live BriefingItem already linked to digestID.
func (s *Store) FindLiveBriefingByDigestID(digestID string) (*BriefingItem, error) {
	cleanDigest := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanDigest == "" {
		return nil, nil
	}
	s.mu.Lock()
	it, err := scanBriefingItem(s.db.QueryRow(
		`SELECT `+prefixSQLCols(briefingItemSelectCols, "b")+`
		 FROM assistant_briefing_items b
		 JOIN assistant_briefing_digests bd ON bd.briefing_id = b.id
		 WHERE bd.digest_id = ?
		   AND b.state IN ('active', 'needs_input', 'watching', 'snoozed')
		 ORDER BY bd.linked_at DESC, b.updated_at DESC, b.id DESC LIMIT 1`,
		cleanDigest,
	))
	s.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// IsDigestLinkedToBriefing reports whether digestID already has a link row for briefingID.
func (s *Store) IsDigestLinkedToBriefing(digestID, briefingID string) bool {
	cleanDigest := strings.TrimSpace(digestID)
	cleanBrief := strings.TrimSpace(briefingID)
	if s == nil || s.db == nil || cleanDigest == "" || cleanBrief == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var exists int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_briefing_digests WHERE digest_id = ? AND briefing_id = ? LIMIT 1`,
		cleanDigest, cleanBrief,
	).Scan(&exists)
	return err == nil && exists == 1
}
