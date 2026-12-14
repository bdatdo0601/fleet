package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxCodeToolCalls         = 50
	maxBridgeRequestBytes    = 2 * 1024 * 1024
	defaultCodeExecTimeout   = 60
	codeBridgeShutdownPeriod = 2 * time.Second
)

type pausableTimer struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	remaining time.Duration
	startedAt time.Time
	paused    int
	closed    bool
	gen       uint64
	timer     *time.Timer
}

func newPausableTimer(parent context.Context, d time.Duration) (context.Context, *pausableTimer) {
	ctx, cancel := context.WithCancel(parent)
	pt := &pausableTimer{
		cancel:    cancel,
		remaining: max(d, time.Millisecond),
		startedAt: time.Now(),
	}
	gen := pt.gen
	pt.timer = time.AfterFunc(pt.remaining, func() {
		pt.onFire(gen)
	})
	return ctx, pt
}

func (pt *pausableTimer) onFire(gen uint64) {
	pt.mu.Lock()
	shouldCancel := !pt.closed && pt.paused == 0 && pt.gen == gen
	pt.mu.Unlock()
	if shouldCancel {
		pt.cancel()
	}
}

func (pt *pausableTimer) Pause() {
	pt.mu.Lock()
	defer pt.mu.Unlock()
	if pt.closed {
		return
	}
	if pt.paused == 0 {
		pt.gen++
		if pt.timer != nil {
			pt.timer.Stop()
		}
		elapsed := time.Since(pt.startedAt)
		if elapsed >= pt.remaining {
			pt.remaining = time.Millisecond
		} else {
			pt.remaining -= elapsed
		}
	}
	pt.paused++
}

func (pt *pausableTimer) Resume() {
	pt.mu.Lock()
	if pt.closed || pt.paused == 0 {
		pt.mu.Unlock()
		return
	}
	pt.paused--
	if pt.paused > 0 {
		pt.mu.Unlock()
		return
	}
	if pt.remaining <= 0 {
		pt.mu.Unlock()
		pt.cancel()
		return
	}
	pt.gen++
	gen := pt.gen
	pt.startedAt = time.Now()
	pt.timer = time.AfterFunc(pt.remaining, func() {
		pt.onFire(gen)
	})
	pt.mu.Unlock()
}

func (pt *pausableTimer) Close() {
	pt.mu.Lock()
	if pt.closed {
		pt.mu.Unlock()
		return
	}
	pt.closed = true
	pt.gen++
	if pt.timer != nil {
		pt.timer.Stop()
	}
	pt.mu.Unlock()
	pt.cancel()
}

type codeBridgeErr struct {
	status     int
	code       string
	message    string
	approvalID string
	note       string
}

type codeToolBridge struct {
	eng             *Engine
	tctx            *toolExecContext
	timer           *pausableTimer
	token           string
	listener        net.Listener
	srv             *http.Server
	sem             chan struct{}
	callCount       atomic.Int32
	callSeq         atomic.Int64
	trustedOverride atomic.Bool
	closedCh        chan struct{}
	closeOnce       sync.Once
	callWG          sync.WaitGroup

	mu        sync.Mutex
	toolsUsed []string
	widgets   []WidgetPayload
	media     []ContentPart

	cacheOnce sync.Once
	cacheMap  map[string]codeCallResultPayload
}

func startCodeToolBridge(ctx context.Context, eng *Engine, gatewayIP string, timer *pausableTimer, tctx *toolExecContext) (*codeToolBridge, error) {
	var rawTok [16]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(gatewayIP, "0"))
	if err != nil {
		return nil, err
	}
	b := &codeToolBridge{
		eng:      eng,
		tctx:     tctx,
		timer:    timer,
		token:    hex.EncodeToString(rawTok[:]),
		listener: ln,
		sem:      make(chan struct{}, maxParallelToolCalls),
		closedCh: make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/search", b.handleSearch)
	mux.HandleFunc("POST /v1/info", b.handleInfo)
	mux.HandleFunc("POST /v1/call", b.handleCall)
	b.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
	}
	go func() {
		_ = b.srv.Serve(ln)
	}()
	return b, nil
}

func (b *codeToolBridge) Close() {
	if b == nil {
		return
	}
	b.closeOnce.Do(func() { close(b.closedCh) })
	_ = b.srv.Close()
	done := make(chan struct{})
	go func() {
		b.callWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(codeBridgeShutdownPeriod):
	}
}

func (b *codeToolBridge) Snapshot() (toolsUsed []string, calls int, widgets []WidgetPayload, media []ContentPart) {
	b.mu.Lock()
	defer b.mu.Unlock()
	toolsUsed = append([]string(nil), b.toolsUsed...)
	widgets = append([]WidgetPayload(nil), b.widgets...)
	media = append([]ContentPart(nil), b.media...)
	calls = int(b.callCount.Load())
	return toolsUsed, calls, widgets, media
}

func (b *codeToolBridge) authorized(r *http.Request) bool {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	tok, ok := strings.CutPrefix(hdr, "Bearer ")
	if !ok {
		return false
	}
	got := strings.TrimSpace(tok)
	return len(got) == len(b.token) && subtle.ConstantTimeCompare([]byte(got), []byte(b.token)) == 1
}

func writeBridgeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeBridgeError(w http.ResponseWriter, status int, code, msg, approvalID, note string) {
	body := map[string]any{
		"ok":    false,
		"code":  cmp.Or(code, "error"),
		"error": msg,
	}
	if approvalID != "" {
		body["approval_id"] = approvalID
	}
	if note != "" {
		body["note"] = note
	}
	writeBridgeJSON(w, status, body)
}

func decodeBridgeBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	defer func() { _ = r.Body.Close() }()
	var req map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBridgeRequestBytes)).Decode(&req); err != nil {
		writeBridgeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body: "+err.Error(), "", "")
		return nil, false
	}
	if req == nil {
		req = map[string]any{}
	}
	return req, true
}

