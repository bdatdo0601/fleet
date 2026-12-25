// Package server implements `fleet serve`: the lighthouse's mesh-only HTTP API.
package server

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/toolplane"
)

const (
	adminTokenHeader   = "X-Fleet-Admin-Token"
	adminSessionCookie = "fleet_admin_session"
)

func validAdminRequestToken(r *http.Request, want string) bool {
	if want == "" || r == nil {
		return false
	}
	got := strings.TrimSpace(r.Header.Get(adminTokenHeader))
	if got == "" {
		if c, err := r.Cookie(adminSessionCookie); err == nil {
			got = strings.TrimSpace(c.Value)
		}
	}
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

const MaxBody = 256 * 1024

type statusError interface {
	error
	HTTPStatus() int
}

type payloadStatusError interface {
	statusError
	ErrorPayload() map[string]any
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	return remoteAddr
}

func handleError(w http.ResponseWriter, r *http.Request, err error, quiet bool) {
	if ce, ok := errors.AsType[*agents.CapabilityError](err); ok {
		writeJSON(w, ce.HTTPStatus(), ce)
		return
	}
	if pe, ok := errors.AsType[payloadStatusError](err); ok {
		writeJSON(w, pe.HTTPStatus(), pe.ErrorPayload())
		return
	}
	if se, ok := errors.AsType[statusError](err); ok {
		writeJSON(w, se.HTTPStatus(), map[string]string{"error": se.Error()})
		return
	}
	if !quiet {
		_, _ = fmt.Fprintf(os.Stderr, "%s internal error: %v\n", clientIP(r.RemoteAddr), err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error (see serve log)"})
}

func hostWithoutPort(rawHost string) string {
	if h, _, err := net.SplitHostPort(rawHost); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(rawHost, "[]")
}

func allowedRequestHost(rawHost string, fleet *core.Fleet) bool {
	host := strings.ToLower(strings.TrimSpace(hostWithoutPort(rawHost)))
	if host == "" || host == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() {
			return true
		}
		if meshPrefix, pErr := netip.ParsePrefix(paths.MeshCIDR); pErr == nil && meshPrefix.Contains(addr) {
			return true
		}
	}
	if settings, err := fleet.Settings(); err == nil {
		for _, k := range []string{"lighthouse_host", "lighthouse_lan_ip", "tls_domain"} {
			if v := strings.ToLower(strings.TrimSpace(settings[k])); v != "" && host == v {
				return true
			}
		}
	}
	if lh, err := fleet.Registry.Lighthouse(); err == nil && lh != nil {
		name := strings.ToLower(strings.TrimSpace(lh.Name))
		if name != "" && (host == name || host == name+".local") {
			return true
		}
	}
	return false
}

func checkBrowserOrigin(r *http.Request, fleet *core.Fleet, viaEdge bool) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
			allowFramedSameSite := sfs == "same-site" &&
				strings.TrimSpace(r.Header.Get("Origin")) != "" &&
				len(pluginFrameAncestors(fleet)) > 0
			if !allowFramedSameSite {
				return &core.FleetError{Msg: "cross-site request blocked", Status: http.StatusForbidden}
			}
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		wantScheme := "http"
		if r.TLS != nil || (viaEdge && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")) {
			wantScheme = "https"
		}
		if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, wantScheme) || !strings.EqualFold(u.Host, r.Host) {
			return &core.FleetError{Msg: "cross-origin request blocked", Status: http.StatusForbidden}
		}
	}
	if !allowedRequestHost(r.Host, fleet) {
		return &core.FleetError{Msg: "disallowed Host header", Status: http.StatusForbidden}
	}
	return nil
}

func hasEdgeProxyHeaders(r *http.Request) bool {
	return len(r.Header.Values(tlsdns.HeaderEdgeToken)) > 0 ||
		len(r.Header.Values(tlsdns.HeaderClientIP)) > 0 ||
		len(r.Header.Values("X-Forwarded-Proto")) > 0
}

func stripHubProxyHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Del(tlsdns.HeaderEdgeToken)
	h.Del(tlsdns.HeaderClientIP)
	h.Del(adminTokenHeader)
	h.Del(auth.HeaderCLISession)
	h.Del("Cookie")
	h.Del("Authorization")
	h.Del("X-Forwarded-Proto")
	h.Del("X-Forwarded-For")
	h.Del("X-Forwarded-Host")
	h.Del("X-Real-IP")
	h.Del(headerAssistantSocketToken)
	h.Del(headerCallerName)
	h.Del(headerCallerGroup)
	h.Del(headerCallerKind)
	h.Del(headerCallerProfile)
	h.Del(headerCallerTags)
	auth.StripIdentityHeaders(h)
}

type resolvedPeerInfo struct {
	peerIP  string
	isLocal bool
	viaEdge bool
}

type peerInfoContextKey struct{}

func resolvePeerIP(r *http.Request, edgeToken string, strictLoopback ...bool) (peerIP string, isLocal, viaEdge bool, err error) {
	if r != nil {
		if info, ok := r.Context().Value(peerInfoContextKey{}).(resolvedPeerInfo); ok {
			return info.peerIP, info.isLocal, info.viaEdge, nil
		}
	}
	strict := len(strictLoopback) > 0 && strictLoopback[0]
	raw := clientIP(r.RemoteAddr)
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.Unmap().IsLoopback() {
		if err == nil && addr.IsValid() {
			return addr.Unmap().String(), false, false, nil
		}
		return raw, false, false, nil
	}
	if !hasEdgeProxyHeaders(r) {
		if strict && edgeToken != "" {
			return "", false, false, &core.FleetError{Msg: "direct loopback access requires edge proxy token", Status: http.StatusForbidden}
		}
		return addr.Unmap().String(), true, false, nil
	}
	if edgeToken == "" {
		return "", false, false, &core.FleetError{Msg: "edge proxy token is not configured", Status: http.StatusForbidden}
	}
	gotTok := r.Header.Get(tlsdns.HeaderEdgeToken)
	if len(gotTok) != len(edgeToken) || subtle.ConstantTimeCompare([]byte(gotTok), []byte(edgeToken)) != 1 {
		return "", false, false, &core.FleetError{Msg: "invalid edge proxy token", Status: http.StatusForbidden}
	}
	r.Header.Del(tlsdns.HeaderEdgeToken)
	fwd := strings.TrimSpace(r.Header.Get(tlsdns.HeaderClientIP))
	fwdAddr, fErr := netip.ParseAddr(fwd)
	if fErr != nil || !fwdAddr.IsValid() {
		return "", false, false, &core.FleetError{Msg: "invalid forwarded client IP", Status: http.StatusForbidden}
	}
	return fwdAddr.Unmap().String(), false, true, nil
}

func httpsReadyChecker(fleet *core.Fleet) func() (string, bool) {
	const ttl = 2 * time.Second
	var mu sync.Mutex
	var checkedAt time.Time
	var cachedDomain string
	var cachedReady bool
	return func() (string, bool) {
		if fleet == nil {
			return "", false
		}
		mu.Lock()
		defer mu.Unlock()
		now := time.Now().UTC()
		if !checkedAt.IsZero() && now.Sub(checkedAt) < ttl {
			return cachedDomain, cachedReady
		}
		checkedAt = now
		cfg, err := fleet.TLSConfig()
		if err != nil || cfg == nil || strings.TrimSpace(cfg.Domain) == "" {
			cachedDomain = ""
			cachedReady = false
			return "", false
		}
		st := tlsdns.InspectCert(paths.TLSDir(fleet.Root), cfg.Domain, now)
		cachedDomain = cfg.Domain
		cachedReady = st.Exists && st.Error == ""
		return cachedDomain, cachedReady
	}
}

func isBootstrapMeshRoute(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == "/v1/sync" || r.URL.Path == "/v1/binary")
}

func redactedRequestURI(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.RawQuery == "" {
		return u.RequestURI()
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return cmp.Or(u.EscapedPath(), "/") + "?REDACTED"
	}
	changed := false
	for k := range q {
		switch strings.ToLower(k) {
		case "code", "state", "token", "access_token":
			q.Set(k, "REDACTED")
			changed = true
		}
	}
	if !changed {
		return u.RequestURI()
	}
	return cmp.Or(u.EscapedPath(), "/") + "?" + q.Encode()
}

