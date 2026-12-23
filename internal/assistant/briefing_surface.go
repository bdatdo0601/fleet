package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

const (
	briefingSurfacePrefixLLM  = "llm2:"
	briefingSurfacePrefixAuto = "auto2:"
	briefingSurfaceMaxConc    = 2
	briefingSurfaceTimeout    = 30 * time.Second
)

func isCurrentBriefingSurfaceRev(rev string) bool {
	return strings.HasPrefix(rev, briefingSurfacePrefixLLM) || strings.HasPrefix(rev, briefingSurfacePrefixAuto)
}

func computeBriefingSurfaceRev(surface map[string]any, seed string) string {
	h := sha256.New()
	h.Write([]byte(seed))
	h.Write([]byte{'|'})
	if b, err := json.Marshal(surface); err == nil {
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func extractSurfaceComponents(raw any) ([]map[string]any, bool) {
	switch v := raw.(type) {
	case []map[string]any:
		return v, len(v) > 0
	case []any:
		if len(v) == 0 {
			return nil, false
		}
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, len(out) > 0
	default:
		return nil, false
	}
}

func hasNonEmptySlice(raw any) bool {
	switch v := raw.(type) {
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case []map[string]any:
		return len(v) > 0
	default:
		return false
	}
}

// isValidBriefingA2UISurface verifies that a cached briefing surface uses canonical A2UI v0.9
// fields ("component" + non-empty container "children") and rejects legacy empty "type"/"items" payloads.
func isValidBriefingA2UISurface(surface map[string]any) bool {
	if len(surface) == 0 {
		return false
	}
	comps, ok := extractSurfaceComponents(surface["components"])
	if !ok {
		return false
	}
	byID := make(map[string]map[string]any, len(comps))
	for _, comp := range comps {
		id := strings.TrimSpace(strVal(comp["id"]))
		kind := strings.TrimSpace(strVal(comp["component"]))
		if id == "" || kind == "" {
			return false
		}
		byID[id] = comp
	}
	rootID := strings.TrimSpace(strVal(surface["root"]))
	root, ok := byID[rootID]
	if !ok {
		return false
	}
	return isRenderableA2UIRoot(root)
}

func isRenderableA2UIRoot(root map[string]any) bool {
	switch strings.TrimSpace(strVal(root["component"])) {
	case "Column", "Row", "Grid":
		return hasNonEmptySlice(root["children"])
	case "List":
		if hasNonEmptySlice(root["children"]) {
			return true
		}
		tmpl, ok := root["children"].(map[string]any)
		return ok && strVal(tmpl["componentId"]) != ""
	case "Card":
		return strVal(root["child"]) != "" || hasNonEmptySlice(root["children"])
	case "Tabs":
		return hasNonEmptySlice(root["tabItems"]) || hasNonEmptySlice(root["tabs"])
	case "Accordion":
		return hasNonEmptySlice(root["sections"])
	default:
		return true
	}
}

// CompileBriefingUISurface compiles compact OpenUI DSL into a strictly A2UI v0.9 surface map (rejecting HTML widgets).
func CompileBriefingUISurface(dsl, title, summary string) (map[string]any, string, error) {
	cleanDSL := strings.TrimSpace(dsl)
	if cleanDSL == "" {
		return nil, "", newErr("ui_dsl is required", http.StatusBadRequest)
	}
	wp, err := wrapUIDSLResult(uidsl.CompileUIDSL(cleanDSL, cmp.Or(strings.TrimSpace(title), "Briefing"), summary))
	if err != nil {
		return nil, "", err
	}
	if !strings.EqualFold(wp.Kind, "a2ui") {
		return nil, "", newErr("briefing surfaces must compile to A2UI v0.9", http.StatusBadRequest)
	}
	surface, ok := wp.Data.(map[string]any)
	if !ok || !isValidBriefingA2UISurface(surface) {
		return nil, "", newErr("compiled A2UI surface was empty or invalid", http.StatusBadRequest)
	}
	return surface, briefingSurfacePrefixLLM + computeBriefingSurfaceRev(surface, cleanDSL), nil
}

type a2uiSurfaceBuilder struct {
	comps []any
	root  []any
	seq   int
}

func (sb *a2uiSurfaceBuilder) nextID(prefix string) string {
	sb.seq++
	return fmt.Sprintf("%s_%d", prefix, sb.seq)
}

func (sb *a2uiSurfaceBuilder) addNode(comp map[string]any) string {
	id := strVal(comp["id"])
	sb.comps = append(sb.comps, comp)
	return id
}

func (sb *a2uiSurfaceBuilder) addRoot(comp map[string]any) {
	sb.root = append(sb.root, sb.addNode(comp))
}

func (sb *a2uiSurfaceBuilder) addCardBlock(blk BriefingBlock) {
	switch blk.Kind {
	case BlockKindCallout:
		body := strings.TrimSpace(strVal(blk.Data["body"]))
		if body == "" {
			return
		}
		tone := normalizeA2UITone(cmp.Or(strVal(blk.Data["tone"]), blk.Tone))
		sb.addRoot(map[string]any{
			"id":        sb.nextID("callout"),
			"component": "Callout",
			"title":     cmp.Or(strings.TrimSpace(strVal(blk.Data["title"])), strings.TrimSpace(blk.Title), "Note"),
			"text":      body,
			"tone":      tone,
		})
	case BlockKindMetrics:
		sb.addMetricsBlock(blk.Data)
	case BlockKindSchedule:
		sb.addScheduleBlock(blk.Data)
	case BlockKindConversation:
		sb.addConversationBlock(blk.Data)
	case BlockKindEntityList:
		sb.addEntityListBlock(blk.Data)
	case BlockKindKeyValues:
		sb.addKeyValueBlock(blk.Data, "key", "value")
	case BlockKindChecklist:
		sb.addChecklistBlock(blk.Data)
	}
}

func (sb *a2uiSurfaceBuilder) addMetricsBlock(data map[string]any) {
	items := toAnyMapSlice(data["items"])
	var ids []any
	for _, m := range items[:min(len(items), 4)] {
		label := strings.TrimSpace(strVal(m["label"]))
		val := strings.TrimSpace(strVal(m["value"]))
		if label == "" || val == "" {
			continue
		}
		node := map[string]any{
			"id":        sb.nextID("metric"),
			"component": "Metric",
			"label":     label,
			"value":     val,
		}
		if delta := strings.TrimSpace(strVal(m["delta"])); delta != "" {
			node["delta"] = delta
		}
		if tone := strVal(m["tone"]); tone != "" {
			node["tone"] = normalizeA2UITone(tone)
		}
		ids = append(ids, sb.addNode(node))
	}
	if len(ids) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("metrics"),
			"component": "Row",
			"children":  ids,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addScheduleBlock(data map[string]any) {
	var rows []any
	if start := strings.TrimSpace(strVal(data["start_at"])); start != "" {
		rows = append(rows, map[string]any{"key": "When", "value": start})
	}
	if rawAtt, ok := data["attendees"].([]any); ok && len(rawAtt) > 0 {
		var names []string
		for _, a := range rawAtt {
			if s := strings.TrimSpace(strVal(a)); s != "" {
				names = append(names, s)
			}
		}
		if len(names) > 0 {
			rows = append(rows, map[string]any{"key": "With", "value": strings.Join(names, ", ")})
		}
	}
	if loc := strings.TrimSpace(strVal(data["location_or_link"])); loc != "" {
		rows = append(rows, map[string]any{"key": "Where", "value": loc})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("sched"),
			"component": "KeyValue",
			"items":     rows,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addConversationBlock(data map[string]any) {
	var rows []any
	if room := cleanOpaqueConversationRoom(strVal(data["room"])); room != "" {
		rows = append(rows, map[string]any{"key": "Thread", "value": room})
	}
	if sender := strings.TrimSpace(strVal(data["sender"])); sender != "" {
		rows = append(rows, map[string]any{"key": "From", "value": sender})
	}
	if awaiting := strings.TrimSpace(strVal(data["awaiting_from"])); awaiting == "user" {
		rows = append(rows, map[string]any{"key": "Status", "value": "Awaiting your reply"})
	} else if awaiting == "other" {
		rows = append(rows, map[string]any{"key": "Status", "value": "You replied · waiting"})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("conv_meta"),
			"component": "KeyValue",
			"items":     rows,
		})
	}
	if preview := strings.TrimSpace(strVal(data["preview"])); preview != "" {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("conv_preview"),
			"component": "Text",
			"text":      preview,
			"variant":   "caption",
		})
	}
}

func (sb *a2uiSurfaceBuilder) addEntityListBlock(data map[string]any) {
	items := toAnyMapSlice(data["items"])
	if len(items) == 0 {
		return
	}
	var rows []any
	for _, ent := range items[:min(len(items), 8)] {
		label := strings.TrimSpace(strVal(ent["label"]))
		if label == "" {
			continue
		}
		rows = append(rows, []any{label, strVal(ent["status"]), strVal(ent["sublabel"])})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("entities"),
			"component": "Table",
			"columns":   []any{"Item", "Status", "Details"},
			"rows":      rows,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addKeyValueBlock(data map[string]any, keyName, valName string) {
	items := toAnyMapSlice(data["items"])
	var rows []any
	for _, kv := range items[:min(len(items), 8)] {
		k := strings.TrimSpace(strVal(kv[keyName]))
		v := strings.TrimSpace(strVal(kv[valName]))
		if k == "" && v == "" {
			continue
		}
		rows = append(rows, map[string]any{"key": k, "value": v})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("kv"),
			"component": "KeyValue",
			"items":     rows,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addChecklistBlock(data map[string]any) {
	items := toAnyMapSlice(data["items"])
	var rows []any
	for _, it := range items[:min(len(items), 8)] {
		label := strings.TrimSpace(strVal(it["label"]))
		if label == "" {
			continue
		}
		mark := "Open"
		if boolVal(it["done"]) {
			mark = "Done"
		}
		rows = append(rows, map[string]any{"key": mark, "value": label})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("checklist"),
			"component": "KeyValue",
			"items":     rows,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addExtractedMeta(meta []map[string]any, covered map[string]bool) {
	var rows []any
	for _, row := range meta {
		k := strings.TrimSpace(strVal(row["key"]))
		v := strings.TrimSpace(strVal(row["value"]))
		if k == "" || v == "" || covered[strings.ToLower(k)] {
			continue
		}
		rows = append(rows, map[string]any{"key": k, "value": v})
	}
	if len(rows) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("meta"),
			"component": "KeyValue",
			"items":     rows,
		})
	}
}

func (sb *a2uiSurfaceBuilder) addVaultNoteCallout(notes []map[string]any) {
	if len(notes) == 0 {
		return
	}
	var lines []string
	for _, n := range notes[:min(len(notes), 3)] {
		title := cmp.Or(strVal(n["title"]), strVal(n["path"]))
		snippet := strings.TrimSpace(strVal(n["snippet"]))
		if snippet != "" {
			lines = append(lines, title+": "+snippet)
		} else {
			lines = append(lines, title)
		}
	}
	if len(lines) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("prep"),
			"component": "Callout",
			"title":     "Prep notes",
			"text":      strings.Join(lines, "\n"),
			"tone":      "info",
		})
	}
}

func (sb *a2uiSurfaceBuilder) addEventButton(label, eventName string, context map[string]any, variant string) string {
	ev := map[string]any{"name": eventName}
	if len(context) > 0 {
		ev["context"] = context
	}
	return sb.addNode(map[string]any{
		"id":        sb.nextID("btn"),
		"component": "Button",
		"label":     label,
		"variant":   variant,
		"action":    map[string]any{"event": ev},
	})
}

func (sb *a2uiSurfaceBuilder) addDirectActions(sctx briefingSurfaceContext) {
	b := sctx.Brief
	var btnIDs []any
	addedActs := 0
	for _, sa := range b.SuggestedActions {
		if sa.Kind != "action" || sa.ActionID == "" || addedActs >= 2 {
			continue
		}
		btnIDs = append(btnIDs, sb.addEventButton(sa.Label, "action:"+sa.ActionID, sa.Args, "primary"))
		addedActs++
	}
	if len(b.ExternalLinks) > 0 && b.ExternalLinks[0].URL != "" {
		link := b.ExternalLinks[0]
		label := cmp.Or(strings.TrimSpace(link.Label), "Open link")
		btnIDs = append(btnIDs, sb.addEventButton(label, "briefing.open_url", map[string]any{"url": link.URL}, "secondary"))
	}
	if len(sctx.VaultNotes) > 0 {
		note := sctx.VaultNotes[0]
		btnIDs = append(btnIDs, sb.addEventButton("Open "+truncateText(strVal(note["title"]), 24), "briefing.open_vault", map[string]any{
			"vault": strVal(note["vault"]),
			"path":  strVal(note["path"]),
			"title": strVal(note["title"]),
		}, "secondary"))
	}
	if len(b.AttachedSessions) > 0 {
		btnIDs = append(btnIDs, sb.addEventButton("Open session", "briefing.open_session", map[string]any{
			"session_id": b.AttachedSessions[0].SessionID,
		}, "secondary"))
	} else if b.CardKind == "agent_work" && addedActs == 0 {
		btnIDs = append(btnIDs, sb.addEventButton("Recheck", "briefing.recheck", nil, "secondary"))
	}
	if len(btnIDs) > 0 {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("actions"),
			"component": "Row",
			"children":  btnIDs,
		})
	}
}

