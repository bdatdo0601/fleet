package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

var (
	calendarPrefixRE      = regexp.MustCompile(`(?i)^calendar:\s*`)
	calendarBoilerplateRE = regexp.MustCompile(`(?i)\b(today|tomorrow|yesterday|call|meeting|sync|chat|intro|check[- ]?in|with|and|at|et|est|edt|pt|pst|pdt|utc|am|pm|zoom|meet|confirmed|still|reminder|dec|jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov)\b`)
	calendarTimeRE        = regexp.MustCompile(`\b\d{1,2}(:\d{2})?\s*(am|pm)?\b`)
	agentNoisePrefixRE    = regexp.MustCompile(`(?i)^(codex|claude|antigravity|agy|agent)\s+(continues|is working on|working on|hit|finished|started)\s+`)
)

func extractCalendarSearchTerms(pkt DigestPacket) []string {
	var rawParts []string
	title := calendarPrefixRE.ReplaceAllString(strings.TrimSpace(pkt.Title), "")
	rawParts = append(rawParts, title)
	for _, re := range pkt.RawEvents {
		if re.PayloadExcerpt == "" {
			continue
		}
		var p map[string]any
		if json.Unmarshal([]byte(re.PayloadExcerpt), &p) != nil {
			continue
		}
		if attendees, ok := p["attendees"].([]any); ok {
			for _, a := range attendees {
				switch v := a.(type) {
				case string:
					rawParts = append(rawParts, v)
				case map[string]any:
					rawParts = append(rawParts, cmp.Or(strVal(v["name"]), strVal(v["displayName"]), strVal(v["email"])))
				}
			}
		}
	}
	cleaned := calendarTimeRE.ReplaceAllString(strings.Join(rawParts, " "), " ")
	cleaned = calendarBoilerplateRE.ReplaceAllString(cleaned, " ")
	// Strip punctuation and short tokens.
	var terms []string
	seen := make(map[string]bool)
	for tok := range strings.FieldsFuncSeq(cleaned, func(r rune) bool {
		return r == ' ' || r == ',' || r == ';' || r == ':' || r == '|' || r == '(' || r == ')' || r == '/' || r == '"' || r == '\''
	}) {
		t := strings.TrimSpace(tok)
		low := strings.ToLower(t)
		if len(low) < 3 || seen[low] || strings.Contains(low, "@") {
			continue
		}
		// Skip common self-name placeholder only if duplicated? We keep attendee terms concise.
		seen[low] = true
		terms = append(terms, t)
		if len(terms) >= 8 {
			break
		}
	}
	return terms
}

func extractScheduleBlockFromPacket(pkt DigestPacket) (BriefingBlock, string, bool) {
	var startAt, endAt, loc, rsvp string
	var attendees []string
	for _, re := range pkt.RawEvents {
		if re.PayloadExcerpt == "" {
			continue
		}
		var p map[string]any
		if json.Unmarshal([]byte(re.PayloadExcerpt), &p) != nil {
			continue
		}
		startAt = cmp.Or(startAt, strVal(p["start_at"]), strVal(p["start"]), strVal(p["start_time"]), strVal(p["when"]))
		endAt = cmp.Or(endAt, strVal(p["end_at"]), strVal(p["end"]), strVal(p["end_time"]))
		loc = cmp.Or(loc, strVal(p["location"]), strVal(p["meet_link"]), strVal(p["hangout_link"]), strVal(p["conference_url"]), strVal(p["url"]))
		rsvp = cmp.Or(rsvp, strVal(p["rsvp"]), strVal(p["response_status"]))
		if rawAtt, ok := p["attendees"].([]any); ok {
			for _, a := range rawAtt {
				var label string
				switch v := a.(type) {
				case string:
					label = strings.TrimSpace(v)
				case map[string]any:
					label = strings.TrimSpace(cmp.Or(strVal(v["name"]), strVal(v["displayName"]), strVal(v["email"])))
				}
				if label != "" && !slices.Contains(attendees, label) {
					attendees = append(attendees, label)
				}
			}
		}
	}
	if startAt == "" && pkt.DueAt != "" {
		startAt = pkt.DueAt
	}
	if startAt == "" && loc == "" && len(attendees) == 0 {
		return BriefingBlock{}, startAt, false
	}
	data := map[string]any{}
	if startAt != "" {
		data["start_at"] = startAt
	}
	if endAt != "" {
		data["end_at"] = endAt
	}
	if loc != "" {
		data["location_or_link"] = loc
	}
	if len(attendees) > 0 {
		data["attendees"] = attendees[:min(len(attendees), 8)]
	}
	if rsvp != "" {
		data["rsvp"] = rsvp
	}
	return BriefingBlock{Kind: BlockKindSchedule, Tone: "info", Data: data}, startAt, true
}

