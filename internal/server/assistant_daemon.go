package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	headerCallerName    = "X-Fleet-Caller-Name"
	headerCallerGroup   = "X-Fleet-Caller-Group"
	headerCallerKind    = "X-Fleet-Caller-Kind"
	headerCallerProfile = "X-Fleet-Caller-Profile"
)

// AssistantDaemonOpts configures the standalone unprivileged assistant daemon (`fleet assistant serve`).
type AssistantDaemonOpts struct {
	StateRoot      string
	SocketPath     string
	SocketGroup    string
	FleetRPCSocket string
	RPCTokenPath   string
	RPCToken       string
	Quiet          bool
}

// NewAssistantDaemonHandler mounts assistant, personal, style, and internal owner-bridge routes
// directly over an *assistant.Engine for the isolated assistant daemon and integration tests.
func NewAssistantDaemonHandler(eng *assistant.Engine, quiet bool) http.Handler {
	mux := http.NewServeMux()
	route := makeAssistantDaemonRoute(quiet)

	registerAssistantRoutes(mux, eng, route)
	registerPersonalRoutes(mux, eng, route)
	registerStyleRoutes(mux, eng, route)
	registerAssistantInternalRoutes(mux, eng, route)
	return mux
}

func makeAssistantDaemonRoute(quiet bool) func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
	return func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			caller := callerFromProxyHeaders(r)
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin required", "status": http.StatusForbidden})
				return
			}
			if err := fn(w, r, caller); err != nil {
				handleError(w, r, err, quiet)
			}
		}
	}
}

func callerFromProxyHeaders(r *http.Request) *registry.Device {
	name := strings.TrimSpace(r.Header.Get(headerCallerName))
	group := strings.TrimSpace(r.Header.Get(headerCallerGroup))
	kind := strings.TrimSpace(r.Header.Get(headerCallerKind))
	profile := strings.TrimSpace(r.Header.Get(headerCallerProfile))
	if name == "" && group == "" && kind == "" && profile == "" {
		// Direct trusted socket connections without forwarded caller identity act as local admin.
		return &registry.Device{
			Name:    "local",
			Kind:    "lighthouse",
			Grp:     "admin",
			Profile: "personal",
		}
	}
	return &registry.Device{
		Name:    cmp.Or(name, "local"),
		Kind:    kind,
		Grp:     group,
		Profile: profile,
	}
}

func registerAssistantInternalRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /internal/v1/summary", route(true, internalSummaryHandler(eng)))
	mux.HandleFunc("GET /internal/v1/synced-skills", route(true, internalSyncedSkillsHandler(eng)))
	mux.HandleFunc("GET /internal/v1/slacker-bindings", route(true, internalSlackerBindingsHandler(eng)))
	mux.HandleFunc("GET /internal/v1/agent-notify-states", route(true, internalAgentNotifyStatesHandler(eng)))
	mux.HandleFunc("GET /internal/v1/approvals/{id}", route(true, internalGetApprovalHandler(eng)))
	mux.HandleFunc("POST /internal/v1/approvals/{id}/decide", route(true, internalDecideApprovalHandler(eng)))
	mux.HandleFunc("GET /internal/v1/grants", route(true, internalListGrantsHandler(eng)))
	mux.HandleFunc("DELETE /internal/v1/grants", route(true, internalRevokeGrantHandler(eng)))
	mux.HandleFunc("POST /internal/v1/event-trust/suggest", route(true, internalSuggestEventTrustHandler(eng)))
	mux.HandleFunc("POST /internal/v1/notify/progress", route(true, internalNotifyProgressHandler(eng)))
	mux.HandleFunc("POST /internal/v1/notify/attention", route(true, internalNotifyAttentionHandler(eng)))
}

func internalSummaryHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, buildAssistantSummary(eng))
		return nil
	}
}

func internalSyncedSkillsHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		out := []core.SyncedSkill{}
		if eng != nil {
			if v, err := eng.Vault(); err == nil {
				if list, lErr := v.ListSkills(); lErr == nil {
					for _, meta := range list {
						if !meta.SyncToFleet {
							continue
						}
						if full, gErr := v.GetSkill(meta.Name); gErr == nil {
							out = append(out, core.SyncedSkill{Name: full.Name, Content: full.Content})
						}
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"skills": out})
		return nil
	}
}

func internalSlackerBindingsHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		out := []assistant.TopicBinding{}
		if eng != nil {
			if b := eng.ActiveSlackBindings(); b != nil {
				out = b
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"bindings": out})
		return nil
	}
}

func internalAgentNotifyStatesHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		var states []string
		if eng != nil {
			states = eng.ConfigView().Events.Proactive.AgentNotifyStates
		}
		writeJSON(w, http.StatusOK, map[string]any{"states": states})
		return nil
	}
}

func internalGetApprovalHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		apr, err := eng.Store().GetApproval(r.PathValue("id"))
		if err != nil {
			return err
		}
		if apr == nil {
			return &core.FleetError{Msg: "approval not found", Status: http.StatusNotFound}
		}
		writeJSON(w, http.StatusOK, map[string]any{"approval": apr})
		return nil
	}
}

func internalDecideApprovalHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Decision       string `json:"decision"`
			Approve        *bool  `json:"approve"`
			Scope          string `json:"scope"`
			Note           string `json:"note"`
			ApprovalTicket string `json:"approval_ticket"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		dec := strings.ToLower(strings.TrimSpace(req.Decision))
		if dec == "" && req.Approve != nil {
			if *req.Approve {
				dec = "approve"
			} else {
				dec = "deny"
			}
		}
		if dec != "approve" && dec != "deny" && dec != "approved" && dec != "denied" {
			return &core.FleetError{Msg: "decision must be approve or deny", Status: http.StatusBadRequest}
		}
		apr, err := eng.DecideApprovalWithTicket(r.PathValue("id"), dec == "approve" || dec == "approved", req.Scope, req.Note, req.ApprovalTicket)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"approval": apr})
		return nil
	}
}

func internalListGrantsHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		out := []assistant.AuthGrant{}
		if eng != nil {
			if chs, err := eng.Store().ListChannels(); err == nil {
				for _, ch := range chs {
					out = append(out, eng.ListActiveAuthGrants(ch.ID)...)
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"grants": out})
		return nil
	}
}

func internalRevokeGrantHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		q := r.URL.Query()
		if err := eng.RevokeAuthGrant(q.Get("channel"), q.Get("topic_id"), q.Get("domain"), "revoked"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func internalSuggestEventTrustHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Categories []events.ObservedEventCategory `json:"categories"`
			Rules      []assistant.EventTrustRule     `json:"rules"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		suggestions, err := eng.SuggestEventTrust(r.Context(), req.Categories, req.Rules)
		if err != nil {
			return err
		}
		if suggestions == nil {
			suggestions = []assistant.EventTrustSuggestion{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"suggestions": suggestions})
		return nil
	}
}

func internalNotifyProgressHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng != nil {
			var payload any
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil && payload != nil {
				eng.PublishSessionProgress(payload)
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func internalNotifyAttentionHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng != nil {
			var req struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
				State     string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			eng.PublishAttentionUpdated(req.Kind, req.SessionID, req.State)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

// ServeAssistant runs the unprivileged `fleet assistant serve` HTTP server over a Unix socket,
// backing assistant.Engine against the owner daemon's fleet-rpc.sock.
func ServeAssistant(ctx context.Context, opts AssistantDaemonOpts) error {
	if strings.TrimSpace(opts.StateRoot) == "" {
		opts.StateRoot = paths.AssistantStateDirForUser("")
	}
	runDir := paths.AssistantRunDir()
	opts.SocketPath = cmp.Or(strings.TrimSpace(opts.SocketPath), paths.AssistantSocketPath(runDir))
	opts.SocketGroup = cmp.Or(strings.TrimSpace(opts.SocketGroup), paths.DefaultAssistantGroup)
	opts.FleetRPCSocket = cmp.Or(strings.TrimSpace(opts.FleetRPCSocket), paths.FleetRPCSocketPath(runDir))
	opts.RPCTokenPath = cmp.Or(strings.TrimSpace(opts.RPCTokenPath), paths.AssistantRPCTokenPath(opts.StateRoot))

	tok := strings.TrimSpace(opts.RPCToken)
	if tok == "" {
		var err error
		tok, err = assistant.LoadRPCToken(opts.RPCTokenPath)
		if err != nil {
			return fmt.Errorf("load assistant rpc token (%s): %w", opts.RPCTokenPath, err)
		}
	}

	rpcClient := assistant.NewFleetRPCClient(opts.FleetRPCSocket, tok)
	remoteDeps := assistant.NewRemoteFleetDeps(rpcClient)
	defer remoteDeps.Close()

	dbPath := filepath.Join(opts.StateRoot, "assistant.db")
	cfgPath := filepath.Join(opts.StateRoot, "assistant.json")
	vaultDir := filepath.Join(opts.StateRoot, "assistant-vault")
	eng, err := assistant.Open(dbPath, cfgPath, vaultDir, remoteDeps)
	if err != nil {
		return fmt.Errorf("open assistant engine: %w", err)
	}
	defer func() { _ = eng.Close() }() //nolint:contextcheck // Close creates its own bounded shutdown context
	eng.SetUserSpaceMode(true)
	eng.SetHostExecRunner(assistant.NewRemoteHostExecRunner(rpcClient))
	eng.SetOPReader(assistant.NewRemoteOPReader(rpcClient))
	eng.SetOPClient(assistant.NewRemoteOPClient(rpcClient))
	eng.Probes.CheckOP = assistant.RemoteOPChecker(rpcClient)
	eng.Probes.ListVaults = assistant.RemoteOPVaultLister(rpcClient)
	eng.Probes.FindOB = assistant.RemoteOBFinder(rpcClient)               //nolint:contextcheck // DoctorProbes callbacks lack context and bound their own 2s timeouts
	eng.Probes.OBRunningFor = assistant.RemoteOBRunningChecker(rpcClient) //nolint:contextcheck // DoctorProbes callbacks lack context and bound their own 2s timeouts
	eng.SetTrustedDeviceFunc(remoteDeps.IsTrustedDevice)
	if sb := eng.Sandbox(); sb != nil {
		sb.SetPaths(opts.StateRoot, opts.FleetRPCSocket)
	}

	eng.Start(ctx)
	defer eng.Stop() //nolint:contextcheck // Stop creates its own bounded MCP shutdown context

	if err := os.MkdirAll(filepath.Dir(opts.SocketPath), 0o750); err != nil {
		return fmt.Errorf("create assistant socket dir: %w", err)
	}
	_ = os.Remove(opts.SocketPath)
	ln, err := net.Listen("unix", opts.SocketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", opts.SocketPath, err)
	}
	defer func() { _ = os.Remove(opts.SocketPath) }()

	if err := os.Chmod(opts.SocketPath, 0o660); err != nil && !opts.Quiet {
		log.Printf("assistant: chmod socket %s: %v", opts.SocketPath, err)
	}
	if opts.SocketGroup != "" {
		if grp, gErr := user.LookupGroup(opts.SocketGroup); gErr == nil {
			if gid, pErr := strconv.Atoi(grp.Gid); pErr == nil && gid != os.Getgid() {
				_ = os.Chown(opts.SocketPath, -1, gid)
			}
		}
	}

	srv := &http.Server{
		Handler:           NewAssistantDaemonHandler(eng, opts.Quiet), //nolint:contextcheck // HTTP handlers derive request contexts from incoming *http.Request
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if !opts.Quiet {
		log.Printf("fleet assistant listening on unix://%s (state=%s)", opts.SocketPath, opts.StateRoot)
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
