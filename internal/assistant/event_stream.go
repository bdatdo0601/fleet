package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/expr-lang/expr/vm"
)

const streamFeedbackLearnMinCount = 5

type eventStream struct {
	prefsMu       sync.Mutex
	prefsText     string
	prefsLoadedAt time.Time
	prefsModTime  time.Time
}

func newEventStream() *eventStream {
	return &eventStream{}
}

type streamQueryTerm struct {
	Field    string
	Op       string // ":" | "!=" | ">=" | ">" | "<=" | "<" | "expr"
	Values   []string
	Negate   bool
	ExprProg *vm.Program
}

var validStreamQueryFields = map[string]bool{
	"type": true, "source": true, "severity": true, "actor": true, "subject": true,
	"channel": true, "repo": true, "branch": true, "session": true, "device": true,
	"harness": true, "state": true, "old_state": true, "close_reason": true,
	"title": true, "text": true,
}

func tokenizeStreamQuery(raw string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	var quoteChar rune
	escaped := false
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case inQuote:
			if r == quoteChar {
				inQuote = false
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inQuote = true
			quoteChar = r
		case unicode.IsSpace(r):
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if inQuote {
		return nil, fmt.Errorf("unterminated quote in query")
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func isExplicitExprStreamQuery(clean string) bool {
	if strings.ContainsAny(clean, "()") ||
		strings.Contains(clean, "==") ||
		strings.Contains(clean, "&&") ||
		strings.Contains(clean, "||") {
		return true
	}
	lower := " " + strings.ToLower(clean) + " "
	for _, kw := range []string{" matches ", " contains ", " startswith ", " endswith ", " in "} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func parseStreamQuery(raw string) ([]streamQueryTerm, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, nil
	}
	if isExplicitExprStreamQuery(clean) {
		prog, err := events.CompileEventExpr(clean)
		if err != nil {
			return nil, err
		}
		return []streamQueryTerm{{Op: "expr", ExprProg: prog}}, nil
	}
	if prog, err := events.CompileEventExpr(clean); err == nil {
		return []streamQueryTerm{{Op: "expr", ExprProg: prog}}, nil
	}
	return parseLegacyStreamTokens(clean)
}

func parseLegacyStreamTokens(clean string) ([]streamQueryTerm, error) {
	tokens, err := tokenizeStreamQuery(clean)
	if err != nil {
		return nil, err
	}
	terms := make([]streamQueryTerm, 0, len(tokens))
	for _, tok := range tokens {
		term, err := parseLegacyStreamToken(tok)
		if err != nil {
			return nil, err
		}
		terms = append(terms, term)
	}
	return terms, nil
}

func parseLegacyStreamToken(tok string) (streamQueryTerm, error) {
	neg := false
	if strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "!") {
		neg = true
		tok = tok[1:]
	}
	var field, op, valRaw string
	for _, candidateOp := range []string{"!=", ">=", "<=", ":", ">", "<"} {
		if idx := strings.Index(tok, candidateOp); idx > 0 {
			field = strings.ToLower(strings.TrimSpace(tok[:idx]))
			op = candidateOp
			valRaw = strings.TrimSpace(tok[idx+len(candidateOp):])
			break
		}
	}
	if field == "" || op == "" || valRaw == "" {
		return streamQueryTerm{}, fmt.Errorf("expected field:value term, got %q", tok)
	}
	if !validStreamQueryFields[field] {
		return streamQueryTerm{}, fmt.Errorf("unsupported query field %q", field)
	}
	if op == "!=" {
		neg = !neg
		op = ":"
	}
	if (op == ">=" || op == ">" || op == "<=" || op == "<") && field != "severity" {
		return streamQueryTerm{}, fmt.Errorf("operator %s is only supported for severity", op)
	}
	vals := make([]string, 0, 1)
	for p := range strings.SplitSeq(valRaw, ",") {
		if pv := strings.ToLower(strings.TrimSpace(p)); pv != "" {
			vals = append(vals, pv)
		}
	}
	if len(vals) == 0 {
		return streamQueryTerm{}, fmt.Errorf("empty value for field %q", field)
	}
	return streamQueryTerm{Field: field, Op: op, Values: vals, Negate: neg}, nil
}

func severityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return 4
	case "error":
		return 3
	case "warn", "warning":
		return 2
	default:
		return 1
	}
}