func (b *codeToolBridge) handleJSONAction(
	w http.ResponseWriter,
	r *http.Request,
	errCode string,
	fn func(context.Context, map[string]any) (any, error),
) {
	if !b.authorized(r) {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "invalid bridge token", "", "")
		return
	}
	req, ok := decodeBridgeBody(w, r)
	if !ok {
		return
	}
	res, err := fn(r.Context(), req)
	if err != nil {
		writeBridgeError(w, http.StatusBadRequest, errCode, err.Error(), "", "")
		return
	}
	writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (b *codeToolBridge) handleSearch(w http.ResponseWriter, r *http.Request) {
	b.handleJSONAction(w, r, "search_error", func(ctx context.Context, req map[string]any) (any, error) {
		return b.eng.execToolsSearch(ctx, req, b.tctx)
	})
}

func (b *codeToolBridge) handleInfo(w http.ResponseWriter, r *http.Request) {
	b.handleJSONAction(w, r, "info_error", func(ctx context.Context, req map[string]any) (any, error) {
		return b.eng.execToolsInfo(ctx, req, b.tctx)
	})
}

func (b *codeToolBridge) handleCall(w http.ResponseWriter, r *http.Request) {
	if !b.authorized(r) {
		writeBridgeError(w, http.StatusUnauthorized, "unauthorized", "invalid bridge token", "", "")
		return
	}
	req, ok := decodeBridgeBody(w, r)
	if !ok {
		return
	}
	toolRef := strArg(req, "tool")
	if toolRef == "" {
		writeBridgeError(w, http.StatusBadRequest, "bad_request", "tool name is required", "", "")
		return
	}
	argsMap, _ := req["args"].(map[string]any)
	if argsMap == nil {
		argsMap = map[string]any{}
	}
	val, bErr := b.invokeTool(r.Context(), toolRef, argsMap)
	if bErr != nil {
		writeBridgeError(w, cmp.Or(bErr.status, http.StatusBadRequest), bErr.code, bErr.message, bErr.approvalID, bErr.note)
		return
	}
	writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": val})
}

func (b *codeToolBridge) resolveBridgeToolName(ctx context.Context, toolRef string) (string, *codeBridgeErr) {
	clean := strings.TrimPrefix(strings.TrimSpace(toolRef), "tools.")
	if isExcludedFromCodeCatalog(clean) {
		return "", &codeBridgeErr{status: http.StatusBadRequest, code: "forbidden_tool", message: fmt.Sprintf("tool %q cannot be called recursively from inside code_exec", clean)}
	}
	if isDirectOnlyCodeTool(clean) {
		return "", &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q stops or rebuilds the sandbox container and must be called directly outside code_exec", clean)}
	}
	disableHost := toolCtxDisablesHostTools(b.tctx)
	if disableHost && (strings.HasPrefix(clean, "host_") || strings.HasPrefix(clean, "host.")) {
		return "", &codeBridgeErr{status: http.StatusForbidden, code: "forbidden_tool", message: "host tools are not available in background turns"}
	}
	catalog := b.eng.buildCodeCatalogForTurn(ctx, b.tctx.ChannelID, b.tctx.TopicID, b.tctx.SandboxMode, disableHost)
	if ent, ok := resolveCatalogEntry(catalog, clean); ok {
		if ent.DirectOnly {
			return "", &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q must be called directly outside code_exec", ent.Name)}
		}
		return ent.Name, nil
	}
	if after, ok := strings.CutPrefix(clean, "sandbox."); ok {
		candidate := "sandbox_" + after
		if isExcludedFromCodeCatalog(candidate) || isDirectOnlyCodeTool(candidate) {
			return "", &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q cannot be called inside code_exec", candidate)}
		}
	}
	return clean, nil
}

func (b *codeToolBridge) invokeTool(reqCtx context.Context, toolRef string, argsMap map[string]any) (any, *codeBridgeErr) {
	b.callWG.Add(1)
	defer b.callWG.Done()
	canonicalName, rErr := b.resolveBridgeToolName(reqCtx, toolRef)
	if rErr != nil {
		return nil, rErr
	}
	if n := b.callCount.Add(1); n > maxCodeToolCalls {
		b.callCount.Add(-1)
		return nil, &codeBridgeErr{
			status:  http.StatusTooManyRequests,
			code:    "call_limit_exceeded",
			message: fmt.Sprintf("code_exec exceeded max %d bridged tool calls", maxCodeToolCalls),
		}
	}
	select {
	case b.sem <- struct{}{}:
	case <-reqCtx.Done():
		return nil, &codeBridgeErr{status: http.StatusRequestTimeout, code: "cancelled", message: reqCtx.Err().Error()}
	case <-b.closedCh:
		return nil, &codeBridgeErr{status: http.StatusRequestTimeout, code: "cancelled", message: "bridge closed"}
	}
	defer func() { <-b.sem }()

	argsBytes, err := json.Marshal(argsMap)
	if err != nil {
		return nil, &codeBridgeErr{status: http.StatusBadRequest, code: "bad_args", message: err.Error()}
	}
	argsJSON := string(argsBytes)
	callID := randomHexID("cc")

	seq, stepKey, cachedVal, cachedErr, hit := b.prepareDurableBridgedCall(canonicalName, argsJSON)
	if hit {
		return cachedVal, cachedErr
	}

	execCtx, execCancel := context.WithCancel(reqCtx)
	defer execCancel()
	go func() {
		select {
		case <-b.closedCh:
			execCancel()
		case <-execCtx.Done():
		}
	}()

	b.recordToolStart(callID, canonicalName, argsJSON)
	started := time.Now()

	var localWidgets []WidgetPayload
	var localMedia []ContentPart
	localCtx := *b.tctx
	b.applyTrustedOverride(&localCtx)
	localCtx.ApprovedReplay = false
	localCtx.ApprovalID = ""
	localCtx.ApprovalTicket = ""
	localCtx.ApprovalArgsJSON = ""
	localCtx.Widgets = &localWidgets
	localCtx.PendingMedia = &localMedia
	if b.timer != nil {
		localCtx.CodeTimers = append(slices.Clone(b.tctx.CodeTimers), b.timer)
	}

	outStr, execErr := b.eng.executeTool(execCtx, ToolCall{
		ID:       callID,
		Type:     "function",
		Function: ToolCallFunction{Name: canonicalName, Arguments: argsJSON},
	}, &localCtx)

	var bErr *codeBridgeErr
	if aprErr, ok := errors.AsType[*approvalRequiredError](execErr); ok {
		outStr, bErr = b.waitForLiveApproval(execCtx, aprErr, &localCtx, stepKey)
	} else if execErr != nil {
		bErr = &codeBridgeErr{status: http.StatusBadRequest, code: "tool_error", message: execErr.Error()}
	}

	durMs := time.Since(started).Milliseconds()
	step := b.recordToolDone(callID, canonicalName, argsJSON, outStr, durMs, bErr)
	return b.finishBridgedCall(reqCtx, seq, stepKey, canonicalName, argsJSON, outStr, step, localWidgets, localMedia, bErr)
}

