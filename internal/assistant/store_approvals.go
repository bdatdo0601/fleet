package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// Approval represents a deferred Human-in-the-Loop tool call authorization.
type Approval struct {
	ID               string              `json:"id"`
	ChannelID        string              `json:"channel_id"`
	TopicID          string              `json:"topic_id,omitempty"`
	MessageID        int64               `json:"message_id"`
	RunID            string              `json:"run_id,omitempty"`
	RunRound         int                 `json:"run_round,omitempty"`
	CallID           string              `json:"call_id,omitempty"`
	ToolName         string              `json:"tool_name"`
	ServerName       string              `json:"server_name,omitempty"`
	ArgsJSON         string              `json:"args_json"`
	Summary          string              `json:"summary"`
	RiskLevel        string              `json:"risk_level"`
	Domain           string              `json:"domain,omitempty"`
	UntrustedTurn    bool                `json:"untrusted_turn,omitempty"`
	UntrustedEvents  []UntrustedEventRef `json:"untrusted_events,omitempty"`
	HITLReason       string              `json:"hitl_reason,omitempty"`
	HITLRule         string              `json:"hitl_rule,omitempty"`
	HITLEffectClass  string              `json:"hitl_effect_class,omitempty"`
	Scorecard        *HITLScorecard      `json:"hitl_scorecard,omitempty"`
	TriggerSource    string              `json:"trigger_source,omitempty"`
	TriggerActor     string              `json:"trigger_actor,omitempty"`
	TriggerDigestID  string              `json:"trigger_digest_id,omitempty"`
	TriggerEventIDs  []int64             `json:"trigger_event_ids,omitempty"`
	AllowGrantScopes bool                `json:"allow_grant_scopes"`
	WebOnlyApproval  bool                `json:"web_only_approval,omitempty"`
	Status           string              `json:"status"`
	DecisionNote     string              `json:"decision_note,omitempty"`
	ResultJSON       string              `json:"result_json,omitempty"`
	CreatedAt        string              `json:"created_at"`
	DecidedAt        string              `json:"decided_at,omitempty"`
}

func hydrateApprovalPolicyFlags(a *Approval) {
	if a == nil {
		return
	}
	if strings.TrimSpace(a.Domain) == "" {
		a.Domain = hitlDomainForRisk(a.RiskLevel)
	}
	a.WebOnlyApproval = isWebOnlyApprovalRiskLevel(a.RiskLevel)
	a.AllowGrantScopes = !a.UntrustedTurn && a.RiskLevel != "model" && !isOnceOnlyRiskLevel(a.RiskLevel)
	a.UntrustedEvents = NormalizeUntrustedEventRefs(a.UntrustedEvents)
}

func createApprovalExec(exec sqlExecer, a Approval) (Approval, error) {
	if a.ID == "" {
		a.ID = randomHexID("apr")
	}
	a.Status = cmp.Or(a.Status, "pending")
	a.RiskLevel = cmp.Or(a.RiskLevel, "write")
	a.Domain = cmp.Or(strings.TrimSpace(a.Domain), hitlDomainForRisk(a.RiskLevel))
	a.HITLEffectClass = cmp.Or(strings.TrimSpace(a.HITLEffectClass), hitlEffectClassForRisk(a.RiskLevel, a.ToolName))
	a.CreatedAt = cmp.Or(a.CreatedAt, registry.NowISO())
	hydrateApprovalPolicyFlags(&a)
	untrustedInt := 0
	if a.UntrustedTurn {
		untrustedInt = 1
	}
	triggerIDsJSON := "[]"
	if len(a.TriggerEventIDs) > 0 {
		if b, mErr := json.Marshal(a.TriggerEventIDs); mErr == nil {
			triggerIDsJSON = string(b)
		}
	}
	_, err := exec.Exec(
		`INSERT INTO assistant_approvals(
			id, channel_id, topic_id, message_id, run_id, run_round, call_id, tool_name, server_name, args_json, summary,
			risk_level, domain, untrusted_turn, untrusted_events_json,
			hitl_reason, hitl_rule, hitl_effect_class, hitl_scorecard_json, trigger_source, trigger_actor, trigger_digest_id, trigger_event_ids_json,
			status, decision_note, result_json, created_at, decided_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, '')`,
		a.ID, a.ChannelID, strings.TrimSpace(a.TopicID), a.MessageID, strings.TrimSpace(a.RunID), a.RunRound, strings.TrimSpace(a.CallID),
		a.ToolName, a.ServerName, a.ArgsJSON, a.Summary, a.RiskLevel, a.Domain, untrustedInt, marshalUntrustedEventsJSON(a.UntrustedEvents),
		strings.TrimSpace(a.HITLReason), strings.TrimSpace(a.HITLRule), a.HITLEffectClass, marshalScorecardJSON(a.Scorecard),
		strings.TrimSpace(a.TriggerSource), strings.TrimSpace(a.TriggerActor), strings.TrimSpace(a.TriggerDigestID), triggerIDsJSON,
		a.Status, a.CreatedAt,
	)
	return a, err
}

