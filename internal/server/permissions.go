package server

import (
	"cmp"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
)

var ownerPolicyMu sync.Mutex

type permissionContext struct {
	policyDir     string
	stateRoot     string
	ownerHome     string
	assistantUser string
	acl           *system.ACLManager
}

func resolvePermissionContext(fleet *core.Fleet, bridge *AssistantBridge) permissionContext {
	var stateRoot, policyDir, ownerHome, assistantUser string
	var acl *system.ACLManager
	if fleet != nil {
		stateRoot = fleet.Root
	}
	if bridge != nil {
		policyDir = bridge.PolicyDir
		ownerHome = bridge.OwnerHome
		assistantUser = bridge.AssistantUser
		acl = bridge.ACL
	}
	policyDir = cmp.Or(strings.TrimSpace(policyDir), stateRoot)
	ownerHome = cmp.Or(strings.TrimSpace(ownerHome), paths.HomeForUser(""))
	assistantUser = cmp.Or(strings.TrimSpace(assistantUser), paths.DefaultAssistantUser)
	if acl == nil {
		acl = system.NewACLManager()
	}
	return permissionContext{
		policyDir:     policyDir,
		stateRoot:     stateRoot,
		ownerHome:     ownerHome,
		assistantUser: assistantUser,
		acl:           acl,
	}
}

func registerPermissionsRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/permissions", route(true, handleGetPermissions(fleet, bridge)))
	mux.HandleFunc("PUT /v1/assistant/permissions/event-trust", route(true, handlePutEventTrust(fleet, bridge)))
	mux.HandleFunc("DELETE /v1/assistant/permissions/event-trust", route(true, handleDeleteEventTrust(fleet, bridge)))
	mux.HandleFunc("POST /v1/assistant/permissions/event-trust/suggest", route(true, handleSuggestEventTrust(fleet, bridge)))
	mux.HandleFunc("POST /v1/assistant/permissions/paths", route(true, handlePostPathACL(fleet, bridge)))
	mux.HandleFunc("DELETE /v1/assistant/permissions/paths", route(true, handleDeletePathACL(fleet, bridge)))
	mux.HandleFunc("DELETE /v1/assistant/permissions/grants", route(true, handleDeletePermissionGrant(bridge)))
	mux.HandleFunc("PUT /v1/assistant/permissions/untrusted-network", route(true, handlePutUntrustedNetwork(fleet, bridge)))
	mux.HandleFunc("PUT /v1/assistant/permissions/owner-host-exec", route(true, handlePutOwnerHostExec(fleet, bridge)))
}

func loadPolicyStrict(policyDir string) (assistant.OwnerPolicy, error) {
	pol, err := assistant.LoadOwnerPolicy(policyDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return assistant.DefaultOwnerPolicy(), nil
		}
		return assistant.OwnerPolicy{}, &core.FleetError{
			Msg:    "failed to load owner policy: " + err.Error(),
			Status: http.StatusInternalServerError,
		}
	}
	return pol, nil
}

func readOwnerPolicy(policyDir string) (assistant.OwnerPolicy, error) {
	ownerPolicyMu.Lock()
	defer ownerPolicyMu.Unlock()
	return loadPolicyStrict(policyDir)
}

func updateOwnerPolicy(policyDir string, fn func(*assistant.OwnerPolicy) error) (assistant.OwnerPolicy, error) {
	ownerPolicyMu.Lock()
	defer ownerPolicyMu.Unlock()
	pol, err := loadPolicyStrict(policyDir)
	if err != nil {
		return assistant.OwnerPolicy{}, err
	}
	if err := fn(&pol); err != nil {
		return assistant.OwnerPolicy{}, err
	}
	if err := assistant.SaveOwnerPolicy(policyDir, pol); err != nil {
		return assistant.OwnerPolicy{}, err
	}
	return pol, nil
}

