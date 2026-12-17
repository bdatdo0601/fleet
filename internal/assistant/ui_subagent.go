package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	uiSubagentMaxDataBytes = 24 * 1024
	uiSubagentMaxTokens    = 2400
)

type uiSubagentOutput struct {
	Format  string `json:"format"`
	DSL     string `json:"dsl"`
	HTML    string `json:"html"`
	Summary string `json:"summary"`
}

func (e *Engine) execRenderUITool(ctx context.Context, args map[string]any, tctx *toolExecContext) (WidgetPayload, error) {
	title := strArg(args, "title")
	if title == "" {
		return WidgetPayload{}, newErr("render_ui requires a non-empty title", http.StatusBadRequest)
	}
	summary := strArg(args, "summary")
	if dsl := strArg(args, "dsl"); dsl != "" {
		return wrapUIDSLResult(uidsl.CompileUIDSL(dsl, title, summary))
	}
	intent := firstNonEmptyString(args, "intent", "goal", "description")
	if intent == "" {
		return WidgetPayload{}, newErr("render_ui requires either dsl or intent", http.StatusBadRequest)
	}
	if e == nil || e.llm == nil {
		return WidgetPayload{}, newErr("LLM client unavailable for render_ui subagent", http.StatusServiceUnavailable)
	}
	if tctx == nil {
		return WidgetPayload{}, newErr("render_ui execution context unavailable", http.StatusInternalServerError)
	}

	mode := strings.ToLower(cmp.Or(strArg(args, "mode"), "auto"))
	switch mode {
	case "auto", "a2ui", "html":
	default:
		return WidgetPayload{}, newErr(fmt.Sprintf("render_ui mode must be auto, a2ui, or html (got %q)", mode), http.StatusBadRequest)
	}

	sysPrompt := buildUISubagentSystemPrompt(mode)
	userPrompt := buildUISubagentUserPrompt(title, summary, intent, mode, args)
	model := cmp.Or(strings.TrimSpace(tctx.Config.Models.UI), strings.TrimSpace(tctx.Config.Models.Fast), concreteDefaultChat(tctx.Config))

	var lastErr error
	curPrompt := userPrompt
	lane := "foreground"
	if isBackgroundTurnSource(tctx.Source) {
		lane = "background"
	}
	for attempt := range 2 {
		uCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
			Lane:       lane,
			Module:     "ui_subagent",
			Stream:     "ui_subagent.render",
			ChannelID:  tctx.ChannelID,
			TopicID:    tctx.TopicID,
			IsFallback: attempt > 0,
		})
		raw, err := e.llm.CompleteText(uCtx, tctx.Config, model, sysPrompt, curPrompt, uiSubagentMaxTokens)
		if err != nil {
			return WidgetPayload{}, err
		}
		wp, parseErr := compileUISubagentResponse(raw, title, summary, mode)
		if parseErr == nil {
			return wp, nil
		}
		lastErr = parseErr
		if attempt == 0 {
			curPrompt = userPrompt + "\n\nPrevious output failed validation with error: " + parseErr.Error() +
				"\n" + uiSubagentRetryInstruction(mode)
		}
	}
	return WidgetPayload{}, lastErr
}

func uiSubagentRetryInstruction(mode string) string {
	switch mode {
	case "a2ui":
		return "Return ONLY a corrected valid <a2ui>...</a2ui> block (with optional <summary>...</summary>)."
	case "html":
		return "Return ONLY a corrected self-contained ```html ... ``` block (with optional <summary>...</summary>)."
	default:
		return "Return ONLY a corrected <a2ui>...</a2ui> block OR a ```html ... ``` block (with optional <summary>...</summary>)."
	}
}

