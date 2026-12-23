package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

const briefingItemSelectCols = `
	id, channel_id, trace_key, category, archetype, rolling_key, subject, severity, trusted,
	group_key, group_label, state, urgency, priority_score, priority_reason,
	headline, summary, live_status, suggested_action, facts_json, open_loops_json,
	external_links_json, bindings_json, untrusted_events_json, watch_condition,
	next_check_at, check_count, watch_max_checks, snoozed_until, expires_at,
	expiry_reason, resolved_by, resolution_reason, resolved_at, briefing_message_id,
	worker_status, worker_step, worker_run_id, worker_updated_at, actions_taken_json, suggested_actions_json,
	created_at, updated_at`

// BriefingUpdatePatch specifies explicit rolling state updates applied by Triage onto an existing BriefingItem.
type BriefingUpdatePatch struct {
	ChannelID               string
	Archetype               string
	RollingKey              string
	Urgency                 string
	State                   string
	PriorityScore           int
	PriorityReason          string
	Headline                string
	Summary                 string
	LiveStatus              string
	SuggestedAction         string
	Facts                   []string
	ReplaceFacts            bool
	OpenLoops               []PacketOpenLoop
	ReplaceLoops            bool
	WatchCondition          string
	NextCheckAt             string
	WatchMaxChecks          int
	ExpiresAt               string
	ExternalLinks           []events.EventLink
	Bindings                []TopicBinding
	Trusted                 *bool
	UntrustedEvents         []UntrustedEventRef
	Severity                string
	GroupKey                string
	GroupLabel              string
	WorkerStatus            string
	WorkerStep              string
	WorkerRunID             string
	ActionsTaken            []BriefingActionTaken
	SuggestedActions        []BriefingSuggestedAction
	ReplaceSuggestedActions bool
}

func isLiveBriefingState(st string) bool {
	switch st {
	case BriefingStateActive, BriefingStateNeedsInput, BriefingStateWatching, BriefingStateSnoozed:
		return true
	default:
		return false
	}
}

func scanBriefingItem(scanner rowScanner) (BriefingItem, error) {
	var b BriefingItem
	var trustedInt int
	var factsJSON, loopsJSON, linksJSON, bindingsJSON, untrustedJSON, actionsTakenJSON, suggestedActionsJSON string
	err := scanner.Scan(
		&b.ID, &b.ChannelID, &b.TraceKey, &b.Category, &b.Archetype, &b.RollingKey, &b.Subject, &b.Severity, &trustedInt,
		&b.GroupKey, &b.GroupLabel, &b.State, &b.Urgency, &b.PriorityScore, &b.PriorityReason,
		&b.Headline, &b.Summary, &b.LiveStatus, &b.SuggestedAction, &factsJSON, &loopsJSON,
		&linksJSON, &bindingsJSON, &untrustedJSON, &b.WatchCondition,
		&b.NextCheckAt, &b.CheckCount, &b.WatchMaxChecks, &b.SnoozedUntil, &b.ExpiresAt,
		&b.ExpiryReason, &b.ResolvedBy, &b.ResolutionReason, &b.ResolvedAt, &b.BriefingMessageID,
		&b.WorkerStatus, &b.WorkerStep, &b.WorkerRunID, &b.WorkerUpdatedAt, &actionsTakenJSON, &suggestedActionsJSON,
		&b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return BriefingItem{}, err
	}
	b.Trusted = trustedInt != 0
	unmarshalJSONDefault(factsJSON, &b.Facts)
	unmarshalJSONDefault(loopsJSON, &b.OpenLoops)
	b.ExternalLinks = unmarshalExternalLinksJSON(linksJSON)
	unmarshalJSONDefault(bindingsJSON, &b.Bindings)
	b.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedJSON)
	unmarshalJSONDefault(actionsTakenJSON, &b.ActionsTaken)
	unmarshalJSONDefault(suggestedActionsJSON, &b.SuggestedActions)
	return b, nil
}

func extractSlackHeadlineChannel(headline string) string {
	_, after, ok := strings.Cut(headline, "#")
	if !ok {
		return ""
	}
	rest := after
	if sp := strings.IndexAny(rest, " \t("); sp > 0 {
		rest = rest[:sp]
	}
	return rest
}

