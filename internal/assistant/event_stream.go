package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
	"github.com/expr-lang/expr/vm"
)

const (
	idleTerminalMinProb         = 0.70
	defaultIdleHeadRunes        = 450
	defaultIdleTailRunes        = 750
	streamFeedbackLearnMinCount = 5
	metaKeyEvaluatedIdleDigests = "events_evaluated_idle_digests"
	maxEvaluatedIdleDigests     = 200
)

type pendingIdleCheck struct {
	SessionID       string
	TransitionEvent *events.Event
	WatchEvent      *events.Event
	FirstSeenAt     time.Time
	LastSeenAt      time.Time
	DueAt           time.Time
}

type pendingRuleEvent struct {
	Job   NotifyJob
	Event events.Event
	DueAt time.Time
}

type eventStream struct {
	mu                  sync.Mutex
	pendingIdle         map[string]*pendingIdleCheck
	evaluatedIdleDigest map[string]string
	evaluatedIdleLoaded bool
	pendingRuleDebounce map[string]*pendingRuleEvent

	prefsMu       sync.Mutex
	prefsText     string
	prefsLoadedAt time.Time
	prefsModTime  time.Time
}

func newEventStream() *eventStream {
	return &eventStream{
		pendingIdle:         make(map[string]*pendingIdleCheck),
		evaluatedIdleDigest: make(map[string]string),
		pendingRuleDebounce: make(map[string]*pendingRuleEvent),
	}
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

func matchStreamQuery(raw string, ev events.Event) bool {
	terms, err := parseStreamQuery(raw)
	if err != nil {
		return false
	}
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

func headTailExcerpt(s string, headRunes, tailRunes int) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= headRunes+tailRunes+20 {
		return trimmed
	}
	head := strings.TrimSpace(string(runes[:headRunes]))
	tail := strings.TrimSpace(string(runes[len(runes)-tailRunes:]))
	return head + "\n...[truncated]...\n" + tail
}

func idleSettleDuration(cfg EventProactiveConfig) time.Duration {
	norm := normalizeEventProactiveConfig(cfg)
	return time.Duration(max(norm.AgentDebounceSeconds, 1)) * time.Second
}

func cloneStreamEvent(ev events.Event) events.Event {
	cp := ev
	if ev.Payload != nil {
		cp.Payload = maps.Clone(ev.Payload)
	}
	return cp
}

func (e *Engine) ensureEvaluatedIdleDigestsLoaded() {
	if e == nil || e.eventStream == nil || e.store == nil {
		return
	}
	e.eventStream.mu.Lock()
	loaded := e.eventStream.evaluatedIdleLoaded
	e.eventStream.mu.Unlock()
	if loaded {
		return
	}
	raw, ok, err := e.store.GetMeta(metaKeyEvaluatedIdleDigests)
	var persisted map[string]string
	if err == nil && ok && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &persisted)
	}
	e.eventStream.mu.Lock()
	if !e.eventStream.evaluatedIdleLoaded {
		for k, v := range persisted {
			if k != "" && v != "" && e.eventStream.evaluatedIdleDigest[k] == "" {
				e.eventStream.evaluatedIdleDigest[k] = v
			}
		}
		e.eventStream.evaluatedIdleLoaded = true
	}
	e.eventStream.mu.Unlock()
}

func (e *Engine) saveEvaluatedIdleDigests() {
	if e == nil || e.eventStream == nil || e.store == nil {
		return
	}
	e.eventStream.mu.Lock()
	for len(e.eventStream.evaluatedIdleDigest) > maxEvaluatedIdleDigests {
		for k := range e.eventStream.evaluatedIdleDigest {
			delete(e.eventStream.evaluatedIdleDigest, k)
			break
		}
	}
	snapshot := maps.Clone(e.eventStream.evaluatedIdleDigest)
	e.eventStream.mu.Unlock()
	if b, err := json.Marshal(snapshot); err == nil {
		_ = e.store.SetMeta(metaKeyEvaluatedIdleDigests, string(b))
	}
}

func (e *Engine) cancelPendingIdle(sid string, clearEvaluated bool) {
	if e == nil || e.eventStream == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(sid))
	if key == "" {
		return
	}
	if clearEvaluated {
		e.ensureEvaluatedIdleDigestsLoaded()
	}
	e.eventStream.mu.Lock()
	delete(e.eventStream.pendingIdle, key)
	hadEvaluated := false
	if clearEvaluated {
		_, hadEvaluated = e.eventStream.evaluatedIdleDigest[key]
		delete(e.eventStream.evaluatedIdleDigest, key)
	}
	e.eventStream.mu.Unlock()
	if hadEvaluated {
		e.saveEvaluatedIdleDigests()
	}
}