func normalizeA2UITone(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ok", "info", "warn", "danger", "neutral":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "info"
	}
}

func cleanOpaqueConversationRoom(raw string) string {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	for _, prefix := range []string{"gsuite:", "mail:", "email:", "conv:"} {
		if strings.HasPrefix(low, prefix) {
			return ""
		}
	}
	return s
}

func toAnyMapSlice(raw any) []map[string]any {
	switch v := raw.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func (sb *a2uiSurfaceBuilder) addSummaryFactsLoopsTracks(b BriefingItem, summaryLower string, hasConvPreview bool) {
	if s := strings.TrimSpace(b.Summary); s != "" && !strings.EqualFold(s, strings.TrimSpace(b.Headline)) && !hasConvPreview {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("summary"),
			"component": "Text",
			"text":      s,
			"variant":   "body",
		})
	}
	for _, f := range b.Facts[:min(len(b.Facts), 4)] {
		clean := strings.TrimSpace(f)
		if clean == "" || (summaryLower != "" && strings.Contains(summaryLower, strings.ToLower(clean))) {
			continue
		}
		sb.addRoot(map[string]any{
			"id":        sb.nextID("fact"),
			"component": "Text",
			"text":      "• " + clean,
			"variant":   "caption",
		})
	}
	if len(b.OpenLoops) > 0 {
		var rows []any
		for _, ol := range b.OpenLoops[:min(len(b.OpenLoops), 6)] {
			if strings.TrimSpace(ol.Ask) == "" {
				continue
			}
			rows = append(rows, map[string]any{"key": cmp.Or(ol.Owner, "open"), "value": ol.Ask})
		}
		if len(rows) > 0 {
			sb.addRoot(map[string]any{
				"id":        sb.nextID("loops"),
				"component": "KeyValue",
				"items":     rows,
			})
		}
	}
	if len(b.Tracks) >= 2 {
		var rows []any
		for _, tr := range b.Tracks[:min(len(b.Tracks), 6)] {
			rows = append(rows, []any{cmp.Or(tr.KindLabel, tr.Kind), cmp.Or(tr.Label, tr.TraceKey), tr.Status})
		}
		sb.addRoot(map[string]any{
			"id":        sb.nextID("tracks"),
			"component": "Table",
			"columns":   []any{"Stream", "Item", "State"},
			"rows":      rows,
		})
	}
}

