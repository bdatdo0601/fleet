package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	defaultMaxRunRestarts     = 5  // consecutive restarts without a new round
	maxTotalRunRestarts       = 25 // all restarts, so a run that advances and crashes repeatedly still stops
	runStepRetention          = 24 * time.Hour
	runRowRetention           = 7 * 24 * time.Hour
	maxReplayRoundsOnContinue = 40
	maxReplayPayloadBytes     = 256 * 1024

	// ReplayPolicySafe indicates a read-only/idempotent tool that can safely rerun if interrupted mid-call.
	ReplayPolicySafe = "safe"
	// ReplayPolicyUnsafe indicates a tool with potential side effects that must settle as interrupted if cut off mid-call.
	ReplayPolicyUnsafe = "unsafe"
)

func effectiveToolCallID(roundNum, idx int, rawID string) string {
	return cmp.Or(strings.TrimSpace(rawID), fmt.Sprintf("r%d-%d", roundNum, idx))
}

func toolReplayPolicy(name, rawArgs string) string {
	def, ok := builtInToolIndex[strings.TrimSpace(name)]
	if !ok {
		return ReplayPolicyUnsafe
	}
	if def.ReplayFn != nil {
		return def.ReplayFn(rawArgs)
	}
	return cmp.Or(def.ReplayPolicy, ReplayPolicyUnsafe)
}

type assistantCallsStepPayload struct {
	Content   string     `json:"content,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls"`
}

type toolIntentStepPayload struct {
	Arguments string `json:"arguments,omitempty"`
}

type toolResultStepPayload struct {
	Content     string          `json:"content"`
	Step        ToolStep        `json:"step"`
	Widgets     []WidgetPayload `json:"widgets,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`
	Interrupted bool            `json:"interrupted,omitempty"`
}

type codeCallIntentPayload struct {
	ToolName  string `json:"tool_name"`
	Arguments string `json:"arguments,omitempty"`
}

type codeCallResultPayload struct {
	ToolName   string          `json:"tool_name"`
	Arguments  string          `json:"arguments,omitempty"`
	Shaped     string          `json:"shaped,omitempty"`
	Step       ToolStep        `json:"step"`
	Widgets    []WidgetPayload `json:"widgets,omitempty"`
	ErrCode    string          `json:"err_code,omitempty"`
	ErrMessage string          `json:"err_message,omitempty"`
	ErrStatus  int             `json:"err_status,omitempty"`
	ApprovalID string          `json:"approval_id,omitempty"`
	Note       string          `json:"note,omitempty"`
}

type userSteerStepPayload struct {
	InboxEventID  int64  `json:"inbox_event_id"`
	MessageID     int64  `json:"message_id,omitempty"`
	Content       string `json:"content"`
	Source        string `json:"source,omitempty"`
	AssistantText string `json:"assistant_text,omitempty"`
}

func formatSteeredUserPrompt(content string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "[User steering mid-turn — adjust your remaining steps accordingly]"
	}
	return "[User steering mid-turn — adjust your remaining steps accordingly]\n" + trimmed
}

func collectSteeredMessageIDs(steps []RunStep) map[int64]bool {
	var out map[int64]bool
	for _, st := range steps {
		if st.Kind != RunStepUserSteer {
			continue
		}
		var p userSteerStepPayload
		if json.Unmarshal([]byte(st.PayloadJSON), &p) == nil && p.MessageID > 0 {
			if out == nil {
				out = make(map[int64]bool)
			}
			out[p.MessageID] = true
		}
	}
	return out
}

type reconstructedRun struct {
	Msgs              []ChatMessage
	Steps             []ToolStep
	Widgets           []WidgetPayload
	IncompleteRound   int
	IncompleteCalls   assistantCallsStepPayload
	CompletedByCallID map[string]toolResultStepPayload
	IntentsByCallID   map[string]RunStep
}

func reconstructRunHistory(steps []RunStep, maxRoundExclusive int, skipCallID string) reconstructedRun {
	out := reconstructedRun{
		CompletedByCallID: make(map[string]toolResultStepPayload),
		IntentsByCallID:   make(map[string]RunStep),
	}
	if len(steps) == 0 {
		return out
	}
	rounds, byRound := groupStepsByRound(steps)
	for _, roundNum := range rounds {
		if maxRoundExclusive > 0 && roundNum > maxRoundExclusive {
			break
		}
		for _, st := range byRound[roundNum] {
			if st.Kind != RunStepCompactionAdopted {
				continue
			}
			var cp compactionAdoptedStepPayload
			if json.Unmarshal([]byte(st.PayloadJSON), &cp) == nil && strings.TrimSpace(cp.SummaryMarkdown) != "" {
				out.Msgs = []ChatMessage{{
					Role:    "system",
					Content: "[Mid-turn compaction of earlier tool rounds]\n" + strings.TrimSpace(cp.SummaryMarkdown),
				}}
			}
		}
		calls, roundResults, roundIntents, roundSteers, hasCalls := parseRoundSteps(byRound[roundNum])
		if !hasCalls {
			if len(roundSteers) > 0 && (maxRoundExclusive == 0 || roundNum < maxRoundExclusive || skipCallID == "") {
				appendSteerReplay(&out, roundSteers, true)
			}
			continue
		}
		if maxRoundExclusive > 0 && roundNum == maxRoundExclusive {
			appendPartialRoundReplay(&out, roundNum, calls, roundResults, skipCallID)
			if skipCallID == "" && len(roundSteers) > 0 {
				appendSteerReplay(&out, roundSteers, false)
			}
			continue
		}
		if appendCompleteRoundReplay(&out, roundNum, calls, roundResults) {
			if len(roundSteers) > 0 {
				appendSteerReplay(&out, roundSteers, false)
			}
			continue
		}
		if maxRoundExclusive == 0 {
			out.IncompleteRound = roundNum
			out.IncompleteCalls = calls
			out.CompletedByCallID = roundResults
			out.IntentsByCallID = roundIntents
		}
	}
	return out
}

