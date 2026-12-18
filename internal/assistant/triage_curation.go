package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	triagePolicyAlwaysFollowHeader = "## Always Follow"
	triagePolicyLearnedHeader      = "## Learned from Feedback"
	triagePolicySubtitle           = `_Single editorial policy for triage. Rules under "Always Follow" are pinned by you and preserved during auto-distillation._`
	triagePolicyEmptyPinned        = "_No pinned rules yet._"
	triagePolicyEmptyLearned       = "_Auto-distilled patterns will appear here._"
	maxPinnedPolicyRuleLen         = 220
)

func stripBulletPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	for _, pref := range []string{"- ", "* ", "• "} {
		if strings.HasPrefix(s, pref) {
			return strings.TrimSpace(s[len(pref):])
		}
	}
	return s
}

func isItalicPlaceholderLine(trim string) bool {
	return strings.HasPrefix(trim, "_") && strings.HasSuffix(trim, "_") && len(trim) >= 2
}

func appendUniquePolicyRule(dst []string, raw string) []string {
	clean := truncateText(strings.Join(strings.Fields(stripBulletPrefix(raw)), " "), maxPinnedPolicyRuleLen)
	if clean == "" {
		return dst
	}
	for _, cur := range dst {
		if strings.EqualFold(cur, clean) {
			return dst
		}
	}
	return append(dst, clean)
}

func isLegacyLearnedHeading(lower string) bool {
	return lower == "## signal boosts" ||
		lower == "## noise & mute guidance" ||
		lower == "## grouping & summary style"
}

// ParseTriagePolicySections splits TRIAGE_POLICY.md into pinned Always Follow rules and auto-distilled Learned content.
func ParseTriagePolicySections(md string) (pinned []string, learned string) {
	section := ""
	var learnedLines []string
	var fallbackPinned []string

	for line := range strings.SplitSeq(md, "\n") {
		trim := strings.TrimSpace(line)
		lower := strings.ToLower(trim)
		switch {
		case lower == strings.ToLower(triagePolicyAlwaysFollowHeader):
			section = "pinned"
			continue
		case lower == strings.ToLower(triagePolicyLearnedHeader):
			section = "learned"
			continue
		case isLegacyLearnedHeading(lower):
			section = "learned"
			learnedLines = append(learnedLines, trim)
			continue
		case strings.HasPrefix(lower, "# triage editorial policy"):
			continue
		case trim == "" && section != "learned":
			continue
		case isItalicPlaceholderLine(trim):
			continue
		}
		switch section {
		case "pinned":
			pinned = appendUniquePolicyRule(pinned, trim)
		case "learned":
			learnedLines = append(learnedLines, line)
		default:
			if trim != "" && !strings.HasPrefix(trim, "#") {
				fallbackPinned = appendUniquePolicyRule(fallbackPinned, trim)
			}
		}
	}
	if len(pinned) == 0 && len(fallbackPinned) > 0 {
		pinned = fallbackPinned
	}
	learned = strings.TrimSpace(strings.Join(learnedLines, "\n"))
	return pinned, learned
}

// RenderTriagePolicyMarkdown formats pinned user rules and auto-distilled patterns into canonical two-section markdown.
func RenderTriagePolicyMarkdown(pinned []string, learned string) string {
	var b strings.Builder
	b.WriteString("# Triage Editorial Policy\n")
	b.WriteString(triagePolicySubtitle)
	b.WriteString("\n\n")
	b.WriteString(triagePolicyAlwaysFollowHeader)
	b.WriteString("\n")
	if len(pinned) == 0 {
		b.WriteString(triagePolicyEmptyPinned)
		b.WriteString("\n")
	} else {
		for _, rule := range pinned {
			clean := truncateText(strings.Join(strings.Fields(stripBulletPrefix(rule)), " "), maxPinnedPolicyRuleLen)
			if clean != "" {
				b.WriteString("- ")
				b.WriteString(clean)
				b.WriteString("\n")
			}
		}
	}
	b.WriteString("\n")
	b.WriteString(triagePolicyLearnedHeader)
	b.WriteString("\n")
	cleanLearned := strings.TrimSpace(learned)
	if cleanLearned == "" {
		b.WriteString(triagePolicyEmptyLearned)
		b.WriteString("\n")
	} else {
		b.WriteString(cleanLearned)
		b.WriteString("\n")
	}
	return b.String()
}