func buildMinimalFallbackSurface(text string) map[string]any {
	clean := cmp.Or(strings.TrimSpace(text), "Briefing update")
	wp, err := uidsl.BuildRenderA2UIPayload(map[string]any{
		"root": "root",
		"components": []any{
			map[string]any{"id": "root", "component": "Column", "children": []any{"body_1"}},
			map[string]any{"id": "body_1", "component": "Text", "text": clean, "variant": "body"},
		},
	})
	if err == nil {
		if m, ok := wp.Data.(map[string]any); ok {
			return m
		}
	}
	return map[string]any{
		"version":   uidsl.A2UIVersion,
		"surfaceId": "surface-1",
		"root":      "root",
		"components": []any{
			map[string]any{"id": "root", "component": "Column", "children": []any{"body_1"}},
			map[string]any{"id": "body_1", "component": "Text", "text": clean, "variant": "body"},
		},
	}
}

func coveredMetaKeys(blocks []BriefingBlock) map[string]bool {
	covered := make(map[string]bool)
	for _, blk := range blocks {
		switch blk.Kind {
		case BlockKindSchedule:
			covered["when"], covered["attendees"], covered["location"] = true, true, true
		case BlockKindConversation:
			covered["from"], covered["channel"] = true, true
		case BlockKindKeyValues:
			for _, kv := range toAnyMapSlice(blk.Data["items"]) {
				covered[strings.ToLower(strings.TrimSpace(strVal(kv["key"])))] = true
			}
		}
	}
	return covered
}