func deriveNormalizedBriefingGroupLabelWithProfiles(item *BriefingItem, gk string, profiles []events.StreamProfile) string {
	gl := strings.TrimSpace(item.GroupLabel)
	if isPerItemTraceGroupKey(gl, item.TraceKey) {
		gl = ""
	}
	subjL := strings.ToLower(strings.TrimSpace(item.Subject))
	headL := strings.ToLower(strings.TrimSpace(item.Headline))
	if gl == "" || strings.EqualFold(gl, item.Category) || strings.EqualFold(gl, "general") || strings.EqualFold(gl, "other") {
		switch {
		case strings.HasPrefix(subjL, "vault:inbox/") || strings.HasPrefix(subjL, "inbox:") || strings.HasPrefix(headL, "inbox item needs review"):
			gl = "Inbox Review"
		case item.Category == "slack":
			gl = cmp.Or(resolveSlackBriefingLabel(item, gl), gl)
		}
	}
	if gl == "" || strings.EqualFold(gl, item.Category) {
		prof := MatchStreamProfileByCategory(cmp.Or(nonOtherCat(item.Category), gk, item.Category), profiles)
		if prof.Category != "other" && strings.TrimSpace(prof.GroupLabel) != "" {
			return prof.GroupLabel
		}
		return deriveCategoryGroupLabelWithProfiles(cmp.Or(nonOtherCat(item.Category), gk, item.Category), profiles)
	}
	return gl
}

func resolveSlackBriefingLabel(item *BriefingItem, gl string) string {
	for _, b := range item.Bindings {
		if b.Provider == "slack" && b.ChannelName != "" {
			return "Slack · #" + strings.TrimPrefix(b.ChannelName, "#")
		}
	}
	if ch := extractSlackHeadlineChannel(item.Headline); ch != "" {
		return "Slack · #" + ch
	}
	return gl
}

func nonOtherCat(cat string) string {
	c := strings.TrimSpace(cat)
	if c == "" || strings.EqualFold(c, "other") {
		return ""
	}
	return c
}

func normalizeBriefingGroupKeyAndLabelWithProfiles(item *BriefingItem, profiles []events.StreamProfile) {
	if item == nil {
		return
	}
	gk := strings.TrimSpace(item.GroupKey)
	if gk == "" {
		gk = cmp.Or(item.TraceKey, item.Subject, item.Category)
	}
	lowerGK := strings.ToLower(gk)
	if isPerItemTraceGroupKey(gk, item.TraceKey) {
		gk = sectionBucketForLegacyTraceGroup(lowerGK, strings.ToLower(strings.TrimSpace(item.Category)))
	} else if strings.HasPrefix(lowerGK, "conv:slack:") {
		if parts := strings.Split(lowerGK, ":"); len(parts) >= 5 {
			gk = strings.Join(parts[:4], ":")
		}
	}
	item.GroupKey = gk
	item.GroupLabel = deriveNormalizedBriefingGroupLabelWithProfiles(item, gk, profiles)
}

func normalizeBriefingGroupKeyAndLabel(item *BriefingItem) {
	normalizeBriefingGroupKeyAndLabelWithProfiles(item, nil)
}

