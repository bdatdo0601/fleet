package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const historyLimit = 10

// History is read-only prompt context. It must never count as new work or
// change the current digest's review watermark, mute scope or event links.
type conversationHistory struct {
	Previous *DigestBrief   `json:"previous_brief,omitempty"`
	DigestID string         `json:"previous_digest_id,omitempty"`
	Through  int64          `json:"through_event_id,omitempty"`
	Events   []historyEvent `json:"earlier_events,omitempty"`
}

type historyEvent struct {
	ID       int64  `json:"raw_event_id"`
	DigestID string `json:"digest_id,omitempty"`
	Actor    string `json:"actor,omitempty"`
	Text     string `json:"text"`
	At       string `json:"at"`
	Decision string `json:"prior_disposition,omitempty"`
}

func attachHistory(entry map[string]any, it DigestItem) {
	if it.history != nil {
		entry["history"] = it.history
	}
}

// Broad repository, channel and shared subjects are not conversation keys.
func hasHistoryKey(key string) bool {
	if key == "" || len(key) >= 200 {
		return false
	}
	if strings.HasPrefix(key, "conv:") {
		p := strings.SplitN(key, ":", 5)
		return len(p) == 5 && p[1] != "" && p[2] != "" && p[3] != "" && p[4] != ""
	}
	return isScopedTrace(key) || strings.HasPrefix(key, "gh:pr:") || strings.HasPrefix(key, "gh:issue:") || strings.HasPrefix(key, "agent:")
}

