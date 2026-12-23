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

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func computeBriefingSurfaceRev(surface map[string]any, seed string) string {
	h := sha256.New()
	h.Write([]byte(seed))
	h.Write([]byte{'|'})
	if b, err := json.Marshal(surface); err == nil {
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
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
	if !ok || len(surface) == 0 {
		return nil, "", newErr("compiled A2UI surface was empty", http.StatusBadRequest)
	}
	return surface, computeBriefingSurfaceRev(surface, cleanDSL), nil
}

func buildFallbackBriefingA2UISurface(b BriefingItem) map[string]any {
	components := []map[string]any{
		{
			"id":    "root",
			"type":  "Column",
			"gap":   "sm",
			"items": []string{},
		},
	}
	var rootItems []string
	add := func(comp map[string]any) {
		id := strVal(comp["id"])
		rootItems = append(rootItems, id)
		components = append(components, comp)
	}
	if b.Summary != "" {
		add(map[string]any{"id": "summary", "type": "Text", "text": b.Summary})
	}
	if b.LiveStatus != "" {
		tone := "info"
		if DeriveAttentionKind(b) == AttentionNeedsYou {
			tone = "warn"
		}
		add(map[string]any{"id": "status", "type": "Badge", "label": b.LiveStatus, "tone": tone})
	}
	if len(b.Facts) > 0 {
		for i, f := range b.Facts[:min(len(b.Facts), 5)] {
			add(map[string]any{"id": fmt.Sprintf("fact_%d", i), "type": "Text", "text": "• " + f})
		}
	}
	if len(b.OpenLoops) > 0 {
		var rows []map[string]any
		for _, ol := range b.OpenLoops[:min(len(b.OpenLoops), 6)] {
			rows = append(rows, map[string]any{"key": cmp.Or(ol.Owner, "open"), "value": ol.Ask})
		}
		add(map[string]any{"id": "loops", "type": "KeyValue", "items": rows})
	}
	if len(b.Tracks) > 0 {
		var rows [][]string
		for _, tr := range b.Tracks[:min(len(b.Tracks), 6)] {
			rows = append(rows, []string{cmp.Or(tr.KindLabel, tr.Kind), cmp.Or(tr.Label, tr.TraceKey), tr.Status})
		}
		add(map[string]any{
			"id":      "tracks",
			"type":    "Table",
			"columns": []string{"Stream", "Item", "State"},
			"rows":    rows,
		})
	}
	components[0]["items"] = rootItems
	return map[string]any{
		"root":       "root",
		"components": components,
		"dataModel":  map[string]any{},
	}
}

// GenerateBriefingUISurface builds and caches an A2UI v0.9 visual surface for a BriefingItem using the UI subagent
// (or a deterministic fallback layout when LLM config is absent).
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
	var surface map[string]any
	var rev string

	cfg := e.Config()
	if e.llm != nil && (strings.TrimSpace(cfg.APIKey) != "" || cfg.LocalLLM.Enabled) {
		dataObj := map[string]any{
			"id":             brief.ID,
			"card_kind":      brief.CardKind,
			"attention_kind": brief.AttentionKind,
			"goal_title":     brief.GoalTitle,
			"headline":       brief.Headline,
			"summary":        brief.Summary,
			"live_status":    brief.LiveStatus,
			"facts":          brief.Facts,
			"open_loops":     brief.OpenLoops,
			"card_blocks":    brief.CardBlocks,
			"tracks":         brief.Tracks,
		}
		goal := cmp.Or(strings.TrimSpace(intent), "Build a compact, scannable A2UI summary card showing status, key details, open loops, and clear next actions.")
		wp, uiErr := e.execRenderUITool(ctx, map[string]any{
			"title":   title,
			"summary": brief.Summary,
			"intent":  goal,
			"data":    dataObj,
			"mode":    "a2ui",
		}, &toolExecContext{
			Config:    cfg,
			ChannelID: cmp.Or(brief.ChannelID, "general"),
			Source:    "briefing_surface",
		})
		if uiErr == nil && strings.EqualFold(wp.Kind, "a2ui") {
			if m, ok := wp.Data.(map[string]any); ok && len(m) > 0 {
				surface = m
				rev = computeBriefingSurfaceRev(m, brief.UpdatedAt+"|"+goal)
			}
		}
	}
	if len(surface) == 0 {
		surface = buildFallbackBriefingA2UISurface(*brief)
		rev = computeBriefingSurfaceRev(surface, brief.UpdatedAt+"|fallback")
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