func isLoopbackPeerIP(peerIP string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(peerIP))
	return err == nil && addr.Unmap().IsLoopback()
}

func checkAdminRouteToken(r *http.Request, fleet *core.Fleet, caller *registry.Device, peerIP string, isLocal, viaEdge bool) (int, string, bool) {
	if fleet.AdminToken == "" || !strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/v1/auth/local" {
		return 0, "", true
	}
	if isBootstrapMeshRoute(r) {
		// Under strict loopback isolation, proxied loopback callers through fleet edge must present admin/human credentials.
		proxiedStrictLoopback := fleet.StrictLoopbackEdgeTokenEnabled() && viaEdge && r.Header.Get("X-Forwarded-Proto") != "" && isLoopbackPeerIP(peerIP)
		if !proxiedStrictLoopback {
			return 0, "", true
		}
	}
	// Only direct internal fleet-edge requests (without X-Forwarded-Proto) bypass admin.token on edge-internal endpoints.
	if viaEdge && r.Header.Get("X-Forwarded-Proto") == "" && (r.URL.Path == "/v1/dns/records" || r.URL.Path == "/v1/edge/events") {
		return 0, "", true
	}
	if !isLocal && peerIP != paths.LighthouseIP && caller.Kind != "lighthouse" {
		return 0, "", true
	}
	if viaEdge {
		if _, pub, kErr := auth.LoadIdentityKey(fleet.Root); kErr == nil {
			if _, ok := verifyHumanIdentity(r, fleet, caller, pub, time.Now().UTC()); ok {
				return 0, "", true
			}
			if tok := strings.TrimSpace(r.Header.Get(auth.HeaderCLISession)); tok != "" {
				if _, vErr := auth.VerifyCLISessionToken(tok, pub, caller.Name, fleet.CurrentRevocationEpoch(), time.Now().UTC()); vErr == nil {
					return 0, "", true
				}
			}
		}
	}
	if !validAdminRequestToken(r, fleet.AdminToken) {
		return http.StatusUnauthorized, "missing or invalid admin token", false
	}
	return 0, "", true
}

func makeAuthRoute(fleet *core.Fleet, quiet bool, logW io.Writer) func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
	httpsReady := httpsReadyChecker(fleet)
	if logW == nil {
		logW = os.Stderr
	}
	return func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")

			peerIP, isLocal, viaEdge, err := resolvePeerIP(r, fleet.EdgeToken, fleet.StrictLoopbackEdgeTokenEnabled())
			if err != nil {
				handleError(w, r, err, quiet)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), peerInfoContextKey{}, resolvedPeerInfo{
				peerIP:  peerIP,
				isLocal: isLocal,
				viaEdge: viaEdge,
			}))
			logEdgeAwareRequest(logW, r, fleet, peerIP, quiet)
			caller, err := fleet.Identify(peerIP)
			if err != nil {
				handleError(w, r, err, quiet)
				return
			}
			if caller == nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "not a member of this fleet"})
				return
			}
			if st, msg, ok := checkAdminRouteToken(r, fleet, caller, peerIP, isLocal, viaEdge); !ok {
				writeJSON(w, st, map[string]string{"error": msg})
				return
			}
			if st, msg, ok := checkCLIAdminSession(r, fleet, caller, isLocal); !ok {
				writeJSON(w, st, map[string]string{"error": msg})
				return
			}
			if !isLocal && !viaEdge {
				if domain, ready := httpsReady(); ready && !isBootstrapMeshRoute(r) {
					writeJSON(w, http.StatusUpgradeRequired, map[string]string{
						"error": fmt.Sprintf("plaintext mesh HTTP is disabled; use https://%s", domain),
					})
					return
				}
			}
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("%s is not an admin device", caller.Name)})
				return
			}
			if err := checkBrowserOrigin(r, fleet, viaEdge); err != nil {
				handleError(w, r, err, quiet)
				return
			}
			if err := fn(w, r, caller); err != nil && !errors.Is(err, context.Canceled) {
				handleError(w, r, err, quiet)
			}
		}
	}
}