func (e *Engine) attachCalendarVaultPrepNotes(ctx context.Context, pkt DigestPacket) []BriefingBlock {
	if e == nil || (pkt.Category != "calendar" && pkt.CardKind != "meeting") {
		return nil
	}
	var blocks []BriefingBlock
	if sched, _, ok := extractScheduleBlockFromPacket(pkt); ok {
		blocks = append(blocks, sched)
	}
	terms := extractCalendarSearchTerms(pkt)
	if len(terms) == 0 {
		return blocks
	}
	query := strings.Join(terms[:min(len(terms), 5)], " ")
	sCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	hits, err := e.SearchVaultsWithOptions(sCtx, PrimaryVaultName, query, 6, VaultSearchOptions{})
	if err != nil || len(hits) == 0 {
		return blocks
	}
	seen := make(map[string]bool)
	notes := make([]map[string]any, 0, 3)
	for _, h := range hits {
		rel := strings.TrimSpace(h.Path)
		if rel == "" || strings.HasPrefix(rel, "_agent/memory/") || seen[rel] {
			continue
		}
		seen[rel] = true
		base := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		entry := map[string]any{
			"vault": cmp.Or(h.Vault, PrimaryVaultName),
			"path":  rel,
			"title": cmp.Or(strings.TrimSpace(h.Title), base),
		}
		if h.Heading != "" {
			entry["heading"] = truncateText(h.Heading, 80)
		}
		if h.Snippet != "" {
			entry["snippet"] = truncateText(strings.Join(strings.Fields(h.Snippet), " "), 160)
		}
		notes = append(notes, entry)
		if len(notes) >= 3 {
			break
		}
	}
	if len(notes) > 0 {
		blocks = append(blocks, BriefingBlock{
			Kind:  BlockKindVaultNotes,
			Title: "Prep notes",
			Tone:  "info",
			Data:  map[string]any{"notes": notes},
		})
	}
	return blocks
}

func humanizeAgentHandle(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "agent:")
	s = agentNoisePrefixRE.ReplaceAllString(s, "")
	if strings.Contains(s, "-") && !strings.Contains(s, " ") {
		parts := strings.Split(s, "-")
		for i, p := range parts {
			if p == "" {
				continue
			}
			low := strings.ToLower(p)
			switch {
			case low == "lto" || low == "pr" || low == "ci" || low == "ui" || low == "ux" || low == "api" || low == "pwa" || low == "vnc":
				parts[i] = strings.ToUpper(low)
			case len(p) == 1:
				parts[i] = strings.ToUpper(p)
			default:
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
		s = strings.Join(parts, " ")
	}
	return truncateText(strings.TrimSpace(s), 90)
}

func deriveIngressV9Hints(ev events.Event, profile events.StreamProfile, cat string) (cardKind, goalTitle, dueAt string) {
	if ev.TriageHints != nil && ev.TriageHints.CardKind != "" {
		cardKind = ev.TriageHints.CardKind
	} else {
		cardKind = profile.CardKind
	}
	goalTitle = deriveFirstEncounterGoalTitle(ev, cat)
	if ev.TriageHints != nil {
		dueAt = ev.TriageHints.DueAt
	}
	if dueAt == "" && cat == "calendar" {
		dueAt = cmp.Or(strVal(ev.Payload["start_at"]), strVal(ev.Payload["start"]), strVal(ev.Payload["start_time"]))
	}
	return cardKind, goalTitle, dueAt
}

func deriveFirstEncounterGoalTitle(ev events.Event, cat string) string {
	if ev.TriageHints != nil && strings.TrimSpace(ev.TriageHints.GoalTitle) != "" {
		return truncateText(strings.TrimSpace(ev.TriageHints.GoalTitle), 120)
	}
	if cat != "agent" {
		return ""
	}
	for _, k := range []string{"goal_title", "task_title", "session_title", "handle", "name"} {
		if v := strings.TrimSpace(strVal(ev.Payload[k])); v != "" {
			return humanizeAgentHandle(v)
		}
	}
	if t := strings.TrimSpace(ev.Title); t != "" {
		return humanizeAgentHandle(t)
	}
	return ""
}

func isPRBatchEligibleEvent(ev events.Event, canonRepo string) bool {
	if canonRepo == "" {
		return false
	}
	evType := normalizeGitHubEventType(ev.Type)
	if !strings.HasPrefix(evType, "github.") {
		return false
	}
	action := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["action"])))
	if action == "review_requested" || action == "review_request_removed" {
		return false
	}
	if boolVal(ev.Payload["mentions_user"]) || boolVal(ev.Payload["needs_user_review"]) {
		return false
	}
	sev := strings.ToLower(strings.TrimSpace(ev.Severity))
	if sev == "error" || sev == "critical" {
		return false
	}
	switch {
	case isCIGitHubEvent(evType):
		return strings.EqualFold(action, "completed") || action == "" || isDefaultGitBranch(extractEventBranch(ev))
	case strings.HasPrefix(evType, "github.pr"), strings.HasPrefix(evType, "github.pull_request"):
		return true
	case evType == "github.push":
		return isDefaultGitBranch(extractEventBranch(ev))
	default:
		return false
	}
}

