package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	defaultAntigravityCompanionOrigin = "https://antigravity.google.com"
	maxAgyStateBytes                  = 256 << 10
	agyRemoteControlRPCTimeout        = 2 * time.Second
)

var (
	agyInstallationUUIDRE = regexp.MustCompile(`(?m)^\s*installation_uuid:\s*"([0-9a-fA-F-]+)"\s*$`)
	agyRemoteHTTPClient   = &http.Client{Timeout: agyRemoteControlRPCTimeout}
)

// AgyRemoteControlInfo describes the Remote Control status returned by an Antigravity Language Server.
type AgyRemoteControlInfo struct {
	Enabled            bool   `json:"enabled"`
	InstanceID         string `json:"instanceId"`
	CompanionOrigin    string `json:"companionOrigin"`
	EnterpriseMode     bool   `json:"enterpriseMode"`
	HostPairingEnabled bool   `json:"hostPairingEnabled"`
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func normalizeAntigravityOrigin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultAntigravityCompanionOrigin
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "antigravity.google.com" && host != "antigravity.google" {
		return ""
	}
	// Only antigravity.google.com serves Apple App Site Association and Android assetlinks.json.
	return defaultAntigravityCompanionOrigin
}

func isValidAntigravityRemotePath(rawPath string) bool {
	if after, ok := strings.CutPrefix(rawPath, "/r/"); ok {
		return strings.Trim(after, "/") != ""
	}
	if after, ok := strings.CutPrefix(rawPath, "/remote/"); ok {
		rest := strings.Trim(after, "/")
		return rest != "" && rest != "c"
	}
	return false
}

// FetchAgyRemoteControlInfo queries a loopback Antigravity Language Server for Remote Control metadata.
func FetchAgyRemoteControlInfo(ctx context.Context, lsAddr, csrfToken string) (AgyRemoteControlInfo, error) {
	addr := strings.TrimSpace(lsAddr)
	if addr == "" {
		return AgyRemoteControlInfo{}, errors.New("antigravity LS address is empty")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return AgyRemoteControlInfo{}, fmt.Errorf("parse antigravity LS address: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackHost(u.Hostname()) {
		return AgyRemoteControlInfo{}, fmt.Errorf("refusing non-loopback antigravity LS address %q", lsAddr)
	}
	base := strings.TrimRight(u.Scheme+"://"+u.Host, "/")
	endpoint := base + "/exa.language_server_pb.LanguageServerService/GetRemoteControlInfo"

	rpcCtx, cancel := context.WithTimeout(ctx, agyRemoteControlRPCTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rpcCtx, http.MethodPost, endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return AgyRemoteControlInfo{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if tok := strings.TrimSpace(csrfToken); tok != "" {
		req.Header.Set("x-antigravity-csrf-token", tok)
	}

	resp, err := agyRemoteHTTPClient.Do(req)
	if err != nil {
		return AgyRemoteControlInfo{}, fmt.Errorf("antigravity GetRemoteControlInfo: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAgyResponseBytes))
	if err != nil {
		return AgyRemoteControlInfo{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AgyRemoteControlInfo{}, fmt.Errorf("antigravity GetRemoteControlInfo returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var info AgyRemoteControlInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return AgyRemoteControlInfo{}, fmt.Errorf("decode GetRemoteControlInfo response: %w", err)
	}
	return info, nil
}

// BuildAntigravityRemoteURL constructs a canonical https://antigravity.google.com/r/<instance-id> deep link.
func BuildAntigravityRemoteURL(origin, instanceID, conversationID string, enterpriseMode bool) string {
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return ""
	}
	normOrigin := normalizeAntigravityOrigin(origin)
	if normOrigin == "" {
		return ""
	}
	base := normOrigin + "/r/" + url.PathEscape(id)
	var queryParts []string
	if conv := strings.TrimSpace(conversationID); conv != "" && ValidateUUID(conv) == nil {
		queryParts = append(queryParts, "p="+url.QueryEscape("c/"+conv))
	}
	if enterpriseMode {
		queryParts = append(queryParts, "enableBusinessSignIn=true")
	}
	if len(queryParts) == 0 {
		return base
	}
	return base + "?" + strings.Join(queryParts, "&")
}

// NormalizeAntigravityRemoteURL rewrites antigravity.google remote links onto antigravity.google.com
// and upgrades bare /r/<instance-id> URLs with ?p=c%2F<conversationID> when conversationID is a UUID.
func NormalizeAntigravityRemoteURL(rawURL, conversationID string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "antigravity.google.com" && host != "antigravity.google" {
		return ""
	}
	if !isValidAntigravityRemotePath(u.Path) {
		return ""
	}
	u.Host = "antigravity.google.com"
	u.Scheme = "https"
	if strings.HasPrefix(u.Path, "/r/") && !u.Query().Has("p") {
		if conv := strings.TrimSpace(conversationID); conv != "" && ValidateUUID(conv) == nil {
			q := u.Query()
			q.Set("p", "c/"+conv)
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

// ReadAgyAppInstallationUUID reads installation_uuid from the Antigravity desktop state file.
func ReadAgyAppInstallationUUID() string {
	statePath := filepath.Join(agyAppDataDir(), "antigravity_state.pbtxt")
	f, err := os.Open(statePath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxAgyStateBytes))
	if err != nil {
		return ""
	}
	m := agyInstallationUUIDRE.FindSubmatch(raw)
	if len(m) != 2 {
		return ""
	}
	uuid := strings.TrimSpace(string(m[1]))
	if ValidateUUID(uuid) != nil {
		return ""
	}
	return uuid
}

// ResolveAgyAppRemoteURL resolves the direct Antigravity Remote Control URL for a desktop app conversation.
// When the live hub explicitly reports enabled=false, it returns "" without falling back to state on disk.
func ResolveAgyAppRemoteURL(ctx context.Context, conversationID string) string {
	lsAddr, csrfToken, err := DiscoverAgyHubEnv()
	if err == nil && strings.TrimSpace(lsAddr) != "" {
		info, rpcErr := FetchAgyRemoteControlInfo(ctx, lsAddr, csrfToken)
		if rpcErr == nil {
			if info.Enabled && strings.TrimSpace(info.InstanceID) != "" {
				return BuildAntigravityRemoteURL(info.CompanionOrigin, info.InstanceID, conversationID, info.EnterpriseMode)
			}
			return ""
		}
	}
	if uuid := ReadAgyAppInstallationUUID(); uuid != "" {
		return BuildAntigravityRemoteURL(defaultAntigravityCompanionOrigin, uuid+"-v2", conversationID, false)
	}
	return ""
}
