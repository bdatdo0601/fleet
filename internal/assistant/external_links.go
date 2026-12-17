package assistant

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

const maxDigestExternalLinks = 5

var githubSubjectPRRe = regexp.MustCompile(`^(?:github:)?([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)$`)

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

func mergeDigestExternalLinks(existing, added []events.EventLink, trusted bool) []events.EventLink {
	merged := events.MergeLinks(maxDigestExternalLinks, added, existing)
	if !trusted {
		merged = events.StripAppURLs(merged)
	}
	return merged
}

func fallbackDigestLinks(it DigestItem) []events.EventLink {
	if len(it.ExternalLinks) > 0 {
		if !it.IsTrusted() {
			return events.StripAppURLs(it.ExternalLinks)
		}
		return events.MergeLinks(maxDigestExternalLinks, it.ExternalLinks)
	}
	var fallback []events.EventLink
	for _, re := range it.RawEvents {
		if u := events.SanitizeExternalWebURL(re.URL); u != "" {
			fallback = append(fallback, events.EventLink{
				Rel: "source",
				URL: u,
			})
		}
	}
	if m := githubSubjectPRRe.FindStringSubmatch(strings.TrimSpace(it.Subject)); len(m) == 3 {
		kindPath := "pull"
		labelPrefix := "PR #"
		if strings.Contains(strings.ToLower(it.Title), "issue #") {
			kindPath = "issues"
			labelPrefix = "Issue #"
		}
		fallback = append(fallback, events.EventLink{
			Rel:      "related",
			Provider: "github",
			Label:    labelPrefix + m[2],
			URL:      "https://github.com/" + m[1] + "/" + kindPath + "/" + m[2],
		})
	}
	merged := events.MergeLinks(maxDigestExternalLinks, fallback)
	if !it.IsTrusted() {
		merged = events.StripAppURLs(merged)
	}
	return merged
}
