package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/bdatdo0601/fleet/internal/memory"
)

const (
	proactiveTurnMemoryLimit          = 4
	proactiveTurnMemoryCandidateLimit = 6
	proactiveTurnMemoryBudgetBytes    = 2000
	proactiveToolMemoryLimit          = 3
	proactiveToolMemoryCandidateLimit = 5
	proactiveToolMemoryBudgetBytes    = 1400
	proactiveShortBodyMaxBytes        = 700
	proactiveQueryMaxTokens           = 10
	proactiveQueryMaxBytes            = 160
)

type memoryHint struct {
	Scope   string `json:"scope"`
	Key     string `json:"key"`
	Kind    string `json:"kind,omitempty"`
	Pinned  bool   `json:"pinned,omitempty"`
	Hop     int    `json:"hop,omitempty"`
	Summary string `json:"summary,omitempty"`
	Body    string `json:"body,omitempty"`
}

var memoryQueryStopwords = map[string]struct{}{
	"a": {}, "about": {}, "all": {}, "also": {}, "an": {}, "and": {}, "any": {}, "are": {}, "as": {}, "at": {},
	"be": {}, "been": {}, "being": {}, "but": {}, "by": {},
	"can": {}, "could": {},
	"did": {}, "do": {}, "does": {}, "doing": {}, "done": {},
	"for": {}, "from": {},
	"get": {}, "got": {},
	"had": {}, "has": {}, "have": {}, "having": {}, "he": {}, "hello": {}, "her": {}, "here": {}, "hers": {}, "hey": {}, "hi": {}, "him": {}, "his": {}, "how": {},
	"i": {}, "if": {}, "in": {}, "into": {}, "is": {}, "it": {}, "its": {},
	"just": {},
	"let":  {},
	"make": {}, "may": {}, "me": {}, "might": {}, "more": {}, "most": {}, "my": {},
	"no": {}, "not": {}, "now": {},
	"of": {}, "ok": {}, "okay": {}, "on": {}, "or": {}, "our": {}, "out": {},
	"please": {}, "pls": {},
	"shall": {}, "she": {}, "should": {}, "so": {}, "some": {},
	"than": {}, "thank": {}, "thanks": {}, "that": {}, "the": {}, "their": {}, "them": {}, "then": {}, "there": {}, "these": {}, "they": {}, "this": {}, "those": {}, "to": {}, "too": {},
	"up": {}, "us": {},
	"very": {},
	"was":  {}, "we": {}, "were": {}, "what": {}, "when": {}, "where": {}, "which": {}, "who": {}, "whom": {}, "why": {}, "will": {}, "with": {}, "would": {},
	"yes": {}, "you": {}, "your": {}, "yours": {},
}

func stripTurnMemoryBoilerplate(raw string) string {
	var kept []string
	for line := range strings.SplitSeq(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "[Client context:") ||
			strings.HasPrefix(trim, "[Attached files staged") ||
			strings.HasPrefix(trim, "[Active Fleet sessions") ||
			strings.HasPrefix(trim, "[Sandbox mode:") ||
			strings.HasPrefix(trim, "[Relevant Fleet Memory") ||
			strings.HasPrefix(trim, "[Relevant Wiki") {
			continue
		}
		for strings.HasPrefix(trim, "[") {
			end := strings.IndexByte(trim, ']')
			if end < 0 {
				break
			}
			trim = strings.TrimSpace(trim[end+1:])
		}
		if trim != "" {
			kept = append(kept, trim)
		}
	}
	return strings.Join(kept, " ")
}

func extractMemorySearchQuery(raw string) string {
	cleaned := stripTurnMemoryBoilerplate(raw)
	if cleaned == "" {
		return ""
	}
	seen := make(map[string]struct{}, proactiveQueryMaxTokens)
	tokens := make([]string, 0, proactiveQueryMaxTokens)
	totalLen := 0
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tokens) >= proactiveQueryMaxTokens {
			return
		}
		if _, stop := memoryQueryStopwords[tok]; stop {
			return
		}
		if _, dup := seen[tok]; dup {
			return
		}
		nextLen := totalLen + len(tok)
		if len(tokens) > 0 {
			nextLen++
		}
		if nextLen > proactiveQueryMaxBytes {
			return
		}
		seen[tok] = struct{}{}
		tokens = append(tokens, tok)
		totalLen = nextLen
	}
	for _, r := range strings.ToLower(cleaned) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
			if len(tokens) >= proactiveQueryMaxTokens {
				break
			}
		}
	}
	flush()
	return strings.Join(tokens, " ")
}

