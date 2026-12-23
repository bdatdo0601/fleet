// Package client provides a persistent HTTP client for the lighthouse API.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/version"
)

const maxCallResponseBytes = 16 << 20 // 16 MiB

// NodeConfig mirrors the root-owned <NebulaEtc>/fleet.json.
type NodeConfig struct {
	Name       string   `json:"name"`
	API        string   `json:"api"`
	Owner      string   `json:"owner,omitempty"`
	StateDir   string   `json:"state_dir,omitempty"`
	TagsFilter []string `json:"tags_filter,omitempty"`
}

// LoadNode reads and decodes fleet.json from the Nebula config directory.
func LoadNode() (NodeConfig, error) {
	raw, err := os.ReadFile(paths.NodeFile())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NodeConfig{}, &APIError{Msg: "this machine hasn't joined a fleet (fleet join NAME)"}
		}
		return NodeConfig{}, err
	}
	var nc NodeConfig
	if err := json.Unmarshal(raw, &nc); err != nil {
		return NodeConfig{}, err
	}
	return nc, nil
}

// ResolveAPI returns override if non-empty, otherwise reads api from fleet.json.
func ResolveAPI(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	n, err := LoadNode()
	if err != nil {
		return "", err
	}
	if n.API == "" {
		return "", &APIError{Msg: "invalid fleet.json (missing api)"}
	}
	return n.API, nil
}

// APIError represents an HTTP or transport failure talking to the lighthouse API.
type APIError struct {
	Msg        string
	StatusCode int
	RawBody    []byte
}

func (e *APIError) Error() string { return e.Msg }

// PQClientTLSConfig returns a TLS 1.3 client configuration enforcing post-quantum key exchange.
func PQClientTLSConfig(serverName string) *tls.Config {
	return &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{
			tls.X25519MLKEM768,
			tls.SecP256r1MLKEM768,
			tls.SecP384r1MLKEM1024,
			tls.MLKEM1024,
		},
	}
}

var sharedTransport = &http.Transport{
	MaxIdleConns:        32,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     90 * time.Second,
	TLSClientConfig:     PQClientTLSConfig(""),
}

var sharedClient = &http.Client{
	Transport: sharedTransport,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req == nil || req.URL == nil || strings.TrimSpace(req.URL.Host) == "" {
			return errors.New("redirect target missing host")
		}
		if len(via) > 0 && via[0] != nil && via[0].URL != nil {
			orig := via[0].URL
			if !strings.EqualFold(req.URL.Host, orig.Host) || !strings.EqualFold(req.URL.Scheme, orig.Scheme) {
				req.Header.Del("X-Fleet-Admin-Token")
				req.Header.Del(auth.HeaderCLISession)
			}
		}
		return nil
	},
}

func newValidatedClientRequest(ctx context.Context, method, api, path string, body io.Reader) (*http.Request, error) {
	rawURL := strings.TrimRight(strings.TrimSpace(api), "/") + path
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, &APIError{Msg: fmt.Sprintf("can't reach the lighthouse at %s: %v", api, err)}
	}
	if req.URL == nil || strings.TrimSpace(req.URL.Host) == "" || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return nil, &APIError{Msg: fmt.Sprintf("invalid lighthouse URL %q", api)}
	}
	return req, nil
}

func parseErrorMsg(statusCode int, statusText string, body []byte) string {
	var parsed struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error != "" {
		if parsed.Reason != "" {
			return fmt.Sprintf("%s: %s (HTTP %d)", parsed.Error, parsed.Reason, statusCode)
		}
		return fmt.Sprintf("%s (HTTP %d)", parsed.Error, statusCode)
	}
	reason := strings.TrimPrefix(statusText, fmt.Sprintf("%d ", statusCode))
	if reason == "" {
		reason = http.StatusText(statusCode)
	}
	return fmt.Sprintf("%s (HTTP %d)", reason, statusCode)
}