type handlerExtras struct {
	watchdog       *NebulaWatchdog
	tlsMgr         *tlsdns.Manager
	bridge         *AssistantBridge
	bundleFn       NodeBundleFunc
	wsWG           *sync.WaitGroup
	logW           io.Writer
	pluginStoreMgr *pluginStoreManager
	rexHub         *RexHub
	toolPlane      *toolplane.Service
}

func parseHandlerExtras(extras []any) handlerExtras {
	var parsed handlerExtras
	for _, x := range extras {
		applyHandlerExtra(&parsed, x)
	}
	if parsed.bundleFn == nil && parsed.toolPlane != nil {
		parsed.bundleFn = NodeBundleFromToolPlane(parsed.toolPlane)
	}
	if parsed.bundleFn == nil && parsed.bridge != nil {
		parsed.bundleFn = parsed.bridge.NodeBundle
	}
	return parsed
}

func applyHandlerExtra(parsed *handlerExtras, x any) {
	switch v := x.(type) {
	case *RexHub:
		if v != nil {
			parsed.rexHub = v
		}
	case *NebulaWatchdog:
		if v != nil {
			parsed.watchdog = v
		}
	case *tlsdns.Manager:
		if v != nil {
			parsed.tlsMgr = v
		}
	case *AssistantBridge:
		if v != nil {
			parsed.bridge = v
		}
	case NodeBundleFunc:
		if v != nil {
			parsed.bundleFn = v
		}
	case *sync.WaitGroup:
		if v != nil {
			parsed.wsWG = v
		}
	case io.Writer:
		if v != nil {
			parsed.logW = v
		}
	case *pluginStoreManager:
		if v != nil {
			parsed.pluginStoreMgr = v
		}
	case *toolplane.Service:
		if v != nil {
			parsed.toolPlane = v
		}
	}
}

// NewHandler returns the HTTP handler for the lighthouse API.
// Watchdogs, *tlsdns.Manager, *AssistantBridge, and NodeBundleFunc may be passed via extras.
func wireRexRevocation(fleet *core.Fleet, rexHub *RexHub) {
	prevRevoked := fleet.OnDeviceRevoked
	fleet.OnDeviceRevoked = func(name string, epoch uint64) {
		if prevRevoked != nil {
			prevRevoked(name, epoch)
		}
		rexHub.RecordDeviceRevoked(name)
	}
}

func serveRexOrMux(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, rexHub *RexHub, mux *http.ServeMux, quiet bool) {
	dom := detectFleetDomain(fleet)
	if target, ok := IsRexSubdomain(r.Host, dom); ok {
		peerIP, _, _, err := resolvePeerIP(r, fleet.EdgeToken, fleet.StrictLoopbackEdgeTokenEnabled())
		if err != nil {
			handleError(w, r, err, quiet)
			return
		}
		caller, idErr := fleet.Identify(peerIP)
		if idErr != nil {
			handleError(w, r, idErr, quiet)
			return
		}
		if caller == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "not a member of this fleet"})
			return
		}
		rexHub.HandleRexHost(w, r, peerIP, target)
		return
	}
	mux.ServeHTTP(w, r)
}