func normalizeMemorySearchHits(raw any) []memoryHint {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []memory.Item:
		out := make([]memoryHint, 0, len(v))
		for _, it := range v {
			out = append(out, memoryHint{
				Scope:   strings.TrimSpace(it.Scope),
				Key:     strings.TrimSpace(it.Key),
				Kind:    strings.TrimSpace(it.Kind),
				Pinned:  it.Pinned,
				Hop:     it.Hop,
				Summary: strings.TrimSpace(it.Summary),
				Body:    strings.TrimSpace(it.Body),
			})
		}
		return out
	case []*memory.Item:
		out := make([]memoryHint, 0, len(v))
		for _, it := range v {
			if it == nil {
				continue
			}
			out = append(out, memoryHint{
				Scope:   strings.TrimSpace(it.Scope),
				Key:     strings.TrimSpace(it.Key),
				Kind:    strings.TrimSpace(it.Kind),
				Pinned:  it.Pinned,
				Hop:     it.Hop,
				Summary: strings.TrimSpace(it.Summary),
				Body:    strings.TrimSpace(it.Body),
			})
		}
		return out
	case []memoryHint:
		return append([]memoryHint(nil), v...)
	case []map[string]any:
		out := make([]memoryHint, 0, len(v))
		for _, m := range v {
			if h, ok := memoryHintFromMap(m); ok {
				out = append(out, h)
			}
		}
		return out
	case []any:
		out := make([]memoryHint, 0, len(v))
		for _, elem := range v {
			if m, ok := elem.(map[string]any); ok {
				if h, ok := memoryHintFromMap(m); ok {
					out = append(out, h)
				}
			}
		}
		if len(out) > 0 || len(v) == 0 {
			return out
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var decoded []memoryHint
	if err := json.Unmarshal(b, &decoded); err != nil {
		return nil
	}
	return decoded
}

func memoryHintFromMap(m map[string]any) (memoryHint, bool) {
	if m == nil {
		return memoryHint{}, false
	}
	h := memoryHint{
		Scope:   strings.TrimSpace(strArg(m, "scope")),
		Key:     strings.TrimSpace(strArg(m, "key")),
		Kind:    strings.TrimSpace(strArg(m, "kind")),
		Pinned:  boolArg(m, "pinned"),
		Hop:     intArg(m, "hop", 0),
		Summary: strings.TrimSpace(strArg(m, "summary")),
		Body:    strings.TrimSpace(strArg(m, "body")),
	}
	if h.Key == "" && h.Summary == "" && h.Body == "" {
		return memoryHint{}, false
	}
	return h, true
}

func formatMemoryHintText(h memoryHint, maxTextBytes int) (string, bool) {
	summary := strings.Join(strings.Fields(h.Summary), " ")
	body := strings.TrimSpace(h.Body)
	if body == "" {
		if summary == "" {
			return "", false
		}
		return truncateUTF8Bytes(summary, maxTextBytes), len(summary) > maxTextBytes
	}
	if len(body) <= proactiveShortBodyMaxBytes && len(body) <= maxTextBytes {
		return body, false
	}
	if summary != "" && len(summary) <= maxTextBytes {
		return summary, true
	}
	return truncateUTF8Bytes(body, maxTextBytes), true
}

func formatMemoryHintLabel(h memoryHint) string {
	ref := h.Key
	if h.Scope != "" && h.Key != "" {
		ref = h.Scope + "/" + h.Key
	} else if h.Scope != "" {
		ref = h.Scope
	}
	var meta []string
	if h.Kind != "" {
		meta = append(meta, h.Kind)
	}
	if h.Pinned {
		meta = append(meta, "pinned")
	}
	if h.Hop > 0 {
		meta = append(meta, fmt.Sprintf("hop-%d", h.Hop))
	}
	if len(meta) > 0 {
		return fmt.Sprintf("[%s] (%s)", ref, strings.Join(meta, ", "))
	}
	return "[" + ref + "]"
}

func (e *Engine) fetchMemoryHits(ctx context.Context, query string, candLimit int) []memoryHint {
	if e == nil || e.deps == nil || strings.TrimSpace(query) == "" {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	raw, err := e.deps.MemorySearch(query, "", "", "", candLimit)
	if err != nil {
		return nil
	}
	hits := normalizeMemorySearchHits(raw)
	if len(hits) == 0 {
		return nil
	}
	deduped := make([]memoryHint, 0, len(hits))
	seen := make(map[string]struct{}, len(hits))
	for _, h := range hits {
		if h.Key == "" && h.Summary == "" && h.Body == "" {
			continue
		}
		id := h.Scope + "\x00" + h.Key
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		deduped = append(deduped, h)
	}
	return deduped
}

func (e *Engine) buildTurnMemoryBlock(ctx context.Context, userText string) string {
	if e != nil {
		if v2, ok := e.deps.(MemoryV2Deps); ok {
			if pol, err := v2.MemoryPolicy(); err == nil && (!pol.Enabled || !pol.AgentReadEnabled) {
				return ""
			}
		}
	}
	query := extractMemorySearchQuery(userText)
	if query == "" {
		return ""
	}
	hits := e.fetchMemoryHits(ctx, query, proactiveTurnMemoryCandidateLimit)
	if len(hits) == 0 {
		return ""
	}

	const header = "[Relevant Fleet Memory — check before acting; use `fleet_memory_get` for truncated entries]"
	var b strings.Builder
	b.WriteString(header)
	count := 0
	for _, h := range hits {
		if count >= proactiveTurnMemoryLimit {
			break
		}
		label := formatMemoryHintLabel(h)
		prefix := "\n- " + label + ": "
		const truncSuffix = " [truncated; use fleet_memory_get]"
		remaining := proactiveTurnMemoryBudgetBytes - b.Len() - len(prefix)
		if remaining <= 24 {
			break
		}
		bodyText, truncated := formatMemoryHintText(h, remaining)
		if bodyText == "" {
			continue
		}
		line := prefix + bodyText
		if truncated && remaining > len(truncSuffix)+24 {
			bodyText, _ = formatMemoryHintText(h, remaining-len(truncSuffix))
			if bodyText != "" {
				line = prefix + bodyText + truncSuffix
			}
		}
		if b.Len()+len(line) > proactiveTurnMemoryBudgetBytes {
			break
		}
		b.WriteString(line)
		count++
		if v2, ok := e.deps.(MemoryV2Deps); ok && h.Scope != "" && h.Key != "" {
			mode := "search"
			if h.Hop > 0 {
				mode = "graph_hop"
			}
			_, _ = v2.MemoryRecordUsage(memory.UsageParams{Scope: h.Scope, Key: h.Key, Mode: mode, Outcome: "neutral"})
		}
	}
	if count == 0 {
		return ""
	}
	return b.String()
}

func (e *Engine) toolMemoryHints(ctx context.Context, query string) []memoryHint {
	hits := e.fetchMemoryHits(ctx, query, proactiveToolMemoryCandidateLimit)
	if len(hits) == 0 {
		return nil
	}
	out := make([]memoryHint, 0, min(len(hits), proactiveToolMemoryLimit))
	usedBytes := 2 // JSON array brackets
	for _, h := range hits {
		if len(out) >= proactiveToolMemoryLimit {
			break
		}
		remaining := proactiveToolMemoryBudgetBytes - usedBytes - 120
		if remaining <= 40 {
			break
		}
		hint := memoryHint{
			Scope:  h.Scope,
			Key:    h.Key,
			Kind:   h.Kind,
			Pinned: h.Pinned,
			Hop:    h.Hop,
		}
		body := strings.TrimSpace(h.Body)
		summary := strings.Join(strings.Fields(h.Summary), " ")
		switch {
		case body != "" && len(body) <= proactiveShortBodyMaxBytes && len(body) <= remaining:
			hint.Body = body
		case summary != "" && len(summary) <= remaining:
			hint.Summary = summary
		case body != "":
			hint.Body = truncateUTF8Bytes(body, remaining)
		case summary != "":
			hint.Summary = truncateUTF8Bytes(summary, remaining)
		default:
			continue
		}
		encoded, err := json.Marshal(hint)
		if err != nil {
			continue
		}
		itemBytes := len(encoded) + 1
		if usedBytes+itemBytes > proactiveToolMemoryBudgetBytes {
			if len(out) == 0 && summary != "" {
				hint.Body = ""
				hint.Summary = truncateUTF8Bytes(summary, max(proactiveToolMemoryBudgetBytes-usedBytes-100, 32))
				if enc2, err2 := json.Marshal(hint); err2 == nil && usedBytes+len(enc2)+1 <= proactiveToolMemoryBudgetBytes {
					out = append(out, hint)
				}
			}
			break
		}
		out = append(out, hint)
		usedBytes += itemBytes
	}
	return out
}
