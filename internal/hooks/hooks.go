// Package hooks processes local agent lifecycle hooks and forwards them to `fleet node` over a local Unix socket.
package hooks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/transcript"
)

const maxHookInputBytes = 1 << 20

// ClaudeProcessPID returns the owning Claude process PID from CLAUDE_PID, falling back to os.Getppid().
func ClaudeProcessPID() int {
	if raw := strings.TrimSpace(os.Getenv("CLAUDE_PID")); raw != "" {
		if pid, err := strconv.Atoi(raw); err == nil && pid > 0 {
			return pid
		}
	}
	return os.Getppid()
}

// EnvSessionName returns the Fleet-assigned session name from the environment, if present.
func EnvSessionName(harness string) string {
	if v := strings.TrimSpace(os.Getenv("FLEET_SESSION_NAME")); v != "" {
		return v
	}
	if harness == "antigravity" || harness == "agy" {
		if v := strings.TrimSpace(os.Getenv("AGY_SESSION_NAME")); v != "" {
			return v
		}
	}
	return ""
}

func sessionStartMessage(sessionID, sessionName string) string {
	idLabel := fmt.Sprintf("`%s`", sessionID)
	if sessionName != "" {
		idLabel = fmt.Sprintf("`%s` (name `%s`)", sessionID, sessionName)
	}
	return fmt.Sprintf(
		"Fleet session: %s. Managed by `fleet node` with native MCP tools (`fleet_peers`, `fleet_message`, `fleet_watch`, `fleet_spawn`, `fleet_skill`, `fleet_tools_search`, `fleet_tool_call`) and `fleet` CLI (`--session %s`). "+
			"Push milestone progress via `fleet_message(action=\"note\")` or `fleet agents note %s \"...\"`, "+
			"and hand off to the assistant via `fleet_message(action=\"handoff\")` or `fleet agents handoff --session %s \"...\"`.",
		idLabel, sessionID, sessionID, sessionID,
	)
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func summarizeQuestions(toolName string, args any) string {
	if m, ok := args.(map[string]any); ok {
		if qs, ok := m["questions"].([]any); ok && len(qs) > 0 {
			var parts []string
			for _, raw := range qs {
				if q, ok := raw.(map[string]any); ok {
					if txt := strings.TrimSpace(cmp.Or(strVal(q["question"]), strVal(q["header"]))); txt != "" {
						parts = append(parts, txt)
					}
				}
			}
			if len(parts) > 0 {
				return agents.TruncateRunes(strings.Join(parts, " | "), 400)
			}
		}
		for _, k := range []string{"question", "prompt"} {
			if txt := strings.TrimSpace(strVal(m[k])); txt != "" {
				return agents.TruncateRunes(txt, 400)
			}
		}
	}
	return agents.TruncateRunes(transcript.FmtTool(toolName, args), 400)
}

func extractQuestionOptions(args any) string {
	m, ok := args.(map[string]any)
	if !ok {
		return ""
	}
	var labels []string
	collectOpts := func(rawOpts any) {
		arr, ok := rawOpts.([]any)
		if !ok {
			return
		}
		for _, item := range arr {
			switch v := item.(type) {
			case string:
				if s := strings.TrimSpace(v); s != "" {
					labels = append(labels, s)
				}
			case map[string]any:
				if s := strings.TrimSpace(cmp.Or(strVal(v["label"]), strVal(v["title"]), strVal(v["value"]))); s != "" {
					labels = append(labels, s)
				}
			}
		}
	}
	if qs, ok := m["questions"].([]any); ok && len(qs) > 0 {
		if q, ok := qs[0].(map[string]any); ok {
			collectOpts(q["options"])
		}
	} else {
		collectOpts(m["options"])
	}
	if len(labels) == 0 {
		return ""
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return ""
	}
	return agents.TruncateRunes(string(b), 800)
}

func summarizeToolDetail(toolName string, toolInput any) string {
	m, ok := toolInput.(map[string]any)
	if !ok {
		return agents.TruncateRunes(strings.TrimSpace(strVal(toolInput)), 400)
	}
	for _, k := range []string{"command", "CommandLine", "cmd", "file_path", "TargetFile", "path", "AbsolutePath", "description"} {
		if s := strings.TrimSpace(strVal(m[k])); s != "" {
			return agents.TruncateRunes(s, 400)
		}
	}
	return agents.TruncateRunes(transcript.FmtTool(toolName, m), 400)
}

func pendingActionMap(kind, tool, detail, event, options string) map[string]string {
	m := map[string]string{"kind": kind, "detail": detail, "event": event, "source": "hook"}
	if tool != "" {
		m["tool"] = tool
	}
	if options != "" {
		m["options"] = options
	}
	return m
}

var lookupClaudeProcInfoFn = func(pid int) (ppid int, cmdLine string) {
	if pid <= 1 {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "ppid=,command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return 0, ""
	}
	ppid, _ = strconv.Atoi(fields[0])
	if len(fields) == 1 {
		return ppid, ""
	}
	_, rest, _ := strings.Cut(strings.TrimSpace(string(out)), fields[0])
	return ppid, strings.TrimSpace(rest)
}

func isClaudeAppCommand(cmdLine string) bool {
	lower := strings.ToLower(cmdLine)
	if strings.Contains(lower, "claude.app/") {
		return true
	}
	return strings.Contains(lower, "claude") && strings.Contains(lower, " remote-control")
}

func isClaudeAppSession() bool {
	entrypoint := strings.ToLower(strings.TrimSpace(os.Getenv("CLAUDE_CODE_ENTRYPOINT")))
	if strings.Contains(entrypoint, "desktop") || entrypoint == "local-agent" {
		return true
	}
	if strings.TrimSpace(os.Getenv("CLAUDE_CODE_REMOTE")) != "" ||
		strings.TrimSpace(os.Getenv("CLAUDE_CODE_REMOTE_SESSION_ID")) != "" ||
		strings.TrimSpace(os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET")) != "" {
		return true
	}
	cur := ClaudeProcessPID()
	for range 4 {
		if cur <= 1 {
			break
		}
		ppid, cmdLine := lookupClaudeProcInfoFn(cur)
		if isClaudeAppCommand(cmdLine) {
			return true
		}
		if ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

func detectHookBackend(harness string) (backend, rexSession, rexBlock, tmuxPane string) {
	rexSession = strings.TrimSpace(os.Getenv("REX_SESSION"))
	rexBlock = strings.TrimSpace(os.Getenv("REX_BLOCK"))
	tmuxPane = strings.TrimSpace(os.Getenv("TMUX_PANE"))
	target := strings.ToLower(strings.TrimSpace(cmp.Or(os.Getenv("FLEET_SESSION_TARGET"), os.Getenv("AGY_SESSION_TARGET"))))
	switch {
	case target == "rex" || rexBlock != "" || rexSession != "":
		backend = agents.BackendRex
	case target == "tmux" || tmuxPane != "":
		backend = agents.BackendTmux
	case harness == "antigravity":
		backend = agents.BackendApp
	case harness == "claude" && isClaudeAppSession():
		backend = agents.BackendApp
	default:
		backend = agents.BackendStandalone
	}
	return backend, rexSession, rexBlock, tmuxPane
}

type hookInput struct {
	HookEventName     string   `json:"hookEventName"`
	ConversationID    string   `json:"conversationId"`
	WorkspacePaths    []string `json:"workspacePaths"`
	TranscriptPath    string   `json:"transcriptPath"`
	TerminationReason string   `json:"terminationReason"`
	ToolCall          *struct {
		Name string `json:"name"`
		Args any    `json:"args"`
	} `json:"toolCall"`

	SnakeEvent                string `json:"hook_event_name"`
	SessionID                 string `json:"session_id"`
	SnakeTranscriptPath       string `json:"transcript_path"`
	ToolName                  string `json:"tool_name"`
	ToolInput                 any    `json:"tool_input"`
	NotificationType          string `json:"notification_type"`
	Message                   string `json:"message"`
	Title                     string `json:"title"`
	Error                     string `json:"error"`
	CWD                       string `json:"cwd"`
	AgentID                   string `json:"agent_id"`
	AgentIDCamel              string `json:"agentId"`
	AgentType                 string `json:"agent_type"`
	AgentTypeCamel            string `json:"agentType"`
	ParentConvID              string `json:"parentConversationId"`
	ParentConvSnake           string `json:"parent_conversation_id"`
	IsSubagent                bool   `json:"isSubagent"`
	FullyIdle                 *bool  `json:"fullyIdle,omitempty"`
	LastAssistantMessage      string `json:"last_assistant_message"`
	LastAssistantMessageKebab string `json:"last-assistant-message"`
	LastAssistantMessageCamel string `json:"lastAssistantMessage"`
	StopReason                string `json:"stop_reason"`
	ErrorDetails              string `json:"error_details"`
}

func classifyAntigravityHook(event string, in *hookInput) (state, stopReason, toolErr string, pending map[string]string) {
	switch event {
	case "Stop":
		sr := cmp.Or(in.TerminationReason, "end_turn")
		if in.FullyIdle != nil && !*in.FullyIdle {
			return "waiting_process", sr, "", pendingActionMap("process", "", "Waiting on background task", event, "")
		}
		return "idle", sr, "", nil
	case "PreToolUse":
		if in.ToolCall != nil {
			switch in.ToolCall.Name {
			case "ask_question":
				return "waiting_question", "", "", pendingActionMap("question", in.ToolCall.Name, summarizeQuestions(in.ToolCall.Name, in.ToolCall.Args), event, extractQuestionOptions(in.ToolCall.Args))
			case "ask_permission":
				return "waiting_permission", "", "", pendingActionMap("permission", in.ToolCall.Name, summarizeToolDetail(in.ToolCall.Name, in.ToolCall.Args), event, "")
			}
		}
		return "working", "", "", nil
	default:
		return "working", "", "", nil
	}
}

func classifyClaudeHook(event string, in *hookInput) (state, stopReason, toolErr string, pending map[string]string, handled bool) {
	switch event {
	case "PermissionRequest", "PreToolUse":
		switch in.ToolName {
		case "AskUserQuestion":
			return "waiting_question", "", "", pendingActionMap("question", in.ToolName, summarizeQuestions(in.ToolName, in.ToolInput), event, extractQuestionOptions(in.ToolInput)), true
		case "ExitPlanMode":
			return "waiting_question", "", "", pendingActionMap("question", in.ToolName, "Waiting for plan approval", event, ""), true
		}
		if event == "PermissionRequest" {
			return "waiting_permission", "", "", pendingActionMap("permission", in.ToolName, summarizeToolDetail(in.ToolName, in.ToolInput), event, ""), true
		}
		return "working", "", "", nil, true
	case "PostToolUseFailure", "PermissionDenied":
		return "working", "", cmp.Or(strings.TrimSpace(in.Error), in.ToolName+" failed"), nil, true
	case "StopFailure":
		return "idle", "error", "", nil, true
	case "Notification":
		msg := agents.TruncateRunes(strings.TrimSpace(cmp.Or(in.Message, in.Title)), 400)
		switch in.NotificationType {
		case "permission_prompt":
			return "waiting_permission", "", "", pendingActionMap("permission", "", cmp.Or(msg, "Waiting for permission approval"), "Notification:"+in.NotificationType, ""), true
		case "elicitation_dialog", "elicitation_url_dialog", "agent_needs_input":
			return "waiting_question", "", "", pendingActionMap("question", "", cmp.Or(msg, "Waiting for user input"), "Notification:"+in.NotificationType, ""), true
		case "idle_prompt":
			return "idle", "end_turn", "", nil, true
		default:
			return "", "", "", nil, true
		}
	default:
		return "", "", "", nil, false
	}
}

func classifyCodexHook(event string, in *hookInput) (state, stopReason string, pending map[string]string, handled bool) {
	switch event {
	case "PermissionRequest":
		return "waiting_permission", "", pendingActionMap("permission", in.ToolName, summarizeToolDetail(in.ToolName, in.ToolInput), event, ""), true
	case "PreToolUse":
		if in.ToolName == "request_user_input" {
			return "waiting_question", "", pendingActionMap("question", in.ToolName, summarizeQuestions(in.ToolName, in.ToolInput), event, extractQuestionOptions(in.ToolInput)), true
		}
		return "working", "", nil, true
	case "Interrupt":
		return "idle", "interrupted", nil, true
	default:
		return "", "", nil, false
	}
}

func classifyHookEvent(harness, event string, in *hookInput) (state, stopReason, toolErr string, pending map[string]string) {
	switch harness {
	case "antigravity":
		return classifyAntigravityHook(event, in)
	case "claude":
		if s, sr, te, p, ok := classifyClaudeHook(event, in); ok {
			return s, sr, te, p
		}
	case "codex":
		if s, sr, p, ok := classifyCodexHook(event, in); ok {
			return s, sr, "", p
		}
	}
	switch event {
	case "Stop":
		return "idle", cmp.Or(strings.TrimSpace(in.StopReason), "end_turn"), "", nil
	case "SessionEnd":
		return "closed", "session_end", "", nil
	default:
		return "working", "", "", nil
	}
}

func isSubagentHook(in *hookInput) bool {
	return in.AgentID != "" || in.AgentIDCamel != "" || in.ParentConvID != "" || in.ParentConvSnake != "" || in.IsSubagent
}

func parseHookInput(harness string, stdin io.Reader) (in hookInput, event, rawID, cwd, transcriptPath string) {
	rawBytes, _ := io.ReadAll(io.LimitReader(stdin, maxHookInputBytes))
	if trimmed := bytes.TrimSpace(rawBytes); len(trimmed) > 0 {
		_ = json.Unmarshal(trimmed, &in)
	}
	cwdDefault, _ := os.Getwd()
	if harness == "antigravity" {
		rawID = cmp.Or(in.ConversationID, "agy")
		fallbackWS := ""
		if len(in.WorkspacePaths) > 0 {
			fallbackWS = in.WorkspacePaths[0]
		}
		effCWD := cmp.Or(in.CWD, fallbackWS, cwdDefault)
		if fallbackWS == "" && in.ConversationID != "" {
			if trackedDir := session.LookupAppSessionDirectory(harness, in.ConversationID); trackedDir != "" {
				effCWD = trackedDir
			}
		}
		return in, in.HookEventName, rawID, effCWD, in.TranscriptPath
	}
	pid := os.Getppid()
	if harness == "claude" {
		pid = ClaudeProcessPID()
	}
	return in, in.SnakeEvent, cmp.Or(in.SessionID, fmt.Sprintf("pid-%d", pid)), cmp.Or(in.CWD, cwdDefault), in.SnakeTranscriptPath
}

func pushToLocalNode(sockPath string, env node.HookEnvelope) node.HookResponse {
	sp := cmp.Or(strings.TrimSpace(sockPath), paths.NodeSocketPath())
	body, err := json.Marshal(env)
	if err != nil {
		return node.HookResponse{}
	}
	hc := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sp)
			},
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://node/hook", bytes.NewReader(body))
	if err != nil {
		return node.HookResponse{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return node.HookResponse{}
	}
	defer func() { _ = resp.Body.Close() }()
	var out node.HookResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return out
}

func formatPeerRoster(peers []agents.PeerSummary) string {
	if len(peers) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Active Fleet Peers]\n")
	for _, p := range peers {
		label := cmp.Or(p.Name, p.SessionID)
		repo := cmp.Or(p.Repo, "-")
		follow := "note-only"
		if p.CanFollowUp {
			follow = "follow-up ok"
		}
		fmt.Fprintf(&b, "- `%s` (%s/%s, repo=%s, state=%s, %s)\n", p.SessionID, p.Harness, p.Device, repo, p.State, follow)
		if p.Name != "" && p.Name != p.SessionID {
			fmt.Fprintf(&b, "  handle: `%s`\n", p.Name)
		}
		_ = label
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatPeerInbox(items []agents.PeerInboxItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Fleet Peer Updates]\n")
	for _, it := range items {
		head := cmp.Or(it.Title, it.Kind)
		from := cmp.Or(it.From, "fleet")
		fmt.Fprintf(&b, "- [%s from %s] %s\n", head, from, it.Body)
	}
	return strings.TrimRight(b.String(), "\n")
}

func fetchSessionMemoryContext(apiURL, memRepo string) string {
	api, err := client.ResolveAPI(apiURL)
	if err == nil {
		var resp struct {
			Context string `json:"context"`
		}
		q := "/v1/memory/context"
		if memRepo != "" {
			q += "?repo=" + url.QueryEscape(memRepo)
		}
		if client.Call(api, http.MethodGet, q, nil, 2*time.Second, nil, &resp) == nil && resp.Context != "" {
			_ = memory.SaveContextCache(paths.CacheDir(), memRepo, resp.Context, nil, nil)
			return resp.Context
		}
	}
	return memory.LoadContextCache(paths.CacheDir(), memRepo)
}

func formatHookOutput(harness, event, sessionID, sessionName, peerRoster, peerInbox, memoryContext string) map[string]any {
	var parts []string
	if event == "SessionStart" && sessionID != "" {
		parts = append(parts, sessionStartMessage(sessionID, sessionName))
	}
	if event == "SessionStart" && peerRoster != "" {
		parts = append(parts, peerRoster)
	}
	if (event == "SessionStart" || event == "PreInvocation" || event == "UserPromptSubmit") && peerInbox != "" {
		parts = append(parts, peerInbox)
	}
	if event == "SessionStart" && memoryContext != "" {
		parts = append(parts, memoryContext)
	}
	joined := strings.Join(parts, "\n\n")
	if harness == "antigravity" {
		switch event {
		case "PreToolUse", "Stop":
			return map[string]any{"decision": "allow"}
		case "SessionStart", "PreInvocation":
			if joined == "" {
				return map[string]any{}
			}
			return map[string]any{"injectSteps": []map[string]any{{"systemMessage": map[string]any{"systemMessage": joined}}}}
		default:
			return map[string]any{}
		}
	}
	if (event == "SessionStart" || event == "UserPromptSubmit") && joined != "" {
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": joined}}
	}
	return map[string]any{}
}

func resolveHookPID(harness string) (int, *int) {
	var pidVal int
	switch harness {
	case "claude":
		pidVal = ClaudeProcessPID()
		return pidVal, &pidVal
	case "codex":
		pidVal = os.Getppid()
		return pidVal, &pidVal
	default:
		return 0, nil
	}
}

func isSuppressedHookSession(harness, rawID string, pidVal int, in *hookInput) bool {
	if isSubagentHook(in) || session.IsNestedSessionChild(harness, rawID, pidVal) {
		return true
	}
	return harness == "antigravity" && rawID != "" && rawID != "agy" && session.IsAgySubagentConversation(rawID)
}

func isSubagentLifecycleEvent(harness, event string) bool {
	return (harness == "claude" || harness == "codex") && (event == "SubagentStart" || event == "SubagentStop")
}

func hookAgyLSEnv(harness string) (string, string) {
	if harness != "antigravity" {
		return "", ""
	}
	return strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS")), strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
}

func resolveCodexDaemonHook(harness, event, rawID, cwd, transcriptPath string, pidVal int, pidPtr *int) (int, *int, session.CodexManagedBinding, bool) {
	if harness != "codex" || !session.IsCodexAppServerPID(pidVal) {
		return pidVal, pidPtr, session.CodexManagedBinding{}, false
	}
	if isSubagentLifecycleEvent(harness, event) {
		return 0, nil, session.CodexManagedBinding{}, false
	}
	binding, ok := session.ResolveCodexHookContext(rawID, cwd, transcriptPath)
	if ok && binding.PID > 0 {
		resolvedPID := binding.PID
		return resolvedPID, &resolvedPID, binding, true
	}
	return 0, nil, binding, ok
}

// RunHook processes a single lifecycle hook payload from stdin, forwards it to local `fleet node`, and writes harness JSON to stdout.
func RunHook(harness string, stdin io.Reader, stdout io.Writer, apiURL string) (int, error) {
	if !paths.ValidHarness(harness) {
		return 1, fmt.Errorf("unknown harness %q", harness)
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	in, event, rawID, cwd, transcriptPath := parseHookInput(harness, stdin)
	pidVal, pidPtr := resolveHookPID(harness)
	subagentLifecycle := isSubagentLifecycleEvent(harness, event)
	pidVal, pidPtr, codexBinding, hasCodexBinding := resolveCodexDaemonHook(harness, event, rawID, cwd, transcriptPath, pidVal, pidPtr)
	suppressed := session.IsNestedSessionChild(harness, rawID, pidVal)
	if !subagentLifecycle {
		suppressed = suppressed || isSuppressedHookSession(harness, rawID, pidVal, &in)
	}
	if suppressed {
		output := formatHookOutput(harness, event, "", "", "", "", "")
		b, _ := json.Marshal(output)
		_, _ = stdout.Write(append(b, '\n'))
		return 0, nil
	}
	if !hasCodexBinding && os.Getenv("FLEET_SESSION_TARGET") != "" && rawID != "" && rawID != "agy" && !strings.HasPrefix(rawID, "pid-") {
		session.RecordHookStateWithPID(harness, rawID, cwd, transcriptPath, pidVal)
	}
	if subagentLifecycle {
		_ = pushToLocalNode("", node.HookEnvelope{
			Harness:      harness,
			Event:        event,
			RawID:        rawID,
			PID:          pidPtr,
			CWD:          cwd,
			Transcript:   transcriptPath,
			SubagentID:   cmp.Or(in.AgentID, in.AgentIDCamel),
			SubagentType: cmp.Or(in.AgentType, in.AgentTypeCamel),
		})
		_, _ = io.WriteString(stdout, "{}\n")
		return 0, nil
	}

	state, stopReason, toolErr, pending := classifyHookEvent(harness, event, &in)
	if state == "" {
		_, _ = io.WriteString(stdout, "{}\n")
		return 0, nil
	}

	sessName, backend, rexSess, rexBlk, tmuxPane, lastAssistantMsg := resolveHookSessionMeta(
		harness, event, rawID, &in, codexBinding, hasCodexBinding,
	)
	title, _ := ReadSessionTitle(harness, rawID, transcriptPath, "", "")
	agyLSAddr, agyCSRFToken := hookAgyLSEnv(harness)
	hookResp := pushToLocalNode("", node.HookEnvelope{
		Harness:              harness,
		Backend:              backend,
		Event:                event,
		RawID:                rawID,
		PID:                  pidPtr,
		CWD:                  cwd,
		Transcript:           transcriptPath,
		State:                state,
		StopReason:           stopReason,
		PendingAction:        pending,
		Name:                 sessName,
		Title:                title,
		ClaudeSocket:         strings.TrimSpace(os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET")),
		ClaudeToken:          os.Getenv("CLAUDE_CODE_MESSAGING_TOKEN"),
		AgyLSAddress:         agyLSAddr,
		AgyCSRFToken:         agyCSRFToken,
		RexSession:           rexSess,
		RexBlock:             rexBlk,
		TmuxPane:             tmuxPane,
		ToolError:            toolErr,
		LastAssistantMessage: lastAssistantMsg,
		FullyIdle:            in.FullyIdle,
	})

	devName := "local"
	if n, err := client.LoadNode(); err == nil && strings.TrimSpace(n.Name) != "" {
		devName = strings.TrimSpace(n.Name)
	}
	return emitFormattedHookOutput(stdout, harness, event, devName, rawID, cwd, sessName, apiURL, hookResp)
}

func resolveHookSessionMeta(harness, event, rawID string, in *hookInput, codexBinding session.CodexManagedBinding, hasCodexBinding bool) (sessName, backend, rexSess, rexBlk, tmuxPane, lastAssistantMsg string) {
	sessName = EnvSessionName(harness)
	if hasCodexBinding && codexBinding.Name != "" {
		sessName = cmp.Or(sessName, codexBinding.Name)
	}
	if sessName == "" && harness == "antigravity" && rawID != "" {
		sessName = session.LookupAppSessionName(harness, rawID)
	}
	lastAssistantMsg = agents.TruncateRunes(
		strings.TrimSpace(cmp.Or(in.LastAssistantMessage, in.LastAssistantMessageKebab, in.LastAssistantMessageCamel)),
		transcript.MaxLastAssistantRunes,
	)
	if event == "StopFailure" && lastAssistantMsg == "" {
		if errDetail := strings.TrimSpace(cmp.Or(in.Error, in.ErrorDetails, in.Message)); errDetail != "" {
			lastAssistantMsg = "Turn stopped with error: " + agents.TruncateRunes(errDetail, 1000)
		}
	}
	backend, rexSess, rexBlk, tmuxPane = detectHookBackend(harness)
	if hasCodexBinding {
		backend = cmp.Or(codexBinding.Backend, backend)
		rexSess = cmp.Or(codexBinding.RexSession, rexSess)
		rexBlk = cmp.Or(codexBinding.RexBlock, rexBlk)
		tmuxPane = cmp.Or(codexBinding.TmuxPane, tmuxPane)
	}
	return sessName, backend, rexSess, rexBlk, tmuxPane, lastAssistantMsg
}

func emitFormattedHookOutput(stdout io.Writer, harness, event, devName, rawID, cwd, sessName, apiURL string, hookResp node.HookResponse) (int, error) {
	sessionID := hookResp.SessionID
	if sessionID == "" {
		sessionID, _, _ = agents.MakeSessionID(devName, harness, rawID)
	}

	memCtx := ""
	if event == "SessionStart" {
		memCtx = fetchSessionMemoryContext(apiURL, memory.CanonicalRepo(cwd))
	}

	output := formatHookOutput(harness, event, sessionID, sessName, formatPeerRoster(hookResp.PeerRoster), formatPeerInbox(hookResp.Inbox), memCtx)
	b, _ := json.Marshal(output)
	_, _ = stdout.Write(append(b, '\n'))
	return 0, nil
}
