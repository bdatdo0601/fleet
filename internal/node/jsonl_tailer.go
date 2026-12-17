package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/transcript"
)

const initialTailLookbackBytes int64 = 64 * 1024

var urlExtractRE = regexp.MustCompile(`https://github\.com/[^\s)>\]]+`)

func (d *Daemon) runStreamTailLoop(ctx context.Context) {
	ticker := time.NewTicker(d.opts.StreamPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.PollTranscriptStreams(ctx)
		}
	}
}

type tailTarget struct {
	rawID          string
	harness        string
	backend        string
	cwd            string
	transcriptPath string
	tailPath       string
	tailOffset     int64
}

type completedTurnTarget struct {
	rawID        string
	pendingFinal string
}

// PollTranscriptStreams advances incremental JSONL tailers for active sessions and emits debounced progress updates.
func (d *Daemon) PollTranscriptStreams(ctx context.Context) {
	d.mu.Lock()
	var targets []tailTarget
	for rawID, ts := range d.sessions {
		if ts.state != "working" && ts.state != "waiting_process" {
			continue
		}
		if ts.harness == "claude" && ts.backend == agents.BackendStandalone {
			continue
		}
		pt := ts.ensureProgressLocked()
		targets = append(targets, tailTarget{
			rawID:          rawID,
			harness:        ts.harness,
			backend:        ts.backend,
			cwd:            ts.cwd,
			transcriptPath: ts.transcriptPath,
			tailPath:       pt.tailPath,
			tailOffset:     pt.tailOffset,
		})
	}
	d.mu.Unlock()

	now := time.Now()
	var completedTargets []completedTurnTarget
	for _, tgt := range targets {
		if ct, ok := d.pollOneTranscriptTarget(tgt, now); ok {
			completedTargets = append(completedTargets, ct)
		}
	}
	for _, ct := range completedTargets {
		d.reconcileTranscriptTurnComplete(ctx, ct.rawID, ct.pendingFinal)
	}
}

func (d *Daemon) pollOneTranscriptTarget(tgt tailTarget, now time.Time) (completedTurnTarget, bool) {
	path := tgt.tailPath
	if path == "" || path != tgt.transcriptPath {
		if resolved := transcript.ResolvePath(tgt.harness, tgt.transcriptPath, tgt.rawID, tgt.cwd); resolved != "" {
			path = resolved
		}
	}
	if path == "" {
		return completedTurnTarget{}, false
	}
	offset := tgt.tailOffset
	if path != tgt.tailPath {
		offset = 0
	}
	initialTail := offset == 0
	deltas, nextOffset, ok := readTranscriptDeltas(tgt.harness, path, offset)
	if !ok {
		return completedTurnTarget{}, false
	}

	d.mu.Lock()
	cur, exists := d.sessions[tgt.rawID]
	if !exists {
		d.mu.Unlock()
		return completedTurnTarget{}, false
	}
	metaChanged := false
	pt := cur.ensureProgressLocked()
	pt.tailPath = path
	pt.tailOffset = nextOffset
	if cur.transcriptPath == "" {
		cur.transcriptPath = path
		metaChanged = true
	}
	if applyTranscriptDeltasLocked(cur, pt, deltas, initialTail, now) {
		metaChanged = true
	}
	if pt.shouldFlush(now) {
		pt.markFlushed(now)
		snap := d.toSnapshot(cur)
		sum := "working"
		if snap.LiveProgress != nil {
			sum = agents.TruncateRunes(cmp.Or(snap.LiveProgress.Phase, snap.LiveProgress.RecentText, "working"), 180)
		}
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventProgressUpdate,
			Summary:   sum,
		})
	}
	var completed completedTurnTarget
	ready := false
	if cur.harness == "claude" && cur.state == "working" && !cur.pendingTurnCompleteAt.IsZero() && now.Sub(cur.pendingTurnCompleteAt) >= d.opts.TurnCompleteGrace {
		completed = completedTurnTarget{rawID: tgt.rawID, pendingFinal: cur.pendingFinalAssistant}
		ready = true
	}
	var persistSeq uint64
	var persistData []byte
	if metaChanged {
		persistSeq, persistData = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(persistSeq, persistData)
	return completed, ready
}

