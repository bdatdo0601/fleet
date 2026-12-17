package assistant

import (
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func copyMCPOAuthConfig(o *MCPOAuthConfig) *MCPOAuthConfig {
	if o == nil {
		return nil
	}
	cp := *o
	if len(o.Scopes) > 0 {
		cp.Scopes = append([]string(nil), o.Scopes...)
	}
	if len(o.ExtraAuthParams) > 0 {
		cp.ExtraAuthParams = make(map[string]string, len(o.ExtraAuthParams))
		maps.Copy(cp.ExtraAuthParams, o.ExtraAuthParams)
	}
	return &cp
}

func redactMCPServers(servers []MCPServerConfig) []MCPServerConfig {
	out := make([]MCPServerConfig, 0, len(servers))
	for _, srv := range servers {
		copySrv := srv
		if len(srv.Env) > 0 {
			copySrv.Env = make(map[string]string, len(srv.Env))
			for k, v := range srv.Env {
				copySrv.Env[k] = maskSecret(v)
			}
		}
		if len(srv.Headers) > 0 {
			copySrv.Headers = make(map[string]string, len(srv.Headers))
			for k, v := range srv.Headers {
				copySrv.Headers[k] = maskSecret(v)
			}
		}
		if srv.OAuth != nil {
			copySrv.OAuth = copyMCPOAuthConfig(srv.OAuth)
			if copySrv.OAuth.ClientSecret != "" {
				copySrv.OAuth.ClientSecret = maskSecret(copySrv.OAuth.ClientSecret)
			}
		}
		out = append(out, copySrv)
	}
	return out
}

func isGoogleAPIHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com")
}

func normalizeMCPOAuthConfig(o *MCPOAuthConfig, serverURL string) *MCPOAuthConfig {
	if o == nil {
		return nil
	}
	cp := &MCPOAuthConfig{
		Enabled:           o.Enabled,
		Provider:          strings.ToLower(strings.TrimSpace(o.Provider)),
		AuthURL:           strings.TrimSpace(o.AuthURL),
		TokenURL:          strings.TrimSpace(o.TokenURL),
		ClientID:          strings.TrimSpace(o.ClientID),
		ClientIDOPRef:     strings.TrimSpace(o.ClientIDOPRef),
		ClientSecret:      strings.TrimSpace(o.ClientSecret),
		ClientSecretOPRef: strings.TrimSpace(o.ClientSecretOPRef),
		RefreshTokenOPRef: strings.TrimSpace(o.RefreshTokenOPRef),
		RedirectURI:       strings.TrimSpace(o.RedirectURI),
	}
	if len(o.Scopes) > 0 {
		seen := make(map[string]struct{}, len(o.Scopes))
		scopes := make([]string, 0, len(o.Scopes))
		for _, raw := range o.Scopes {
			for part := range strings.FieldsSeq(raw) {
				if _, ok := seen[part]; ok {
					continue
				}
				seen[part] = struct{}{}
				scopes = append(scopes, part)
			}
		}
		cp.Scopes = scopes
	}
	if len(o.ExtraAuthParams) > 0 {
		clean := make(map[string]string, len(o.ExtraAuthParams))
		for k, v := range o.ExtraAuthParams {
			ck := strings.TrimSpace(k)
			cv := strings.TrimSpace(v)
			if ck != "" && cv != "" {
				clean[ck] = cv
			}
		}
		if len(clean) > 0 {
			cp.ExtraAuthParams = clean
		}
	}
	if cp.Enabled && cp.Provider == "" && cp.AuthURL == "" && cp.TokenURL == "" && isGoogleAPIHost(serverURL) {
		cp.Provider = "google"
	}
	return cp
}

// NormalizeMCPLoadMode returns MCPLoadModeOnDemand if configured, else MCPLoadModeDefault.
func NormalizeMCPLoadMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), MCPLoadModeOnDemand) {
		return MCPLoadModeOnDemand
	}
	return MCPLoadModeDefault
}