func NewHandler(fleet *core.Fleet, quiet bool, extras ...any) http.Handler {
	cfg := parseHandlerExtras(extras)
	watchdog := cfg.watchdog
	tlsMgr := cfg.tlsMgr
	bridge := cfg.bridge
	if bridge != nil && fleet.Reflector != nil {
		fleet.Reflector.SetChat(bridge.reflectorChat)
	}
	bundleFn := cfg.bundleFn
	wsWG := cfg.wsWG
	logW := cfg.logW
	startedAt := time.Now().UTC()
	mux := http.NewServeMux()
	route := makeAuthRoute(fleet, quiet, logW)

	mux.HandleFunc("GET /v1/auth/local", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.AdminToken == "" {
			return &core.FleetError{Msg: "admin token not configured", Status: http.StatusServiceUnavailable}
		}
		tok := strings.TrimSpace(r.URL.Query().Get("token"))
		if len(tok) != len(fleet.AdminToken) || subtle.ConstantTimeCompare([]byte(tok), []byte(fleet.AdminToken)) != 1 {
			return &core.FleetError{Msg: "invalid admin token", Status: http.StatusUnauthorized}
		}
		_, _, viaEdge, _ := resolvePeerIP(r, fleet.EdgeToken)
		http.SetCookie(w, &http.Cookie{
			Name:     adminSessionCookie,
			Value:    fleet.AdminToken,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   viaEdge || r.TLS != nil,
		})
		http.Redirect(w, r, "/", http.StatusFound)
		return nil
	}))

	mux.HandleFunc("GET /v1/sync", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if nv := strings.TrimSpace(q.Get("nebula_version")); nv != "" && fleet.Registry != nil {
			_ = fleet.Registry.SetNebulaVersion(c.Name, nv)
		}
		res, err := fleet.Sync(c, r.Header.Get("X-Fleet-Client"), q.Get("os"), q.Get("arch"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("GET /v1/binary", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		binPath, shaHex, ver, err := fleet.BinaryForPlatform(q.Get("os"), q.Get("arch"))
		if err != nil {
			return err
		}
		f, err := os.Open(binPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Fleet-SHA256", shaHex)
		if ver != "" {
			w.Header().Set("X-Fleet-Version", ver)
		}
		http.ServeContent(w, r, filepath.Base(binPath), info.ModTime(), f)
		return nil
	}))

	rexHub := cfg.rexHub
	if rexHub == nil {
		rexHub = NewRexHub(fleet)
	}
	wireRexRevocation(fleet, rexHub)
	registerNodeWSRoute(mux, fleet, bundleFn, route, wsWG, rexHub)
	RegisterRexRoutes(mux, fleet, rexHub, route)
	registerSessionRoutes(mux, fleet, bridge, cfg.toolPlane, route)
	registerMemoryRoutes(mux, fleet, route)
	registerAssistantProxyRoutes(mux, bridge, cfg.toolPlane != nil, route)
	registerToolPlaneRoutes(mux, fleet, cfg.toolPlane, route)
	registerPermissionsRoutes(mux, fleet, bridge, route)
	registerEventRoutes(mux, fleet, bridge, route)
	registerMachineSampleRoutes(mux, fleet, startedAt, route)
	registerObservabilityRoutes(mux, fleet, bridge, route)
	registerAdminRoutes(mux, fleet, startedAt, watchdog, tlsMgr, bridge, route)
	registerAuthRoutes(mux, fleet, route)
	pluginStoreMgr := cfg.pluginStoreMgr
	if pluginStoreMgr == nil {
		pluginStoreMgr = newPluginStoreManager(fleet)
	}
	registerPluginStoreRoutes(mux, fleet, pluginStoreMgr, route)
	registerPluginStreamRoutes(mux, fleet, route)
	registerPluginRoutes(mux, fleet, pluginStoreMgr, bridge, logW, route)
	registerWebRoutes(mux, fleet, route)
	registerDeviceRoutes(mux, fleet, bundleFn, route)
	registerMobileRoutes(mux, fleet, route)

	mux.HandleFunc("/", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return nil
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRexOrMux(w, r, fleet, rexHub, mux, quiet)
	})
}

func handleUsagePost(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, caller *registry.Device) error {
	var raw json.RawMessage
	if err := readJSONBody(w, r, &raw); err != nil {
		return err
	}
	var batch struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &batch); err != nil {
		return &core.FleetError{Msg: "invalid usage JSON", Status: http.StatusBadRequest}
	}
	items := batch.Usage
	if items == nil {
		var single agents.HarnessUsage
		if err := json.Unmarshal(raw, &single); err != nil {
			return &core.FleetError{Msg: "invalid usage JSON", Status: http.StatusBadRequest}
		}
		if single.Harness == "" {
			return &core.FleetError{Msg: "harness or usage list is required", Status: http.StatusBadRequest}
		}
		items = []agents.HarnessUsage{single}
	}
	isAdmin := core.IsAdmin(caller)
	for _, u := range items {
		if !isAdmin || u.Device == "" {
			u.Device = caller.Name
		}
		if _, err := fleet.Agents.UpsertUsage(u); err != nil {
			return err
		}
	}
	list, err := fleet.Agents.ListUsage()
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": filterUsageForCaller(list, caller)})
	return nil
}