func (es *eventStream) upsertPendingIdle(sid, key string, ev events.Event, evType string, now, dueAt time.Time) (supersededID int64) {
	es.mu.Lock()
	defer es.mu.Unlock()
	cur := es.pendingIdle[key]
	if cur == nil {
		cur = &pendingIdleCheck{
			SessionID:   sid,
			FirstSeenAt: now,
		}
		es.pendingIdle[key] = cur
	}
	evCopy := cloneStreamEvent(ev)
	if evType == "agent.watch" {
		if cur.WatchEvent != nil && cur.WatchEvent.ID > 0 && cur.WatchEvent.ID != evCopy.ID {
			supersededID = cur.WatchEvent.ID
		}
		cur.WatchEvent = &evCopy
	} else {
		if cur.TransitionEvent != nil && cur.TransitionEvent.ID > 0 && cur.TransitionEvent.ID != evCopy.ID {
			supersededID = cur.TransitionEvent.ID
		}
		cur.TransitionEvent = &evCopy
	}
	cur.LastSeenAt = now
	cur.DueAt = dueAt
	return supersededID
}

func (e *Engine) bufferIdleEvent(ev events.Event, now time.Time) bool {
	if e == nil || e.eventStream == nil {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if evType != "agent.watch" && (evType != "agent.transition" || ev.Source == "assistant_sweep") {
		return false
	}
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	if newState != "idle" {
		return false
	}
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	if sid == "" {
		return false
	}
	if e.isRecentSessionHandoff(sid, now) {
		e.markEventsHandled(ev.ID)
		return true
	}

	cfg := e.Config()
	key := strings.ToLower(sid)
	e.eventStream.mu.Lock()
	hasWatch := e.eventStream.pendingIdle[key] != nil && e.eventStream.pendingIdle[key].WatchEvent != nil
	e.eventStream.mu.Unlock()

	if evType == "agent.transition" && !agentNotifyStateEnabled(cfg.Events.Proactive, "idle") && !hasWatch {
		e.markEventsHandled(ev.ID)
		return true
	}
	if evType == "agent.watch" && !boolVal(ev.Payload["explicit_watch"]) && !agentNotifyStateEnabled(cfg.Events.Proactive, "idle") {
		e.markEventsHandled(ev.ID)
		return true
	}

	dueAt := now.Add(idleSettleDuration(cfg.Events.Proactive))
	if supersededID := e.eventStream.upsertPendingIdle(sid, key, ev, evType, now, dueAt); supersededID > 0 {
		e.markEventsHandled(supersededID)
	}
	return true
}

// FlushPendingIdleChecks evaluates any buffered per-session idle checks whose debounce window has elapsed.
func (e *Engine) FlushPendingIdleChecks(ctx context.Context, now time.Time) int {
	if e == nil || e.eventStream == nil {
		return 0
	}
	e.eventStream.mu.Lock()
	var due []*pendingIdleCheck
	for k, entry := range e.eventStream.pendingIdle {
		if !entry.DueAt.After(now) {
			due = append(due, entry)
			delete(e.eventStream.pendingIdle, k)
		}
	}
	e.eventStream.mu.Unlock()
	if len(due) == 0 {
		return 0
	}

	snaps, _ := e.listSweepAgentSnapshots()
	liveBySID := make(map[string]sweepAgentSnapshot, len(snaps))
	for _, s := range snaps {
		if sid := strings.ToLower(strings.TrimSpace(s.SessionID)); sid != "" {
			liveBySID[sid] = s
		}
	}
	for _, entry := range due {
		e.processSettledIdleCheck(ctx, entry, liveBySID, now)
	}
	return len(due)
}

func (e *Engine) enrichIdleEventFromSnapshot(ev *events.Event, snap sweepAgentSnapshot) {
	if ev == nil {
		return
	}
	if ev.Payload == nil {
		ev.Payload = make(map[string]any)
	}
	if snap.LastDigest != nil {
		if fa := strings.TrimSpace(snap.LastDigest.FinalAssistant); fa != "" {
			ev.Payload["last_assistant"] = fa
		}
	}
	if strings.TrimSpace(snap.Summary) != "" {
		ev.Payload["summary"] = snap.Summary
	}
	if strings.TrimSpace(snap.GitDiffStat) != "" {
		ev.Payload["git_diff_stat"] = snap.GitDiffStat
	}
	if strings.TrimSpace(snap.Repo) != "" {
		ev.Payload["repo"] = snap.Repo
	}
	if strings.TrimSpace(snap.Branch) != "" {
		ev.Payload["branch"] = snap.Branch
	}
	if strings.TrimSpace(snap.CWD) != "" {
		ev.Payload["cwd"] = snap.CWD
	}
	if strings.TrimSpace(snap.Name) != "" {
		ev.Payload["name"] = snap.Name
	}
	if strings.TrimSpace(snap.Device) != "" {
		ev.Payload["device"] = snap.Device
	}
	if strings.TrimSpace(snap.Harness) != "" {
		ev.Payload["harness"] = snap.Harness
	}
	if snap.TurnCount > 0 {
		ev.Payload["turn_count"] = snap.TurnCount
	}
	if snap.LiveProgress != nil {
		ev.Payload["live_progress"] = snap.LiveProgress
	}
}

func markIdleEntryHandled(e *Engine, entry *pendingIdleCheck) {
	if e == nil || entry == nil {
		return
	}
	var ids []int64
	if entry.WatchEvent != nil && entry.WatchEvent.ID > 0 {
		ids = append(ids, entry.WatchEvent.ID)
	}
	if entry.TransitionEvent != nil && entry.TransitionEvent.ID > 0 {
		ids = append(ids, entry.TransitionEvent.ID)
	}
	if len(ids) > 0 {
		e.markEventsHandled(ids...)
	}
}

func (e *Engine) buildIdleDecisionState(ev events.Event, hasActiveWatch bool, snap sweepAgentSnapshot, hasSnap bool) map[string]any {
	lastAsst := strings.TrimSpace(strVal(ev.Payload["last_assistant"]))
	if hasSnap && snap.LastDigest != nil && strings.TrimSpace(snap.LastDigest.FinalAssistant) != "" {
		lastAsst = strings.TrimSpace(snap.LastDigest.FinalAssistant)
	}
	turnCount := snap.TurnCount
	if turnCount == 0 {
		if tc, ok := ev.Payload["turn_count"].(int); ok {
			turnCount = tc
		}
	}
	state := map[string]any{
		"session_id":       cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject),
		"harness":          strings.TrimSpace(cmp.Or(strVal(ev.Payload["harness"]), snap.Harness)),
		"repo":             strings.TrimSpace(cmp.Or(strVal(ev.Payload["repo"]), snap.Repo)),
		"branch":           strings.TrimSpace(cmp.Or(strVal(ev.Payload["branch"]), snap.Branch)),
		"old_state":        strings.TrimSpace(strVal(ev.Payload["old_state"])),
		"turn_count":       turnCount,
		"has_active_watch": hasActiveWatch,
	}
	if hasSnap && snap.StateAgeSeconds > 0 {
		state["state_age_seconds"] = snap.StateAgeSeconds
	}
	if summary := strings.TrimSpace(cmp.Or(strVal(ev.Payload["summary"]), snap.Summary, ev.Summary)); summary != "" {
		state["summary"] = truncateText(summary, 300)
	}
	if diffStat := strings.TrimSpace(cmp.Or(strVal(ev.Payload["git_diff_stat"]), snap.GitDiffStat)); diffStat != "" {
		state["git_diff_stat"] = truncateText(diffStat, 250)
	}
	if lastAsst != "" {
		state["last_assistant_excerpt"] = headTailExcerpt(lastAsst, defaultIdleHeadRunes, defaultIdleTailRunes)
	}
	if hasSnap && snap.LiveProgress != nil {
		if rawLP, jErr := json.Marshal(snap.LiveProgress); jErr == nil {
			state["live_progress"] = truncateText(string(rawLP), 400)
		}
	}
	if pCfg := normalizeEventProactiveConfig(e.Config().Events.Proactive); pCfg.TriageNotes != "" {
		state["triage_notes"] = pCfg.TriageNotes
	}
	if prefs := e.loadLearnedStreamPrefs(); prefs != "" {
		state["learned_prefs"] = prefs
	}
	return state
}