func globMatchLower(val, pattern string) bool {
	if pattern == "*" {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return val == pattern
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 2 {
		return strings.HasPrefix(val, parts[0]) && strings.HasSuffix(val, parts[1]) && len(val) >= len(parts[0])+len(parts[1])
	}
	// Multi-wildcard fallback: sequential substring check.
	idx := 0
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 {
			if !strings.HasPrefix(val, part) {
				return false
			}
			idx = len(part)
			continue
		}
		if i == len(parts)-1 {
			return strings.HasSuffix(val[idx:], part)
		}
		pos := strings.Index(val[idx:], part)
		if pos < 0 {
			return false
		}
		idx += pos + len(part)
	}
	return true
}

func extractStreamQueryFieldValues(field string, ev events.Event) []string {
	add := func(out []string, v string) []string {
		if c := strings.ToLower(strings.TrimSpace(v)); c != "" {
			return append(out, c)
		}
		return out
	}
	var vals []string
	switch field {
	case "type":
		vals = add(vals, ev.Type)
	case "source":
		vals = add(vals, ev.Source)
	case "severity":
		vals = add(vals, cmp.Or(ev.Severity, "info"))
	case "actor":
		vals = add(vals, ev.Actor)
	case "subject":
		vals = add(vals, ev.Subject)
	case "channel":
		vals = add(vals, ev.ChannelHint)
		vals = add(vals, strVal(ev.Payload["channel_id"]))
		vals = add(vals, strVal(ev.Payload["channel_name"]))
	case "repo":
		vals = add(vals, strVal(ev.Payload["repo"]))
		for _, c := range extractEventRepoCandidates(ev) {
			vals = add(vals, c)
		}
	case "branch":
		vals = add(vals, strVal(ev.Payload["branch"]))
	case "session":
		vals = add(vals, strVal(ev.Payload["session_id"]))
		if strings.HasPrefix(strings.ToLower(ev.Type), "agent.") {
			vals = add(vals, ev.Subject)
		}
	case "device":
		vals = add(vals, strVal(ev.Payload["device"]))
	case "harness":
		vals = add(vals, strVal(ev.Payload["harness"]))
	case "state":
		vals = add(vals, cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]), strVal(ev.Payload["status"])))
	case "old_state":
		vals = add(vals, strVal(ev.Payload["old_state"]))
	case "close_reason":
		vals = add(vals, strVal(ev.Payload["close_reason"]))
	case "title":
		vals = add(vals, ev.Title)
	case "text":
		combined := strings.Join([]string{
			ev.Title,
			ev.Summary,
			strVal(ev.Payload["text"]),
			strVal(ev.Payload["message"]),
			strVal(ev.Payload["last_assistant"]),
		}, " ")
		vals = add(vals, combined)
	}
	return vals
}