func buildUISubagentSystemPrompt(mode string) string {
	var b strings.Builder
	b.WriteString(generativeUISkill)
	b.WriteString("\n\n## Subagent Output Contract\n")
	switch mode {
	case "a2ui":
		b.WriteString("- Mode is forced to `a2ui`: return ONLY a `<a2ui>...</a2ui>` block using A2UI Express / Fleet UI DSL (plus an optional `<summary>1-2 sentence plain-text takeaway</summary>`).\n")
		b.WriteString("- Do NOT wrap the DSL inside JSON or add surrounding prose.\n")
	case "html":
		b.WriteString("- Mode is forced to `html`: return ONLY a self-contained inline HTML/CSS/SVG/JS widget inside a ```html ... ``` code fence (plus an optional `<summary>1-2 sentence plain-text takeaway</summary>`).\n")
		b.WriteString("- Do NOT wrap the HTML inside JSON or add surrounding prose.\n")
	default:
		b.WriteString("- Choose `<a2ui>...</a2ui>` (preferred for forms, dashboards, bar/line charts, sparklines, progress, callouts, accordions, code snippets, tables, cards, tabs, triage) OR ```html ... ``` (for custom SVG/Canvas charts or bespoke interactive tools).\n")
		b.WriteString("- Optionally include `<summary>1-2 sentence plain-text takeaway</summary>` outside the UI block.\n")
		b.WriteString("- Return ONLY the UI block (and optional `<summary>`) with no surrounding prose or JSON wrapper.\n")
	}
	return b.String()
}

func buildUISubagentUserPrompt(title, summary, intent, mode string, args map[string]any) string {
	payload := map[string]any{
		"title":  title,
		"intent": intent,
		"mode":   mode,
	}
	if summary != "" {
		payload["summary"] = summary
	}
	if data, ok := args["data"]; ok && data != nil {
		payload["data"] = data
	}
	if inputs, ok := args["inputs"]; ok && inputs != nil {
		payload["inputs"] = inputs
	}
	if actions, ok := args["actions"]; ok && actions != nil {
		payload["actions"] = actions
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Sprintf("title: %s\nintent: %s\nmode: %s", title, intent, mode)
	}
	if len(raw) > uiSubagentMaxDataBytes {
		return string(raw[:uiSubagentMaxDataBytes]) + "\n... (truncated)"
	}
	return string(raw)
}

func compileUISubagentResponse(raw, title, summaryFallback, mode string) (WidgetPayload, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return WidgetPayload{}, newErr("render_ui subagent returned empty output", http.StatusBadGateway)
	}
	extractedSummary, remaining, _ := extractSubagentTag(trimmed, "summary")
	summary := cmp.Or(strings.TrimSpace(extractedSummary), summaryFallback)
	remaining = strings.TrimSpace(remaining)

	if a2uiBody, _, hasA2UI := extractSubagentTag(remaining, "a2ui"); hasA2UI {
		if mode == "html" {
			return WidgetPayload{}, newErr("render_ui mode=\"html\" requires HTML output, got <a2ui>", http.StatusBadRequest)
		}
		return wrapUIDSLResult(uidsl.CompileUIDSL(a2uiBody, title, summary))
	}

	if lang, body, ok := unwrapSubagentFence(remaining); ok {
		wp, handled, err := compileUISubagentFence(lang, body, title, summary, mode)
		if handled {
			return wp, err
		}
		remaining = body
	}

	if out, ok, err := parseUISubagentJSON(remaining); err != nil {
		return WidgetPayload{}, err
	} else if ok {
		return compileUISubagentJSONOut(out, title, summary, mode)
	}

	if mode != "html" && remaining != "" {
		return wrapUIDSLResult(uidsl.CompileUIDSL(remaining, title, summary))
	}
	return WidgetPayload{}, newErr("render_ui subagent returned invalid output", http.StatusBadRequest)
}

func compileUISubagentFence(lang, body, title, summary, mode string) (WidgetPayload, bool, error) {
	switch lang {
	case "a2ui", "a2ui-express", "express", "ui", "openui":
		if mode == "html" {
			return WidgetPayload{}, true, newErr("render_ui mode=\"html\" requires HTML output, got DSL", http.StatusBadRequest)
		}
		wp, err := wrapUIDSLResult(uidsl.CompileUIDSL(body, title, summary))
		return wp, true, err
	case "html":
		if mode == "a2ui" {
			return WidgetPayload{}, true, newErr("render_ui mode=\"a2ui\" requires DSL output, got HTML", http.StatusBadRequest)
		}
		wp, err := buildRenderWidgetPayload(map[string]any{
			"title":   title,
			"summary": summary,
			"html":    body,
		})
		return wp, true, err
	default:
		return WidgetPayload{}, false, nil
	}
}

