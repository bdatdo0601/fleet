package server

import (
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

//go:embed all:web/dist
var webFS embed.FS

const webCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func registrableParent(tlsDomain string) string {
	parent := strings.ToLower(strings.TrimSpace(tlsDomain))
	if parent == "" || strings.Count(parent, ".") < 2 {
		return ""
	}
	if _, after, ok := strings.Cut(parent, "."); ok && after != "" {
		return after
	}
	return ""
}

func sameRegistrableParent(origin, tlsDomain string) bool {
	parent := registrableParent(tlsDomain)
	if parent == "" {
		parent = strings.ToLower(strings.TrimSpace(tlsDomain))
	}
	if parent == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(origin))
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "*.")
	if portIdx := strings.LastIndex(host, ":"); portIdx != -1 {
		host = host[:portIdx]
	}
	if host == "" {
		return false
	}
	return host == parent || strings.HasSuffix(host, "."+parent)
}

func pluginFrameAncestors(fleet *core.Fleet) []string {
	if fleet == nil {
		return nil
	}
	tlsCfg, err := fleet.TLSConfig()
	if err != nil || tlsCfg == nil {
		return nil
	}
	domain := strings.ToLower(strings.TrimSpace(tlsCfg.Domain))
	if domain == "" {
		return nil
	}
	installed, err := plugins.LoadAll(fleet.Root)
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var ancestors []string
	addAncestor := func(origin string) {
		if origin == "" {
			return
		}
		if _, ok := seen[origin]; ok {
			return
		}
		seen[origin] = struct{}{}
		ancestors = append(ancestors, origin)
	}
	parent := registrableParent(domain)
	for _, p := range installed {
		if p.Manifest.Edge == nil {
			continue
		}
		if sub := strings.ToLower(strings.TrimSpace(p.Manifest.Edge.Subdomain)); sub != "" {
			addAncestor("https://" + sub + "." + domain)
		}
		if p.Manifest.Edge.AllowParentDomainFraming && parent != "" {
			addAncestor("https://" + parent)
			addAncestor("https://*." + parent)
		}
		for _, fa := range p.Manifest.Edge.FrameAncestors {
			if norm := strings.ToLower(strings.TrimSpace(fa)); norm != "" && sameRegistrableParent(norm, domain) {
				addAncestor(norm)
			}
		}
	}
	slices.Sort(ancestors)
	return ancestors
}

func observabilityFrameSrc(fleet *core.Fleet) string {
	if fleet == nil {
		return ""
	}
	tlsCfg, err := fleet.TLSConfig()
	if err != nil || tlsCfg == nil {
		return ""
	}
	domain := strings.ToLower(strings.TrimSpace(tlsCfg.Domain))
	if domain == "" {
		return ""
	}
	inst, err := plugins.LoadOne(fleet.Root, plugins.ObservabilityPluginName)
	if err != nil {
		return ""
	}
	sub := plugins.ObservabilityPluginName
	if inst.Manifest.Edge != nil && strings.TrimSpace(inst.Manifest.Edge.Subdomain) != "" {
		sub = strings.ToLower(strings.TrimSpace(inst.Manifest.Edge.Subdomain))
	}
	return "https://" + sub + "." + domain
}

func webCSPWithFrameAncestors(ancestors []string) string {
	if len(ancestors) == 0 {
		return webCSP
	}
	return strings.Replace(webCSP, "frame-ancestors 'none'", "frame-ancestors 'self' "+strings.Join(ancestors, " "), 1)
}

func webCSPWithFrameSrc(csp, frameSrc string) string {
	if frameSrc == "" {
		return csp
	}
	return strings.Replace(csp, "frame-src 'self'", "frame-src 'self' "+frameSrc, 1)
}

func widgetCSPWithFrameAncestors(baseCSP string, ancestors []string) string {
	if len(ancestors) == 0 {
		return baseCSP
	}
	return strings.Replace(baseCSP, "frame-ancestors 'self'", "frame-ancestors 'self' "+strings.Join(ancestors, " "), 1)
}

