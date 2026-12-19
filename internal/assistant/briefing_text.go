package assistant

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Briefing text limits shown on the Live Briefing board.
const (
	maxBriefingHeadlineRunes = 100
	maxBriefingFactRunes     = 160
	maxBriefingNewFacts      = 6
)

var (
	briefingMarkdownLinkRe = regexp.MustCompile(`\[([^\]\n]+)\]\(\s*https?://[^)\s]+\s*\)`)
	briefingBareURLRe      = regexp.MustCompile(`\(?<?https?://[^\s<>()]+>?\)?`)
	briefingEmptyParensRe  = regexp.MustCompile(`\(\s*\)|\[\s*\]`)
	briefingBoilerplateRe  = regexp.MustCompile(
		`(?i)^(?:` +
			`rss(?:\s*\[[^\]]*\])?\s*:\s*(?:\d+\s+new\s+items?\b\s*(?:from\s+[^:]+)?[:.\-–—]?\s*)?` +
			`|\d+\s+new\s+items?\b\s*(?:from\s+[^:]+)?[:.\-–—]\s*` +
			`|slack\s+(?:message|mention|dm)\s+in\s+#?[\w.-]+\s*[:\-–—]\s*` +
			`|(?:fwd?|re)\s*:\s*` +
			`)`,
	)
	briefingSpaceBeforePunctRe = regexp.MustCompile(`\s+([,.;:!?])`)
)

// cleanBriefingInline normalizes one line of model or event text for display:
// unescapes entities, keeps markdown link labels, drops raw URLs and boilerplate
// prefixes, and collapses whitespace.
func cleanBriefingInline(raw string) string {
	s := cleanEventText(raw)
	if s == "" {
		return ""
	}
	s = briefingMarkdownLinkRe.ReplaceAllString(s, "$1")
	s = briefingBareURLRe.ReplaceAllString(s, " ")
	s = briefingEmptyParensRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	for range 3 {
		next := strings.TrimSpace(briefingBoilerplateRe.ReplaceAllString(s, ""))
		if next == s {
			break
		}
		s = next
	}
	s = briefingSpaceBeforePunctRe.ReplaceAllString(s, "$1")
	return strings.TrimSpace(strings.Trim(s, "-–—:|· "))
}

// truncateAtWord cuts s to at most maxRunes runes on a word boundary and appends an ellipsis.
func truncateAtWord(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	cut := runes[:maxRunes-1]
	if idx := strings.LastIndexFunc(string(cut), unicode.IsSpace); idx > 0 && utf8.RuneCountInString(string(cut)[:idx]) >= maxRunes/2 {
		cut = []rune(string(cut)[:idx])
	}
	return strings.TrimRight(string(cut), " ,;:-–—") + "…"
}

// briefingTextKey returns a comparison key that ignores case, punctuation, and spacing.
func briefingTextKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// polishBriefingHeadline cleans a headline and caps it at maxBriefingHeadlineRunes.
func polishBriefingHeadline(raw string) string {
	s := cleanBriefingInline(strings.ReplaceAll(raw, "\n", " "))
	s = strings.TrimRight(s, ". ")
	return truncateAtWord(s, maxBriefingHeadlineRunes)
}

// polishBriefingSummary cleans a summary paragraph and drops it when it only repeats the headline.
func polishBriefingSummary(raw, headline string) string {
	lines := strings.Split(cleanEventText(raw), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		isBullet := strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "• ")
		clean := cleanBriefingInline(stripBulletPrefix(trimmed))
		if clean == "" {
			continue
		}
		// A bullet that was only a link (label + URL) carries no summary value.
		if isBullet && briefingBareURLRe.MatchString(trimmed) && utf8.RuneCountInString(clean) < 80 {
			continue
		}
		kept = append(kept, clean)
	}
	s := strings.Join(kept, "\n")
	if s == "" {
		return ""
	}
	sk, hk := briefingTextKey(s), briefingTextKey(headline)
	if hk != "" && strings.HasPrefix(sk, hk) && len(sk)-len(hk) < 12 {
		return ""
	}
	return s
}

// polishBriefingFacts cleans facts, drops empty or duplicate entries and entries that repeat the headline,
// and keeps at most limit facts (limit <= 0 keeps all).
func polishBriefingFacts(facts []string, headline string, limit int) []string {
	if len(facts) == 0 {
		return nil
	}
	hk := briefingTextKey(headline)
	seen := make(map[string]bool, len(facts))
	out := make([]string, 0, len(facts))
	for _, raw := range facts {
		clean := truncateAtWord(strings.TrimRight(cleanBriefingInline(stripBulletPrefix(raw)), " "), maxBriefingFactRunes)
		key := briefingTextKey(clean)
		if key == "" || key == hk || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// appendUniqueBriefingFact appends fact unless an equivalent fact (ignoring case and punctuation) exists.
func appendUniqueBriefingFact(dst []string, fact string) []string {
	key := briefingTextKey(fact)
	if key == "" {
		return dst
	}
	for _, cur := range dst {
		if briefingTextKey(cur) == key {
			return dst
		}
	}
	return append(dst, fact)
}
