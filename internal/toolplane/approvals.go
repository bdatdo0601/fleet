package toolplane

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// ApprovalHub manages tool_approvals persistence, SSE notifications, and browser/assistant waits.
type ApprovalHub struct {
	store   *Store
	baseURL string
	mu      sync.Mutex
	waiters map[string][]chan Approval
	subs    map[chan Approval]struct{}
}

// NewApprovalHub constructs an ApprovalHub backed by store.
func NewApprovalHub(store *Store, baseURL string) *ApprovalHub {
	return &ApprovalHub{
		store:   store,
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		waiters: make(map[string][]chan Approval),
		subs:    make(map[chan Approval]struct{}),
	}
}

// SetBaseURL updates the public mesh base URL used in browser approval links.
func (h *ApprovalHub) SetBaseURL(baseURL string) {
	h.mu.Lock()
	h.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	h.mu.Unlock()
}

// Subscribe returns a channel receiving approval created/decided events and an unsubscribe func.
func (h *ApprovalHub) Subscribe() (<-chan Approval, func()) {
	ch := make(chan Approval, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *ApprovalHub) broadcast(a Approval) {
	h.mu.Lock()
	subs := make([]chan Approval, 0, len(h.subs))
	for ch := range h.subs {
		subs = append(subs, ch)
	}
	waiters := h.waiters[a.ID]
	if a.Status != "pending" {
		delete(h.waiters, a.ID)
	}
	h.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- a:
		default:
		}
	}
	if a.Status != "pending" {
		for _, w := range waiters {
			select {
			case w <- a:
			default:
			}
			close(w)
		}
	}
}

func randomApprovalID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "apr_" + hex.EncodeToString(b[:])
}