// CreateApproval stores a new pending HITL tool approval.
func (s *Store) CreateApproval(a Approval) (Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return createApprovalExec(s.db, a)
}

const approvalSelectCols = `id, channel_id, topic_id, message_id, run_id, run_round, call_id, tool_name, server_name, args_json, summary,
	risk_level, domain, untrusted_turn, untrusted_events_json,
	hitl_reason, hitl_rule, hitl_effect_class, hitl_scorecard_json, trigger_source, trigger_actor, trigger_digest_id, trigger_event_ids_json,
	status, decision_note, result_json, created_at, decided_at`

const activePendingApprovalWhere = `status = 'pending' AND channel_id != 'events' AND (topic_id = '' OR EXISTS (SELECT 1 FROM assistant_topics t JOIN assistant_channels c ON c.id = t.channel_id AND c.context_epoch = t.context_epoch WHERE t.id = assistant_approvals.topic_id AND t.status = 'ongoing'))`

func scanApproval(scanner interface{ Scan(...any) error }) (Approval, error) {
	var a Approval
	var untrustedInt int
	var untrustedEvJSON, scorecardJSON, triggerEvIDsJSON string
	err := scanner.Scan(
		&a.ID, &a.ChannelID, &a.TopicID, &a.MessageID, &a.RunID, &a.RunRound, &a.CallID, &a.ToolName, &a.ServerName, &a.ArgsJSON, &a.Summary,
		&a.RiskLevel, &a.Domain, &untrustedInt, &untrustedEvJSON,
		&a.HITLReason, &a.HITLRule, &a.HITLEffectClass, &scorecardJSON, &a.TriggerSource, &a.TriggerActor, &a.TriggerDigestID, &triggerEvIDsJSON,
		&a.Status, &a.DecisionNote, &a.ResultJSON, &a.CreatedAt, &a.DecidedAt,
	)
	if err == nil {
		a.UntrustedTurn = untrustedInt != 0
		a.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedEvJSON)
		a.Scorecard = unmarshalScorecardJSON(scorecardJSON)
		if strings.TrimSpace(triggerEvIDsJSON) != "" && triggerEvIDsJSON != "[]" {
			_ = json.Unmarshal([]byte(triggerEvIDsJSON), &a.TriggerEventIDs)
		}
		hydrateApprovalPolicyFlags(&a)
	}
	return a, err
}

// ListApprovals returns approvals filtered by status (all if empty).
func (s *Store) ListApprovals(status string, limit int) ([]Approval, error) {
	return s.ListApprovalsFiltered(status, "", false, limit)
}