// CreateBriefingItem inserts a durable Briefing status record and links its source Digest packet.
func (s *Store) CreateBriefingItem(item BriefingItem, digestID, role string) (BriefingItem, error) {
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	nowISO := cmp.Or(strings.TrimSpace(item.CreatedAt), registry.NowISO())
	if item.ID == "" {
		item.ID = "br-" + uuid.NewString()[:8]
	}
	item.ChannelID = normalizeDigestChannel(item.ChannelID)
	item.Category = cmp.Or(strings.ToLower(strings.TrimSpace(item.Category)), "other")
	if arch := events.NormalizeArchetype(item.Archetype); arch != "" {
		item.Archetype = arch
	} else {
		item.Archetype = MatchStreamProfileByCategory(item.Category, nil).Archetype
	}
	item.RollingKey = strings.ToLower(strings.TrimSpace(item.RollingKey))
	item.Severity = cmp.Or(strings.ToLower(strings.TrimSpace(item.Severity)), "info")
	item.State = cmp.Or(strings.ToLower(strings.TrimSpace(item.State)), BriefingStateActive)
	if strings.EqualFold(strings.TrimSpace(item.Urgency), "action") {
		item.Urgency = "action"
	} else {
		item.Urgency = "fyi"
	}
	normalizeBriefingGroupKeyAndLabel(&item)
	item.Headline = truncateText(cmp.Or(strings.TrimSpace(item.Headline), "Briefing Item"), 200)
	item.Summary = truncateText(strings.TrimSpace(item.Summary), 1600)
	item.LiveStatus = truncateText(strings.TrimSpace(item.LiveStatus), 200)
	item.SuggestedAction = truncateText(strings.TrimSpace(item.SuggestedAction), 240)
	if item.WatchMaxChecks <= 0 {
		item.WatchMaxChecks = DefaultTriageWatchMaxChecks
	}
	item.OpenLoops = dedupeOpenLoops(item.OpenLoops)
	item.CreatedAt = nowISO
	item.UpdatedAt = cmp.Or(strings.TrimSpace(item.UpdatedAt), nowISO)

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	item.ExternalLinks = dedupeBriefingExternalLinks(item.ExternalLinks, maxDigestExternalLinks)
	item.WatchCondition = polishBriefingWatchCondition(item.WatchCondition)
	item.LiveStatus = polishBriefingLiveStatus(item.LiveStatus)
	item.SuggestedAction = polishBriefingSuggestedAction(item.SuggestedAction)
	item.PriorityReason = polishBriefingPriorityReason(item.PriorityReason)
	if _, err := tx.Exec(
		`INSERT INTO assistant_briefing_items(
			id, channel_id, trace_key, category, archetype, rolling_key, subject, severity, trusted,
			group_key, group_label, state, urgency, priority_score, priority_reason,
			headline, summary, live_status, suggested_action, facts_json, open_loops_json,
			external_links_json, bindings_json, untrusted_events_json, watch_condition,
			next_check_at, check_count, watch_max_checks, snoozed_until, expires_at,
			expiry_reason, resolved_by, resolution_reason, resolved_at, briefing_message_id,
			worker_status, worker_step, worker_run_id, worker_updated_at, actions_taken_json, suggested_actions_json,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.ChannelID, item.TraceKey, item.Category, item.Archetype, item.RollingKey, item.Subject, item.Severity, boolToSQLInt(item.Trusted),
		item.GroupKey, item.GroupLabel, item.State, item.Urgency, item.PriorityScore, item.PriorityReason,
		item.Headline, item.Summary, item.LiveStatus, item.SuggestedAction,
		marshalDigestJSON(item.Facts, "[]"), marshalDigestJSON(item.OpenLoops, "[]"),
		marshalExternalLinksJSON(item.ExternalLinks), marshalDigestJSON(item.Bindings, "[]"),
		marshalUntrustedEventsJSON(item.UntrustedEvents), item.WatchCondition,
		item.NextCheckAt, item.CheckCount, item.WatchMaxChecks, item.SnoozedUntil, item.ExpiresAt,
		item.ExpiryReason, item.ResolvedBy, item.ResolutionReason, item.ResolvedAt, item.BriefingMessageID,
		cmp.Or(item.WorkerStatus, WorkerStatusIdle), item.WorkerStep, item.WorkerRunID, item.WorkerUpdatedAt,
		marshalDigestJSON(item.ActionsTaken, "[]"), marshalDigestJSON(item.SuggestedActions, "[]"),
		item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return BriefingItem{}, err
	}
	if cleanDigest := strings.TrimSpace(digestID); cleanDigest != "" {
		linkRole := cmp.Or(strings.TrimSpace(role), BriefingDigestRoleCreated)
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at) VALUES (?, ?, ?, ?)`,
			item.ID, cleanDigest, linkRole, nowISO,
		); err != nil {
			return BriefingItem{}, err
		}
		item.DigestCount = 1
	}
	if err := tx.Commit(); err != nil {
		return BriefingItem{}, err
	}
	return item, nil
}

