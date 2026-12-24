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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxBridgeRequestBytes    = 2 * 1024 * 1024
	defaultCodeExecTimeout   = 60
	maxCodeExecWallClock     = 15 * time.Minute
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

	sessionDraft *codeSessionDraft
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
		eng:          eng,
		tctx:         tctx,
		timer:        timer,
		token:        hex.EncodeToString(rawTok[:]),
		listener:     ln,
		sem:          make(chan struct{}, maxParallelToolCalls),
		closedCh:     make(chan struct{}),
		sessionDraft: newCodeSessionDraft(eng, tctx),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/search", b.handleSearch)
	mux.HandleFunc("POST /v1/info", b.handleInfo)
	mux.HandleFunc("POST /v1/call", b.handleCall)
	mux.HandleFunc("POST /v1/session", b.handleSession)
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
	var posArgs []any
	if rawPos, ok := req["positional_args"].([]any); ok {
		posArgs = rawPos
	}
	if val, handled, hErr := b.tryHandleBridgeMetaCall(r.Context(), toolRef, argsMap, posArgs); handled {
		if hErr != nil {
			writeBridgeError(w, http.StatusBadRequest, "tool_error", hErr.Error(), "", "")
			return
		}
		writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": val})
		return
	}
	val, bErr := b.invokeToolWithPositional(r.Context(), toolRef, argsMap, posArgs)
	if bErr != nil {
		writeBridgeError(w, cmp.Or(bErr.status, http.StatusBadRequest), bErr.code, bErr.message, bErr.approvalID, bErr.note)
		return
	}
	writeBridgeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": val})
}

func (b *codeToolBridge) tryHandleBridgeMetaCall(ctx context.Context, toolRef string, argsMap map[string]any, posArgs []any) (any, bool, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(toolRef), "tools.")
	clean = strings.TrimPrefix(clean, "util.")
	switch clean {
	case "tools_search":
		if len(posArgs) == 1 && strArg(argsMap, "query") == "" {
			if q, ok := posArgs[0].(string); ok {
				argsMap["query"] = q
			}
		}
		res, err := b.eng.execToolsSearch(ctx, argsMap, b.tctx)
		return res, true, err
	case "tools_info":
		if len(posArgs) > 0 && argsMap["names"] == nil && strArg(argsMap, "name") == "" {
			argsMap["names"] = posArgs
		}
		res, err := b.eng.execToolsInfo(ctx, argsMap, b.tctx)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func parseMCPToolRefParts(clean string) (serverIdent, toolIdent string, ok bool) {
	if rest, cutOK := strings.CutPrefix(clean, "mcp."); cutOK {
		srv, tool, hasTool := strings.Cut(rest, ".")
		if hasTool && srv != "" && tool != "" {
			return srv, tool, true
		}
	}
	if rest, cutOK := strings.CutPrefix(clean, "mcp__"); cutOK {
		srv, tool, hasTool := strings.Cut(rest, "__")
		if hasTool && srv != "" && tool != "" {
			return srv, tool, true
		}
	}
	return "", "", false
}

func (b *codeToolBridge) resolveBridgeToolEntry(ctx context.Context, toolRef string) (string, *codeCatalogEntry, *codeBridgeErr) {
	clean := strings.TrimPrefix(strings.TrimSpace(toolRef), "tools.")
	if isExcludedFromCodeCatalog(clean) {
		return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "forbidden_tool", message: fmt.Sprintf("tool %q cannot be called recursively from inside code_exec", clean)}
	}
	if isDirectOnlyCodeTool(clean) {
		return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q stops or rebuilds the sandbox container and must be called directly outside code_exec", clean)}
	}
	disableHost := toolCtxDisablesHostTools(b.tctx)
	if disableHost && (strings.HasPrefix(clean, "host_") || strings.HasPrefix(clean, "host.")) {
		return "", nil, &codeBridgeErr{status: http.StatusForbidden, code: "forbidden_tool", message: "host tools are not available in background turns"}
	}
	catalog := b.eng.buildCodeCatalogForTurn(ctx, b.tctx.ChannelID, b.tctx.TopicID, b.tctx.SandboxMode, disableHost)
	if ent, ok := resolveCatalogEntry(catalog, clean); ok {
		if ent.DirectOnly {
			return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q must be called directly outside code_exec", ent.Name)}
		}
		return ent.Name, &ent, nil
	}
	if srvIdent, toolIdent, isMCP := parseMCPToolRefParts(clean); isMCP {
		if resolvedName, ent, bErr := b.resolveOrAutoActivateMCPTool(ctx, clean, srvIdent, toolIdent, disableHost); bErr != nil || resolvedName != "" {
			return resolvedName, ent, bErr
		}
	}
	if after, ok := strings.CutPrefix(clean, "sandbox."); ok {
		candidate := "sandbox_" + after
		if isExcludedFromCodeCatalog(candidate) || isDirectOnlyCodeTool(candidate) {
			return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "direct_only_tool", message: fmt.Sprintf("tool %q cannot be called inside code_exec", candidate)}
		}
	}
	return clean, nil, nil
}