func compileUISubagentJSONOut(out uiSubagentOutput, title, summary, mode string) (WidgetPayload, error) {
	fmtKind := strings.ToLower(strings.TrimSpace(out.Format))
	if fmtKind == "" {
		if strings.TrimSpace(out.HTML) != "" {
			fmtKind = "html"
		} else if strings.TrimSpace(out.DSL) != "" {
			fmtKind = "dsl"
		}
	}
	if mode == "a2ui" && fmtKind == "html" {
		return WidgetPayload{}, newErr("render_ui mode=\"a2ui\" cannot return HTML", http.StatusBadRequest)
	}
	if mode == "html" && fmtKind == "dsl" {
		return WidgetPayload{}, newErr("render_ui mode=\"html\" cannot return DSL", http.StatusBadRequest)
	}

	finalSummary := cmp.Or(strings.TrimSpace(out.Summary), summary)
	switch fmtKind {
	case "dsl", "a2ui", "ui", "openui":
		return wrapUIDSLResult(uidsl.CompileUIDSL(out.DSL, title, finalSummary))
	case "html", "widget":
		return buildRenderWidgetPayload(map[string]any{
			"title":   title,
			"summary": finalSummary,
			"html":    out.HTML,
		})
	default:
		return WidgetPayload{}, newErr(fmt.Sprintf("render_ui subagent returned unsupported format %q", out.Format), http.StatusBadRequest)
	}
}

func normalizeOptionalUIModelSlot(mp map[string]any, aliases map[string]string, localEnabled bool, cleanPatch map[string]any, probeModels *[]string) error {
	rawUI, exists := mp["ui"]
	if !exists {
		return nil
	}
	if rawUI == nil {
		cleanPatch["ui"] = ""
		return nil
	}
	sv, ok := rawUI.(string)
	if !ok {
		return newErr("models.ui must be a string", http.StatusBadRequest)
	}
	if strings.TrimSpace(sv) == "" {
		cleanPatch["ui"] = ""
		return nil
	}
	slug, rErr := resolveModelSlotInput(sv, aliases, localEnabled)
	if rErr != nil {
		return newErr(fmt.Sprintf("models.ui: %v", rErr), http.StatusBadRequest)
	}
	cleanPatch["ui"] = slug
	if !slices.Contains(*probeModels, slug) {
		*probeModels = append(*probeModels, slug)
	}
	return nil
}

func parseUISubagentJSON(trimmed string) (uiSubagentOutput, bool, error) {
	var out uiSubagentOutput
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
			return uiSubagentOutput{}, false, newErr("render_ui subagent returned invalid JSON: "+err.Error(), http.StatusBadRequest)
		}
		return out, true, nil
	}
	if jsonBody := extractFirstJSONObject(trimmed); jsonBody != "" {
		if err := json.Unmarshal([]byte(jsonBody), &out); err == nil {
			return out, true, nil
		}
	}
	return uiSubagentOutput{}, false, nil
}

func extractSubagentTag(src, tagName string) (body, rest string, found bool) {
	openTag := "<" + tagName + ">"
	closeTag := "</" + tagName + ">"
	openIdx := indexFold(src, openTag)
	if openIdx < 0 {
		return "", src, false
	}
	bodyStart := openIdx + len(openTag)
	relClose := indexFold(src[bodyStart:], closeTag)
	if relClose < 0 {
		return "", src, false
	}
	closeIdx := bodyStart + relClose
	body = strings.TrimSpace(src[bodyStart:closeIdx])
	rest = strings.TrimSpace(src[:openIdx] + "\n" + src[closeIdx+len(closeTag):])
	return body, rest, true
}

func unwrapSubagentFence(raw string) (lang, body string, ok bool) {
	if !strings.HasPrefix(raw, "```") {
		return "", "", false
	}
	firstLine, rest, found := strings.Cut(raw, "\n")
	if !found {
		return "", "", false
	}
	before, after, hasClose := strings.CutLast(rest, "```")
	if !hasClose || strings.TrimSpace(after) != "" {
		return "", "", false
	}
	lang = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(firstLine, "```")))
	return lang, strings.TrimSpace(before), true
}

func extractFirstJSONObject(s string) string {
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return ""
}