// UpdateBriefingFromTriage merges rolling facts, open loops, status, and linked Digest onto an existing BriefingItem.
func (s *Store) UpdateBriefingFromTriage(id string, patch BriefingUpdatePatch, digestID, role string) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanID == "" {
		return BriefingItem{}, newErr("briefing id is required", http.StatusBadRequest)
	}
	nowISO := registry.NowISO()

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanBriefingItem(tx.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, err
	}

	applyBriefingTextAndPriorityPatch(&cur, patch)
	applyBriefingRollingContextPatch(&cur, patch)
	normalizeBriefingGroupKeyAndLabel(&cur)
	cur.UpdatedAt = nowISO

	if _, err := tx.Exec(
		`UPDATE assistant_briefing_items
		 SET channel_id = ?, archetype = ?, rolling_key = ?, severity = ?, trusted = ?, group_key = ?, group_label = ?,
		     state = ?, urgency = ?, priority_score = ?, priority_reason = ?,
		     headline = ?, summary = ?, live_status = ?, suggested_action = ?,
		     facts_json = ?, open_loops_json = ?, external_links_json = ?, bindings_json = ?,
		     untrusted_events_json = ?, watch_condition = ?, next_check_at = ?,
		     watch_max_checks = ?, expires_at = ?, worker_status = ?, worker_step = ?, worker_run_id = ?,
		     worker_updated_at = ?, actions_taken_json = ?, suggested_actions_json = ?, updated_at = ?
		 WHERE id = ?`,
		cur.ChannelID, cur.Archetype, cur.RollingKey, cur.Severity, boolToSQLInt(cur.Trusted), cur.GroupKey, cur.GroupLabel,
		cur.State, cur.Urgency, cur.PriorityScore, cur.PriorityReason,
		cur.Headline, cur.Summary, cur.LiveStatus, cur.SuggestedAction,
		marshalDigestJSON(cur.Facts, "[]"), marshalDigestJSON(cur.OpenLoops, "[]"),
		marshalExternalLinksJSON(cur.ExternalLinks), marshalDigestJSON(cur.Bindings, "[]"),
		marshalUntrustedEventsJSON(cur.UntrustedEvents), cur.WatchCondition, cur.NextCheckAt,
		cur.WatchMaxChecks, cur.ExpiresAt, cmp.Or(cur.WorkerStatus, WorkerStatusIdle), cur.WorkerStep, cur.WorkerRunID,
		cur.WorkerUpdatedAt, marshalDigestJSON(cur.ActionsTaken, "[]"), marshalDigestJSON(cur.SuggestedActions, "[]"), cur.UpdatedAt, cur.ID,
	); err != nil {
		return BriefingItem{}, err
	}
	if cleanDigest := strings.TrimSpace(digestID); cleanDigest != "" {
		linkRole := cmp.Or(strings.TrimSpace(role), BriefingDigestRoleUpdated)
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at) VALUES (?, ?, ?, ?)`,
			cur.ID, cleanDigest, linkRole, nowISO,
		); err != nil {
			return BriefingItem{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return BriefingItem{}, err
	}
	return cur, nil
}

// ResolveBriefingItem transitions a BriefingItem to resolved, dismissed, or expired and optionally links a resolving Digest.
func (s *Store) ResolveBriefingItem(id, newState, resolvedBy, reason, digestID string) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	switch newState {
	case BriefingStateResolved, BriefingStateDismissed, BriefingStateExpired:
	default:
		newState = BriefingStateResolved
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, resolved_by = ?, resolution_reason = ?, resolved_at = ?, snoozed_until = '', next_check_at = '', updated_at = ?
		 WHERE id = ?`,
		newState, strings.TrimSpace(resolvedBy), truncateText(strings.TrimSpace(reason), 240), nowISO, nowISO, cleanID,
	)
	if err != nil {
		return BriefingItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	if _, err := tx.Exec(`DELETE FROM assistant_session_owners WHERE owner_kind = ? AND owner_id = ?`, SessionOwnerKindBriefing, cleanID); err != nil {
		return BriefingItem{}, err
	}
	if cleanDigest := strings.TrimSpace(digestID); cleanDigest != "" {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at) VALUES (?, ?, ?, ?)`,
			cleanID, cleanDigest, BriefingDigestRoleResolved, nowISO,
		); err != nil {
			return BriefingItem{}, err
		}
	}
	cur, err := scanBriefingItem(tx.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	if err != nil {
		return BriefingItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return BriefingItem{}, err
	}
	return cur, nil
}

// SnoozeBriefingItem marks a BriefingItem as snoozed until snoozedUntilISO.
func (s *Store) SnoozeBriefingItem(id, snoozedUntilISO string) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_items SET state = ?, snoozed_until = ?, updated_at = ? WHERE id = ?`,
		BriefingStateSnoozed, strings.TrimSpace(snoozedUntilISO), nowISO, cleanID,
	)
	if err != nil {
		return BriefingItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	it, err := scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	return it, err
}

