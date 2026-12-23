package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	maxSurfaceLinkedDigests = 4
	maxSurfaceRawEvents     = 8
	maxSurfaceMetaRows      = 8
	maxSurfaceActions       = 6
)

type briefingSurfaceContext struct {
	Brief            BriefingItem
	RawEvents        []DigestRawEvent
	DigestSummaries  []map[string]any
	ExtractedMeta    []map[string]any
	VaultNotes       []map[string]any
	CandidateActions []ComposerAction
}

func appendUniqueMetaRow(rows []map[string]any, seen map[string]bool, key, val string) []map[string]any {
	cleanVal := strings.TrimSpace(val)
	if cleanVal == "" || len(rows) >= maxSurfaceMetaRows {
		return rows
	}
	cleanVal = cleanOpaqueConversationRoom(cleanVal)
	if cleanVal == "" {
		return rows
	}
	lowKey := strings.ToLower(strings.TrimSpace(key))
	if seen[lowKey] {
		return rows
	}
	seen[lowKey] = true
	return append(rows, map[string]any{
		"key":   key,
		"value": truncateText(cleanVal, 120),
	})
}

func extractAttachmentNames(raw any) string {
	var names []string
	switch v := raw.(type) {
	case []string:
		names = append(names, v...)
	case []any:
		for _, item := range v {
			switch e := item.(type) {
			case string:
				if s := strings.TrimSpace(e); s != "" {
					names = append(names, s)
				}
			case map[string]any:
				if s := cmp.Or(strVal(e["filename"]), strVal(e["name"]), strVal(e["title"])); s != "" {
					names = append(names, s)
				}
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	if len(names) > 3 {
		return fmt.Sprintf("%s (+%d more)", strings.Join(names[:3], ", "), len(names)-3)
	}
	return strings.Join(names, ", ")
}

func extractStringListSummary(raw any, limit int) string {
	var out []string
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			if clean := strings.TrimSpace(s); clean != "" {
				out = append(out, clean)
			}
		}
	case []any:
		for _, item := range v {
			switch e := item.(type) {
			case string:
				if clean := strings.TrimSpace(e); clean != "" {
					out = append(out, clean)
				}
			case map[string]any:
				if clean := cmp.Or(strVal(e["name"]), strVal(e["email"])); clean != "" {
					out = append(out, clean)
				}
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	if limit > 0 && len(out) > limit {
		return fmt.Sprintf("%s (+%d more)", strings.Join(out[:limit], ", "), len(out)-limit)
	}
	return strings.Join(out, ", ")
}

func extractMetaFromPayload(payload map[string]any, rows []map[string]any, seen map[string]bool) []map[string]any {
	rows = appendUniqueMetaRow(rows, seen, "From", cmp.Or(strVal(payload["from"]), strVal(payload["sender"]), strVal(payload["author"])))
	rows = appendUniqueMetaRow(rows, seen, "Account", strVal(payload["account"]))
	rows = appendUniqueMetaRow(rows, seen, "When", cmp.Or(strVal(payload["start_at"]), strVal(payload["start"]), strVal(payload["start_time"]), strVal(payload["date"])))
	rows = appendUniqueMetaRow(rows, seen, "Attendees", extractStringListSummary(payload["attendees"], 4))
	rows = appendUniqueMetaRow(rows, seen, "Location", cmp.Or(strVal(payload["location"]), strVal(payload["meet_url"]), strVal(payload["hangout_link"])))
	rows = appendUniqueMetaRow(rows, seen, "Attachments", extractAttachmentNames(payload["attachments"]))
	rows = appendUniqueMetaRow(rows, seen, "Repo", cmp.Or(strVal(payload["repo"]), strVal(payload["repository"])))
	if prNum := firstNonEmptyPayloadIntStr(payload, "pr_number", "number"); prNum != "" && (payload["pull_request"] != nil || payload["merged"] != nil) {
		rows = appendUniqueMetaRow(rows, seen, "PR", "#"+prNum)
	}
	rows = appendUniqueMetaRow(rows, seen, "Branch", cmp.Or(strVal(payload["branch"]), strVal(payload["head_ref"]), strVal(payload["ref"])))
	rows = appendUniqueMetaRow(rows, seen, "Checks", cmp.Or(strVal(payload["conclusion"]), strVal(payload["check_status"])))
	rows = appendUniqueMetaRow(rows, seen, "Diff", strVal(payload["git_diff_stat"]))
	rows = appendUniqueMetaRow(rows, seen, "Channel", cmp.Or(strVal(payload["channel_name"]), strVal(payload["room"])))
	return rows
}

func extractRawEventMetaKV(rawEvents []DigestRawEvent) []map[string]any {
	var rows []map[string]any
	seen := make(map[string]bool)
	for _, re := range slices.Backward(rawEvents) {
		if re.PayloadExcerpt != "" {
			var payload map[string]any
			if json.Unmarshal([]byte(re.PayloadExcerpt), &payload) == nil {
				rows = extractMetaFromPayload(payload, rows, seen)
				if conv, ok := payload["conversation"].(map[string]any); ok {
					rows = extractMetaFromPayload(conv, rows, seen)
				}
			}
		}
		rows = appendUniqueMetaRow(rows, seen, "From", re.Actor)
	}
	return rows
}

func extractBriefingVaultNotes(blocks []BriefingBlock) []map[string]any {
	var out []map[string]any
	for _, b := range blocks {
		if b.Kind != BlockKindVaultNotes {
			continue
		}
		for _, n := range toAnyMapSlice(b.Data["notes"]) {
			path := strings.TrimSpace(strVal(n["path"]))
			if path == "" {
				continue
			}
			out = append(out, map[string]any{
				"vault":   cmp.Or(strings.TrimSpace(strVal(n["vault"])), "primary"),
				"path":    path,
				"title":   cmp.Or(strings.TrimSpace(strVal(n["title"])), path),
				"snippet": truncateText(strings.TrimSpace(strVal(n["snippet"])), 180),
			})
		}
	}
	return out
}

func (e *Engine) loadSurfaceDigestContext(briefID string) ([]DigestRawEvent, []map[string]any) {
	if e == nil || e.store == nil || strings.TrimSpace(briefID) == "" {
		return nil, nil
	}
	links, err := e.store.ListBriefingDigests(briefID)
	if err != nil || len(links) == 0 {
		return nil, nil
	}
	if len(links) > maxSurfaceLinkedDigests {
		links = links[len(links)-maxSurfaceLinkedDigests:]
	}
	digestIDs := make([]string, 0, len(links))
	for _, ln := range links {
		if ln.DigestID != "" {
			digestIDs = append(digestIDs, ln.DigestID)
		}
	}
	rawsByDigest, _ := e.store.ListDigestRawEventsByDigestIDs(digestIDs)
	var rawEvents []DigestRawEvent
	var summaries []map[string]any
	for _, did := range digestIDs {
		if pkt, pErr := e.store.GetDigestPacket(did); pErr == nil && pkt != nil {
			summaries = append(summaries, map[string]any{
				"title":       pkt.Title,
				"summary":     truncateText(pkt.Summary, 220),
				"repo":        pkt.Repo,
				"event_count": pkt.EventCount,
				"created_at":  pkt.CreatedAt,
			})
		}
		rawEvents = append(rawEvents, rawsByDigest[did]...)
	}
	if len(rawEvents) > maxSurfaceRawEvents {
		rawEvents = rawEvents[len(rawEvents)-maxSurfaceRawEvents:]
	}
	return rawEvents, summaries
}

func (e *Engine) resolveSurfaceCandidateActions(ctx context.Context, cfg Config, brief BriefingItem) []ComposerAction {
	if e == nil || e.store == nil {
		return nil
	}
	e.ensureActionsSynced(ctx)
	seen := make(map[string]bool)
	var out []ComposerAction
	for _, sa := range brief.SuggestedActions {
		if sa.Kind != "action" || sa.ActionID == "" || seen[sa.ActionID] {
			continue
		}
		if act, err := e.store.GetAction(sa.ActionID); err == nil && act.Enabled {
			seen[act.ID] = true
			out = append(out, act)
		}
	}
	if len(out) < maxSurfaceActions {
		query := strings.TrimSpace(brief.GoalTitle + " " + brief.Headline + " " + brief.Summary + " " + brief.SuggestedAction)
		if query != "" {
			for _, act := range e.narrowActionsForBriefing(ctx, cfg, query, brief.ChannelID, maxSurfaceActions) {
				if !act.Enabled || seen[act.ID] {
					continue
				}
				seen[act.ID] = true
				out = append(out, act)
				if len(out) >= maxSurfaceActions {
					break
				}
			}
		}
	}
	return out
}

func (e *Engine) hydrateBriefingSurfaceContext(ctx context.Context, cfg Config, brief BriefingItem) briefingSurfaceContext {
	rawEvents, digestSummaries := e.loadSurfaceDigestContext(brief.ID)
	return briefingSurfaceContext{
		Brief:            brief,
		RawEvents:        rawEvents,
		DigestSummaries:  digestSummaries,
		ExtractedMeta:    extractRawEventMetaKV(rawEvents),
		VaultNotes:       extractBriefingVaultNotes(brief.CardBlocks),
		CandidateActions: e.resolveSurfaceCandidateActions(ctx, cfg, brief),
	}
}

func buildSurfaceActionSpecs(sctx briefingSurfaceContext) []map[string]any {
	var actions []map[string]any
	prefilled := make(map[string]map[string]any)
	confirmMap := make(map[string]bool)
	for _, sa := range sctx.Brief.SuggestedActions {
		if sa.ActionID != "" {
			prefilled[sa.ActionID] = sa.Args
			confirmMap[sa.ActionID] = sa.RequiresConfirm
		}
	}
	for _, act := range sctx.CandidateActions {
		actions = append(actions, map[string]any{
			"event_name":       "action:" + act.ID,
			"label":            act.Label,
			"description":      act.Description,
			"input_schema":     act.InputSchema,
			"prefilled_args":   prefilled[act.ID],
			"requires_confirm": !sctx.Brief.Trusted || act.ExecutionPolicy != ActionPolicyAuto || confirmMap[act.ID],
		})
	}
	if len(sctx.Brief.ExternalLinks) > 0 {
		actions = append(actions, map[string]any{
			"event_name":  "briefing.open_url",
			"label":       "Open link",
			"context_key": "url",
		})
	}
	if len(sctx.VaultNotes) > 0 {
		actions = append(actions, map[string]any{
			"event_name":  "briefing.open_vault",
			"label":       "Open prep note",
			"context_key": "vault,path,title",
		})
	}
	if len(sctx.Brief.AttachedSessions) > 0 {
		actions = append(actions, map[string]any{
			"event_name":  "briefing.open_session",
			"label":       "Open session",
			"context_key": "session_id",
		})
	}
	actions = append(actions,
		map[string]any{"event_name": "briefing.recheck", "label": "Recheck"},
		map[string]any{"event_name": "briefing.ack", "label": "Caught up"},
		map[string]any{"event_name": "briefing.snooze", "label": "Snooze", "context_key": "hours"},
		map[string]any{"event_name": "briefing.resolve", "label": "Finish & close"},
		map[string]any{"event_name": "briefing.open_thread", "label": "Open thread"},
		map[string]any{"event_name": "briefing.investigate", "label": "Investigate (assistant fallback)", "context_key": "prompt"},
	)
	return actions
}

func buildBriefingSurfaceSubagentPayload(sctx briefingSurfaceContext) (dataObj map[string]any, actionsList []map[string]any, intent string) {
	b := sctx.Brief
	recentEvents := make([]map[string]any, 0, len(sctx.RawEvents))
	for _, re := range sctx.RawEvents {
		summary := truncateText(re.Summary, 240)
		title := truncateText(re.Title, 120)
		if !b.Trusted {
			summary = wrapUntrustedEventData(summary)
		}
		recentEvents = append(recentEvents, map[string]any{
			"type":       re.EventType,
			"source":     re.Source,
			"actor":      re.Actor,
			"title":      title,
			"summary":    summary,
			"created_at": re.CreatedAt,
		})
	}
	dataObj = map[string]any{
		"id":                b.ID,
		"card_kind":         b.CardKind,
		"attention_kind":    b.AttentionKind,
		"workstream":        cmp.Or(b.WorkstreamLabel, b.WorkstreamKey),
		"goal_title":        b.GoalTitle,
		"headline":          b.Headline,
		"summary":           b.Summary,
		"suggested_action":  b.SuggestedAction,
		"due_at":            b.DueAt,
		"watch_condition":   b.WatchCondition,
		"facts":             b.Facts,
		"open_loops":        b.OpenLoops,
		"card_blocks":       b.CardBlocks,
		"tracks":            b.Tracks,
		"extracted_meta":    sctx.ExtractedMeta,
		"digest_summaries":  sctx.DigestSummaries,
		"vault_notes":       sctx.VaultNotes,
		"external_links":    b.ExternalLinks,
		"linked_topics":     b.LinkedTopics,
		"attached_sessions": b.AttachedSessions,
		"actions_taken":     b.ActionsTaken,
		"recent_events":     recentEvents,
	}
	actionsList = buildSurfaceActionSpecs(sctx)
	intent = strings.Join([]string{
		"Design a rich, scannable A2UI v0.9 card body for this expanded Briefing item.",
		"ANTI-REPETITION: The row header ABOVE this card already displays the headline, attention badge (Needs you / Upcoming / In progress), and live_status pill. NEVER repeat those inside the card.",
		"DEPTH: Synthesize concrete details from recent_events, digest_summaries, extracted_meta, vault_notes, tracks, and open_loops instead of echoing the summary sentence.",
		"LAYOUT: Use Metric tiles for numbers/bills/dates/diffs, KeyValue for sender/attendees/branch/attachments/deadlines, Callout for blockers/asks/prep takeaways, Table for PRs/tracks/schedules, and Accordion for long excerpts.",
		"DIRECT ACTIONS: Wire buttons using Event(\"action:<action_id>\", {...}) for Action Registry actions listed in actions, or Event(\"briefing.open_url\", {url: ...}) / Event(\"briefing.open_vault\", {vault, path, title}) / Event(\"briefing.open_session\", {session_id}) / Event(\"briefing.recheck\") / Event(\"briefing.ack\").",
		"Do NOT use assistant-proxy prompt buttons when a direct event applies. Never invent URLs, vault paths, or action IDs not present in data/actions.",
	}, "\n")
	return dataObj, actionsList, intent
}
