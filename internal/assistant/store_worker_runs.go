package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// CompleteSilentRun finalizes a silent/headless worker run in assistant_runs without appending a Chat message.
func (s *Store) CompleteSilentRun(run *AssistantRun, targetStatus, resultSummary, resultJSON string) (bool, error) {
	if s == nil || s.db == nil || run == nil || strings.TrimSpace(run.ID) == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var curStatus string
	if err := s.db.QueryRow(`SELECT status FROM assistant_runs WHERE id = ?`, run.ID).Scan(&curStatus); err == nil {
		if curStatus == RunStatusCompleted && targetStatus == RunStatusCompleted {
			return true, nil
		}
	}
	run.Status = cmp.Or(strings.TrimSpace(targetStatus), RunStatusCompleted)
	run.Visibility = WorkerVisibilitySilent
	run.ResultSummary = strings.TrimSpace(resultSummary)
	run.ResultJSON = cmp.Or(strings.TrimSpace(resultJSON), "{}")
	if targetStatus == RunStatusPausedLimit {
		run.PausedLimitRound = run.Round
	}
	return false, updateRunStateExec(s.db, *run, registry.NowISO())
}

// SetRunEscalatedTopic links a worker run to the Chat topic created via Escalate to Chat.
func (s *Store) SetRunEscalatedTopic(runID, topicID string) error {
	cleanRun := strings.TrimSpace(runID)
	cleanTop := strings.TrimSpace(topicID)
	if s == nil || s.db == nil || cleanRun == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_runs SET escalated_topic_id = ?, updated_at = ? WHERE id = ?`,
		cleanTop, registry.NowISO(), cleanRun,
	)
	return err
}

// GetRunByInboxEventID returns the run record and ordered run steps associated with inboxEventID, if any.
func (s *Store) GetRunByInboxEventID(inboxEventID int64) (*AssistantRun, []RunStep, error) {
	if s == nil || s.db == nil || inboxEventID <= 0 {
		return nil, nil, nil
	}
	s.mu.Lock()
	run, err := scanAssistantRun(s.db.QueryRow(
		`SELECT `+runSelectCols+` FROM assistant_runs WHERE inbox_event_id = ?`, inboxEventID,
	))
	s.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	steps, sErr := s.ListRunSteps(run.ID)
	if sErr != nil {
		return &run, nil, sErr
	}
	return &run, steps, nil
}

// ListRunsByInboxEventIDs loads AssistantRun records keyed by inbox_event_id.
func (s *Store) ListRunsByInboxEventIDs(ids []int64) (map[int64]AssistantRun, error) {
	out := make(map[int64]AssistantRun)
	if s == nil || s.db == nil || len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT `+runSelectCols+` FROM assistant_runs WHERE inbox_event_id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		r, sErr := scanAssistantRun(rows)
		if sErr != nil {
			return nil, sErr
		}
		out[r.InboxEventID] = r
	}
	return out, rows.Err()
}

// TopicSteerCommit represents one queued chat inbox event being drained into an active run.
type TopicSteerCommit struct {
	InboxEventID int64
	Seq          int
	CallID       string
	PayloadJSON  string
}

// CommitTopicSteerInbox atomically marks queued inbox events done and records user_steer run steps.
func (s *Store) CommitTopicSteerInbox(runID string, round int, commits []TopicSteerCommit, note string) ([]int64, error) {
	if len(commits) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := registry.NowISO()
	cleanRunID := strings.TrimSpace(runID)
	claimed := make([]int64, 0, len(commits))
	for _, c := range commits {
		res, execErr := tx.Exec(
			`UPDATE assistant_inbox SET status = 'done', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
			note, now, c.InboxEventID,
		)
		if execErr != nil {
			return nil, execErr
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			continue
		}
		claimed = append(claimed, c.InboxEventID)
		if cleanRunID != "" {
			if _, stepErr := tx.Exec(
				`INSERT OR IGNORE INTO assistant_run_steps(
					run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, idempotency_key, created_at
				) VALUES (?, ?, ?, ?, ?, '', 'safe', ?, ?, ?)`,
				cleanRunID, round, c.Seq, RunStepUserSteer, c.CallID, cmp.Or(c.PayloadJSON, "{}"), c.CallID, now,
			); stepErr != nil {
				return nil, stepErr
			}
		}
	}
	if len(claimed) > 0 && cleanRunID != "" {
		if _, updErr := tx.Exec(
			`UPDATE assistant_runs SET round = MAX(round, ?), updated_at = ? WHERE id = ?`,
			round, now, cleanRunID,
		); updErr != nil {
			return nil, updErr
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}