// UnsnoozeDueBriefingItems wakes snoozed Briefing items whose snoozed_until has passed.
func (s *Store) UnsnoozeDueBriefingItems(now time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	nowISO := formatTimerUTC(now.UTC())
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, snoozed_until = '', updated_at = ?
		 WHERE state = ? AND snoozed_until != '' AND snoozed_until <= ?`,
		BriefingStateActive, nowISO, BriefingStateSnoozed, nowISO,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// FindMatchingActiveBriefing returns the newest live BriefingItem sharing traceKey (or fallback category+subject).
func (s *Store) FindMatchingActiveBriefing(traceKey, category, subject string) (*BriefingItem, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanTrace := strings.TrimSpace(traceKey)
	cleanCat := strings.ToLower(strings.TrimSpace(category))
	cleanSubj := strings.TrimSpace(subject)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cleanTrace != "" {
		it, err := scanBriefingItem(s.db.QueryRow(
			`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')
			   AND LOWER(trace_key) = LOWER(?)
			 ORDER BY updated_at DESC, id DESC LIMIT 1`,
			cleanTrace,
		))
		if err == nil {
			return &it, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if cleanSubj != "" && !sharedSubject(cleanSubj) {
		it, err := scanBriefingItem(s.db.QueryRow(
			`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')
			   AND LOWER(category) = ? AND LOWER(subject) = LOWER(?)
			 ORDER BY updated_at DESC, id DESC LIMIT 1`,
			cleanCat, cleanSubj,
		))
		if err == nil {
			return &it, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return nil, nil
}

// FindRecentClosedBriefing returns the most recently closed BriefingItem for traceKey within priorDays.
func (s *Store) FindRecentClosedBriefing(traceKey string, withinDays int, now time.Time) (*BriefingItem, error) {
	cleanTrace := strings.TrimSpace(traceKey)
	if s == nil || s.db == nil || cleanTrace == "" || withinDays <= 0 {
		return nil, nil
	}
	cutoffISO := formatTimerUTC(now.UTC().AddDate(0, 0, -withinDays))
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := scanBriefingItem(s.db.QueryRow(
		`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items
		 WHERE state IN ('resolved', 'dismissed', 'expired')
		   AND LOWER(trace_key) = LOWER(?)
		   AND updated_at >= ?
		 ORDER BY updated_at DESC, id DESC LIMIT 1`,
		cleanTrace, cutoffISO,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// GetBriefingItem loads one BriefingItem by ID with digest count and linked topics.
func (s *Store) GetBriefingItem(id string) (*BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	it, err := scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	var cnt int
	if err == nil {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_briefing_digests WHERE briefing_id = ?`, cleanID).Scan(&cnt)
	}
	s.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	it.DigestCount = cnt
	if links, lErr := s.ListLinkedTopicsForBriefings([]string{it.ID}); lErr == nil {
		it.LinkedTopics = links[it.ID]
	}
	hydrated := []BriefingItem{it}
	s.hydrateBriefingTrackFields(hydrated)
	return &hydrated[0], nil
}

// ListBriefingDigests returns the chronological Digest timeline linked to one BriefingItem.
func (s *Store) ListBriefingDigests(briefingID string) ([]BriefingDigestLink, error) {
	cleanID := strings.TrimSpace(briefingID)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT bd.briefing_id, COALESCE(bd.track_id, ''), bd.digest_id, bd.role, bd.linked_at,
		        COALESCE(d.category, ''), COALESCE(d.trusted, 1),
		        COALESCE(d.title, ''), COALESCE(d.summary, ''), COALESCE(d.event_count, 0),
		        COALESCE(d.triage_outcome, ''), COALESCE(d.triage_actor, ''), COALESCE(d.triage_reason, ''),
		        COALESCE(d.packet_summary_json, ''), COALESCE(d.created_at, '')
		 FROM assistant_briefing_digests bd
		 LEFT JOIN assistant_digests d ON d.id = bd.digest_id
		 WHERE bd.briefing_id = ?
		 ORDER BY bd.linked_at ASC, bd.digest_id ASC`,
		cleanID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]BriefingDigestLink, 0)
	for rows.Next() {
		var link BriefingDigestLink
		var trustedInt int
		var summaryJSON string
		if err := rows.Scan(
			&link.BriefingID, &link.TrackID, &link.DigestID, &link.Role, &link.LinkedAt,
			&link.Category, &trustedInt,
			&link.Title, &link.Summary, &link.EventCount,
			&link.TriageOutcome, &link.TriageActor, &link.TriageReason,
			&summaryJSON, &link.CreatedAt,
		); err != nil {
			return nil, err
		}
		link.Trusted = trustedInt != 0
		if strings.TrimSpace(summaryJSON) != "" {
			var ps PacketSummary
			if json.Unmarshal([]byte(summaryJSON), &ps) == nil && ps.Headline != "" {
				link.PacketSummary = &ps
			}
		}
		out = append(out, link)
	}
	return out, rows.Err()
}

// ListLiveBriefingItems returns active, needs_input, watching, and snoozed Briefing items.
func (s *Store) ListLiveBriefingItems(channelID string) ([]BriefingItem, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanCh := strings.TrimSpace(channelID)
	s.mu.Lock()
	var (
		rows *sql.Rows
		err  error
	)
	if cleanCh != "" && cleanCh != "all" {
		rows, err = s.db.Query(
			`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')
			   AND channel_id = ?
			 ORDER BY CASE WHEN urgency = 'action' THEN 0 ELSE 1 END ASC, priority_score DESC, updated_at DESC`,
			cleanCh,
		)
	} else {
		rows, err = s.db.Query(
			`SELECT ` + briefingItemSelectCols + ` FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')
			 ORDER BY CASE WHEN urgency = 'action' THEN 0 ELSE 1 END ASC, priority_score DESC, updated_at DESC`,
		)
	}
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	items := make([]BriefingItem, 0)
	ids := make([]string, 0)
	for rows.Next() {
		it, sErr := scanBriefingItem(rows)
		if sErr != nil {
			_ = rows.Close()
			s.mu.Unlock()
			return nil, sErr
		}
		normalizeBriefingGroupKeyAndLabel(&it)
		items = append(items, it)
		ids = append(ids, it.ID)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	for i := range items {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_briefing_digests WHERE briefing_id = ?`, items[i].ID).Scan(&items[i].DigestCount)
	}
	s.mu.Unlock()

	if len(ids) > 0 {
		if links, lErr := s.ListLinkedTopicsForBriefings(ids); lErr == nil {
			for i := range items {
				items[i].LinkedTopics = links[items[i].ID]
			}
		}
		s.hydrateBriefingTrackFields(items)
	}
	return items, nil
}

