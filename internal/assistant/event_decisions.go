package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// Event decision stages, actor types, and trust verdicts (canonical glossary).
const (
	DecisionStageIngress   = "ingress"
	DecisionStageDigest    = "digest"
	DecisionStageTriage    = "triage"
	DecisionStageInbox     = "inbox"
	DecisionStageAssistant = "assistant"
	DecisionStageNotify    = "notify"
	DecisionStageHITL      = "hitl"
	DecisionStageUser      = "user"
	DecisionStageConsumer  = "consumer"

	ActorTypeRule   = "rule"
	ActorTypeSystem = "system"
	ActorTypeJev    = "jev"
	ActorTypeLLM    = "llm"
	ActorTypePolicy = "policy"
	ActorTypeUser   = "user"

	TrustVerdictTrusted   = "trusted"
	TrustVerdictUntrusted = "untrusted"
)

// EventDecision records one append-only provenance entry in the Event -> Digest -> Triage -> Briefing -> Delivery -> HITL lifecycle.
type EventDecision struct {
	ID           int64          `json:"id"`
	RawEventID   int64          `json:"raw_event_id,omitempty"`
	DigestID     string         `json:"digest_id,omitempty"`
	BriefingID   string         `json:"briefing_id,omitempty"`
	RuleID       string         `json:"rule_id,omitempty"`
	InboxID      int64          `json:"inbox_id,omitempty"`
	TopicID      string         `json:"topic_id,omitempty"`
	ApprovalID   string         `json:"approval_id,omitempty"`
	Stage        string         `json:"stage"`
	Outcome      string         `json:"outcome"`
	ActorType    string         `json:"actor_type"`
	ActorID      string         `json:"actor_id,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	TrustVerdict string         `json:"trust_verdict,omitempty"`
	TrustSource  string         `json:"trust_source,omitempty"`
	ChannelID    string         `json:"channel_id,omitempty"`
	MetadataJSON string         `json:"-"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	CreatedAt    string         `json:"created_at"`
}

// DigestRawEvent represents one raw event linked to a DigestPacket via assistant_digest_events.
type DigestRawEvent struct {
	Evidence           *messageEvidence         `json:"evidence,omitempty"`
	Items              []events.EventItem       `json:"items,omitempty"`
	TriageHints        *events.EventTriageHints `json:"triage_hints,omitempty"`
	DigestID           string                   `json:"digest_id"`
	RawEventID         int64                    `json:"raw_event_id"`
	EventType          string                   `json:"event_type"`
	Source             string                   `json:"source"`
	Actor              string                   `json:"actor,omitempty"`
	Title              string                   `json:"title"`
	Summary            string                   `json:"summary,omitempty"`
	URL                string                   `json:"url,omitempty"`
	Severity           string                   `json:"severity"`
	Trusted            bool                     `json:"trusted"`
	TrustSource        string                   `json:"trust_source,omitempty"`
	PayloadExcerpt     string                   `json:"payload_excerpt,omitempty"`
	CurrentRuleTrusted *bool                    `json:"current_rule_trusted,omitempty"`
	CurrentRuleSource  string                   `json:"current_rule_source,omitempty"`
	CreatedAt          string                   `json:"created_at"`
}

const eventDecisionsSchema = `
CREATE TABLE IF NOT EXISTS assistant_event_decisions (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  raw_event_id  INTEGER NOT NULL DEFAULT 0,
  digest_id     TEXT NOT NULL DEFAULT '',
  briefing_id   TEXT NOT NULL DEFAULT '',
  rule_id       TEXT NOT NULL DEFAULT '',
  inbox_id      INTEGER NOT NULL DEFAULT 0,
  topic_id      TEXT NOT NULL DEFAULT '',
  approval_id   TEXT NOT NULL DEFAULT '',
  stage         TEXT NOT NULL,
  outcome       TEXT NOT NULL,
  actor_type    TEXT NOT NULL,
  actor_id      TEXT NOT NULL DEFAULT '',
  reason        TEXT NOT NULL DEFAULT '',
  trust_verdict TEXT NOT NULL DEFAULT '',
  trust_source  TEXT NOT NULL DEFAULT '',
  channel_id    TEXT NOT NULL DEFAULT '',
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_event_decisions_raw ON assistant_event_decisions(raw_event_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_event_decisions_digest ON assistant_event_decisions(digest_id, id ASC);
CREATE INDEX IF NOT EXISTS idx_event_decisions_approval ON assistant_event_decisions(approval_id, id ASC);
CREATE INDEX IF NOT EXISTS idx_event_decisions_created ON assistant_event_decisions(created_at);
`

