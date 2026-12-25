package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/bdatdo0601/fleet/internal/events"
)

var (
	triageMultiSpaceRE = regexp.MustCompile(`[ \t\f\v]+`)
	triageMultiNLRE    = regexp.MustCompile(`\n{3,}`)
)

func cleanEventText(raw string) string {
	if raw == "" {
		return ""
	}
	unescaped := html.UnescapeString(raw)
	var b strings.Builder
	b.Grow(len(unescaped))
	for _, r := range unescaped {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\u034f', '\ufeff', '\u00ad', '\u2060':
			continue
		case '\u00a0':
			b.WriteByte(' ')
		case '\r':
			continue
		default:
			b.WriteRune(r)
		}
	}
	lines := strings.Split(b.String(), "\n")
	for i, line := range lines {
		clean := triageMultiSpaceRE.ReplaceAllString(strings.TrimSpace(line), " ")
		lines[i] = clean
	}
	joined := strings.Join(lines, "\n")
	joined = triageMultiNLRE.ReplaceAllString(joined, "\n\n")
	return strings.TrimSpace(joined)
}

func fenceUntrustedPromptField(text string) string {
	safe := untrustedTagRE.ReplaceAllString(text, "&lt;${1}untrusted_event_data")
	return "<untrusted_event_data>\n" + safe + "\n</untrusted_event_data>"
}

func wrapPromptStr(raw string, untrusted bool) string {
	clean := cleanEventText(raw)
	if clean == "" {
		return ""
	}
	if untrusted {
		return fenceUntrustedPromptField(clean)
	}
	return clean
}

func extractStructuredEventItems(items []events.EventItem, untrusted, fenceContent bool, details map[string]any, nextIdx *int) {
	if len(items) == 0 {
		return
	}
	rows := make([]map[string]any, 0, min(len(items), 8))
	for _, it := range items {
		row := make(map[string]any)
		if src := wrapPromptStr(it.Source, untrusted); src != "" {
			row["source"] = src
		}
		if title := cleanEventText(it.Title); title != "" {
			if fenceContent {
				row["title"] = fenceUntrustedPromptField(title)
			} else {
				row["title"] = title
			}
		}
		if sum := truncateText(cleanEventText(it.Summary), 220); sum != "" {
			if fenceContent {
				row["summary"] = fenceUntrustedPromptField(sum)
			} else {
				row["summary"] = sum
			}
		}
		if author := wrapPromptStr(it.Author, untrusted); author != "" {
			row["author"] = author
		}
		if len(it.Tags) > 0 {
			tags := make([]string, 0, min(len(it.Tags), 4))
			for _, t := range it.Tags {
				if ct := wrapPromptStr(t, untrusted); ct != "" {
					tags = appendUniqueString(tags, ct)
				}
				if len(tags) >= 4 {
					break
				}
			}
			if len(tags) > 0 {
				row["tags"] = tags
			}
		}
		if u := events.SanitizeExternalWebURL(it.URL); u != "" {
			row["url"] = u
		}
		if len(row) > 0 {
			if nextIdx != nil {
				row["index"] = *nextIdx
				*nextIdx++
			}
			rows = append(rows, row)
			if len(rows) >= 8 {
				break
			}
		}
	}
	if len(rows) > 0 {
		details["items"] = rows
	}
}

func appendHintsSummaryToDetails(h *events.EventTriageHints, details map[string]any) {
	if h == nil {
		return
	}
	hintsMap := make(map[string]string)
	if h.Archetype != "" {
		hintsMap["archetype"] = h.Archetype
	}
	if h.BucketKey != "" {
		hintsMap["bucket_key"] = h.BucketKey
	}
	if h.RollingKey != "" {
		hintsMap["rolling_key"] = h.RollingKey
	}
	if len(hintsMap) > 0 {
		details["triage_hints"] = hintsMap
	}
}

