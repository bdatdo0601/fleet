package server

import (
	"cmp"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/user"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func logEdgeAwareRequest(logW io.Writer, r *http.Request, fleet *core.Fleet, peerIP string, quiet bool) {
	if quiet {
		return
	}
	if sub := identitySubjectForLog(r, fleet); sub != "" {
		_, _ = fmt.Fprintf(logW, "%s (%s) %s %s\n", peerIP, sub, r.Method, redactedRequestURI(r.URL))
		return
	}
	_, _ = fmt.Fprintf(logW, "%s %s %s\n", peerIP, r.Method, redactedRequestURI(r.URL))
}

func identitySubjectForLog(r *http.Request, fleet *core.Fleet) string {
	if r == nil || fleet == nil {
		return ""
	}
	_, pub, err := auth.LoadIdentityKey(fleet.Root)
	if err != nil {
		return ""
	}
	claims, present, err := auth.VerifyIdentityHeader(r, pub, time.Now().UTC())
	if !present || err != nil {
		return ""
	}
	if claims.ActorType == "human" {
		return cmp.Or(claims.Email, claims.Sub)
	}
	return ""
}

func verifyHumanIdentity(r *http.Request, fleet *core.Fleet, caller *registry.Device, pub ed25519.PublicKey, now time.Time) (auth.IdentityClaims, bool) {
	claims, present, err := auth.VerifyIdentityHeader(r, pub, now)
	if !present || err != nil || claims.ActorType != "human" || strings.TrimSpace(claims.Sub) == "" {
		return auth.IdentityClaims{}, false
	}
	if caller != nil && strings.TrimSpace(caller.Name) != "" &&
		!strings.EqualFold(strings.TrimSpace(claims.Device.Name), strings.TrimSpace(caller.Name)) {
		return auth.IdentityClaims{}, false
	}
	if fleet != nil {
		if minEpoch := fleet.CurrentRevocationEpoch(); minEpoch > 0 && claims.RevocationEpoch < minEpoch {
			return auth.IdentityClaims{}, false
		}
	}
	return claims, true
}

var sensitiveCLIAdminPOSTPaths = map[string]bool{
	"/v1/approve":            true,
	"/v1/revoke":             true,
	"/v1/cert/renew":         true,
	"/v1/set-group":          true,
	"/v1/set-profile":        true,
	"/v1/set-tags":           true,
	"/v1/recover/approve":    true,
	"/v1/auth/ssh-cert":      true,
	"/v1/plugins/install":    true,
	"/v1/plugins/setup":      true,
	"/v1/plugins/update":     true,
	"/v1/assistant/op-token": true,
	"/v1/settings/hardening": true,
}

func isSensitiveCLIAdminMutation(r *http.Request) bool {
	if r == nil {
		return false
	}
	p := r.URL.Path
	if r.Method == http.MethodPost && sensitiveCLIAdminPOSTPaths[p] {
		return true
	}
	switch {
	case p == "/v1/auth/config" && r.Method == http.MethodPut,
		strings.HasPrefix(p, "/v1/plugins/") && strings.HasSuffix(p, "/config") && r.Method == http.MethodPut,
		strings.HasPrefix(p, "/v1/plugins/") && r.Method == http.MethodDelete,
		strings.HasPrefix(p, "/v1/assistant/permissions") && r.Method != http.MethodGet,
		strings.HasPrefix(p, "/v1/assistant/approvals/") && strings.HasSuffix(p, "/decide") && r.Method == http.MethodPost,
		strings.HasPrefix(p, "/v1/tools/approvals/") && strings.HasSuffix(p, "/decide") && r.Method == http.MethodPost,
		strings.HasPrefix(p, "/v1/tools/admin/") && r.Method != http.MethodGet && p != "/v1/tools/admin/simulate":
		return true
	}
	return false
}