func resolveLocalAdminToken(apiURL string) string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1" || host == paths.LighthouseIP
	if addr, aErr := netip.ParseAddr(host); aErr == nil && addr.Unmap().IsLoopback() {
		isLocal = true
	}
	if !isLocal {
		return ""
	}
	if tok := strings.TrimSpace(os.Getenv("FLEET_ADMIN_TOKEN")); tok != "" {
		return tok
	}
	if raw, err := os.ReadFile(paths.AdminTokenPath(paths.StateDir())); err == nil {
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return tok
		}
	}
	if nc, err := LoadNode(); err == nil && strings.TrimSpace(nc.StateDir) != "" {
		if raw, err := os.ReadFile(paths.AdminTokenPath(nc.StateDir)); err == nil {
			if tok := strings.TrimSpace(string(raw)); tok != "" {
				return tok
			}
		}
	}
	if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" && sudoUser != "root" {
		if home := paths.HomeForUser(sudoUser); home != "" {
			if raw, err := os.ReadFile(paths.AdminTokenPath(filepath.Join(home, ".fleet"))); err == nil {
				if tok := strings.TrimSpace(string(raw)); tok != "" {
					return tok
				}
			}
		}
	}
	return ""
}

func plaintextLoopbackPort(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
	default:
		return "", false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if addr, aErr := netip.ParseAddr(host); aErr == nil && addr.Unmap().IsLoopback() {
		isLoopback = true
	}
	if !isLoopback {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return port, true
}

func resolveLocalEdgeToken(apiURL string) string {
	port, ok := plaintextLoopbackPort(apiURL)
	if !ok {
		return ""
	}
	if tok := strings.TrimSpace(os.Getenv("FLEET_EDGE_TOKEN")); tok != "" {
		return tok
	}
	nc, err := LoadNode()
	if err != nil {
		return ""
	}
	// Only read host edge.token files when targeting the node's own loopback API port
	// so ephemeral httptest servers never inherit the host's edge.token.
	if nodePort, nodeOK := plaintextLoopbackPort(nc.API); !nodeOK || nodePort != port {
		return ""
	}
	candidates := []string{filepath.Join(paths.DefaultEdgeDir, "edge.token")}
	if strings.TrimSpace(nc.StateDir) != "" {
		candidates = append(candidates, paths.EdgeTokenPath(nc.StateDir))
	}
	candidates = append(candidates, paths.EdgeTokenPath(paths.StateDir()))
	if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" && sudoUser != "root" {
		if home := paths.HomeForUser(sudoUser); home != "" {
			candidates = append(candidates, paths.EdgeTokenPath(filepath.Join(home, ".fleet")))
		}
	}
	for _, p := range candidates {
		if raw, err := os.ReadFile(p); err == nil {
			if tok := strings.TrimSpace(string(raw)); tok != "" {
				return tok
			}
		}
	}
	return ""
}

// LocalEdgeHeaders returns X-Fleet-Edge-Token and X-Fleet-Client-IP headers for plaintext loopback
// requests targeting the local lighthouse API (or when FLEET_EDGE_TOKEN is set).
func LocalEdgeHeaders(apiURL string) map[string]string {
	if tok := resolveLocalEdgeToken(apiURL); tok != "" {
		return map[string]string{
			"X-Fleet-Edge-Token": tok,
			"X-Fleet-Client-IP":  "127.0.0.1",
		}
	}
	return nil
}

// LocalAdminToken returns the local lighthouse admin token when apiURL targets localhost or the lighthouse mesh IP.
func LocalAdminToken(apiURL string) string {
	return resolveLocalAdminToken(apiURL)
}

// AttachLocalAdminToken attaches X-Fleet-Admin-Token and local loopback edge headers when available.
func AttachLocalAdminToken(req *http.Request) {
	if req == nil || req.URL == nil {
		return
	}
	if req.Header.Get("X-Fleet-Admin-Token") == "" {
		if tok := resolveLocalAdminToken(req.URL.String()); tok != "" {
			req.Header.Set("X-Fleet-Admin-Token", tok)
		}
	}
	if req.Header.Get("X-Fleet-Edge-Token") == "" {
		for k, v := range LocalEdgeHeaders(req.URL.String()) {
			if req.Header.Get(k) == "" {
				req.Header.Set(k, v)
			}
		}
	}
	if req.Header.Get(auth.HeaderCLISession) == "" {
		if cliTok := auth.ReadCLISessionToken(); cliTok != "" {
			req.Header.Set(auth.HeaderCLISession, cliTok)
		}
	}
}

