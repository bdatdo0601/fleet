package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DigestStatusUnread    = "unread"
	DigestStatusDismissed = "dismissed"
	DigestStatusEscalated = "escalated"

	digestRetentionDays = 14
)

// DigestItem represents a coalesced background digest card surfaced in the Inbox modal for user review or escalation.
type DigestItem struct {
	ID               string   `json:"id"`
	Category         string   `json:"category"`
	SuggestedChannel string   `json:"suggested_channel"`
	Subject          string   `json:"subject,omitempty"`
	Title            string   `json:"title"`
	Summary          string   `json:"summary,omitempty"`
	Bullets          []string `json:"bullets,omitempty"`
	EventIDs         []int64  `json:"event_ids,omitempty"`
	EventCount       int      `json:"event_count"`
	SessionID        string   `json:"session_id,omitempty"`
	Repo             string   `json:"repo,omitempty"`
	Severity         string   `json:"severity"`
	Status           string   `json:"status"`
	EscalatedChannel string   `json:"escalated_channel,omitempty"`
	EscalatedTopicID string   `json:"escalated_topic_id,omitempty"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
}

const digestSelectCols = `id, category, suggested_channel, subject, title, summary, bullets_json, event_ids_json,
	event_count, session_id, repo, severity, status, escalated_channel, escalated_topic_id, created_at, updated_at`

func scanDigestItem(scanner interface{ Scan(...any) error }) (DigestItem, error) {
	var d DigestItem
	var bulletsJSON, eventIDsJSON string
	if err := scanner.Scan(
		&d.ID, &d.Category, &d.SuggestedChannel, &d.Subject, &d.Title, &d.Summary,
		&bulletsJSON, &eventIDsJSON, &d.EventCount, &d.SessionID, &d.Repo, &d.Severity,
		&d.Status, &d.EscalatedChannel, &d.EscalatedTopicID, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return DigestItem{}, err
	}
	if strings.TrimSpace(bulletsJSON) != "" {
		_ = json.Unmarshal([]byte(bulletsJSON), &d.Bullets)
	}
	if strings.TrimSpace(eventIDsJSON) != "" {
		_ = json.Unmarshal([]byte(eventIDsJSON), &d.EventIDs)
	}
	return d, nil
}

func mergeDigestEventIDs(a, b []int64) []int64 {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]int64, 0, len(a)+len(b))
	for _, list := range [][]int64{a, b} {
		for _, id := range list {
			if id > 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(out) > 40 {
		out = out[len(out)-40:]
	}
	return out
}

func mergeDigestBullets(existing, added []string) []string {
	seen := make(map[string]bool, len(existing)+len(added))
	out := make([]string, 0, 5)
	for _, list := range [][]string{added, existing} {
		for _, raw := range list {
			clean := truncateText(strings.TrimSpace(raw), 220)
			if clean == "" || seen[clean] {
				continue
			}
			seen[clean] = true
			out = append(out, clean)
			if len(out) >= 5 {
				return out
			}
		}
	}
	return out
}

func higherSeverity(a, b string) string {
	if severityRank(b) > severityRank(a) {
		return strings.ToLower(strings.TrimSpace(b))
	}
	return cmp.Or(strings.ToLower(strings.TrimSpace(a)), "info")
}

func normalizeDigestChannel(ch string) string {
	clean := normalizeChannelIDValue(ch)
	if clean == "work" {
		return "work"
	}
	return "general"
}

// UpsertDigestItem inserts a new digest card or coalesces it into an existing unread card for (category, subject).
func (s *Store) UpsertDigestItem(item DigestItem) (DigestItem, error) {
	nowISO := registry.NowISO()
	item.Category = cmp.Or(strings.ToLower(strings.TrimSpace(item.Category)), "other")
	item.SuggestedChannel = normalizeDigestChannel(item.SuggestedChannel)
	item.Subject = truncateText(strings.TrimSpace(item.Subject), 240)
	item.Title = truncateText(cmp.Or(strings.TrimSpace(item.Title), "Event Digest Update"), 160)
	item.Summary = truncateText(strings.TrimSpace(item.Summary), 600)
	item.Severity = cmp.Or(strings.ToLower(strings.TrimSpace(item.Severity)), "info")
	item.SessionID = strings.TrimSpace(item.SessionID)
	item.Repo = strings.TrimSpace(item.Repo)
	item.Status = cmp.Or(strings.ToLower(strings.TrimSpace(item.Status)), DigestStatusUnread)
	if item.EventCount <= 0 {
		item.EventCount = max(len(item.EventIDs), 1)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if item.Subject != "" && item.Status == DigestStatusUnread {
		existing, err := scanDigestItem(s.db.QueryRow(
			`SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE status = 'unread' AND category = ? AND subject = ? ORDER BY updated_at DESC LIMIT 1`,
			item.Category, item.Subject,
		))
		if err == nil {
			existing.Title = cmp.Or(item.Title, existing.Title)
			existing.Summary = cmp.Or(item.Summary, existing.Summary)
			existing.SuggestedChannel = cmp.Or(item.SuggestedChannel, existing.SuggestedChannel)
			existing.Bullets = mergeDigestBullets(existing.Bullets, item.Bullets)
			existing.EventIDs = mergeDigestEventIDs(existing.EventIDs, item.EventIDs)
			existing.EventCount += item.EventCount
			existing.SessionID = cmp.Or(item.SessionID, existing.SessionID)
			existing.Repo = cmp.Or(item.Repo, existing.Repo)
			existing.Severity = higherSeverity(existing.Severity, item.Severity)
			existing.UpdatedAt = nowISO
			bulletsB, _ := json.Marshal(existing.Bullets)
			idsB, _ := json.Marshal(existing.EventIDs)
			if _, uErr := s.db.Exec(
				`UPDATE assistant_digest_items SET suggested_channel = ?, title = ?, summary = ?, bullets_json = ?, event_ids_json = ?, event_count = ?, session_id = ?, repo = ?, severity = ?, updated_at = ? WHERE id = ?`,
				existing.SuggestedChannel, existing.Title, existing.Summary, string(bulletsB), string(idsB), existing.EventCount, existing.SessionID, existing.Repo, existing.Severity, existing.UpdatedAt, existing.ID,
			); uErr != nil {
				return DigestItem{}, uErr
			}
			return existing, nil
		}
	}

	if item.ID == "" {
		item.ID = randomHexID("dg")
	}
	item.CreatedAt = cmp.Or(item.CreatedAt, nowISO)
	item.UpdatedAt = nowISO
	bulletsB, _ := json.Marshal(item.Bullets)
	if len(item.Bullets) == 0 {
		bulletsB = []byte("[]")
	}
	idsB, _ := json.Marshal(item.EventIDs)
	if len(item.EventIDs) == 0 {
		idsB = []byte("[]")
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_digest_items(id, category, suggested_channel, subject, title, summary, bullets_json, event_ids_json, event_count, session_id, repo, severity, status, escalated_channel, escalated_topic_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.Category, item.SuggestedChannel, item.Subject, item.Title, item.Summary,
		string(bulletsB), string(idsB), item.EventCount, item.SessionID, item.Repo, item.Severity,
		item.Status, item.EscalatedChannel, item.EscalatedTopicID, item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return DigestItem{}, err
	}
	return item, nil
}

// GetDigestItem loads a single digest item by ID.
func (s *Store) GetDigestItem(id string) (*DigestItem, error) {
	return getStoreRowByID(s, id, "digest item", `SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE id = ?`, scanDigestItem)
}

// ListDigestItems returns digest items filtered by status (default unread; "all" includes all), category, and channel.
func (s *Store) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var where []string
	var args []any
	st := strings.ToLower(strings.TrimSpace(status))
	if st == "" {
		st = DigestStatusUnread
	}
	if st != "all" {
		where = append(where, "status = ?")
		args = append(args, st)
	}
	if cat := strings.ToLower(strings.TrimSpace(category)); cat != "" {
		where = append(where, "category = ?")
		args = append(args, cat)
	}
	if ch := normalizeChannelIDValue(channel); ch != "" {
		where = append(where, "suggested_channel = ?")
		args = append(args, ch)
	}
	q := `SELECT ` + digestSelectCols + ` FROM assistant_digest_items`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanDigestItem, q, args...)
}

// UpdateDigestItemStatus updates a digest item's status and escalation metadata.
func (s *Store) UpdateDigestItemStatus(id, status, escalatedCh, escalatedTopicID, nowISO string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	cur.Status = strings.ToLower(cmp.Or(strings.TrimSpace(status), DigestStatusDismissed))
	if escalatedCh != "" {
		cur.EscalatedChannel = normalizeDigestChannel(escalatedCh)
	}
	if escalatedTopicID != "" {
		cur.EscalatedTopicID = strings.TrimSpace(escalatedTopicID)
	}
	cur.UpdatedAt = cmp.Or(nowISO, registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(
		`UPDATE assistant_digest_items SET status = ?, escalated_channel = ?, escalated_topic_id = ?, updated_at = ? WHERE id = ?`,
		cur.Status, cur.EscalatedChannel, cur.EscalatedTopicID, cur.UpdatedAt, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

// CountUnreadDigestItems returns the count of unread digest items.
func (s *Store) CountUnreadDigestItems() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE status = 'unread'`).Scan(&n)
	return n
}

