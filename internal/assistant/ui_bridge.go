package assistant

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func wrapUIDSLResult(wp uidsl.WidgetPayload, err error) (WidgetPayload, error) {
	if err != nil {
		return WidgetPayload{}, newErr(err.Error(), http.StatusBadRequest)
	}
	return wp, nil
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strArg(m, k); s != "" {
			return s
		}
	}
	return ""
}

func extractFencedUIWidgets(e *Engine, content string) (string, []WidgetPayload) {
	if content == "" {
		return "", nil
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	outLines := make([]string, 0, len(lines))
	var extracted []WidgetPayload

	for i := 0; i < len(lines); {
		fenceChar, fenceLen, lang, ok := matchFencedUIBlockOpen(lines[i])
		if !ok {
			outLines = append(outLines, lines[i])
			i++
			continue
		}
		closeIdx := -1
		for j := i + 1; j < len(lines); j++ {
			if isClosingFenceLine(lines[j], fenceChar, fenceLen) {
				closeIdx = j
				break
			}
		}
		if closeIdx == -1 {
			outLines = append(outLines, lines[i])
			i++
			continue
		}
		body := strings.Join(lines[i+1:closeIdx], "\n")
		if wp, parsed := parseRescuedFencedUI(e, lang, body); parsed {
			extracted = append(extracted, wp)
			i = closeIdx + 1
			continue
		}
		outLines = append(outLines, lines[i:closeIdx+1]...)
		i = closeIdx + 1
	}

	if len(extracted) == 0 {
		return strings.TrimSpace(content), nil
	}
	cleaned := collapseExtraBlankLines(strings.Join(outLines, "\n"))
	return strings.TrimSpace(cleaned), extracted
}

func matchFencedUIBlockOpen(line string) (fenceChar byte, fenceLen int, lang string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, "", false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(trimmed[count:])
	if ch == '`' && strings.Contains(info, "`") {
		return 0, 0, "", false
	}
	fields := strings.Fields(info)
	if len(fields) == 0 {
		return 0, 0, "", false
	}
	tag := strings.ToLower(fields[0])
	switch tag {
	case "render_card", "render_a2ui", "a2ui", "render_widget", "ui", "openui":
		return ch, count, tag, true
	default:
		return 0, 0, "", false
	}
}

func isClosingFenceLine(line string, ch byte, minLen int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < minLen {
		return false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	return count >= minLen && strings.TrimSpace(trimmed[count:]) == ""
}

func parseRescuedFencedUI(e *Engine, lang, body string) (WidgetPayload, bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return WidgetPayload{}, false
	}
	switch lang {
	case "render_card":
		var args map[string]any
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return WidgetPayload{}, false
		}
		if e == nil {
			return WidgetPayload{}, false
		}
		wp, err := e.buildRenderCardPayload(args)
		return wp, err == nil
	case "render_a2ui", "a2ui":
		var args map[string]any
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			return WidgetPayload{}, false
		}
		wp, err := uidsl.BuildRenderA2UIPayload(args)
		return wp, err == nil
	case "render_widget":
		var args map[string]any
		if strings.HasPrefix(trimmed, "{") {
			if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
				return WidgetPayload{}, false
			}
		} else {
			args = map[string]any{"title": "Interactive Widget", "html": trimmed}
		}
		wp, err := buildRenderWidgetPayload(args)
		return wp, err == nil
	case "ui", "openui":
		wp, err := uidsl.CompileUIDSL(trimmed, "Interactive View", "")
		return wp, err == nil
	default:
		return WidgetPayload{}, false
	}
}

func collapseExtraBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blanks := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			blanks++
			if blanks <= 1 {
				out = append(out, "")
			}
			continue
		}
		blanks = 0
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