type cachedEmbeddedAsset struct {
	data []byte
	etag string
}

var (
	embeddedAssetMu    sync.RWMutex
	embeddedAssetCache = map[string]cachedEmbeddedAsset{}
)

func loadEmbeddedAsset(path string) (cachedEmbeddedAsset, error) {
	embeddedAssetMu.RLock()
	if asset, ok := embeddedAssetCache[path]; ok {
		embeddedAssetMu.RUnlock()
		return asset, nil
	}
	embeddedAssetMu.RUnlock()

	data, err := webFS.ReadFile(path)
	if err != nil {
		return cachedEmbeddedAsset{}, err
	}
	sum := sha256.Sum256(data)
	asset := cachedEmbeddedAsset{
		data: data,
		etag: fmt.Sprintf(`"%x"`, sum[:16]),
	}
	embeddedAssetMu.Lock()
	if existing, ok := embeddedAssetCache[path]; ok {
		embeddedAssetMu.Unlock()
		return existing, nil
	}
	embeddedAssetCache[path] = asset
	embeddedAssetMu.Unlock()
	return asset, nil
}

func etagMatches(headerVal, etag string) bool {
	if strings.TrimSpace(headerVal) == "" {
		return false
	}
	normTarget := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for part := range strings.SplitSeq(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		if strings.TrimPrefix(cand, "W/") == normTarget {
			return true
		}
	}
	return false
}

func assetContentType(ext string) string {
	switch strings.ToLower(ext) {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".webmanifest":
		return "application/manifest+json; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func serveEmbeddedAsset(
	w http.ResponseWriter,
	r *http.Request,
	path string,
	contentType string,
	extraHeaders map[string]string,
) error {
	asset, err := loadEmbeddedAsset(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &core.FleetError{Msg: "not found", Status: http.StatusNotFound}
		}
		return err
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", asset.etag)
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	if r != nil && etagMatches(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(asset.data)
	return nil
}

func registerWebRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /{$}", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ancestors := pluginFrameAncestors(fleet)
		if len(ancestors) > 0 {
			w.Header().Del("X-Frame-Options")
		}
		csp := webCSPWithFrameSrc(webCSPWithFrameAncestors(ancestors), observabilityFrameSrc(fleet))
		return serveEmbeddedAsset(w, r, "web/dist/index.html", "text/html; charset=utf-8", map[string]string{
			"Content-Security-Policy":    csp,
			"Cross-Origin-Opener-Policy": "same-origin",
		})
	}))

	mux.HandleFunc("GET /favicon.ico", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return serveEmbeddedAsset(w, r, "web/dist/assets/favicon.svg", "image/svg+xml", nil)
	}))

	mux.HandleFunc("GET /apple-touch-icon.png", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return serveEmbeddedAsset(w, r, "web/dist/assets/apple-touch-icon.png", "image/png", nil)
	}))

	mux.HandleFunc("GET /manifest.webmanifest", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return serveEmbeddedAsset(w, r, "web/dist/manifest.webmanifest", "application/manifest+json; charset=utf-8", nil)
	}))

	mux.HandleFunc("GET /sw.js", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return serveEmbeddedAsset(w, r, "web/dist/sw.js", "text/javascript; charset=utf-8", map[string]string{
			"Service-Worker-Allowed": "/",
		})
	}))

	mux.HandleFunc("GET /assets/{file...}", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		file := r.PathValue("file")
		if file == "" || strings.HasPrefix(file, ".") || strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") || strings.EqualFold(filepath.Ext(file), ".html") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return nil
		}
		fullPath := "web/dist/assets/" + file
		if !fs.ValidPath(fullPath) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return nil
		}
		return serveEmbeddedAsset(w, r, fullPath, assetContentType(filepath.Ext(file)), nil)
	}))
}