func (e *Engine) evaluateIdleSessionWithJev(
	ctx context.Context,
	ev events.Event,
	hasActiveWatch bool,
	snap sweepAgentSnapshot,
	hasSnap bool,
) (verdict string, prob float64, available bool) {
	if e == nil || e.llm == nil {
		return "", 0, false
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) || strings.TrimSpace(rtCfg.Models.Decision) == "" {
		return "", 0, false
	}
	state := e.buildIdleDecisionState(ev, hasActiveWatch, snap, hasSnap)
	questions := []DecisionQuestion{{
		ID:   "idle_status",
		Type: "choice",
		Instructions: "Determine whether this idle coding-agent session is actually finished/blocked or merely pausing mid-work. " +
			"Note that sessions returning from waiting_process can still be terminal_complete when their final report shows the task/PR is done.",
		Criteria: map[string]string{
			"terminal_complete":   "Session finished its task, delivered a final answer/report, merged a PR, or explicitly completed its goal",
			"blocked_needs_user":  "Session stopped because it needs user input, a decision, review, or manual approval to proceed",
			"in_progress_waiting": "Mid-task pause, waiting on CI, subagents, tests, or background commands with more work pending",
			"noise_or_empty":      "Empty, trivial, or unchanged state with nothing actionable to report",
		},
	}}

	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.idle_classify",
	})
	ans, dErr := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if dErr != nil {
		return "", 0, false
	}
	choice := strings.ToLower(strings.TrimSpace(ans["idle_status"].Value))
	return choice, ans["idle_status"].Prob(choice), true
}

