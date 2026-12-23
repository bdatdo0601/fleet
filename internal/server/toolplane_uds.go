package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/toolplane"
)

// ToolPlaneUDSServer serves toolplane.sock (0660) for fleet-assistant and supervised plugins.
// Strictly one-way: fleet-assistant calls toolplane.sock; toolplane never calls assistant.sock.
type ToolPlaneUDSServer struct {
	tp         *toolplane.Service
	socketPath string
	token      string
	srv        *http.Server
}

// NewToolPlaneUDSServer creates a ToolPlaneUDSServer.
func NewToolPlaneUDSServer(tp *toolplane.Service, socketPath, token string) *ToolPlaneUDSServer {
	return &ToolPlaneUDSServer{tp: tp, socketPath: socketPath, token: token}
}

func (u *ToolPlaneUDSServer) auth(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		tok := strings.TrimSpace(u.token)
		if tok == "" || len(got) != len(tok) || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized toolplane client"})
			return
		}
		fn(w, r)
	}
}

// Handler returns the HTTP mux mounted on toolplane.sock.
func (u *ToolPlaneUDSServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", u.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Plugin push refresh endpoint (replaces 30s polling).
	mux.HandleFunc("POST /v1/plugins/{name}/refresh", u.auth(func(w http.ResponseWriter, r *http.Request) {
		if err := u.tp.RefreshPlugin(r.Context(), r.PathValue("name")); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	u.registerVaultRoutes(mux)
	u.registerToolAndApprovalRoutes(mux)
	return mux
}

func (u *ToolPlaneUDSServer) registerVaultRoutes(mux *http.ServeMux) {
	// Vault & directive vending (SOUL.md, STYLE.md, TRIAGE_POLICY.md, STREAM_PREFS.md, _agents/)
	mux.HandleFunc("GET /v1/directives/{name}", u.auth(func(w http.ResponseWriter, r *http.Request) {
		rel, content, err := u.tp.Vault().ReadDirective(r.PathValue("name"))
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": rel, "content": content})
	}))
	mux.HandleFunc("PUT /v1/directives/{name}", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		rel, norm, err := u.tp.Vault().WriteDirective(r.PathValue("name"), req.Content, true)
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": rel, "content": norm})
	}))
	mux.HandleFunc("GET /v1/vault/file", u.auth(func(w http.ResponseWriter, r *http.Request) {
		text, err := u.tp.Vault().ReadFile(r.URL.Query().Get("path"))
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": r.URL.Query().Get("path"), "content": text})
	}))
	mux.HandleFunc("PUT /v1/vault/file", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		rel, err := u.tp.Vault().WriteFile(req.Path, req.Content)
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": rel, "ok": true})
	}))

	// Assistant tool execution over toolplane.sock
	mux.HandleFunc("POST /v1/tools/packs", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var p toolplane.Principal
		_ = json.NewDecoder(r.Body).Decode(&p)
		if p.Kind == "" {
			p.Kind = toolplane.PrincipalAssistant
		}
		writeJSON(w, http.StatusOK, map[string]any{"packs": u.tp.ListPacks(p)})
	}))
	mux.HandleFunc("POST /v1/tools/search", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Principal toolplane.Principal `json:"principal"`
			Query     string              `json:"query"`
			Pack      string              `json:"pack"`
			Limit     int                 `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": u.tp.SearchTools(req.Principal, req.Query, req.Pack, req.Limit)})
	}))
	mux.HandleFunc("POST /v1/tools/describe", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Principal toolplane.Principal `json:"principal"`
			IDs       []string            `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": u.tp.DescribeTools(req.Principal, req.IDs)})
	}))
	mux.HandleFunc("POST /v1/tools/read-pack", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Principal toolplane.Principal `json:"principal"`
			Slug      string              `json:"slug"`
			File      string              `json:"file"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		res, err := u.tp.ReadPack(req.Principal, req.Slug, req.File)
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
	mux.HandleFunc("POST /v1/tools/call", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Principal toolplane.Principal `json:"principal"`
			Tool      string              `json:"tool"`
			Arguments map[string]any      `json:"arguments"`
			NoAsk     bool                `json:"no_ask"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		res, err := u.tp.CallToolWithOptions(r.Context(), req.Principal, req.Tool, req.Arguments, toolplane.CallToolOptions{NoAsk: req.NoAsk})
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
	}))
}

func (u *ToolPlaneUDSServer) registerToolAndApprovalRoutes(mux *http.ServeMux) {
	// One-way unified HITL approvals registration, wait, and SSE stream for fleet-assistant
	mux.HandleFunc("POST /v1/approvals", u.auth(func(w http.ResponseWriter, r *http.Request) {
		var req toolplane.Approval
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		apr, err := u.tp.Approvals().Create(req)
		if err != nil {
			handleError(w, r, err, true)
			return
		}
		writeJSON(w, http.StatusOK, apr)
	}))
	mux.HandleFunc("GET /v1/approvals/{id}/wait", u.auth(func(w http.ResponseWriter, r *http.Request) {
		sec, _ := strconv.Atoi(r.URL.Query().Get("timeout_sec"))
		if sec <= 0 || sec > 300 {
			sec = 60
		}
		apr, ok, err := u.tp.Approvals().Wait(r.Context(), r.PathValue("id"), time.Duration(sec)*time.Second)
		if err != nil && !errors.Is(err, context.Canceled) {
			handleError(w, r, err, true)
			return
		}
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "approval not found"})
			return
		}
		writeJSON(w, http.StatusOK, apr)
	}))
	mux.HandleFunc("GET /v1/approvals/stream", u.auth(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		ch, unsub := u.tp.Approvals().Subscribe()
		defer unsub()
		flusher.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case apr := <-ch:
				b, _ := json.Marshal(apr)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
				flusher.Flush()
			}
		}
	}))
}

// Start binds toolplane.sock (0660) and serves until ctx is canceled.
func (u *ToolPlaneUDSServer) Start(ctx context.Context) error {
	if u.socketPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(u.socketPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(u.socketPath)
	ln, err := net.Listen("unix", u.socketPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(u.socketPath, 0o660)
	u.srv = &http.Server{Handler: u.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = u.srv.Shutdown(sCtx)
		_ = os.Remove(u.socketPath)
	}()
	if err := u.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
