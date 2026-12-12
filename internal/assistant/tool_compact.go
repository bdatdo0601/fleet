package assistant

import (
	"encoding/json"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/mcpfmt"
)

type compactEventView struct {
	ID         int64  `json:"id"`
	Type       string `json:"type"`
	Severity   string `json:"severity"`
	Source     string `json:"source"`
	Actor      string `json:"actor,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Title      string `json:"title,omitempty"`
	Summary    string `json:"summary,omitempty"`
	CreatedAt  string `json:"created_at"`
	HasPayload bool   `json:"has_payload,omitempty"`
}

func (e *Engine) execFleetEventsListCompact(args map[string]any) (any, error) {
	if eventID := int64(intArg(args, "event_id", 0)); eventID > 0 {
		return e.deps.ListEvents(events.Filter{ID: eventID, Limit: 1})
	}
	limit := intArg(args, "limit", 20)
	if limit <= 0 {
		limit = 20
	}
	evs, err := e.deps.ListEvents(events.Filter{
		TypePrefix: strArg(args, "type"),
		Severity:   strArg(args, "severity"),
		Source:     strArg(args, "source"),
		Subject:    strArg(args, "subject"),
		Limit:      limit,
	})
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(strArg(args, "detail"), "full") {
		return evs, nil
	}
	out := make([]compactEventView, 0, len(evs))
	for _, ev := range evs {
		out = append(out, compactEventView{
			ID:         ev.ID,
			Type:       ev.Type,
			Severity:   ev.Severity,
			Source:     ev.Source,
			Actor:      ev.Actor,
			Subject:    ev.Subject,
			Title:      ev.Title,
			Summary:    ev.Summary,
			CreatedAt:  ev.CreatedAt,
			HasPayload: len(ev.Payload) > 0,
		})
	}
	return out, nil
}

func formatEventPayloadKV(payload map[string]any, maxBytes int) string {
	return mcpfmt.FormatKV(payload, maxBytes)
}

func formatEventDetailValue(v any, maxBytes int) string {
	if v == nil {
		return ""
	}
	if m, ok := v.(map[string]any); ok {
		return mcpfmt.FormatKV(m, maxBytes)
	}
	if ms, ok := v.(map[string]string); ok {
		if len(ms) == 0 {
			return ""
		}
		anyMap := make(map[string]any, len(ms))
		for k, val := range ms {
			anyMap[k] = val
		}
		return mcpfmt.FormatKV(anyMap, maxBytes)
	}
	compact, err := mcpfmt.MarshalCompact(v)
	if err != nil || compact == "" || compact == "{}" || compact == "null" {
		return ""
	}
	return mcpfmt.TruncateUTF8(compact, maxBytes)
}

func marshalCompactToolResult(res any) (string, error) {
	compact, err := mcpfmt.MarshalCompact(res)
	if err == nil {
		return compact, nil
	}
	b, mErr := json.Marshal(res)
	if mErr != nil {
		return "", mErr
	}
	return string(b), nil
}