func isIdleVerdictActionable(verdict string, prob float64, available, hasWatch bool) bool {
	if available {
		return (verdict == "terminal_complete" || verdict == "blocked_needs_user") && prob >= idleTerminalMinProb
	}
	return hasWatch
}

func (e *Engine) processSettledIdleCheck(ctx context.Context, entry *pendingIdleCheck, liveBySID map[string]sweepAgentSnapshot, now time.Time) {
	if e == nil || entry == nil {
		return
	}
	primary := cmp.Or(entry.WatchEvent, entry.TransitionEvent)
	if primary == nil {
		return
	}
	sid := strings.TrimSpace(cmp.Or(entry.SessionID, strVal(primary.Payload["session_id"]), primary.Subject))
	key := strings.ToLower(sid)
	snap, hasSnap := liveBySID[key]
	if hasSnap && strings.ToLower(strings.TrimSpace(snap.State)) != "idle" {
		markIdleEntryHandled(e, entry)
		return
	}
	if hasSnap {
		e.enrichIdleEventFromSnapshot(entry.WatchEvent, snap)
		e.enrichIdleEventFromSnapshot(entry.TransitionEvent, snap)
		primary = cmp.Or(entry.WatchEvent, entry.TransitionEvent)
	}

	digestKey := idleEventDigestKey(*primary)
	if e.isEvaluatedIdleDigestUnchanged(key, digestKey) {
		markIdleEntryHandled(e, entry)
		return
	}

	verdict, prob, available := e.evaluateIdleSessionWithJev(ctx, *primary, entry.WatchEvent != nil, snap, hasSnap)
	actionable := isIdleVerdictActionable(verdict, prob, available, entry.WatchEvent != nil)
	if available {
		label := cmp.Or(strVal(primary.Payload["name"]), sid)
		outcome := "suppressed"
		if actionable {
			outcome = "dispatched"
		}
		e.appendSystemChannelNotice("events", "event:stream",
			fmt.Sprintf("[STREAM] idle gate `%s`: %s (p=%.2f) -> %s", label, verdict, prob, outcome))
	}
	if key != "" && digestKey != "" && (available || actionable) {
		e.ensureEvaluatedIdleDigestsLoaded()
		e.eventStream.mu.Lock()
		e.eventStream.evaluatedIdleDigest[key] = digestKey
		e.eventStream.mu.Unlock()
		e.saveEvaluatedIdleDigests()
	}
	if !actionable {
		if !available && entry.WatchEvent == nil && entry.TransitionEvent != nil {
			ev := *entry.TransitionEvent
			if e.evaluateAndDispatchNotifyJobsForEvent(ctx, e.Config(), ev, now) {
				e.recordIdleNotified(ev, now)
				markIdleEntryHandled(e, entry)
				return
			}
			if strings.TrimSpace(strVal(ev.Payload["last_assistant"])) != "" ||
				strings.TrimSpace(ev.Summary) != "" ||
				strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])) != "" {
				targetCh := resolveEventTargetChannel(e.Config().Events, ev)
				_ = e.recordUnreadDigest(ctx, targetCh, sid, cmp.Or(ev.Title, "Session completed"), cmp.Or(strVal(ev.Payload["last_assistant"]), ev.Summary), "idle_summary", []events.Event{ev}, ev.Severity)
			} else {
				targetCh := resolveEventTargetChannel(e.Config().Events, ev)
				_ = e.recordNoiseDigest(targetCh, "idle_non_actionable", []events.Event{ev}, now)
			}
			e.recordIdleNotified(ev, now)
		}
		markIdleEntryHandled(e, entry)
		return
	}
	e.dispatchActionableIdleEntry(ctx, entry, sid, now)
}

func (e *Engine) isEvaluatedIdleDigestUnchanged(key, digestKey string) bool {
	if key == "" || digestKey == "" {
		return false
	}
	e.ensureEvaluatedIdleDigestsLoaded()
	e.eventStream.mu.Lock()
	defer e.eventStream.mu.Unlock()
	return e.eventStream.evaluatedIdleDigest[key] == digestKey
}

func (e *Engine) dispatchActionableIdleEntry(ctx context.Context, entry *pendingIdleCheck, sid string, now time.Time) {
	if entry.WatchEvent != nil {
		if e.isRecentSessionHandoff(sid, now) {
			_ = e.recordNoiseDigest(resolveEventTargetChannel(e.Config().Events, *entry.WatchEvent), "recent_handoff", []events.Event{*entry.WatchEvent}, now)
			markIdleEntryHandled(e, entry)
			return
		}
		targetChannel := resolveEventTargetChannel(e.Config().Events, *entry.WatchEvent)
		e.enqueueEventTurnWithTopic(*entry.WatchEvent, targetChannel, "")
		if entry.TransitionEvent != nil && entry.TransitionEvent.ID > 0 {
			e.markEventsHandled(entry.TransitionEvent.ID)
		}
		return
	}
	if entry.TransitionEvent != nil {
		e.dispatchUnwatchedIdleTransition(ctx, *entry.TransitionEvent, now)
	}
}

