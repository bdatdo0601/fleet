package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DigestStatusOpen          = "open"
	DigestStatusNotified      = "notified"
	DigestStatusInvestigating = "investigating"
	DigestStatusHandled       = "handled"
	DigestStatusNoise         = "noise"

	digestRetentionDays = 90
)

func normalizeDigestStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", DigestStatusOpen, "unread":
		return DigestStatusOpen
	case DigestStatusNotified:
		return DigestStatusNotified
	case DigestStatusInvestigating, "escalated":
		return DigestStatusInvestigating
	case DigestStatusHandled, "read", "dismissed":
		return DigestStatusHandled
	case DigestStatusNoise:
		return DigestStatusNoise
	default:
		return DigestStatusOpen
	}
}

// DigestItem represents a coalesced background digest ledger entry surfaced in the Inbox modal for user review or escalation.
type DigestItem struct {
	history                 *conversationHistory
	IgnoreStreamTarget      string              `json:"ignore_stream_target,omitempty"`
	IgnoreItemTarget        string              `json:"ignore_item_target,omitempty"`
	IgnoreSourceTarget      string              `json:"ignore_source_target,omitempty"`
	ID                      string              `json:"id"`
	Category                string              `json:"category"`
	SuggestedChannel        string              `json:"suggested_channel"`
	Subject                 string              `json:"subject,omitempty"`
	TraceKey                string              `json:"trace_key,omitempty"`
	Title                   string              `json:"title"`
	Summary                 string              `json:"summary,omitempty"`
	Bullets                 []string            `json:"bullets,omitempty"`
	EventIDs                []int64             `json:"event_ids,omitempty"`
	EventCount              int                 `json:"event_count"`
	SessionID               string              `json:"session_id,omitempty"`
	Repo                    string              `json:"repo,omitempty"`
	Severity                string              `json:"severity"`
	Status                  string              `json:"status"`
	ReadAt                  string              `json:"read_at,omitempty"`
	ReadSource              string              `json:"read_source,omitempty"`
	EscalatedChannel        string              `json:"escalated_channel,omitempty"`
	EscalatedTopicID        string              `json:"escalated_topic_id,omitempty"`
	EscalatedInboxID        int64               `json:"escalated_inbox_id,omitempty"`
	DispositionReason       string              `json:"disposition_reason,omitempty"`
	Trusted                 *bool               `json:"trusted,omitempty"`
	ReviewedEventCount      int                 `json:"reviewed_event_count,omitempty"`
	LastReviewedAt          string              `json:"last_reviewed_at,omitempty"`
	HoldUntil               string              `json:"hold_until,omitempty"`
	HoldCount               int                 `json:"hold_count,omitempty"`
	DeferWaitFor            string              `json:"defer_wait_for,omitempty"`
	DeferOnTimeout          string              `json:"defer_on_timeout,omitempty"`
	TriageNote              string              `json:"triage_note,omitempty"`
	BriefingMessageID       int64               `json:"briefing_message_id,omitempty"`
	BriefingGroupKey        string              `json:"briefing_group_key,omitempty"`
	BriefingGroupLabel      string              `json:"briefing_group_label,omitempty"`
	BriefingUrgency         string              `json:"briefing_urgency,omitempty"`
	BriefingExpiresAt       string              `json:"briefing_expires_at,omitempty"`
	BriefingExpiryCondition string              `json:"briefing_expiry_condition,omitempty"`
	BriefingLine            string              `json:"brief_line,omitempty"`
	BriefingSuggestedAction string              `json:"suggested_action,omitempty"`
	BriefingNextCheckAt     string              `json:"next_check_at,omitempty"`
	BriefingCheckCount      int                 `json:"check_count,omitempty"`
	BriefingState           string              `json:"briefing_state,omitempty"`
	PriorityScore           int                 `json:"priority_score,omitempty"`
	PriorityReason          string              `json:"priority_reason,omitempty"`
	LiveStatus              string              `json:"live_status,omitempty"`
	WatchCondition          string              `json:"watch_condition,omitempty"`
	WatchMaxChecks          int                 `json:"watch_max_checks,omitempty"`
	Bindings                []TopicBinding      `json:"bindings,omitempty"`
	UntrustedEvents         []UntrustedEventRef `json:"untrusted_events,omitempty"`
	ExternalLinks           []events.EventLink  `json:"external_links,omitempty"`
	Brief                   *DigestBrief        `json:"brief,omitempty"`
	RawEvents               []DigestRawEvent    `json:"raw_events,omitempty"`
	TriageTier              string              `json:"triage_tier,omitempty"`
	FirstUnreviewedAt       string              `json:"first_unreviewed_at,omitempty"`
	SettleUntil             string              `json:"settle_until,omitempty"`
	Revision                int                 `json:"revision"`
	ReviewedRevision        int                 `json:"reviewed_revision"`
	SettleDebounceSeconds   int                 `json:"-"`
	SettleMaxWaitSeconds    int                 `json:"-"`
	CreatedAt               string              `json:"created_at"`
	UpdatedAt               string              `json:"updated_at"`
}

