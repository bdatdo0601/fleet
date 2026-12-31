package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

type toolLoopTracker struct {
	prevCallsDigest           string
	prevOutcomesDigest        string
	consecutiveRepeatRounds   int
	consecutiveAllErrorRounds int
}

func canonicalizeToolCallArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	norm, err := json.Marshal(parsed)
	if err != nil {
		return trimmed
	}
	return string(norm)
}

func toolBatchLoopDigest(calls []ToolCall, toolMsgs []ChatMessage, batchSteps []ToolStep) (callsDigest, outcomesDigest string, allErrors bool) {
	if len(calls) == 0 {
		return "", "", false
	}
	ch := sha256.New()
	for _, tc := range calls {
		ch.Write([]byte(tc.Function.Name))
		ch.Write([]byte{0})
		ch.Write([]byte(canonicalizeToolCallArgs(tc.Function.Arguments)))
		ch.Write([]byte{'\n'})
	}
	callsDigest = hex.EncodeToString(ch.Sum(nil))

	oh := sha256.New()
	for _, m := range toolMsgs {
		if m.Role != "tool" {
			continue
		}
		if s, ok := m.Content.(string); ok {
			oh.Write([]byte(s))
		} else {
			_, _ = fmt.Fprint(oh, m.Content)
		}
		oh.Write([]byte{0})
	}
	outcomesDigest = hex.EncodeToString(oh.Sum(nil))

	topCount := 0
	allErr := true
	for _, st := range batchSteps {
		if st.Inner {
			continue
		}
		topCount++
		if st.Status != "error" {
			allErr = false
		}
	}
	return callsDigest, outcomesDigest, topCount > 0 && allErr
}

func appendToolLoopNotice(toolMsgs []ChatMessage, notice string) {
	if notice == "" {
		return
	}
	for i := len(toolMsgs) - 1; i >= 0; i-- {
		if toolMsgs[i].Role != "tool" {
			continue
		}
		if s, ok := toolMsgs[i].Content.(string); ok {
			toolMsgs[i].Content = s + "\n\n" + notice
			return
		}
	}
}

func (t *toolLoopTracker) observe(calls []ToolCall, toolMsgs []ChatMessage, batchSteps []ToolStep, roundNum, offset int) bool {
	callsDigest, outcomesDigest, allErrors := toolBatchLoopDigest(calls, toolMsgs, batchSteps)
	if callsDigest != "" && callsDigest == t.prevCallsDigest && outcomesDigest == t.prevOutcomesDigest {
		t.consecutiveRepeatRounds++
	} else {
		t.consecutiveRepeatRounds = 0
	}
	t.prevCallsDigest = callsDigest
	t.prevOutcomesDigest = outcomesDigest

	if allErrors {
		t.consecutiveAllErrorRounds++
	} else {
		t.consecutiveAllErrorRounds = 0
	}

	if t.consecutiveRepeatRounds >= 2 {
		appendToolLoopNotice(toolMsgs, "[Loop guard: Repeated the same tool call(s) 3 times with identical output. Stop calling tools and present your best final answer or explain what is blocked.]")
		return true
	}
	if t.consecutiveRepeatRounds == 1 {
		appendToolLoopNotice(toolMsgs, "[Loop notice: You repeated the exact same tool call(s) with the same result. Change approach, batch remaining work in one call, or answer the user now.]")
	}
	if t.consecutiveAllErrorRounds >= 3 && t.consecutiveAllErrorRounds%3 == 0 {
		appendToolLoopNotice(toolMsgs, "[Loop notice: Multiple consecutive tool rounds returned only errors. Inspect the error/schema once or explain the blocker to the user instead of retrying blindly.]")
	}
	if t.consecutiveRepeatRounds == 0 && offset > 0 && (offset+1)%5 == 0 {
		appendToolLoopNotice(toolMsgs, fmt.Sprintf("[Efficiency note: Round %d reached. Batch remaining lookups in parallel or in a single code_exec script, or answer now if you have enough information.]", roundNum))
	}
	return false
}