func (e *Engine) dispatchUnwatchedIdleTransition(ctx context.Context, ev events.Event, now time.Time) {
	cfg := e.Config()
	if e.evaluateAndDispatchNotifyJobsForEvent(ctx, cfg, ev, now) {
		e.recordIdleNotified(ev, now)
		return
	}
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	if e.isRecentSessionHandoff(sid, now) {
		_ = e.recordNoiseDigest(resolveEventTargetChannel(cfg.Events, ev), "recent_handoff", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		return
	}
	action, targetChannel := decideStage0Route(cfg.Events, ev)
	if action == routeBatch {
		if e.hasOngoingCandidateTopics() {
			e.enqueueProactiveBatch(ev, now)
			return
		}
		// Unwatched terminal session with no ongoing topic lands in Digest instead of spamming chat.
		_ = e.recordUnreadDigest(ctx, targetChannel, sid, cmp.Or(ev.Title, "Session completed"), cmp.Or(strVal(ev.Payload["last_assistant"]), ev.Summary), "idle_summary", []events.Event{ev}, ev.Severity)
		e.recordIdleNotified(ev, now)
		e.markEventsHandled(ev.ID)
		return
	}
	if action == routeTriage {
		var matchedTopicID string
		action, targetChannel, matchedTopicID = e.triageEventWithSystem1(ctx, ev, targetChannel)
		if action == routeWakeOps {
			pCfg := normalizeEventProactiveConfig(cfg.Events.Proactive)
			if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
				_ = e.recordUnreadDigest(ctx, targetChannel, cmp.Or(strings.TrimSpace(ev.Subject), ev.Type), ev.Title, ev.Summary, "wake_budget_deferred", []events.Event{ev}, ev.Severity)
				e.appendSystemChannelNotice("events", "event:stream", "Deferred triaged idle event to Event Digest — hourly proactive wake budget reached.")
				e.recordIdleNotified(ev, now)
				e.markEventsHandled(ev.ID)
				return
			}
		}
		e.executeRoutedEventWithTopic(ctx, cfg, ev, action, targetChannel, matchedTopicID)
		e.recordIdleNotified(ev, now)
		return
	}
	e.executeRoutedEventWithTopic(ctx, cfg, ev, action, targetChannel, "")
	if action == routeEventsOnly {
		e.markEventsHandled(ev.ID)
	}
}

func (e *Engine) isDeviceTrustedForSweep(device string) bool {
	if e == nil || strings.TrimSpace(device) == "" {
		return false
	}
	e.trustedMu.RLock()
	fn := e.trustedDeviceFn
	e.trustedMu.RUnlock()
	return fn != nil && fn(device)
}

func (e *Engine) buildSweepIdleEntry(s sweepAgentSnapshot, watchBySID map[string]AgentWatchInfo, settle time.Duration, now time.Time) *pendingIdleCheck {
	if strings.ToLower(strings.TrimSpace(s.State)) != "idle" {
		return nil
	}
	refTimeStr := cmp.Or(strings.TrimSpace(s.StateChangedAt), strings.TrimSpace(s.UpdatedAt))
	refTime, ok := parseMessageTime(refTimeStr)
	if !ok || now.Sub(refTime) < settle {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(s.SessionID))
	if key == "" || e.isRecentSessionHandoff(s.SessionID, now) {
		return nil
	}
	w, hasWatch := watchBySID[key]
	if !hasWatch {
		matches, err := e.store.FindOngoingTopicsBySession(s.SessionID)
		if err != nil || len(matches) == 0 {
			return nil
		}
	}
	lastAsst := ""
	if s.LastDigest != nil {
		lastAsst = strings.TrimSpace(s.LastDigest.FinalAssistant)
	}
	if lastAsst == "" && strings.TrimSpace(s.Summary) == "" && strings.TrimSpace(s.GitDiffStat) == "" {
		return nil
	}
	synth := e.synthesizeIdleSweepEvent(s, w, hasWatch, refTimeStr, lastAsst)
	if !e.shouldDispatchSweepIdle(key, s.SessionID, synth) {
		return nil
	}
	entry := &pendingIdleCheck{
		SessionID:   s.SessionID,
		FirstSeenAt: refTime,
		LastSeenAt:  now,
		DueAt:       now,
	}
	if hasWatch {
		entry.WatchEvent = &synth
	} else {
		entry.TransitionEvent = &synth
	}
	return entry
}

