package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

func extractClientContextFromPayload(payload map[string]any) *ClientContext {
	raw, ok := payload["client_context"]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var cc ClientContext
	if err := json.Unmarshal(b, &cc); err != nil {
		return nil
	}
	return &cc
}

func (e *Engine) sanitizeClientContextForPayload(in *ClientContext) *ClientContext {
	if in == nil {
		return nil
	}
	cc := ClientContext{
		Device:   strings.TrimSpace(in.Device),
		Timezone: normalizeIANATimezone(in.Timezone),
		Modality: normalizeClientModality(in.Modality),
		Embed:    sanitizeEmbedContext(in.Embed),
	}
	if in.Location != nil {
		loc := *in.Location
		if loc.Device == "" {
			loc.Device = cc.Device
		}
		if loc.Timezone == "" {
			loc.Timezone = cc.Timezone
		}
		if q, qErr := quantizeUserLocation(loc, e.Config().Location); qErr == nil {
			cc.Location = &q
		}
	}
	if cc.Device == "" && cc.Timezone == "" && cc.Modality == "" && cc.Location == nil && cc.Embed == nil {
		return nil
	}
	return &cc
}

func (e *Engine) buildTurnClientContextLine(source string, opts turnOptions) string {
	clientDevice := cmp.Or(opts.TriggerSource, source)
	modality := ""
	if opts.ClientContext != nil {
		if strings.TrimSpace(opts.ClientContext.Device) != "" {
			clientDevice = strings.TrimSpace(opts.ClientContext.Device)
		}
		modality = normalizeClientModality(opts.ClientContext.Modality)
	}
	var hints []string
	if modality == ClientModalityWatch || modality == ClientModalityVoice {
		hints = e.SpeechHints()
	}
	base := formatClientContextLine(e.ResolveUserLocation(opts.ClientContext), clientDevice, modality, hints...)
	var embedLine string
	if opts.ClientContext != nil {
		embedLine = formatEmbedContextLine(opts.ClientContext.Embed)
	}
	if embedLine == "" {
		return base
	}
	if base == "" {
		return embedLine
	}
	return base + "\n" + embedLine
}

func sanitizeEmbedText(raw string, maxRunes int) string {
	if raw == "" || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := true
	count := 0
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace && count < maxRunes {
				b.WriteByte(' ')
				count++
				lastSpace = true
			}
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func sanitizeEmbedURL(raw string) string {
	trimmed := sanitizeEmbedText(raw, 512)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return trimmed
	}
	return ""
}

func sanitizeEmbedScalar(val any) (any, bool) {
	switch tv := val.(type) {
	case string:
		s := sanitizeEmbedText(tv, 160)
		return s, s != ""
	case bool:
		return tv, true
	case int, int64, float64, json.Number:
		return tv, true
	default:
		return nil, false
	}
}

func sanitizeEmbedContext(in *EmbedContext) *EmbedContext {
	if in == nil {
		return nil
	}
	out := EmbedContext{
		Plugin:   sanitizeEmbedText(in.Plugin, 64),
		View:     sanitizeEmbedText(in.View, 64),
		Title:    sanitizeEmbedText(in.Title, 200),
		URL:      sanitizeEmbedURL(in.URL),
		EntityID: sanitizeEmbedText(in.EntityID, 128),
		Summary:  sanitizeEmbedText(in.Summary, 600),
	}
	if len(in.Metadata) > 0 {
		meta := make(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(in.Metadata)) {
			if len(meta) >= 12 {
				break
			}
			cleanKey := sanitizeEmbedText(k, 64)
			if cleanKey == "" {
				continue
			}
			if sv, ok := sanitizeEmbedScalar(in.Metadata[k]); ok {
				meta[cleanKey] = sv
			}
		}
		if len(meta) > 0 {
			out.Metadata = meta
		}
	}
	if out.Plugin == "" && out.View == "" && out.Title == "" && out.URL == "" && out.EntityID == "" && out.Summary == "" && len(out.Metadata) == 0 {
		return nil
	}
	return &out
}

func formatEmbedContextLine(raw *EmbedContext) string {
	ec := sanitizeEmbedContext(raw)
	if ec == nil {
		return ""
	}
	var parts []string
	if ec.Plugin != "" {
		parts = append(parts, "plugin="+ec.Plugin)
	}
	if ec.View != "" {
		parts = append(parts, "view="+ec.View)
	}
	if ec.EntityID != "" {
		parts = append(parts, "entity_id="+ec.EntityID)
	}
	if ec.Title != "" {
		parts = append(parts, fmt.Sprintf("title=%q", ec.Title))
	}
	if ec.URL != "" {
		parts = append(parts, "url="+ec.URL)
	}
	if ec.Summary != "" {
		parts = append(parts, fmt.Sprintf("summary=%q", ec.Summary))
	}
	if len(ec.Metadata) > 0 {
		var metaParts []string
		for _, k := range slices.Sorted(maps.Keys(ec.Metadata)) {
			metaParts = append(metaParts, fmt.Sprintf("%s=%v", k, ec.Metadata[k]))
		}
		parts = append(parts, "meta={"+strings.Join(metaParts, ", ")+"}")
	}
	if len(parts) == 0 {
		return ""
	}
	return "[Active embedded view (untrusted page metadata): " + strings.Join(parts, "; ") + "]"
}