func extractPRNumberAndURL(pkt DigestPacket) (prNum, url string) {
	for _, l := range pkt.ExternalLinks {
		if strings.Contains(l.URL, "/pull/") {
			url = l.URL
			if m := ghPRURLRE.FindStringSubmatch(l.URL); len(m) == 2 {
				prNum = m[1]
			}
			break
		}
	}
	if prNum == "" && strings.HasPrefix(strings.ToLower(pkt.TraceKey), "gh:pr:") {
		if _, after, ok := strings.Cut(pkt.TraceKey, "#"); ok {
			prNum = after
		}
	}
	return prNum, url
}

func extractPRStatusFromRawEvents(rawEvents []DigestRawEvent, prNum, url string) (outPRNum, outURL, state, ciStatus string) {
	outPRNum, outURL = prNum, url
	for _, re := range rawEvents {
		if re.PayloadExcerpt == "" {
			continue
		}
		var p map[string]any
		if json.Unmarshal([]byte(re.PayloadExcerpt), &p) != nil {
			continue
		}
		if outPRNum == "" {
			outPRNum = firstNonEmptyPayloadIntStr(p, "pr_number")
		}
		if act := strings.ToLower(strVal(p["action"])); act != "" {
			state = act
		}
		if boolVal(p["merged"]) {
			state = "merged"
		}
		if conc := strings.ToLower(strVal(p["conclusion"])); conc != "" {
			ciStatus = conc
		} else if st := strings.ToLower(strVal(p["status"])); st == "in_progress" || st == "queued" {
			ciStatus = "running"
		}
		outURL = cmp.Or(outURL, re.URL)
	}
	return outPRNum, outURL, state, ciStatus
}

func buildPRRollupEntryFromPacket(pkt DigestPacket) (map[string]any, bool) {
	if pkt.Category != "github" {
		return nil, false
	}
	prNum, url := extractPRNumberAndURL(pkt)
	prNum, url, state, ciStatus := extractPRStatusFromRawEvents(pkt.RawEvents, prNum, url)
	label := truncateText(cmp.Or(pkt.Title, "PR update"), 90)
	if prNum != "" && !strings.Contains(label, "#"+prNum) {
		label = fmt.Sprintf("#%s · %s", prNum, label)
	}
	tone := "neutral"
	switch {
	case state == "merged":
		tone = "ok"
	case ciStatus == "failure" || ciStatus == "failed":
		tone = "danger"
	case ciStatus == "running":
		tone = "info"
	}
	status := cmp.Or(state, ciStatus, "updated")
	entry := map[string]any{
		"id":     cmp.Or(prNum, pkt.ID),
		"label":  label,
		"status": status,
		"tone":   tone,
	}
	if ciStatus != "" && ciStatus != status {
		entry["sublabel"] = "CI " + ciStatus
	}
	if url != "" {
		entry["url"] = url
	}
	return entry, true
}

