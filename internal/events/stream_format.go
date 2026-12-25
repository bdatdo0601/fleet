package events

import (
	"cmp"
	"fmt"
	"strings"
)

func defaultStreamPublicKind(evType string) string {
	lower := CanonicalEventType(evType)
	switch lower {
	case "github.pr.merged":
		return "github.pr.merged"
	case "github.release", "github.release.published":
		return "github.release.published"
	case "post.published", "blog.published":
		return "blog.published"
	case "thought.posted", "bluesky.posted", "x.posted", "bluesky.post", "x.post":
		return "thought.posted"
	case "doc.published", "doc.updated":
		return "doc.updated"
	case "portfolio.updated":
		return "portfolio.updated"
	case "reference.published":
		return "reference.published"
	default:
		return cmp.Or(lower, "external.event")
	}
}

func streamTypeDisplayLabel(kind string) string {
	raw := strings.TrimSpace(kind)
	lower := CanonicalEventType(raw)
	switch lower {
	case "github.pr.merged":
		return "Shipped"
	case "github.release", "github.release.published":
		return "Release"
	case "github.push":
		return "Code Update"
	case "thought.posted", "bluesky.posted", "x.posted", "bluesky.post", "x.post":
		return "Note"
	case "blog.published", "post.published":
		return "Blog Post"
	case "doc.updated", "doc.published":
		return "Docs"
	case "portfolio.updated":
		return "Portfolio"
	case "reference.published":
		return "Bookmark"
	case "":
		return "Update"
	}
	switch {
	case strings.HasPrefix(lower, "github.pr."):
		return "Pull Request"
	case strings.HasPrefix(lower, "github.release."):
		return "Release"
	case strings.HasPrefix(lower, "github.issue."):
		return "Issue"
	case strings.HasPrefix(lower, "rss."):
		return "Reading"
	case !strings.Contains(raw, "."):
		return capitalizeStreamWord(raw)
	default:
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
		for i, part := range parts {
			parts[i] = capitalizeStreamWord(part)
		}
		return strings.Join(parts, " ")
	}
}

func formatStreamEventSource(rawSource, rawRepo string) string {
	candidate := cmp.Or(strings.TrimSpace(rawRepo), strings.TrimSpace(rawSource))
	if candidate == "" {
		return "Fleet"
	}
	if idx := strings.LastIndex(candidate, "/"); idx >= 0 && idx+1 < len(candidate) {
		return strings.TrimSpace(candidate[idx+1:])
	}
	switch strings.ToLower(candidate) {
	case "bluesky", "pull:bluesky":
		return "Bluesky"
	case "x", "pull:x", "twitter":
		return "X"
	case "github", "github:webhook", "github:notifications":
		return "GitHub"
	case "fleet":
		return "Fleet"
	default:
		if rest, ok := strings.CutPrefix(strings.ToLower(candidate), "plugin:"); ok && strings.TrimSpace(rest) != "" {
			parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '-' || r == '_' })
			for i, part := range parts {
				parts[i] = capitalizeStreamWord(part)
			}
			return strings.Join(parts, " ")
		}
		return candidate
	}
}

func formatStreamTitleAndSummary(ev Event, env StreamEventEnv, displaySource string) (string, string) {
	effType := CanonicalEventType(env.Type)
	rawTitle := collapseStreamWhitespace(ev.Title)
	rawSummary := strings.TrimSpace(ev.Summary)

	switch {
	case strings.HasPrefix(effType, "github.pr."):
		if m := streamGHPRTitleRe.FindStringSubmatch(rawTitle); len(m) == 4 {
			num := m[1]
			verb := strings.ToLower(m[2])
			if effType == "github.pr.merged" || verb == "merged" {
				verb = "Merged"
			} else {
				verb = capitalizeStreamWord(verb)
			}
			headlineSource := cmp.Or(env.PRTitle, rawSummary)
			headline := cleanStreamHeadline(stripStreamConventionalPrefix(headlineSource))
			if headline != "" {
				return headline, fmt.Sprintf("%s PR #%s in %s", verb, num, displaySource)
			}
		}
		title := cleanStreamHeadline(stripStreamConventionalPrefix(cmp.Or(env.PRTitle, rawTitle)))
		return title, cleanStreamSummary(rawSummary, title)

	case strings.HasPrefix(effType, "github.release"):
		title := cleanStreamHeadline(rawTitle)
		if m := streamGHReleaseTitleRe.FindStringSubmatch(rawTitle); len(m) == 3 {
			version := collapseStreamWhitespace(m[1])
			title = fmt.Sprintf("Released %s %s", displaySource, version)
			if strings.HasPrefix(strings.ToLower(version), strings.ToLower(displaySource)) {
				title = "Released " + version
			}
		}
		return title, cleanStreamSummary(rawSummary, title)

	case effType == "bluesky.post" || effType == "x.post" || effType == "thought.posted" || effType == "bluesky.posted" || effType == "x.posted":
		cleanTitle := collapseStreamWhitespace(rawTitle)
		cleanSum := cleanStreamSummary(rawSummary, "")
		full := cleanTitle
		if len(cleanSum) > len(cleanTitle) {
			full = cleanSum
		}
		if len(full) <= 160 {
			return full, ""
		}
		head, rest := splitStreamThoughtHeadline(full)
		return head, truncateStreamAtWord(rest, 220)

	default:
		title := cleanStreamHeadline(rawTitle)
		if title == "" {
			title = streamTypeDisplayLabel(effType)
		}
		return title, cleanStreamSummary(rawSummary, title)
	}
}