// Call executes an HTTP JSON request against api+path and decodes the response into out (if non-nil).
func Call(api, method, path string, body any, timeout time.Duration, headers map[string]string, out any) error {
	return CallContext(context.Background(), api, method, path, body, timeout, headers, out)
}

// CallContext executes an HTTP JSON request with parent ctx against api+path and decodes the response into out (if non-nil).
func CallContext(ctx context.Context, api, method, path string, body any, timeout time.Duration, headers map[string]string, out any) error {
	var reqBody io.Reader
	var contentType string
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
		contentType = "application/json"
	}
	return CallRawContext(ctx, api, method, path, contentType, reqBody, timeout, headers, out)
}

// CallRawContext executes an HTTP request with an arbitrary body and Content-Type against api+path
// and decodes the JSON response into out (if non-nil).
func CallRawContext(ctx context.Context, api, method, path, contentType string, body io.Reader, timeout time.Duration, headers map[string]string, out any) error {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := newValidatedClientRequest(reqCtx, method, api, path, body)
	if err != nil {
		return err
	}
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("X-Fleet-Client", version.ClientID())
	if tok := resolveLocalAdminToken(api); tok != "" {
		req.Header.Set("X-Fleet-Admin-Token", tok)
	}
	for k, v := range LocalEdgeHeaders(api) {
		req.Header.Set(k, v)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := sharedClient.Do(req)
	if err != nil {
		return &APIError{Msg: fmt.Sprintf("can't reach the lighthouse at %s: %v", api, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxCallResponseBytes+1))
	if err != nil {
		return &APIError{Msg: fmt.Sprintf("can't reach the lighthouse at %s: %v", api, err)}
	}
	if len(respBytes) > maxCallResponseBytes {
		return &APIError{
			Msg:        fmt.Sprintf("response from %s exceeds %d bytes", api, maxCallResponseBytes),
			StatusCode: resp.StatusCode,
		}
	}
	if resp.StatusCode >= 400 {
		return &APIError{
			Msg:        parseErrorMsg(resp.StatusCode, resp.Status, respBytes),
			StatusCode: resp.StatusCode,
			RawBody:    respBytes,
		}
	}
	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return err
		}
	}
	return nil
}

// Download streams a binary response from api+path to dstPath, computing and checking SHA-256.
func Download(api, path, dstPath string, timeout time.Duration) (string, int64, error) {
	return DownloadContext(context.Background(), api, path, dstPath, timeout)
}

// DownloadContext streams a binary response with parent ctx from api+path to dstPath atomically,
// verifying SHA-256 before replacing dstPath and cleaning up temporary files on error.
func DownloadContext(ctx context.Context, api, path, dstPath string, timeout time.Duration) (string, int64, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := newValidatedClientRequest(reqCtx, http.MethodGet, api, path, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("X-Fleet-Client", version.ClientID())
	if tok := resolveLocalAdminToken(api); tok != "" {
		req.Header.Set("X-Fleet-Admin-Token", tok)
	}
	for k, v := range LocalEdgeHeaders(api) {
		req.Header.Set(k, v)
	}
	resp, err := sharedClient.Do(req)
	if err != nil {
		return "", 0, &APIError{Msg: fmt.Sprintf("can't reach the lighthouse at %s: %v", api, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return "", 0, &APIError{
			Msg:        parseErrorMsg(resp.StatusCode, resp.Status, b),
			StatusCode: resp.StatusCode,
		}
	}

	dir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dir, ".tmp-fleet-dl-*")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", 0, copyErr
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	shaHex := hex.EncodeToString(h.Sum(nil))
	if expected := strings.TrimSpace(resp.Header.Get("X-Fleet-SHA256")); expected != "" && !strings.EqualFold(expected, shaHex) {
		return "", 0, fmt.Errorf("downloaded binary SHA-256 mismatch: expected %s, got %s", expected, shaHex)
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return "", 0, err
	}
	cleanup = false
	return shaHex, n, nil
}