func applyTranscriptDeltasLocked(cur *trackedSession, pt *progressTracker, deltas []progressDelta, initialTail bool, now time.Time) bool {
	metaChanged := false
	for _, dl := range deltas {
		if dl.Title != "" && cur.title == "" {
			cur.title = dl.Title
			metaChanged = true
		}
		pt.applyDelta(dl, now)
		if dl.ResetTurn || len(dl.FilesTouched) > 0 || len(dl.CommandsRun) > 0 || (dl.RecentText != "" && dl.FinalAssistant == "") {
			cur.pendingTurnCompleteAt = time.Time{}
			cur.pendingFinalAssistant = ""
		}
		if dl.FinalAssistant != "" {
			cur.pendingFinalAssistant = dl.FinalAssistant
		}
		if dl.TurnCompleted && cur.harness == "claude" && cur.state == "working" {
			if !dl.Timestamp.IsZero() && !cur.turnStartedAt.IsZero() && dl.Timestamp.Before(cur.turnStartedAt.Add(-2*time.Second)) {
				continue
			}
			if dl.Timestamp.IsZero() && initialTail && cur.turnCount > 0 {
				continue
			}
			if cur.pendingTurnCompleteAt.IsZero() {
				cur.pendingTurnCompleteAt = now
			}
		}
	}
	return metaChanged
}

func (d *Daemon) reconcileTranscriptTurnComplete(ctx context.Context, rawID, pendingFinal string) {
	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok || cur.harness != "claude" || cur.state != "working" || cur.pendingTurnCompleteAt.IsZero() {
		d.mu.Unlock()
		return
	}
	pid := clonePIDPtr(cur.pid)
	cwd := cur.cwd
	tp := cur.transcriptPath
	turnNum := cur.turnCount + 1
	mySeq := cur.hookSeq
	pendingFinal = cmp.Or(pendingFinal, cur.pendingFinalAssistant)
	d.mu.Unlock()

	effState, pendingAction := d.resolveIdleOrWaitingProcess(ctx, "claude", rawID, HookEnvelope{
		Harness:    "claude",
		Event:      "transcript_turn_duration",
		RawID:      rawID,
		PID:        pid,
		State:      "idle",
		StopReason: "end_turn",
	})
	repo, branch, gitStatus, diffStat := CollectGitInfo(ctx, cwd)
	gitRemoteURL := CollectGitRemoteURL(ctx, cwd)
	digest := BuildTurnDigest(ctx, TurnDigestOpts{
		Harness:           "claude",
		RawID:             rawID,
		TranscriptPath:    tp,
		CWD:               cwd,
		StopReason:        "end_turn",
		HookLastAssistant: pendingFinal,
		GitBranch:         branch,
		GitDiffStat:       diffStat,
		TurnNum:           turnNum,
		FlushWait:         0,
	})
	freshArts := d.collectArtifacts("claude", rawID, cwd)

	d.mu.Lock()
	cur, ok = d.sessions[rawID]
	if !ok || cur.hookSeq != mySeq || cur.state != "working" || cur.pendingTurnCompleteAt.IsZero() {
		d.mu.Unlock()
		return
	}
	prevState := cur.state
	cur.state = effState
	cur.stopReason = "end_turn"
	cur.pendingAction = pendingAction
	cur.pendingTurnCompleteAt = time.Time{}
	cur.pendingFinalAssistant = ""
	if repo != "" {
		cur.repo = repo
	}
	if branch != "" {
		cur.branch = branch
	}
	if gitRemoteURL != "" {
		cur.gitRemoteURL = gitRemoteURL
	}
	cur.gitStatus = gitStatus
	cur.gitDiffStat = diffStat
	_, cur.artifacts = diffArtifacts(cur.artifacts, freshArts)
	if digest != nil {
		cur.lastDigest = digest
		cur.turnCount = digest.TurnNumber
	}
	cur.resetProgressLocked()
	snap := d.toSnapshot(cur)
	if effState == "idle" && digest != nil {
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventTurnDigest,
			Summary:   agents.TruncateRunes(cmp.Or(digest.FinalAssistant, "turn completed"), 200),
			Payload: map[string]any{
				"turn_number":    digest.TurnNumber,
				"stop_reason":    digest.StopReason,
				"files_modified": digest.FilesModified,
				"git_diff_stat":  digest.GitDiffStat,
			},
		})
	} else {
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Payload: map[string]any{
				"old_state":   prevState,
				"new_state":   effState,
				"stop_reason": "end_turn",
			},
		})
	}
	seq, persistData := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, persistData)
}