func (b *codeToolBridge) resolveOrAutoActivateMCPTool(ctx context.Context, clean, srvIdent, toolIdent string, disableHost bool) (string, *codeCatalogEntry, *codeBridgeErr) {
	var matchedSrv *MCPServerConfig
	for _, raw := range b.eng.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name == "" || !srv.Enabled {
			continue
		}
		if strings.EqualFold(sanitizeCodeIdent(srv.Name), srvIdent) || strings.EqualFold(srv.Name, srvIdent) {
			cp := srv
			matchedSrv = &cp
			break
		}
	}
	if matchedSrv == nil {
		return "", nil, nil
	}
	activeSet := b.eng.activeMCPServerSet(b.tctx.ChannelID, b.tctx.TopicID)
	if !activeSet[matchedSrv.Name] && NormalizeMCPLoadMode(matchedSrv.LoadMode) == MCPLoadModeOnDemand {
		info := b.eng.activateAndLoadMCPServers(ctx, b.tctx, []string{matchedSrv.Name})
		if len(info) > 0 && info[0].Status != "active" {
			msg := cmp.Or(info[0].Error, info[0].NextStep, fmt.Sprintf("MCP server %q is not ready (status=%s)", matchedSrv.Name, info[0].Status))
			return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "mcp_not_active", message: msg}
		}
	}
	catalog := b.eng.buildCodeCatalogForTurn(ctx, b.tctx.ChannelID, b.tctx.TopicID, b.tctx.SandboxMode, disableHost)
	if ent, ok := resolveCatalogEntry(catalog, clean); ok {
		return ent.Name, &ent, nil
	}
	targetNS := "mcp." + sanitizeCodeIdent(matchedSrv.Name)
	var avail []string
	for _, ent := range catalog {
		if strings.EqualFold(ent.Namespace, targetNS) {
			avail = append(avail, ent.CallPath)
		}
	}
	if len(avail) == 0 {
		return "", nil, nil
	}
	slices.Sort(avail)
	shown := avail
	suffix := ""
	if len(shown) > 25 {
		shown = shown[:25]
		suffix = fmt.Sprintf(" (+%d more)", len(avail)-25)
	}
	hint := ""
	lowTool := strings.ToLower(toolIdent)
	if strings.Contains(lowTool, "attachment") && (strings.Contains(strings.ToLower(matchedSrv.Name), "gsuite") || strings.Contains(strings.ToLower(matchedSrv.Name), "gmail")) {
		hint = ` Hint: Gmail attachments are fetched via gsuite_get_message or creds.http_request_with_credential (see skill.read(name="credentials-and-mcp")).`
	}
	return "", nil, &codeBridgeErr{
		status:  http.StatusBadRequest,
		code:    "unknown_mcp_tool",
		message: fmt.Sprintf("unknown MCP tool %q on server %q. Available: %s%s.%s", clean, matchedSrv.Name, strings.Join(shown, ", "), suffix, hint),
	}
}

func (b *codeToolBridge) invokeToolWithPositional(reqCtx context.Context, toolRef string, argsMap map[string]any, posArgs []any) (any, *codeBridgeErr) {
	b.callWG.Add(1)
	defer b.callWG.Done()
	canonicalName, ent, rErr := b.resolveBridgeToolEntry(reqCtx, toolRef)
	if rErr != nil {
		return nil, rErr
	}
	if len(posArgs) > 0 {
		if ent == nil {
			return nil, &codeBridgeErr{status: http.StatusBadRequest, code: "bad_args", message: fmt.Sprintf("%s expects keyword arguments or a single dict", toolRef)}
		}
		if pErr := resolvePositionalToolArgs(*ent, argsMap, posArgs); pErr != nil {
			return nil, &codeBridgeErr{status: http.StatusBadRequest, code: "bad_args", message: pErr.Error()}
		}
	}
	// Nested code_exec tool calls are tracked for observability but excluded from tool-call limits.
	b.callCount.Add(1)
	if b.timer != nil {
		b.timer.Pause()
		defer b.timer.Resume()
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
	activeKey := b.tctx.activeRunKey(b.tctx.ChannelID, b.tctx.TopicID)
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
	if b.tctx.isSilentVisibility() {
		return
	}
	runID := b.eng.activeRunID(activeKey, b.tctx.eventID())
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
			"max_rounds":       b.eng.effectiveMaxToolRounds(),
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
	activeKey := b.tctx.activeRunKey(b.tctx.ChannelID, b.tctx.TopicID)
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
	if b.tctx.isSilentVisibility() {
		return step
	}
	runID := b.eng.activeRunID(activeKey, b.tctx.eventID())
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
			"max_rounds":       b.eng.effectiveMaxToolRounds(),
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
			"inner":            true,
		},
	})
	b.eng.logCodeBridgeCall(b.tctx, runID, callID, toolName, status, durMs, innerCount)
	return step
}
