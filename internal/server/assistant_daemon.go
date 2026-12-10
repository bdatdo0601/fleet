package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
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
	headerCallerTags    = "X-Fleet-Caller-Tags"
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
	var tags []string
	if rawTags := strings.TrimSpace(r.Header.Get(headerCallerTags)); rawTags != "" {
		for part := range strings.SplitSeq(rawTags, ",") {
			if t := strings.ToLower(strings.TrimSpace(part)); t != "" {
				tags = append(tags, t)
			}
		}
		if norm, err := registry.NormalizeDeviceTags(tags); err == nil {
			tags = norm
		}
	}
	if name == "" && group == "" && kind == "" && profile == "" {
		// Direct trusted socket connections without forwarded caller identity act as local admin.
		return &registry.Device{
			Name:    "local",
			Kind:    "lighthouse",
			Grp:     "admin",
			Profile: "personal",
			Tags:    tags,
		}
	}
	return &registry.Device{
		Name:    cmp.Or(name, "local"),
		Kind:    kind,
		Grp:     group,
		Profile: profile,
		Tags:    tags,
	}
}

func registerAssistantInternalRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /internal/v1/summary", route(true, internalSummaryHandler(eng)))
	mux.HandleFunc("GET /internal/v1/node-bundle", route(true, internalNodeBundleHandler(eng)))
	mux.HandleFunc("GET /internal/v1/slacker-bindings", route(true, internalSlackerBindingsHandler(eng)))
	mux.HandleFunc("GET /internal/v1/agent-notify-states", route(true, internalAgentNotifyStatesHandler(eng)))
	mux.HandleFunc("GET /internal/v1/approvals/{id}", route(true, internalGetApprovalHandler(eng)))
	mux.HandleFunc("POST /internal/v1/approvals/{id}/decide", route(true, internalDecideApprovalHandler(eng)))
	mux.HandleFunc("GET /internal/v1/grants", route(true, internalListGrantsHandler(eng)))
	mux.HandleFunc("DELETE /internal/v1/grants", route(true, internalRevokeGrantHandler(eng)))
	mux.HandleFunc("POST /internal/v1/event-trust/suggest", route(true, internalSuggestEventTrustHandler(eng)))
	mux.HandleFunc("POST /internal/v1/notify/progress", route(true, internalNotifyProgressHandler(eng)))
	mux.HandleFunc("POST /internal/v1/notify/attention", route(true, internalNotifyAttentionHandler(eng)))
	mux.HandleFunc("GET /internal/v1/inference-calls", route(true, internalInferenceCallsHandler(eng)))
	mux.HandleFunc("POST /internal/v1/plugins/reload", route(true, internalReloadPluginsHandler(eng)))
}

func internalReloadPluginsHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng != nil {
			if err := eng.ReloadPlugins(r.Context()); err != nil {
				return err
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func internalInferenceCallsHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng == nil {
			writeJSON(w, http.StatusOK, map[string]any{"calls": []any{}, "truncated": false})
			return nil
		}
		since := strings.TrimSpace(r.URL.Query().Get("since"))
		if since == "" {
			since = time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
		}
		limit := 50000
		if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
			if n, err := strconv.Atoi(rawLim); err == nil {
				limit = min(max(n, 1), 50000)
			}
		}
		calls, truncated, err := eng.ListInferenceCallsSince(since, limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"calls":     calls,
			"truncated": truncated,
		})
		return nil
	}
}

func internalSummaryHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, buildAssistantSummary(eng))
		return nil
	}
}

type nodeBundlePayload struct {
	Skills         []agents.SkillBundle      `json:"skills"`
	Tools          []agents.ToolCatalogEntry `json:"tools"`
	ExposedServers []string                  `json:"exposed_servers"`
}

const (
	maxNodeSkillBundleFiles = 32
	maxNodeSkillBundleBytes = 1024 * 1024
)

func parseCSVQuery(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if clean := strings.ToLower(strings.TrimSpace(part)); clean != "" && !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out
}