// Create inserts a pending approval record and emits an SSE notification.
func (h *ApprovalHub) Create(a Approval) (Approval, error) {
	if a.ID == "" {
		a.ID = randomApprovalID()
	}
	if a.Status == "" {
		a.Status = "pending"
	}
	if a.ArgsJSON == "" {
		a.ArgsJSON = "{}"
	}
	if a.CreatedAt == "" {
		a.CreatedAt = nowISO()
	}
	h.mu.Lock()
	base := h.baseURL
	h.mu.Unlock()
	if base != "" && a.ApprovalURL == "" {
		a.ApprovalURL = base + "/#agent/tools/approvals/" + a.ID
	}
	rulesJSON, _ := json.Marshal(a.MatchedRules)
	metaJSON, _ := json.Marshal(a.Metadata)
	webOnly := 0
	if a.WebOnly {
		webOnly = 1
	}

	h.store.mu.Lock()
	_, err := h.store.db.Exec(`INSERT INTO tool_approvals(
		id, principal_kind, principal_id, device, session_id, channel_id, topic_id, run_id,
		tool_id, pack, args_json, summary, reason, matched_rules_json,
		jev_label, jev_prob, web_only, status, approval_url, metadata_json, created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, string(a.PrincipalKind), a.PrincipalID, a.Device, a.SessionID, a.ChannelID, a.TopicID, a.RunID,
		a.ToolID, a.Pack, a.ArgsJSON, a.Summary, a.Reason, string(rulesJSON),
		a.JevLabel, a.JevProb, webOnly, a.Status, a.ApprovalURL, string(metaJSON), a.CreatedAt)
	h.store.mu.Unlock()
	if err != nil {
		return Approval{}, err
	}
	h.broadcast(a)
	return a, nil
}

const approvalCols = `id, principal_kind, principal_id, device, session_id, channel_id, topic_id, run_id,
tool_id, pack, args_json, summary, reason, matched_rules_json,
jev_label, jev_prob, web_only, status, decision_note, decided_by, grant_scope, result_json, approval_url, metadata_json, created_at, decided_at`

func scanApprovalRow(scan func(...any) error) (Approval, error) {
	var a Approval
	var pk, rulesJSON, metaJSON string
	var webOnly int
	if err := scan(&a.ID, &pk, &a.PrincipalID, &a.Device, &a.SessionID, &a.ChannelID, &a.TopicID, &a.RunID,
		&a.ToolID, &a.Pack, &a.ArgsJSON, &a.Summary, &a.Reason, &rulesJSON,
		&a.JevLabel, &a.JevProb, &webOnly, &a.Status, &a.DecisionNote, &a.DecidedBy, &a.GrantScope, &a.ResultJSON, &a.ApprovalURL, &metaJSON, &a.CreatedAt, &a.DecidedAt); err != nil {
		return Approval{}, err
	}
	a.PrincipalKind = PrincipalKind(pk)
	a.WebOnly = webOnly != 0
	_ = json.Unmarshal([]byte(rulesJSON), &a.MatchedRules)
	_ = json.Unmarshal([]byte(metaJSON), &a.Metadata)
	return a, nil
}

// Get fetches one approval record by ID.
func (h *ApprovalHub) Get(id string) (Approval, bool, error) {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	row := h.store.db.QueryRow(`SELECT `+approvalCols+` FROM tool_approvals WHERE id=?`, id)
	a, err := scanApprovalRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, false, nil
	}
	if err != nil {
		return Approval{}, false, err
	}
	return a, true, nil
}

// List returns approvals filtered by optional status and channelID.
func (h *ApprovalHub) List(status, channelID string, limit int) ([]Approval, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var conds []string
	var args []any
	if s := strings.TrimSpace(status); s != "" {
		conds = append(conds, "status=?")
		args = append(args, s)
	}
	if c := strings.TrimSpace(channelID); c != "" {
		conds = append(conds, "channel_id=?")
		args = append(args, c)
	}
	q := `SELECT ` + approvalCols + ` FROM tool_approvals`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, " AND ")
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	rows, err := h.store.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, sErr := scanApprovalRow(rows.Scan)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Decide records an authenticated human decision (approved or denied) and wakes waiters.
func (h *ApprovalHub) Decide(id, status, note, decidedBy, grantScope string) (Approval, error) {
	st := strings.ToLower(strings.TrimSpace(status))
	if !slices.Contains([]string{"approved", "denied"}, st) {
		return Approval{}, newErr(400, "bad_request", "status must be approved or denied")
	}
	cur, ok, err := h.Get(id)
	if err != nil {
		return Approval{}, err
	}
	if !ok {
		return Approval{}, newErr(404, "not_found", fmt.Sprintf("approval %q not found", id))
	}
	if cur.Status != "pending" {
		return cur, newErr(409, "already_decided", fmt.Sprintf("approval %q is already %s", id, cur.Status))
	}
	decidedAt := nowISO()
	h.store.mu.Lock()
	res, err := h.store.db.Exec(`UPDATE tool_approvals SET status=?, decision_note=?, decided_by=?, grant_scope=?, decided_at=? WHERE id=? AND status='pending'`,
		st, strings.TrimSpace(note), strings.TrimSpace(decidedBy), strings.TrimSpace(grantScope), decidedAt, id)
	h.store.mu.Unlock()
	if err != nil {
		return Approval{}, err
	}
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		latest, _, _ := h.Get(id)
		return latest, newErr(409, "already_decided", fmt.Sprintf("approval %q was already decided", id))
	}
	cur.Status = st
	cur.DecisionNote = strings.TrimSpace(note)
	cur.DecidedBy = strings.TrimSpace(decidedBy)
	cur.GrantScope = strings.TrimSpace(grantScope)
	cur.DecidedAt = decidedAt
	if cur.JevLabel != "" {
		_ = h.store.RecordJevCalibration(cur.ID, cur.ToolID, cur.JevLabel, cur.JevProb, st)
	}
	h.broadcast(cur)
	return cur, nil
}

// ClaimApproved atomically transitions an approved request to executing so it cannot run twice.
func (h *ApprovalHub) ClaimApproved(id string) (bool, error) {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	res, err := h.store.db.Exec(`UPDATE tool_approvals SET status='executing' WHERE id=? AND status='approved'`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MarkFailed marks an executing approval failed so it cannot be replayed after an execution error.
func (h *ApprovalHub) MarkFailed(id, errMsg string) error {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	_, err := h.store.db.Exec(`UPDATE tool_approvals SET status='failed', result_json=? WHERE id=? AND status='executing'`, errMsg, id)
	return err
}

// MarkConsumed marks an approved request consumed after execution and stores its serialized result.
func (h *ApprovalHub) MarkConsumed(id, resultJSON string) error {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	_, err := h.store.db.Exec(`UPDATE tool_approvals SET status='consumed', result_json=? WHERE id=?`, resultJSON, id)
	return err
}

func (h *ApprovalHub) removeWaiter(id string, ch chan Approval) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.waiters[id]
	for i, w := range list {
		if w == ch {
			list = slices.Delete(list, i, i+1)
			break
		}
	}
	if len(list) == 0 {
		delete(h.waiters, id)
	} else {
		h.waiters[id] = list
	}
}

// Wait blocks until the approval leaves pending state or timeout elapses.
func (h *ApprovalHub) Wait(ctx context.Context, id string, timeout time.Duration) (Approval, bool, error) {
	ch := make(chan Approval, 1)
	h.mu.Lock()
	h.waiters[id] = append(h.waiters[id], ch)
	h.mu.Unlock()
	defer h.removeWaiter(id, ch)

	cur, ok, err := h.Get(id)
	if err != nil || !ok || cur.Status != "pending" {
		return cur, ok, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case decided, recvOK := <-ch:
		if !recvOK {
			return h.Get(id)
		}
		return decided, true, nil
	case <-timer.C:
		return cur, true, nil
	case <-ctx.Done():
		return cur, true, ctx.Err()
	}
}