func handleGetPermissions(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		pol, err := readOwnerPolicy(pctx.policyDir)
		if err != nil {
			return err
		}

		var observed []events.ObservedEventCategory
		if fleet != nil && fleet.Events != nil {
			observed, _ = fleet.Events.ObservedEventCategories(500)
		}
		if observed == nil {
			observed = []events.ObservedEventCategory{}
		}

		var trustedFn func(string) bool
		if fleet != nil {
			trustedFn = fleet.IsTrustedAdminDevice
		}
		obsOut := assistant.BuildEventTrustView(observed, pol.EventTrust, trustedFn)

		type pathStatus struct {
			assistant.POSIXPathGrant
			Entries []system.ACLEntry `json:"entries,omitempty"`
			Error   string            `json:"error,omitempty"`
		}
		pathOut := make([]pathStatus, 0, len(pol.PathGrants))
		for _, g := range pol.PathGrants {
			ps := pathStatus{POSIXPathGrant: g}
			if entries, iErr := pctx.acl.InspectPathACL(r.Context(), pctx.assistantUser, g.Path); iErr == nil {
				ps.Entries = entries
			} else {
				ps.Error = iErr.Error()
			}
			pathOut = append(pathOut, ps)
		}

		activeGrants := []assistant.AuthGrant{}
		if bridge != nil {
			if grants, gErr := bridge.ListGrants(r.Context()); gErr == nil && grants != nil {
				activeGrants = grants
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"owner_policy":            pol,
			"observed_events":         obsOut,
			"path_statuses":           pathOut,
			"active_grants":           activeGrants,
			"assistant_user":          pctx.assistantUser,
			"untrusted_allow_network": pol.UntrustedAllowNetwork,
			"owner_host_exec":         pol.Capabilities.OwnerHostExec,
		})
		return nil
	}
}

func handlePutEventTrust(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		var req assistant.EventTrustRule
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		req.Source = strings.TrimSpace(req.Source)
		req.Type = cmp.Or(strings.TrimSpace(req.Type), "*")
		req.Actor = strings.TrimSpace(req.Actor)
		req.Trust = strings.ToLower(strings.TrimSpace(req.Trust))
		req.Note = strings.TrimSpace(req.Note)
		if req.Source == "" {
			return &core.FleetError{Msg: "source is required", Status: http.StatusBadRequest}
		}
		if req.Trust != "trusted" && req.Trust != "untrusted" {
			return &core.FleetError{Msg: "trust must be trusted or untrusted", Status: http.StatusBadRequest}
		}

		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.EventTrust = assistant.UpsertEventTrustRule(pol.EventTrust, req, false)
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "owner_policy": pol})
		return nil
	}
}

func handleDeleteEventTrust(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		q := r.URL.Query()
		source := strings.TrimSpace(q.Get("source"))
		evType := strings.TrimSpace(q.Get("type"))
		actor := strings.TrimSpace(q.Get("actor"))
		if source == "" && evType == "" && actor == "" && r.ContentLength > 0 {
			var body assistant.EventTrustRule
			if err := readJSONBody(w, r, &body); err != nil {
				return err
			}
			source = strings.TrimSpace(body.Source)
			evType = strings.TrimSpace(body.Type)
			actor = strings.TrimSpace(body.Actor)
		}
		if source == "" {
			return &core.FleetError{Msg: "source is required", Status: http.StatusBadRequest}
		}

		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.EventTrust = assistant.UpsertEventTrustRule(pol.EventTrust, assistant.EventTrustRule{
				Source: source,
				Type:   cmp.Or(evType, "*"),
				Actor:  actor,
			}, true)
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "owner_policy": pol})
		return nil
	}
}

func handleSuggestEventTrust(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if bridge == nil {
			return &core.FleetError{Msg: "assistant daemon unavailable", Status: http.StatusServiceUnavailable}
		}
		pctx := resolvePermissionContext(fleet, bridge)
		pol, err := readOwnerPolicy(pctx.policyDir)
		if err != nil {
			return err
		}
		var observed []events.ObservedEventCategory
		if fleet != nil && fleet.Events != nil {
			var err error
			observed, err = fleet.Events.ObservedEventCategories(500)
			if err != nil {
				return err
			}
		}
		suggestions, err := bridge.SuggestEventTrust(r.Context(), observed, pol.EventTrust)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"suggestions": suggestions})
		return nil
	}
}