// NewServer constructs an *http.Server configured with safe mesh timeouts.
// WriteTimeout is intentionally omitted so long-poll /v1/agents/wait and /v1/agents/ask
// requests can stay open up to 120 seconds.
func NewServer(fleet *core.Fleet, addr string, quiet bool, extras ...any) *http.Server {
	cfg := parseHandlerExtras(extras)
	pluginStoreMgr := cfg.pluginStoreMgr
	allExtras := extras
	if pluginStoreMgr == nil {
		pluginStoreMgr = newPluginStoreManager(fleet)
		allExtras = append(append([]any(nil), extras...), pluginStoreMgr)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           wrapServerWithObservability(fleet, NewHandler(fleet, quiet, allExtras...)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 * 1024,
	}
	srv.RegisterOnShutdown(pluginStoreMgr.CloseAll)
	return srv
}

// Serve runs the lighthouse HTTP API server until SIGINT or SIGTERM.
// When host is empty, it strictly binds 127.0.0.1 (and 10.213.0.1 only before tls_enforced=true), never 0.0.0.0.
func Serve(port int, host string) error {
	fleet, err := core.Open("")
	if err != nil {
		return err
	}
	defer func() { _ = fleet.Close() }()
	defer observability.DefaultHose(fleet.Root).Close()

	tok, err := tlsdns.EnsureEdgeToken(fleet.Root)
	if err != nil {
		return fmt.Errorf("ensure edge token: %w", err)
	}
	fleet.EdgeToken = tok

	bridge, rpcSrv, err := setupAssistantSplit(fleet)
	if err != nil {
		return err
	}
	tp, tpUDSSrv, err := setupServeToolPlane(fleet)
	if err != nil {
		return err
	}
	defer func() { _ = tp.Close() }()

	listeners, displayAddr, err := openServeListeners(host, port, fleet.TLSEnforced())
	if err != nil {
		return err
	}
	defer func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}()
	addr := displayAddr
	watchdog := newServeNebulaWatchdog(fleet)
	tlsMgr := tlsdns.NewManager(fleet.Root, fleet.TLSConfig, tlsdns.ACMEDeps{
		Logf: func(format string, args ...any) {
			_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
		},
		OnRenewalResult: func(domain string, renewed bool, cert tlsdns.CertStatus, rErr error) {
			if fleet.Events == nil {
				return
			}
			if rErr != nil {
				_, _, _ = fleet.Events.Publish(events.Event{
					Type:      "infra.tls_error",
					Severity:  "error",
					Source:    "infra",
					Subject:   domain,
					DedupeKey: fmt.Sprintf("tls-err:%s:%s", domain, time.Now().UTC().Format("2006-01-02")),
					Title:     "TLS certificate renewal failed: " + domain,
					Summary:   rErr.Error(),
					Payload:   map[string]any{"domain": domain, "error": rErr.Error()},
				})
				return
			}
			if renewed {
				_, _, _ = fleet.Events.Publish(events.Event{
					Type:      "infra.tls_renewed",
					Severity:  "info",
					Source:    "infra",
					Subject:   domain,
					DedupeKey: fmt.Sprintf("tls-renewed:%s:%s", domain, cert.NotAfter),
					Title:     "TLS certificate renewed: " + domain,
					Summary:   fmt.Sprintf("Valid until %s (%d days remaining)", cert.NotAfter, cert.DaysRemaining),
					Payload:   map[string]any{"domain": domain, "not_after": cert.NotAfter},
				})
			}
		},
	})
	serveCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var wg sync.WaitGroup
	defer func() {
		stop()
		wg.Wait()
	}()

	pluginStoreMgr := newPluginStoreManager(fleet)
	defer pluginStoreMgr.CloseAll()
	rexHub := NewRexHub(fleet)
	defer rexHub.Close()
	srv := NewServer(fleet, addr, false, watchdog, tlsMgr, bridge, &wg, pluginStoreMgr, rexHub, tp)
	_, _ = fmt.Fprintf(os.Stderr, "fleet serve listening on %s\n", addr)
	startMachineSampler(serveCtx, &wg, fleet, bridge)
	startPluginAutoUpdater(serveCtx, &wg, fleet)
	startCertExpiryAlerts(serveCtx, &wg, fleet)
	wg.Go(func() {
		if rErr := rpcSrv.Start(serveCtx); rErr != nil && !errors.Is(rErr, context.Canceled) {
			_, _ = fmt.Fprintf(os.Stderr, "fleet-rpc server error: %v\n", rErr)
		}
	})
	wg.Go(func() {
		if tErr := tpUDSSrv.Start(serveCtx); tErr != nil && !errors.Is(tErr, context.Canceled) {
			_, _ = fmt.Fprintf(os.Stderr, "toolplane uds error: %v\n", tErr)
		}
	})

	watchdog.Start(serveCtx)
	defer watchdog.Stop()
	tlsMgr.Start(serveCtx)
	defer tlsMgr.Stop()
	if fleet.Reflector != nil {
		fleet.Reflector.Start(serveCtx)
		defer fleet.Reflector.Stop()
		fleet.StartCodingSessionObserver(serveCtx)
	}
	if fleet.Embedder != nil {
		fleet.Embedder.Start(serveCtx)
		defer fleet.Embedder.Stop()
	}
	if fleet.PluginWebhooks != nil {
		fleet.PluginWebhooks.Start(serveCtx)
		defer fleet.PluginWebhooks.Stop()
	}
	if fleet.PluginStreams != nil {
		fleet.PluginStreams.Start(serveCtx)
		defer fleet.PluginStreams.Stop()
	}

	return serveMultiUntilCanceled(serveCtx, srv, listeners)
}

