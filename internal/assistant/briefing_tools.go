package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) execFleetBriefingListTool(ctx context.Context, args map[string]any) (any, error) {
	board, err := e.getLiveBriefingBoard(ctx, e.nowUTC())
	if err != nil {
		return nil, err
	}
	wsFilter := normalizeWorkstreamKey(strArg(args, "workstream"))
	attFilter := NormalizeAttentionKind(strArg(args, "attention_kind"))
	ckFilter := strings.ToLower(strings.TrimSpace(strArg(args, "card_kind")))
	limit := intArg(args, "limit", 40)
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	items := make([]map[string]any, 0, min(len(board.Items), limit))
	for _, it := range board.Items {
		if wsFilter != "" && it.WorkstreamKey != wsFilter {
			continue
		}
		if attFilter != "" && it.AttentionKind != attFilter {
			continue
		}
		if ckFilter != "" && it.CardKind != ckFilter {
			continue
		}
		items = append(items, map[string]any{
			"id":               it.ID,
			"card_kind":        it.CardKind,
			"attention_kind":   it.AttentionKind,
			"workstream_key":   it.WorkstreamKey,
			"workstream_label": it.WorkstreamLabel,
			"goal_title":       it.GoalTitle,
			"headline":         it.Headline,
			"summary":          truncateText(it.Summary, 240),
			"live_status":      it.LiveStatus,
			"due_at":           it.DueAt,
			"state":            it.State,
			"priority_score":   it.PriorityScore,
			"facts":            it.Facts,
			"open_loops":       it.OpenLoops,
			"card_blocks":      it.CardBlocks,
			"has_ui_surface":   len(it.UISurface) > 0,
			"pinned_fields":    it.PinnedFields,
			"tracks_count":     len(it.Tracks),
			"updated_at":       it.UpdatedAt,
		})
		if len(items) >= limit {
			break
		}
	}
	return map[string]any{
		"items":       items,
		"workstreams": board.Workstreams,
		"counts":      board.Counts,
	}, nil
}

func decodeToolCardBlocks(raw any) []BriefingBlock {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []BriefingBlock
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return SanitizeBriefingBlocks(out)
}