// Write the summary in the same revision-checked transaction as its source.
// A late completion from an older digest cannot replace a newer snapshot.
func saveTraceState(tx *sql.Tx, it DigestItem, brief, now string) error {
	if !hasHistoryKey(it.TraceKey) {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO assistant_trace_state(trace_key,trusted,through_id,digest_id,brief_json,updated_at)
 SELECT ?,?,MAX(raw_event_id),?,?,? FROM assistant_digest_events WHERE digest_id=? HAVING MAX(raw_event_id)>0
 ON CONFLICT(trace_key,trusted) DO UPDATE SET through_id=excluded.through_id,digest_id=excluded.digest_id,
 brief_json=excluded.brief_json,updated_at=excluded.updated_at WHERE excluded.through_id>=assistant_trace_state.through_id`,
		it.TraceKey, boolToSQLInt(it.IsTrusted()), it.ID, brief, now, it.ID)
	return err
}

func (s *Store) readTraceHistory(it DigestItem, before int64) (conversationHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var h conversationHistory
	if s.db == nil {
		return h, errors.New("assistant store is closed")
	}
	trusted := boolToSQLInt(it.IsTrusted())
	var brief string
	err := s.db.QueryRow(`SELECT digest_id,through_id,brief_json FROM assistant_trace_state
 WHERE trace_key=? AND trusted=? AND through_id<?`, it.TraceKey, trusted, before).Scan(&h.DigestID, &h.Through, &brief)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return h, err
	}
	h.Previous = unmarshalDigestBriefJSON(brief, 0)
	rows, err := s.db.Query(`SELECT e.raw_event_id,d.id,e.actor,COALESCE(NULLIF(e.summary,''),e.title),e.created_at,d.status,e.evidence_json
 FROM assistant_digest_items d JOIN assistant_digest_events e ON e.digest_id=d.id
 WHERE d.trace_key=? AND d.trusted=? AND d.id<>? AND e.raw_event_id<? AND e.event_type NOT LIKE '%.message_deleted'
 ORDER BY e.raw_event_id DESC LIMIT ?`, it.TraceKey, trusted, it.ID, before, historyLimit)
	if err != nil {
		return h, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var evidence string
		var v historyEvent
		if err := rows.Scan(&v.ID, &v.DigestID, &v.Actor, &v.Text, &v.At, &v.Decision, &evidence); err != nil {
			return h, err
		}
		v.Text = truncateText(v.Text, 220)
		var msg messageEvidence
		if evidence != "" && json.Unmarshal([]byte(evidence), &msg) == nil {
			for _, file := range msg.Files {
				if file.Text != "" {
					v.Text += " [OCR: " + truncateText(file.Text, 180) + "]"
					break
				}
			}
		}
		h.Events = append(h.Events, v)
	}
	return h, rows.Err()
}

func (e *Engine) loadHistory(it DigestItem) *conversationHistory {
	if !hasHistoryKey(it.TraceKey) || len(it.RawEvents) == 0 || e.store == nil {
		return nil
	}
	latest := it.RawEvents[len(it.RawEvents)-1].RawEventID
	h, err := e.store.readTraceHistory(it, latest)
	if err != nil {
		e.warnErr("read conversation history", err)
	}
	seen := make(map[int64]bool)
	for _, v := range h.Events {
		seen[v.ID] = true
	}
	for i, v := range it.RawEvents {
		seen[v.RawEventID] = true
		if i < len(it.RawEvents)-6 && i >= len(it.RawEvents)-6-historyLimit && !strings.HasSuffix(v.EventType, ".message_deleted") {
			h.Events = append(h.Events, historyEvent{ID: v.RawEventID, Actor: v.Actor, Text: truncateText(cmp.Or(v.Summary, v.Title), 220), At: v.CreatedAt})
		}
	}
	e.addStreamHistory(it, latest, seen, &h)
	if h.Previous == nil && len(h.Events) == 0 {
		return nil
	}
	slices.SortFunc(h.Events, func(a, b historyEvent) int { return cmp.Compare(a.ID, b.ID) })
	h.Events = h.Events[max(0, len(h.Events)-historyLimit):]
	return &h
}

type evidenceFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mimetype"`
	Text string `json:"ocr_text,omitempty"`
}

type messageEvidence struct {
	MessageID string         `json:"message_id"`
	Mention   bool           `json:"mentions_user,omitempty"`
	Self      bool           `json:"from_user,omitempty"`
	Files     []evidenceFile `json:"attachments,omitempty"`
}

func evidenceForEvent(ev events.Event) *messageEvidence {
	conv, ok := extractConversationPayload(ev)
	if !ok {
		return nil
	}
	v := &messageEvidence{MessageID: conv.MessageID, Mention: conv.IsMention && !boolVal(ev.Payload["bot_mention"]), Self: conv.IsSelf}
	if raw := ev.Payload["attachments"]; raw != nil {
		b, _ := json.Marshal(raw)
		if json.Unmarshal(b, &v.Files) != nil {
			v.Files = nil
		}
		v.Files = v.Files[:min(len(v.Files), 4)]
		for i, f := range v.Files {
			v.Files[i] = evidenceFile{ID: truncateText(f.ID, 80), Name: truncateText(f.Name, 120), MIME: truncateText(f.MIME, 80)}
		}
	}
	return v
}

func encodeEvidence(v *messageEvidence) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (e *Engine) prepareDigestEvidence(ctx context.Context, items []DigestItem) {
	lookupCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for i := range items {
		it := &items[i]
		it.history = e.loadHistory(*it)
		if e.store != nil && e.mcp != nil && needsDigestSynthesis(*it) && lookupCtx.Err() == nil {
			e.readDigestScreenshot(lookupCtx, *it)
		}
	}
}

func (e *Engine) readDigestScreenshot(ctx context.Context, it DigestItem) {
	if len(it.Bindings) == 0 || len(it.RawEvents) == 0 {
		return
	}
	b := slackEvidenceBinding(it.Bindings)
	if b.Provider != "slack" || b.ChannelID == "" || b.Account == "" || b.ReadTool != "mcp__slacker__read_messages" {
		return
	}
	for i := len(it.RawEvents) - 1; i >= max(0, len(it.RawEvents)-6); i-- {
		raw := it.RawEvents[i]
		ev := raw.Evidence
		if ev == nil || ev.MessageID == "" || raw.Source != "slack:socket:"+b.Account || len(ev.Files) == 0 {
			continue
		}
		for j, f := range ev.Files {
			if f.ID == "" || f.MIME != "image/png" && f.MIME != "image/jpeg" {
				continue
			}
			if f.Text != "" {
				return
			}
			if !ev.Mention && len(raw.Summary) > 160 {
				continue
			}
			text := e.readSlackImageText(ctx, b, ev.MessageID, f.ID)
			if text != "" {
				ev.Files[j].Text = text
				e.store.cacheDigestEvidence(it.ID, raw.RawEventID, ev)
			}
			return
		}
	}
}

func (s *Store) cacheDigestEvidence(id string, eventID int64, v *messageEvidence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.Exec(`UPDATE assistant_digest_events SET evidence_json=? WHERE digest_id=? AND raw_event_id=?`, encodeEvidence(v), id, eventID)
	}
}

