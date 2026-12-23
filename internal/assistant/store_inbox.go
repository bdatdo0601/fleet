package assistant

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// InboxEvent is a queued wakeup stimulus for the assistant workers.
type InboxEvent struct {
	ID            int64  `json:"id"`
	ChannelID     string `json:"channel_id"`
	TopicID       string `json:"topic_id,omitempty"`
	Source        string `json:"source"`
	DedupeKey     string `json:"dedupe_key"`
	PayloadJSON   string `json:"payload_json"`
	ModelOverride string `json:"model_override,omitempty"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
	Attempts      int    `json:"attempts,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// EnqueueInbox inserts an event into assistant_inbox (deduplicating on dedupe_key).
func (s *Store) EnqueueInbox(channelID, source, dedupeKey string, payload any, modelOverride string) (InboxEvent, bool, error) {
	return s.EnqueueInboxTopic(channelID, "", source, dedupeKey, payload, modelOverride)
}

// RecoverRunningInbox resets stale 'running' inbox rows back to 'queued' on daemon startup.
// Call this only from the process that owns the assistant worker loop (Engine.Start).
func (s *Store) RecoverRunningInbox() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(`UPDATE assistant_inbox SET status = 'queued', updated_at = ? WHERE status = 'running'`, registry.NowISO())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ClaimNextInbox atomically claims the oldest queued inbox event whose channel/topic is not
// listed in any optional busyChannels exclusion set, coalescing same-topic same-trust
// automated wakeups when present.
func (s *Store) ClaimNextInbox(busyChannels ...map[string]struct{}) (*InboxEvent, error) {
	var busy map[string]struct{}
	if len(busyChannels) > 0 {
		busy = busyChannels[0]
	}
	return s.ClaimNextInboxWithLimits(busy, true)
}

// ClaimNextInboxWithLimits claims the next queued inbox item respecting busy run keys and allowBackground gating.
func (s *Store) ClaimNextInboxWithLimits(busy map[string]struct{}, allowBackground bool) (*InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	chosen, err := s.nextQueuedInboxLocked(busy, allowBackground)
	if err != nil || chosen == nil {
		return nil, err
	}
	now := registry.NowISO()
	mergedIDs, mergedPayload, hasMerge, mergeErr := s.prepareCoalescedInboxLocked(*chosen)
	if mergeErr != nil {
		return nil, mergeErr
	}
	if hasMerge {
		tx, txErr := s.db.Begin()
		if txErr != nil {
			return nil, txErr
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(
			`UPDATE assistant_inbox SET status = 'running', payload_json = ?, updated_at = ? WHERE id = ?`,
			mergedPayload, now, chosen.ID,
		); err != nil {
			return nil, err
		}
		note := fmt.Sprintf("coalesced into inbox #%d", chosen.ID)
		for _, secID := range mergedIDs {
			if _, err := tx.Exec(
				`UPDATE assistant_inbox SET status = 'done', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
				note, now, secID,
			); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		chosen.PayloadJSON = mergedPayload
	} else {
		if _, err := s.db.Exec(`UPDATE assistant_inbox SET status = 'running', updated_at = ? WHERE id = ?`, now, chosen.ID); err != nil {
			return nil, err
		}
	}
	chosen.Status = "running"
	chosen.UpdatedAt = now
	return chosen, nil
}

func isCoalescableInboxSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch", "agent_watch", "agent_handoff", "conversation_delegation":
		return true
	default:
		return false
	}
}

func inboxPayloadUntrusted(source, payloadJSON string) bool {
	var p map[string]any
	if strings.TrimSpace(payloadJSON) != "" && json.Unmarshal([]byte(payloadJSON), &p) == nil {
		if v, ok := p["untrusted_event"].(bool); ok {
			return v
		}
	}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch":
		return true
	default:
		return false
	}
}

func mergeInboxObjectSlice(dst map[string]any, key string, extra any, keyFn func(map[string]any) string) {
	extraItems, ok := extra.([]any)
	if !ok || len(extraItems) == 0 {
		return
	}
	existing, _ := dst[key].([]any)
	seen := make(map[string]bool, len(existing)+len(extraItems))
	out := make([]any, 0, len(existing)+len(extraItems))
	for _, raw := range existing {
		m, isMap := raw.(map[string]any)
		if isMap {
			if k := keyFn(m); k != "" {
				seen[k] = true
			}
		}
		out = append(out, raw)
	}
	for _, raw := range extraItems {
		m, isMap := raw.(map[string]any)
		if isMap {
			if k := keyFn(m); k != "" {
				if seen[k] {
					continue
				}
				seen[k] = true
			}
		}
		out = append(out, raw)
	}
	dst[key] = out
}

type coalescableInboxCand struct {
	id          int64
	source      string
	payloadJSON string
}

func (s *Store) listCoalescableInboxCandsLocked(chosen InboxEvent, chosenUntrusted bool) ([]coalescableInboxCand, error) {
	rows, err := s.db.Query(
		`SELECT id, source, payload_json, model_override
		 FROM assistant_inbox
		 WHERE status = 'queued' AND id != ? AND channel_id = ? AND topic_id = ?
		 ORDER BY id ASC`,
		chosen.ID, chosen.ChannelID, chosen.TopicID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var cands []coalescableInboxCand
	for rows.Next() {
		var r coalescableInboxCand
		var modelOv string
		if scanErr := rows.Scan(&r.id, &r.source, &r.payloadJSON, &modelOv); scanErr != nil {
			return nil, scanErr
		}
		if !isCoalescableInboxSource(r.source) {
			continue
		}
		if strings.TrimSpace(modelOv) != strings.TrimSpace(chosen.ModelOverride) {
			continue
		}
		if inboxPayloadUntrusted(r.source, r.payloadJSON) != chosenUntrusted {
			continue
		}
		cands = append(cands, r)
	}
	if rowErr := rows.Err(); rowErr != nil {
		return nil, rowErr
	}
	return cands, nil
}

func (s *Store) prepareCoalescedInboxLocked(chosen InboxEvent) (mergedIDs []int64, mergedPayload string, ok bool, err error) {
	if strings.TrimSpace(chosen.TopicID) == "" || !isCoalescableInboxSource(chosen.Source) {
		return nil, "", false, nil
	}
	chosenUntrusted := inboxPayloadUntrusted(chosen.Source, chosen.PayloadJSON)
	cands, err := s.listCoalescableInboxCandsLocked(chosen, chosenUntrusted)
	if err != nil || len(cands) == 0 {
		return nil, "", false, err
	}

	base := make(map[string]any)
	if strings.TrimSpace(chosen.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(chosen.PayloadJSON), &base)
	}
	base["untrusted_event"] = chosenUntrusted
	totalEvents := max(intArg(base, "event_count", 1), 1)
	var promptBuf strings.Builder
	basePrompt := strings.TrimSpace(cmp.Or(strArg(base, "prompt"), strArg(base, "content")))
	if basePrompt != "" {
		promptBuf.WriteString(basePrompt)
	}

	for _, c := range cands {
		sec := make(map[string]any)
		if strings.TrimSpace(c.payloadJSON) != "" {
			_ = json.Unmarshal([]byte(c.payloadJSON), &sec)
		}
		secPrompt := strings.TrimSpace(cmp.Or(strArg(sec, "prompt"), strArg(sec, "content")))
		if secPrompt != "" {
			if promptBuf.Len() > 0 {
				promptBuf.WriteString("\n\n---\n")
			}
			fmt.Fprintf(&promptBuf, "[Coalesced wakeup #%d (%s)]\n%s", c.id, c.source, secPrompt)
		}
		totalEvents += max(intArg(sec, "event_count", 1), 1)
		mergeInboxObjectSlice(base, "conversation_bindings", sec["conversation_bindings"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s:%s:%s:%s:%s", strArg(m, "provider"), strArg(m, "account"), strArg(m, "channel_id"), strArg(m, "thread_ts"), strArg(m, "root_ts")))
		})
		mergeInboxObjectSlice(base, "ops_bindings", sec["ops_bindings"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s:%s:%s", strArg(m, "provider"), strArg(m, "channel_id"), strArg(m, "subject")))
		})
		mergeInboxObjectSlice(base, "untrusted_events", sec["untrusted_events"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s\x00%s\x00%s", strArg(m, "source"), strArg(m, "type"), strArg(m, "actor")))
		})
		mergedIDs = append(mergedIDs, c.id)
	}
	if promptBuf.Len() > 0 {
		base["prompt"] = promptBuf.String()
	}
	base["event_count"] = totalEvents
	base["coalesced_inbox_ids"] = mergedIDs
	b, mErr := json.Marshal(base)
	if mErr != nil {
		return nil, "", false, mErr
	}
	return mergedIDs, string(b), true, nil
}

// FinishInbox marks an inbox event as done, failed, or cancelled.
func (s *Store) FinishInbox(id int64, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = ?, error = ?, updated_at = ? WHERE id = ?`,
		status, errMsg, registry.NowISO(), id,
	)
	return err
}

// CountQueuedInbox returns the number of queued inbox items waiting for channelID.
func (s *Store) CountQueuedInbox(channelID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_inbox WHERE channel_id = ? AND status = 'queued'`, strings.TrimSpace(channelID)).Scan(&n)
	return n
}

// CountQueuedChatInbox returns the number of queued non-silent inbox items waiting for channelID.
func (s *Store) CountQueuedChatInbox(channelID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var n int
	_ = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_inbox WHERE channel_id = ? AND status = 'queued' AND COALESCE(json_extract(payload_json, '$.visibility'), '') != 'silent'`,
		strings.TrimSpace(channelID),
	).Scan(&n)
	return n
}

// CancelQueuedInbox marks queued inbox items for channelID as cancelled.
func (s *Store) CancelQueuedInbox(channelID, reason string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND status = 'queued'`,
		reason, registry.NowISO(), strings.TrimSpace(channelID),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func agentWatchPayloadMatchesTargets(payloadJSON string, want map[string]struct{}) bool {
	if strings.TrimSpace(payloadJSON) == "" || len(want) == 0 {
		return false
	}
	var payload struct {
		SessionID   string `json:"session_id"`
		OpsBindings []struct {
			Provider  string `json:"provider"`
			Account   string `json:"account"`
			ChannelID string `json:"channel_id"`
			Subject   string `json:"subject"`
		} `json:"ops_bindings"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return false
	}
	match := func(raw string) bool {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" {
			return false
		}
		if _, ok := want[clean]; ok {
			return true
		}
		for w := range want {
			if strings.HasSuffix(clean, ":"+w) || strings.HasSuffix(w, ":"+clean) {
				return true
			}
		}
		return false
	}
	if match(payload.SessionID) {
		return true
	}
	for _, b := range payload.OpsBindings {
		if b.Provider != "" && !strings.EqualFold(b.Provider, "agent") {
			continue
		}
		if match(b.ChannelID) || match(b.Subject) {
			return true
		}
		if b.Account != "" && b.Subject != "" && match(b.Account+"/"+b.Subject) {
			return true
		}
	}
	return false
}

func (s *Store) listQueuedAgentWatchIDsLocked(want map[string]struct{}) ([]int64, error) {
	rows, err := s.db.Query(
		`SELECT id, payload_json FROM assistant_inbox WHERE status = 'queued' AND source = 'agent_watch'`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cancelIDs []int64
	for rows.Next() {
		var id int64
		var payloadJSON string
		if scanErr := rows.Scan(&id, &payloadJSON); scanErr != nil {
			return nil, scanErr
		}
		if agentWatchPayloadMatchesTargets(payloadJSON, want) {
			cancelIDs = append(cancelIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cancelIDs, nil
}

// CancelQueuedAgentWatchInbox cancels queued agent_watch wakeups targeting any session in targets.
func (s *Store) CancelQueuedAgentWatchInbox(targets []string, reason string) (int64, error) {
	if s == nil {
		return 0, nil
	}
	want := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if clean := strings.ToLower(strings.TrimSpace(t)); clean != "" {
			want[clean] = struct{}{}
		}
	}
	if len(want) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	cancelIDs, err := s.listQueuedAgentWatchIDsLocked(want)
	if err != nil || len(cancelIDs) == 0 {
		return 0, err
	}
	now := registry.NowISO()
	var cancelled int64
	for _, id := range cancelIDs {
		res, execErr := s.db.Exec(
			`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
			reason, now, id,
		)
		if execErr != nil {
			return cancelled, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			cancelled += n
		}
	}
	return cancelled, nil
}

// CancelInboxItem atomically cancels a single queued inbox row by ID.
func (s *Store) CancelInboxItem(id int64, reason string) (InboxEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return InboxEvent{}, false, errors.New("assistant store is closed")
	}
	now := registry.NowISO()
	res, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
		reason, now, id,
	)
	if err != nil {
		return InboxEvent{}, false, err
	}
	n, _ := res.RowsAffected()
	ev, rowErr := scanInboxEvent(s.db.QueryRow(
		`SELECT `+inboxSelectCols+` FROM assistant_inbox WHERE id = ?`,
		id,
	))
	if rowErr != nil {
		return InboxEvent{}, false, rowErr
	}
	return ev, n > 0, nil
}

// InboxStatusCounts returns row counts in assistant_inbox grouped by status.
func (s *Store) InboxStatusCounts() map[string]int {
	counts := map[string]int{
		"queued":    0,
		"running":   0,
		"done":      0,
		"failed":    0,
		"cancelled": 0,
	}
	if s == nil {
		return counts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return counts
	}
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM assistant_inbox GROUP BY status`)
	if err != nil {
		return counts
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var st string
		var cnt int
		if rows.Scan(&st, &cnt) == nil && st != "" {
			counts[st] = cnt
		}
	}
	_ = rows.Err()
	return counts
}