func matchStreamQueryTerm(term streamQueryTerm, ev events.Event) bool {
	fieldVals := extractStreamQueryFieldValues(term.Field, ev)
	matched := false
	switch term.Op {
	case ">=", ">", "<=", "<":
		evRank := severityRank(cmp.Or(ev.Severity, "info"))
		for _, want := range term.Values {
			wantRank := severityRank(want)
			if (term.Op == ">=" && evRank >= wantRank) ||
				(term.Op == ">" && evRank > wantRank) ||
				(term.Op == "<=" && evRank <= wantRank) ||
				(term.Op == "<" && evRank < wantRank) {
				matched = true
				break
			}
		}
	default:
		for _, fv := range fieldVals {
			for _, want := range term.Values {
				if term.Field == "title" || term.Field == "text" {
					if !strings.Contains(want, "*") && strings.Contains(fv, want) {
						matched = true
						break
					}
				}
				if globMatchLower(fv, want) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
	}
	if term.Negate {
		return !matched
	}
	return matched
}

func matchStreamQueryTerms(terms []streamQueryTerm, ev events.Event) bool {
	for _, term := range terms {
		if term.Op == "expr" && term.ExprProg != nil {
			ok, evalErr := events.EvalEventExpr(term.ExprProg, ev)
			if evalErr != nil || !ok {
				return false
			}
			continue
		}
		if !matchStreamQueryTerm(term, ev) {
			return false
		}
	}
	return true
}

func (e *Engine) emitScheduledEvent(ctx context.Context, ev events.Event) {
	if e == nil {
		return
	}
	if ev.Source == "" {
		ev.Source = "scheduler"
	}
	if ev.Severity == "" {
		ev.Severity = "info"
	}
	e.HandleBusEvent(ctx, ev)
}

func (e *Engine) handleScheduledTimerDue(ev events.Event, now time.Time) {
	if eventMatchesMutes(ev, e.loadEventMutes(now)) {
		return
	}
	chID := cmp.Or(strings.TrimSpace(strVal(ev.Payload["channel_id"])), strings.TrimSpace(ev.ChannelHint), "general")
	if chID == "events" {
		chID = "general"
	}
	topicID := strings.TrimSpace(strVal(ev.Payload["topic_id"]))
	dedupe := cmp.Or(strings.TrimSpace(strVal(ev.Payload["dedupe_key"])), ev.DedupeKey, fmt.Sprintf("tmr:%d", now.UTC().UnixNano()))
	model := strings.TrimSpace(strVal(ev.Payload["model"]))
	payload := map[string]any{
		"timer_id":   strVal(ev.Payload["timer_id"]),
		"timer_name": strVal(ev.Payload["timer_name"]),
		"prompt":     strVal(ev.Payload["prompt"]),
	}
	if _, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "timer", dedupe, payload, model); qErr == nil && ins {
		e.notify()
	}
}

func (e *Engine) handleScheduledBusEvent(ctx context.Context, cfg Config, ev events.Event, now time.Time) bool {
	if !strings.EqualFold(strings.TrimSpace(ev.Source), "scheduler") {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if !strings.HasPrefix(evType, "schedule.") {
		return false
	}
	switch evType {
	case "schedule.timer_due":
		e.handleScheduledTimerDue(ev, now)
	case "schedule.heartbeat_due":
		if eventMatchesMutes(ev, e.loadEventMutes(now)) {
			return true
		}
		chID := cmp.Or(strings.TrimSpace(strVal(ev.Payload["channel_id"])), "general")
		dedupe := cmp.Or(strings.TrimSpace(strVal(ev.Payload["dedupe_key"])), fmt.Sprintf("hb:%d", now.UTC().UnixNano()))
		model := strings.TrimSpace(strVal(ev.Payload["model"]))
		payload := map[string]any{"prompt": strVal(ev.Payload["prompt"])}
		if _, ins, qErr := e.store.EnqueueInbox(chID, "heartbeat", dedupe, payload, model); qErr == nil && ins {
			e.notify()
		}
	case "schedule.digest_flush":
		e.RunTriageSweep(ctx, now, TriageSweepOptions{Mode: "briefing", Force: true})
	case "schedule.stream_learn":
		e.handleScheduledStreamLearn(ctx, ev, now)
	case "schedule.topic_lifecycle":
		e.handleScheduledTopicLifecycle(ctx, cfg, ev, now)
	default:
		return false
	}
	return true
}

func (e *Engine) handleScheduledStreamLearn(ctx context.Context, _ events.Event, now time.Time) {
	e.spawnBG(ctx, streamLearnRequestTimeout, func(tCtx context.Context) {
		if _, err := e.DistillStreamPreferences(tCtx, now); err != nil {
			e.logObserver("stream preference distillation failed: %v", err)
		}
	})
}

func (e *Engine) handleScheduledTopicLifecycle(ctx context.Context, cfg Config, _ events.Event, now time.Time) {
	e.spawnBG(ctx, 45*time.Second, func(tCtx context.Context) {
		e.runTopicLifecyclePass(tCtx, cfg, now, false)
	})
}