func checkCLIAdminSession(r *http.Request, fleet *core.Fleet, caller *registry.Device, isLocal bool) (int, string, bool) {
	if r == nil || fleet == nil || isLocal || !isSensitiveCLIAdminMutation(r) {
		return 0, "", true
	}
	cfg, err := auth.LoadConfig(fleet.Root)
	if err != nil || !cfg.Enabled || !cfg.RequireCLIAdminSession {
		return 0, "", true
	}
	_, pub, kErr := auth.LoadIdentityKey(fleet.Root)
	if kErr != nil || len(pub) != ed25519.PublicKeySize {
		return http.StatusServiceUnavailable, "identity key unavailable for CLI admin session check", false
	}
	if _, ok := verifyHumanIdentity(r, fleet, caller, pub, time.Now().UTC()); ok {
		return 0, "", true
	}
	tok := strings.TrimSpace(r.Header.Get(auth.HeaderCLISession))
	if tok == "" {
		return http.StatusUnauthorized, "CLI admin session required; run 'fleet auth cli-login'", false
	}
	devName := ""
	if caller != nil {
		devName = caller.Name
	}
	if _, vErr := auth.VerifyCLISessionToken(tok, pub, devName, fleet.CurrentRevocationEpoch(), time.Now().UTC()); vErr != nil {
		return http.StatusUnauthorized, "invalid or expired CLI admin session: " + vErr.Error(), false
	}
	return 0, "", true
}

func requireHumanAdminEligible(fn func(http.ResponseWriter, *http.Request, *registry.Device) error) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		if !core.IsHumanAdminEligible(caller) {
			return &core.FleetError{Msg: "device is not eligible for human admin login", Status: http.StatusForbidden}
		}
		return fn(w, r, caller)
	}
}

func registerAuthRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	cliLoginStore := newCLILoginChallengeStore()
	mux.HandleFunc("GET /v1/auth/jwks", route(false, handleAuthJWKS(fleet)))
	mux.HandleFunc("GET /v1/auth/status", route(false, handleAuthStatus(fleet)))
	mux.HandleFunc("PUT /v1/auth/config", route(true, handlePutAuthConfig(fleet)))
	mux.HandleFunc("POST /v1/auth/cli-session", route(true, handlePostCLISession(fleet)))
	mux.HandleFunc("POST /v1/auth/cli-session/start", route(false, requireHumanAdminEligible(handleStartCLISession(fleet, cliLoginStore))))
	mux.HandleFunc("POST /v1/auth/cli-session/poll", route(false, requireHumanAdminEligible(handlePollCLISession(fleet, cliLoginStore))))
	mux.HandleFunc("GET /auth/cli-approve", route(false, requireHumanAdminEligible(handleCLIApprovePage(fleet, cliLoginStore))))
	mux.HandleFunc("POST /auth/cli-approve", route(false, requireHumanAdminEligible(handleCLIApproveSubmit(fleet, cliLoginStore))))
	mux.HandleFunc("POST /v1/auth/ssh-cert", route(true, handlePostSSHCert(fleet)))
	mux.HandleFunc("POST /v1/recover/approve", route(true, handlePostRecoverApprove(fleet)))
	registerEdgeStateRoutes(mux, fleet, route)
}

func handleAuthJWKS(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		_, pub, err := auth.EnsureIdentityKey(fleet.Root)
		if err != nil {
			return err
		}
		raw, err := auth.BuildJWKS(pub)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return nil
	}
}

type authPluginOverview struct {
	Name         string   `json:"name"`
	Subdomain    string   `json:"subdomain"`
	Exposure     string   `json:"exposure"`
	AuthMode     string   `json:"auth_mode"`
	CookieScope  string   `json:"cookie_scope"`
	Groups       []string `json:"groups,omitempty"`
	MachinePaths []string `json:"machine_paths,omitempty"`
	IssuerExempt bool     `json:"issuer_exempt,omitempty"`
}

func effectiveAuthConfigForOverview(p plugins.InstalledPlugin) *plugins.EdgeAuthConfig {
	if p.Manifest.Edge != nil && p.Manifest.Edge.Auth != nil {
		return p.Manifest.Edge.Auth
	}
	switch strings.ToLower(strings.TrimSpace(p.Manifest.Name)) {
	case plugins.PocketIDPluginName:
		return &plugins.EdgeAuthConfig{Mode: plugins.EdgeAuthModeNone, CookieScope: plugins.EdgeCookieScopeHost}
	case plugins.ObservabilityPluginName:
		if edge := plugins.BuiltinObservabilityManifest("").Edge; edge != nil {
			return edge.Auth
		}
	case plugins.SlackerPluginName:
		if edge := plugins.BuiltinSlackerManifest("").Edge; edge != nil {
			return edge.Auth
		}
	}
	return &plugins.EdgeAuthConfig{Mode: plugins.EdgeAuthModeSSO, CookieScope: plugins.EdgeCookieScopeHost}
}