func decodeToolStringSlice(raw any) []string {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []string
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

func decodeToolOpenLoops(raw any) []PacketOpenLoop {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []PacketOpenLoop
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return dedupeOpenLoops(out)
}

func decodeToolLinks(raw any) []events.EventLink {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []events.EventLink
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return dedupeBriefingExternalLinks(out, maxDigestExternalLinks)
}

func urgencyForAttentionKind(attKind string) string {
	switch attKind {
	case AttentionNeedsYou:
		return "action"
	case AttentionLow:
		return "low"
	case "":
		return ""
	default:
		return "fyi"
	}
}

type parsedBriefingUpsert struct {
	chID, cardKind, attKind, urgency string
	wsKey, wsLabel, goalTitle        string
	headline, summary, liveStatus    string
	dueAt, surfaceRev                string
	blocks                           []BriefingBlock
	facts, pinFields                 []string
	loops                            []PacketOpenLoop
	links                            []events.EventLink
	replaceBlocks                    bool
	surface                          map[string]any
}

func (e *Engine) parseBriefingUpsertArgs(args map[string]any, tctx *toolExecContext) (parsedBriefingUpsert, error) {
	chID := cmp.Or(strArg(args, "channel_id"), "general")
	if chID == "general" && tctx != nil && tctx.ChannelID != "" && tctx.ChannelID != "events" && tctx.ChannelID != "briefing" {
		chID = tctx.ChannelID
	}
	p := parsedBriefingUpsert{
		chID:          chID,
		cardKind:      strArg(args, "card_kind"),
		attKind:       NormalizeAttentionKind(strArg(args, "attention_kind")),
		wsKey:         normalizeWorkstreamKey(strArg(args, "workstream_key")),
		wsLabel:       strArg(args, "workstream_label"),
		goalTitle:     strArg(args, "goal_title"),
		headline:      strArg(args, "headline"),
		summary:       strArg(args, "summary"),
		liveStatus:    strArg(args, "live_status"),
		dueAt:         strArg(args, "due_at"),
		blocks:        decodeToolCardBlocks(args["card_blocks"]),
		facts:         decodeToolStringSlice(args["facts"]),
		loops:         decodeToolOpenLoops(args["open_loops"]),
		links:         decodeToolLinks(args["external_links"]),
		pinFields:     decodeToolStringSlice(args["pin_fields"]),
		replaceBlocks: boolVal(args["replace_card_blocks"]),
	}
	p.urgency = urgencyForAttentionKind(p.attKind)
	if dsl := strArg(args, "ui_dsl"); dsl != "" {
		compiled, rev, err := CompileBriefingUISurface(dsl, cmp.Or(p.goalTitle, p.headline, "Briefing"), p.summary)
		if err != nil {
			return parsedBriefingUpsert{}, err
		}
		p.surface, p.surfaceRev = compiled, rev
		p.pinFields = addPinnedField(p.pinFields, "ui_surface")
	}
	if p.wsKey != "" {
		p.pinFields = addPinnedField(p.pinFields, "workstream")
		if ws, _ := e.store.GetWorkstream(p.wsKey); ws == nil {
			_, _ = e.store.UpsertWorkstream(BriefingWorkstream{
				Key: p.wsKey, Label: cmp.Or(p.wsLabel, p.wsKey), Origin: "user", Status: "active",
			})
		}
	}
	if p.goalTitle != "" {
		p.pinFields = addPinnedField(p.pinFields, "goal_title")
	}
	return p, nil
}

func (e *Engine) applyBriefingUpsertFields(
	ctx context.Context,
	existing *BriefingItem,
	args map[string]any,
	tctx *toolExecContext,
) (BriefingItem, error) {
	p, err := e.parseBriefingUpsertArgs(args, tctx)
	if err != nil {
		return BriefingItem{}, err
	}
	nowISO := formatTimerUTC(e.nowUTC())
	var saved BriefingItem
	if existing != nil {
		saved, err = e.store.UpdateBriefingFromTriage(existing.ID, BriefingUpdatePatch{
			ChannelID: p.chID, CardKind: p.cardKind, AttentionKind: p.attKind, Urgency: p.urgency,
			WorkstreamKey: p.wsKey, WorkstreamLabel: p.wsLabel, GoalTitle: p.goalTitle,
			Headline: cmp.Or(p.headline, p.goalTitle), Summary: p.summary, LiveStatus: p.liveStatus,
			DueAt: p.dueAt, Facts: p.facts, ReplaceFacts: args["facts"] != nil,
			OpenLoops: p.loops, ReplaceLoops: args["open_loops"] != nil, ExternalLinks: p.links,
			CardBlocks: p.blocks, ReplaceCardBlocks: p.replaceBlocks,
			UISurface: p.surface, UISurfaceRev: p.surfaceRev, PinFields: p.pinFields, ForcePinnedOverride: true,
		}, "", "")
	} else {
		if cmp.Or(p.goalTitle, p.headline) == "" {
			return BriefingItem{}, newErr("headline or goal_title is required when creating a briefing", http.StatusBadRequest)
		}
		saved, err = e.store.CreateBriefingItem(BriefingItem{
			ChannelID: p.chID, Category: cmp.Or(strArg(args, "category"), p.cardKind, "custom"),
			CardKind: cmp.Or(p.cardKind, "custom"), AttentionKind: cmp.Or(p.attKind, AttentionFYI),
			WorkstreamKey: p.wsKey, WorkstreamLabel: p.wsLabel, GoalTitle: p.goalTitle, DueAt: p.dueAt,
			Headline: cmp.Or(p.goalTitle, p.headline), Summary: p.summary, LiveStatus: p.liveStatus,
			Urgency: cmp.Or(p.urgency, "fyi"), PriorityScore: intArg(args, "priority_score", 50),
			Facts: p.facts, OpenLoops: p.loops, ExternalLinks: p.links, CardBlocks: p.blocks,
			UISurface: p.surface, UISurfaceRev: p.surfaceRev, PinnedFields: p.pinFields,
			Trusted: true, State: BriefingStateActive, CreatedAt: nowISO, UpdatedAt: nowISO,
		}, "", "")
	}
	if err != nil {
		return BriefingItem{}, err
	}
	if uiIntent := strArg(args, "ui_intent"); uiIntent != "" && len(p.surface) == 0 {
		if withSurf, sErr := e.GenerateBriefingUISurface(ctx, saved.ID, uiIntent); sErr == nil {
			saved = withSurf
		}
	}
	return saved, nil
}

func (e *Engine) execFleetBriefingUpsertTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_briefing_upsert is forbidden during untrusted event turns", http.StatusForbidden)
	}
	var existing *BriefingItem
	if id := strArg(args, "id"); id != "" {
		found, err := e.store.GetBriefingItem(id)
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, newErr("briefing not found", http.StatusNotFound)
		}
		existing = found
	}
	saved, err := e.applyBriefingUpsertFields(ctx, existing, args, tctx)
	if err != nil {
		return nil, err
	}
	for _, srcID := range decodeToolStringSlice(args["merge_from_ids"]) {
		if srcID != "" && srcID != saved.ID {
			_, _ = e.MergeBriefingsAction(ctx, saved.ID, srcID, "Merged by assistant")
		}
	}
	e.publishEvent(StreamEvent{
		Type: "briefing_updated",
		Data: map[string]any{"action": "upserted", "id": saved.ID, "item": saved},
	})
	e.publishEvent(StreamEvent{
		Type: "attention_updated",
		Data: map[string]any{"kind": "briefing", "id": saved.ID, "action": "upsert"},
	})
	return map[string]any{"ok": true, "id": saved.ID, "item": saved}, nil
}

