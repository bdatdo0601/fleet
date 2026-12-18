package assistant

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

const maxDigestExternalLinks = 8

func extractRawEventURL(ev events.Event) string {
	return cmp.Or(
		events.SanitizeExternalWebURL(ev.URL),
		events.PrimaryWebURL(events.NormalizeEventLinks(&ev)),
	)
}

func extractDigestLinksFromEvents(evs []events.Event, trusted bool) []events.EventLink {
	var collected []events.EventLink
	for _, ev := range evs {
		norm := events.NormalizeEventLinks(&ev)
		if len(norm) > 0 {
			collected = append(collected, norm...)
		}
		collected = append(collected, extractPayloadItemLinks(ev.Payload)...)
	}
	merged := events.MergeLinks(maxDigestExternalLinks, collected)
	if !trusted {
		merged = events.StripAppURLs(merged)
	}
	return merged
}

func extractPayloadItemLinks(payload map[string]any) []events.EventLink {
	if len(payload) == 0 {
		return nil
	}
	var out []events.EventLink
	addItem := func(m map[string]any) {
		rawURL := events.SanitizeExternalWebURL(strVal(m["url"]))
		if rawURL == "" {
			return
		}
		title := cleanEventText(strVal(m["title"]))
		src := cleanEventText(cmp.Or(strVal(m["sourceName"]), strVal(m["source"])))
		label := title
		if src != "" && title != "" {
			label = src + ": " + title
		}
		out = append(out, events.EventLink{
			Rel:      "article",
			Provider: "rss",
			Label:    truncateText(cmp.Or(label, src, rawURL), 64),
			URL:      rawURL,
		})
	}
	switch items := payload["items"].(type) {
	case []any:
		for _, el := range items {
			if m, ok := el.(map[string]any); ok {
				addItem(m)
			}
		}
	case []map[string]any:
		for _, m := range items {
			addItem(m)
		}
	}
	return out
}

func marshalExternalLinksJSON(links []events.EventLink) string {
	if len(links) == 0 {
		return "[]"
	}
	b, err := json.Marshal(links)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalExternalLinksJSON(raw string) []events.EventLink {
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "[]" || clean == "null" {
		return nil
	}
	var links []events.EventLink
	if err := json.Unmarshal([]byte(clean), &links); err != nil || len(links) == 0 {
		return nil
	}
	return events.MergeLinks(maxDigestExternalLinks, links)
}