// ListApprovalsFiltered returns approvals filtered by optional status, channelID, and activeOnly (pending excluding #events and closed/stale-epoch topics).
func (s *Store) ListApprovalsFiltered(status, channelID string, activeOnly bool, limit int) ([]Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	query := `SELECT ` + approvalSelectCols + ` FROM assistant_approvals`
	var clauses []string
	var args []any
	if activeOnly && status == "pending" {
		clauses = append(clauses, activePendingApprovalWhere)
	} else if status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}
	if cleanCh := strings.TrimSpace(channelID); cleanCh != "" {
		clauses = append(clauses, "channel_id = ?")
		args = append(args, cleanCh)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListActivePendingApprovals returns pending approvals excluding #events and closed/stale-epoch topics.
func (s *Store) ListActivePendingApprovals(limit int) ([]Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE `+activePendingApprovalWhere+` ORDER BY created_at DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CancelPendingTopicApprovals cancels all pending approvals in (channelID, topicID) and returns the cancelled rows.
func (s *Store) CancelPendingTopicApprovals(channelID, topicID, note string) ([]Approval, error) {
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	if cleanCh == "" || cleanTop == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	matched, err := func() ([]Approval, error) {
		rows, qErr := s.db.Query(
			`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE channel_id = ? AND topic_id = ? AND status = 'pending'`,
			cleanCh, cleanTop,
		)
		if qErr != nil {
			return nil, qErr
		}
		defer func() { _ = rows.Close() }()
		var out []Approval
		for rows.Next() {
			a, sErr := scanApproval(rows)
			if sErr != nil {
				return nil, sErr
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, nil
	}
	now := registry.NowISO()
	cleanNote := strings.TrimSpace(note)
	if _, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decision_note = ?, decided_at = ?
		 WHERE channel_id = ? AND topic_id = ? AND status = 'pending'`,
		cleanNote, now, cleanCh, cleanTop,
	); err != nil {
		return nil, err
	}
	for i := range matched {
		matched[i].Status = "cancelled"
		matched[i].DecisionNote = cleanNote
		matched[i].DecidedAt = now
	}
	return matched, nil
}

// CancelPendingApprovalsByIDs cancels pending approvals matching ids and returns the cancelled rows.
func (s *Store) CancelPendingApprovalsByIDs(ids []string, note string) ([]Approval, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cleanIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if c := strings.TrimSpace(id); c != "" {
			cleanIDs = append(cleanIDs, c)
		}
	}
	if len(cleanIDs) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	cleanNote := strings.TrimSpace(note)
	var cancelled []Approval
	for _, id := range cleanIDs {
		res, err := s.db.Exec(
			`UPDATE assistant_approvals SET status = 'cancelled', decision_note = ?, decided_at = ?
			 WHERE id = ? AND status = 'pending'`,
			cleanNote, now, id,
		)
		if err != nil {
			return cancelled, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		a, sErr := scanApproval(s.db.QueryRow(`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, id))
		if sErr == nil {
			cancelled = append(cancelled, a)
		}
	}
	return cancelled, nil
}

// GetApproval fetches one approval by ID.
func (s *Store) GetApproval(id string) (*Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := scanApproval(s.db.QueryRow(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("approval %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// DecideApproval transitions a pending approval to approved or denied.
func (s *Store) DecideApproval(id string, approve bool, note string) (Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := "denied"
	if approve {
		status = "approved"
	}
	now := registry.NowISO()
	res, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = ?, decision_note = ?, decided_at = ?
		 WHERE id = ? AND status = 'pending'`,
		status, strings.TrimSpace(note), now, strings.TrimSpace(id),
	)
	if err != nil {
		return Approval{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Approval{}, newErr("approval not found or already decided", http.StatusConflict)
	}
	a, err := scanApproval(s.db.QueryRow(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, strings.TrimSpace(id),
	))
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

// SetApprovalResult records execution result after an approved tool runs.
func (s *Store) SetApprovalResult(id, status, resultJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = ?, result_json = ? WHERE id = ?`,
		status, resultJSON, id,
	)
	return err
}
