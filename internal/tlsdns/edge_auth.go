package tlsdns

import (
	"cmp"
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

type edgeAuthState struct {
	cfg        auth.Config
	privKey    ed25519.PrivateKey
	pubKey     ed25519.PublicKey
	sessionKey []byte
}

type edgeAuthLoader struct {
	stateDir string
	oidc     *auth.OIDCClient

	mu          sync.Mutex
	lastChecked time.Time
	cached      edgeAuthState
}

func newEdgeAuthLoader(stateDir string, httpClient *http.Client) *edgeAuthLoader {
	return &edgeAuthLoader{
		stateDir: stateDir,
		oidc:     auth.NewOIDCClient(httpClient),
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
		"/v1/sync",
		"/v1/binary",
		"/v1/auth/jwks",
		"/v1/edge/events",
		"/v1/auth/cli-session",
		"/v1/auth/ssh-cert",
		"/v1/recover/approve":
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

func isMachineLaneRequest(r *http.Request, isPlugin bool, route pluginRoute) bool {
	if r == nil {
		return false
	}
	path := r.URL.Path
	if isPlugin {
		if strings.EqualFold(strings.TrimSpace(route.pluginName), plugins.PocketIDPluginName) {
			return true
		}
		if route.authCfg != nil {
			switch strings.ToLower(strings.TrimSpace(route.authCfg.Mode)) {
			case plugins.EdgeAuthModeNone, plugins.EdgeAuthModeNativeOIDC:
				return true
			}
			for _, pref := range route.authCfg.MachinePaths {
				if pref != "" && (path == pref || strings.HasPrefix(path, pref)) {
					return true
				}
			}
		}
		return false
	}
	if isCoreMachineEndpoint(path) {
		return true
	}
	if strings.HasPrefix(path, "/v1/") && !isBrowserClientRequest(r) {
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
	sfd := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	if sfd != "" && sfd != "document" && sfd != "iframe" {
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

func callbackURLForRequest(r *http.Request, snap DNSSnapshot, isPlugin bool, route pluginRoute) string {
	host := r.Host
	if !routeUsesHostCookie(isPlugin, route) && strings.TrimSpace(snap.Domain) != "" {
		host = strings.TrimSpace(snap.Domain)
		if _, port, ok := strings.Cut(r.Host, ":"); ok && port != "" {
			host += ":" + port
		}
	}
	return "https://" + host + "/_fleet/auth/callback"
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

func sameOriginOrAllowedAncestor(origin string, host string, snap DNSSnapshot, route pluginRoute) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, host) {
		return true
	}
	dom := strings.ToLower(strings.TrimSpace(snap.Domain))
	if dom != "" {
		oh := strings.ToLower(u.Hostname())
		if oh == dom || strings.HasSuffix(oh, "."+dom) {
			return true
		}
	}
	norm := strings.ToLower(strings.TrimRight(origin, "/"))
	return slices.Contains(route.frameAncestors, norm)
}

func checkPluginBrowserCSRF(r *http.Request, snap DNSSnapshot, route pluginRoute) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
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
	return true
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
	default:
		return false
	}
}

func handleEdgeAuthStatus(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, devName, certID string, hostScoped bool) {
	resp := map[string]any{
		"enabled":          st.cfg.Enabled,
		"authenticated":    false,
		"device":           devName,
		"revocation_epoch": snap.RevocationEpoch,
	}
	if st.cfg.Enabled && len(st.sessionKey) == 32 {
		if sess, ok := auth.ReadSessionCookie(r, st.sessionKey, !hostScoped); ok && auth.ValidateSessionForDevice(sess, devName, certID, time.Now().UTC()) {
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
	doc, err := l.oidc.Discover(r.Context(), st.cfg.Issuer)
	if err != nil {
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
	retDomain := cmp.Or(strings.TrimSpace(snap.Domain), strings.TrimPrefix(cookieDomain, "."))
	returnTo := auth.ValidateReturnTo(r.URL.Query().Get("return_to"), retDomain)
	sealedState, err := auth.SealJSON(st.sessionKey, auth.OIDCState{
		State:     stateTok,
		Nonce:     nonce,
		Verifier:  verifier,
		ReturnTo:  returnTo,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: auth.OIDCStateCookieName, Value: sealedState, Path: "/", MaxAge: 600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	cbURL := callbackURLForRequest(r, snap, isPlugin, route)
	authURL, err := auth.BuildAuthURL(doc, st.cfg.ClientID, cbURL, stateTok, nonce, auth.PKCEChallengeS256(verifier))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func validateOIDCCallbackState(w http.ResponseWriter, r *http.Request, sessionKey []byte) (auth.OIDCState, string, bool) {
	stateCookie, err := r.Cookie(auth.OIDCStateCookieName)
	if err != nil {
		http.Error(w, "missing auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	http.SetCookie(w, &http.Cookie{
		Name: auth.OIDCStateCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	var oState auth.OIDCState
	if err := auth.UnsealJSON(sessionKey, stateCookie.Value, &oState); err != nil || oState.ExpiresAt < time.Now().UTC().Unix() {
		http.Error(w, "expired or invalid auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	if len(gotState) != len(oState.State) || subtle.ConstantTimeCompare([]byte(gotState), []byte(oState.State)) != 1 {
		http.Error(w, "invalid auth state", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return auth.OIDCState{}, "", false
	}
	return oState, code, true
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
		writeEdgeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "auth provider unavailable"})
		return
	}
	cbURL := callbackURLForRequest(r, snap, isPlugin, route)
	tokResp, err := l.oidc.ExchangeCode(r.Context(), doc, st.cfg.ClientID, st.cfg.ClientSecret, cbURL, code, oState.Verifier)
	if err != nil {
		writeEdgeJSON(w, http.StatusBadGateway, map[string]string{"error": "token exchange failed"})
		return
	}
	idClaims, err := l.oidc.VerifyIDToken(r.Context(), doc, st.cfg.ClientID, oState.Nonce, tokResp.IDToken)
	if err != nil {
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
	auth.WriteSessionCookie(w, sessVal, cookieDomain, hostScoped, ttl)
	http.Redirect(w, r, cmp.Or(oState.ReturnTo, "/"), http.StatusFound)
}

type edgeIdentityResult struct {
	jwt   string
	sub   string
	email string
	user  string
	group string
}

func (l *edgeAuthLoader) maybeRefreshSession(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, hostScoped bool, sess auth.SessionData, now time.Time) (auth.SessionData, bool) {
	if sess.AccessExpiresAt > now.Unix() || sess.RefreshToken == "" {
		return sess, true
	}
	doc, err := l.oidc.Discover(r.Context(), st.cfg.Issuer)
	if err != nil {
		return sess, true
	}
	ref, err := l.oidc.RefreshTokens(r.Context(), doc, st.cfg.ClientID, st.cfg.ClientSecret, sess.RefreshToken)
	if err != nil {
		return sess, false
	}
	if ref.IDToken != "" {
		if idClaims, vErr := l.oidc.VerifyIDToken(r.Context(), doc, st.cfg.ClientID, "", ref.IDToken); vErr == nil {
			sess.Email = cmp.Or(idClaims.Email, sess.Email)
			if len(idClaims.Groups) > 0 {
				sess.Groups = idClaims.Groups
			}
		}
	}
	ttl := time.Duration(st.cfg.SessionTTLDays) * 24 * time.Hour
	sess.RefreshToken = cmp.Or(ref.RefreshToken, sess.RefreshToken)
	sess.AccessExpiresAt = now.Add(time.Duration(max(ref.ExpiresIn, 300)) * time.Second).Unix()
	sess.SessionExpiresAt = now.Add(ttl).Unix()
	if sealed, sErr := auth.SealSession(st.sessionKey, sess); sErr == nil {
		auth.WriteSessionCookie(w, sealed, effectiveCookieDomain(st.cfg, snap), hostScoped, ttl)
	}
	return sess, true
}

func respondUnauthenticatedEdge(w http.ResponseWriter, r *http.Request, st edgeAuthState, snap DNSSnapshot, isPlugin bool) {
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
	http.Redirect(w, r, loginURL+"?return_to="+url.QueryEscape(retTo), http.StatusFound)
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
	if ok && !auth.ValidateSessionForDevice(sess, devClaims.Name, certID, now) {
		ok = false
	}
	if ok {
		sess, ok = l.maybeRefreshSession(w, r, st, snap, hostScoped, sess, now)
	}
	if !ok {
		respondUnauthenticatedEdge(w, r, st, snap, isPlugin)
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
	if st.cfg.Enabled && !isMachineLaneRequest(r, isPlugin, route) && !isIssuerHostRequest(r.Host, st.cfg.Issuer) {
		var ok bool
		claims, ok = l.authenticateBrowserSession(w, r, st, snap, devClaims, devInfo.CertID, isPlugin, route, now)
		if !ok {
			return edgeIdentityResult{}, false
		}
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
