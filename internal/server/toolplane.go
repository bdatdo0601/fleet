package server

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/styleguide"
	"github.com/bdatdo0601/fleet/internal/toolplane"
)

func isVerifiedToolPlaneAdmin(r *http.Request, fleet *core.Fleet, c *registry.Device) bool {
	if c == nil || !core.IsAdmin(c) {
		return false
	}
	if fleet == nil || r == nil {
		return true
	}
	cfg, err := auth.LoadConfig(fleet.Root)
	if err != nil || !cfg.Enabled {
		return true
	}
	if fleet.AdminToken != "" && validAdminRequestToken(r, fleet.AdminToken) {
		return true
	}
	if _, pub, kErr := auth.LoadIdentityKey(fleet.Root); kErr == nil && len(pub) == ed25519.PublicKeySize {
		now := time.Now().UTC()
		if _, ok := verifyHumanIdentity(r, fleet, c, pub, now); ok {
			return true
		}
		if tok := strings.TrimSpace(r.Header.Get(auth.HeaderCLISession)); tok != "" {
			if _, vErr := auth.VerifyCLISessionToken(tok, pub, c.Name, fleet.CurrentRevocationEpoch(), now); vErr == nil {
				return true
			}
		}
	}
	return false
}

func principalFromRequest(r *http.Request, fleet *core.Fleet, c *registry.Device, sessionID, grant string) toolplane.Principal {
	if c == nil {
		return toolplane.Principal{Kind: toolplane.PrincipalSession, ID: "anonymous", Profile: "work"}
	}
	sid := strings.TrimSpace(sessionID)
	gr := strings.TrimSpace(grant)
	if sid != "" && !core.IsAdmin(c) && fleet != nil && fleet.Agents != nil {
		if sess, err := fleet.Agents.GetSession(sid); err == nil && sess.Device != "" && sess.Device != c.Name {
			sid = ""
		}
	}
	if sid == "" && gr == "" && isVerifiedToolPlaneAdmin(r, fleet, c) {
		return toolplane.Principal{
			Kind:      toolplane.PrincipalAdmin,
			ID:        c.Name,
			Device:    c.Name,
			Group:     c.Grp,
			Profile:   c.Profile,
			Tags:      c.Tags,
			TrustTier: "trusted",
			Source:    "ui",
		}
	}
	return toolplane.Principal{
		Kind:      toolplane.PrincipalSession,
		ID:        cmp.Or(sid, c.Name),
		Device:    c.Name,
		Group:     c.Grp,
		Profile:   c.Profile,
		Tags:      c.Tags,
		SessionID: sid,
		Grant:     gr,
		TrustTier: "trusted",
		Source:    "session",
	}
}

func principalFromDevice(c *registry.Device, sessionID, grant string) toolplane.Principal {
	return principalFromRequest(nil, nil, c, sessionID, grant)
}

// NodeBundleFromToolPlane builds a Cedar-filtered NodeBundleResult directly from Tool Plane (no assistant required).
func NodeBundleFromToolPlane(tp *toolplane.Service) NodeBundleFunc {
	return func(_ context.Context, tags []string, isPersonal bool) (NodeBundleResult, error) {
		if tp == nil {
			return NodeBundleResult{}, nil
		}
		profile := "work"
		if isPersonal {
			profile = "personal"
		}
		p := toolplane.Principal{
			Kind:      toolplane.PrincipalSession,
			ID:        "node-sync",
			Profile:   profile,
			Tags:      tags,
			TrustTier: "trusted",
		}
		packs := tp.ListPacks(p)
		skills := make([]agents.SkillBundle, 0, len(packs))
		for _, pk := range packs {
			skills = append(skills, agents.SkillBundle{
				Name:        pk.Slug,
				Description: pk.Description,
				Delivery:    "mcp",
				Repos:       pk.Repos,
				SHA256:      pk.SHA256,
			})
		}
		rawTools := tp.SearchTools(p, "", "", 100)
		tools := make([]agents.ToolCatalogEntry, 0, len(rawTools))
		for _, t := range rawTools {
			tools = append(tools, agents.ToolCatalogEntry{
				FullName:        t.ID,
				ServerName:      t.Pack,
				Category:        "mcp",
				Description:     t.Description,
				InputSchema:     t.InputSchema,
				RequireApproval: t.Effect == toolplane.EffectMutation,
			})
		}
		return NodeBundleResult{Skills: skills, Tools: tools}, nil
	}
}

func registerToolPlaneRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if tp == nil {
		return
	}
	registerToolPlaneStyleRoutes(mux, tp, route)
	registerToolPlaneCompatRoutes(mux, fleet, tp, route)
	registerToolPlanePackRoutes(mux, fleet, tp, route)
	registerToolPlaneApprovalRoutes(mux, fleet, tp, route)
}

func registerToolPlaneStyleRoutes(
	mux *http.ServeMux,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	// Standalone /v1/style-guide backed directly by fleet serve's Tool Plane vault (works without assistant).
	mux.HandleFunc("GET /v1/style-guide", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		v := tp.Vault()
		if v == nil {
			return &core.FleetError{Msg: "vault unavailable", Status: http.StatusServiceUnavailable}
		}
		_, content, err := v.ReadDirective("style")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, styleGuidePayload(content))
		return nil
	}))
	mux.HandleFunc("PUT /v1/style-guide", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v := tp.Vault()
		if v == nil {
			return &core.FleetError{Msg: "vault unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		norm, err := styleguide.Normalize(req.Content)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		if _, _, err := v.WriteDirective("style", norm, true); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, styleGuidePayload(norm))
		return nil
	}))

	// Compatibility routes for un-upgraded nodes calling legacy /v1/fleet/mcp/* endpoints.
}

func registerToolPlaneCompatRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/fleet/mcp/tools", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		p := principalFromRequest(r, fleet, c, r.URL.Query().Get("session_id"), r.URL.Query().Get("grant"))
		list := tp.SearchTools(p, "", "", 100)
		type toolDTO struct {
			FullName        string         `json:"full_name"`
			ServerName      string         `json:"server_name"`
			RemoteName      string         `json:"remote_name"`
			Description     string         `json:"description"`
			InputSchema     map[string]any `json:"input_schema,omitempty"`
			RequireApproval bool           `json:"require_approval"`
		}
		out := make([]toolDTO, 0, len(list))
		for _, t := range list {
			out = append(out, toolDTO{
				FullName:        t.ID,
				ServerName:      t.Pack,
				RemoteName:      t.Name,
				Description:     t.Description,
				InputSchema:     t.InputSchema,
				RequireApproval: t.Effect == toolplane.EffectMutation,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": out})
		return nil
	}))
	mux.HandleFunc("POST /v1/fleet/mcp/call", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Tool      string         `json:"tool"`
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		fullName := cmp.Or(req.Tool, req.Name)
		if fullName == "" {
			return &core.FleetError{Msg: "tool name is required", Status: http.StatusBadRequest}
		}
		p := toolplane.Principal{
			Kind:      toolplane.PrincipalSession,
			ID:        c.Name,
			Device:    c.Name,
			Group:     c.Grp,
			Profile:   c.Profile,
			Tags:      c.Tags,
			TrustTier: "trusted",
			Source:    "session",
		}
		res, err := tp.CallTool(r.Context(), p, fullName, req.Arguments)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return nil
	}))

	// Unified Skill Pack discovery & execution routes
}

func registerToolPlanePackRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/tools/packs", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		p := principalFromRequest(r, fleet, c, r.URL.Query().Get("session_id"), r.URL.Query().Get("grant"))
		writeJSON(w, http.StatusOK, map[string]any{"packs": tp.ListPacks(p)})
		return nil
	}))
	mux.HandleFunc("GET /v1/tools/packs/{slug}", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		p := principalFromRequest(r, fleet, c, r.URL.Query().Get("session_id"), r.URL.Query().Get("grant"))
		res, err := tp.ReadPack(p, r.PathValue("slug"), r.URL.Query().Get("file"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/search", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Query     string `json:"query"`
			Pack      string `json:"pack"`
			Limit     int    `json:"limit"`
			SessionID string `json:"session_id"`
			Grant     string `json:"grant"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p := principalFromRequest(r, fleet, c, req.SessionID, req.Grant)
		writeJSON(w, http.StatusOK, map[string]any{"tools": tp.SearchTools(p, req.Query, req.Pack, req.Limit)})
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/describe", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			IDs       []string `json:"ids"`
			SessionID string   `json:"session_id"`
			Grant     string   `json:"grant"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p := principalFromRequest(r, fleet, c, req.SessionID, req.Grant)
		writeJSON(w, http.StatusOK, map[string]any{"tools": tp.DescribeTools(p, req.IDs)})
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/call", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
			SessionID string         `json:"session_id"`
			Grant     string         `json:"grant"`
			WaitSec   int            `json:"wait_sec"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p := principalFromRequest(r, fleet, c, req.SessionID, req.Grant)
		res, err := tp.CallTool(r.Context(), p, req.Tool, req.Arguments)
		if err != nil {
			if aprErr, ok := errors.AsType[*toolplane.ApprovalRequiredError](err); ok && req.WaitSec > 0 {
				wait := min(time.Duration(req.WaitSec)*time.Second, 60*time.Second)
				dec, _, wErr := tp.Approvals().Wait(r.Context(), aprErr.Approval.ID, wait)
				if wErr == nil && dec.Status == "approved" {
					res, err = tp.ResumeRequest(r.Context(), p, dec.ID)
				} else if wErr == nil && dec.Status == "denied" {
					return &core.FleetError{Msg: "approval denied", Status: http.StatusForbidden}
				}
			}
		}
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/exec", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Lang       string `json:"lang"`
			Code       string `json:"code"`
			TimeoutSec int    `json:"timeout_sec"`
			SessionID  string `json:"session_id"`
			Grant      string `json:"grant"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p := principalFromRequest(r, fleet, c, req.SessionID, req.Grant)
		res, err := tp.ExecCode(r.Context(), p, req.Lang, req.Code, time.Duration(req.TimeoutSec)*time.Second)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/resume/{id}", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			SessionID string `json:"session_id"`
			Grant     string `json:"grant"`
		}
		if r.ContentLength > 0 {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		p := principalFromRequest(r, fleet, c, req.SessionID, req.Grant)
		res, err := tp.ResumeRequest(r.Context(), p, r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return nil
	}))

	// Unified HITL approvals & audit
}

func registerToolPlaneApprovalRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/tools/approvals", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, err := tp.Approvals().List(r.URL.Query().Get("status"), r.URL.Query().Get("channel_id"), limit)
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.Approval{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"approvals": items})
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/approvals/{id}/decide", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Status     string `json:"status"`
			Note       string `json:"note"`
			GrantScope string `json:"grant_scope"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		dec, err := tp.Approvals().Decide(r.PathValue("id"), req.Status, req.Note, c.Name, req.GrantScope)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, dec)
		return nil
	}))
	mux.HandleFunc("GET /v1/tools/audit", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, err := tp.Store().ListAudit(limit)
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.AuditEntry{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"audit": items})
		return nil
	}))

	// Static UI panel serving for Bundle Packs
	mux.HandleFunc("GET /tools/packs/{slug}/ui/", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		slug := toolplane.NormalizePackSlug(r.PathValue("slug"))
		rel := strings.TrimPrefix(r.URL.Path, "/tools/packs/"+slug+"/ui/")
		if rel == "" || !strings.Contains(rel, ".") {
			rel = "index.html"
		}
		clean := filepath.Clean(filepath.FromSlash(rel))
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return &core.FleetError{Msg: "invalid asset path", Status: http.StatusBadRequest}
		}
		uiRoot := filepath.Join(paths.ToolPlanePacksDir(fleet.Root), slug, "ui")
		uiRootReal, err := filepath.EvalSymlinks(uiRoot)
		if err != nil {
			return &core.FleetError{Msg: "ui asset not found", Status: http.StatusNotFound}
		}
		uiFile := filepath.Join(uiRootReal, clean)
		uiFileReal, err := filepath.EvalSymlinks(uiFile)
		if err != nil {
			return &core.FleetError{Msg: "ui asset not found", Status: http.StatusNotFound}
		}
		if uiFileReal != uiRootReal && !strings.HasPrefix(uiFileReal, strings.TrimSuffix(uiRootReal, string(filepath.Separator))+string(filepath.Separator)) {
			return &core.FleetError{Msg: "invalid asset path", Status: http.StatusForbidden}
		}
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts")
		http.ServeFile(w, r, uiFileReal)
		return nil
	}))

	registerToolPlaneAdminRoutes(mux, tp, route)
}