// NormalizeMCPServerConfig cleans fields and defaults transport on an MCPServerConfig.
func normalizeRepoHints(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, r := range raw {
		clean := strings.ToLower(strings.TrimSpace(r))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	slices.Sort(out)
	return out
}

// NormalizeMCPServerConfig normalizes transport, exposure, tags, and OAuth defaults on MCPServerConfig.
func NormalizeMCPServerConfig(srv MCPServerConfig) MCPServerConfig {
	srv.Name = strings.ToLower(strings.TrimSpace(srv.Name))
	srv.Command = strings.TrimSpace(srv.Command)
	srv.URL = strings.TrimSpace(srv.URL)
	srv.Exposure = NormalizeExposure(srv.Exposure)
	if normTags, err := registry.NormalizeDeviceTags(srv.FleetTags); err == nil {
		srv.FleetTags = normTags
	}
	srv.FleetRepos = normalizeRepoHints(srv.FleetRepos)
	srv.LoadMode = strings.ToLower(strings.TrimSpace(srv.LoadMode))
	if srv.LoadMode == "" {
		srv.LoadMode = MCPLoadModeDefault
	}
	srv.ApprovalPolicy = strings.ToLower(strings.TrimSpace(srv.ApprovalPolicy))
	tr := strings.ToLower(strings.TrimSpace(srv.Transport))
	if tr == "sse" || tr == "http" || tr == "streamable-http" || tr == "streamable_http" || (tr == "" && srv.URL != "") {
		srv.Transport = "http"
	} else {
		srv.Transport = "stdio"
	}
	srv.OAuth = normalizeMCPOAuthConfig(srv.OAuth, srv.URL)
	return srv
}

func loadPluginManifests(stateDir string) []plugins.Manifest {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	installed, err := plugins.LoadAll(stateDir)
	if err != nil || len(installed) == 0 {
		return nil
	}
	manifests := make([]plugins.Manifest, 0, len(installed))
	for _, p := range installed {
		manifests = append(manifests, p.Manifest)
	}
	return manifests
}

// MergePluginMCPServers appends enabled MCPServerConfig entries from installed plugins under stateDir
// without overwriting any explicitly configured MCP server of the same name.
func MergePluginMCPServers(servers []MCPServerConfig, stateDir string) []MCPServerConfig {
	return MergePluginManifestMCPServers(servers, loadPluginManifests(stateDir))
}

func normalizeMCPServers(servers []MCPServerConfig) []MCPServerConfig {
	if servers == nil {
		return nil
	}
	out := make([]MCPServerConfig, 0, len(servers))
	for _, s := range servers {
		out = append(out, NormalizeMCPServerConfig(s))
	}
	return out
}

var blockedSelfSetupShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true,
	"csh": true, "tcsh": true, "ksh": true, "osascript": true,
	"python": true, "python3": true, "node": true, "ruby": true,
	"perl": true, "php": true, "lua": true, "env": true,
	"awk": true, "open": true, "curl": true, "wget": true,
}

func looksLikeSecretKey(k string) bool {
	up := strings.ToUpper(strings.TrimSpace(k))
	for _, marker := range []string{"TOKEN", "SECRET", "KEY", "PASSWORD", "AUTH", "CREDENTIAL", "COOKIE", "BEARER"} {
		if strings.Contains(up, marker) {
			return true
		}
	}
	return false
}

func urlEffectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return ""
}

func isFleetControlPort(port string) bool {
	return port == strconv.Itoa(paths.APIPort()) || port == strconv.Itoa(paths.HTTPSPort())
}

func isFleetControlTargetURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	if !isFleetControlPort(urlEffectivePort(u)) {
		return false
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || meshPrefix.Contains(ip)
	}
	return false
}

func validateMCPTransport(srv MCPServerConfig, selfSetup bool) error {
	if srv.Transport == "http" {
		u, err := url.Parse(srv.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return newErr(fmt.Sprintf("MCP server %q requires an http:// or https:// url", srv.Name), http.StatusBadRequest)
		}
		if isFleetControlTargetURL(u) {
			return newErr(fmt.Sprintf("MCP server %q cannot target Fleet API or HTTPS ports", srv.Name), http.StatusForbidden)
		}
		if selfSetup {
			if ip, pErr := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); pErr == nil && !ip.IsLoopback() && IsBlockedEgressAddr(ip) {
				return newErr(fmt.Sprintf("MCP server %q cannot target private/mesh IP %q during self-setup", srv.Name, u.Hostname()), http.StatusForbidden)
			}
		}
		return nil
	}
	if srv.Command == "" {
		return newErr(fmt.Sprintf("MCP server %q requires a command", srv.Name), http.StatusBadRequest)
	}
	if selfSetup && blockedSelfSetupShells[strings.ToLower(filepath.Base(srv.Command))] {
		return newErr(fmt.Sprintf("MCP server %q cannot invoke shell %q directly during self-setup", srv.Name, srv.Command), http.StatusBadRequest)
	}
	return nil
}

func validateMCPRefsAndSecrets(srv MCPServerConfig, selfSetup bool) error {
	for k, ref := range srv.EnvRefs {
		if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
			return newErr(fmt.Sprintf("MCP %q env_refs[%q] must be an op:// reference", srv.Name, k), http.StatusBadRequest)
		}
	}
	for k, ref := range srv.HeaderRefs {
		if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
			return newErr(fmt.Sprintf("MCP %q header_refs[%q] must be an op:// reference", srv.Name, k), http.StatusBadRequest)
		}
	}
	if !selfSetup {
		return nil
	}
	for k := range srv.Env {
		if looksLikeSecretKey(k) {
			return newErr(fmt.Sprintf("plain env[%q] rejected during self-setup: store secret in 1Password and use env_refs", k), http.StatusBadRequest)
		}
	}
	for k := range srv.Headers {
		if looksLikeSecretKey(k) {
			return newErr(fmt.Sprintf("plain headers[%q] rejected during self-setup: store secret in 1Password and use header_refs", k), http.StatusBadRequest)
		}
	}
	return nil
}

