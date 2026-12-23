package plugins

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// EdgeAuthModeSSO enforces Fleet core edge OIDC SSO before proxying browser requests.
	EdgeAuthModeSSO = "sso"
	// EdgeAuthModeNone disables edge OIDC enforcement (required for pocket-id itself).
	EdgeAuthModeNone = "none"
	// EdgeAuthModeNativeOIDC lets a plugin handle OIDC directly while still receiving X-Fleet-Identity.
	EdgeAuthModeNativeOIDC = "native_oidc"

	// EdgeCookieScopeParent scopes the SSO cookie to .<domain> for seamless first-party SSO/framing.
	EdgeCookieScopeParent = "parent"
	// EdgeCookieScopeHost uses __Host-fleet_sso on the plugin subdomain to isolate third-party XSS.
	EdgeCookieScopeHost = "host"
)

// EdgeAuthConfig controls core edge authentication behavior for a plugin subdomain.
type EdgeAuthConfig struct {
	Mode         string   `json:"mode,omitempty"`
	Groups       []string `json:"groups,omitempty"`
	MachinePaths []string `json:"machine_paths,omitempty"`
	CookieScope  string   `json:"cookie_scope,omitempty"`
}

var frameAncestorHostRe = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

func validateFrameAncestorOrigin(raw string) error {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" || !strings.HasPrefix(norm, "https://") || strings.ContainsAny(norm, " \t\r\n;") {
		return fmt.Errorf("invalid edge.frame_ancestors entry %q (expected https://host origin)", raw)
	}
	u, err := url.Parse(norm)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid edge.frame_ancestors entry %q (must be a clean https origin without path or query)", raw)
	}
	host := u.Host
	if portIdx := strings.LastIndex(host, ":"); portIdx != -1 {
		host = host[:portIdx]
	}
	rest := strings.TrimPrefix(host, "*.")
	if rest == "" || !frameAncestorHostRe.MatchString(rest) {
		return fmt.Errorf("invalid edge.frame_ancestors host in %q", raw)
	}
	return nil
}

func normalizeEdgeAuthConfig(auth *EdgeAuthConfig) *EdgeAuthConfig {
	if auth == nil {
		return nil
	}
	out := *auth
	out.Mode = cmp.Or(strings.ToLower(strings.TrimSpace(out.Mode)), EdgeAuthModeSSO)
	out.CookieScope = cmp.Or(strings.ToLower(strings.TrimSpace(out.CookieScope)), EdgeCookieScopeHost)
	if len(out.Groups) > 0 {
		cleaned := make([]string, 0, len(out.Groups))
		seen := make(map[string]struct{}, len(out.Groups))
		for _, g := range out.Groups {
			norm := strings.TrimSpace(g)
			if norm == "" {
				continue
			}
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			cleaned = append(cleaned, norm)
		}
		out.Groups = cleaned
	}
	if len(out.MachinePaths) > 0 {
		cleaned := make([]string, 0, len(out.MachinePaths))
		seen := make(map[string]struct{}, len(out.MachinePaths))
		for _, p := range out.MachinePaths {
			norm := strings.TrimSpace(p)
			if norm == "" {
				continue
			}
			if !strings.HasPrefix(norm, "/") {
				norm = "/" + norm
			}
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			cleaned = append(cleaned, norm)
		}
		out.MachinePaths = cleaned
	}
	return &out
}

func validateEdgeAuthConfig(auth *EdgeAuthConfig) error {
	if auth == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(auth.Mode)) {
	case "", EdgeAuthModeSSO, EdgeAuthModeNone, EdgeAuthModeNativeOIDC:
	default:
		return fmt.Errorf("unsupported edge.auth.mode %q", auth.Mode)
	}
	switch strings.ToLower(strings.TrimSpace(auth.CookieScope)) {
	case "", EdgeCookieScopeParent, EdgeCookieScopeHost:
	default:
		return fmt.Errorf("unsupported edge.auth.cookie_scope %q", auth.CookieScope)
	}
	for _, p := range auth.MachinePaths {
		norm := strings.TrimSpace(p)
		if norm == "" || !strings.HasPrefix(norm, "/") || strings.ContainsAny(norm, " \t\r\n") {
			return fmt.Errorf("invalid edge.auth.machine_paths entry %q", p)
		}
	}
	return nil
}

func normalizeEdgeConfig(edge EdgeConfig) EdgeConfig {
	edge.Subdomain = strings.ToLower(strings.TrimSpace(edge.Subdomain))
	edge.Exposure = cmp.Or(strings.ToLower(strings.TrimSpace(edge.Exposure)), defaultEdgeExposure)
	if len(edge.FrameAncestors) > 0 {
		seen := make(map[string]struct{}, len(edge.FrameAncestors))
		cleaned := make([]string, 0, len(edge.FrameAncestors))
		for _, fa := range edge.FrameAncestors {
			norm := strings.ToLower(strings.TrimSpace(fa))
			if norm == "" {
				continue
			}
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			cleaned = append(cleaned, norm)
		}
		edge.FrameAncestors = cleaned
	}
	edge.Auth = normalizeEdgeAuthConfig(edge.Auth)
	return edge
}

func validateEdgeConfig(edge *EdgeConfig, svc *ServiceConfig) error {
	if edge == nil {
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(edge.Subdomain))
	if sub != "" {
		if !paths.NamePattern.MatchString(sub) {
			return fmt.Errorf("invalid edge.subdomain %q", edge.Subdomain)
		}
		if reservedSubdomains[sub] || paths.ReserveRexPrefix(sub) || paths.ReserveVNCPrefix(sub) {
			return fmt.Errorf("edge.subdomain %q is reserved", sub)
		}
		if svc == nil || strings.TrimSpace(svc.Upstream) == "" {
			return errors.New("edge.subdomain requires service.upstream to be set")
		}
	}
	exp := strings.ToLower(strings.TrimSpace(edge.Exposure))
	switch exp {
	case "", EdgeExposureMeshOnly, EdgeExposureAdminOnly:
	default:
		return fmt.Errorf("unsupported edge.exposure %q (expected %q or %q)", edge.Exposure, EdgeExposureMeshOnly, EdgeExposureAdminOnly)
	}
	for _, fa := range edge.FrameAncestors {
		if err := validateFrameAncestorOrigin(fa); err != nil {
			return err
		}
	}
	return validateEdgeAuthConfig(edge.Auth)
}