func upsertEntityListEntry(blocks []BriefingBlock, title string, entry map[string]any) []BriefingBlock {
	entryID := strVal(entry["id"])
	var items []any
	for _, b := range blocks {
		if b.Kind == BlockKindEntityList && strings.EqualFold(b.Title, title) {
			if rawItems, ok := b.Data["items"].([]any); ok {
				items = slices.Clone(rawItems)
			}
			break
		}
	}
	replaced := false
	for i, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if entryID != "" && strings.EqualFold(strVal(m["id"]), entryID) {
			items[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		items = append([]any{entry}, items...)
	}
	if len(items) > 12 {
		items = items[:12]
	}
	return UpsertBriefingBlock(blocks, BriefingBlock{
		Kind:  BlockKindEntityList,
		Title: title,
		Data:  map[string]any{"items": items},
	})
}

func buildAgentFirstEncounterBlocks(pkt DigestPacket) []BriefingBlock {
	if pkt.Category != "agent" && pkt.CardKind != "agent_work" {
		return nil
	}
	var kvItems []any
	if pkt.Repo != "" {
		kvItems = append(kvItems, map[string]any{"key": "Repo", "value": pkt.Repo})
	}
	if pkt.SessionID != "" {
		kvItems = append(kvItems, map[string]any{"key": "Session", "value": pkt.SessionID})
	}
	var branch, diffStat, state string
	for _, re := range pkt.RawEvents {
		if re.PayloadExcerpt == "" {
			continue
		}
		var p map[string]any
		if json.Unmarshal([]byte(re.PayloadExcerpt), &p) != nil {
			continue
		}
		branch = cmp.Or(branch, strVal(p["branch"]))
		diffStat = cmp.Or(diffStat, strVal(p["git_diff_stat"]))
		state = cmp.Or(strVal(p["new_state"]), strVal(p["state"]), strVal(p["status"]), state)
	}
	if branch != "" {
		kvItems = append(kvItems, map[string]any{"key": "Branch", "value": branch})
	}
	if diffStat != "" {
		kvItems = append(kvItems, map[string]any{"key": "Diff", "value": diffStat})
	}
	var blocks []BriefingBlock
	if state != "" {
		tone := "info"
		switch state {
		case "blocked", "waiting_permission", "waiting_question":
			tone = "warn"
		case "done", "completed":
			tone = "ok"
		}
		blocks = append(blocks, BriefingBlock{
			Kind: BlockKindStatusStrip,
			Tone: tone,
			Data: map[string]any{"label": humanizeAgentHandle(state), "tone": tone, "detail": truncateText(pkt.Summary, 140)},
		})
	}
	if len(kvItems) > 0 {
		blocks = append(blocks, BriefingBlock{
			Kind: BlockKindKeyValues,
			Data: map[string]any{"items": kvItems},
		})
	}
	return blocks
}

func buildConversationFirstEncounterBlocks(pkt DigestPacket, existing *BriefingItem, attentionKind string) []BriefingBlock {
	if pkt.CardKind != "message_thread" && pkt.Category != "signal" && pkt.Category != "slack" && pkt.Category != "imessage" && pkt.Category != "discord" {
		return nil
	}
	if existing != nil {
		for _, b := range existing.CardBlocks {
			if b.Kind == BlockKindConversation {
				// Update awaiting_from if attention moved back to needs_you.
				if attentionKind == AttentionNeedsYou && strVal(b.Data["awaiting_from"]) == "other" {
					break
				}
				return nil
			}
		}
	}
	var room, sender string
	for _, b := range pkt.Bindings {
		if b.ChannelName != "" {
			room = b.ChannelName
			break
		}
	}
	for _, re := range pkt.RawEvents {
		if re.Actor != "" {
			sender = re.Actor
		}
	}
	awaiting := "none"
	switch attentionKind {
	case AttentionNeedsYou:
		awaiting = "user"
	case AttentionWaitingOther:
		awaiting = "other"
	}
	return []BriefingBlock{{
		Kind: BlockKindConversation,
		Tone: map[bool]string{true: "warn", false: "info"}[awaiting == "user"],
		Data: map[string]any{
			"provider":      pkt.Category,
			"room":          cmp.Or(room, cleanOpaqueConversationRoom(pkt.Subject), sender),
			"sender":        sender,
			"preview":       truncateText(cmp.Or(pkt.Summary, pkt.Title), 200),
			"awaiting_from": awaiting,
		},
	}}
}

// buildDeterministicEnrichmentBlocks computes zero-LLM first-encounter blocks for any Briefing card.
func (e *Engine) buildDeterministicEnrichmentBlocks(
	ctx context.Context,
	pkt DigestPacket,
	existing *BriefingItem,
	attentionKind string,
) []BriefingBlock {
	var base []BriefingBlock
	if existing != nil {
		base = slices.Clone(existing.CardBlocks)
	}
	switch {
	case pkt.Category == "calendar" || pkt.CardKind == "meeting":
		for _, b := range e.attachCalendarVaultPrepNotes(ctx, pkt) {
			base = UpsertBriefingBlock(base, b)
		}
	case pkt.Category == "github" || pkt.CardKind == "pr_rollup":
		if entry, ok := buildPRRollupEntryFromPacket(pkt); ok {
			base = upsertEntityListEntry(base, "PR updates", entry)
		}
	case pkt.Category == "agent" || pkt.CardKind == "agent_work":
		for _, b := range buildAgentFirstEncounterBlocks(pkt) {
			base = UpsertBriefingBlock(base, b)
		}
	default:
		for _, b := range buildConversationFirstEncounterBlocks(pkt, existing, attentionKind) {
			base = UpsertBriefingBlock(base, b)
		}
	}
	return SanitizeBriefingBlocks(base)
}

type v9PreparedBriefingFields struct {
	cardKind        string
	attentionKind   string
	workstreamKey   string
	workstreamLabel string
	goalTitle       string
	dueAt           string
	cardBlocks      []BriefingBlock
	uiSurface       map[string]any
	uiSurfaceRev    string
}

func (e *Engine) prepareV9BriefingFields(
	ctx context.Context,
	pkt DigestPacket,
	dec triageDecisionItem,
	target *BriefingItem,
	prep preparedBriefingMutation,
) v9PreparedBriefingFields {
	ck := cmp.Or(strings.ToLower(strings.TrimSpace(dec.CardKind)), pkt.CardKind, DeriveCardKind(pkt.Category, pkt.Archetype, pkt.RollingKey))
	ak := NormalizeAttentionKind(dec.AttentionKind)
	if ak == "" {
		probe := BriefingItem{
			Category:      pkt.Category,
			CardKind:      ck,
			State:         prep.targetState,
			Urgency:       prep.urgency,
			PriorityScore: prep.score,
			LiveStatus:    dec.LiveStatus,
		}
		ak = DeriveAttentionKind(probe)
	}
	// Deterministic override for agent_work: never paint active/self-fixing agents amber.
	if ck == "agent_work" {
		if prep.targetState == BriefingStateNeedsInput {
			ak = AttentionNeedsYou
		} else if ak == AttentionNeedsYou && prep.urgency != "action" {
			ak = AttentionInProgress
		}
	}
	wsKey := normalizeWorkstreamKey(cmp.Or(dec.WorkstreamKey, pkt.WorkstreamKey))
	wsLabel := strings.TrimSpace(cmp.Or(dec.WorkstreamLabel, pkt.WorkstreamLabel))
	if wsKey == "" {
		wsKey, wsLabel = e.ResolveOrSeedWorkstream(pkt)
	}
	if wsLabel == "" && wsKey != "" {
		wsLabel = wsKey
	}
	if target != nil && briefingHasPinnedField(target.PinnedFields, "workstream") {
		wsKey, wsLabel = target.WorkstreamKey, target.WorkstreamLabel
	}
	goalTitle := strings.TrimSpace(cmp.Or(dec.GoalTitle, pkt.GoalTitle))
	if target != nil && target.GoalTitle != "" {
		goalTitle = target.GoalTitle
	}
	dueAt := strings.TrimSpace(cmp.Or(dec.DueAt, pkt.DueAt))
	blocks := e.buildDeterministicEnrichmentBlocks(ctx, pkt, target, ak)
	if len(dec.CardBlocks) > 0 {
		blocks = MergeBriefingBlocks(blocks, dec.CardBlocks, false)
	}
	var surface map[string]any
	var surfaceRev string
	keepExistingPinnedSurface := target != nil && briefingHasPinnedField(target.PinnedFields, "ui_surface") && isValidBriefingA2UISurface(target.UISurface)
	if !keepExistingPinnedSurface {
		title := cmp.Or(goalTitle, prep.headline, pkt.Title)
		if dsl := strings.TrimSpace(dec.UIDSL); dsl != "" {
			if surf, rev, err := CompileBriefingUISurface(dsl, title, dec.Summary); err == nil {
				surface, surfaceRev = surf, rev
			}
		}
		if len(surface) == 0 {
			probe := BriefingItem{
				Category:        pkt.Category,
				CardKind:        ck,
				AttentionKind:   ak,
				GoalTitle:       goalTitle,
				Headline:        cmp.Or(goalTitle, prep.headline, pkt.Title),
				Summary:         cmp.Or(dec.Summary, pkt.Summary),
				LiveStatus:      dec.LiveStatus,
				SuggestedAction: dec.SuggestedAction,
				Facts:           prep.facts,
				OpenLoops:       prep.loops,
				CardBlocks:      blocks,
				ExternalLinks:   pkt.ExternalLinks,
			}
			if target != nil {
				probe.Tracks = target.Tracks
				probe.SuggestedActions = target.SuggestedActions
				probe.AttachedSessions = target.AttachedSessions
			}
			sctx := briefingSurfaceContext{
				Brief:         probe,
				RawEvents:     pkt.RawEvents,
				ExtractedMeta: extractRawEventMetaKV(pkt.RawEvents),
				VaultNotes:    extractBriefingVaultNotes(blocks),
			}
			surface = buildDefaultBriefingA2UISurfaceWithContext(sctx)
			surfaceRev = briefingSurfacePrefixAuto + computeBriefingSurfaceRev(surface, pkt.ID+"|default")
		}
	}
	return v9PreparedBriefingFields{
		cardKind:        ck,
		attentionKind:   ak,
		workstreamKey:   wsKey,
		workstreamLabel: wsLabel,
		goalTitle:       goalTitle,
		dueAt:           dueAt,
		cardBlocks:      blocks,
		uiSurface:       surface,
		uiSurfaceRev:    surfaceRev,
	}
}

func (e *Engine) recordTriageDecisionTrace(
	pkt DigestPacket,
	dec triageDecisionItem,
	outcome, chID, briefingID, topicID string,
	inboxID int64,
	nowISO string,
) {
	if e == nil || e.store == nil {
		return
	}
	rawIDs := collectPacketRawEventIDs(pkt)
	trustVerdict := TrustVerdictTrusted
	if !pkt.Trusted {
		trustVerdict = TrustVerdictUntrusted
	}
	if len(rawIDs) == 0 {
		_, _ = e.store.RecordEventDecision(EventDecision{
			DigestID:     pkt.ID,
			BriefingID:   briefingID,
			TopicID:      topicID,
			InboxID:      inboxID,
			RuleID:       dec.RuleID,
			Stage:        DecisionStageTriage,
			Outcome:      outcome,
			ActorType:    cmp.Or(dec.ActorType, ActorTypeSystem),
			ActorID:      cmp.Or(dec.ActorID, "triage"),
			Reason:       cmp.Or(dec.Reason, outcome),
			TrustVerdict: trustVerdict,
			ChannelID:    chID,
			CreatedAt:    nowISO,
		})
		return
	}
	for _, eid := range rawIDs {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID:   eid,
			DigestID:     pkt.ID,
			BriefingID:   briefingID,
			TopicID:      topicID,
			InboxID:      inboxID,
			RuleID:       dec.RuleID,
			Stage:        DecisionStageTriage,
			Outcome:      outcome,
			ActorType:    cmp.Or(dec.ActorType, ActorTypeSystem),
			ActorID:      cmp.Or(dec.ActorID, "triage"),
			Reason:       cmp.Or(dec.Reason, outcome),
			TrustVerdict: trustVerdict,
			ChannelID:    chID,
			CreatedAt:    nowISO,
		})
	}
}

func collectPacketRawEventIDs(pkt DigestPacket) []int64 {
	var out []int64
	seen := make(map[int64]bool, len(pkt.RawEvents))
	for _, re := range pkt.RawEvents {
		if re.RawEventID > 0 && !seen[re.RawEventID] {
			seen[re.RawEventID] = true
			out = append(out, re.RawEventID)
		}
	}
	if pkt.LatestEventID > 0 && !seen[pkt.LatestEventID] {
		out = append(out, pkt.LatestEventID)
	}
	slices.Sort(out)
	return out
}

func derivePacketGroupLabel(pkt DigestPacket) string {
	cat := strings.ToLower(strings.TrimSpace(pkt.Category))
	switch cat {
	case "github":
		if pkt.Repo != "" {
			return "GitHub · " + pkt.Repo
		}
		return "GitHub"
	case "slack":
		for _, b := range pkt.Bindings {
			if b.Provider == "slack" && b.ChannelName != "" {
				return "Slack · #" + strings.TrimPrefix(b.ChannelName, "#")
			}
		}
		return "Slack"
	default:
		return deriveCategoryGroupLabel(cat)
	}
}