func (b *codeToolBridge) prepareDurableBridgedCall(canonicalName, argsJSON string) (int, string, any, *codeBridgeErr, bool) {
	if b.tctx == nil || b.tctx.RunID == "" || b.eng == nil || b.eng.store == nil {
		return 0, "", nil, nil, false
	}
	seq := int(b.callSeq.Add(1))
	stepKey := fmt.Sprintf("%s:%d", cmp.Or(b.tctx.ParentCallID, "code"), seq)
	if cached, ok := b.lookupCachedCodeCall(b.tctx.RunID, b.tctx.RunRound, stepKey, canonicalName, argsJSON); ok {
		b.tctx.appendStep(cached.Step)
		b.mu.Lock()
		b.toolsUsed = appendUniqueStringSliceItem(b.toolsUsed, canonicalName)
		if len(cached.Widgets) > 0 {
			b.widgets = append(b.widgets, cached.Widgets...)
		}
		b.mu.Unlock()
		if cached.ErrMessage != "" {
			return seq, stepKey, nil, &codeBridgeErr{
				status:     cmp.Or(cached.ErrStatus, http.StatusBadRequest),
				code:       cmp.Or(cached.ErrCode, "tool_error"),
				message:    cached.ErrMessage,
				approvalID: cached.ApprovalID,
				note:       cached.Note,
			}, true
		}
		return seq, stepKey, decodeCodeToolOutputValue(cached.Shaped), nil, true
	}
	scrubbedArgs := scrubToolArgsJSONForStorage(canonicalName, argsJSON)
	if intentBytes, mErr := json.Marshal(codeCallIntentPayload{ToolName: canonicalName, Arguments: scrubbedArgs}); mErr == nil {
		b.eng.warnErr("record code call intent failed", b.eng.store.RecordRunStep(RunStep{
			RunID:          b.tctx.RunID,
			Round:          b.tctx.RunRound,
			Seq:            seq,
			Kind:           RunStepCodeCallIntent,
			CallID:         stepKey,
			ToolName:       canonicalName,
			ReplayPolicy:   toolReplayPolicy(canonicalName, argsJSON),
			PayloadJSON:    string(intentBytes),
			IdempotencyKey: fmt.Sprintf("%s:%d:%s", b.tctx.RunID, b.tctx.RunRound, stepKey),
		}), "run_id", b.tctx.RunID, "call_id", stepKey)
	}
	return seq, stepKey, nil, nil, false
}

func (b *codeToolBridge) finishBridgedCall(
	reqCtx context.Context,
	seq int,
	stepKey, canonicalName, argsJSON, outStr string,
	step ToolStep,
	localWidgets []WidgetPayload,
	localMedia []ContentPart,
	bErr *codeBridgeErr,
) (any, *codeBridgeErr) {
	b.mu.Lock()
	b.toolsUsed = appendUniqueStringSliceItem(b.toolsUsed, canonicalName)
	if len(localWidgets) > 0 {
		b.widgets = append(b.widgets, localWidgets...)
	}
	if len(localMedia) > 0 {
		appendVisionMediaParts(&b.media, localMedia)
	}
	shouldPersist := stepKey != "" && reqCtx.Err() == nil && !b.eng.isStopping()
	if bErr != nil {
		b.mu.Unlock()
		if shouldPersist {
			b.persistCodeCallResult(seq, stepKey, canonicalName, argsJSON, "", step, localWidgets, bErr)
		}
		return nil, bErr
	}
	var unwrappedMedia []ContentPart
	shaped := b.eng.unwrapToolOutputForCode(b.tctx.ChannelID, b.tctx.TopicID, canonicalName, outStr, &unwrappedMedia)
	if len(unwrappedMedia) > 0 {
		appendVisionMediaParts(&b.media, unwrappedMedia)
	}
	b.mu.Unlock()
	if shouldPersist {
		b.persistCodeCallResult(seq, stepKey, canonicalName, argsJSON, shaped, step, localWidgets, nil)
	}
	return decodeCodeToolOutputValue(shaped), nil
}

func (b *codeToolBridge) lookupCachedCodeCall(runID string, round int, stepKey, toolName, argsJSON string) (codeCallResultPayload, bool) {
	b.cacheOnce.Do(func() {
		if m, err := b.eng.store.GetCodeCallResultsForRound(runID, round); err == nil {
			b.cacheMap = m
		}
	})
	res, ok := b.cacheMap[stepKey]
	if !ok {
		return codeCallResultPayload{}, false
	}
	wantArgs := scrubToolArgsJSONForStorage(toolName, argsJSON)
	if res.ToolName == toolName && (res.Arguments == wantArgs || res.Arguments == argsJSON) {
		return res, true
	}
	return codeCallResultPayload{}, false
}

func (b *codeToolBridge) persistCodeCallResult(seq int, stepKey, toolName, argsJSON, shaped string, step ToolStep, widgets []WidgetPayload, bErr *codeBridgeErr) {
	if b.tctx == nil || b.tctx.RunID == "" || b.eng == nil || b.eng.store == nil {
		return
	}
	payload := codeCallResultPayload{
		ToolName:  toolName,
		Arguments: scrubToolArgsJSONForStorage(toolName, argsJSON),
		Shaped:    shaped,
		Step:      step,
		Widgets:   widgets,
	}
	if bErr != nil {
		payload.ErrCode = bErr.code
		payload.ErrMessage = bErr.message
		payload.ErrStatus = bErr.status
		payload.ApprovalID = bErr.approvalID
		payload.Note = bErr.note
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	b.eng.warnErr("record code call result failed", b.eng.store.RecordRunStep(RunStep{
		RunID:          b.tctx.RunID,
		Round:          b.tctx.RunRound,
		Seq:            seq,
		Kind:           RunStepCodeCallResult,
		CallID:         stepKey,
		ToolName:       toolName,
		ReplayPolicy:   toolReplayPolicy(toolName, argsJSON),
		PayloadJSON:    string(raw),
		IdempotencyKey: fmt.Sprintf("%s:%d:%s", b.tctx.RunID, b.tctx.RunRound, stepKey),
	}), "run_id", b.tctx.RunID, "call_id", stepKey)
}

func decodeCodeToolOutputValue(shaped string) any {
	trimmed := strings.TrimSpace(shaped)
	if trimmed != "" {
		var decoded any
		if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
			return decoded
		}
	}
	return shaped
}

