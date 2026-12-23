package codemode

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
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxBridgeRequestBytes = 2 * 1024 * 1024
	bridgeShutdownPeriod  = 2 * time.Second
)

// FetchRequest is the structured HTTP request sent from sandbox code through the loopback Fetch Proxy.
type FetchRequest struct {
	URL     string            `json:"url"`
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	Pack    string            `json:"pack,omitempty"`
}

// FetchResponse is the sanitized HTTP response returned from the Fetch Proxy.
type FetchResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body"`
}

// CallError carries structured error metadata (including approval_required details) back to sandbox scripts.
type CallError struct {
	Status      int
	Code        string
	Message     string
	ApprovalID  string
	ApprovalURL string
	Note        string
}

func (e *CallError) Error() string { return e.Message }

// Dispatcher handles bridged tool, search, info, skill, and fetch calls from a running sandbox script.
// Tool Plane implements it directly; fleet-assistant implements it as a composite router (local + toolplane.sock).
type Dispatcher interface {
	Search(ctx context.Context, query, namespace, lang string, limit int) (any, error)
	Info(ctx context.Context, names []string, lang string) (any, error)
	Call(ctx context.Context, tool string, args map[string]any, pauseTimer func() func()) (any, error)
	ReadSkill(ctx context.Context, slug, file string) (any, error)
	Fetch(ctx context.Context, req FetchRequest) (FetchResponse, error)
}

// PausableTimer counts down active script execution time and pauses while waiting on bridged approvals/calls.
type PausableTimer struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	remaining time.Duration
	startedAt time.Time
	paused    int
	closed    bool
	gen       uint64
	timer     *time.Timer
}

// NewPausableTimer returns a derived context canceled once active duration d elapses.
func NewPausableTimer(parent context.Context, d time.Duration) (context.Context, *PausableTimer) {
	ctx, cancel := context.WithCancel(parent)
	pt := &PausableTimer{
		cancel:    cancel,
		remaining: max(d, time.Millisecond),
		startedAt: time.Now(),
	}
	gen := pt.gen
	pt.timer = time.AfterFunc(pt.remaining, func() { pt.onFire(gen) })
	return ctx, pt
}

func (pt *PausableTimer) onFire(gen uint64) {
	pt.mu.Lock()
	shouldCancel := !pt.closed && pt.paused == 0 && pt.gen == gen
	pt.mu.Unlock()
	if shouldCancel {
		pt.cancel()
	}
}

// Pause halts the active countdown (nestable).
func (pt *PausableTimer) Pause() {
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

// Resume restarts the countdown when pause depth reaches zero.
func (pt *PausableTimer) Resume() {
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
	pt.timer = time.AfterFunc(pt.remaining, func() { pt.onFire(gen) })
	pt.mu.Unlock()
}

// Close releases timer resources and cancels the derived context.
func (pt *PausableTimer) Close() {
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

// Bridge exposes an ephemeral loopback HTTP or Unix-socket server authenticated with a random bearer token.
type Bridge struct {
	dispatcher Dispatcher
	timer      *PausableTimer
	token      string
	maxCalls   int32
	socketPath string
	listener   net.Listener
	srv        *http.Server
	sem        chan struct{}
	callCount  atomic.Int32
	closedCh   chan struct{}
	closeOnce  sync.Once
	callWG     sync.WaitGroup

	mu        sync.Mutex
	toolsUsed []string
}

// StartBridge binds a tool bridge for one sandbox execution.
// On Linux it binds a Unix domain socket so bubblewrap can keep --unshare-net active.
func StartBridge(ctx context.Context, dispatcher Dispatcher, timer *PausableTimer, maxCalls int) (*Bridge, error) {
	if runtime.GOOS == "linux" {
		sockPath := filepath.Join(os.TempDir(), "flt-cm-"+randomTag()+".sock")
		return StartBridgeOnSocket(ctx, sockPath, dispatcher, timer, maxCalls)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return startBridgeOnListener(ctx, ln, "", dispatcher, timer, maxCalls)
}

// StartBridgeOnSocket binds a tool bridge to a Unix domain socket at sockPath.
func StartBridgeOnSocket(ctx context.Context, sockPath string, dispatcher Dispatcher, timer *PausableTimer, maxCalls int) (*Bridge, error) {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	return startBridgeOnListener(ctx, ln, sockPath, dispatcher, timer, maxCalls)
}

func startBridgeOnListener(ctx context.Context, ln net.Listener, sockPath string, dispatcher Dispatcher, timer *PausableTimer, maxCalls int) (*Bridge, error) {
	if maxCalls <= 0 {
		maxCalls = MaxToolCalls
	}
	var rawTok [16]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		_ = ln.Close()
		if sockPath != "" {
			_ = os.Remove(sockPath)
		}
		return nil, err
	}
	b := &Bridge{
		dispatcher: dispatcher,
		timer:      timer,
		token:      hex.EncodeToString(rawTok[:]),
		maxCalls:   int32(maxCalls),
		socketPath: sockPath,
		listener:   ln,
		sem:        make(chan struct{}, MaxParallelCalls),
		closedCh:   make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/search", b.handleSearch)
	mux.HandleFunc("POST /v1/info", b.handleInfo)
	mux.HandleFunc("POST /v1/call", b.handleCall)
	mux.HandleFunc("POST /v1/skills/read", b.handleSkillRead)
	mux.HandleFunc("POST /v1/fetch", b.handleFetch)
	b.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = b.srv.Serve(ln) }()
	return b, nil
}

// SocketPath returns the Unix domain socket path when bound to a UDS listener.
func (b *Bridge) SocketPath() string {
	if b == nil {
		return ""
	}
	return b.socketPath
}

// URL returns the loopback bridge base URL.
func (b *Bridge) URL() string {
	if b.socketPath != "" {
		return "http://localhost"
	}
	return "http://" + b.listener.Addr().String()
}

// Port returns the loopback TCP port.
func (b *Bridge) Port() int {
	if addr, ok := b.listener.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// Token returns the random bearer token authenticating this run.
func (b *Bridge) Token() string { return b.token }

// Snapshot returns tools invoked and total call count.
func (b *Bridge) Snapshot() (toolsUsed []string, calls int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.toolsUsed), int(b.callCount.Load())
}

// Close shuts down the bridge listener and waits briefly for in-flight calls.
func (b *Bridge) Close() {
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
	case <-time.After(bridgeShutdownPeriod):
	}
	if b.socketPath != "" {
		_ = os.Remove(b.socketPath)
	}
}

func (b *Bridge) authorized(r *http.Request) bool {
	tok, ok := strings.CutPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
	if !ok {
		return false
	}
	got := strings.TrimSpace(tok)
	return len(got) == len(b.token) && subtle.ConstantTimeCompare([]byte(got), []byte(b.token)) == 1
}

func (b *Bridge) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !b.authorized(r) {
		writeBridgeErr(w, http.StatusUnauthorized, "unauthorized", "invalid bridge token", "", "", "")
		return false
	}
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBridgeRequestBytes+1))
	if err != nil || len(data) > maxBridgeRequestBytes {
		writeBridgeErr(w, http.StatusBadRequest, "bad_request", "invalid or oversized request body", "", "", "")
		return false
	}
	if err := json.Unmarshal(data, dst); err != nil {
		writeBridgeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error(), "", "", "")
		return false
	}
	return true
}