func buildAuthPluginOverviews(stateDir, meshDomain, issuer string) []authPluginOverview {
	list, err := plugins.LoadAll(stateDir)
	if err != nil {
		return nil
	}
	issuerHost := ""
	if u, uErr := url.Parse(strings.TrimSpace(issuer)); uErr == nil {
		issuerHost = strings.ToLower(strings.TrimSpace(u.Hostname()))
	}
	out := make([]authPluginOverview, 0, len(list))
	for _, p := range list {
		if p.Manifest.Edge == nil || strings.TrimSpace(p.Manifest.Edge.Subdomain) == "" {
			continue
		}
		sub := strings.ToLower(strings.TrimSpace(p.Manifest.Edge.Subdomain))
		exp := cmp.Or(strings.ToLower(strings.TrimSpace(p.Manifest.Edge.Exposure)), plugins.EdgeExposureAdminOnly)
		effAuth := effectiveAuthConfigForOverview(p)
		mode := cmp.Or(strings.ToLower(strings.TrimSpace(effAuth.Mode)), plugins.EdgeAuthModeSSO)
		scope := cmp.Or(strings.ToLower(strings.TrimSpace(effAuth.CookieScope)), plugins.EdgeCookieScopeHost)
		fqdn := ""
		if meshDomain != "" {
			fqdn = sub + "." + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(meshDomain)), ".")
		}
		issuerExempt := strings.EqualFold(p.Manifest.Name, plugins.PocketIDPluginName) ||
			(issuerHost != "" && fqdn != "" && strings.EqualFold(fqdn, issuerHost))
		out = append(out, authPluginOverview{
			Name:         p.Manifest.Name,
			Subdomain:    sub,
			Exposure:     exp,
			AuthMode:     mode,
			CookieScope:  scope,
			Groups:       effAuth.Groups,
			MachinePaths: effAuth.MachinePaths,
			IssuerExempt: issuerExempt,
		})
	}
	return out
}

func handleAuthStatus(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		cfg, err := auth.LoadConfig(fleet.Root)
		if err != nil {
			return err
		}
		var jwksKid string
		var claims *auth.IdentityClaims
		if _, pub, kErr := auth.LoadIdentityKey(fleet.Root); kErr == nil {
			jwksKid = auth.KeyID(pub)
			if c, present, vErr := auth.VerifyIdentityHeader(r, pub, time.Now().UTC()); present && vErr == nil {
				claims = &c
			}
		}
		meshDomain := detectFleetDomain(fleet)
		callbackURL := ""
		if meshDomain != "" {
			callbackURL = "https://" + meshDomain + "/_fleet/auth/callback"
		}
		var activeDevices, revokedDevices int
		if devs, dErr := fleet.List(); dErr == nil {
			for _, d := range devs {
				if d.RevokedAt != nil && strings.TrimSpace(*d.RevokedAt) != "" {
					revokedDevices++
				} else {
					activeDevices++
				}
			}
		}
		sshCAPub := auth.LoadSSHCAPub(fleet.Root)
		writeJSON(w, http.StatusOK, map[string]any{
			"config":           cfg.Redact(),
			"jwks_kid":         jwksKid,
			"ssh_ca_pub":       sshCAPub,
			"has_ssh_ca":       sshCAPub != "",
			"revocation_epoch": fleet.CurrentRevocationEpoch(),
			"device":           caller.Name,
			"identity":         claims,
			"mesh_domain":      meshDomain,
			"callback_url":     callbackURL,
			"active_devices":   activeDevices,
			"revoked_devices":  revokedDevices,
			"plugins":          buildAuthPluginOverviews(fleet.Root, meshDomain, cfg.Issuer),
		})
		return nil
	}
}