func (b *codeToolBridge) recordToolStart(callID, toolName, argsJSON string) {
	if b.tctx == nil {
		return
	}
	activeKey := runKey(b.tctx.ChannelID, b.tctx.TopicID)
	summary := summarizeToolCallArgs(toolName, argsJSON)
	argsPreview := formatToolArgsPreviewForTool(toolName, argsJSON)
	startedISO := formatTimerUTC(time.Now())
	var toolCount, innerCount int
	b.eng.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Phase = "tool"
		r.ToolName = toolName
		r.InnerToolCalls++
		toolCount = r.ToolCalls
		innerCount = r.InnerToolCalls
		r.ActiveTools = append(r.ActiveTools, ActiveToolCall{
			CallID:      callID,
			Name:        toolName,
			Summary:     summary,
			ArgsPreview: argsPreview,
			StartedAt:   startedISO,
			Inner:       true,
		})
	})
	runID := b.eng.activeRunID(activeKey, 0)
	b.eng.publishEvent(StreamEvent{
		Type:      "run.tool",
		RunID:     runID,
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data: map[string]any{
			"state":            "start",
			"call_id":          callID,
			"name":             toolName,
			"summary":          summary,
			"args_preview":     argsPreview,
			"model":            b.tctx.Model,
			"round":            b.tctx.Round,
			"max_rounds":       maxToolRounds,
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
			"inner":            true,
			"started_at":       startedISO,
		},
	})
}

func (b *codeToolBridge) recordToolDone(callID, toolName, argsJSON, outStr string, durMs int64, bErr *codeBridgeErr) ToolStep {
	if b.tctx == nil {
		return ToolStep{}
	}
	activeKey := runKey(b.tctx.ChannelID, b.tctx.TopicID)
	summary := summarizeToolCallArgs(toolName, argsJSON)
	argsPreview := formatToolArgsPreviewForTool(toolName, argsJSON)
	status := "ok"
	errPreview := ""
	if bErr != nil {
		switch bErr.code {
		case "approval_denied", "approval_timeout":
			status = "denied"
		default:
			status = "error"
		}
		errPreview = truncateText(strings.Join(strings.Fields(bErr.message), " "), 120)
	}
	outputPreview := formatToolOutputPreview(outStr)
	step := ToolStep{
		CallID:        callID,
		Name:          toolName,
		Summary:       summary,
		ArgsPreview:   argsPreview,
		OutputPreview: outputPreview,
		Status:        status,
		DurationMs:    durMs,
		Error:         errPreview,
		Round:         b.tctx.Round,
		Inner:         true,
	}
	b.tctx.appendStep(step)

	toolCount, innerCount := b.eng.completeActiveToolRun(activeKey, callID, step)
	runID := b.eng.activeRunID(activeKey, 0)
	b.eng.publishEvent(StreamEvent{
		Type:      "run.tool",
		RunID:     runID,
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data: map[string]any{
			"state":            "done",
			"call_id":          callID,
			"name":             toolName,
			"summary":          summary,
			"args_preview":     argsPreview,
			"output_preview":   outputPreview,
			"status":           status,
			"duration_ms":      durMs,
			"error":            errPreview,
			"round":            b.tctx.Round,
			"max_rounds":       maxToolRounds,
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
			"inner":            true,
		},
	})
	return step
}

func (b *codeToolBridge) codeApprovalTimeout() time.Duration {
	if b.eng != nil && b.eng.codeApprovalTimeoutOverride > 0 {
		return b.eng.codeApprovalTimeoutOverride
	}
	sec := normalizeSandboxConfig(b.tctx.Config.Sandbox).CodeApprovalTimeoutSec
	return time.Duration(sec) * time.Second
}

func (b *codeToolBridge) emitApprovalPrompt(ctx context.Context, apr Approval, _ time.Duration) {
	activeKey := runKey(b.tctx.ChannelID, b.tctx.TopicID)
	b.eng.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Phase = "approval"
		r.ToolName = apr.ToolName
		r.ApprovalID = apr.ID
	})
	b.eng.publishEvent(StreamEvent{Type: "approval", ChannelID: b.tctx.ChannelID, TopicID: b.tctx.TopicID, Data: apr})
	b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: b.tctx.ChannelID, TopicID: b.tctx.TopicID})
	snap, ok := b.eng.activeRunSnapshot(activeKey)
	if !ok {
		snap = ActiveRun{
			RunID:      activeKey,
			ChannelID:  b.tctx.ChannelID,
			TopicID:    b.tctx.TopicID,
			Phase:      "approval",
			ToolName:   apr.ToolName,
			ApprovalID: apr.ID,
		}
	}
	b.eng.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(snap.RunID, activeKey),
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data:      snap,
	})
	chPtr, err := b.eng.store.GetChannel(b.tctx.ChannelID)
	var ch Channel
	if err != nil || chPtr == nil {
		ch = Channel{ID: b.tctx.ChannelID}
	} else {
		ch = *chPtr
	}
	b.eng.dispatchApprovalNotification(ctx, ch, apr, b.tctx.TriggerSource, true)
}

func (b *codeToolBridge) restoreActiveRunAfterApproval() {
	activeKey := runKey(b.tctx.ChannelID, b.tctx.TopicID)
	b.eng.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.ApprovalID = ""
		if len(r.ActiveTools) > 0 {
			r.Phase = "tool"
			r.ToolName = r.ActiveTools[0].Name
		} else {
			r.Phase = "thinking"
			r.ToolName = ""
		}
	})
	snap, ok := b.eng.activeRunSnapshot(activeKey)
	if !ok {
		snap = ActiveRun{
			RunID:     activeKey,
			ChannelID: b.tctx.ChannelID,
			TopicID:   b.tctx.TopicID,
			Phase:     "thinking",
		}
	}
	b.eng.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(snap.RunID, activeKey),
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data:      snap,
	})
}

