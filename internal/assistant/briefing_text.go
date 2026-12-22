package assistant

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Briefing text limits shown on the Live Briefing board.
const (
	maxBriefingHeadlineRunes        = 100
	maxBriefingSummaryRunes         = 360
	maxBriefingFactRunes            = 160
	maxBriefingNewFacts             = 6
	maxBriefingOpenLoops            = 5
	maxBriefingWatchConditionRunes  = 120
	maxBriefingLiveStatusRunes      = 48
	maxBriefingSuggestedActionRunes = 160
	maxBriefingPriorityReasonRunes  = 140
)

var (
	briefingMarkdownLinkRe     = regexp.MustCompile(`\[([^\]\n]+)\]\(\s*https?://[^)\s]+\s*\)`)
	briefingBareURLRe          = regexp.MustCompile(`\(?<?https?://[^\s<>()]+>?\)?`)
	briefingEmptyParensRe      = regexp.MustCompile(`\(\s*\)|\[\s*\]`)
	briefingSpaceBeforePunctRe = regexp.MustCompile(`\s+([,.;:!?])`)
	briefingBoilerplateRe      = regexp.MustCompile(
		`(?i)^(?:` +
			`rss(?:\s*\[[^\]]*\])?\s*:\s*(?:\d+\s+new\s+items?\b\s*(?:from\s+[^:]+)?[:.\-–—]?\s*)?` +
			`|\d+\s+new\s+items?\b\s*(?:from\s+[^:]+)?[:.\-–—]\s*` +
			`|slack\s+(?:message|mention|dm)\s+in\s+#?[\w.-]+\s*[:\-–—]\s*` +
			`|(?:fwd?|re)\s*:\s*` +
			`)`,
	)
	briefingStopwords = map[string]struct{}{
		"the": {}, "and": {}, "for": {}, "with": {}, "from": {}, "that": {},
		"this": {}, "into": {}, "still": {}, "not": {}, "yet": {}, "are": {},
		"was": {}, "were": {}, "has": {}, "have": {}, "had": {}, "been": {},
		"all": {}, "can": {}, "will": {}, "our": {}, "your": {}, "its": {},
		"per": {}, "via": {},
	}
	briefingCoTMarkerRe = regexp.MustCompile(
		`(?i)(?:` +
			`\boutput\s+(?:strict\s+|only\s+)?json\b` +
			`|\bend\s+of\s+rationale\b` +
			`|\bend\s+internal\s+scratch\b` +
			`|\bend\s+of\s+accidental\s+reasoning\b` +
			`|\bwrite\s+the\s+(?:decision|json)\s+now\b` +
			`|\bfinal\s+answer(?:\s+is|\s+only)?\b` +
			`|\bapologies\s+for\s+the\s+verbosity\b` +
			`|\bignore\s+everything\s+above\b` +
			`|\bensure\s+required\s+fields\b` +
			`|\bno\s+extra\s+commentary\b` +
			`|\bno\s+raw\s+urls?\s+in\s+text\s+fields\b` +
			`|\bkeep\s+group_key\b` +
			`|\bi'?m\s+outputting\s+json\b` +
			`|\bactually\s+output\b` +
			`|\bstop\s+writing\s+this\s+field\b` +
			`|\bprovide\s+json\b` +
			`|\bproduce\s+json\b` +
			`|\bplease\s+disregard\s+any\s+reasoning\b` +
			`|\bthe\s+real\s+structured\s+output\s+follows\b` +
			`|\bonly\s+the\s+schema\s+object\b` +
			`|\bthe\s+model\s+must\s+respond\b` +
			`|\bexact\s+json\s+follows\b` +
			`|\bwrite\s+json\s+now\b` +
			`)`,
	)
	briefingStutterTailRe = regexp.MustCompile(`(?i)(?:^|\s)(?:(?:final|end|stop|go|emit|done|output|produce|finalize|complete|close|finish|deliver|return|submit|yield|terminate|conclude|okay|right|yes|now)[.,!—–-]*\s+){4,}`)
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

// briefingContentTokens returns lowercase Unicode letter/digit tokens of length >= 2 excluding stopwords.
func briefingContentTokens(s string) map[string]struct{} {
	out := make(map[string]struct{})
	var cur []rune
	flush := func() {
		if len(cur) >= 2 {
			tok := string(cur)
			if _, skip := briefingStopwords[tok]; !skip {
				out[tok] = struct{}{}
			}
		}
		cur = cur[:0]
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
			continue
		}
		flush()
	}
	flush()
	return out
}