func readTranscriptDeltas(harness, path string, offset int64) ([]progressDelta, int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, false
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		return nil, offset, false
	}
	size := fi.Size()
	if size < offset {
		offset = 0
	}
	if size == offset {
		return nil, offset, true
	}
	skipPartialFirst := false
	if offset == 0 && size > initialTailLookbackBytes {
		offset = size - initialTailLookbackBytes
		skipPartialFirst = true
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, false
	}
	br := bufio.NewReader(f)
	if skipPartialFirst {
		partial, pErr := br.ReadBytes('\n')
		offset += int64(len(partial))
		if pErr != nil {
			return nil, offset, true
		}
	}

	var deltas []progressDelta
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			offset += int64(len(line))
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				if dl, ok := parseProgressLine(harness, trimmed); ok {
					deltas = append(deltas, dl)
				}
			}
		} else {
			// Incomplete line currently being flushed; wait until next poll.
			break
		}
		if readErr != nil {
			break
		}
	}
	return deltas, offset, true
}

func parseProgressLine(harness string, raw []byte) (progressDelta, bool) {
	switch harness {
	case "antigravity", "agy":
		return parseAgyProgressLine(raw)
	case "claude":
		return parseClaudeProgressLine(raw)
	case "codex":
		return parseCodexProgressLine(raw)
	default:
		return progressDelta{}, false
	}
}

func mapArgString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extractLinks(text string) []string {
	matches := urlExtractRE.FindAllString(text, 4)
	for i, m := range matches {
		matches[i] = strings.TrimRight(m, ".,;:\"'`)")
	}
	return matches
}

func parseStepsSlice(raw any) []agents.ProgressStep {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]agents.ProgressStep, 0, len(arr))
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		title := mapArgString(m, "title", "step", "content", "subject", "description")
		if title == "" {
			continue
		}
		status := strings.ToLower(cmp.Or(mapArgString(m, "status"), "pending"))
		out = append(out, agents.ProgressStep{
			Title:  agents.TruncateRunes(title, 100),
			Status: status,
		})
	}
	return out
}

var (
	fileEditTools = map[string]bool{
		"edit": true, "edit_file": true, "write": true, "write_file": true,
		"write_to_file": true, "multiedit": true, "notebookedit": true,
		"replace_file_content": true, "multi_replace_file_content": true,
	}
	shellTools = map[string]bool{
		"bash": true, "run_command": true, "local_shell_call": true, "exec_command": true, "shell": true,
	}
	planTools = map[string]bool{
		"update_steps": true, "todowrite": true, "update_plan": true,
	}
)

func classifyToolActivity(name string, args any, dl *progressDelta) {
	low := strings.ToLower(strings.TrimSpace(name))
	m, _ := args.(map[string]any)
	switch {
	case low == "update_focus":
		if focus := mapArgString(m, "focus"); focus != "" {
			dl.Phase = focus
			dl.ImmediatePush = true
		}
	case planTools[low]:
		for _, key := range []string{"steps", "todos", "plan"} {
			if steps := parseStepsSlice(m[key]); len(steps) > 0 {
				dl.Steps = steps
				dl.ImmediatePush = true
				return
			}
		}
	case fileEditTools[low]:
		if p := mapArgString(m, "file_path", "TargetFile", "AbsolutePath", "Path", "path", "notebook_path"); p != "" {
			dl.FilesTouched = append(dl.FilesTouched, p)
		}
	case low == "apply_patch":
		dl.FilesTouched = append(dl.FilesTouched, "patch")
	case shellTools[low]:
		if cmd := mapArgString(m, "command", "CommandLine", "cmd"); cmd != "" {
			dl.CommandsRun = append(dl.CommandsRun, cmd)
			dl.Links = append(dl.Links, extractLinks(cmd)...)
		}
	}
}