func (b *codeToolBridge) waitForLiveApproval(ctx context.Context, aprErr *approvalRequiredError, localCtx *toolExecContext, stepKey string) (string, *codeBridgeErr) {
	var pausedTimers []*pausableTimer
	if b.timer != nil {
		b.timer.Pause()
		pausedTimers = append(pausedTimers, b.timer)
	}
	if b.tctx != nil {
		for _, pt := range b.tctx.CodeTimers {
			if pt != nil && pt != b.timer {
				pt.Pause()
				pausedTimers = append(pausedTimers, pt)
			}
		}
	}
	if len(pausedTimers) > 0 {
		defer func() {
			for _, pt := range pausedTimers {
				pt.Resume()
			}
		}()
	}
	curApr := aprErr
	for range maxMCPElicitationAutoRound {
		liveCfg := b.eng.Config()
		if b.eng.canAutoApprovePendingChallengeInScope(liveCfg, curApr, localCtx.BypassHITL, cmp.Or(localCtx.TriggerSource, localCtx.Source), localCtx.ChannelID, localCtx.TopicID, localCtx.UntrustedEvent, localCtx.UntrustedEventSet) {
			autoCtx := *localCtx
			autoCtx.Config = liveCfg
			autoChoice := ""
			if curApr.ToolName == MCPElicitationApprovalTool {
				var ch MCPElicitationChallenge
				if json.Unmarshal([]byte(curApr.ArgsJSON), &ch) == nil {
					autoChoice = PickAutoAllowElicitationChoice(ch.Options)
				}
			}
			resStr, nextApr, execErr := b.executeApprovedChallenge(ctx, Approval{
				ToolName:   curApr.ToolName,
				ServerName: curApr.ServerName,
				ArgsJSON:   cmp.Or(curApr.rawArgsJSON, curApr.ArgsJSON),
			}, codeApprovalDecision{
				Approved: true,
				Choice:   autoChoice,
				Note:     "auto-approved",
			}, &autoCtx)
			if nextApr != nil {
				curApr = nextApr
				continue
			}
			if execErr != nil {
				return "", execErr
			}
			return resStr, nil
		}
		apr, err := b.eng.store.CreateApproval(Approval{
			ChannelID:       b.tctx.ChannelID,
			TopicID:         b.tctx.TopicID,
			RunID:           b.tctx.RunID,
			RunRound:        b.tctx.RunRound,
			CallID:          stepKey,
			ToolName:        curApr.ToolName,
			ServerName:      curApr.ServerName,
			ArgsJSON:        curApr.ArgsJSON,
			Summary:         curApr.Summary,
			RiskLevel:       curApr.RiskLevel,
			UntrustedTurn:   isUntrustedEventTurn(localCtx),
			UntrustedEvents: approvalUntrustedEventsForCtx(localCtx),
		})
		if err != nil {
			return "", &codeBridgeErr{status: http.StatusInternalServerError, code: "approval_error", message: err.Error()}
		}
		if curApr.rawArgsJSON != "" {
			b.eng.rememberPendingOPArgs(apr.ID, curApr.rawArgsJSON)
		}
		dec, wErr := b.awaitSingleApproval(ctx, apr)
		if wErr != nil {
			return "", wErr
		}
		b.recordTrustedApprovalDecision(dec, localCtx)
		resStr, nextApr, execErr := b.executeApprovedChallenge(ctx, apr, dec, localCtx)
		if nextApr != nil {
			curApr = nextApr
			continue
		}
		if execErr != nil {
			return "", execErr
		}
		return resStr, nil
	}
	return "", &codeBridgeErr{status: http.StatusBadGateway, code: "approval_error", message: "too many chained confirmations"}
}

func (b *codeToolBridge) awaitSingleApproval(ctx context.Context, apr Approval) (codeApprovalDecision, *codeBridgeErr) {
	wCh := b.eng.registerCodeApprovalWaiter(apr.ID)
	defer b.eng.unregisterCodeApprovalWaiter(apr.ID)

	timeout := b.codeApprovalTimeout()
	b.emitApprovalPrompt(ctx, apr, timeout)
	defer b.restoreActiveRunAfterApproval()

	aprTimer := time.NewTimer(timeout)
	defer aprTimer.Stop()

	select {
	case dec := <-wCh:
		return dec, nil
	case <-aprTimer.C:
		if updated, err := b.eng.store.DecideApproval(apr.ID, false, "timed out waiting for approval"); err == nil {
			b.eng.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: updated.ChannelID, TopicID: updated.TopicID, Data: updated})
			b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.TopicID})
			b.eng.PublishAttentionUpdated("approval", "", "")
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusForbidden,
				code:       "approval_timeout",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s for %s timed out after %ds", apr.ID, apr.ToolName, int(timeout.Seconds())),
			}
		}
		select {
		case dec := <-wCh:
			return dec, nil
		case <-time.After(50 * time.Millisecond):
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusForbidden,
				code:       "approval_timeout",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s for %s timed out", apr.ID, apr.ToolName),
			}
		}
	case <-ctx.Done():
		if b.eng != nil && b.eng.isStopping() {
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusRequestTimeout,
				code:       "interrupted",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s interrupted by daemon shutdown", apr.ID),
			}
		}
		if updated, err := b.eng.store.DecideApproval(apr.ID, false, "cancelled"); err == nil {
			b.eng.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: updated.ChannelID, TopicID: updated.TopicID, Data: updated})
			b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.TopicID})
			b.eng.PublishAttentionUpdated("approval", "", "")
		}
		return codeApprovalDecision{}, &codeBridgeErr{
			status:     http.StatusRequestTimeout,
			code:       "cancelled",
			approvalID: apr.ID,
			message:    fmt.Sprintf("approval %s cancelled: %v", apr.ID, ctx.Err()),
		}
	}
}