// IsTrusted reports whether all events coalesced into this digest item came from trusted sources.
func (d DigestItem) IsTrusted() bool {
	return d.Trusted == nil || *d.Trusted
}

// DigestListOptions configures cursor-paginated queries over the digest ledger.
type DigestListOptions struct {
	Status   string
	Category string
	Channel  string
	Before   string
	Limit    int
}

// DigestPage represents a paginated slice of the digest ledger along with canonical status totals.
type DigestPage struct {
	Items              []DigestItem `json:"items"`
	NextCursor         string       `json:"next_cursor,omitempty"`
	HasMore            bool         `json:"has_more"`
	OpenCount          int          `json:"open_count"`
	NotifiedCount      int          `json:"notified_count"`
	InvestigatingCount int          `json:"investigating_count"`
	HandledCount       int          `json:"handled_count"`
	NoiseCount         int          `json:"noise_count"`
}

const digestSelectCols = `id, category, suggested_channel, subject, trace_key, title, summary, bullets_json, event_ids_json,
	event_count, session_id, repo, severity, status, read_at, read_source, escalated_channel, escalated_topic_id, escalated_inbox_id, disposition_reason,
	trusted, reviewed_event_count, last_reviewed_at, hold_until, hold_count, defer_wait_for, defer_on_timeout, triage_note, briefing_message_id, briefing_group_key, briefing_group_label, briefing_urgency, briefing_expires_at, briefing_expiry_condition, briefing_line, briefing_suggested_action, briefing_next_check_at, briefing_check_count, briefing_state, priority_score, priority_reason, live_status, watch_condition, watch_max_checks, bindings_json, untrusted_events_json, external_links_json,
	triage_tier, first_unreviewed_at, settle_until, revision, reviewed_revision, brief_json, brief_revision, created_at, updated_at,
	(SELECT CASE WHEN min(event_type)=max(event_type) THEN min(event_type) ELSE '' END
	 FROM assistant_digest_events WHERE digest_id=assistant_digest_items.id)`