func skillBundleHash(b agents.SkillBundle) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\n", b.Name, b.Description, b.Delivery, b.Content)
	for _, f := range b.Files {
		_, _ = fmt.Fprintf(h, "%s\x00%t\x00%s\n", f.Path, f.Executable, f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func personalBuiltInCatalogTools(eng *assistant.Engine, isPersonal bool) []agents.ToolCatalogEntry {
	if !isPersonal {
		return nil
	}
	var out []agents.ToolCatalogEntry
	if eng.PersonalVaultExposed(isPersonal) {
		out = append(out,
			agents.ToolCatalogEntry{
				FullName:    "personal_vault_search",
				Category:    "personal",
				Description: "Search Obsidian vaults exposed to personal devices.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Search query terms."},
						"vault": map[string]any{"type": "string", "description": "Optional vault name ('all', 'agent', or mounted vault name)."},
						"limit": map[string]any{"type": "integer", "description": "Max results (default 20)."},
					},
					"required": []string{"query"},
				},
			},
			agents.ToolCatalogEntry{
				FullName:    "personal_vault_read",
				Category:    "personal",
				Description: "Read one Markdown note from an exposed Obsidian vault.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":  map[string]any{"type": "string", "description": "Relative Markdown note path."},
						"vault": map[string]any{"type": "string", "description": "Optional vault name (default: 'agent')."},
					},
					"required": []string{"path"},
				},
			},
			agents.ToolCatalogEntry{
				FullName:    "personal_vault_capture",
				Category:    "personal",
				Description: "Write or append a note inside an auto-writable directory (e.g. Inbox/ or Daily/) of an exposed Obsidian vault.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "Relative Markdown note path inside auto-write directory."},
						"content": map[string]any{"type": "string", "description": "Markdown content to write or append."},
						"vault":   map[string]any{"type": "string", "description": "Optional vault name (default: 'agent')."},
						"append":  map[string]any{"type": "boolean", "description": "Append instead of overwriting (default false)."},
					},
					"required": []string{"path", "content"},
				},
			},
		)
	}
	out = append(out, agents.ToolCatalogEntry{
		FullName:    "personal_user_location",
		Category:    "personal",
		Description: "Get the user's opt-in approximate current location, city/region, timezone, local time, and configured home airports.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	})
	return out
}

func internalNodeBundleHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		tags := parseCSVQuery(q.Get("tags"))
		isPersonal := strings.EqualFold(strings.TrimSpace(q.Get("personal")), "true") || q.Get("personal") == "1"

		out := nodeBundlePayload{
			Skills:         []agents.SkillBundle{},
			Tools:          []agents.ToolCatalogEntry{},
			ExposedServers: []string{},
		}
		if eng == nil {
			writeJSON(w, http.StatusOK, out)
			return nil
		}

		exposedSet := eng.ExposedMCPServerNames(tags, isPersonal)
		for srvName := range exposedSet {
			out.ExposedServers = append(out.ExposedServers, srvName)
		}
		slices.Sort(out.ExposedServers)

		cfgByName := make(map[string]assistant.MCPServerConfig)
		for _, srv := range eng.EffectiveMCPServers() {
			cfgByName[strings.ToLower(srv.Name)] = srv
		}

		if v, err := eng.Vault(); err == nil {
			if list, lErr := v.ListSkills(); lErr == nil {
				for _, meta := range list {
					matched, delivery := assistant.MatchSkillForNode(meta, tags)
					if !matched {
						continue
					}
					full, gErr := v.GetSkill(meta.Name)
					if gErr != nil {
						continue
					}
					var missing []string
					for _, reqSrv := range full.MCPServers {
						if !exposedSet[strings.ToLower(reqSrv)] {
							missing = append(missing, reqSrv)
						}
					}
					bundle := agents.SkillBundle{
						Name:            full.Name,
						Description:     full.Description,
						Delivery:        delivery,
						Repos:           full.FleetRepos,
						MCPServers:      full.MCPServers,
						LocalMCPServers: full.LocalMCPServers,
						MissingMCPs:     missing,
						Content:         full.Content,
					}
					totalBytes := len(full.Content)
					for _, rel := range full.Files {
						if len(bundle.Files)+1 >= maxNodeSkillBundleFiles {
							break
						}
						txt, fErr := v.ReadSkillFile(full.Name, rel)
						if fErr != nil || totalBytes+len(txt) > maxNodeSkillBundleBytes {
							continue
						}
						totalBytes += len(txt)
						execFlag := strings.HasPrefix(rel, "scripts/")
						if !execFlag {
							if _, fullPath, pErr := v.ResolveRel("_skills/" + full.Name + "/" + rel); pErr == nil {
								if fi, sErr := os.Stat(fullPath); sErr == nil && fi.Mode().Perm()&0o111 != 0 {
									execFlag = true
								}
							}
						}
						bundle.Files = append(bundle.Files, agents.SkillBundleFile{
							Path:       rel,
							Content:    txt,
							Executable: execFlag,
						})
					}
					bundle.SHA256 = skillBundleHash(bundle)
					out.Skills = append(out.Skills, bundle)
				}
			}
		}

		extTools := eng.ListFleetMCPTools(r.Context(), tags, isPersonal)
		for _, t := range extTools {
			srvCfg := cfgByName[strings.ToLower(t.ServerName)]
			out.Tools = append(out.Tools, agents.ToolCatalogEntry{
				FullName:        t.FullName,
				ServerName:      t.ServerName,
				Category:        "mcp",
				Description:     t.Description,
				InputSchema:     t.InputSchema,
				RequireApproval: t.RequireApproval,
				Repos:           srvCfg.FleetRepos,
				Tags:            srvCfg.FleetTags,
			})
		}
		out.Tools = append(out.Tools, personalBuiltInCatalogTools(eng, isPersonal)...)
		writeJSON(w, http.StatusOK, out)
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
	eng.SetPluginLoader(assistant.NewRemotePluginLoader(rpcClient))
	initCtx, initCancel := context.WithTimeout(ctx, 3*time.Second)
	_ = eng.ReloadPlugins(initCtx)
	initCancel()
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
