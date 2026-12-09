package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
	model := cmp.Or(tctx.Config.Models.Fast, concreteDefaultChat(tctx.Config))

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
				"\nReturn ONLY a corrected valid JSON object matching the schema."
		}
	}
	return WidgetPayload{}, lastErr
}

func buildUISubagentSystemPrompt(mode string) string {
	var b strings.Builder
	b.WriteString(generativeUISkill)
	b.WriteString("\n\n## Subagent Output Contract\n")
	b.WriteString("- Return ONLY a single valid JSON object (no surrounding prose).\n")
	switch mode {
	case "a2ui":
		b.WriteString("- Mode is forced to `a2ui`: return `{\"format\":\"dsl\",\"dsl\":\"...\",\"summary\":\"...\"}` using the OpenUI-style DSL.\n")
	case "html":
		b.WriteString("- Mode is forced to `html`: return `{\"format\":\"html\",\"html\":\"...\",\"summary\":\"...\"}` using self-contained inline HTML/CSS/SVG/JS.\n")
	default:
		b.WriteString("- Choose `format:\"dsl\"` (preferred for forms, dashboards, tables, tabs, triage) OR `format:\"html\"` (for custom SVG/Canvas charts or bespoke interactive tools).\n")
		b.WriteString("- Schema: `{\"format\":\"dsl|html\",\"dsl\":\"...\",\"html\":\"...\",\"summary\":\"1-2 sentence plain-text takeaway\"}`.\n")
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
	if lang, body, ok := unwrapSubagentFence(trimmed); ok {
		switch lang {
		case "ui", "openui":
			if mode == "html" {
				return WidgetPayload{}, newErr("render_ui mode=\"html\" requires HTML output, got DSL", http.StatusBadRequest)
			}
			return wrapUIDSLResult(uidsl.CompileUIDSL(body, title, summaryFallback))
		case "html":
			if mode == "a2ui" {
				return WidgetPayload{}, newErr("render_ui mode=\"a2ui\" requires DSL output, got HTML", http.StatusBadRequest)
			}
			return buildRenderWidgetPayload(map[string]any{
				"title":   title,
				"summary": summaryFallback,
				"html":    body,
			})
		default:
			trimmed = body
		}
	}

	var out uiSubagentOutput
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		if jsonBody := extractFirstJSONObject(trimmed); jsonBody != "" {
			if jErr := json.Unmarshal([]byte(jsonBody), &out); jErr != nil {
				return WidgetPayload{}, newErr("render_ui subagent returned invalid JSON: "+err.Error(), http.StatusBadRequest)
			}
		} else {
			return WidgetPayload{}, newErr("render_ui subagent returned invalid JSON: "+err.Error(), http.StatusBadRequest)
		}
	}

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

	summary := cmp.Or(strings.TrimSpace(out.Summary), summaryFallback)
	switch fmtKind {
	case "dsl", "a2ui", "ui", "openui":
		return wrapUIDSLResult(uidsl.CompileUIDSL(out.DSL, title, summary))
	case "html", "widget":
		return buildRenderWidgetPayload(map[string]any{
			"title":   title,
			"summary": summary,
			"html":    out.HTML,
		})
	default:
		return WidgetPayload{}, newErr(fmt.Sprintf("render_ui subagent returned unsupported format %q", out.Format), http.StatusBadRequest)
	}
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