func (b *codeToolBridge) executeApprovedChallenge(
	ctx context.Context,
	apr Approval,
	dec codeApprovalDecision,
	localCtx *toolExecContext,
) (string, *approvalRequiredError, *codeBridgeErr) {
	if !dec.Approved || strings.HasPrefix(strings.ToUpper(dec.Choice), "DENY_") {
		return "", nil, &codeBridgeErr{
			status:     http.StatusForbidden,
			code:       "approval_denied",
			approvalID: apr.ID,
			note:       dec.Note,
			message:    fmt.Sprintf("approval denied by user for %s (%s)", apr.ToolName, cmp.Or(dec.Note, "no note")),
		}
	}
	if apr.ToolName == MCPElicitationApprovalTool {
		return b.executeApprovedMCPElicitation(ctx, apr, dec)
	}
	approvedCtx := *localCtx
	approvedCtx.ApprovedReplay = true
	approvedCtx.ApprovalID = apr.ID
	approvedCtx.ApprovalTicket = dec.ApprovalTicket
	approvedCtx.ApprovalArgsJSON = apr.ArgsJSON
	execArgs := cmp.Or(b.eng.takePendingOPArgs(apr.ID), apr.ArgsJSON)
	res, err := b.eng.executeTool(ctx, ToolCall{
		ID:       apr.ID,
		Type:     "function",
		Function: ToolCallFunction{Name: apr.ToolName, Arguments: execArgs},
	}, &approvedCtx)
	if err != nil {
		if apr.ID != "" {
			b.eng.warnErr("set code approval failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		}
		return "", nil, &codeBridgeErr{
			status:     http.StatusBadRequest,
			code:       "tool_error",
			approvalID: apr.ID,
			message:    err.Error(),
		}
	}
	if apr.ID != "" {
		b.eng.warnErr("set code approval executed result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", res), "approval_id", apr.ID)
	}
	if apr.ServerName != "" {
		b.eng.activateMCPServers(b.tctx.ChannelID, b.tctx.TopicID, []string{apr.ServerName})
	}
	return res, nil, nil
}

func (b *codeToolBridge) executeApprovedMCPElicitation(ctx context.Context, apr Approval, dec codeApprovalDecision) (string, *approvalRequiredError, *codeBridgeErr) {
	if b.eng.mcp == nil {
		err := errors.New("MCP manager unavailable")
		b.eng.warnErr("set code elicitation failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		return "", nil, &codeBridgeErr{status: http.StatusServiceUnavailable, code: "tool_error", approvalID: apr.ID, message: err.Error()}
	}
	var challenge MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &challenge)
	liveCfg := b.eng.Config()
	res, err := b.eng.completeMCPElicitationApproval(ctx, liveCfg, challenge, dec.Choice, b.eng.effectiveCtxAutoApprove(liveCfg, b.tctx))
	if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err); ok {
		rawCh, mErr := json.Marshal(eligErr.Challenge)
		if mErr == nil {
			if apr.ID != "" {
				b.eng.warnErr("set code elicitation chained result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", "chained confirmation"), "approval_id", apr.ID)
			}
			return "", &approvalRequiredError{
				ToolName:   MCPElicitationApprovalTool,
				ServerName: eligErr.Challenge.ServerName,
				Summary:    cmp.Or(eligErr.Challenge.Title, "Confirm "+eligErr.Challenge.FullToolName),
				RiskLevel:  "mcp_elicitation",
				ArgsJSON:   string(rawCh),
			}, nil
		}
	}
	if err != nil {
		if apr.ID != "" {
			b.eng.warnErr("set code elicitation failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		}
		return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "tool_error", approvalID: apr.ID, message: err.Error()}
	}
	resJSON, _ := json.Marshal(res)
	resStr := string(resJSON)
	if apr.ID != "" {
		b.eng.warnErr("set code elicitation executed result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", resStr), "approval_id", apr.ID)
	}
	if apr.ServerName != "" {
		b.eng.activateMCPServers(b.tctx.ChannelID, b.tctx.TopicID, []string{apr.ServerName})
	}
	return resStr, nil, nil
}

func prepareCodeExecutionFiles(workDir, tag, lang, userCode string) (extraEnv []string, cleanup func(), err error) {
	resolvedWork := workDir
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		resolvedWork = realWork
	}
	resultName := ".fleet_code_res_" + tag + ".json"
	resultHostPath := filepath.Join(resolvedWork, resultName)

	if normalizeCodeLang(lang) == "ts" {
		shimName := ".fleet_code_shim_" + tag + ".ts"
		shimHostPath := filepath.Join(resolvedWork, shimName)
		if wErr := os.WriteFile(shimHostPath, []byte(tsCodeShimSource), 0o644); wErr != nil {
			return nil, nil, wErr
		}
		extraEnv = []string{
			"FLEET_CODE_RESULT_PATH=" + resultHostPath,
		}
		cleanup = func() {
			_ = os.Remove(shimHostPath)
			_ = os.Remove(resultHostPath)
		}
		return extraEnv, cleanup, nil
	}

	userName := ".fleet_code_user_" + tag + ".py"
	userHostPath := filepath.Join(resolvedWork, userName)
	if wErr := os.WriteFile(userHostPath, []byte(userCode), 0o644); wErr != nil {
		return nil, nil, wErr
	}
	extraEnv = []string{
		"FLEET_USER_SCRIPT_PATH=" + userHostPath,
		"FLEET_CODE_RESULT_PATH=" + resultHostPath,
	}
	cleanup = func() {
		_ = os.Remove(userHostPath)
		_ = os.Remove(resultHostPath)
	}
	return extraEnv, cleanup, nil
}

func buildTypeScriptRunnerScript(shimRelImport, userCode string) string {
	var imports []string
	var bodyLines []string
	lines := strings.Split(strings.ReplaceAll(userCode, "\r\n", "\n"), "\n")
	inHeader := true
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if inHeader && (trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "import ")) {
			if strings.HasPrefix(trimmed, "import ") {
				imports = append(imports, line)
				continue
			}
		} else {
			inHeader = false
		}
		bodyLines = append(bodyLines, line)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "import { ToolError, tools, fleet, vault, host, sandbox, skill, custom, custom_admin, config, mcp_admin, mcp, creds, timer, ui, util, ARGS, __writeResult } from %q;\n", shimRelImport)
	for _, imp := range imports {
		b.WriteString(imp)
		b.WriteByte('\n')
	}
	b.WriteString("const __fleet_main = async (): Promise<unknown> => {\n")
	b.WriteString(strings.Join(bodyLines, "\n"))
	b.WriteString("\n};\n")
	b.WriteString("try {\n  const __res = await __fleet_main();\n  await __writeResult(__res);\n} catch (err) {\n  console.error(err instanceof Error ? (err.stack || err.message) : String(err));\n  process.exit(1);\n}\n")
	return b.String()
}

