package tlsdns

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	oidcHandoffTTL     = 30 * time.Second
	maxPendingHandoffs = 128
)

type edgeAuthHandoff struct {
	sealedSession string
	targetHost    string
	returnTo      string
	ttl           time.Duration
	expiresAt     time.Time
}

type edgeAuthState struct {
	cfg        auth.Config
	privKey    ed25519.PrivateKey
	pubKey     ed25519.PublicKey
	sessionKey []byte
}

type edgeAuthLoader struct {
	stateDir    string
	oidc        *auth.OIDCClient
	loadPlugins func() map[string]pluginRoute

	mu          sync.Mutex
	lastChecked time.Time
	cached      edgeAuthState

	refreshMu       sync.Mutex
	refreshInFlight map[string]*edgeRefreshCall
	refreshRecent   map[string]edgeRefreshResult

	handoffMu sync.Mutex
	handoffs  map[string]edgeAuthHandoff
}

func newEdgeAuthLoader(stateDir string, httpClient *http.Client) *edgeAuthLoader {
	return &edgeAuthLoader{
		stateDir:        stateDir,
		oidc:            auth.NewOIDCClient(httpClient),
		refreshInFlight: make(map[string]*edgeRefreshCall),
		refreshRecent:   make(map[string]edgeRefreshResult),
		handoffs:        make(map[string]edgeAuthHandoff),
	}
}

func (l *edgeAuthLoader) load() edgeAuthState {
	if l == nil || strings.TrimSpace(l.stateDir) == "" {
		return edgeAuthState{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.lastChecked.IsZero() && time.Since(l.lastChecked) < certCheckInterval {
		return l.cached
	}
	l.lastChecked = time.Now()
	var next edgeAuthState
	if cfg, err := auth.LoadConfig(l.stateDir); err == nil {
		next.cfg = cfg
	}
	if priv, pub, err := auth.LoadIdentityKey(l.stateDir); err == nil {
		next.privKey = priv
		next.pubKey = pub
	}
	if raw, err := os.ReadFile(auth.SessionKeyPath(l.stateDir)); err == nil {
		if k, dErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw))); dErr == nil && len(k) == 32 {
			next.sessionKey = k
		}
	}
	l.cached = next
	return next
}

func isBrowserClientRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func isCoreMachineEndpoint(path string) bool {
	switch path {
	case "/v1/node/ws",
		"/v1/node/rex-tunnel",
		"/v1/node/vnc-agent",
		"/v1/sync",
		"/v1/binary",
		"/v1/auth/jwks",
		"/v1/edge/events":
		return true
	}
	return false
}

func isIssuerHostRequest(hostHeader, issuer string) bool {
	issHost := ""
	if u, err := url.Parse(strings.TrimSpace(issuer)); err == nil {
		issHost = u.Hostname()
	}
	if issHost == "" {
		return false
	}
	reqHost := strings.TrimSpace(hostHeader)
	if h, _, splitErr := strings.Cut(reqHost, ":"); splitErr && !strings.HasPrefix(reqHost, "[") {
		reqHost = h
	}
	return strings.EqualFold(strings.Trim(reqHost, "[]."), strings.Trim(issHost, "[]."))
}

