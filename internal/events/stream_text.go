package events

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	streamConventionalPfxRe   = regexp.MustCompile(`(?i)^(?:feat|fix|chore|perf|refactor|docs|test|build|ci|style|revert)(?:\([^)]*\))?!?:\s+`)
	streamMDLinkRe            = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	streamMDHeadingOrBulletRe = regexp.MustCompile(`(?m)^(?:#{1,6}\s+|[-*•]\s+)`)
	streamMultiSpaceRe        = regexp.MustCompile(`\s+`)
)

func stripStreamConventionalPrefix(s string) string {
	trimmed := strings.TrimSpace(s)
	stripped := streamConventionalPfxRe.ReplaceAllString(trimmed, "")
	if stripped == "" {
		return trimmed
	}
	runes := []rune(stripped)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func cleanStreamHeadline(raw string) string {
	s := streamMDLinkRe.ReplaceAllString(raw, "$1")
	s = strings.ReplaceAll(s, "`", "")
	return collapseStreamWhitespace(s)
}

func cleanStreamSummary(raw, headline string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := streamMDLinkRe.ReplaceAllString(raw, "$1")
	s = streamMDHeadingOrBulletRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "`", "")
	s = collapseStreamWhitespace(s)
	if s == "" || strings.EqualFold(s, strings.TrimSpace(headline)) {
		return ""
	}
	return truncateStreamAtWord(s, 220)
}

func splitStreamThoughtHeadline(full string) (string, string) {
	for i := 0; i < len(full) && i <= 120; i++ {
		if (full[i] == '.' || full[i] == '!' || full[i] == '?') && i >= 20 {
			if i+1 == len(full) || full[i+1] == ' ' {
				return strings.TrimSpace(full[:i+1]), strings.TrimSpace(full[i+1:])
			}
		}
	}
	head := truncateStreamAtWord(full, 120)
	if prefix, ok := strings.CutSuffix(head, "..."); ok {
		if len(full) > len(prefix) {
			return head, "..." + strings.TrimSpace(full[len(prefix):])
		}
	}
	return head, ""
}

func truncateStreamAtWord(s string, maxLen int) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) <= maxLen {
		return trimmed
	}
	cut := trimmed[:maxLen]
	if idx := strings.LastIndexByte(cut, ' '); idx > maxLen/2 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, ".,;:- ") + "..."
}

func collapseStreamWhitespace(s string) string {
	return strings.TrimSpace(streamMultiSpaceRe.ReplaceAllString(s, " "))
}

func capitalizeStreamWord(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func mergeUniqueStreamTags(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, t := range list {
			c := strings.TrimSpace(t)
			if c != "" && !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}