func migrateEventDecisionsSchema(db *sql.DB) error {
	if _, err := db.Exec(eventDecisionsSchema); err != nil {
		return err
	}
	for _, spec := range []struct{ col, def string }{
		{"briefing_id", "TEXT NOT NULL DEFAULT ''"},
		{"rule_id", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, "assistant_event_decisions", spec.col, spec.def); err != nil {
			return err
		}
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_event_decisions_briefing ON assistant_event_decisions(briefing_id, id ASC)`)
	return err
}

const eventDecisionSelectCols = `id, raw_event_id, digest_id, briefing_id, rule_id, inbox_id, topic_id, approval_id,
	stage, outcome, actor_type, actor_id, reason, trust_verdict, trust_source, channel_id, metadata_json, created_at`

func scanEventDecision(scanner interface{ Scan(...any) error }) (EventDecision, error) {
	var d EventDecision
	if err := scanner.Scan(
		&d.ID, &d.RawEventID, &d.DigestID, &d.BriefingID, &d.RuleID, &d.InboxID, &d.TopicID, &d.ApprovalID,
		&d.Stage, &d.Outcome, &d.ActorType, &d.ActorID, &d.Reason,
		&d.TrustVerdict, &d.TrustSource, &d.ChannelID, &d.MetadataJSON, &d.CreatedAt,
	); err != nil {
		return EventDecision{}, err
	}
	if strings.TrimSpace(d.MetadataJSON) != "" && d.MetadataJSON != "{}" {
		var m map[string]any
		if json.Unmarshal([]byte(d.MetadataJSON), &m) == nil && len(m) > 0 {
			d.Metadata = m
		}
	}
	return d, nil
}

type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func recordEventDecisionExec(exec sqlExecutor, d EventDecision) (EventDecision, error) {
	d.Stage = cmp.Or(strings.ToLower(strings.TrimSpace(d.Stage)), DecisionStageIngress)
	d.Outcome = strings.ToLower(strings.TrimSpace(d.Outcome))
	d.ActorType = cmp.Or(strings.ToLower(strings.TrimSpace(d.ActorType)), ActorTypeSystem)
	d.ActorID = truncateText(strings.TrimSpace(d.ActorID), 120)
	d.Reason = truncateText(strings.TrimSpace(d.Reason), 300)
	d.DigestID = strings.TrimSpace(d.DigestID)
	d.BriefingID = strings.TrimSpace(d.BriefingID)
	d.RuleID = strings.TrimSpace(d.RuleID)
	d.TopicID = strings.TrimSpace(d.TopicID)
	d.ApprovalID = strings.TrimSpace(d.ApprovalID)
	d.TrustVerdict = strings.ToLower(strings.TrimSpace(d.TrustVerdict))
	d.TrustSource = truncateText(strings.TrimSpace(d.TrustSource), 160)
	d.ChannelID = strings.TrimSpace(d.ChannelID)
	d.CreatedAt = cmp.Or(strings.TrimSpace(d.CreatedAt), registry.NowISO())
	if d.Metadata != nil {
		if b, err := json.Marshal(d.Metadata); err == nil {
			d.MetadataJSON = string(b)
		}
	}
	if strings.TrimSpace(d.MetadataJSON) == "" {
		d.MetadataJSON = "{}"
	}
	res, err := exec.Exec(
		`INSERT INTO assistant_event_decisions(
			raw_event_id, digest_id, briefing_id, rule_id, inbox_id, topic_id, approval_id,
			stage, outcome, actor_type, actor_id, reason,
			trust_verdict, trust_source, channel_id, metadata_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.RawEventID, d.DigestID, d.BriefingID, d.RuleID, d.InboxID, d.TopicID, d.ApprovalID,
		d.Stage, d.Outcome, d.ActorType, d.ActorID, d.Reason,
		d.TrustVerdict, d.TrustSource, d.ChannelID, d.MetadataJSON, d.CreatedAt,
	)
	if err != nil {
		return EventDecision{}, err
	}
	id, _ := res.LastInsertId()
	d.ID = id
	return d, nil
}

// RecordEventDecision appends one provenance decision entry.
func (s *Store) RecordEventDecision(d EventDecision) (EventDecision, error) {
	if s == nil {
		return EventDecision{}, errors.New("assistant store unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return EventDecision{}, errors.New("assistant store is closed")
	}
	return recordEventDecisionExec(s.db, d)
}

// ListEventDecisionsByRawEvent returns chronological decisions touching rawEventID (directly or via its digest).
func (s *Store) ListEventDecisionsByRawEvent(rawEventID int64) ([]EventDecision, error) {
	if rawEventID <= 0 {
		return []EventDecision{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT `+eventDecisionSelectCols+` FROM assistant_event_decisions
		 WHERE raw_event_id = ?
		    OR (digest_id != '' AND digest_id IN (SELECT digest_id FROM assistant_digest_events WHERE raw_event_id = ?))
		 ORDER BY id ASC`,
		rawEventID, rawEventID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EventDecision{}
	for rows.Next() {
		d, sErr := scanEventDecision(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// LatestEventDecisionsByRawIDs returns the most recent decision per raw_event_id in a single batch query.
func (s *Store) LatestEventDecisionsByRawIDs(rawEventIDs []int64) (map[int64]EventDecision, error) {
	out := make(map[int64]EventDecision)
	if len(rawEventIDs) == 0 {
		return out, nil
	}
	seen := make(map[int64]bool, len(rawEventIDs))
	ids := make([]int64, 0, len(rawEventIDs))
	for _, id := range rawEventIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)*2)
	for _, id := range ids {
		args = append(args, id)
	}
	for _, id := range ids {
		args = append(args, id)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	if err := s.loadDirectDecisionsLocked(placeholders, args[:len(ids)], out); err != nil {
		return nil, err
	}
	if err := s.overlayDigestDecisionsLocked(placeholders, args[:len(ids)], out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) loadDirectDecisionsLocked(placeholders string, args []any, out map[int64]EventDecision) error {
	rows, err := s.db.Query(
		`SELECT `+eventDecisionSelectCols+` FROM assistant_event_decisions
		 WHERE raw_event_id IN (`+placeholders+`)
		 ORDER BY id ASC`,
		args...,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		d, sErr := scanEventDecision(rows)
		if sErr == nil && d.RawEventID > 0 {
			out[d.RawEventID] = d
		}
	}
	return rows.Err()
}

func (s *Store) overlayDigestDecisionsLocked(placeholders string, args []any, out map[int64]EventDecision) error {
	dRows, err := s.db.Query(
		`SELECT de.raw_event_id, d.id, d.raw_event_id, d.digest_id, d.briefing_id, d.rule_id, d.inbox_id, d.topic_id, d.approval_id,
		        d.stage, d.outcome, d.actor_type, d.actor_id, d.reason, d.trust_verdict, d.trust_source, d.channel_id, d.metadata_json, d.created_at
		 FROM assistant_digest_events de
		 JOIN assistant_event_decisions d ON d.digest_id = de.digest_id
		 WHERE de.raw_event_id IN (`+placeholders+`)
		 ORDER BY d.id ASC`,
		args...,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = dRows.Close() }()
	for dRows.Next() {
		var rawID int64
		var dec EventDecision
		if sErr := dRows.Scan(
			&rawID, &dec.ID, &dec.RawEventID, &dec.DigestID, &dec.BriefingID, &dec.RuleID, &dec.InboxID, &dec.TopicID, &dec.ApprovalID,
			&dec.Stage, &dec.Outcome, &dec.ActorType, &dec.ActorID, &dec.Reason,
			&dec.TrustVerdict, &dec.TrustSource, &dec.ChannelID, &dec.MetadataJSON, &dec.CreatedAt,
		); sErr == nil && rawID > 0 {
			if prev, ok := out[rawID]; !ok || dec.ID > prev.ID {
				if dec.RawEventID == 0 {
					dec.RawEventID = rawID
				}
				out[rawID] = dec
			}
		}
	}
	return dRows.Err()
}

func (s *Store) listEventDecisionsByField(column, idVal string) ([]EventDecision, error) {
	cleanID := strings.TrimSpace(idVal)
	if cleanID == "" {
		return []EventDecision{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT `+eventDecisionSelectCols+` FROM assistant_event_decisions WHERE `+column+` = ? ORDER BY id ASC`,
		cleanID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EventDecision{}
	for rows.Next() {
		d, sErr := scanEventDecision(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListEventDecisionsByDigest returns chronological decisions for digestID.
func (s *Store) ListEventDecisionsByDigest(digestID string) ([]EventDecision, error) {
	return s.listEventDecisionsByField("digest_id", digestID)
}

// ListEventDecisionsByApproval returns chronological decisions associated with approvalID.
func (s *Store) ListEventDecisionsByApproval(approvalID string) ([]EventDecision, error) {
	return s.listEventDecisionsByField("approval_id", approvalID)
}

// ListRecentEventDecisions returns newest decisions optionally filtered by stage, outcome, or substring search.
func (s *Store) ListRecentEventDecisions(stage, outcome, search string, limit int) ([]EventDecision, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	clauses := []string{"1=1"}
	var args []any
	if cs := strings.TrimSpace(stage); cs != "" && cs != "all" {
		clauses = append(clauses, "stage = ?")
		args = append(args, cs)
	}
	if co := strings.TrimSpace(outcome); co != "" && co != "all" {
		clauses = append(clauses, "outcome = ?")
		args = append(args, co)
	}
	if q := strings.ToLower(strings.TrimSpace(search)); q != "" {
		like := "%" + q + "%"
		clauses = append(clauses, "(LOWER(digest_id) LIKE ? OR LOWER(briefing_id) LIKE ? OR LOWER(rule_id) LIKE ? OR LOWER(reason) LIKE ? OR LOWER(actor_id) LIKE ?)")
		args = append(args, like, like, like, like, like)
	}
	args = append(args, limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT `+eventDecisionSelectCols+` FROM assistant_event_decisions WHERE `+strings.Join(clauses, " AND ")+` ORDER BY id DESC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]EventDecision, 0)
	for rows.Next() {
		d, sErr := scanEventDecision(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListDigestRawEvents returns all raw events linked to digestID in chronological order.
func (s *Store) ListDigestRawEvents(digestID string) ([]DigestRawEvent, error) {
	cleanID := strings.TrimSpace(digestID)
	if cleanID == "" {
		return []DigestRawEvent{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT digest_id, raw_event_id, event_type, source, actor, title, summary, url, severity, trusted, trust_source, created_at, evidence_json, payload_excerpt, items_json, triage_hints_json
		 FROM assistant_digest_events WHERE digest_id = ? ORDER BY raw_event_id ASC`,
		cleanID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DigestRawEvent{}
	for rows.Next() {
		var evidenceJSON, itemsJSON, hintsJSON string
		var r DigestRawEvent
		var trustedInt int
		if sErr := rows.Scan(
			&r.DigestID, &r.RawEventID, &r.EventType, &r.Source, &r.Actor,
			&r.Title, &r.Summary, &r.URL, &r.Severity, &trustedInt, &r.TrustSource, &r.CreatedAt, &evidenceJSON, &r.PayloadExcerpt, &itemsJSON, &hintsJSON,
		); sErr != nil {
			return nil, sErr
		}
		if evidenceJSON != "" {
			_ = json.Unmarshal([]byte(evidenceJSON), &r.Evidence)
		}
		if itemsJSON != "" && itemsJSON != "[]" {
			_ = json.Unmarshal([]byte(itemsJSON), &r.Items)
		}
		if hintsJSON != "" && hintsJSON != "{}" {
			var h events.EventTriageHints
			if json.Unmarshal([]byte(hintsJSON), &h) == nil {
				r.TriageHints = events.NormalizeEventTriageHints(&h)
			}
		}
		r.Trusted = trustedInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// FindDigestIDByRawEvent returns the digest_id containing rawEventID, if any.
func (s *Store) FindDigestIDByRawEvent(rawEventID int64) (string, error) {
	if rawEventID <= 0 {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return "", errors.New("assistant store is closed")
	}
	var id string
	err := s.db.QueryRow(`SELECT digest_id FROM assistant_digest_events WHERE raw_event_id = ? ORDER BY created_at DESC LIMIT 1`, rawEventID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ListApprovalsByTrace returns approvals linked to digestID or rawEventID.
func (s *Store) ListApprovalsByTrace(digestID string, rawEventID int64) ([]Approval, error) {
	cleanDigest := strings.TrimSpace(digestID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	// The store has one connection, so the decision links must be loaded before the main query opens its rows.
	filterByEvent := rawEventID > 0 && cleanDigest == ""
	var linked map[string]bool
	if filterByEvent {
		var err error
		if linked, err = s.decisionLinkedApprovalIDsLocked(rawEventID); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals
		 WHERE (? != '' AND trigger_digest_id = ?)
		    OR (? > 0 AND (
		         id IN (SELECT approval_id FROM assistant_event_decisions WHERE raw_event_id = ? AND approval_id != '')
		      OR trigger_event_ids_json LIKE ?
		    ))
		 ORDER BY created_at DESC LIMIT 20`,
		cleanDigest, cleanDigest,
		rawEventID, rawEventID, "%"+strings.TrimSpace(int64ToStr(rawEventID))+"%",
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Approval{}
	for rows.Next() {
		a, sErr := scanApproval(rows)
		if sErr != nil {
			return nil, sErr
		}
		// Filter substring false positives like "12" matching "123", but keep approvals a decision linked.
		if filterByEvent && !slicesContainsInt64(a.TriggerEventIDs, rawEventID) && !linked[a.ID] {
			continue
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// decisionLinkedApprovalIDsLocked returns the approval IDs that event decisions link to rawEventID.
// The caller must hold s.mu.
func (s *Store) decisionLinkedApprovalIDsLocked(rawEventID int64) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT approval_id FROM assistant_event_decisions WHERE raw_event_id = ? AND approval_id != ''`, rawEventID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// PruneOldEventDecisions removes event decision rows older than cutoffISO.
func (s *Store) PruneOldEventDecisions(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM assistant_event_decisions WHERE created_at < ?`, cutoffISO)
	return err
}

func int64ToStr(v int64) string {
	if v <= 0 {
		return ""
	}
	return strings.TrimSpace(fmtInt64(v))
}

func fmtInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func slicesContainsInt64(list []int64, target int64) bool {
	return slices.Contains(list, target)
}