func scanDigestItem(scanner interface{ Scan(...any) error }) (DigestItem, error) {
	var d DigestItem
	var bulletsJSON, eventIDsJSON, bindingsJSON, untrustedEvJSON, externalLinksJSON, briefJSON string
	var stream sql.NullString
	var trustedInt, briefRev int
	if err := scanner.Scan(
		&d.ID, &d.Category, &d.SuggestedChannel, &d.Subject, &d.TraceKey, &d.Title, &d.Summary,
		&bulletsJSON, &eventIDsJSON, &d.EventCount, &d.SessionID, &d.Repo, &d.Severity,
		&d.Status, &d.ReadAt, &d.ReadSource, &d.EscalatedChannel, &d.EscalatedTopicID,
		&d.EscalatedInboxID, &d.DispositionReason,
		&trustedInt, &d.ReviewedEventCount, &d.LastReviewedAt, &d.HoldUntil, &d.HoldCount, &d.DeferWaitFor, &d.DeferOnTimeout, &d.TriageNote, &d.BriefingMessageID, &d.BriefingGroupKey, &d.BriefingGroupLabel, &d.BriefingUrgency, &d.BriefingExpiresAt, &d.BriefingExpiryCondition, &d.BriefingLine, &d.BriefingSuggestedAction, &d.BriefingNextCheckAt, &d.BriefingCheckCount, &d.BriefingState, &d.PriorityScore, &d.PriorityReason, &d.LiveStatus, &d.WatchCondition, &d.WatchMaxChecks, &bindingsJSON, &untrustedEvJSON, &externalLinksJSON,
		&d.TriageTier, &d.FirstUnreviewedAt, &d.SettleUntil, &d.Revision, &d.ReviewedRevision, &briefJSON, &briefRev, &d.CreatedAt, &d.UpdatedAt, &stream,
	); err != nil {
		return DigestItem{}, err
	}
	trusted := trustedInt != 0
	d.Trusted = &trusted
	if strings.TrimSpace(bulletsJSON) != "" {
		_ = json.Unmarshal([]byte(bulletsJSON), &d.Bullets)
	}
	if strings.TrimSpace(eventIDsJSON) != "" {
		_ = json.Unmarshal([]byte(eventIDsJSON), &d.EventIDs)
	}
	if strings.TrimSpace(bindingsJSON) != "" {
		_ = json.Unmarshal([]byte(bindingsJSON), &d.Bindings)
	}
	d.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedEvJSON)
	d.ExternalLinks = unmarshalExternalLinksJSON(externalLinksJSON)
	if !trusted {
		d.ExternalLinks = events.StripAppURLs(d.ExternalLinks)
	}
	if streamTypeName.MatchString(stream.String) {
		d.IgnoreStreamTarget = strings.ToLower(stream.String)
	}
	d.IgnoreItemTarget, d.IgnoreSourceTarget = deriveDigestIgnorePreviewTargets(d)
	d.Brief = unmarshalDigestBriefJSON(briefJSON, briefRev)
	return d, nil
}