// AppendPinnedTriagePolicyRule adds one durable rule under Always Follow in TRIAGE_POLICY.md without altering learned content.
func (e *Engine) AppendPinnedTriagePolicyRule(rule string) (TriagePolicySummary, error) {
	if e == nil || e.store == nil {
		return TriagePolicySummary{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	clean := truncateText(strings.Join(strings.Fields(stripBulletPrefix(rule)), " "), maxPinnedPolicyRuleLen)
	if clean == "" {
		return TriagePolicySummary{}, newErr("policy rule text is required", http.StatusBadRequest)
	}
	v, err := e.vault()
	if err != nil {
		return TriagePolicySummary{}, err
	}
	if v == nil {
		return TriagePolicySummary{}, newErr("assistant vault unavailable", http.StatusServiceUnavailable)
	}
	pinned, learned := ParseTriagePolicySections(e.readTriagePolicyMarkdownLocked())
	pinned = appendUniquePolicyRule(pinned, clean)
	rendered := RenderTriagePolicyMarkdown(pinned, learned)
	if _, wErr := v.WriteFile(triagePolicyVaultPath, rendered); wErr != nil {
		return TriagePolicySummary{}, wErr
	}
	meta := e.readTriagePolicyMeta()
	if meta.LastError != "" {
		meta.LastError = ""
		e.writeTriagePolicyMeta(meta)
	}
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	distillEnabled := tCfg.DistillPolicyEnabled == nil || *tCfg.DistillPolicyEnabled
	summary := e.loadTriagePolicySummary(distillEnabled)
	e.publishEvent(StreamEvent{Type: "triage_intelligence_updated", Data: map[string]any{"action": "policy_rule_pinned"}})
	return summary, nil
}

func isNonEmptyStructuredEventItem(it events.EventItem) bool {
	return strings.TrimSpace(it.Source) != "" ||
		strings.TrimSpace(it.Title) != "" ||
		strings.TrimSpace(it.Summary) != "" ||
		strings.TrimSpace(it.Author) != "" ||
		len(it.Tags) > 0 ||
		events.SanitizeExternalWebURL(it.URL) != ""
}

func collectRawPayloadItems(rawExcerpt string) []events.EventItem {
	if strings.TrimSpace(rawExcerpt) == "" {
		return nil
	}
	var payload map[string]any
	if json.Unmarshal([]byte(rawExcerpt), &payload) != nil || len(payload) == 0 {
		return nil
	}
	rawItems, ok := payload["items"].([]any)
	if !ok || len(rawItems) == 0 {
		return nil
	}
	out := make([]events.EventItem, 0, min(len(rawItems), 8))
	for _, elem := range rawItems {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		it := events.EventItem{
			Source:  cmp.Or(strVal(m["sourceName"]), strVal(m["source"])),
			Title:   strVal(m["title"]),
			Summary: strVal(m["summary"]),
			Author:  strVal(m["author"]),
			URL:     strVal(m["url"]),
		}
		if !isNonEmptyStructuredEventItem(it) {
			continue
		}
		out = append(out, it)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func collectPacketIndexedItems(pkt DigestPacket) []events.EventItem {
	var out []events.EventItem
	start := max(0, len(pkt.RawEvents)-30)
	for _, re := range pkt.RawEvents[start:] {
		if len(re.Items) > 0 {
			added := 0
			for _, it := range re.Items {
				if !isNonEmptyStructuredEventItem(it) {
					continue
				}
				out = append(out, it)
				added++
				if added >= 8 {
					break
				}
			}
			continue
		}
		out = append(out, collectRawPayloadItems(re.PayloadExcerpt)...)
	}
	return out
}

func filterPacketExternalLinksByKeptItems(pkt DigestPacket, keepIndices *[]int) []events.EventLink {
	if keepIndices == nil || len(pkt.ExternalLinks) == 0 {
		return pkt.ExternalLinks
	}
	indexed := collectPacketIndexedItems(pkt)
	if len(indexed) == 0 {
		return pkt.ExternalLinks
	}
	allItemURLs := make(map[string]bool, len(indexed))
	for _, it := range indexed {
		if u := events.SanitizeExternalWebURL(it.URL); u != "" {
			allItemURLs[u] = true
		}
	}
	if len(allItemURLs) == 0 {
		return pkt.ExternalLinks
	}
	keptURLs := make(map[string]bool, len(*keepIndices))
	for _, idx := range *keepIndices {
		if idx >= 0 && idx < len(indexed) {
			if u := events.SanitizeExternalWebURL(indexed[idx].URL); u != "" {
				keptURLs[u] = true
			}
		}
	}
	filtered := make([]events.EventLink, 0, len(pkt.ExternalLinks))
	for _, l := range pkt.ExternalLinks {
		if !allItemURLs[l.URL] || keptURLs[l.URL] {
			filtered = append(filtered, l)
		}
	}
	return filtered
}

// RemoveBriefingSubItem drops a matching fact bullet and/or external link from a live Briefing without closing it.
func (s *Store) RemoveBriefingSubItem(id, itemText, itemURL string) (BriefingItem, bool, error) {
	if s == nil || s.db == nil {
		return BriefingItem{}, false, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(id)
	cleanText := strings.TrimSpace(itemText)
	cleanURL := strings.TrimSpace(itemURL)
	sanitizedURL := events.SanitizeExternalWebURL(cleanURL)
	if cleanID == "" || (cleanText == "" && cleanURL == "") {
		return BriefingItem{}, false, newErr("item_text or item_url is required", http.StatusBadRequest)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, false, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, false, err
	}

	removed := false
	if cleanText != "" {
		nextFacts := make([]string, 0, len(cur.Facts))
		for _, f := range cur.Facts {
			if strings.EqualFold(strings.TrimSpace(f), cleanText) {
				removed = true
				continue
			}
			nextFacts = append(nextFacts, f)
		}
		cur.Facts = nextFacts
	}
	if cleanURL != "" {
		nextLinks := make([]events.EventLink, 0, len(cur.ExternalLinks))
		for _, l := range cur.ExternalLinks {
			lu := strings.TrimSpace(l.URL)
			if lu == cleanURL || (sanitizedURL != "" && lu == sanitizedURL) {
				removed = true
				continue
			}
			nextLinks = append(nextLinks, l)
		}
		cur.ExternalLinks = nextLinks
	}
	if !removed {
		return cur, false, nil
	}
	cur.UpdatedAt = registry.NowISO()
	if _, err := s.db.Exec(
		`UPDATE assistant_briefing_items SET facts_json = ?, external_links_json = ?, updated_at = ? WHERE id = ?`,
		marshalDigestJSON(cur.Facts, "[]"), marshalExternalLinksJSON(cur.ExternalLinks), cur.UpdatedAt, cur.ID,
	); err != nil {
		return BriefingItem{}, false, err
	}
	return cur, true, nil
}

func deriveNoiseRuleMatchExpr(item *BriefingItem, opts DigestActionOptions) string {
	if explicit := strings.TrimSpace(opts.MatchExpr); explicit != "" {
		return explicit
	}
	if item.TraceKey != "" && !strings.EqualFold(opts.Scope, "source") {
		return fmt.Sprintf(`trace_key == %q`, item.TraceKey)
	}
	if item.Subject != "" && !sharedSubject(item.Subject) && !strings.EqualFold(opts.Scope, "source") {
		return fmt.Sprintf(`subject == %q`, item.Subject)
	}
	return fmt.Sprintf(`category == %q`, cmp.Or(item.Category, "other"))
}

func composeNoiseFeedbackReason(opts DigestActionOptions, cleanNote string) string {
	var parts []string
	if cat := strings.TrimSpace(opts.NoiseCategory); cat != "" {
		parts = append(parts, cat)
	}
	if rule := strings.TrimSpace(opts.PolicyRule); rule != "" {
		parts = append(parts, rule)
	} else if cleanNote != "" {
		parts = append(parts, cleanNote)
	}
	return cmp.Or(strings.Join(parts, ": "), "Marked noise by user")
}

func (e *Engine) execBriefingMarkNoise(
	ctx context.Context,
	item *BriefingItem,
	opts DigestActionOptions,
	chID, cleanNote string,
	now time.Time,
	nowISO string,
) (map[string]any, error) {
	reason := composeNoiseFeedbackReason(opts, cleanNote)
	resolvedBy := "user_noise"
	var createdRule *TriageRule

	if opts.MuteSource {
		matchExpr := deriveNoiseRuleMatchExpr(item, opts)
		var expAt string
		if opts.Hours > 0 {
			expAt = formatTimerUTC(now.UTC().Add(time.Duration(opts.Hours) * time.Hour))
		}
		rule, err := e.store.UpsertTriageRule(TriageRule{
			Name:      cmp.Or(strings.TrimSpace(opts.RuleName), "Mute "+truncateText(cmp.Or(item.Headline, item.Subject, item.Category), 48)),
			Enabled:   true,
			Origin:    TriageRuleOriginUser,
			MatchExpr: matchExpr,
			Action:    TriageRuleActionNoise,
			Reason:    reason,
			ExpiresAt: expAt,
		})
		if err != nil {
			return nil, err
		}
		createdRule = &rule
		resolvedBy = "rule:" + rule.ID
		_, _ = e.store.RecordEventDecision(EventDecision{
			BriefingID: item.ID,
			RuleID:     rule.ID,
			Stage:      DecisionStageUser,
			Outcome:    "rule_created",
			ActorType:  ActorTypeUser,
			ActorID:    "user",
			Reason:     reason,
			ChannelID:  chID,
			CreatedAt:  nowISO,
		})
		e.publishEvent(StreamEvent{Type: "triage_rules_updated", Data: map[string]any{"action": "created", "rule": rule}})
	}

	updated, err := e.store.ResolveBriefingItem(item.ID, BriefingStateDismissed, resolvedBy, reason, "")
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "user_noise",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     reason,
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})

	var policySummary *TriagePolicySummary
	if strings.TrimSpace(opts.PolicyRule) != "" {
		if pol, pErr := e.AppendPinnedTriagePolicyRule(opts.PolicyRule); pErr == nil {
			policySummary = &pol
		}
	}

	e.closeLinkedTopicsForBriefing(ctx, updated.ID)
	e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": "briefing_closed", "briefing_id": updated.ID}})
	e.signalReceiptKeys(receiptKey("briefing", updated.ID))
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "dismissed", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "mark_noise"}})

	resp := map[string]any{"ok": true, "action": "mark_noise", "briefing_id": updated.ID, "item": updated}
	if createdRule != nil {
		resp["rule"] = *createdRule
	}
	if policySummary != nil {
		resp["policy"] = *policySummary
	}
	return resp, nil
}

func (e *Engine) execBriefingDropItem(
	item *BriefingItem,
	opts DigestActionOptions,
	chID, cleanNote, nowISO string,
) (map[string]any, error) {
	if strings.TrimSpace(opts.ItemText) == "" && strings.TrimSpace(opts.ItemURL) == "" {
		return nil, newErr("item_text or item_url is required", http.StatusBadRequest)
	}
	updated, removed, err := e.store.RemoveBriefingSubItem(item.ID, opts.ItemText, opts.ItemURL)
	if err != nil {
		return nil, err
	}
	target := truncateText(cmp.Or(strings.TrimSpace(opts.ItemTitle), strings.TrimSpace(opts.ItemText), strings.TrimSpace(opts.ItemURL)), 100)
	reason := cmp.Or(cleanNote, "Dropped item: "+target)
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "item_dropped",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     reason,
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "updated", "item": updated}})
	return map[string]any{"ok": true, "action": "drop_item", "briefing_id": updated.ID, "item": updated, "removed": removed}, nil
}