func hasDotDotSegment(raw string) bool {
	if raw == "" {
		return false
	}
	unescaped, err := url.PathUnescape(raw)
	if err != nil {
		return true
	}
	for _, candidate := range []string{raw, unescaped} {
		for seg := range strings.SplitSeq(strings.ReplaceAll(candidate, `\`, "/"), "/") {
			if seg == ".." {
				return true
			}
		}
	}
	return false
}

func matchesMachinePathPrefix(cleanPath, rawPref string) bool {
	trimmed := strings.TrimSpace(rawPref)
	if trimmed == "" {
		return false
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	cleanPref := path.Clean(trimmed)
	if cleanPref == "/" {
		return true
	}
	return cleanPath == cleanPref || strings.HasPrefix(cleanPath, cleanPref+"/")
}

func isMachineLaneRequest(r *http.Request, isPlugin bool, route pluginRoute) bool {
	if r == nil || hasDotDotSegment(r.URL.Path) || hasDotDotSegment(r.URL.RawPath) {
		return false
	}
	rawPath := r.URL.Path
	if rawPath == "" {
		rawPath = "/"
	}
	cleanPath := path.Clean(rawPath)
	if !strings.HasPrefix(cleanPath, "/") {
		cleanPath = "/" + cleanPath
	}
	if isPlugin {
		if strings.EqualFold(strings.TrimSpace(route.pluginName), plugins.PocketIDPluginName) {
			return true
		}
		if route.authCfg != nil {
			switch strings.ToLower(strings.TrimSpace(route.authCfg.Mode)) {
			case plugins.EdgeAuthModeNone, plugins.EdgeAuthModeNativeOIDC:
				return true
			}
			if !isBrowserClientRequest(r) {
				for _, pref := range route.authCfg.MachinePaths {
					if matchesMachinePathPrefix(cleanPath, pref) {
						return true
					}
				}
			}
		}
		return false
	}
	if isCoreMachineEndpoint(cleanPath) {
		return true
	}
	if strings.HasPrefix(cleanPath, "/v1/") && !isBrowserClientRequest(r) {
		return true
	}
	return false
}

func wantsJSONAuthError(r *http.Request, isPlugin bool) bool {
	if r == nil {
		return false
	}
	if !isPlugin && strings.HasPrefix(r.URL.Path, "/v1/") {
		return true
	}
	sfm := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")))
	sfd := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	if sfm != "navigate" && sfd != "" && sfd != "document" && sfd != "iframe" && sfd != "frame" && sfd != "fencedframe" && sfd != "nested-document" {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html")
}

func writeEdgeJSON(w http.ResponseWriter, status int, payload any) {
	b, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func effectiveCookieDomain(cfg auth.Config, snap DNSSnapshot) string {
	if d := strings.TrimSpace(cfg.CookieDomain); d != "" {
		return d
	}
	if d := strings.TrimSpace(snap.Domain); d != "" {
		return "." + strings.TrimPrefix(strings.ToLower(d), ".")
	}
	return ""
}

func routeUsesHostCookie(isPlugin bool, route pluginRoute) bool {
	return isPlugin && route.authCfg != nil && strings.EqualFold(route.authCfg.CookieScope, plugins.EdgeCookieScopeHost)
}

func canonicalAuthHost(r *http.Request, snap DNSSnapshot, _ bool, _ pluginRoute) string {
	host := r.Host
	if strings.TrimSpace(snap.Domain) != "" {
		host = strings.TrimSpace(snap.Domain)
		if _, port, ok := strings.Cut(r.Host, ":"); ok && port != "" {
			host += ":" + port
		}
	}
	return host
}

func callbackURLForRequest(r *http.Request, snap DNSSnapshot, isPlugin bool, route pluginRoute) string {
	return "https://" + canonicalAuthHost(r, snap, isPlugin, route) + "/_fleet/auth/callback"
}

func (l *edgeAuthLoader) storeHandoff(code string, h edgeAuthHandoff, now time.Time) {
	l.handoffMu.Lock()
	defer l.handoffMu.Unlock()
	if l.handoffs == nil {
		l.handoffs = make(map[string]edgeAuthHandoff)
	}
	for k, v := range l.handoffs {
		if now.After(v.expiresAt) {
			delete(l.handoffs, k)
		}
	}
	if len(l.handoffs) >= maxPendingHandoffs {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, v := range l.handoffs {
			if first || v.expiresAt.Before(oldest) {
				oldestKey = k
				oldest = v.expiresAt
				first = false
			}
		}
		if oldestKey != "" {
			delete(l.handoffs, oldestKey)
		}
	}
	l.handoffs[code] = h
}

func (l *edgeAuthLoader) consumeHandoff(code string, now time.Time) (edgeAuthHandoff, bool) {
	l.handoffMu.Lock()
	defer l.handoffMu.Unlock()
	h, ok := l.handoffs[code]
	if !ok {
		return edgeAuthHandoff{}, false
	}
	delete(l.handoffs, code)
	if now.After(h.expiresAt) {
		return edgeAuthHandoff{}, false
	}
	return h, true
}

func hostWithoutPort(raw string) string {
	h := strings.TrimSpace(raw)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

func (l *edgeAuthLoader) hostScopedPluginTarget(returnTo, domain string) (targetHost string, ok bool) {
	if l == nil || l.loadPlugins == nil {
		return "", false
	}
	u, err := url.Parse(strings.TrimSpace(returnTo))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return "", false
	}
	route, isPlugin := resolvePluginTarget(u.Host, domain, l.loadPlugins())
	if !isPlugin || !routeUsesHostCookie(true, route) {
		return "", false
	}
	return strings.ToLower(u.Host), true
}

func deviceClaimsFromEdge(peerIP string, devInfo EdgeDeviceInfo, hasDev bool) auth.DeviceClaims {
	if !hasDev || devInfo.Name == "" {
		if isLoopbackIPString(peerIP) {
			return auth.DeviceClaims{Name: "lighthouse", IP: peerIP, Group: "lighthouse", Profile: "personal"}
		}
		return auth.DeviceClaims{IP: peerIP}
	}
	return auth.DeviceClaims{
		Name:    devInfo.Name,
		IP:      cmp.Or(devInfo.IP, peerIP),
		Group:   devInfo.Group,
		Profile: devInfo.Profile,
		Tags:    append([]string(nil), devInfo.Tags...),
	}
}

func sameOriginOrAllowedAncestor(origin string, host string, _ DNSSnapshot, route pluginRoute) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, host) {
		return true
	}
	norm := strings.ToLower(strings.TrimRight(origin, "/"))
	return slices.Contains(route.frameAncestors, norm)
}

func isWebSocketUpgradeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

func checkPluginBrowserCSRF(r *http.Request, snap DNSSnapshot, route pluginRoute) bool {
	if (r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions) && !isWebSocketUpgradeRequest(r) {
		return true
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
		if sfs != "same-site" || strings.TrimSpace(r.Header.Get("Origin")) == "" {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return sameOriginOrAllowedAncestor(origin, r.Host, snap, route)
	}
	return !isWebSocketUpgradeRequest(r)
}

func hasAnyRequiredGroup(userGroups, required []string) bool {
	if len(required) == 0 {
		return true
	}
	set := make(map[string]bool, len(userGroups))
	for _, g := range userGroups {
		set[strings.ToLower(strings.TrimSpace(g))] = true
	}
	for _, want := range required {
		if set[strings.ToLower(strings.TrimSpace(want))] {
			return true
		}
	}
	return false
}

func (l *edgeAuthLoader) handleAuthEndpoint(w http.ResponseWriter, r *http.Request, snap DNSSnapshot, peerIP string, devInfo EdgeDeviceInfo, hasDev, isPlugin bool, route pluginRoute) bool {
	if !strings.HasPrefix(r.URL.Path, "/_fleet/auth/") {
		return false
	}
	st := l.load()
	cookieDomain := effectiveCookieDomain(st.cfg, snap)
	hostScoped := routeUsesHostCookie(isPlugin, route)
	devName := deviceClaimsFromEdge(peerIP, devInfo, hasDev).Name

	switch r.URL.Path {
	case "/_fleet/auth/status":
		handleEdgeAuthStatus(w, r, st, snap, devName, devInfo.CertID, hostScoped)
		return true
	case "/_fleet/auth/logout":
		handleEdgeAuthLogout(w, r, cookieDomain, isPlugin)
		return true
	case "/_fleet/auth/login":
		l.handleEdgeAuthLogin(w, r, st, snap, cookieDomain, isPlugin, route)
		return true
	case "/_fleet/auth/callback":
		l.handleEdgeAuthCallback(w, r, st, snap, cookieDomain, devName, devInfo.CertID, hostScoped, isPlugin, route)
		return true
	case "/_fleet/auth/handoff":
		l.handleEdgeAuthHandoff(w, r)
		return true
	default:
		return false
	}
}

func (l *edgeAuthLoader) handleEdgeAuthHandoff(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		http.Error(w, "missing handoff code", http.StatusBadRequest)
		return
	}
	entry, ok := l.consumeHandoff(code, time.Now().UTC())
	if !ok {
		http.Error(w, "invalid or expired handoff code", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(hostWithoutPort(r.Host), hostWithoutPort(entry.targetHost)) {
		http.Error(w, "handoff host mismatch", http.StatusForbidden)
		return
	}
	auth.WriteSessionCookie(w, entry.sealedSession, "", true, entry.ttl)
	http.Redirect(w, r, cmp.Or(entry.returnTo, "/"), http.StatusFound)
}

func handleEdgeAuthStatus(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, devName, certID string, hostScoped bool) {
	resp := map[string]any{
		"enabled":          st.cfg.Enabled,
		"authenticated":    false,
		"device":           devName,
		"revocation_epoch": snap.RevocationEpoch,
	}
	if st.cfg.Enabled && len(st.sessionKey) == 32 {
		if sess, ok := auth.ReadSessionCookie(r, st.sessionKey, !hostScoped); ok && auth.ValidateSessionForDeviceAtEpoch(sess, devName, certID, snap.RevocationEpoch, time.Now().UTC()) {
			resp["authenticated"] = true
			resp["sub"] = sess.Sub
			resp["email"] = sess.Email
			resp["groups"] = sess.Groups
			resp["auth_time"] = sess.AuthTime
		}
	}
	writeEdgeJSON(w, http.StatusOK, resp)
}

func handleEdgeAuthLogout(w http.ResponseWriter, r *http.Request, cookieDomain string, isPlugin bool) {
	auth.ClearSessionCookies(w, cookieDomain)
	if r.Method == http.MethodPost && wantsJSONAuthError(r, isPlugin) {
		writeEdgeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (l *edgeAuthLoader) handleEdgeAuthLogin(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, cookieDomain string, isPlugin bool, route pluginRoute) {
	if !st.cfg.Enabled || len(st.sessionKey) != 32 {
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "core edge auth is not configured"})
		return
	}
	retDomain := cmp.Or(strings.TrimSpace(snap.Domain), strings.TrimPrefix(cookieDomain, "."))
	authHost := canonicalAuthHost(r, snap, isPlugin, route)
	rawReturnTo := r.URL.Query().Get("return_to")
	if rawReturnTo == "" && !strings.EqualFold(r.Host, authHost) {
		rawReturnTo = "https://" + r.Host + "/"
	}
	returnTo := auth.ValidateReturnTo(rawReturnTo, retDomain)
	if !strings.EqualFold(r.Host, authHost) {
		redirectURL := "https://" + authHost + "/_fleet/auth/login?return_to=" + url.QueryEscape(returnTo)
		if p := strings.TrimSpace(r.URL.Query().Get("prompt")); p == "login" {
			redirectURL += "&prompt=login"
		}
		if strings.TrimSpace(r.URL.Query().Get("max_age")) == "0" {
			redirectURL += "&max_age=0"
		}
		http.Redirect(w, r, redirectURL, http.StatusFound)
		return
	}
	doc, err := l.oidc.Discover(r.Context(), st.cfg.Issuer)
	if err != nil {
		log.Printf("edge auth: OIDC discovery failed on login: %v", err)
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "auth provider unavailable"})
		return
	}
	stateTok, err1 := auth.RandomURLToken(24)
	nonce, err2 := auth.RandomURLToken(24)
	verifier, err3 := auth.RandomURLToken(32)
	if err1 != nil || err2 != nil || err3 != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	err = appendOIDCStateCookie(w, r, st.sessionKey, auth.OIDCState{
		State:     stateTok,
		Nonce:     nonce,
		Verifier:  verifier,
		ReturnTo:  returnTo,
		ExpiresAt: now.Add(10 * time.Minute).Unix(),
	}, now)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	cbURL := callbackURLForRequest(r, snap, isPlugin, route)
	var authOpts auth.AuthURLOpts
	if p := strings.TrimSpace(r.URL.Query().Get("prompt")); p == "login" {
		authOpts.Prompt = "login"
		zero := 0
		authOpts.MaxAge = &zero
	}
	if strings.TrimSpace(r.URL.Query().Get("max_age")) == "0" {
		zero := 0
		authOpts.MaxAge = &zero
	}
	authURL, err := auth.BuildAuthURLWithOpts(doc, st.cfg.ClientID, cbURL, stateTok, nonce, auth.PKCEChallengeS256(verifier), authOpts)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (l *edgeAuthLoader) handleEdgeAuthCallback(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, cookieDomain, devName, certID string, hostScoped, isPlugin bool, route pluginRoute) {
	if !st.cfg.Enabled || len(st.sessionKey) != 32 {
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "core edge auth is not configured"})
		return
	}
	oState, code, ok := validateOIDCCallbackState(w, r, st.sessionKey)
	if !ok {
		return
	}
	doc, err := l.oidc.Discover(r.Context(), st.cfg.Issuer)
	if err != nil {
		log.Printf("edge auth: OIDC discovery failed on callback: %v", err)
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "auth provider unavailable"})
		return
	}
	cbURL := callbackURLForRequest(r, snap, isPlugin, route)
	tokResp, err := l.oidc.ExchangeCode(r.Context(), doc, st.cfg.ClientID, st.cfg.ClientSecret, cbURL, code, oState.Verifier)
	if err != nil {
		log.Printf("edge auth: callback token exchange failed host=%s: %v", r.Host, err)
		writeEdgeJSON(w, http.StatusBadGateway, map[string]string{"error": "token exchange failed"})
		return
	}
	idClaims, err := l.oidc.VerifyIDToken(r.Context(), doc, st.cfg.ClientID, oState.Nonce, tokResp.IDToken)
	if err != nil {
		log.Printf("edge auth: callback ID token verification failed host=%s: %v", r.Host, err)
		writeEdgeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid ID token"})
		return
	}
	if idClaims.Email == "" || len(idClaims.Groups) == 0 {
		if ui, uErr := l.oidc.FetchUserinfo(r.Context(), doc, tokResp.AccessToken); uErr == nil {
			idClaims.Email = cmp.Or(idClaims.Email, ui.Email)
			if len(idClaims.Groups) == 0 {
				idClaims.Groups = ui.Groups
			}
		}
	}
	now := time.Now().UTC()
	ttl := time.Duration(st.cfg.SessionTTLDays) * 24 * time.Hour
	accessTTL := time.Duration(max(tokResp.ExpiresIn, 300)) * time.Second
	sessVal, err := auth.SealSession(st.sessionKey, auth.SessionData{
		Sub:              idClaims.Subject,
		Email:            idClaims.Email,
		Groups:           idClaims.Groups,
		AMR:              append([]string(nil), idClaims.AMR...),
		ACR:              idClaims.ACR,
		AuthTime:         cmp.Or(idClaims.AuthTime, now.Unix()),
		DeviceName:       devName,
		DeviceCertID:     certID,
		RevocationEpoch:  snap.RevocationEpoch,
		RefreshToken:     tokResp.RefreshToken,
		AccessExpiresAt:  now.Add(accessTTL).Unix(),
		SessionExpiresAt: now.Add(ttl).Unix(),
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	returnTo := cmp.Or(oState.ReturnTo, "/")
	if targetHost, isHostScopedTarget := l.hostScopedPluginTarget(returnTo, snap.Domain); isHostScopedTarget && !strings.EqualFold(hostWithoutPort(r.Host), hostWithoutPort(targetHost)) {
		handoffCode, cErr := auth.RandomURLToken(32)
		if cErr != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		l.storeHandoff(handoffCode, edgeAuthHandoff{
			sealedSession: sessVal,
			targetHost:    targetHost,
			returnTo:      returnTo,
			ttl:           ttl,
			expiresAt:     now.Add(oidcHandoffTTL),
		}, now)
		http.Redirect(w, r, "https://"+targetHost+"/_fleet/auth/handoff?code="+url.QueryEscape(handoffCode), http.StatusFound)
		return
	}
	auth.WriteSessionCookie(w, sessVal, cookieDomain, hostScoped, ttl)
	http.Redirect(w, r, returnTo, http.StatusFound)
}

type edgeIdentityResult struct {
	jwt   string
	sub   string
	email string
	user  string
	group string
}

func respondUnauthenticatedEdge(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, isPlugin bool, route pluginRoute) {
	loginURL := "/_fleet/auth/login"
	if wantsJSONAuthError(r, isPlugin) {
		writeEdgeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":     "authentication required",
			"login_url": loginURL,
		})
		return
	}
	retDomain := cmp.Or(strings.TrimSpace(snap.Domain), strings.TrimPrefix(effectiveCookieDomain(st.cfg, snap), "."))
	fullTarget := "https://" + r.Host + r.URL.RequestURI()
	retTo := auth.ValidateReturnTo(fullTarget, retDomain)
	authHost := canonicalAuthHost(r, snap, isPlugin, route)
	target := loginURL + "?return_to=" + url.QueryEscape(retTo)
	if !strings.EqualFold(r.Host, authHost) {
		target = "https://" + authHost + target
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

func (l *edgeAuthLoader) authenticateBrowserSession(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, devClaims auth.DeviceClaims, certID string, isPlugin bool, route pluginRoute, now time.Time) (auth.IdentityClaims, bool) {
	if isPlugin && !checkPluginBrowserCSRF(r, snap, route) {
		http.Error(w, "cross-site request blocked", http.StatusForbidden)
		return auth.IdentityClaims{}, false
	}
	if len(st.sessionKey) != 32 {
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "edge session key unavailable"})
		return auth.IdentityClaims{}, false
	}
	hostScoped := routeUsesHostCookie(isPlugin, route)
	sess, ok := auth.ReadSessionCookie(r, st.sessionKey, !hostScoped)
	if ok && !auth.ValidateSessionForDeviceAtEpoch(sess, devClaims.Name, certID, snap.RevocationEpoch, now) {
		ok = false
	}
	if ok {
		sess, ok = l.maybeRefreshSession(w, r, st, snap, hostScoped, sess, now)
	}
	if !ok {
		if hasAnySessionCookie(r) {
			auth.ClearSessionCookies(w, effectiveCookieDomain(st.cfg, snap))
		}
		respondUnauthenticatedEdge(w, r, st, snap, isPlugin, route)
		return auth.IdentityClaims{}, false
	}
	if isPlugin && route.authCfg != nil && !hasAnyRequiredGroup(sess.Groups, route.authCfg.Groups) {
		http.Error(w, "forbidden: insufficient group membership", http.StatusForbidden)
		return auth.IdentityClaims{}, false
	}
	return auth.IdentityClaims{
		ActorType:       "human",
		Sub:             sess.Sub,
		Email:           sess.Email,
		Groups:          sess.Groups,
		AMR:             append([]string(nil), sess.AMR...),
		ACR:             sess.ACR,
		AuthTime:        sess.AuthTime,
		Device:          devClaims,
		RevocationEpoch: snap.RevocationEpoch,
	}, true
}

func (l *edgeAuthLoader) authenticateAndMintJWT(w http.ResponseWriter, r *http.Request, snap DNSSnapshot, peerIP string, devInfo EdgeDeviceInfo, hasDev, isPlugin bool, route pluginRoute) (edgeIdentityResult, bool) {
	st := l.load()
	devClaims := deviceClaimsFromEdge(peerIP, devInfo, hasDev)
	now := time.Now().UTC()

	claims := auth.IdentityClaims{
		ActorType:       "machine",
		Device:          devClaims,
		RevocationEpoch: snap.RevocationEpoch,
	}
	if st.cfg.Enabled && !isMachineLaneRequest(r, isPlugin, route) && (!isPlugin || !isIssuerHostRequest(r.Host, st.cfg.Issuer)) {
		var ok bool
		claims, ok = l.authenticateBrowserSession(w, r, st, snap, devClaims, devInfo.CertID, isPlugin, route, now)
		if !ok {
			return edgeIdentityResult{}, false
		}
	}

	if isLoopbackIPString(peerIP) && claims.ActorType != "human" {
		// Never mint a lighthouse machine JWT for unauthenticated local processes dialing 127.0.0.1:443.
		return edgeIdentityResult{}, true
	}

	var res edgeIdentityResult
	if len(st.privKey) == ed25519.PrivateKeySize {
		if tok, err := auth.SignIdentityJWT(st.privKey, claims, now); err == nil {
			res.jwt = tok
		}
	}
	res.sub = claims.Sub
	res.email = claims.Email
	res.user = cmp.Or(claims.Email, claims.Sub, devClaims.Name)
	if len(claims.Groups) > 0 {
		res.group = strings.Join(claims.Groups, ",")
	}
	return res, true
}