func handlePostPathACL(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		var req struct {
			Path   string `json:"path"`
			Mode   string `json:"mode"`
			Reason string `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		mode := strings.ToLower(strings.TrimSpace(cmp.Or(req.Mode, system.ACLModeReadOnly)))
		target, err := pctx.acl.GrantPathACL(r.Context(), pctx.assistantUser, pctx.ownerHome, pctx.stateRoot, req.Path, mode)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		grant := assistant.POSIXPathGrant{
			Path:      target,
			Mode:      mode,
			Reason:    strings.TrimSpace(req.Reason),
			GrantedAt: time.Now().UTC().Format(time.RFC3339),
			GrantedBy: "web",
		}
		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.PathGrants = upsertPOSIXGrant(pol.PathGrants, grant)
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "grant": grant, "owner_policy": pol})
		return nil
	}
}

func handleDeletePathACL(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
		if rawPath == "" && r.ContentLength > 0 {
			var body struct {
				Path string `json:"path"`
			}
			if err := readJSONBody(w, r, &body); err != nil {
				return err
			}
			rawPath = strings.TrimSpace(body.Path)
		}
		if rawPath == "" {
			return &core.FleetError{Msg: "path is required", Status: http.StatusBadRequest}
		}
		targetPath := rawPath
		if strings.HasPrefix(targetPath, "~/") && pctx.ownerHome != "" {
			targetPath = filepath.Join(pctx.ownerHome, strings.TrimPrefix(targetPath, "~/"))
		}
		targetPath = filepath.Clean(targetPath)
		resolved := targetPath
		if rPath, sErr := filepath.EvalSymlinks(targetPath); sErr == nil && rPath != "" {
			resolved = rPath
		}
		if err := pctx.acl.RevokePathACL(r.Context(), pctx.assistantUser, resolved); err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.PathGrants = deletePOSIXGrant(pol.PathGrants, resolved, rawPath)
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "owner_policy": pol})
		return nil
	}
}

func handleDeletePermissionGrant(bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if bridge == nil {
			return &core.FleetError{Msg: "assistant daemon unavailable", Status: http.StatusServiceUnavailable}
		}
		q := r.URL.Query()
		if err := bridge.RevokeGrant(r.Context(), q.Get("channel"), q.Get("topic_id"), q.Get("domain")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func handlePutUntrustedNetwork(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		var req struct {
			Allow                 *bool `json:"allow"`
			UntrustedAllowNetwork *bool `json:"untrusted_allow_network"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		valPtr := req.Allow
		if valPtr == nil {
			valPtr = req.UntrustedAllowNetwork
		}
		if valPtr == nil {
			return &core.FleetError{Msg: "allow boolean is required", Status: http.StatusBadRequest}
		}
		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.UntrustedAllowNetwork = *valPtr
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                      true,
			"untrusted_allow_network": pol.UntrustedAllowNetwork,
			"owner_policy":            pol,
		})
		return nil
	}
}

// handlePutOwnerHostExec toggles capabilities.owner_host_exec, which gates `fleet-assistant` host_exec over fleet-rpc.sock.
// Each host_exec call still needs a once-only HITL approval and a signed approval ticket.
func handlePutOwnerHostExec(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pctx := resolvePermissionContext(fleet, bridge)
		var req struct {
			Allow *bool `json:"allow"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Allow == nil {
			return &core.FleetError{Msg: "allow boolean is required", Status: http.StatusBadRequest}
		}
		pol, err := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
			pol.Capabilities.OwnerHostExec = *req.Allow
			return nil
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"owner_host_exec": pol.Capabilities.OwnerHostExec,
			"owner_policy":    pol,
		})
		return nil
	}
}

func deletePOSIXGrant(grants []assistant.POSIXPathGrant, resolved, raw string) []assistant.POSIXPathGrant {
	cleanResolved := filepath.Clean(resolved)
	cleanRaw := filepath.Clean(raw)
	out := make([]assistant.POSIXPathGrant, 0, len(grants))
	for _, g := range grants {
		cp := filepath.Clean(g.Path)
		if cp == cleanResolved || cp == cleanRaw {
			continue
		}
		out = append(out, g)
	}
	return out
}