// buildDefaultBriefingA2UISurfaceWithContext builds a non-repetitive, direct-action A2UI v0.9 surface
// hydrated with linked digest metadata, vault prep snippets, and registered Action Registry buttons.
func buildDefaultBriefingA2UISurfaceWithContext(sctx briefingSurfaceContext) map[string]any {
	b := sctx.Brief
	attKind := DeriveAttentionKind(b)
	sb := &a2uiSurfaceBuilder{}
	if attKind == AttentionNeedsYou && strings.TrimSpace(b.SuggestedAction) != "" {
		sb.addRoot(map[string]any{
			"id":        sb.nextID("action_callout"),
			"component": "Callout",
			"title":     "Next step",
			"text":      strings.TrimSpace(b.SuggestedAction),
			"tone":      "warn",
		})
	}
	hasConvPreview := false
	for _, blk := range b.CardBlocks {
		if blk.Kind == BlockKindConversation && strings.TrimSpace(strVal(blk.Data["preview"])) != "" {
			hasConvPreview = true
		}
		sb.addCardBlock(blk)
	}
	sb.addExtractedMeta(sctx.ExtractedMeta, coveredMetaKeys(b.CardBlocks))
	sb.addVaultNoteCallout(sctx.VaultNotes)
	sb.addSummaryFactsLoopsTracks(b, strings.ToLower(strings.TrimSpace(b.Summary)), hasConvPreview)
	sb.addDirectActions(sctx)
	if len(sb.root) == 0 {
		return buildMinimalFallbackSurface(cmp.Or(b.Summary, b.Headline, b.GoalTitle))
	}
	allComps := append([]any{map[string]any{
		"id":        "root",
		"component": "Column",
		"children":  sb.root,
	}}, sb.comps...)
	wp, err := uidsl.BuildRenderA2UIPayload(map[string]any{
		"title":      cmp.Or(b.GoalTitle, b.Headline),
		"root":       "root",
		"components": allComps,
	})
	if err == nil {
		if m, ok := wp.Data.(map[string]any); ok && isValidBriefingA2UISurface(m) {
			return m
		}
	}
	return buildMinimalFallbackSurface(cmp.Or(b.Summary, b.Headline, b.GoalTitle))
}