func appendSteerReplay(out *reconstructedRun, steers []userSteerStepPayload, includeAssistant bool) {
	if len(steers) == 0 {
		return
	}
	if includeAssistant {
		if txt := strings.TrimSpace(steers[0].AssistantText); txt != "" {
			out.Msgs = append(out.Msgs, ChatMessage{Role: "assistant", Content: txt})
		}
	}
	for _, s := range steers {
		out.Msgs = append(out.Msgs, ChatMessage{Role: "user", Content: formatSteeredUserPrompt(s.Content)})
	}
}

func partitionStepsByMaxRound(steps []RunStep, boundaryRound int) (within, after []RunStep) {
	for _, st := range steps {
		if st.Round <= boundaryRound {
			within = append(within, st)
			continue
		}
		after = append(after, st)
	}
	return within, after
}

func groupStepsByRound(steps []RunStep) ([]int, map[int][]RunStep) {
	var rounds []int
	byRound := make(map[int][]RunStep)
	for _, st := range steps {
		if _, exists := byRound[st.Round]; !exists {
			rounds = append(rounds, st.Round)
		}
		byRound[st.Round] = append(byRound[st.Round], st)
	}
	slices.Sort(rounds)
	return rounds, byRound
}

func parseRoundSteps(rSteps []RunStep) (assistantCallsStepPayload, map[string]toolResultStepPayload, map[string]RunStep, []userSteerStepPayload, bool) {
	var calls assistantCallsStepPayload
	var hasCalls bool
	roundResults := make(map[string]toolResultStepPayload)
	roundIntents := make(map[string]RunStep)
	var roundSteers []userSteerStepPayload
	for _, st := range rSteps {
		switch st.Kind {
		case RunStepAssistantCalls:
			if json.Unmarshal([]byte(st.PayloadJSON), &calls) == nil && len(calls.ToolCalls) > 0 {
				hasCalls = true
			}
		case RunStepToolIntent:
			roundIntents[st.CallID] = st
		case RunStepToolResult:
			var res toolResultStepPayload
			if json.Unmarshal([]byte(st.PayloadJSON), &res) == nil {
				roundResults[st.CallID] = res
			}
		case RunStepUserSteer:
			var steer userSteerStepPayload
			if json.Unmarshal([]byte(st.PayloadJSON), &steer) == nil {
				roundSteers = append(roundSteers, steer)
			}
		}
	}
	return calls, roundResults, roundIntents, roundSteers, hasCalls
}

func appendPartialRoundReplay(
	out *reconstructedRun,
	roundNum int,
	calls assistantCallsStepPayload,
	roundResults map[string]toolResultStepPayload,
	skipCallID string,
) {
	var siblingCalls []ToolCall
	var siblingMsgs []ChatMessage
	for idx, tc := range calls.ToolCalls {
		cid := effectiveToolCallID(roundNum, idx, tc.ID)
		if skipCallID != "" && cid == skipCallID {
			continue
		}
		res, ok := roundResults[cid]
		if !ok {
			continue
		}
		tcCopy := tc
		tcCopy.ID = cid
		tcCopy.Function.Arguments = sanitizeToolCallArgsForHistory(tcCopy.Function.Arguments)
		siblingCalls = append(siblingCalls, tcCopy)
		siblingMsgs = append(siblingMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: res.Content})
		out.Steps = append(out.Steps, res.Step)
		out.Widgets = append(out.Widgets, res.Widgets...)
	}
	if len(siblingCalls) > 0 {
		out.Msgs = append(out.Msgs, ChatMessage{Role: "assistant", Content: calls.Content, ToolCalls: siblingCalls})
		out.Msgs = append(out.Msgs, siblingMsgs...)
	}
}