func handlePutAuthConfig(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req auth.Config
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		cur, err := auth.LoadConfig(fleet.Root)
		if err != nil {
			return err
		}
		if strings.TrimSpace(req.ClientSecret) == "" && strings.TrimSpace(cur.ClientSecret) != "" && req.Enabled {
			req.ClientSecret = cur.ClientSecret
		}
		if req.Enabled {
			if _, _, kErr := auth.EnsureIdentityKey(fleet.Root); kErr != nil {
				return kErr
			}
			if _, sErr := auth.EnsureSessionKey(fleet.Root); sErr != nil {
				return sErr
			}
		}
		saved, err := auth.SaveConfig(fleet.Root, req)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		fleet.NotifyEdgeStateChanged()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"config": saved.Redact(),
		})
		return nil
	}
}

func clampCLISessionTTL(reqTTL, cfgTTL int) int {
	ttl := cmp.Or(reqTTL, cfgTTL, auth.DefaultCLIAdminSessionTTLMinutes)
	return min(max(ttl, 1), 480)
}

func handlePostCLISession(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			TTLMinutes int `json:"ttl_minutes"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.TTLMinutes < 0 {
			return &core.FleetError{Msg: "ttl_minutes must be non-negative", Status: http.StatusBadRequest}
		}
		_, isLocal, _, err := resolvePeerIP(r, fleet.EdgeToken)
		if err != nil {
			return err
		}
		cfg, _ := auth.LoadConfig(fleet.Root)
		if !cfg.Enabled && !isLocal {
			return &core.FleetError{Msg: "core edge auth is not enabled", Status: http.StatusBadRequest}
		}
		priv, pub, err := auth.EnsureIdentityKey(fleet.Root)
		if err != nil {
			return err
		}
		var sub string
		if isLocal {
			sub = cmp.Or(identitySubjectForLog(r, fleet), caller.Name)
		} else {
			claims, ok := verifyHumanIdentity(r, fleet, caller, pub, time.Now().UTC())
			if !ok {
				return &core.FleetError{
					Msg:    "human OIDC authentication required to issue a CLI admin session; run 'fleet auth cli-login'",
					Status: http.StatusUnauthorized,
				}
			}
			sub = cmp.Or(claims.Email, claims.Sub)
		}
		ttlMin := clampCLISessionTTL(req.TTLMinutes, cfg.CLIAdminSessionTTLMinutes)
		tok, exp, err := auth.SignCLISessionToken(priv, caller.Name, sub, fleet.CurrentRevocationEpoch(), time.Duration(ttlMin)*time.Minute, time.Now().UTC())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"token":            tok,
			"device":           caller.Name,
			"subject":          sub,
			"expires_at":       time.Unix(exp, 0).UTC().Format(time.RFC3339),
			"revocation_epoch": fleet.CurrentRevocationEpoch(),
		})
		return nil
	}
}

func handlePostSSHCert(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			PublicKey  string   `json:"public_key"`
			Principals []string `json:"principals"`
			Hours      int      `json:"hours"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		hadSSHCA := auth.LoadSSHCAPub(fleet.Root) != ""
		caSigner, _, err := auth.EnsureSSHCA(fleet.Root)
		if err != nil {
			return err
		}
		if !hadSSHCA {
			fleet.NotifySSHCAInitialized()
		}
		principals := req.Principals
		if len(principals) == 0 {
			if u, uErr := user.Current(); uErr == nil && u.Username != "" {
				principals = []string{u.Username}
			}
		}
		keyID := cmp.Or(identitySubjectForLog(r, fleet), caller.Name)
		cert, err := auth.SignSSHUserCert(caSigner, req.PublicKey, principals, keyID, req.Hours, time.Now().UTC())
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		if fleet.Events != nil {
			_, _, _ = fleet.Events.Publish(events.Event{
				Type:     "auth.ssh_cert_issued",
				Severity: "info",
				Source:   "infra",
				Subject:  caller.Name,
				Title:    "SSH user certificate issued for " + keyID,
				Summary:  "Principals: " + strings.Join(cert.Principals, ","),
				Payload: map[string]any{
					"device":       caller.Name,
					"key_id":       cert.KeyID,
					"principals":   cert.Principals,
					"valid_before": cert.ValidBefore,
				},
			})
		}
		var out map[string]any
		raw, _ := json.Marshal(cert)
		_ = json.Unmarshal(raw, &out)
		writeJSON(w, http.StatusOK, out)
		return nil
	}
}

func handlePostRecoverApprove(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req core.RecoverOpts
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.RecoverApprove(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}