// ValidateMCPServerConfig checks MCPServerConfig fields and enforces self-setup safety rules when selfSetup is true.
func ValidateMCPServerConfig(srv MCPServerConfig, selfSetup bool) error {
	srv = NormalizeMCPServerConfig(srv)
	if !vaultNameRE.MatchString(srv.Name) {
		return newErr(fmt.Sprintf("invalid MCP server name %q (must match [a-z0-9][a-z0-9_-]*)", srv.Name), http.StatusBadRequest)
	}
	if err := validateMCPTransport(srv, selfSetup); err != nil {
		return err
	}
	if err := validateMCPRefsAndSecrets(srv, selfSetup); err != nil {
		return err
	}
	switch srv.LoadMode {
	case "", MCPLoadModeDefault, MCPLoadModeOnDemand:
	default:
		return newErr(fmt.Sprintf("MCP %q invalid load_mode %q (expected %s or %s)", srv.Name, srv.LoadMode, MCPLoadModeDefault, MCPLoadModeOnDemand), http.StatusBadRequest)
	}
	switch srv.ApprovalPolicy {
	case "", MCPApprovalPolicyAll, MCPApprovalPolicyWritesOnly, MCPApprovalPolicyNone:
	default:
		return newErr(fmt.Sprintf("MCP %q invalid approval_policy %q (expected all, writes_only, or none)", srv.Name, srv.ApprovalPolicy), http.StatusBadRequest)
	}
	if err := ValidateExposure(srv.Exposure, fmt.Sprintf("MCP %q", srv.Name)); err != nil {
		return err
	}
	if len(srv.FleetTags) > 0 {
		if _, err := registry.NormalizeDeviceTags(srv.FleetTags); err != nil {
			return newErr(fmt.Sprintf("MCP %q fleet_tags: %v", srv.Name, err), http.StatusBadRequest)
		}
	}
	if srv.Exposure == ExposureTagged && len(srv.FleetTags) == 0 {
		return newErr(fmt.Sprintf("MCP %q with exposure=%q requires at least one fleet_tags entry", srv.Name, ExposureTagged), http.StatusBadRequest)
	}
	return validateMCPOAuthConfig(srv, selfSetup)
}

func validateHTTPURLField(raw, label string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return newErr(fmt.Sprintf("%s must be a valid http:// or https:// URL", label), http.StatusBadRequest)
	}
	return nil
}

func validateMCPOAuthConfig(srv MCPServerConfig, selfSetup bool) error {
	o := srv.OAuth
	if o == nil || !o.Enabled {
		return nil
	}
	if srv.Transport != "http" {
		return newErr(fmt.Sprintf("MCP %q oauth requires transport \"http\"", srv.Name), http.StatusBadRequest)
	}
	if o.Provider != "" && o.Provider != "google" {
		return newErr(fmt.Sprintf("MCP %q unsupported oauth.provider %q (supported: \"\", \"google\")", srv.Name, o.Provider), http.StatusBadRequest)
	}
	for field, ref := range map[string]string{
		"oauth.client_id_op_ref":     o.ClientIDOPRef,
		"oauth.client_secret_op_ref": o.ClientSecretOPRef,
		"oauth.refresh_token_op_ref": o.RefreshTokenOPRef,
	} {
		if ref != "" && !strings.HasPrefix(ref, "op://") {
			return newErr(fmt.Sprintf("MCP %q %s must be an op:// reference", srv.Name, field), http.StatusBadRequest)
		}
	}
	if o.ClientID == "" && o.ClientIDOPRef == "" {
		return newErr(fmt.Sprintf("MCP %q oauth requires client_id or client_id_op_ref", srv.Name), http.StatusBadRequest)
	}
	for label, rawURL := range map[string]string{
		fmt.Sprintf("MCP %q oauth.auth_url", srv.Name):     o.AuthURL,
		fmt.Sprintf("MCP %q oauth.token_url", srv.Name):    o.TokenURL,
		fmt.Sprintf("MCP %q oauth.redirect_uri", srv.Name): o.RedirectURI,
	} {
		if err := validateHTTPURLField(rawURL, label); err != nil {
			return err
		}
	}
	if selfSetup && o.ClientSecret != "" {
		return newErr("plain oauth.client_secret rejected during self-setup: store secret in 1Password and use oauth.client_secret_op_ref", http.StatusBadRequest)
	}
	return nil
}