// ListRecentlyClearedBriefings returns recently resolved, dismissed, or expired items.
func (s *Store) ListRecentlyClearedBriefings(limit int) ([]LiveBriefingClearedItem, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, category, channel_id, state, headline, resolution_reason, resolved_by, resolved_at
		 FROM assistant_briefing_items
		 WHERE state IN ('resolved', 'dismissed', 'expired') AND resolved_at != ''
		   AND resolution_reason NOT LIKE 'merged_into:%'
		 ORDER BY resolved_at DESC, id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]LiveBriefingClearedItem, 0)
	for rows.Next() {
		var c LiveBriefingClearedItem
		if err := rows.Scan(&c.ID, &c.Category, &c.ChannelID, &c.State, &c.Headline, &c.ResolutionReason, &c.ResolvedBy, &c.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListDueWatchingBriefings returns watching Briefing items due for verification before max checks.
func (s *Store) ListDueWatchingBriefings(now time.Time, limit int) ([]BriefingItem, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	nowISO := formatTimerUTC(now.UTC())
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items
		 WHERE state = ? AND next_check_at != '' AND next_check_at <= ? AND check_count < watch_max_checks
		 ORDER BY next_check_at ASC, id ASC LIMIT ?`,
		BriefingStateWatching, nowISO, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]BriefingItem, 0)
	for rows.Next() {
		it, sErr := scanBriefingItem(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AdvanceBriefingWatchCheck bumps check_count and schedules the next check or expires the watch.
func (s *Store) AdvanceBriefingWatchCheck(id, nextCheckAtISO, nowISO string, expire bool) error {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	if expire {
		_, err := s.db.Exec(
			`UPDATE assistant_briefing_items
			 SET state = ?, expiry_reason = 'watch_max_checks_reached', resolved_by = 'triage_watch', resolved_at = ?, next_check_at = '', check_count = check_count + 1, updated_at = ?
			 WHERE id = ?`,
			BriefingStateExpired, ts, ts, cleanID,
		)
		if err != nil {
			return err
		}
		_, err = s.db.Exec(`DELETE FROM assistant_session_owners WHERE owner_kind = ? AND owner_id = ?`, SessionOwnerKindBriefing, cleanID)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET check_count = check_count + 1, next_check_at = ?, updated_at = ?
		 WHERE id = ?`,
		nextCheckAtISO, ts, cleanID,
	)
	return err
}

// CountActiveBriefingItems counts live Briefing items across all channels (or one channel).
func (s *Store) CountActiveBriefingItems(channelID string) int {
	if s == nil || s.db == nil {
		return 0
	}
	cleanCh := strings.TrimSpace(channelID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	if cleanCh != "" && cleanCh != "all" {
		_ = s.db.QueryRow(
			`SELECT COUNT(*) FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed') AND channel_id = ?`,
			cleanCh,
		).Scan(&n)
	} else {
		_ = s.db.QueryRow(
			`SELECT COUNT(*) FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')`,
		).Scan(&n)
	}
	return n
}

// ExpireAndCapBriefingBoard expires past-TTL FYI items and enforces the visible board cap.
func (s *Store) ExpireAndCapBriefingBoard(now time.Time, maxItems int, overflowMode string) (int, int, error) {
	if s == nil || s.db == nil {
		return 0, 0, nil
	}
	nowISO := formatTimerUTC(now.UTC())
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, expiry_reason = 'fyi_ttl_expired', resolved_by = 'triage_lifecycle', resolved_at = ?, updated_at = ?
		 WHERE state IN ('active', 'watching') AND urgency IN ('fyi', 'low') AND expires_at != '' AND expires_at <= ?
		   AND NOT EXISTS (
		     SELECT 1 FROM assistant_briefing_topics bt
		     JOIN assistant_topics t ON t.id = bt.topic_id
		     WHERE bt.briefing_id = assistant_briefing_items.id AND t.status = 'ongoing'
		   )`,
		BriefingStateExpired, nowISO, nowISO, nowISO,
	)
	if err != nil {
		return 0, 0, err
	}
	expCnt, _ := res.RowsAffected()

	overflowCnt := 0
	if maxItems > 0 {
		var totalLive int
		_ = s.db.QueryRow(
			`SELECT COUNT(*) FROM assistant_briefing_items
			 WHERE state IN ('active', 'needs_input', 'watching', 'snoozed')`,
		).Scan(&totalLive)
		excess := totalLive - maxItems
		if excess > 0 {
			dropIDs := s.queryOverflowBriefingDropIDsLocked(excess)
			reason := "board_overflow_collapsed"
			if overflowMode == BoardOverflowDropOldest {
				reason = "board_overflow_dropped"
			}
			for _, did := range dropIDs {
				if _, uErr := s.db.Exec(
					`UPDATE assistant_briefing_items
					 SET state = ?, expiry_reason = ?, resolved_by = 'triage_lifecycle', resolved_at = ?, updated_at = ?
					 WHERE id = ?`,
					BriefingStateExpired, reason, nowISO, nowISO, did,
				); uErr == nil {
					overflowCnt++
				}
			}
		}
	}
	_, _ = s.db.Exec(
		`DELETE FROM assistant_session_owners
		 WHERE owner_kind = ?
		   AND owner_id IN (SELECT id FROM assistant_briefing_items WHERE state = ?)`,
		SessionOwnerKindBriefing, BriefingStateExpired,
	)
	return int(expCnt), overflowCnt, nil
}

// PruneOldBriefings removes closed Briefing items older than retainDays and orphaned topic/digest links.
func (s *Store) PruneOldBriefings(now time.Time, retainDays int) (int64, error) {
	if s == nil || s.db == nil || retainDays <= 0 {
		return 0, nil
	}
	cutoffISO := formatTimerUTC(now.UTC().AddDate(0, 0, -retainDays))
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`DELETE FROM assistant_briefing_items WHERE state IN ('resolved', 'dismissed', 'expired') AND updated_at < ?`,
		cutoffISO,
	)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	_, _ = s.db.Exec(`DELETE FROM assistant_briefing_digests WHERE briefing_id NOT IN (SELECT id FROM assistant_briefing_items)`)
	_, _ = s.db.Exec(`DELETE FROM assistant_briefing_topics WHERE briefing_id NOT IN (SELECT id FROM assistant_briefing_items)`)
	_, _ = s.db.Exec(`DELETE FROM assistant_briefing_tracks WHERE briefing_id NOT IN (SELECT id FROM assistant_briefing_items)`)
	_, _ = s.db.Exec(`DELETE FROM assistant_briefing_keys WHERE briefing_id NOT IN (SELECT id FROM assistant_briefing_items)`)
	_, _ = s.db.Exec(`DELETE FROM assistant_briefing_link_suggestions WHERE source_briefing_id NOT IN (SELECT id FROM assistant_briefing_items) OR target_briefing_id NOT IN (SELECT id FROM assistant_briefing_items)`)
	return deleted, nil
}

func mergeOpenLoops(existing, added []PacketOpenLoop) []PacketOpenLoop {
	if len(added) == 0 {
		return dedupeOpenLoops(existing)
	}
	combined := make([]PacketOpenLoop, 0, len(existing)+len(added))
	combined = append(combined, existing...)
	combined = append(combined, added...)
	return dedupeOpenLoops(combined)
}

func applyBriefingTextAndPriorityPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if patch.ChannelID != "" {
		cur.ChannelID = normalizeDigestChannel(patch.ChannelID)
	}
	if arch := events.NormalizeArchetype(patch.Archetype); arch != "" {
		cur.Archetype = arch
	}
	if rk := strings.ToLower(strings.TrimSpace(patch.RollingKey)); rk != "" {
		cur.RollingKey = rk
	}
	if patch.Urgency != "" {
		switch strings.ToLower(strings.TrimSpace(patch.Urgency)) {
		case "action":
			cur.Urgency = "action"
		case "low":
			cur.Urgency = "low"
		default:
			if cur.Urgency == "" {
				cur.Urgency = "fyi"
			}
		}
	}
	if patch.State != "" {
		cur.State = strings.ToLower(strings.TrimSpace(patch.State))
	}
	if patch.PriorityScore > 0 {
		cur.PriorityScore = patch.PriorityScore
	}
	if patch.PriorityReason != "" {
		cur.PriorityReason = polishBriefingPriorityReason(patch.PriorityReason)
	}
	if patch.Headline != "" {
		cur.Headline = polishBriefingHeadline(patch.Headline)
	}
	if patch.Summary != "" {
		cur.Summary = polishBriefingSummary(patch.Summary, cur.Headline)
	}
	if patch.LiveStatus != "" {
		cur.LiveStatus = polishBriefingLiveStatus(patch.LiveStatus)
	}
	if patch.SuggestedAction != "" {
		cur.SuggestedAction = polishBriefingSuggestedAction(patch.SuggestedAction)
	}
	if patch.Severity != "" {
		cur.Severity = higherSeverity(cur.Severity, patch.Severity)
	}
	if patch.GroupKey != "" {
		cur.GroupKey = patch.GroupKey
	}
	if patch.GroupLabel != "" {
		cur.GroupLabel = patch.GroupLabel
	}
}

func applyBriefingRollingContextPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if patch.ReplaceFacts {
		cur.Facts = append([]string(nil), patch.Facts...)
	} else if len(patch.Facts) > 0 {
		for _, f := range patch.Facts {
			cur.Facts = appendUniqueBriefingFact(cur.Facts, f)
		}
		if len(cur.Facts) > 12 {
			cur.Facts = cur.Facts[len(cur.Facts)-12:]
		}
	}
	if patch.ReplaceLoops {
		cur.OpenLoops = dedupeOpenLoops(patch.OpenLoops)
	} else if len(patch.OpenLoops) > 0 {
		cur.OpenLoops = mergeOpenLoops(cur.OpenLoops, patch.OpenLoops)
	}
	switch {
	case patch.WatchCondition != "":
		cur.WatchCondition = polishBriefingWatchCondition(patch.WatchCondition)
	case cur.State != BriefingStateWatching:
		cur.WatchCondition = ""
	case cur.WatchCondition != "":
		cur.WatchCondition = polishBriefingWatchCondition(cur.WatchCondition)
	}
	applyBriefingWorkerAndActionPatch(cur, patch)
	if patch.NextCheckAt != "" {
		cur.NextCheckAt = patch.NextCheckAt
	}
	if patch.WatchMaxChecks > 0 {
		cur.WatchMaxChecks = patch.WatchMaxChecks
	}
	if patch.ExpiresAt != "" {
		cur.ExpiresAt = patch.ExpiresAt
	}
	if len(patch.ExternalLinks) > 0 {
		cur.ExternalLinks = dedupeBriefingExternalLinks(append(cur.ExternalLinks, patch.ExternalLinks...), maxDigestExternalLinks)
	}
	if len(patch.Bindings) > 0 {
		cur.Bindings = mergeDigestBindings(cur.Bindings, patch.Bindings)
	}
	if patch.Trusted != nil && !*patch.Trusted {
		cur.Trusted = false
	}
	if len(patch.UntrustedEvents) > 0 {
		cur.UntrustedEvents = NormalizeUntrustedEventRefs(append(cur.UntrustedEvents, patch.UntrustedEvents...))
	}
}

func (s *Store) queryOverflowBriefingDropIDsLocked(excess int) []string {
	rows, err := s.db.Query(
		`SELECT id FROM assistant_briefing_items
		 WHERE state IN ('active', 'watching') AND urgency IN ('fyi', 'low')
		   AND NOT EXISTS (
		     SELECT 1 FROM assistant_briefing_topics bt
		     JOIN assistant_topics t ON t.id = bt.topic_id
		     WHERE bt.briefing_id = assistant_briefing_items.id AND t.status = 'ongoing'
		   )
		 ORDER BY CASE WHEN urgency = 'low' THEN 0 ELSE 1 END ASC, priority_score ASC, updated_at ASC LIMIT ?`,
		excess,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var dropIDs []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			dropIDs = append(dropIDs, id)
		}
	}
	if rows.Err() != nil {
		return dropIDs
	}
	return dropIDs
}