func setupServeToolPlane(fleet *core.Fleet) (*toolplane.Service, *ToolPlaneUDSServer, error) {
	ownerRPCTok, _ := os.ReadFile(paths.AssistantOwnerRPCTokenPath(fleet.Root))
	baseURL := ""
	if dom := detectFleetDomain(fleet); dom != "" {
		baseURL = "https://" + dom
	}
	tp, err := toolplane.Open(toolplane.Opts{
		StateRoot:   fleet.Root,
		VaultRoot:   paths.VaultDir(fleet.Root),
		Memory:      fleet.Memory,
		Events:      fleet.Events,
		OPTokenPath: paths.OPServiceAccountTokenPath(fleet.Root),
		BaseURL:     baseURL,
		JevGuard:    &toolplane.JevGuard{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open toolplane: %w", err)
	}
	tp.SetOnCatalogChanged(func() {
		pushAllOnlineNodes(context.Background(), fleet, NodeBundleFromToolPlane(tp))
	})
	tpUDSSrv := NewToolPlaneUDSServer(tp, paths.ToolPlaneSocketPath(paths.AssistantRunDir()), strings.TrimSpace(string(ownerRPCTok)))
	return tp, tpUDSSrv, nil
}

func newServeNebulaWatchdog(fleet *core.Fleet) *NebulaWatchdog {
	watchdog := NewNebulaWatchdog(fleet.Root)
	watchdog.OnTrigger = func(reason string) {
		if fleet.Events == nil {
			return
		}
		_, _, _ = fleet.Events.Publish(events.Event{
			Type:      "infra.nebula_restart",
			Severity:  "warn",
			Source:    "infra",
			Subject:   "nebula",
			DedupeKey: fmt.Sprintf("nebula-restart:%d", time.Now().UTC().Unix()/60),
			Title:     "Nebula relay restart queued",
			Summary:   reason,
			Payload:   map[string]any{"reason": reason},
		})
	}
	return watchdog
}

func openServeListeners(host string, port int, tlsEnforced bool) ([]net.Listener, string, error) {
	if strings.TrimSpace(host) != "" {
		addr := fmt.Sprintf("%s:%d", host, port)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, "", err
		}
		return []net.Listener{ln}, addr, nil
	}
	loopAddr := fmt.Sprintf("127.0.0.1:%d", port)
	loopLN, err := net.Listen("tcp", loopAddr)
	if err != nil {
		return nil, "", err
	}
	lns := []net.Listener{loopLN}
	addrs := []string{loopAddr}
	if !tlsEnforced {
		meshAddr := fmt.Sprintf("%s:%d", paths.LighthouseIP, port)
		if meshLN, mErr := net.Listen("tcp", meshAddr); mErr == nil {
			lns = append(lns, meshLN)
			addrs = append(addrs, meshAddr)
		} else {
			_, _ = fmt.Fprintf(os.Stderr, "fleet serve note: %s unavailable during bootstrap (%v)\n", meshAddr, mErr)
		}
	}
	return lns, strings.Join(addrs, ", "), nil
}

func startCertExpiryAlerts(ctx context.Context, wg *sync.WaitGroup, fleet *core.Fleet) {
	if fleet == nil || fleet.Events == nil {
		return
	}
	check := func() {
		expiring, err := fleet.ExpiringCerts(14)
		if err != nil {
			return
		}
		day := time.Now().UTC().Format("2006-01-02")
		for _, dev := range expiring {
			_, _, _ = fleet.Events.Publish(events.Event{
				Type:      "device.cert_expiring",
				Severity:  "warn",
				Source:    "infra",
				Subject:   dev.Name,
				DedupeKey: fmt.Sprintf("cert-expiring:%s:%s", dev.Name, day),
				Title:     fmt.Sprintf("Certificate expiring soon: %s", dev.Name),
				Summary:   fmt.Sprintf("Device %s (%s) certificate expires at %s. Run 'fleet cert renew %s'.", dev.Name, dev.IP, dev.NotAfter, dev.Name),
				Payload:   map[string]any{"device": dev.Name, "ip": dev.IP, "not_after": dev.NotAfter},
			})
		}
	}
	wg.Go(func() {
		check()
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				check()
			}
		}
	})
}