func (e *Engine) execFleetWorkstreamListTool(args map[string]any) (any, error) {
	includeArchived := boolVal(args["include_archived"])
	list, err := e.store.ListWorkstreams(includeArchived)
	if err != nil {
		return nil, err
	}
	return map[string]any{"workstreams": list}, nil
}

func (e *Engine) execFleetWorkstreamUpsertTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_workstream_upsert is forbidden during untrusted event turns", http.StatusForbidden)
	}
	if mergeFrom := strArg(args, "merge_from_key"); mergeFrom != "" {
		targetKey := cmp.Or(strArg(args, "key"), strArg(args, "target_key"))
		ws, moved, err := e.store.MergeWorkstreams(mergeFrom, targetKey)
		if err != nil {
			return nil, err
		}
		e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "workstream_merged", "key": ws.Key}})
		return map[string]any{"ok": true, "workstream": ws, "moved_count": moved}, nil
	}
	var rules WorkstreamMatchRules
	if rawRules, ok := args["match_rules"].(map[string]any); ok {
		b, _ := json.Marshal(rawRules)
		_ = json.Unmarshal(b, &rules)
	}
	status := "active"
	if boolVal(args["archive"]) {
		status = "archived"
	}
	ws, err := e.store.UpsertWorkstream(BriefingWorkstream{
		Key:          strArg(args, "key"),
		Label:        strArg(args, "label"),
		Description:  strArg(args, "description"),
		MatchRules:   rules,
		PriorityBias: strArg(args, "priority_bias"),
		Pinned:       boolVal(args["pinned"]),
		Position:     intArg(args, "position", 0),
		Origin:       "user",
		Status:       status,
	})
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "workstream_updated", "key": ws.Key}})
	return map[string]any{"ok": true, "workstream": ws}, nil
}
