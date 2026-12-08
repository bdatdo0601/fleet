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
	defaultMaxRunRestarts     = 5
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
	switch strings.TrimSpace(name) {
	case "tools_search", "tools_info", "tool_output_read", "transcribe_audio",
		"fleet_providers", "fleet_list_agents", "fleet_inspect_agent",
		"fleet_session_events", "fleet_session_artifacts", "fleet_agent_transcript",
		"fleet_events_list", "fleet_system_health", "fleet_list_paths",
		"fleet_memory_search", "fleet_memory_get", "fleet_slack_channels", "fleet_slack_read",
		"skill_list", "skill_read", "skill_search", "skill_fetch",
		"vault_search", "vault_read",
		"timer_list", "credential_list_aliases",
		"onepassword_list_vaults", "onepassword_list_items", "onepassword_get_item_meta",
		"mcp_list", "mcp_test",
		"assistant_config_get", "sandbox_list_files", "sandbox_read_file", "sandbox_view_media",
		"host_list_dir", "host_read_file",
		"custom_tool_list", "custom_tool_read",
		"render_card", "render_a2ui", "render_table", "render_dashboard", "render_ui", "ask_form":
		return ReplayPolicySafe
	case "fleet_memory_proposals", "fleet_notify_job":
		if args, err := decodeToolArgs(rawArgs); err == nil {
			if strings.EqualFold(strArg(args, "action"), "list") {
				return ReplayPolicySafe
			}
		}
		return ReplayPolicyUnsafe
	default:
		return ReplayPolicyUnsafe
	}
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
		calls, roundResults, roundIntents, hasCalls := parseRoundSteps(byRound[roundNum])
		if !hasCalls {
			continue
		}
		if maxRoundExclusive > 0 && roundNum == maxRoundExclusive {
			appendPartialRoundReplay(&out, roundNum, calls, roundResults, skipCallID)
			continue
		}
		if appendCompleteRoundReplay(&out, roundNum, calls, roundResults) {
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

func parseRoundSteps(rSteps []RunStep) (assistantCallsStepPayload, map[string]toolResultStepPayload, map[string]RunStep, bool) {
	var calls assistantCallsStepPayload
	var hasCalls bool
	roundResults := make(map[string]toolResultStepPayload)
	roundIntents := make(map[string]RunStep)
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
		}
	}
	return calls, roundResults, roundIntents, hasCalls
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