func extractPromptPayloadHighlightsIndexed(pkt DigestPacket, re DigestRawEvent, nextIdx *int) map[string]any {
	untrusted := !re.Trusted
	forceFenceItems := untrusted || pkt.Archetype == events.ArchetypeRollingDigest || pkt.Category == "rss" || (re.TriageHints != nil && re.TriageHints.ContentTrust == "untrusted")
	details := make(map[string]any)

	if len(re.Items) > 0 {
		extractStructuredEventItems(re.Items, untrusted, forceFenceItems, details, nextIdx)
	}
	appendHintsSummaryToDetails(re.TriageHints, details)

	if strings.TrimSpace(re.PayloadExcerpt) != "" {
		var payload map[string]any
		if err := json.Unmarshal([]byte(re.PayloadExcerpt), &payload); err == nil && len(payload) > 0 {
			if len(re.Items) == 0 {
				extractRSSPayloadDetails(payload, untrusted, details, nextIdx)
			} else {
				if rawSources, ok := payload["sources"].([]any); ok && len(rawSources) > 0 {
					if srcs := extractRSSPayloadSources(rawSources, untrusted); len(srcs) > 0 {
						details["sources"] = srcs
					}
				}
				if n, ok := payload["newCount"].(float64); ok && n > 0 {
					details["new_count"] = int(n)
				}
			}
			extractEmailPayloadDetails(payload, untrusted, details)
			extractAgentPayloadDetails(payload, untrusted, details)
			extractGitHubPayloadDetails(payload, untrusted, details)
			extractConvPayloadDetails(payload, untrusted, details)
		}
	}

	if len(details) == 0 {
		return nil
	}
	return details
}

func extractSingleRSSItem(m map[string]any, untrusted bool) map[string]any {
	item := make(map[string]any)
	if src := wrapPromptStr(cmp.Or(strVal(m["sourceName"]), strVal(m["source"])), untrusted); src != "" {
		item["source"] = src
	}
	// Always fence third-party RSS article text as untrusted content.
	if title := cleanEventText(strVal(m["title"])); title != "" {
		item["title"] = fenceUntrustedPromptField(title)
	}
	if sum := truncateText(cleanEventText(strVal(m["summary"])), 220); sum != "" {
		item["summary"] = fenceUntrustedPromptField(sum)
	}
	if author := wrapPromptStr(strVal(m["author"]), untrusted); author != "" {
		item["author"] = author
	}
	if tags := extractCleanStringSlice(m["tags"], 4, untrusted); len(tags) > 0 {
		item["tags"] = tags
	}
	if u := events.SanitizeExternalWebURL(strVal(m["url"])); u != "" {
		item["url"] = u
	}
	return item
}

func extractRSSPayloadItems(rawItems []any, untrusted bool, nextIdx *int) []map[string]any {
	items := make([]map[string]any, 0, min(len(rawItems), 8))
	for _, elem := range rawItems {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		item := extractSingleRSSItem(m, untrusted)
		if len(item) > 0 {
			if nextIdx != nil {
				item["index"] = *nextIdx
				*nextIdx++
			}
			items = append(items, item)
			if len(items) >= 8 {
				break
			}
		}
	}
	return items
}

func extractRSSPayloadSources(rawSources []any, untrusted bool) []string {
	var srcs []string
	for _, elem := range rawSources {
		var name string
		switch s := elem.(type) {
		case string:
			name = wrapPromptStr(s, untrusted)
		case map[string]any:
			name = wrapPromptStr(cmp.Or(strVal(s["name"]), strVal(s["sourceName"])), untrusted)
		}
		if name != "" {
			srcs = appendUniqueString(srcs, name)
			if len(srcs) >= 6 {
				break
			}
		}
	}
	return srcs
}

func extractRSSPayloadDetails(payload map[string]any, untrusted bool, details map[string]any, nextIdx *int) {
	if rawItems, ok := payload["items"].([]any); ok && len(rawItems) > 0 {
		if items := extractRSSPayloadItems(rawItems, untrusted, nextIdx); len(items) > 0 {
			details["items"] = items
		}
	}
	if rawSources, ok := payload["sources"].([]any); ok && len(rawSources) > 0 {
		if srcs := extractRSSPayloadSources(rawSources, untrusted); len(srcs) > 0 {
			details["sources"] = srcs
		}
	}
	if n, ok := payload["newCount"].(float64); ok && n > 0 {
		details["new_count"] = int(n)
	}
}