// briefingTextOverlaps reports whether candidate substantially repeats reference.
func briefingTextOverlaps(candidate, reference string, threshold float64) bool {
	ck := briefingTextKey(candidate)
	if ck == "" {
		return false
	}
	if ck == briefingTextKey(reference) {
		return true
	}
	cTokens := briefingContentTokens(candidate)
	if len(cTokens) < 3 {
		return false
	}
	rTokens := briefingContentTokens(reference)
	if len(rTokens) == 0 {
		return false
	}
	shared := 0
	for tok := range cTokens {
		if _, ok := rTokens[tok]; ok {
			shared++
		}
	}
	return float64(shared)/float64(len(cTokens)) >= threshold
}

// hasLeakedLLMReasoning reports whether text contains model CoT, JSON meta-chatter, or degenerate stutter tails.
func hasLeakedLLMReasoning(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	return briefingCoTMarkerRe.MatchString(raw) || briefingStutterTailRe.MatchString(raw)
}

func stripLeakedLLMReasoning(s string) string {
	if s == "" {
		return ""
	}
	if loc := briefingCoTMarkerRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	if loc := briefingStutterTailRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	return strings.TrimRight(strings.TrimSpace(s), " —–-:;,")
}

// sanitizeLLMTextField strips leaked reasoning/JSON meta-chatter, URLs, and excess whitespace,
// then truncates on a word boundary to maxRunes.
func sanitizeLLMTextField(raw string, maxRunes int) string {
	s := stripLeakedLLMReasoning(raw)
	s = cleanBriefingInline(strings.ReplaceAll(s, "\n", " "))
	s = stripLeakedLLMReasoning(s)
	return truncateAtWord(s, maxRunes)
}

// polishBriefingWatchCondition keeps only a concise single-clause watch condition with no leaked reasoning.
func polishBriefingWatchCondition(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	s := stripLeakedLLMReasoning(trimmed)
	s = cleanBriefingInline(strings.ReplaceAll(s, "\n", " "))
	s = stripLeakedLLMReasoning(s)
	if s == "" {
		return ""
	}
	// If the model packed multiple instructions or reasoning sentences into watch_condition,
	// keep only the first concise clause.
	if hasLeakedLLMReasoning(trimmed) {
		if idx := strings.IndexAny(s, ";\n"); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		} else if idx := strings.Index(s, ". "); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return truncateAtWord(strings.TrimRight(s, " .;:,—–-"), maxBriefingWatchConditionRunes)
}

// polishBriefingLiveStatus cleans and caps a status pill label.
func polishBriefingLiveStatus(raw string) string {
	return truncateAtWord(strings.TrimRight(sanitizeLLMTextField(raw, maxBriefingLiveStatusRunes), " .;:,—–-"), maxBriefingLiveStatusRunes)
}

// polishBriefingSuggestedAction cleans and caps the next-step guidance line.
func polishBriefingSuggestedAction(raw string) string {
	return sanitizeLLMTextField(raw, maxBriefingSuggestedActionRunes)
}

// polishBriefingPriorityReason cleans and caps the ranking rationale line.
func polishBriefingPriorityReason(raw string) string {
	return sanitizeLLMTextField(raw, maxBriefingPriorityReasonRunes)
}