func serveMultiUntilCanceled(ctx context.Context, srv *http.Server, listeners []net.Listener) error {
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	errCh := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(l net.Listener) {
			if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
				return
			}
			errCh <- nil
		}(ln)
	}
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			_ = srv.Close()
		}
		var firstErr error
		for range listeners {
			if err := <-errCh; err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	case err := <-errCh:
		_ = srv.Close()
		return err
	}
}

func setupAssistantSplit(fleet *core.Fleet) (*AssistantBridge, *AssistantRPCServer, error) {
	adminTok, err := assistant.EnsureSecretFile(paths.AdminTokenPath(fleet.Root), 0o600, nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("ensure admin token: %w", err)
	}
	fleet.AdminToken = adminTok

	ownerRPCTok, err := assistant.EnsureSecretFile(paths.AssistantOwnerRPCTokenPath(fleet.Root), 0o600, nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("ensure owner rpc token: %w", err)
	}
	approvalKey, err := assistant.EnsureSecretFile(paths.AssistantApprovalKeyPath(fleet.Root), 0o600, nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("ensure approval signing key: %w", err)
	}
	signer := assistant.NewApprovalTicketSigner([]byte(approvalKey))

	bridge := NewAssistantBridge(AssistantBridgeOpts{
		SocketPath: paths.AssistantSocketPath(paths.AssistantRunDir()),
		Fleet:      fleet,
		Signer:     signer,
		PolicyDir:  fleet.Root,
	})
	fleet.OnAgentProgress = func(s agents.Session) { go bridge.PublishProgress(s) }
	fleet.OnAgentAttention = func(source, id, state string) { go bridge.PublishAttention(source, id, state) }
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:      fleet,
		SocketPath: paths.FleetRPCSocketPath(paths.AssistantRunDir()),
		RPCToken:   ownerRPCTok,
		PolicyDir:  fleet.Root,
		Signer:     signer,
		OnCatalogChanged: func() {
			pushAllOnlineNodes(context.Background(), fleet, bridge.NodeBundle)
		},
	})
	return bridge, rpcSrv, nil
}