func (e *Engine) finishLoopGuardTurn(ctx context.Context, ts *turnExecState, roundNum int, toolMsgs []ChatMessage, canBeSilent bool) error {
	ts.msgs = append(ts.msgs, toolMsgs...)
	finalRound := roundNum + 1
	finalCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, finalRound))
	turn, err := e.streamTurnRound(finalCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, finalRound, ts.msgs, nil, canBeSilent, ts.opts.Visibility == WorkerVisibilitySilent)
	if err != nil {
		return err
	}
	ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
	ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
	ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
	ts.totalUsage.CostUSD += turn.Usage.CostUSD
	appendBoundedReasoning(&ts.reasoning, turn.Reasoning)
	return e.finishTurnResponse(ctx, ts, turn.Content)
}

func (e *Engine) effectiveMaxToolRounds() int {
	if e != nil && e.maxToolRoundsOverride > 0 {
		return e.maxToolRoundsOverride
	}
	return maxToolRounds
}

func (e *Engine) effectiveMaxToolRoundsForTurn(source, proactiveDecision string) int {
	if e != nil && e.maxToolRoundsOverride > 0 {
		return e.maxToolRoundsOverride
	}
	if !isBackgroundTurnSource(source) {
		return maxToolRounds
	}
	switch {
	case source == "agent_handoff" || source == "conversation_delegation":
		return defaultDelegatedMaxToolRounds
	case source == briefingEnrichSource || source == briefingRecheckSource:
		if e != nil && e.store != nil {
			tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
			if tCfg.WorkerMaxToolRounds > 0 {
				return tCfg.WorkerMaxToolRounds
			}
		}
		return DefaultTriageWorkerMaxToolRounds
	case proactiveDecision == "fyi":
		return 1
	case proactiveDecision == "quiet_prep":
		return defaultQuietPrepMaxToolRounds
	default:
		if e == nil {
			return DefaultBackgroundMaxToolRounds
		}
		return normalizeBackgroundMaxToolRounds(e.Config().BackgroundMaxToolRounds)
	}
}

func buildMaxToolRoundsChoiceWidget() WidgetPayload {
	return WidgetPayload{
		Kind:  "choices",
		Title: "Resume",
		Data: map[string]any{
			"choices": []map[string]string{
				{
					"label": "Continue",
					"value": "Continue from where you stopped after reaching the tool-round limit.",
				},
			},
		},
	}
}

func buildMaxToolRoundsStopContent(limit int, steps []ToolStep, notes []string) string {
	topSteps := make([]ToolStep, 0, len(steps))
	innerCount := 0
	for _, s := range steps {
		if s.Inner {
			innerCount++
			continue
		}
		topSteps = append(topSteps, s)
	}
	var b strings.Builder
	if innerCount > 0 {
		fmt.Fprintf(&b, "Stopped after reaching max tool rounds (%d; %d tool call(s) executed; %d inner code call(s)).", limit, len(topSteps), innerCount)
	} else {
		fmt.Fprintf(&b, "Stopped after reaching max tool rounds (%d; %d tool call(s) executed).", limit, len(topSteps))
	}
	if len(notes) > 0 {
		b.WriteString("\n\nRecent progress notes:")
		start := max(0, len(notes)-3)
		for _, n := range notes[start:] {
			fmt.Fprintf(&b, "\n- %s", truncateText(strings.TrimSpace(n), 200))
		}
	}
	lastSteps := topSteps
	if len(lastSteps) == 0 {
		lastSteps = steps
	}
	if len(lastSteps) > 0 {
		b.WriteString("\n\nLast tool calls:")
		start := max(0, len(lastSteps)-5)
		for _, s := range lastSteps[start:] {
			detail := cmp.Or(s.Error, s.Summary)
			if detail != "" {
				fmt.Fprintf(&b, "\n- round %d `%s` (%s): %s", s.Round, s.Name, s.Status, truncateText(detail, 160))
			} else {
				fmt.Fprintf(&b, "\n- round %d `%s` (%s)", s.Round, s.Name, s.Status)
			}
		}
	}
	b.WriteString("\n\nReply \"continue\" (or click Continue below) to resume with recent tool history preserved.")
	return b.String()
}