func appendCompleteRoundReplay(
	out *reconstructedRun,
	roundNum int,
	calls assistantCallsStepPayload,
	roundResults map[string]toolResultStepPayload,
) bool {
	normCalls := make([]ToolCall, len(calls.ToolCalls))
	toolMsgs := make([]ChatMessage, 0, len(calls.ToolCalls))
	for idx, tc := range calls.ToolCalls {
		cid := effectiveToolCallID(roundNum, idx, tc.ID)
		res, ok := roundResults[cid]
		if !ok {
			return false
		}
		tc.ID = cid
		tc.Function.Arguments = sanitizeToolCallArgsForHistory(tc.Function.Arguments)
		normCalls[idx] = tc
		toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: res.Content})
	}
	for _, tc := range normCalls {
		res := roundResults[tc.ID]
		out.Steps = append(out.Steps, res.Step)
		out.Widgets = append(out.Widgets, res.Widgets...)
	}
	out.Msgs = append(out.Msgs, ChatMessage{Role: "assistant", Content: calls.Content, ToolCalls: normCalls})
	out.Msgs = append(out.Msgs, toolMsgs...)
	return true
}

func chatMessageContentBytes(m ChatMessage) int {
	n := 0
	switch v := m.Content.(type) {
	case string:
		n += len(v)
	default:
		if b, err := json.Marshal(v); err == nil {
			n += len(b)
		}
	}
	for _, tc := range m.ToolCalls {
		n += len(tc.Function.Name) + len(tc.Function.Arguments) + len(tc.ID)
	}
	return n
}

func boundHistoryForReplay(history []ChatMessage, maxRounds, maxBytes int) []ChatMessage {
	if len(history) == 0 {
		return nil
	}
	type roundGroup struct {
		msgs  []ChatMessage
		bytes int
	}
	var groups []roundGroup
	for i := 0; i < len(history); {
		if history[i].Role == "assistant" {
			j := i + 1
			b := chatMessageContentBytes(history[i])
			for j < len(history) && history[j].Role == "tool" {
				b += chatMessageContentBytes(history[j])
				j++
			}
			groups = append(groups, roundGroup{msgs: history[i:j], bytes: b})
			i = j
			continue
		}
		groups = append(groups, roundGroup{msgs: history[i : i+1], bytes: chatMessageContentBytes(history[i])})
		i++
	}
	if maxRounds > 0 && len(groups) > maxRounds {
		groups = groups[len(groups)-maxRounds:]
	}
	if maxBytes > 0 {
		total := 0
		for _, g := range groups {
			total += g.bytes
		}
		for len(groups) > 1 && total > maxBytes {
			total -= groups[0].bytes
			groups = groups[1:]
		}
	}
	out := make([]ChatMessage, 0, len(history))
	for _, g := range groups {
		out = append(out, g.msgs...)
	}
	return out
}

func insertHistoryBeforeMarker(msgs, history []ChatMessage, markerPrefix string) []ChatMessage {
	if len(history) == 0 {
		return msgs
	}
	insertIdx := len(msgs)
	if markerPrefix != "" {
		for i, msg := range slices.Backward(msgs) {
			if msg.Role != "assistant" {
				continue
			}
			txt, _ := msg.Content.(string)
			if strings.HasPrefix(strings.TrimSpace(txt), markerPrefix) {
				insertIdx = i
				break
			}
		}
	}
	if insertIdx == len(msgs) {
		for i, msg := range slices.Backward(msgs) {
			if msg.Role == "user" {
				insertIdx = i
				break
			}
		}
	}
	out := make([]ChatMessage, 0, len(msgs)+len(history))
	out = append(out, msgs[:insertIdx]...)
	out = append(out, history...)
	out = append(out, msgs[insertIdx:]...)
	return out
}

func isContinueAfterLimitPrompt(text string) bool {
	clean := strings.ToLower(strings.TrimSpace(text))
	clean = strings.Trim(clean, ".!\"'")
	switch clean {
	case "continue", "resume", "keep going":
		return true
	}
	return strings.HasPrefix(clean, "continue from where you stopped")
}

func buildInterruptedCodeExecSummary(steps []RunStep, round int, parentCallID string) string {
	prefix := parentCallID + ":"
	var completed []string
	for _, st := range steps {
		if st.Round != round || st.Kind != RunStepCodeCallResult {
			continue
		}
		if parentCallID != "" && !strings.HasPrefix(st.CallID, prefix) {
			continue
		}
		var res codeCallResultPayload
		if json.Unmarshal([]byte(st.PayloadJSON), &res) != nil {
			continue
		}
		status := cmp.Or(res.Step.Status, "ok")
		if res.ErrMessage != "" {
			completed = append(completed, fmt.Sprintf("%s (%s: %s)", res.ToolName, status, truncateText(res.ErrMessage, 100)))
		} else {
			completed = append(completed, fmt.Sprintf("%s (%s)", res.ToolName, status))
		}
	}
	if len(completed) == 0 {
		return `{"error":"code_exec was interrupted by a daemon restart before completion and may have partially run"}`
	}
	b, _ := json.Marshal(map[string]any{
		"error":                   "code_exec was interrupted by a daemon restart before completion and may have partially run",
		"completed_bridged_calls": completed,
	})
	return string(b)
}