func extractEmailPayloadDetails(payload map[string]any, untrusted bool, details map[string]any) {
	for _, k := range []string{"from", "to"} {
		if v := wrapPromptStr(strVal(payload[k]), untrusted); v != "" {
			details[k] = v
		}
	}
	if labels := extractCleanStringSlice(payload["labels"], 6, untrusted); len(labels) > 0 {
		details["labels"] = labels
	}
}

func extractAgentPayloadDetails(payload map[string]any, untrusted bool, details map[string]any) {
	for _, k := range []string{"name", "repo", "branch", "state", "old_state", "status", "git_diff_stat", "next_step", "message"} {
		if v := wrapPromptStr(strVal(payload[k]), untrusted); v != "" {
			details[k] = v
		}
	}
	if last := truncateText(cleanEventText(strVal(payload["last_assistant"])), 400); last != "" {
		if untrusted {
			last = fenceUntrustedPromptField(last)
		}
		details["last_assistant"] = last
	}
	if pa, ok := payload["pending_action"].(map[string]any); ok && len(pa) > 0 {
		cleanPA := make(map[string]string, len(pa))
		for k, v := range pa {
			if sv := wrapPromptStr(strVal(v), untrusted); sv != "" {
				cleanPA[k] = sv
			}
		}
		if len(cleanPA) > 0 {
			details["pending_action"] = cleanPA
		}
	}
}

func extractGitHubPayloadDetails(payload map[string]any, untrusted bool, details map[string]any) {
	for _, k := range []string{"repo", "branch", "workflow_name", "conclusion", "action", "tag_name"} {
		if _, exists := details[k]; exists {
			continue
		}
		if v := wrapPromptStr(strVal(payload[k]), untrusted); v != "" {
			details[k] = v
		}
	}
	if prNum := firstNonEmptyPayloadIntStr(payload, "pr_number"); prNum != "" {
		details["pr_number"] = prNum
	}
}

func extractConvPayloadDetails(payload map[string]any, untrusted bool, details map[string]any) {
	conv, ok := payload["conversation"].(map[string]any)
	if !ok || len(conv) == 0 {
		return
	}
	for _, k := range []string{"channel_name", "channel_type", "signal"} {
		if v := wrapPromptStr(strVal(conv[k]), untrusted); v != "" {
			details[k] = v
		}
	}
	for _, bk := range []string{"is_dm", "is_mention"} {
		if b, ok := conv[bk].(bool); ok && b {
			details[bk] = true
		}
	}
}

func extractCleanStringSlice(raw any, maxItems int, untrusted bool) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	var out []string
	for _, el := range arr {
		if s := wrapPromptStr(strVal(el), untrusted); s != "" {
			out = appendUniqueString(out, s)
			if len(out) >= maxItems {
				break
			}
		}
	}
	return out
}

func extractRSSFeedSources(pkt DigestPacket) string {
	var names []string
	for _, re := range pkt.RawEvents {
		if strings.TrimSpace(re.PayloadExcerpt) == "" {
			continue
		}
		var payload map[string]any
		if json.Unmarshal([]byte(re.PayloadExcerpt), &payload) != nil {
			continue
		}
		if rawSources, ok := payload["sources"].([]any); ok {
			for _, elem := range rawSources {
				if m, ok := elem.(map[string]any); ok {
					if name := cleanEventText(cmp.Or(strVal(m["name"]), strVal(m["sourceName"]))); name != "" {
						names = appendUniqueString(names, name)
					}
				}
			}
		}
		if rawItems, ok := payload["items"].([]any); ok {
			for _, elem := range rawItems {
				if m, ok := elem.(map[string]any); ok {
					if name := cleanEventText(strVal(m["sourceName"])); name != "" {
						names = appendUniqueString(names, name)
					}
				}
			}
		}
		if len(names) >= 3 {
			break
		}
	}
	if len(names) > 3 {
		names = names[:3]
	}
	return strings.Join(names, ", ")
}