func mergeDigestBindings(existing, added []TopicBinding) []TopicBinding {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	byKey := make(map[string]TopicBinding, len(existing)+len(added))
	var order []string
	for _, list := range [][]TopicBinding{existing, added} {
		for _, b := range list {
			prov := strings.ToLower(strings.TrimSpace(b.Provider))
			acct := strings.ToLower(strings.TrimSpace(b.Account))
			ch := strings.TrimSpace(b.ChannelID)
			th := strings.TrimSpace(b.ThreadTS)
			if prov == "" && ch == "" {
				continue
			}
			k := prov + "|" + acct + "|" + strings.ToLower(ch) + "|" + th
			if cur, ok := byKey[k]; ok {
				cur.ChannelName = cmp.Or(b.ChannelName, cur.ChannelName)
				cur.ChannelType = cmp.Or(b.ChannelType, cur.ChannelType)
				cur.RootTS = cmp.Or(b.RootTS, cur.RootTS)
				cur.LastTS = cmp.Or(b.LastTS, cur.LastTS)
				cur.Subject = cmp.Or(b.Subject, cur.Subject)
				cur.ReadTool = cmp.Or(b.ReadTool, cur.ReadTool)
				byKey[k] = cur
				continue
			}
			byKey[k] = b
			order = append(order, k)
		}
	}
	out := make([]TopicBinding, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

func boolToSQLInt(b bool) int {
	if b {
		return 1
	}
	return 0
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

// UpsertDigestItem inserts a new digest card or coalesces it into an existing open card for (category, subject).
func (s *Store) UpsertDigestItem(item DigestItem) (DigestItem, error) {
	return s.UpsertDigestItemWithEvents(item, nil)
}

// UpsertDigestItemWithEvents atomically coalesces item + rawEvents into assistant_digest_items and assistant_digest_events.
func (s *Store) UpsertDigestItemWithEvents(item DigestItem, rawEvents []DigestRawEvent) (DigestItem, error) {
	nowISO := cmp.Or(strings.TrimSpace(item.UpdatedAt), registry.NowISO())
	item.Category = cmp.Or(strings.ToLower(strings.TrimSpace(item.Category)), "other")
	item.SuggestedChannel = normalizeDigestChannel(item.SuggestedChannel)
	item.Subject = truncateText(strings.TrimSpace(item.Subject), 240)
	item.TraceKey = truncateText(strings.ToLower(strings.TrimSpace(item.TraceKey)), 200)
	item.Title = truncateText(cmp.Or(strings.TrimSpace(item.Title), "Event Digest Update"), 160)
	item.Summary = truncateText(strings.TrimSpace(item.Summary), 600)
	item.Severity = cmp.Or(strings.ToLower(strings.TrimSpace(item.Severity)), "info")
	item.SessionID = strings.TrimSpace(item.SessionID)
	item.Repo = strings.TrimSpace(item.Repo)
	item.Status = normalizeDigestStatus(item.Status)
	item.DispositionReason = truncateText(strings.TrimSpace(item.DispositionReason), 120)
	item.BriefingExpiryCondition = truncateText(strings.TrimSpace(item.BriefingExpiryCondition), 120)
	item.TriageTier = cmp.Or(normalizeTriageTier(item.TriageTier), TriageTierFast)
	if item.Status != DigestStatusOpen && item.ReadAt == "" {
		item.ReadAt = nowISO
	}
	applyDefaultBriefingExpiryOnUpsert(&item, nowISO)
	if item.EventCount <= 0 {
		item.EventCount = max(len(rawEvents), len(item.EventIDs), 1)
	}
	itemTrusted := item.IsTrusted()
	for _, re := range rawEvents {
		if !re.Trusted {
			itemTrusted = false
		}
	}
	item.Trusted = &itemTrusted
	item.Revision = max(item.Revision, 1)

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if existing, merged, mErr := s.tryCoalesceDigestItemTx(tx, item, rawEvents, itemTrusted, nowISO); mErr != nil {
		return DigestItem{}, mErr
	} else if merged {
		if cErr := tx.Commit(); cErr != nil {
			return DigestItem{}, cErr
		}
		return existing, nil
	}

	if item.ID == "" {
		item.ID = randomHexID("dg")
	}
	item.CreatedAt = cmp.Or(item.CreatedAt, nowISO)
	item.UpdatedAt = nowISO
	if item.Status == DigestStatusOpen {
		item.FirstUnreviewedAt = cmp.Or(strings.TrimSpace(item.FirstUnreviewedAt), nowISO)
		if item.SettleUntil == "" && (item.SettleDebounceSeconds > 0 || item.SettleMaxWaitSeconds > 0) {
			item.SettleUntil = computeSettleUntilISO(item.FirstUnreviewedAt, nowISO, item.SettleDebounceSeconds, item.SettleMaxWaitSeconds)
		}
	}
	bulletsB, _ := json.Marshal(item.Bullets)
	if len(item.Bullets) == 0 {
		bulletsB = []byte("[]")
	}
	idsB, _ := json.Marshal(item.EventIDs)
	if len(item.EventIDs) == 0 {
		idsB = []byte("[]")
	}
	bindingsB, _ := json.Marshal(item.Bindings)
	if len(item.Bindings) == 0 {
		bindingsB = []byte("[]")
	}
	item.UntrustedEvents = NormalizeUntrustedEventRefs(item.UntrustedEvents)
	item.ExternalLinks = mergeDigestExternalLinks(nil, item.ExternalLinks, itemTrusted)
	briefJSON, briefRev := marshalDigestBriefJSON(item.Brief)
	if _, err := tx.Exec(
		`INSERT INTO assistant_digest_items(id, category, suggested_channel, subject, trace_key, title, summary, bullets_json, event_ids_json, event_count, session_id, repo, severity, status, read_at, read_source, escalated_channel, escalated_topic_id, escalated_inbox_id, disposition_reason, trusted, reviewed_event_count, last_reviewed_at, hold_until, hold_count, defer_wait_for, defer_on_timeout, triage_note, briefing_message_id, briefing_group_key, briefing_group_label, briefing_urgency, briefing_expires_at, briefing_expiry_condition, briefing_line, briefing_suggested_action, briefing_next_check_at, briefing_check_count, briefing_state, priority_score, priority_reason, live_status, watch_condition, watch_max_checks, bindings_json, untrusted_events_json, external_links_json, triage_tier, first_unreviewed_at, settle_until, revision, reviewed_revision, brief_json, brief_revision, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.Category, item.SuggestedChannel, item.Subject, item.TraceKey, item.Title, item.Summary,
		string(bulletsB), string(idsB), item.EventCount, item.SessionID, item.Repo, item.Severity,
		item.Status, item.ReadAt, item.ReadSource, item.EscalatedChannel, item.EscalatedTopicID,
		item.EscalatedInboxID, item.DispositionReason, boolToSQLInt(itemTrusted), item.ReviewedEventCount,
		item.LastReviewedAt, item.HoldUntil, item.HoldCount, item.DeferWaitFor, item.DeferOnTimeout, item.TriageNote, item.BriefingMessageID,
		item.BriefingGroupKey, item.BriefingGroupLabel, item.BriefingUrgency, item.BriefingExpiresAt, item.BriefingExpiryCondition,
		item.BriefingLine, item.BriefingSuggestedAction, item.BriefingNextCheckAt, item.BriefingCheckCount, item.BriefingState,
		item.PriorityScore, item.PriorityReason, item.LiveStatus, item.WatchCondition, item.effectiveWatchMaxChecks(),
		string(bindingsB),
		marshalUntrustedEventsJSON(item.UntrustedEvents), marshalExternalLinksJSON(item.ExternalLinks), item.TriageTier, item.FirstUnreviewedAt, item.SettleUntil,
		item.Revision, item.ReviewedRevision, briefJSON, briefRev, item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return DigestItem{}, err
	}
	if _, rErr := insertDigestRawEventsTx(tx, item.ID, rawEvents); rErr != nil {
		return DigestItem{}, rErr
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return item, nil
}

// GetDigestItem loads a single digest item by ID.
func (s *Store) GetDigestItem(id string) (*DigestItem, error) {
	return getStoreRowByID(s, id, "digest item", `SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE id = ?`, scanDigestItem)
}

func buildDigestListWhere(opts DigestListOptions) (where []string, args []any) {
	st := strings.ToLower(strings.TrimSpace(opts.Status))
	if st == "" {
		st = DigestStatusOpen
	}
	switch st {
	case DigestStatusOpen, "unread":
		where = append(where, "read_at = '' AND status = 'open'")
	case DigestStatusNotified:
		where = append(where, "status = 'notified'")
	case DigestStatusInvestigating:
		where = append(where, "status = 'investigating'")
	case "escalated":
		where = append(where, "status IN ('notified', 'investigating')")
	case "read", "dismissed":
		where = append(where, "read_at != '' AND status != 'noise'")
	case DigestStatusHandled:
		where = append(where, "status = 'handled'")
	case DigestStatusNoise:
		where = append(where, "status = 'noise'")
	case "all":
	default:
		where = append(where, "status = ?")
		args = append(args, st)
	}
	if cat := strings.ToLower(strings.TrimSpace(opts.Category)); cat != "" {
		where = append(where, "category = ?")
		args = append(args, cat)
	}
	if ch := normalizeChannelIDValue(opts.Channel); ch != "" {
		where = append(where, "suggested_channel = ?")
		args = append(args, ch)
	}
	if before := strings.TrimSpace(opts.Before); before != "" {
		if ts, id, ok := strings.Cut(before, "|"); ok && ts != "" && id != "" {
			where = append(where, "(updated_at < ? OR (updated_at = ? AND id < ?))")
			args = append(args, ts, ts, id)
		} else {
			where = append(where, "updated_at < ?")
			args = append(args, before)
		}
	}
	return where, args
}

// ListDigestItemsPage returns cursor-paginated digest ledger items along with unread/read counts.
func (s *Store) ListDigestItemsPage(opts DigestListOptions) (DigestPage, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 25
	}
	if limit > 200 {
		limit = 200
	}
	where, args := buildDigestListWhere(opts)
	q := `SELECT ` + digestSelectCols + ` FROM assistant_digest_items`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := queryStoreRows(s, scanDigestItem, q, args...)
	if err != nil {
		return DigestPage{}, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	if rows == nil {
		rows = []DigestItem{}
	}
	var nextCursor string
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		nextCursor = last.UpdatedAt + "|" + last.ID
	}
	return DigestPage{
		Items:              rows,
		NextCursor:         nextCursor,
		HasMore:            hasMore,
		OpenCount:          s.CountOpenDigestItems(),
		NotifiedCount:      s.CountDigestItemsByStatus(DigestStatusNotified),
		InvestigatingCount: s.CountDigestItemsByStatus(DigestStatusInvestigating),
		HandledCount:       s.CountDigestItemsByStatus(DigestStatusHandled),
		NoiseCount:         s.CountDigestItemsByStatus(DigestStatusNoise),
	}, nil
}

// ListDigestItems returns digest items filtered by status (default unread; "all" includes all), category, and channel.
func (s *Store) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	page, err := s.ListDigestItemsPage(DigestListOptions{
		Status:   status,
		Category: category,
		Channel:  channel,
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// UpdateDigestItemStatus updates a digest item's status and escalation metadata.
func (s *Store) UpdateDigestItemStatus(id, status, escalatedCh, escalatedTopicID, nowISO string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	cur.Status = normalizeDigestStatus(cmp.Or(strings.TrimSpace(status), DigestStatusHandled))
	if escalatedCh != "" {
		cur.EscalatedChannel = normalizeDigestChannel(escalatedCh)
	}
	if escalatedTopicID != "" {
		cur.EscalatedTopicID = strings.TrimSpace(escalatedTopicID)
	}
	ts := cmp.Or(nowISO, registry.NowISO())
	isReadTransition := cur.Status != DigestStatusOpen
	if isReadTransition {
		if cur.ReadAt == "" {
			cur.ReadAt = ts
		}
		if (cur.Status == DigestStatusInvestigating || cur.Status == DigestStatusNotified) && (cur.ReadSource == "" || cur.ReadSource == "noise" || cur.ReadSource == "triage") {
			cur.ReadSource = "escalate"
		} else if cur.ReadSource == "" {
			cur.ReadSource = cur.Status
		}
	} else {
		cur.UpdatedAt = ts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isReadTransition && cur.Status != DigestStatusNoise {
		if _, err := s.db.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, '', 0, ?, ?)`,
			cur.ID, cur.ReadSource, cur.ReadAt,
		); err != nil {
			return DigestItem{}, err
		}
	}
	if _, err := s.db.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = ?, read_source = ?, escalated_channel = ?, escalated_topic_id = ?, updated_at = ? WHERE id = ?`,
		cur.Status, cur.ReadAt, cur.ReadSource, cur.EscalatedChannel, cur.EscalatedTopicID, cur.UpdatedAt, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

// MarkDigestItemRead records a read receipt and marks a digest item handled without changing updated_at.
func (s *Store) MarkDigestItemRead(id, source, nowISO string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	cleanSource := normalizeReceiptSource(source)
	ts := cmp.Or(nowISO, registry.NowISO())
	if cur.ReadAt == "" {
		cur.ReadAt = ts
	}
	if cur.ReadSource == "" {
		cur.ReadSource = cleanSource
	}
	if cur.Status == DigestStatusOpen {
		cur.Status = DigestStatusHandled
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
		 VALUES ('digest', ?, '', 0, ?, ?)`,
		cur.ID, cleanSource, cur.ReadAt,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = ?, read_source = ?, reviewed_revision = revision, reviewed_event_count = event_count WHERE id = ?`,
		cur.Status, cur.ReadAt, cur.ReadSource, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

func collectOpenDigestIDs(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query(`SELECT id FROM assistant_digest_items WHERE read_at = '' AND status = 'open'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr != nil {
			return nil, sErr
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, rErr
	}
	return ids, nil
}

// MarkAllDigestItemsRead records read receipts for all open digest items in one transaction.
func (s *Store) MarkAllDigestItemsRead(source, nowISO string) (int, []string, error) {
	cleanSource := normalizeReceiptSource(source)
	ts := cmp.Or(nowISO, registry.NowISO())

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	ids, err := collectOpenDigestIDs(tx)
	if err != nil {
		return 0, nil, err
	}
	if len(ids) == 0 {
		return 0, nil, nil
	}

	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
		 SELECT 'digest', id, '', 0, ?, ? FROM assistant_digest_items WHERE read_at = '' AND status = 'open'`,
		cleanSource, ts,
	); err != nil {
		return 0, nil, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items
		 SET status = CASE WHEN status = ? THEN ? ELSE status END,
		     read_at = ?,
		     read_source = CASE WHEN read_source = '' THEN ? ELSE read_source END,
		     reviewed_revision = revision,
		     reviewed_event_count = event_count
		 WHERE read_at = '' AND status = 'open'`,
		DigestStatusOpen, DigestStatusHandled, ts, cleanSource,
	); err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return len(ids), ids, nil
}

// MarkDigestItemUnread clears a digest item's read receipt so it surfaces again as open.
func (s *Store) MarkDigestItemUnread(id string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	if cur.Status != DigestStatusHandled && cur.Status != DigestStatusOpen {
		return DigestItem{}, newErr("only handled digest items can be marked open", http.StatusBadRequest)
	}
	cur.ReadAt = ""
	cur.ReadSource = ""
	cur.Status = DigestStatusOpen
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`DELETE FROM assistant_read_receipts WHERE kind = 'digest' AND item_id = ?`,
		cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = '', read_source = '', hold_until = '', defer_wait_for = '', defer_on_timeout = '' WHERE id = ?`,
		cur.Status, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

// CountOpenDigestItems returns the count of open digest items awaiting triage or review.
func (s *Store) CountOpenDigestItems() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE read_at = '' AND status = 'open'`).Scan(&n)
	return n
}

// CountDigestItemsByStatus returns the count of digest items matching status.
func (s *Store) CountDigestItemsByStatus(status string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE status = ?`, strings.ToLower(strings.TrimSpace(status))).Scan(&n)
	return n
}

// SetDigestEscalatedInbox records the inbox ID associated with an escalated digest item.
func (s *Store) SetDigestEscalatedInbox(id string, inboxID int64) error {
	if inboxID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_digest_items SET escalated_inbox_id = ? WHERE id = ?`, inboxID, id)
	return err
}

// BackfillDigestEscalatedTopic sets escalated_topic_id on digest items linked to inboxID when empty.
func (s *Store) BackfillDigestEscalatedTopic(inboxID int64, topicID string) error {
	cleanTopic := strings.TrimSpace(topicID)
	if inboxID <= 0 || cleanTopic == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_digest_items SET escalated_topic_id = ? WHERE escalated_inbox_id = ? AND escalated_topic_id = ''`,
		cleanTopic, inboxID,
	)
	return err
}