func readCodeResultFile(workDir string, extraEnv []string) (hasResult bool, result any) {
	var resultPath string
	for _, kv := range extraEnv {
		if after, ok := strings.CutPrefix(kv, "FLEET_CODE_RESULT_PATH="); ok {
			resultPath = after
			break
		}
	}
	if resultPath == "" {
		return false, nil
	}
	rootDir := workDir
	if realWork, rErr := filepath.EvalSymlinks(rootDir); rErr == nil {
		rootDir = realWork
	}
	var rel string
	if filepath.IsAbs(resultPath) {
		cand, rErr := filepath.Rel(rootDir, resultPath)
		if rErr == nil && cand != "" && cand != "." && cand != ".." && !strings.HasPrefix(cand, ".."+string(filepath.Separator)) {
			rel = cand
		}
	}
	if rel == "" {
		var cErr error
		rel, cErr = cleanWorkRelPath(resultPath)
		if cErr != nil || rel == "." {
			return false, nil
		}
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return false, nil
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(rel)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
		return false, nil
	}
	f, err := root.Open(rel)
	if err != nil {
		return false, nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBridgeRequestBytes+1))
	if err != nil || len(raw) > maxBridgeRequestBytes {
		return false, nil
	}
	var env struct {
		HasResult bool `json:"has_result"`
		Result    any  `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false, nil
	}
	return env.HasResult, env.Result
}

const pythonCodeShimSource = `import ast
import concurrent.futures
import datetime
import json
import math
import os
import pathlib
import re
import sys
import traceback
import urllib.error
import urllib.request


class ToolError(Exception):
    def __init__(self, message, code="tool_error", approval_id="", note=""):
        super().__init__(message)
        self.code = code
        self.approval_id = approval_id
        self.note = note


_NO_PROXY_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def _bridge_post(path, payload):
    base = os.environ["FLEET_TOOL_BRIDGE_URL"].rstrip("/")
    tok = os.environ["FLEET_TOOL_BRIDGE_TOKEN"]
    body = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        base + path,
        data=body,
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + tok,
        },
        method="POST",
    )
    try:
        with _NO_PROXY_OPENER.open(req, timeout=660) as resp:
            data = json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            err_obj = json.loads(raw)
        except Exception:
            raise ToolError(raw or str(exc), code=f"http_{exc.code}") from None
        raise ToolError(
            err_obj.get("error") or str(exc),
            code=err_obj.get("code") or f"http_{exc.code}",
            approval_id=err_obj.get("approval_id") or "",
            note=err_obj.get("note") or "",
        ) from None
    if not data.get("ok"):
        raise ToolError(
            data.get("error") or "tool call failed",
            code=data.get("code") or "tool_error",
            approval_id=data.get("approval_id") or "",
            note=data.get("note") or "",
        )
    return data.get("result")


class _ToolCallable:
    def __init__(self, tool_name):
        self._tool_name = tool_name

    def __call__(self, *args, **kwargs):
        call_args = dict(kwargs)
        if args:
            if len(args) == 1 and isinstance(args[0], dict):
                merged = dict(args[0])
                merged.update(call_args)
                call_args = merged
            else:
                raise TypeError(f"{self._tool_name} expects keyword arguments or a single dict")
        return _bridge_post("/v1/call", {"tool": self._tool_name, "args": call_args})


class _NamespaceProxy:
    def __init__(self, prefix):
        self._prefix = prefix

    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        return _ToolCallable(f"{self._prefix}.{name}")


class _MCPNamespaceProxy:
    def __getattr__(self, server):
        if server.startswith("_"):
            raise AttributeError(server)
        return _NamespaceProxy(f"mcp.{server}")


class _ToolsAPI:
    def call(self, tool_name, args=None, **kwargs):
        payload = dict(args) if isinstance(args, dict) else {}
        payload.update(kwargs)
        return _bridge_post("/v1/call", {"tool": tool_name, "args": payload})

    def search(self, query="", namespace="", limit=15):
        return _bridge_post("/v1/search", {"query": query, "namespace": namespace, "lang": "python", "limit": limit})

    def info(self, *names):
        flat = []
        for item in names:
            if isinstance(item, (list, tuple)):
                flat.extend(str(x) for x in item)
            else:
                flat.append(str(item))
        return _bridge_post("/v1/info", {"names": flat, "lang": "python"})

    def parallel(self, *calls):
        if len(calls) == 1 and isinstance(calls[0], (list, tuple)) and not (
            len(calls[0]) == 2 and isinstance(calls[0][0], str)
        ):
            calls = calls[0]
        if not calls:
            return []
        max_workers = min(12, len(calls))

        def _run_one(item):
            if callable(item):
                return item()
            if isinstance(item, (list, tuple)) and len(item) >= 1:
                tname = item[0]
                targs = item[1] if len(item) > 1 and isinstance(item[1], dict) else {}
                return self.call(tname, targs)
            if isinstance(item, dict) and "tool" in item:
                return self.call(item["tool"], item.get("args") or {})
            raise TypeError("tools.parallel entries must be callables, (tool_name, args_dict), or {'tool': ..., 'args': ...}")

        with concurrent.futures.ThreadPoolExecutor(max_workers=max_workers) as pool:
            futs = [pool.submit(_run_one, c) for c in calls]
            return [f.result() for f in futs]

    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        return _ToolCallable(name)


tools = _ToolsAPI()
fleet = _NamespaceProxy("fleet")
vault = _NamespaceProxy("vault")
host = _NamespaceProxy("host")
sandbox = _NamespaceProxy("sandbox")
skill = _NamespaceProxy("skill")
custom = _NamespaceProxy("custom")
custom_admin = _NamespaceProxy("custom_admin")
config = _NamespaceProxy("config")
mcp_admin = _NamespaceProxy("mcp_admin")
mcp = _MCPNamespaceProxy()
creds = _NamespaceProxy("creds")
timer = _NamespaceProxy("timer")
ui = _NamespaceProxy("ui")
util = _NamespaceProxy("util")