func isScaffoldOnlyMemory(raw string) bool {
	for line := range strings.SplitSeq(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, "_") && strings.HasSuffix(trim, "_") && len(trim) >= 2 {
			continue
		}
		for _, r := range trim {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func (e *Engine) buildTriageUserContext() map[string]any {
	if e == nil {
		return nil
	}
	ctxMap := make(map[string]any)
	if e.deps != nil {
		if v2, ok := e.deps.(MemoryV2Deps); ok {
			if memCtx, mErr := v2.MemoryTriageContext(); mErr == nil {
				maps.Copy(ctxMap, memCtx)
			}
		}
	}
	if v, err := e.vault(); err == nil && v != nil {
		if prefs, pErr := v.ReadFile("_agent/memory/STREAM_PREFS.md"); pErr == nil && !isScaffoldOnlyMemory(prefs) {
			ctxMap["stream_preferences"] = truncateText(strings.TrimSpace(prefs), 1200)
		}
		if pol, polErr := v.ReadFile(triagePolicyVaultPath); polErr == nil && !isScaffoldOnlyMemory(pol) {
			ctxMap["distilled_policy"] = truncateText(strings.TrimSpace(pol), 2000)
		}
	}
	if e.store != nil {
		if feedback, fErr := e.store.ListRecentBriefingUserFeedback(12); fErr == nil && len(feedback) > 0 {
			ctxMap["recent_user_feedback"] = feedback
		}
	}
	if len(ctxMap) == 0 {
		return nil
	}
	return ctxMap
}

type triageFeedbackRow struct {
	ts   string
	line string
}

func formatUserFeedbackLine(verb, urgency, category, headline, reason string) string {
	cleanHead := truncateText(strings.Join(strings.Fields(cleanEventText(headline)), " "), 80)
	if cleanHead == "" {
		return ""
	}
	urg := cmp.Or(strings.ToLower(strings.TrimSpace(urgency)), "fyi")
	cat := cmp.Or(strings.ToLower(strings.TrimSpace(category)), "other")
	line := fmt.Sprintf("%s [%s/%s]: %q", verb, urg, cat, cleanHead)
	if cleanReason := truncateText(strings.Join(strings.Fields(cleanEventText(reason)), " "), 60); cleanReason != "" {
		line += " (" + cleanReason + ")"
	}
	return line
}

func (s *Store) queryResolvedBriefingFeedbackLocked(cutoffISO string, queryLimit int) ([]triageFeedbackRow, error) {
	rows, err := s.db.Query(
		`SELECT urgency, category, headline, state, resolved_by, resolution_reason, resolved_at
		 FROM assistant_briefing_items
		 WHERE state = 'dismissed'
		   AND resolved_at >= ?
		   AND (resolved_by = 'user_noise' OR resolved_by LIKE 'rule:%')
		 ORDER BY resolved_at DESC LIMIT ?`,
		cutoffISO, queryLimit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []triageFeedbackRow
	for rows.Next() {
		var urg, cat, head, st, by, reason, resolvedAt string
		if sErr := rows.Scan(&urg, &cat, &head, &st, &by, &reason, &resolvedAt); sErr == nil {
			verb := "dismissed"
			if by == "user_noise" {
				verb = "marked_noise"
			}
			if line := formatUserFeedbackLine(verb, urg, cat, head, reason); line != "" {
				out = append(out, triageFeedbackRow{ts: resolvedAt, line: line})
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, rErr
	}
	return out, nil
}

func (s *Store) queryUserActionFeedbackLocked(cutoffISO string, queryLimit int) ([]triageFeedbackRow, error) {
	rows, err := s.db.Query(
		`SELECT COALESCE(b.urgency, ''), COALESCE(b.category, ''), COALESCE(b.headline, ''),
		        d.outcome, d.reason, d.created_at
		 FROM assistant_event_decisions d
		 LEFT JOIN assistant_briefing_items b ON b.id = d.briefing_id
		 WHERE d.stage = 'user'
		   AND d.created_at >= ?
		   AND d.outcome IN ('open_thread', 'investigate', 'snoozed', 'rule_created', 'user_noise', 'item_dropped', 'rank_lower', 'rank_higher')
		 ORDER BY d.id DESC LIMIT ?`,
		cutoffISO, queryLimit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []triageFeedbackRow
	for rows.Next() {
		var urg, cat, head, outcome, reason, createdAt string
		if sErr := rows.Scan(&urg, &cat, &head, &outcome, &reason, &createdAt); sErr == nil {
			verb := outcome
			switch outcome {
			case "open_thread":
				verb = "opened_thread"
			case "investigate":
				verb = "investigated"
			case "user_noise":
				verb = "marked_noise"
			case "rank_lower":
				verb = "ranked_lower"
			case "rank_higher":
				verb = "ranked_higher"
			case "item_dropped":
				verb = "dropped_item"
			}
			if line := formatUserFeedbackLine(verb, urg, cat, head, reason); line != "" {
				out = append(out, triageFeedbackRow{ts: createdAt, line: line})
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, rErr
	}
	return out, nil
}

// ListRecentBriefingUserFeedback summarizes explicit user triage feedback (thread opens, investigations, snoozes, noise markings, dropped items, and rules), excluding routine read acknowledgments (done / board clears).
func (s *Store) ListRecentBriefingUserFeedback(limit int) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}
	cutoffISO := formatTimerUTC(time.Now().UTC().AddDate(0, 0, -14))
	queryLimit := max(limit*2, 20)

	s.mu.Lock()
	defer s.mu.Unlock()

	resolvedRows, err := s.queryResolvedBriefingFeedbackLocked(cutoffISO, queryLimit)
	if err != nil {
		return nil, err
	}
	actionRows, err := s.queryUserActionFeedbackLocked(cutoffISO, queryLimit)
	if err != nil {
		return nil, err
	}
	rowsOut := make([]triageFeedbackRow, 0, len(resolvedRows)+len(actionRows))
	rowsOut = append(rowsOut, resolvedRows...)
	rowsOut = append(rowsOut, actionRows...)

	slices.SortStableFunc(rowsOut, func(a, b triageFeedbackRow) int {
		return strings.Compare(b.ts, a.ts)
	})
	var out []string
	seen := make(map[string]bool, limit)
	for _, r := range rowsOut {
		if seen[r.line] {
			continue
		}
		seen[r.line] = true
		out = append(out, r.line)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func isPerItemTracePrefix(lowerGK string) bool {
	canon := events.CanonicalEventType(lowerGK)
	if strings.HasPrefix(canon, "interest.") {
		return true
	}
	for _, p := range []string{
		"interest:",
		"rss:",
		"email:",
		"calendar:",
		"agent:",
		"vault:",
		"event:",
		"gh:pr:",
		"gh:issue:",
		"gh:commit:",
		"gh:release:",
		"gh:branch:",
	} {
		if strings.HasPrefix(lowerGK, p) {
			return true
		}
	}
	return false
}

func isPerItemTraceGroupKey(gk, traceKey string) bool {
	clean := strings.ToLower(strings.TrimSpace(gk))
	if clean == "" {
		return true
	}
	if isPerItemTracePrefix(clean) {
		return true
	}
	cleanTrace := strings.ToLower(strings.TrimSpace(traceKey))
	if cleanTrace != "" && clean == cleanTrace {
		if !strings.HasPrefix(clean, "repo:") && !strings.HasPrefix(clean, "conv:") && !strings.HasPrefix(clean, "topic:") && !strings.HasPrefix(clean, "grp:") {
			return true
		}
	}
	return false
}

func normalizeExplicitGroupKey(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return ""
	}
	if strings.HasPrefix(clean, "conv:slack:") {
		parts := strings.Split(clean, ":")
		if len(parts) >= 4 {
			return strings.Join(parts[:4], ":")
		}
	}
	if isPerItemTracePrefix(clean) {
		return ""
	}
	return clean
}

func derivePacketGroupKey(pkt DigestPacket) string {
	cat := strings.ToLower(strings.TrimSpace(pkt.Category))
	switch cat {
	case "github":
		repo := normalizeRepoCandidate(pkt.Repo)
		if repo == "" {
			for _, l := range pkt.ExternalLinks {
				if repo = extractCanonicalRepoFromGitHubURL(l.URL); repo != "" {
					break
				}
			}
		}
		if repo == "" && strings.HasPrefix(strings.ToLower(pkt.TraceKey), "gh:") {
			rest := strings.TrimPrefix(strings.ToLower(pkt.TraceKey), "gh:")
			for _, pref := range []string{"pr:", "issue:", "branch:", "commit:", "release:", "repo:"} {
				rest = strings.TrimPrefix(rest, pref)
			}
			if idx := strings.IndexAny(rest, "#:@"); idx > 0 {
				repo = normalizeRepoCandidate(rest[:idx])
			}
		}
		if repo != "" {
			return "repo:" + repo
		}
		return "github"
	case "slack":
		return slackGroupKeyFromPacket(pkt)
	default:
		return deriveProfileGroupKey(cat)
	}
}

func slackGroupKeyFromPacket(pkt DigestPacket) string {
	for _, b := range pkt.Bindings {
		if strings.EqualFold(b.Provider, "slack") && strings.TrimSpace(b.ChannelID) != "" {
			acct := cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
			return "conv:slack:" + acct + ":" + strings.ToLower(strings.TrimSpace(b.ChannelID))
		}
	}
	if lowT := strings.ToLower(strings.TrimSpace(pkt.TraceKey)); strings.HasPrefix(lowT, "conv:slack:") {
		parts := strings.Split(lowT, ":")
		if len(parts) >= 4 {
			return strings.Join(parts[:4], ":")
		}
	}
	return "slack"
}

func deriveProfileGroupKey(cat string) string {
	if clean := strings.ToLower(strings.TrimSpace(cat)); clean != "" {
		return clean
	}
	return "other"
}

func deriveCategoryGroupLabelWithProfiles(cat string, profiles []events.StreamProfile) string {
	clean := strings.ToLower(strings.TrimSpace(cat))
	for _, p := range profiles {
		if p.Category == clean && strings.TrimSpace(p.GroupLabel) != "" {
			return p.GroupLabel
		}
	}
	for _, p := range BuiltinStreamProfiles() {
		if p.Category == clean && strings.TrimSpace(p.GroupLabel) != "" {
			return p.GroupLabel
		}
	}
	return cmp.Or(strings.TrimSpace(cat), "Updates")
}

func deriveCategoryGroupLabel(cat string) string {
	return deriveCategoryGroupLabelWithProfiles(cat, nil)
}

func nonGenericGroupLabel(raw string) string {
	clean := strings.TrimSpace(raw)
	switch strings.ToLower(clean) {
	case "", "other", "general", "updates", "digest":
		return ""
	default:
		return clean
	}
}

func sectionBucketForLegacyTraceGroup(lowerGK, cat string) string {
	switch {
	case cat == "rss" || strings.HasPrefix(events.CanonicalEventType(lowerGK), "interest.") || strings.Contains(lowerGK, ".interest.") || strings.HasPrefix(lowerGK, "interest:") || strings.HasPrefix(lowerGK, "rss:"):
		return "rss"
	case strings.HasPrefix(lowerGK, "email:") || cat == "mail":
		return "mail"
	case strings.HasPrefix(lowerGK, "calendar:") || cat == "calendar":
		return "calendar"
	case strings.HasPrefix(lowerGK, "vault:") || cat == "vault":
		return "vault"
	case strings.HasPrefix(lowerGK, "agent:") || cat == "agent":
		return "agent"
	default:
		return cmp.Or(cat, "other")
	}
}