func (e *Engine) synthesizeIdleSweepEvent(s sweepAgentSnapshot, w AgentWatchInfo, hasWatch bool, refTimeStr, lastAsst string) events.Event {
	label := cmp.Or(s.Name, s.SessionID)
	payload := map[string]any{
		"origin_trusted": e.isDeviceTrustedForSweep(s.Device),
		"session_id":     s.SessionID,
		"device":         s.Device,
		"harness":        s.Harness,
		"name":           s.Name,
		"repo":           s.Repo,
		"branch":         s.Branch,
		"cwd":            s.CWD,
		"old_state":      "working",
		"new_state":      "idle",
		"summary":        s.Summary,
		"git_diff_stat":  s.GitDiffStat,
		"last_assistant": lastAsst,
		"turn_count":     s.TurnCount,
	}
	if s.LiveProgress != nil {
		payload["live_progress"] = s.LiveProgress
	}
	synth := events.Event{
		Type:      "agent.transition",
		Severity:  "info",
		Source:    "agents",
		Actor:     s.SessionID,
		Subject:   s.SessionID,
		Title:     fmt.Sprintf("Agent %s: idle", label),
		Summary:   fmt.Sprintf("%s (%s on %s) -> idle", label, s.Harness, s.Device),
		Payload:   payload,
		CreatedAt: refTimeStr,
	}
	if hasWatch {
		payload["watch_id"] = w.ID
		payload["explicit_watch"] = w.ExplicitEvents
		if w.TopicID != "" {
			payload["topic_id"] = w.TopicID
		}
		synth.Type = "agent.watch"
		synth.ChannelHint = cmp.Or(strings.TrimSpace(w.ChannelID), "general")
		synth.Title = fmt.Sprintf("Watched agent %s: idle", label)
		synth.Summary = fmt.Sprintf("Watched %s session %s (%s on %s) transitioned to idle.", s.Harness, label, s.SessionID, s.Device)
	}
	return synth
}

func (e *Engine) shouldDispatchSweepIdle(key, sessionID string, synth events.Event) bool {
	e.ensureEvaluatedIdleDigestsLoaded()
	e.eventStream.mu.Lock()
	_, isBuffered := e.eventStream.pendingIdle[key]
	prevEvalDigest := e.eventStream.evaluatedIdleDigest[key]
	e.eventStream.mu.Unlock()
	if isBuffered {
		return false
	}
	digestKey := idleEventDigestKey(synth)
	if digestKey == "" || prevEvalDigest == digestKey {
		return false
	}
	e.routerMu.Lock()
	rec, hasRec := e.idleNotifyBySession[idleNotifyKey(synth.Type, sessionID)]
	e.routerMu.Unlock()
	return !hasRec || rec.turnActive || rec.digestKey != digestKey
}

func (e *Engine) sweepSettledIdleSessions(ctx context.Context, cfg EventsConfig, snaps []sweepAgentSnapshot, now time.Time) {
	if e == nil || e.deps == nil || e.store == nil || e.eventStream == nil || len(snaps) == 0 {
		return
	}
	settle := idleSettleDuration(cfg.Proactive)
	watchBySID := make(map[string]AgentWatchInfo)
	if watches, err := e.deps.ListWatches(""); err == nil {
		for _, w := range watches {
			if sid := strings.ToLower(strings.TrimSpace(w.TargetSession)); sid != "" && slices.Contains(w.Events, "idle") {
				watchBySID[sid] = w
			}
		}
	}
	for _, s := range snaps {
		if entry := e.buildSweepIdleEntry(s, watchBySID, settle, now); entry != nil {
			synth := cmp.Or(entry.WatchEvent, entry.TransitionEvent)
			if synth == nil {
				continue
			}
			evCopy := cloneStreamEvent(*synth)
			if evCopy.Payload == nil {
				evCopy.Payload = make(map[string]any)
			}
			evCopy.Payload["settled"] = true
			evCopy.Payload["sweep_idle"] = true
			e.HandleBusEvent(ctx, evCopy)
		}
	}
}

func (es *eventStream) bufferRuleEvent(j NotifyJob, ev events.Event, now time.Time) {
	if es == nil {
		return
	}
	subj := strings.ToLower(cmp.Or(strings.TrimSpace(ev.Subject), strings.TrimSpace(ev.Type)))
	key := j.ID + ":" + subj
	evCopy := cloneStreamEvent(ev)
	es.mu.Lock()
	es.pendingRuleDebounce[key] = &pendingRuleEvent{
		Job:   j,
		Event: evCopy,
		DueAt: now.Add(time.Duration(max(j.DebounceSeconds, 1)) * time.Second),
	}
	es.mu.Unlock()
}