func (e *Engine) readSlackImageText(ctx context.Context, b TopicBinding, ts, id string) string {
	ctx = WithFleetCaller(ctx, FleetCaller{Name: "assistant", Group: "admin", Kind: "lighthouse", Profile: "personal"})
	tool, ok := e.mcp.FindTool(ctx, "mcp__slacker__read_messages")
	if !ok || tool.RequireApproval {
		return ""
	}
	raw, err := e.mcp.CallTool(ctx, "mcp__slacker__read_messages", map[string]any{"account": b.Account, "channel": b.ChannelID, "thread_ts": b.ThreadTS, "extract_ts": ts, "limit": 2, "detail": "full"})
	if err != nil {
		return ""
	}
	snap := decodeConversationReadSnapshot(raw)
	if snap.Account != b.Account || snap.ChannelID != b.ChannelID || snap.ThreadTS != b.ThreadTS {
		return ""
	}
	for _, msg := range snap.Messages {
		if msg.TS != ts {
			continue
		}
		for _, f := range msg.Attachments {
			if f.ID == id {
				return truncateText(f.Text, 800)
			}
		}
	}
	return ""
}

func (e *Engine) addStreamHistory(it DigestItem, latest int64, seen map[int64]bool, h *conversationHistory) {
	// The raw bus uses the provider subject, while digest subjects may be normalized.
	// Fetch even messages filtered at ingress, then check the exact trace again.
	if e.deps == nil {
		return
	}
	for _, b := range it.Bindings {
		if b.Subject == "" || b.ChannelID == "" || b.Provider == "" {
			continue
		}
		evs, _ := e.deps.ListEvents(events.Filter{Subject: b.Subject, BeforeID: latest, Limit: historyLimit + 6})
		for _, ev := range evs {
			if ev.ID <= 0 || ev.ID >= latest || seen[ev.ID] || ev.Subject != b.Subject || deriveEventTraceKey(ev) != it.TraceKey || strings.HasSuffix(ev.Type, ".message_deleted") {
				continue
			}
			if trusted, _ := e.evaluateEventTrustWithSource(ev); trusted != it.IsTrusted() {
				continue
			}
			seen[ev.ID] = true
			h.Events = append(h.Events, historyEvent{ID: ev.ID, Actor: ev.Actor, Text: truncateText(cmp.Or(ev.Summary, ev.Title), 220), At: ev.CreatedAt})
		}
		break
	}
}

func (s *Store) hasClosedConversation(key string) bool {
	if !strings.HasPrefix(key, "conv:") || !hasHistoryKey(key) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	var status string
	err := s.db.QueryRow(`SELECT status FROM assistant_digest_items WHERE trace_key=? ORDER BY updated_at DESC, rowid DESC LIMIT 1`, key).Scan(&status)
	return err == nil && (status == DigestStatusHandled || status == DigestStatusNoise)
}

func slackEvidenceBinding(bindings []TopicBinding) TopicBinding {
	for _, b := range bindings {
		if b.Provider == "slack" && b.ThreadTS != "" {
			return b
		}
	}
	return bindings[0]
}

// Worker research may add facts while a briefing remains live. Persist only
// verified findings, never the worker's recommended action or a user dismissal.
func saveWorkerFinding(tx *sql.Tx, it *DigestItem, upd TriageDigestUpdate, ts string) error {
	finding := truncateText(strings.TrimSpace(upd.Finding), 200)
	if finding == "" || !hasHistoryKey(it.TraceKey) {
		return nil
	}
	brief := DigestBrief{Situation: it.Title}
	if it.Brief != nil {
		brief = *it.Brief
	}
	brief.Result = finding
	brief.StateDetail = truncateText(cmp.Or(upd.LiveStatus, finding), 160)
	brief.OpenQuestion = ""
	brief.CurrentState = "fyi"
	switch {
	case upd.BriefingState == "resolved":
		brief.CurrentState = "resolved"
	case upd.BriefingState == "needs_input" || it.BriefingUrgency == "action":
		brief.CurrentState = "action_needed"
	case it.WatchCondition != "":
		brief.CurrentState = "waiting"
	}
	brief.Model = ""
	brief.Revision = it.Revision
	brief.SynthesizedAt = ts
	it.Brief = &brief
	raw, rev := marshalDigestBriefJSON(&brief)
	if _, err := tx.Exec(`UPDATE assistant_digest_items SET brief_json=?,brief_revision=? WHERE id=?`, raw, rev, it.ID); err != nil {
		return err
	}
	return saveTraceState(tx, *it, raw, ts)
}