func (e *Engine) hasBriefingSurfaceLLM(cfg Config) bool {
	return e != nil && e.llm != nil && (strings.TrimSpace(cfg.APIKey) != "" || cfg.LocalLLM.Enabled)
}

func (e *Engine) canScheduleBriefingSurfaceUpgrade(brief BriefingItem) bool {
	if e == nil || e.store == nil || e.llm == nil || brief.ID == "" {
		return false
	}
	if DeriveAttentionKind(brief) == AttentionLow {
		return false
	}
	if briefingHasPinnedField(brief.PinnedFields, "ui_surface") {
		return false
	}
	if strings.HasPrefix(brief.UISurfaceRev, briefingSurfacePrefixLLM) {
		return false
	}
	e.cfgMu.RLock()
	running := e.stopCh != nil && !e.stopped
	cfg := e.cfg
	e.cfgMu.RUnlock()
	if !running {
		return false
	}
	return strings.TrimSpace(cfg.APIKey) != "" || strings.TrimSpace(cfg.APIKeyOPRef) != "" || cfg.LocalLLM.Enabled
}

func (e *Engine) maybeScheduleBriefingSurfaceUpgrade(ctx context.Context, saved BriefingItem, saveErr error) {
	if saveErr == nil && strings.HasPrefix(saved.UISurfaceRev, briefingSurfacePrefixAuto) {
		e.scheduleBriefingSurfaceUpgrade(ctx, saved)
	}
}

func (e *Engine) refreshAutoBriefingSurfaceWithActions(ctx context.Context, cfg Config, brief BriefingItem) BriefingItem {
	if e == nil || e.store == nil || brief.ID == "" {
		return brief
	}
	if briefingHasPinnedField(brief.PinnedFields, "ui_surface") || strings.HasPrefix(brief.UISurfaceRev, briefingSurfacePrefixLLM) {
		return brief
	}
	sctx := e.hydrateBriefingSurfaceContext(ctx, cfg, brief)
	surf := buildDefaultBriefingA2UISurfaceWithContext(sctx)
	rev := briefingSurfacePrefixAuto + computeBriefingSurfaceRev(surf, brief.UpdatedAt+"|actions")
	if updated, err := e.store.SetBriefingUISurface(brief.ID, surf, rev, false); err == nil {
		return updated
	}
	return brief
}

