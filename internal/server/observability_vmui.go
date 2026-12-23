package server

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	vmuiProxyPrefix = "/v1/telemetry/vmui"
	vmuiProxyCSP    = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"
)

func isAllowedVMUIProxyPath(subpath string) bool {
	switch {
	case subpath == "/vmui" || strings.HasPrefix(subpath, "/vmui/"):
		return true
	case subpath == "/select/vmui" || strings.HasPrefix(subpath, "/select/vmui/"):
		return true
	case strings.HasPrefix(subpath, "/select/logsql/"):
		return true
	case subpath == "/api/v1/query" ||
		subpath == "/api/v1/query_range" ||
		subpath == "/api/v1/series" ||
		subpath == "/api/v1/labels" ||
		subpath == "/api/v1/metadata" ||
		strings.HasPrefix(subpath, "/api/v1/label/") ||
		strings.HasPrefix(subpath, "/api/v1/status/"):
		return true
	case strings.HasPrefix(subpath, "/prometheus/") ||
		strings.HasPrefix(subpath, "/metrics-ql/"):
		return true
	default:
		return false
	}
}

func registerVMUIProxyRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET "+vmuiProxyPrefix, route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		http.Redirect(w, r, vmuiProxyPrefix+"/vmui/", http.StatusFound)
		return nil
	}))

	mux.HandleFunc(vmuiProxyPrefix+"/", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodPost:
		default:
			return &core.FleetError{Msg: "method not allowed on vmui proxy", Status: http.StatusMethodNotAllowed}
		}
		if fleet == nil {
			return &core.FleetError{Msg: "fleet unavailable", Status: http.StatusServiceUnavailable}
		}
		upstream, ok := plugins.ResolveObservabilityEndpoints(fleet.Root)
		if !ok {
			return &core.FleetError{Msg: "observability plugin is not installed", Status: http.StatusNotFound}
		}
		subpath := strings.TrimPrefix(r.URL.Path, vmuiProxyPrefix)
		if subpath == "" || subpath == "/" {
			http.Redirect(w, r, vmuiProxyPrefix+"/vmui/", http.StatusFound)
			return nil
		}
		if !isAllowedVMUIProxyPath(subpath) {
			return &core.FleetError{Msg: "path not allowed on vmui proxy", Status: http.StatusForbidden}
		}
		targetURL, err := url.Parse(upstream)
		if err != nil {
			return err
		}

		// Allow same-origin iframe embedding inside Fleet's Explorer tab with strict fallback CSP.
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", vmuiProxyCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")

		tok := mintServiceIdentityToken(fleet.Root, "fleet-vmui")
		proxy := &httputil.ReverseProxy{
			FlushInterval: -1,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(targetURL)
				pr.Out.URL.Path = subpath
				pr.Out.URL.RawPath = ""
				stripHubProxyHeaders(pr.Out.Header)
				if tok != "" {
					pr.Out.Header.Set(auth.HeaderIdentity, tok)
				}
			},
			ModifyResponse: func(resp *http.Response) error {
				resp.Header.Del("Set-Cookie")
				resp.Header.Set("X-Frame-Options", "SAMEORIGIN")
				resp.Header.Set("Content-Security-Policy", vmuiProxyCSP)
				resp.Header.Set("X-Content-Type-Options", "nosniff")
				resp.Header.Set("Referrer-Policy", "no-referrer")
				if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, vmuiProxyPrefix+"/") {
					resp.Header.Set("Location", vmuiProxyPrefix+loc)
				}
				return nil
			},
		}
		proxy.ServeHTTP(w, r)
		return nil
	}))
}
