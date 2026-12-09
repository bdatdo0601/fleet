package server

import (
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

//go:embed all:web/dist
var webFS embed.FS

const webCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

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
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /{$}", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return serveEmbeddedAsset(w, r, "web/dist/index.html", "text/html; charset=utf-8", map[string]string{
			"Content-Security-Policy":    webCSP,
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