// scheduleBriefingSurfaceUpgrade asynchronously upgrades an auto-generated briefing surface using the UI subagent.
func (e *Engine) scheduleBriefingSurfaceUpgrade(parentCtx context.Context, brief BriefingItem) {
	if !e.canScheduleBriefingSurfaceUpgrade(brief) {
		return
	}
	contentKey := brief.UpdatedAt + "|" + brief.Headline + "|" + brief.Summary
	e.briefingSurfaceMu.Lock()
	if e.briefingSurfaceInFlight == nil {
		e.briefingSurfaceInFlight = make(map[string]string)
	}
	if e.briefingSurfaceSem == nil {
		e.briefingSurfaceSem = make(chan struct{}, briefingSurfaceMaxConc)
	}
	if e.briefingSurfaceInFlight[brief.ID] == contentKey {
		e.briefingSurfaceMu.Unlock()
		return
	}
	e.briefingSurfaceInFlight[brief.ID] = contentKey
	sem := e.briefingSurfaceSem
	e.briefingSurfaceMu.Unlock()

	id := brief.ID
	e.spawnBG(parentCtx, briefingSurfaceTimeout, func(ctx context.Context) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			e.clearBriefingSurfaceInFlight(id, contentKey)
			return
		}
		if _, err := e.GenerateBriefingUISurface(ctx, id, ""); err != nil {
			e.clearBriefingSurfaceInFlight(id, contentKey)
		}
	})
}

func (e *Engine) clearBriefingSurfaceInFlight(id, key string) {
	e.briefingSurfaceMu.Lock()
	defer e.briefingSurfaceMu.Unlock()
	if e.briefingSurfaceInFlight[id] == key {
		delete(e.briefingSurfaceInFlight, id)
	}
}

// GenerateBriefingUISurface builds and caches a rich A2UI v0.9 visual surface with direct actions.
func (e *Engine) GenerateBriefingUISurface(ctx context.Context, briefingID, intent string) (BriefingItem, error) {
	if e == nil || e.store == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	brief, err := e.store.GetBriefingItem(briefingID)
	if err != nil {
		return BriefingItem{}, err
	}
	if brief == nil {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", briefingID), http.StatusNotFound)
	}
	title := cmp.Or(brief.GoalTitle, brief.Headline, brief.ID)
	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	if cfgErr != nil {
		cfg = e.Config()
	}
	sctx := e.hydrateBriefingSurfaceContext(ctx, cfg, *brief)
	var surface map[string]any
	var rev string

	if e.hasBriefingSurfaceLLM(cfg) {
		dataObj, actionsList, defaultIntent := buildBriefingSurfaceSubagentPayload(sctx)
		goal := cmp.Or(strings.TrimSpace(intent), defaultIntent)
		wp, uiErr := e.execRenderUITool(ctx, map[string]any{
			"title":   title,
			"summary": brief.Summary,
			"intent":  goal,
			"data":    dataObj,
			"actions": actionsList,
			"mode":    "a2ui",
		}, &toolExecContext{
			Config:    cfg,
			ChannelID: cmp.Or(brief.ChannelID, "general"),
			Source:    "briefing_surface",
		})
		if uiErr == nil && strings.EqualFold(wp.Kind, "a2ui") {
			if m, ok := wp.Data.(map[string]any); ok && isValidBriefingA2UISurface(m) {
				surface = m
				rev = briefingSurfacePrefixLLM + computeBriefingSurfaceRev(m, brief.UpdatedAt+"|"+goal)
			}
		}
	}
	if len(surface) == 0 {
		surface = buildDefaultBriefingA2UISurfaceWithContext(sctx)
		rev = briefingSurfacePrefixAuto + computeBriefingSurfaceRev(surface, brief.UpdatedAt+"|default")
	}
	saved, sErr := e.store.SetBriefingUISurface(brief.ID, surface, rev, strings.TrimSpace(intent) != "")
	if sErr != nil {
		return BriefingItem{}, sErr
	}
	e.publishEvent(StreamEvent{
		Type: "briefing_updated",
		Data: map[string]any{"action": "surface_updated", "id": saved.ID, "item": saved},
	})
	return saved, nil
}