// PruneOldDigestItems deletes dismissed/escalated digest items older than cutoffISO.
func (s *Store) PruneOldDigestItems(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_digest_items WHERE status != 'unread' AND updated_at < ?`, cutoffISO)
	return err
}

// ListDigestItems returns stored digest items matching the given filters.
func (e *Engine) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	items, err := e.store.ListDigestItems(status, category, channel, limit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DigestItem{}
	}
	return items, nil
}

func inferDigestCategoryAndMeta(evs []events.Event) (category, repo, sessionID, sev string) {
	category = "other"
	sev = "info"
	for _, ev := range evs {
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		sev = higherSeverity(sev, ev.Severity)
		if repo == "" {
			if r := strings.TrimSpace(strVal(ev.Payload["repo"])); r != "" {
				repo = r
			} else if cands := extractEventRepoCandidates(ev); len(cands) > 0 {
				repo = cands[0]
			}
		}
		if sessionID == "" {
			if sid := strings.TrimSpace(strVal(ev.Payload["session_id"])); sid != "" {
				sessionID = sid
			} else if strings.HasPrefix(evType, "agent.") {
				sessionID = strings.TrimSpace(ev.Subject)
			}
		}
		switch {
		case strings.HasPrefix(evType, "agent."):
			category = "agent"
		case strings.HasPrefix(evType, "github.") && category == "other":
			category = "github"
		case strings.HasPrefix(evType, "slack.") && category == "other":
			category = "slack"
		case strings.HasPrefix(evType, "infra.") && category == "other":
			category = "infra"
		}
	}
	return category, repo, sessionID, sev
}

func (e *Engine) compactDigestWithHaiku(ctx context.Context, category string, evs []events.Event) (title, summary string, bullets []string, ok bool) {
	if e == nil || e.llm == nil || len(evs) == 0 {
		return "", "", nil, false
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		return "", "", nil, false
	}
	model := cmp.Or(strings.TrimSpace(rtCfg.Models.Fast), strings.TrimSpace(rtCfg.Models.DefaultChat))
	if model == "" {
		return "", "", nil, false
	}
	lines := formatBatchSummaryLines(evs)
	sysPrompt := `Compact these batched Fleet events into one concise digest card. Return JSON ONLY: {"title":"<=80 chars","summary":"1 crisp sentence","bullets":["<=3 short bullets"]}.`
	userPrompt := fmt.Sprintf("Category: %s\nEvents (%d):\n%s", category, len(evs), lines)
	tCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, cErr := e.llm.CompleteText(tCtx, rtCfg, model, sysPrompt, userPrompt, 300)
	if cErr != nil {
		return "", "", nil, false
	}
	raw := strings.TrimSpace(out)
	if start := strings.IndexByte(raw, '{'); start >= 0 {
		if end := strings.LastIndexByte(raw, '}'); end > start {
			raw = raw[start : end+1]
		}
	}
	var parsed struct {
		Title   string   `json:"title"`
		Summary string   `json:"summary"`
		Bullets []string `json:"bullets"`
	}
	if json.Unmarshal([]byte(raw), &parsed) != nil || strings.TrimSpace(parsed.Title) == "" {
		return "", "", nil, false
	}
	return truncateText(strings.TrimSpace(parsed.Title), 140), truncateText(strings.TrimSpace(parsed.Summary), 400), parsed.Bullets, true
}

func (e *Engine) recordDigestFromEvents(
	ctx context.Context,
	category, suggestedChannel, subject, title, summary string,
	evs []events.Event,
	severity string,
) error {
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	infCat, repo, sid, infSev := inferDigestCategoryAndMeta(evs)
	if category == "" {
		category = infCat
	}
	if severity == "" {
		severity = infSev
	}
	var bullets []string
	if hTitle, hSum, hBullets, ok := e.compactDigestWithHaiku(ctx, category, evs); ok {
		title = hTitle
		summary = hSum
		bullets = hBullets
	} else {
		for _, ev := range evs[:min(len(evs), 5)] {
			bullets = append(bullets, strings.TrimPrefix(formatSingleEventContextLine(ev), "- "))
		}
	}
	if strings.TrimSpace(title) == "" && len(evs) > 0 {
		title = cmp.Or(evs[len(evs)-1].Title, evs[len(evs)-1].Type)
	}
	if strings.TrimSpace(summary) == "" && len(evs) > 0 {
		last := evs[len(evs)-1]
		summary = cmp.Or(strVal(last.Payload["last_assistant"]), last.Summary, last.Title)
	}
	ids := batchEventIDs(evs)
	saved, err := e.store.UpsertDigestItem(DigestItem{
		Category:         category,
		SuggestedChannel: normalizeDigestChannel(suggestedChannel),
		Subject:          subject,
		Title:            title,
		Summary:          summary,
		Bullets:          bullets,
		EventIDs:         ids,
		EventCount:       max(len(evs), 1),
		SessionID:        sid,
		Repo:             repo,
		Severity:         severity,
		Status:           DigestStatusUnread,
	})
	if err != nil {
		return err
	}
	e.appendSystemChannelNotice("events", "event:digest",
		fmt.Sprintf("[DIGEST] `%s` (%d event(s)) -> #%s: %s", saved.Category, saved.EventCount, saved.SuggestedChannel, saved.Title))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": saved.ID}})
	return nil
}

func (e *Engine) resolveOrCreateDigestTopic(ch Channel, item *DigestItem) (string, error) {
	if item.SessionID != "" {
		if matches, mErr := e.store.FindOngoingTopicsBySession(item.SessionID); mErr == nil {
			for _, m := range matches {
				if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
					return m.ID, nil
				}
			}
		}
	}
	created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        truncateText(item.Title, 80),
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func buildDigestEscalationMessage(item *DigestItem, cleanNote string) string {
	focusPrompt := cleanNote
	if focusPrompt == "" {
		focusPrompt = "Review this escalated digest item, check current status with read-only tools if helpful, and recommend next actions."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Escalated from Event Digest]\nDigest ID: %s | Category: %s | Severity: %s", item.ID, item.Category, item.Severity)
	for _, kv := range [][2]string{
		{"Subject", item.Subject},
		{"Repo", item.Repo},
		{"Session", item.SessionID},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, " | %s: %s", kv[0], kv[1])
		}
	}
	fmt.Fprintf(&b, "\nTitle: %s\n", item.Title)
	if item.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", item.Summary)
	}
	if len(item.Bullets) > 0 {
		b.WriteString("Details:\n")
		for _, bullet := range item.Bullets {
			fmt.Fprintf(&b, "- %s\n", bullet)
		}
	}
	fmt.Fprintf(&b, "\nUser prompt / focus:\n%s", focusPrompt)
	return b.String()
}

// EscalateDigestItem creates or resumes a topic in targetChannel (#general or #work) with full digest context and user focus prompt.
func (e *Engine) EscalateDigestItem(_ context.Context, id, targetChannel, userNote string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(targetChannel), item.SuggestedChannel))
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			return nil, newErr("target channel unavailable", http.StatusServiceUnavailable)
		}
	}
	topicID, err := e.resolveOrCreateDigestTopic(*ch, item)
	if err != nil {
		return nil, err
	}
	if item.SessionID != "" {
		e.bindTopicSession(topicID, item.SessionID)
	}

	cleanNote := strings.TrimSpace(userNote)
	msg, _, _, qErr := e.enqueueMessageInternal(ch.ID, buildDigestEscalationMessage(item, cleanNote), UserMessageOptions{
		TopicID: topicID,
		Source:  "web",
	})
	if qErr != nil {
		return nil, qErr
	}

	nowISO := registry.NowISO()
	updated, uErr := e.store.UpdateDigestItemStatus(item.ID, DigestStatusEscalated, ch.ID, topicID, nowISO)
	if uErr != nil {
		return nil, uErr
	}
	patKey := streamPatternKey(item.Category, "", item.Repo, "", item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "escalate", ch.ID, cleanNote, nowISO)
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"action": "escalated", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"kind": "digest", "id": updated.ID}})

	return map[string]any{
		"ok":         true,
		"digest_id":  updated.ID,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"message_id": msg.ID,
		"item":       updated,
	}, nil
}

// DismissDigestItem marks a digest item as dismissed and records negative pattern feedback.
func (e *Engine) DismissDigestItem(id string) (DigestItem, error) {
	if e == nil || e.store == nil {
		return DigestItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	nowISO := registry.NowISO()
	updated, err := e.store.UpdateDigestItemStatus(item.ID, DigestStatusDismissed, "", "", nowISO)
	if err != nil {
		return DigestItem{}, err
	}
	patKey := streamPatternKey(item.Category, "", item.Repo, "", item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "dismiss", item.SuggestedChannel, "", nowISO)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "dismissed", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID}})
	return updated, nil
}

func shouldIncludeInScheduledDigest(ev events.Event, handled map[int64]bool, mutes []EventMuteRule) bool {
	if handled[ev.ID] || eventMatchesMutes(ev, mutes) || isNoisyGitHubEvent(ev) {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	switch evType {
	case "slack.self", "slack.reply", "slack.reaction", "slack.message_deleted":
		return false
	}
	if strings.HasPrefix(evType, "schedule.") {
		return false
	}
	if ev.Severity == "info" && !strings.HasPrefix(evType, "github.") && !strings.HasPrefix(evType, "slack.") && !strings.HasPrefix(evType, "agent.") {
		return false
	}
	return true
}

func (e *Engine) flushScheduledDigestToStore(ctx context.Context, cfg Config, now time.Time) {
	if e == nil || e.deps == nil || e.store == nil {
		return
	}
	var sinceID int64
	if raw, ok, _ := e.store.GetMeta(metaKeyDigestCursor); ok {
		_, _ = fmt.Sscan(raw, &sinceID)
	}
	evList, err := e.deps.ListEvents(events.Filter{SinceID: sinceID, Limit: 100})
	if err != nil {
		evList = nil
	}
	maxDigestID := maxEventID(evList)
	handled := e.loadHandledEventIDs()
	mutes := e.loadEventMutes(now)
	grouped := make(map[string][]events.Event)
	var keys []string
	for _, ev := range evList {
		if !shouldIncludeInScheduledDigest(ev, handled, mutes) {
			continue
		}
		k := proactiveBatchPartitionKey(cfg.Events, ev)
		if _, ok := grouped[k]; !ok {
			keys = append(keys, k)
		}
		grouped[k] = append(grouped[k], ev)
	}
	slices.Sort(keys)
	for _, k := range keys {
		evs := grouped[k]
		if len(evs) == 0 {
			continue
		}
		ch := resolveEventTargetChannel(cfg.Events, evs[len(evs)-1])
		cat, _, _, sev := inferDigestCategoryAndMeta(evs)
		subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), cat)
		_ = e.recordDigestFromEvents(ctx, cat, ch, subj, "", "", evs, sev)
	}
	if maxDigestID > 0 {
		_ = e.store.SetMeta(metaKeyDigestCursor, fmt.Sprint(maxDigestID))
	}
	if slotKey, due := dueDigestSlot(cfg.Events, now, ""); due {
		_ = e.store.SetMeta(metaKeyDigestLastSlot, slotKey)
	}
	cutoff := formatTimerUTC(now.UTC().Add(-digestRetentionDays * 24 * time.Hour))
	_ = e.store.PruneOldDigestItems(cutoff)
}

func (e *Engine) execFleetDigestListTool(args map[string]any) (any, error) {
	items, err := e.ListDigestItems(strArg(args, "status"), strArg(args, "category"), strArg(args, "channel"), intArg(args, "limit", 25))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"items":        items,
		"count":        len(items),
		"unread_count": e.store.CountUnreadDigestItems(),
	}, nil
}

func (e *Engine) execFleetDigestActTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_digest_act is forbidden during untrusted event turns", http.StatusForbidden)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "escalate"))
	id := strings.TrimSpace(strArg(args, "id"))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	switch action {
	case "dismiss":
		item, err := e.DismissDigestItem(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "dismissed", "item": item}, nil
	case "escalate":
		chID := strings.TrimSpace(strArg(args, "channel_id"))
		if chID == "" && tctx != nil && (tctx.ChannelID == "general" || tctx.ChannelID == "work") {
			chID = tctx.ChannelID
		}
		return e.EscalateDigestItem(ctx, id, chID, strArg(args, "note"))
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_digest_act action %q (expected dismiss or escalate)", action), http.StatusBadRequest)
	}
}