func parseAgyProgressLine(raw []byte) (progressDelta, bool) {
	var ev struct {
		Type      string `json:"type"`
		Content   string `json:"content"`
		ToolCalls []struct {
			Name string `json:"name"`
			Tool string `json:"tool"`
			Args any    `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return progressDelta{}, false
	}
	if ev.Type == "USER_INPUT" {
		return progressDelta{ResetTurn: true}, true
	}
	if ev.Type != "PLANNER_RESPONSE" && ev.Type != "EXECUTOR_RESPONSE" && ev.Type != "MODEL_RESPONSE" && len(ev.ToolCalls) == 0 {
		return progressDelta{}, false
	}
	var dl progressDelta
	if txt := strings.TrimSpace(ev.Content); txt != "" {
		dl.RecentText = txt
		dl.Links = append(dl.Links, extractLinks(txt)...)
	}
	for _, tc := range ev.ToolCalls {
		classifyToolActivity(cmp.Or(tc.Name, tc.Tool), tc.Args, &dl)
	}
	has := dl.Phase != "" || len(dl.Steps) > 0 || dl.RecentText != "" || len(dl.FilesTouched) > 0 || len(dl.CommandsRun) > 0 || len(dl.Links) > 0
	return dl, has
}

func parseClaudeTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts
	}
	return time.Time{}
}

func isSyntheticClaudeUserText(text string) bool {
	trimmed := strings.TrimSpace(text)
	for _, prefix := range []string{"<task-notification>", "<local-command-caveat>", "<command-name>", "<system-reminder>"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func parseClaudeProgressLine(raw []byte) (progressDelta, bool) {
	var ev struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		Timestamp string `json:"timestamp"`
		IsMeta    bool   `json:"isMeta"`
		AITitle   string `json:"aiTitle"`
		Title     string `json:"title"`
		PRUrl     string `json:"prUrl"`
		URL       string `json:"url"`
		Summary   string `json:"summary"`
		Content   string `json:"content"`
		Message   *struct {
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return progressDelta{}, false
	}
	switch ev.Type {
	case "ai-title":
		if t := strings.TrimSpace(cmp.Or(ev.AITitle, ev.Title)); t != "" {
			return progressDelta{Title: t}, true
		}
		return progressDelta{}, false
	case "pr-link":
		if u := strings.TrimSpace(cmp.Or(ev.PRUrl, ev.URL)); u != "" {
			return progressDelta{Links: []string{u}, ImmediatePush: true}, true
		}
		return progressDelta{}, false
	case "system":
		switch ev.Subtype {
		case "away_summary":
			if p := strings.TrimSpace(cmp.Or(ev.Summary, ev.Content)); p != "" {
				return progressDelta{Phase: p, ImmediatePush: true}, true
			}
		case "turn_duration":
			return progressDelta{
				TurnCompleted:  true,
				TurnStopReason: "end_turn",
				Timestamp:      parseClaudeTimestamp(ev.Timestamp),
			}, true
		}
		return progressDelta{}, false
	case "user":
		if ev.IsMeta || ev.Message == nil {
			return progressDelta{}, false
		}
		return parseClaudeUserProgress(ev.Message.Content)
	case "assistant":
		if ev.Message == nil {
			return progressDelta{}, false
		}
		return parseClaudeAssistantProgress(ev.Message.Content, ev.Message.StopReason)
	default:
		return progressDelta{}, false
	}
}

func parseClaudeUserProgress(rawContent json.RawMessage) (progressDelta, bool) {
	trimmed := bytes.TrimSpace(rawContent)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil && isSyntheticClaudeUserText(s) {
			return progressDelta{}, false
		}
		return progressDelta{ResetTurn: true}, true
	}
	var blocks []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		IsError bool   `json:"is_error"`
		Content any    `json:"content"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return progressDelta{}, false
	}
	var dl progressDelta
	hasText := false
	hasOKToolResult := false
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" && !isSyntheticClaudeUserText(b.Text) {
			hasText = true
		}
		if b.Type == "tool_result" {
			if b.IsError {
				dl.LastError = strings.TrimSpace(fmt.Sprint(b.Content))
				dl.ImmediatePush = true
			} else {
				hasOKToolResult = true
			}
		}
	}
	if dl.LastError != "" {
		return dl, true
	}
	if hasText {
		return progressDelta{ResetTurn: true}, true
	}
	if hasOKToolResult {
		return progressDelta{ClearError: true}, true
	}
	return progressDelta{}, false
}

