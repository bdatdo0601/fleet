package events

import (
	"cmp"
	"fmt"
	"strings"
)

func defaultStreamPublicKind(evType string) string {
	lower := canonicalGitHubStreamType(evType)
	switch lower {
	case "github.pr.merged":
		return "github.pr.merged"
	case "github.release", "github.release.published":
		return "github.release.published"
	case "bigboi.post.published", "blog.published":
		return "blog.published"
	case "bigboi.thought.posted", "bigboi.bluesky.posted", "bigboi.x.posted", "thought.posted", "bluesky.post", "x.post":
		return "thought.posted"
	case "bigboi.doc.published", "doc.updated":
		return "doc.updated"
	case "bigboi.portfolio.updated", "portfolio.updated":
		return "portfolio.updated"
	case "bigboi.reference.published", "reference.published":
		return "reference.published"
	default:
		return cmp.Or(lower, "external.event")
	}
}

func streamTypeDisplayLabel(kind string) string {
	raw := strings.TrimSpace(kind)
	lower := canonicalGitHubStreamType(raw)
	switch lower {
	case "github.pr.merged":
		return "Shipped"
	case "github.release", "github.release.published":
		return "Release"
	case "github.push":
		return "Code Update"
	case "thought.posted", "bluesky.post", "x.post", "bigboi.thought.posted", "bigboi.bluesky.posted", "bigboi.x.posted":
		return "Note"
	case "blog.published", "bigboi.post.published":
		return "Blog Post"
	case "doc.updated", "bigboi.doc.published":
		return "Docs"
	case "portfolio.updated", "bigboi.portfolio.updated":
		return "Portfolio"
	case "reference.published", "bigboi.reference.published":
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
	case "plugin:big-boi":
		return "Big Boi"
	case "rss":
		return "RSS"
	case "fleet":
		return "Fleet"
	default:
		return candidate
	}
}

func formatStreamTitleAndSummary(ev Event, env StreamEventEnv, displaySource string) (string, string) {
	effType := canonicalGitHubStreamType(env.Type)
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

	case effType == "bluesky.post" || effType == "x.post" || effType == "thought.posted" || effType == "bigboi.thought.posted" || effType == "bigboi.bluesky.posted" || effType == "bigboi.x.posted":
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