// FlushPendingRuleDebounces evaluates buffered per-rule events once their debounce window expires.
func (e *Engine) FlushPendingRuleDebounces(ctx context.Context, now time.Time) int {
	if e == nil || e.eventStream == nil || e.store == nil {
		return 0
	}
	e.eventStream.mu.Lock()
	var due []*pendingRuleEvent
	for k, entry := range e.eventStream.pendingRuleDebounce {
		if !entry.DueAt.After(now) {
			due = append(due, entry)
			delete(e.eventStream.pendingRuleDebounce, k)
		}
	}
	e.eventStream.mu.Unlock()
	if len(due) == 0 {
		return 0
	}
	cfg := e.Config()
	for _, item := range due {
		liveJob, err := e.store.GetNotifyJob(item.Job.ID)
		if err != nil || liveJob == nil || liveJob.Status != NotifyJobStatusActive {
			continue
		}
		if notifyJobInCooldown(*liveJob, now) || e.notifyJobInFlightCooldown(*liveJob, now) {
			continue
		}
		ev := item.Event
		ev.Source = "stream_debounce"
		_ = e.evaluateImmediateNotifyJobs(ctx, cfg, ev, []NotifyJob{*liveJob}, now)
	}
	return len(due)
}

func (e *Engine) evaluateNotifyJobWithLLM(ctx context.Context, ev events.Event, j NotifyJob) (MatchedNotifyJob, bool) {
	if e == nil || e.llm == nil {
		return MatchedNotifyJob{}, false
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		return MatchedNotifyJob{}, false
	}
	model := rtCfg.Models.Fast
	if strings.EqualFold(j.Evaluator, NotifyJobEvaluatorLLM) {
		model = rtCfg.Models.DefaultChat
	}
	model = cmp.Or(strings.TrimSpace(model), rtCfg.Models.DefaultChat, rtCfg.Models.Fast)
	if model == "" {
		return MatchedNotifyJob{}, false
	}
	evJSON, _ := json.Marshal(buildNotifyJobEventState(ev))
	sysPrompt := `You evaluate whether a single inbound Fleet event satisfies a user's notification rule. Reply ONLY with compact JSON: {"matched":true|false,"confidence":0.0..1.0,"reason":"short"}.`
	userPrompt := fmt.Sprintf("Rule: %q\nCriteria: %s\nEvent: %s", j.Title, j.Description, string(evJSON))
	tCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "events",
		Stream:    "events.rule_eval_llm",
		ChannelID: j.ChannelID,
		TopicID:   j.TopicID,
	})
	out, cErr := e.llm.CompleteText(tCtx, rtCfg, model, sysPrompt, userPrompt, 120)
	if cErr != nil {
		return MatchedNotifyJob{}, false
	}
	raw := strings.TrimSpace(out)
	if start := strings.IndexByte(raw, '{'); start >= 0 {
		if end := strings.LastIndexByte(raw, '}'); end > start {
			raw = raw[start : end+1]
		}
	}
	var parsed struct {
		Matched    bool    `json:"matched"`
		Confidence float64 `json:"confidence"`
	}
	if json.Unmarshal([]byte(raw), &parsed) != nil || !parsed.Matched {
		return MatchedNotifyJob{}, false
	}
	if parsed.Confidence <= 0 {
		parsed.Confidence = 0.85
	}
	return MatchedNotifyJob{
		ID:            j.ID,
		Title:         j.Title,
		Description:   j.Description,
		Priority:      j.Priority,
		Confidence:    parsed.Confidence,
		Mode:          j.Mode,
		RoutingAction: cmp.Or(j.RoutingAction, NotifyJobActionNotify),
		AutoComplete:  j.AutoComplete,
	}, true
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
		e.markEventsHandled(ev.ID)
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
		e.markEventsHandled(ev.ID)
		e.notify()
	}
}

func (e *Engine) handleScheduledRuleCheck(ctx context.Context, ev events.Event, now time.Time) {
	jobID := strings.TrimSpace(strVal(ev.Payload["notify_job_id"]))
	if jobID == "" {
		e.markEventsHandled(ev.ID)
		return
	}
	job, gErr := e.store.GetNotifyJob(jobID)
	if gErr != nil || job == nil || job.Status != NotifyJobStatusActive || eventMatchesMutes(ev, e.loadEventMutes(now)) {
		e.markEventsHandled(ev.ID)
		return
	}
	if job.SessionID != "" && !job.AlwaysNotify && e.deps != nil {
		if e.handleScheduledSessionRuleCheck(ctx, *job, ev, now) {
			e.markEventsHandled(ev.ID)
			return
		}
	}
	chID := cmp.Or(strings.TrimSpace(job.ChannelID), "general")
	if chID == "events" {
		chID = "general"
	}
	topicID := ""
	if isStaticBoundTopicID(job.TopicID) {
		topicID = job.TopicID
	}
	dedupe := cmp.Or(strings.TrimSpace(strVal(ev.Payload["dedupe_key"])), fmt.Sprintf("nj:%s:%d", job.ID, now.UTC().UnixNano()))
	payload := maps.Clone(ev.Payload)
	if _, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "notify_job", dedupe, payload, ""); qErr == nil && ins {
		e.markEventsHandled(ev.ID)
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
	case "schedule.rule_check":
		e.handleScheduledRuleCheck(ctx, ev, now)
	case "schedule.heartbeat_due":
		if eventMatchesMutes(ev, e.loadEventMutes(now)) {
			e.markEventsHandled(ev.ID)
			return true
		}
		chID := cmp.Or(strings.TrimSpace(strVal(ev.Payload["channel_id"])), "general")
		dedupe := cmp.Or(strings.TrimSpace(strVal(ev.Payload["dedupe_key"])), fmt.Sprintf("hb:%d", now.UTC().UnixNano()))
		model := strings.TrimSpace(strVal(ev.Payload["model"]))
		payload := map[string]any{"prompt": strVal(ev.Payload["prompt"])}
		if _, ins, qErr := e.store.EnqueueInbox(chID, "heartbeat", dedupe, payload, model); qErr == nil && ins {
			e.markEventsHandled(ev.ID)
			e.notify()
		}
	case "schedule.digest_flush":
		e.flushScheduledDigestToStore(ctx, cfg, now)
		e.markEventsHandled(ev.ID)
	case "schedule.stream_learn":
		e.handleScheduledStreamLearn(ctx, ev, now)
	case "schedule.topic_lifecycle":
		e.handleScheduledTopicLifecycle(ctx, cfg, ev, now)
	default:
		return false
	}
	return true
}