func parseClaudeAssistantProgress(rawContent json.RawMessage, stopReason string) (progressDelta, bool) {
	trimmed := bytes.TrimSpace(rawContent)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil && strings.TrimSpace(s) != "" {
			txt := strings.TrimSpace(s)
			dl := progressDelta{RecentText: txt, Links: extractLinks(txt), ClearError: true}
			if stopReason == "end_turn" {
				dl.FinalAssistant = txt
			}
			return dl, true
		}
		return progressDelta{}, false
	}
	var blocks []struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Name  string `json:"name"`
		Input any    `json:"input"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return progressDelta{}, false
	}
	var dl progressDelta
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if txt := strings.TrimSpace(b.Text); txt != "" {
				dl.RecentText = txt
				dl.Links = append(dl.Links, extractLinks(txt)...)
				dl.ClearError = true
			}
		case "tool_use":
			classifyToolActivity(b.Name, b.Input, &dl)
			dl.ClearError = true
		}
	}
	if stopReason == "end_turn" && dl.RecentText != "" {
		dl.FinalAssistant = dl.RecentText
	}
	return dl, progressDeltaHasContent(dl) || dl.ClearError
}

func progressDeltaHasContent(dl progressDelta) bool {
	return dl.Phase != "" || len(dl.Steps) > 0 || dl.RecentText != "" ||
		len(dl.FilesTouched) > 0 || len(dl.CommandsRun) > 0 || len(dl.Links) > 0
}

func parseCodexProgressLine(raw []byte) (progressDelta, bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload *struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			Name      string          `json:"name"`
			Arguments any             `json:"arguments"`
			Input     any             `json:"input"`
			Reason    string          `json:"reason"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Payload == nil {
		return progressDelta{}, false
	}
	p := ev.Payload
	if ev.Type == "event_msg" {
		switch p.Type {
		case "task_started":
			return progressDelta{ResetTurn: true}, true
		case "turn_aborted":
			return progressDelta{LastError: cmp.Or(strings.TrimSpace(p.Reason), "turn aborted"), ImmediatePush: true}, true
		default:
			return progressDelta{}, false
		}
	}
	if ev.Type != "response_item" {
		return progressDelta{}, false
	}
	var dl progressDelta
	switch p.Type {
	case "message":
		if p.Role == "assistant" {
			dl = parseCodexAssistantMessage(p.Content)
		}
	case "function_call", "custom_tool_call", "local_shell_call":
		dl = parseCodexToolCall(cmp.Or(p.Name, p.Type), p.Arguments, p.Input)
	}
	return dl, progressDeltaHasContent(dl)
}

func parseCodexAssistantMessage(rawContent json.RawMessage) progressDelta {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(rawContent, &blocks) != nil {
		return progressDelta{}
	}
	var parts []string
	for _, b := range blocks {
		if (b.Type == "text" || b.Type == "output_text") && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	if len(parts) == 0 {
		return progressDelta{}
	}
	txt := strings.Join(parts, "\n")
	return progressDelta{RecentText: txt, Links: extractLinks(txt)}
}

func parseCodexToolCall(name string, rawArgs, rawInput any) progressDelta {
	args := rawArgs
	if args == nil {
		args = rawInput
	}
	if s, ok := args.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "{") {
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) == nil {
			args = parsed
		}
	}
	var dl progressDelta
	classifyToolActivity(name, args, &dl)
	return dl
}