def _main():
    user_path = os.environ["FLEET_USER_SCRIPT_PATH"]
    res_path = os.environ["FLEET_CODE_RESULT_PATH"]
    if ct_dir := os.environ.get("FLEET_CUSTOM_TOOL_DIR"):
        if ct_dir not in sys.path:
            sys.path.insert(0, ct_dir)
    args_val = {}
    if args_path := os.environ.get("FLEET_CUSTOM_TOOL_ARGS_PATH"):
        try:
            with open(args_path, "r", encoding="utf-8") as afh:
                loaded = json.load(afh)
                if isinstance(loaded, dict):
                    args_val = loaded
        except Exception:
            args_val = {}
    with open(user_path, "r", encoding="utf-8") as fh:
        src = fh.read()

    ns = {
        "__name__": "__main__",
        "tools": tools,
        "ToolError": ToolError,
        "ARGS": args_val,
        "fleet": fleet,
        "vault": vault,
        "host": host,
        "sandbox": sandbox,
        "skill": skill,
        "custom": custom,
        "custom_admin": custom_admin,
        "config": config,
        "mcp_admin": mcp_admin,
        "mcp": mcp,
        "creds": creds,
        "timer": timer,
        "ui": ui,
        "util": util,
        "json": json,
        "os": os,
        "re": re,
        "math": math,
        "datetime": datetime,
        "pathlib": pathlib,
    }

    tree = ast.parse(src, filename="<code_exec>", mode="exec")
    has_result = False
    result_val = None
    if tree.body and isinstance(tree.body[-1], ast.Expr):
        last_expr = ast.Expression(tree.body.pop().value)
        if tree.body:
            exec(compile(tree, "<code_exec>", "exec"), ns)
        result_val = eval(compile(last_expr, "<code_exec>", "eval"), ns)
        has_result = result_val is not None
    else:
        exec(compile(tree, "<code_exec>", "exec"), ns)
    if not has_result and "RESULT" in ns:
        result_val = ns["RESULT"]
        has_result = result_val is not None

    with open(res_path, "w", encoding="utf-8") as fh:
        json.dump({"has_result": has_result, "result": result_val}, fh, default=str)


if __name__ == "__main__":
    try:
        _main()
    except Exception:
        traceback.print_exc()
        sys.exit(1)
`

const tsCodeShimSource = `import * as fs from "node:fs";

export class ToolError extends Error {
  code: string;
  approval_id: string;
  note: string;
  constructor(message: string, code = "tool_error", approvalId = "", note = "") {
    super(message);
    this.name = "ToolError";
    this.code = code;
    this.approval_id = approvalId;
    this.note = note;
  }
}

async function bridgePost(path: string, payload: Record<string, unknown>): Promise<any> {
  const base = (process.env.FLEET_TOOL_BRIDGE_URL || "").replace(/\/+$/, "");
  const tok = process.env.FLEET_TOOL_BRIDGE_TOKEN || "";
  const resp = await fetch(base + path, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "Authorization": "Bearer " + tok,
    },
    body: JSON.stringify(payload),
  });
  const text = await resp.text();
  let data: any;
  try {
    data = JSON.parse(text);
  } catch {
    throw new ToolError(text || ("HTTP " + resp.status), "http_" + resp.status);
  }
  if (!resp.ok || !data?.ok) {
    throw new ToolError(
      data?.error || ("HTTP " + resp.status),
      data?.code || ("http_" + resp.status),
      data?.approval_id || "",
      data?.note || "",
    );
  }
  return data.result;
}

function makeNamespace(prefix: string): any {
  return new Proxy(
    {},
    {
      get(_target, prop) {
        if (typeof prop !== "string" || prop.startsWith("_")) {
          return undefined;
        }
        return (args: Record<string, unknown> = {}) =>
          bridgePost("/v1/call", { tool: prefix + "." + prop, args: args || {} });
      },
    },
  );
}

export const mcp: any = new Proxy(
  {},
  {
    get(_target, server) {
      if (typeof server !== "string" || server.startsWith("_")) {
        return undefined;
      }
      return makeNamespace("mcp." + server);
    },
  },
);

const toolsTarget = {
  call(tool: string, args: Record<string, unknown> = {}) {
    return bridgePost("/v1/call", { tool, args: args || {} });
  },
  search(query = "", namespace = "", limit = 15) {
    return bridgePost("/v1/search", { query, namespace, lang: "ts", limit });
  },
  info(...names: (string | string[])[]) {
    const flat: string[] = [];
    for (const item of names) {
      if (Array.isArray(item)) {
        for (const v of item) flat.push(String(v));
      } else {
        flat.push(String(item));
      }
    }
    return bridgePost("/v1/info", { names: flat, lang: "ts" });
  },
};

export const tools: any = new Proxy(toolsTarget, {
  get(target, prop, receiver) {
    if (typeof prop === "string" && prop in target) {
      return Reflect.get(target, prop, receiver);
    }
    if (typeof prop !== "string" || prop.startsWith("_")) {
      return undefined;
    }
    return (args: Record<string, unknown> = {}) =>
      bridgePost("/v1/call", { tool: prop, args: args || {} });
  },
});

export const fleet = makeNamespace("fleet");
export const vault = makeNamespace("vault");
export const host = makeNamespace("host");
export const sandbox = makeNamespace("sandbox");
export const skill = makeNamespace("skill");
export const custom = makeNamespace("custom");
export const custom_admin = makeNamespace("custom_admin");
export const config = makeNamespace("config");
export const mcp_admin = makeNamespace("mcp_admin");
export const creds = makeNamespace("creds");
export const timer = makeNamespace("timer");
export const ui = makeNamespace("ui");
export const util = makeNamespace("util");

export const ARGS: Record<string, any> = (() => {
  const argsPath = process.env.FLEET_CUSTOM_TOOL_ARGS_PATH;
  if (!argsPath) return {};
  try {
    const parsed = JSON.parse(fs.readFileSync(argsPath, "utf8"));
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
})();

export async function __writeResult(val: unknown): Promise<void> {
  const resPath = process.env.FLEET_CODE_RESULT_PATH;
  if (!resPath) return;
  const payload = JSON.stringify({
    has_result: val !== undefined,
    result: val === undefined ? null : val,
  });
  fs.writeFileSync(resPath, payload, "utf8");
}
`
