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

func isBuiltInSlackerStreamEvent(ev events.Event) bool {
	if ev.Payload == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(strVal(ev.Payload["origin_plugin"])), "slacker") &&
		strings.TrimSpace(strVal(ev.Payload["stream_source"])) != ""
}

func stripUntrustedAppURLs(links []events.EventLink, keepSlackerNative bool) []events.EventLink {
	if !keepSlackerNative {
		return events.StripAppURLs(links)
	}
	if len(links) == 0 {
		return nil
	}
	out := make([]events.EventLink, 0, len(links))
	for _, l := range links {
		webURL := events.SanitizeExternalWebURL(l.URL)
		var keptApp map[string]string
		if strings.EqualFold(strings.TrimSpace(l.Provider), "slack") && len(l.AppURLs) > 0 {
			for plat, rawApp := range l.AppURLs {
				cleanApp := events.SanitizeExternalAppURL(rawApp)
				if strings.HasPrefix(strings.ToLower(cleanApp), "slack://") {
					if keptApp == nil {
						keptApp = make(map[string]string)
					}
					keptApp[plat] = cleanApp
				}
			}
		}
		if webURL == "" && len(keptApp) == 0 {
			continue
		}
		cp := l
		cp.URL = webURL
		cp.AppURLs = keptApp
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractEnvelopeItemLinks(ev events.Event) []events.EventLink {
	if len(ev.Items) == 0 {
		return nil
	}
	prov := "item"
	if ev.TriageHints != nil && strings.TrimSpace(ev.TriageHints.Category) != "" {
		prov = strings.ToLower(strings.TrimSpace(ev.TriageHints.Category))
	} else if strings.Contains(strings.ToLower(ev.Type), "interest.") || strings.HasPrefix(strings.ToLower(ev.Type), "rss.") {
		prov = "rss"
	}
	var out []events.EventLink
	for _, it := range ev.Items {
		rawURL := events.SanitizeExternalWebURL(it.URL)
		if rawURL == "" {
			continue
		}
		title := cleanEventText(it.Title)
		src := cleanEventText(it.Source)
		label := title
		if src != "" && title != "" {
			label = src + ": " + title
		}
		out = append(out, events.EventLink{
			Rel:      "article",
			Provider: prov,
			Label:    truncateText(cmp.Or(label, src, rawURL), 64),
			URL:      rawURL,
		})
	}
	return out
}

func extractDigestLinksFromEvents(evs []events.Event, trusted bool) []events.EventLink {
	var collected []events.EventLink
	for _, ev := range evs {
		norm := events.NormalizeEventLinks(&ev)
		if len(ev.Items) > 0 {
			norm = append(norm, extractEnvelopeItemLinks(ev)...)
		} else {
			norm = append(norm, extractPayloadItemLinks(ev.Payload)...)
		}
		if len(norm) == 0 {
			continue
		}
		if !trusted {
			norm = stripUntrustedAppURLs(norm, isBuiltInSlackerStreamEvent(ev))
		}
		collected = append(collected, norm...)
	}
	return events.MergeLinks(maxDigestExternalLinks, collected)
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
