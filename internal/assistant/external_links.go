package assistant

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

const maxDigestExternalLinks = 5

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
	}
	merged := events.MergeLinks(maxDigestExternalLinks, collected)
	if !trusted {
		merged = events.StripAppURLs(merged)
	}
	return merged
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