func (b *Bridge) pauseScope() func() {
	if b.timer == nil {
		return func() {}
	}
	b.timer.Pause()
	return b.timer.Resume
}

func (b *Bridge) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string `json:"query"`
		Namespace string `json:"namespace"`
		Lang      string `json:"lang"`
		Limit     int    `json:"limit"`
	}
	if !b.decodeJSON(w, r, &req) {
		return
	}
	res, err := b.dispatcher.Search(r.Context(), req.Query, req.Namespace, req.Lang, req.Limit)
	writeBridgeResult(w, res, err)
}

func (b *Bridge) handleInfo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Names []string `json:"names"`
		Lang  string   `json:"lang"`
	}
	if !b.decodeJSON(w, r, &req) {
		return
	}
	res, err := b.dispatcher.Info(r.Context(), req.Names, req.Lang)
	writeBridgeResult(w, res, err)
}

func (b *Bridge) handleSkillRead(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug string `json:"slug"`
		File string `json:"file"`
	}
	if !b.decodeJSON(w, r, &req) {
		return
	}
	res, err := b.dispatcher.ReadSkill(r.Context(), req.Slug, req.File)
	writeBridgeResult(w, res, err)
}

func (b *Bridge) handleFetch(w http.ResponseWriter, r *http.Request) {
	var req FetchRequest
	if !b.decodeJSON(w, r, &req) {
		return
	}
	if n := b.callCount.Add(1); n > b.maxCalls {
		writeBridgeErr(w, http.StatusTooManyRequests, "call_limit", fmt.Sprintf("exceeded %d calls per execution", b.maxCalls), "", "", "")
		return
	}
	unpause := b.pauseScope()
	defer unpause()
	res, err := b.dispatcher.Fetch(r.Context(), req)
	writeBridgeResult(w, res, err)
}

func (b *Bridge) handleCall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	}
	if !b.decodeJSON(w, r, &req) {
		return
	}
	tool := strings.TrimSpace(req.Tool)
	if tool == "" {
		writeBridgeErr(w, http.StatusBadRequest, "bad_request", "tool is required", "", "", "")
		return
	}
	if n := b.callCount.Add(1); n > b.maxCalls {
		writeBridgeErr(w, http.StatusTooManyRequests, "call_limit", fmt.Sprintf("exceeded %d tool calls per execution", b.maxCalls), "", "", "")
		return
	}
	select {
	case b.sem <- struct{}{}:
		defer func() { <-b.sem }()
	case <-b.closedCh:
		writeBridgeErr(w, http.StatusServiceUnavailable, "closed", "bridge closed", "", "", "")
		return
	case <-r.Context().Done():
		writeBridgeErr(w, http.StatusRequestTimeout, "timeout", "execution canceled", "", "", "")
		return
	}
	b.callWG.Add(1)
	defer b.callWG.Done()

	b.mu.Lock()
	if !slices.Contains(b.toolsUsed, tool) {
		b.toolsUsed = append(b.toolsUsed, tool)
	}
	b.mu.Unlock()

	if req.Args == nil {
		req.Args = map[string]any{}
	}
	res, err := b.dispatcher.Call(r.Context(), tool, req.Args, b.pauseScope)
	writeBridgeResult(w, res, err)
}

func writeBridgeResult(w http.ResponseWriter, res any, err error) {
	if err != nil {
		if ce, ok := errors.AsType[*CallError](err); ok {
			writeBridgeErr(w, cmp.Or(ce.Status, http.StatusBadRequest), ce.Code, ce.Message, ce.ApprovalID, ce.ApprovalURL, ce.Note)
			return
		}
		writeBridgeErr(w, http.StatusBadRequest, "tool_error", err.Error(), "", "", "")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
}

func writeBridgeErr(w http.ResponseWriter, status int, code, msg, approvalID, approvalURL, note string) {
	body := map[string]any{
		"ok":    false,
		"code":  cmp.Or(code, "error"),
		"error": msg,
	}
	if approvalID != "" {
		body["approval_id"] = approvalID
	}
	if approvalURL != "" {
		body["approval_url"] = approvalURL
	}
	if note != "" {
		body["note"] = note
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