func (e *Engine) handleScheduledStreamLearn(ctx context.Context, ev events.Event, now time.Time) {
	e.spawnBG(ctx, streamLearnRequestTimeout, func(tCtx context.Context) {
		if _, err := e.DistillStreamPreferences(tCtx, now); err != nil {
			e.logObserver("stream preference distillation failed: %v", err)
		}
	})
	e.markEventsHandled(ev.ID)
}

func (e *Engine) handleScheduledTopicLifecycle(ctx context.Context, cfg Config, ev events.Event, now time.Time) {
	e.spawnBG(ctx, 45*time.Second, func(tCtx context.Context) {
		e.runTopicLifecyclePass(tCtx, cfg, now, false)
	})
	e.markEventsHandled(ev.ID)
}

func (e *Engine) handleScheduledSessionRuleCheck(ctx context.Context, job NotifyJob, ev events.Event, now time.Time) bool {
	snaps, err := e.listSweepAgentSnapshots()
	if err != nil {
		return false
	}
	var matchSnap *sweepAgentSnapshot
	for i := range snaps {
		if strings.EqualFold(snaps[i].SessionID, job.SessionID) {
			matchSnap = &snaps[i]
			break
		}
	}
	nowISO := formatTimerUTC(now.UTC())
	if matchSnap == nil || strings.EqualFold(matchSnap.State, "closed") {
		if job.AutoComplete {
			if r, rErr := e.store.RetireNotifyJob(job.ID, NotifyJobStatusCompleted, "Monitored session ended", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
		}
		return true
	}
	if !strings.EqualFold(matchSnap.State, "idle") {
		// Session is actively working or waiting; skip full-LLM turn on periodic tick.
		return true
	}
	synth := events.Event{
		Type:    "agent.transition",
		Subject: matchSnap.SessionID,
		Payload: map[string]any{
			"session_id": matchSnap.SessionID,
			"harness":    matchSnap.Harness,
			"repo":       matchSnap.Repo,
			"branch":     matchSnap.Branch,
		},
	}
	e.enrichIdleEventFromSnapshot(&synth, *matchSnap)
	verdict, prob, available := e.evaluateIdleSessionWithJev(ctx, synth, false, *matchSnap, true)
	if !available {
		return false
	}
	if (verdict != "terminal_complete" && verdict != "blocked_needs_user") || prob < idleTerminalMinProb {
		// Still mid-task; keep quiet without burning full LLM tokens.
		return true
	}
	chID := cmp.Or(strings.TrimSpace(job.ChannelID), "general")
	topicID := ""
	if isStaticBoundTopicID(job.TopicID) {
		topicID = job.TopicID
	}
	matched := []MatchedNotifyJob{{
		ID:            job.ID,
		Title:         job.Title,
		Description:   job.Description,
		Priority:      job.Priority,
		Confidence:    prob,
		Mode:          job.Mode,
		RoutingAction: cmp.Or(job.RoutingAction, NotifyJobActionNotify),
		AutoComplete:  job.AutoComplete,
	}}
	payload := map[string]any{
		"notify_job_id":       job.ID,
		"matched_notify_jobs": matched,
		"prompt":              buildNotifyJobSchedulePrompt(job, now),
	}
	dedupe := fmt.Sprintf("nj-idle:%s:%d", job.ID, now.UTC().UnixNano())
	if _, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "notify_job", dedupe, payload, ""); qErr == nil && ins {
		e.markNotifyJobInFlight(matched, now)
		if job.AutoComplete {
			if r, rErr := e.store.RetireNotifyJob(job.ID, NotifyJobStatusCompleted, "Monitored session reached terminal idle", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
		}
		e.notify()
	}
	_ = ev
	return true
}