// polishBriefingHeadline cleans a headline and caps it at maxBriefingHeadlineRunes.
func polishBriefingHeadline(raw string) string {
	s := sanitizeLLMTextField(raw, maxBriefingHeadlineRunes)
	s = strings.TrimRight(s, ". ")
	return truncateAtWord(s, maxBriefingHeadlineRunes)
}

// cleanBriefingSummaryText strips leaked CoT, URLs, boilerplate prefixes, and link-only bullets without truncating.
func cleanBriefingSummaryText(raw string) string {
	stripped := stripLeakedLLMReasoning(cleanEventText(raw))
	lines := strings.Split(stripped, "\n")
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
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// polishBriefingSummary cleans a summary paragraph, strips leaked CoT, caps length, and drops it when it only repeats the headline.
func polishBriefingSummary(raw, headline string) string {
	s := truncateAtWord(cleanBriefingSummaryText(raw), maxBriefingSummaryRunes)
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
	return polishBriefingFactsWithSummary(facts, headline, "", limit)
}

// polishBriefingFactsWithSummary cleans facts and drops entries that overlap headline, summary, or earlier facts.
func polishBriefingFactsWithSummary(facts []string, headline, summary string, limit int) []string {
	if len(facts) == 0 {
		return nil
	}
	out := make([]string, 0, len(facts))
	for _, raw := range facts {
		clean := sanitizeLLMTextField(stripBulletPrefix(raw), maxBriefingFactRunes)
		if briefingTextKey(clean) == "" {
			continue
		}
		if headline != "" && briefingTextOverlaps(clean, headline, 0.70) {
			continue
		}
		if summary != "" && briefingTextOverlaps(clean, summary, 0.65) {
			continue
		}
		dup := false
		for _, kept := range out {
			if briefingTextOverlaps(clean, kept, 0.75) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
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

// dedupeOpenLoops keeps the newest phrasing among overlapping asks, promotes user-owned loops, and caps at maxBriefingOpenLoops.
func dedupeOpenLoops(loops []PacketOpenLoop) []PacketOpenLoop {
	if len(loops) == 0 {
		return nil
	}
	type indexedLoop struct {
		idx  int
		loop PacketOpenLoop
	}
	var kept []indexedLoop
	for i, loop := range slices.Backward(loops) {
		ask := strings.TrimSpace(loop.Ask)
		if ask == "" {
			continue
		}
		owner := strings.ToLower(strings.TrimSpace(loop.Owner))
		if owner == "" {
			owner = "unclear"
		}
		cand := PacketOpenLoop{
			Ask:   ask,
			Owner: owner,
			By:    strings.TrimSpace(loop.By),
		}
		matched := -1
		for j := range kept {
			if briefingTextOverlaps(cand.Ask, kept[j].loop.Ask, 0.65) || briefingTextOverlaps(kept[j].loop.Ask, cand.Ask, 0.65) {
				matched = j
				break
			}
		}
		if matched >= 0 {
			if cand.Owner == "user" && kept[matched].loop.Owner != "user" {
				kept[matched].loop.Owner = "user"
				if kept[matched].loop.By == "" {
					kept[matched].loop.By = cand.By
				}
			}
			continue
		}
		kept = append(kept, indexedLoop{idx: i, loop: cand})
	}
	if len(kept) == 0 {
		return nil
	}
	// Restore original chronological order (kept was built newest-to-oldest).
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	userLoops := make([]PacketOpenLoop, 0, len(kept))
	otherLoops := make([]PacketOpenLoop, 0, len(kept))
	for _, entry := range kept {
		if entry.loop.Owner == "user" {
			userLoops = append(userLoops, entry.loop)
		} else {
			otherLoops = append(otherLoops, entry.loop)
		}
	}
	userLoops = append(userLoops, otherLoops...)
	if len(userLoops) > maxBriefingOpenLoops {
		userLoops = userLoops[:maxBriefingOpenLoops]
	}
	return userLoops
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
