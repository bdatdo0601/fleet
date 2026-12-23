package tlsdns

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestEdgeOIDCSSOLanesGroupsScopesAndJWTInjection(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	_, idPub, err := auth.EnsureIdentityKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureSessionKey(stateDir); err != nil {
		t.Fatal(err)
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "idp-key-1"
	const clientID = "fleet-edge-sso"

	var idpURL string
	lastNonce := ""
	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(auth.DiscoveryDoc{
				Issuer:                idpURL,
				AuthorizationEndpoint: idpURL + "/authorize",
				TokenEndpoint:         idpURL + "/token",
				JWKSURI:               idpURL + "/jwks",
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": kid,
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
				}},
			})
		case "/token":
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
			claims := map[string]any{
				"iss":       idpURL,
				"sub":       "pocket-user-42",
				"aud":       clientID,
				"nonce":     lastNonce,
				"email":     "dat@example.com",
				"groups":    []string{"admin"},
				"auth_time": time.Now().Unix(),
				"exp":       time.Now().Add(time.Hour).Unix(),
			}
			cb, _ := json.Marshal(claims)
			pay := base64.RawURLEncoding.EncodeToString(cb)
			sum := sha256.Sum256([]byte(hdr + "." + pay))
			sig, sErr := rsa.SignPKCS1v15(rand.Reader, rsaKey, 5, sum[:])
			if sErr != nil {
				t.Fatal(sErr)
			}
			_ = json.NewEncoder(w).Encode(auth.OIDCTokenResponse{
				AccessToken:  "acc",
				RefreshToken: "ref",
				IDToken:      hdr + "." + pay + "." + base64.RawURLEncoding.EncodeToString(sig),
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       idpURL,
		ClientID:     clientID,
		ClientSecret: "sec-1",
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	var gotClaims auth.IdentityClaims
	var gotSpoofUser string
	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSpoofUser = r.Header.Get(auth.HeaderUser)
		c, present, vErr := auth.VerifyIdentityHeader(r, idPub, time.Now().UTC())
		if !present || vErr != nil {
			http.Error(w, "invalid identity JWT", http.StatusUnauthorized)
			return
		}
		gotClaims = c
		_, _ = w.Write([]byte("fleet-ok:" + c.ActorType))
	}))
	defer fleetUpstream.Close()

	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, present, vErr := auth.VerifyIdentityHeader(r, idPub, time.Now().UTC())
		if !present || vErr != nil {
			http.Error(w, "invalid identity JWT", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("plugin-ok:" + c.ActorType + ":" + r.URL.Path))
	}))
	defer pluginUpstream.Close()

	installTestPlugin := func(name, sub, authJSON string) {
		dir := filepath.Join(t.TempDir(), name)
		_ = os.MkdirAll(dir, 0o755)
		manifest := `{"name":"` + name + `","version":"1.0.0","service":{"upstream":"` + pluginUpstream.URL + `"},"edge":{"subdomain":"` + sub + `","exposure":"mesh_only"` + authJSON + `}}`
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(stateDir, dir); err != nil {
			t.Fatal(err)
		}
	}
	installTestPlugin("big-boi", "bigboi", `,"auth":{"mode":"sso","machine_paths":["/mcp","/healthz"],"cookie_scope":"parent"}`)
	installTestPlugin("ops-only", "opsonly", `,"auth":{"mode":"sso","groups":["ops"],"cookie_scope":"parent"}`)

	certID := "cert-aaa"
	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:          "fleet.example.com",
			Enabled:         true,
			LighthouseIP:    "10.213.0.1",
			RevocationEpoch: 2,
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", Profile: "personal", CertID: certID},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Machine lane: non-browser /v1/sessions and plugin /mcp pass without OIDC and get signed machine JWT, stripping spoofed headers.
	machReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/sessions", nil)
	machReq.Host = "fleet.example.com"
	machReq.RemoteAddr = "10.213.0.2:50001"
	machReq.Header.Set(auth.HeaderIdentity, "spoofed.jwt.sig")
	machReq.Header.Set(auth.HeaderUser, "spoofed-user")
	machRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(machRec, machReq)
	if machRec.Code != http.StatusOK || machRec.Body.String() != "fleet-ok:machine" {
		t.Fatalf("expected machine lane 200, got %d %q", machRec.Code, machRec.Body.String())
	}
	if gotSpoofUser != "laptop" || gotClaims.Device.Name != "laptop" || gotClaims.ActorType != "machine" {
		t.Fatalf("expected spoofed header stripped and device claims set, user=%q claims=%+v", gotSpoofUser, gotClaims)
	}

	mcpReq := httptest.NewRequest(http.MethodPost, "https://bigboi.fleet.example.com/mcp", nil)
	mcpReq.Host = "bigboi.fleet.example.com"
	mcpReq.RemoteAddr = "10.213.0.2:50002"
	mcpRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK || mcpRec.Body.String() != "plugin-ok:machine:/mcp" {
		t.Fatalf("expected plugin /mcp machine lane 200, got %d %q", mcpRec.Code, mcpRec.Body.String())
	}

	// 2. Browser XHR without cookie -> 401 JSON with login_url.
	xhrReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	xhrReq.Host = "fleet.example.com"
	xhrReq.RemoteAddr = "10.213.0.2:50003"
	xhrReq.Header.Set("Sec-Fetch-Mode", "cors")
	xhrRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(xhrRec, xhrReq)
	if xhrRec.Code != http.StatusUnauthorized || !strings.Contains(xhrRec.Body.String(), `"login_url":"/_fleet/auth/login"`) {
		t.Fatalf("expected 401 JSON with login_url, got %d %q", xhrRec.Code, xhrRec.Body.String())
	}

	// 3. Browser HTML on parent-scoped subdomain -> 302 to canonical parent /_fleet/auth/login -> 302 to IdP -> callback sets SSO cookie.
	htmlReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/studio", nil)
	htmlReq.Host = "bigboi.fleet.example.com"
	htmlReq.RemoteAddr = "10.213.0.2:50004"
	htmlReq.Header.Set("Accept", "text/html")
	htmlRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusFound || !strings.HasPrefix(htmlRec.Header().Get("Location"), "https://fleet.example.com/_fleet/auth/login?") {
		t.Fatalf("expected 302 to canonical parent login, got %d %q", htmlRec.Code, htmlRec.Header().Get("Location"))
	}

	loginReq := httptest.NewRequest(http.MethodGet, htmlRec.Header().Get("Location"), nil)
	loginReq.Host = "fleet.example.com"
	loginReq.RemoteAddr = "10.213.0.2:50005"
	loginRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 to IdP authorize, got %d %q", loginRec.Code, loginRec.Body.String())
	}
	authURL, err := url.Parse(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	lastNonce = authURL.Query().Get("nonce")
	stateParam := authURL.Query().Get("state")

	cbReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/callback?code=c1&state="+url.QueryEscape(stateParam), nil)
	cbReq.Host = "fleet.example.com"
	cbReq.RemoteAddr = "10.213.0.2:50006"
	for _, c := range loginRec.Result().Cookies() {
		cbReq.AddCookie(c)
	}
	cbRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "https://bigboi.fleet.example.com/studio" {
		t.Fatalf("expected callback 302 to bigboi studio, got %d loc=%q body=%q", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
	}
	ssoCookies := cbRec.Result().Cookies()

	// 4. Authenticated browser request reaches bigboi with human JWT.
	authedReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/studio", nil)
	authedReq.Host = "bigboi.fleet.example.com"
	authedReq.RemoteAddr = "10.213.0.2:50007"
	authedReq.Header.Set("Accept", "text/html")
	for _, c := range ssoCookies {
		authedReq.AddCookie(c)
	}
	authedRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(authedRec, authedReq)
	if authedRec.Code != http.StatusOK || authedRec.Body.String() != "plugin-ok:human:/studio" {
		t.Fatalf("expected authenticated plugin 200, got %d %q", authedRec.Code, authedRec.Body.String())
	}

	// 5. Group-restricted plugin denies user without "ops" group (403).
	opsReq := httptest.NewRequest(http.MethodGet, "https://opsonly.fleet.example.com/", nil)
	opsReq.Host = "opsonly.fleet.example.com"
	opsReq.RemoteAddr = "10.213.0.2:50008"
	for _, c := range ssoCookies {
		opsReq.AddCookie(c)
	}
	opsRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(opsRec, opsReq)
	if opsRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for group mismatch, got %d", opsRec.Code)
	}

	// 6. Cross-origin CSRF POST to plugin is blocked (403).
	csrfReq := httptest.NewRequest(http.MethodPost, "https://bigboi.fleet.example.com/api/save", nil)
	csrfReq.Host = "bigboi.fleet.example.com"
	csrfReq.RemoteAddr = "10.213.0.2:50009"
	csrfReq.Header.Set("Origin", "https://evil.com")
	for _, c := range ssoCookies {
		csrfReq.AddCookie(c)
	}
	csrfRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin CSRF POST, got %d", csrfRec.Code)
	}

	// 7. Re-keyed device (new CertID) invalidates old SSO cookie.
	certID = "cert-bbb"
	staleReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	staleReq.Host = "fleet.example.com"
	staleReq.RemoteAddr = "10.213.0.2:50010"
	staleReq.Header.Set("Sec-Fetch-Mode", "cors")
	for _, c := range ssoCookies {
		staleReq.AddCookie(c)
	}
	staleRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when device CertID changed, got %d", staleRec.Code)
	}
}

func TestEdgeAuthExemptsLegacyPocketIDIssuerHostAndLegacyObservability(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	_, idPub, err := auth.EnsureIdentityKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureSessionKey(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       "https://idp.fleet.example.com",
		ClientID:     "fleet-edge",
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fleet"))
	}))
	defer fleetUpstream.Close()

	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, present, vErr := auth.VerifyIdentityHeader(r, idPub, time.Now().UTC())
		if !present || vErr != nil {
			http.Error(w, "invalid identity JWT", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(r.Host + ":" + c.ActorType + ":" + r.URL.Path))
	}))
	defer pluginUpstream.Close()

	installLegacy := func(name, sub, extraJSON string) {
		dir := filepath.Join(t.TempDir(), name)
		_ = os.MkdirAll(dir, 0o755)
		manifest := `{"name":"` + name + `","version":"1.0.0","service":{"upstream":"` + pluginUpstream.URL + `"},"edge":{"subdomain":"` + sub + `","exposure":"mesh_only"` + extraJSON + `}}`
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(stateDir, dir); err != nil {
			t.Fatal(err)
		}
	}
	// Legacy manifests without "auth" block for pocket-id and observability, plus custom IdP set to "sso".
	installLegacy(plugins.PocketIDPluginName, "auth", "")
	installLegacy(plugins.ObservabilityPluginName, "observability", "")
	installLegacy("custom-idp", "idp", `,"auth":{"mode":"sso"}`)

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Legacy pocket-id without edge.auth never redirects to /_fleet/auth/login.
	pidReq := httptest.NewRequest(http.MethodGet, "https://auth.fleet.example.com/settings/admin/clients", nil)
	pidReq.Host = "auth.fleet.example.com"
	pidReq.RemoteAddr = "10.213.0.2:51001"
	pidReq.Header.Set("Accept", "text/html")
	pidRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(pidRec, pidReq)
	if pidRec.Code != http.StatusOK || pidRec.Body.String() != "auth.fleet.example.com:machine:/settings/admin/clients" {
		t.Fatalf("expected legacy pocket-id 200 bypass, got %d %q loc=%q", pidRec.Code, pidRec.Body.String(), pidRec.Header().Get("Location"))
	}

	// 2. Host matching auth.Config.Issuer bypasses SSO even with mode:"sso".
	issReq := httptest.NewRequest(http.MethodGet, "https://idp.fleet.example.com/.well-known/openid-configuration", nil)
	issReq.Host = "idp.fleet.example.com"
	issReq.RemoteAddr = "10.213.0.2:51002"
	issReq.Header.Set("Accept", "text/html")
	issRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(issRec, issReq)
	if issRec.Code != http.StatusOK || issRec.Body.String() != "idp.fleet.example.com:machine:/.well-known/openid-configuration" {
		t.Fatalf("expected issuer host 200 bypass, got %d %q", issRec.Code, issRec.Body.String())
	}

	// 3. Legacy observability without edge.auth uses builtin /healthz machine_paths, while HTML / still enforces SSO.
	obsHealth := httptest.NewRequest(http.MethodGet, "https://observability.fleet.example.com/healthz", nil)
	obsHealth.Host = "observability.fleet.example.com"
	obsHealth.RemoteAddr = "10.213.0.2:51003"
	obsHealthRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(obsHealthRec, obsHealth)
	if obsHealthRec.Code != http.StatusOK || obsHealthRec.Body.String() != "observability.fleet.example.com:machine:/healthz" {
		t.Fatalf("expected legacy observability /healthz 200, got %d %q", obsHealthRec.Code, obsHealthRec.Body.String())
	}

	obsHTML := httptest.NewRequest(http.MethodGet, "https://observability.fleet.example.com/", nil)
	obsHTML.Host = "observability.fleet.example.com"
	obsHTML.RemoteAddr = "10.213.0.2:51004"
	obsHTML.Header.Set("Accept", "text/html")
	obsHTMLRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(obsHTMLRec, obsHTML)
	if obsHTMLRec.Code != http.StatusFound || !strings.HasPrefix(obsHTMLRec.Header().Get("Location"), "https://fleet.example.com/_fleet/auth/login?") {
		t.Fatalf("expected legacy observability HTML 302 to canonical parent login, got %d loc=%q", obsHTMLRec.Code, obsHTMLRec.Header().Get("Location"))
	}
}

func TestEdgeAuthSubdomainLoginRedirectAndMultiStateJar(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.EnsureIdentityKey(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureSessionKey(stateDir); err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "idp-key-jar"
	const clientID = "fleet-edge-jar"
	var idpURL string
	nonces := make(map[string]string)
	var noncesMu sync.Mutex

	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(auth.DiscoveryDoc{
				Issuer:                idpURL,
				AuthorizationEndpoint: idpURL + "/authorize",
				TokenEndpoint:         idpURL + "/token",
				JWKSURI:               idpURL + "/jwks",
				ScopesSupported:       []string{"openid", "profile", "email", "groups", "offline_access"},
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": kid,
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
				}},
			})
		case "/token":
			_ = r.ParseForm()
			code := r.Form.Get("code")
			noncesMu.Lock()
			nonce := nonces[code]
			noncesMu.Unlock()
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
			claims := map[string]any{
				"iss":       idpURL,
				"sub":       "user-jar",
				"aud":       clientID,
				"nonce":     nonce,
				"email":     "dat@example.com",
				"groups":    []string{"admin"},
				"auth_time": time.Now().Unix(),
				"exp":       time.Now().Add(time.Hour).Unix(),
			}
			cb, _ := json.Marshal(claims)
			pay := base64.RawURLEncoding.EncodeToString(cb)
			sum := sha256.Sum256([]byte(hdr + "." + pay))
			sig, _ := rsa.SignPKCS1v15(rand.Reader, rsaKey, 5, sum[:])
			_ = json.NewEncoder(w).Encode(auth.OIDCTokenResponse{
				AccessToken:  "acc",
				RefreshToken: "ref-1",
				IDToken:      hdr + "." + pay + "." + base64.RawURLEncoding.EncodeToString(sig),
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       idpURL,
		ClientID:     clientID,
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer fleetUpstream.Close()

	pluginDir := filepath.Join(t.TempDir(), "big-boi")
	_ = os.MkdirAll(pluginDir, 0o755)
	_ = os.WriteFile(filepath.Join(pluginDir, "manifest.json"), []byte(`{"name":"big-boi","version":"1.0.0","service":{"upstream":"`+fleetUpstream.URL+`"},"edge":{"subdomain":"bigboi","exposure":"mesh_only","auth":{"mode":"sso","cookie_scope":"parent"}}}`), 0o600)
	if _, err := plugins.Install(stateDir, pluginDir); err != nil {
		t.Fatal(err)
	}

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct /_fleet/auth/login on parent-scoped subdomain redirects to canonical parent host without setting state cookie.
	subLogin := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/_fleet/auth/login", nil)
	subLogin.Host = "bigboi.fleet.example.com"
	subLogin.RemoteAddr = "10.213.0.2:52001"
	subRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(subRec, subLogin)
	if subRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from subdomain login, got %d", subRec.Code)
	}
	if len(subRec.Result().Cookies()) != 0 {
		t.Fatalf("expected no cookies set on subdomain login bounce, got %+v", subRec.Result().Cookies())
	}
	wantLoc := "https://fleet.example.com/_fleet/auth/login?return_to=" + url.QueryEscape("https://bigboi.fleet.example.com/")
	if subRec.Header().Get("Location") != wantLoc {
		t.Fatalf("expected Location %q, got %q", wantLoc, subRec.Header().Get("Location"))
	}

	// 2. Concurrent logins on fleet.example.com append to state jar so first flow still succeeds after second starts.
	login1 := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/login?return_to="+url.QueryEscape("https://bigboi.fleet.example.com/a"), nil)
	login1.Host = "fleet.example.com"
	login1.RemoteAddr = "10.213.0.2:52002"
	rec1 := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rec1, login1)
	if rec1.Code != http.StatusFound {
		t.Fatalf("expected 302 for login1, got %d", rec1.Code)
	}
	u1, _ := url.Parse(rec1.Header().Get("Location"))
	state1 := u1.Query().Get("state")
	noncesMu.Lock()
	nonces["code1"] = u1.Query().Get("nonce")
	noncesMu.Unlock()

	login2 := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/login?return_to="+url.QueryEscape("https://fleet.example.com/#chat"), nil)
	login2.Host = "fleet.example.com"
	login2.RemoteAddr = "10.213.0.2:52003"
	for _, c := range rec1.Result().Cookies() {
		login2.AddCookie(c)
	}
	rec2 := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rec2, login2)
	if rec2.Code != http.StatusFound {
		t.Fatalf("expected 302 for login2, got %d", rec2.Code)
	}

	// Complete login1 using the jar cookie emitted after login2 started.
	cb1 := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/callback?code=code1&state="+url.QueryEscape(state1), nil)
	cb1.Host = "fleet.example.com"
	cb1.RemoteAddr = "10.213.0.2:52004"
	for _, c := range rec2.Result().Cookies() {
		cb1.AddCookie(c)
	}
	cbRec1 := httptest.NewRecorder()
	proxyHandler.ServeHTTP(cbRec1, cb1)
	if cbRec1.Code != http.StatusFound || cbRec1.Header().Get("Location") != "https://bigboi.fleet.example.com/a" {
		t.Fatalf("expected first login callback to succeed via state jar, got %d loc=%q body=%q", cbRec1.Code, cbRec1.Header().Get("Location"), cbRec1.Body.String())
	}
}

func TestEdgeAuthRefreshSingleflightCacheAndClearCookie(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.EnsureIdentityKey(stateDir); err != nil {
		t.Fatal(err)
	}
	sessKey, err := auth.EnsureSessionKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	var idpURL string
	var tokenCalls atomic.Int32
	var rejectRefresh atomic.Bool
	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(auth.DiscoveryDoc{
				Issuer:                idpURL,
				AuthorizationEndpoint: idpURL + "/authorize",
				TokenEndpoint:         idpURL + "/token",
				JWKSURI:               idpURL + "/jwks",
			})
		case "/token":
			n := tokenCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			if rejectRefresh.Load() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			// Simulate strict single-use rotating refresh token: only the first call succeeds with ref-initial.
			if err := r.ParseForm(); err != nil || r.Form.Get("refresh_token") != "ref-initial" || n > 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(auth.OIDCTokenResponse{
				AccessToken:  "acc-new",
				RefreshToken: "ref-rotated",
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       idpURL,
		ClientID:     "fleet-edge-sf",
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer fleetUpstream.Close()

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	expiredCookieVal, err := auth.SealSession(sessKey, auth.SessionData{
		Sub:              "user-1",
		Email:            "dat@example.com",
		Groups:           []string{"admin"},
		AuthTime:         now.Add(-2 * time.Hour).Unix(),
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RefreshToken:     "ref-initial",
		AccessExpiresAt:  now.Add(-5 * time.Minute).Unix(),
		SessionExpiresAt: now.Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Fire 8 concurrent requests with the same expired-access session cookie.
	const nConcurrent = 8
	var wg sync.WaitGroup
	codes := make([]int, nConcurrent)
	hasSetCookie := make([]bool, nConcurrent)
	for i := range nConcurrent {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
			req.Host = "fleet.example.com"
			req.RemoteAddr = "10.213.0.2:53000"
			req.Header.Set("Sec-Fetch-Mode", "cors")
			req.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: expiredCookieVal})
			rec := httptest.NewRecorder()
			proxyHandler.ServeHTTP(rec, req)
			codes[idx] = rec.Code
			for _, c := range rec.Result().Cookies() {
				if c.Name == auth.CookieNameParent && c.MaxAge > 0 {
					hasSetCookie[idx] = true
				}
			}
		}(i)
	}
	wg.Wait()

	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 token refresh call across %d concurrent requests, got %d", nConcurrent, got)
	}
	for i := range nConcurrent {
		if codes[i] != http.StatusOK || !hasSetCookie[i] {
			t.Fatalf("concurrent request %d failed: code=%d hasSetCookie=%v", i, codes[i], hasSetCookie[i])
		}
	}

	// 2. A follow-up request arriving immediately with the old pre-refresh cookie uses the 60s cache.
	followReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	followReq.Host = "fleet.example.com"
	followReq.RemoteAddr = "10.213.0.2:53001"
	followReq.Header.Set("Sec-Fetch-Mode", "cors")
	followReq.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: expiredCookieVal})
	followRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(followRec, followReq)
	if followRec.Code != http.StatusOK {
		t.Fatalf("expected cached refresh 200, got %d", followRec.Code)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected cached refresh to avoid extra token call, got %d", got)
	}

	// 3. A failed refresh clears the dead SSO cookie and caches the failure briefly.
	rejectRefresh.Store(true)
	deadCookieVal, err := auth.SealSession(sessKey, auth.SessionData{
		Sub:              "user-1",
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RefreshToken:     "ref-dead",
		AccessExpiresAt:  now.Add(-5 * time.Minute).Unix(),
		SessionExpiresAt: now.Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		deadReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
		deadReq.Host = "fleet.example.com"
		deadReq.RemoteAddr = "10.213.0.2:53002"
		deadReq.Header.Set("Sec-Fetch-Mode", "cors")
		deadReq.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: deadCookieVal})
		deadRec := httptest.NewRecorder()
		proxyHandler.ServeHTTP(deadRec, deadReq)
		if deadRec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401 on dead refresh, got %d", attempt, deadRec.Code)
		}
		clearedParent := false
		for _, c := range deadRec.Result().Cookies() {
			if c.Name == auth.CookieNameParent && c.MaxAge < 0 {
				clearedParent = true
			}
		}
		if !clearedParent {
			t.Fatalf("attempt %d: expected dead %s cookie cleared (MaxAge<0), got %+v", attempt, auth.CookieNameParent, deadRec.Result().Cookies())
		}
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("expected 1 failed refresh call (2 total) with failure cache deduplicating retry, got %d", got)
	}

	// 4. Sensitive core auth/recovery endpoints are NOT in isCoreMachineEndpoint and require browser SSO.
	for _, p := range []string{"/v1/auth/cli-session", "/v1/auth/ssh-cert", "/v1/recover/approve"} {
		browserReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com"+p, nil)
		browserReq.Host = "fleet.example.com"
		browserReq.RemoteAddr = "10.213.0.2:51005"
		browserReq.Header.Set("Sec-Fetch-Mode", "cors")
		rec := httptest.NewRecorder()
		proxyHandler.ServeHTTP(rec, browserReq)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected browser request to %s to be gated by edge SSO (401), got %d", p, rec.Code)
		}
	}
	cliPageReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/auth/cli-approve?challenge=abc", nil)
	cliPageReq.Host = "fleet.example.com"
	cliPageReq.RemoteAddr = "10.213.0.2:51006"
	cliPageReq.Header.Set("Accept", "text/html")
	cliPageRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(cliPageRec, cliPageReq)
	if cliPageRec.Code != http.StatusFound || !strings.HasPrefix(cliPageRec.Header().Get("Location"), "/_fleet/auth/login?") {
		t.Fatalf("expected unauthenticated browser navigation to /auth/cli-approve to redirect to login, got %d loc=%q", cliPageRec.Code, cliPageRec.Header().Get("Location"))
	}
}

func TestEdgeAuthSecurityHardening(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.EnsureIdentityKey(stateDir); err != nil {
		t.Fatal(err)
	}
	sessKey, err := auth.EnsureSessionKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	var idpURL string
	var failDiscover atomic.Bool
	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if failDiscover.Load() {
				http.Error(w, "idp down", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(auth.DiscoveryDoc{
				Issuer:                idpURL,
				AuthorizationEndpoint: idpURL + "/authorize",
				TokenEndpoint:         idpURL + "/token",
				JWKSURI:               idpURL + "/jwks",
			})
		case "/token":
			_ = json.NewEncoder(w).Encode(auth.OIDCTokenResponse{
				AccessToken:  "acc-2",
				RefreshToken: "ref-2",
				IDToken:      "not-a-valid-jwt",
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:  true,
		Issuer:   "https://external-idp.example.net",
		ClientID: "cid-sec",
	}); err != nil {
		t.Fatal(err)
	}
	// Point discovery at idpURL via a second config when testing refresh below, after checking non-plugin issuer host.
	var gotUpstreamCallerGroup string
	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fleet-ok"))
	}))
	defer fleetUpstream.Close()

	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpstreamCallerGroup = r.Header.Get("X-Fleet-Caller-Group")
		_, _ = w.Write([]byte("plugin-ok:" + r.URL.Path))
	}))
	defer pluginUpstream.Close()

	installBuiltin := func(m plugins.Manifest, sub string) {
		m.Service.Upstream = pluginUpstream.URL
		m.Edge.Subdomain = sub
		m.Skills = nil
		raw, mErr := json.Marshal(m)
		if mErr != nil {
			t.Fatal(mErr)
		}
		dir := filepath.Join(t.TempDir(), m.Name)
		_ = os.MkdirAll(dir, 0o755)
		if wErr := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if _, iErr := plugins.Install(stateDir, dir); iErr != nil {
			t.Fatal(iErr)
		}
	}
	installBuiltin(plugins.BuiltinObservabilityManifest("1.0.0"), "observability")
	installBuiltin(plugins.BuiltinSlackerManifest("1.0.0"), "slacker")

	var revEpoch atomic.Uint64
	revEpoch.Store(2)
	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:          "fleet.example.com",
			Enabled:         true,
			LighthouseIP:    "10.213.0.1",
			RevocationEpoch: revEpoch.Load(),
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Non-plugin request forging Host == st.cfg.Issuer must NOT bypass SSO.
	forgedIssuerReq := httptest.NewRequest(http.MethodGet, "https://external-idp.example.net/v1/overview", nil)
	forgedIssuerReq.Host = "external-idp.example.net"
	forgedIssuerReq.RemoteAddr = "10.213.0.2:54001"
	forgedIssuerReq.Header.Set("Sec-Fetch-Mode", "cors")
	forgedIssuerRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(forgedIssuerRec, forgedIssuerReq)
	if forgedIssuerRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-plugin forged issuer Host, got %d", forgedIssuerRec.Code)
	}

	// 2. Wrong Host suffix for a plugin subdomain is rejected with 403.
	wrongSuffixReq := httptest.NewRequest(http.MethodGet, "https://slacker.evil.com/", nil)
	wrongSuffixReq.Host = "slacker.evil.com"
	wrongSuffixReq.RemoteAddr = "10.213.0.2:54002"
	wrongSuffixRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(wrongSuffixRec, wrongSuffixReq)
	if wrongSuffixRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plugin Host outside snap.Domain, got %d", wrongSuffixRec.Code)
	}

	// 3. Builtin observability /mcp and slacker /mcp, /webhooks/fleet, /events/stream require SSO.
	for _, targetURL := range []string{
		"https://observability.fleet.example.com/mcp",
		"https://slacker.fleet.example.com/mcp",
		"https://slacker.fleet.example.com/webhooks/fleet",
		"https://slacker.fleet.example.com/events/stream",
	} {
		req := httptest.NewRequest(http.MethodPost, targetURL, nil)
		req.RemoteAddr = "10.213.0.2:54003"
		req.Header.Set("Sec-Fetch-Mode", "cors")
		rec := httptest.NewRecorder()
		proxyHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "/_fleet/auth/login") {
			t.Fatalf("expected 302 SSO challenge for %s, got %d loc=%q", targetURL, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 4. Edge strips spoofed X-Fleet-Caller-Group before proxying to plugins.
	now := time.Now().UTC()
	validCookie, err := auth.SealSession(sessKey, auth.SessionData{
		Sub:              "user-1",
		Groups:           []string{"admin"},
		AuthTime:         now.Unix(),
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RevocationEpoch:  2,
		AccessExpiresAt:  now.Add(10 * time.Minute).Unix(),
		SessionExpiresAt: now.Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	gotUpstreamCallerGroup = "uninitialized"
	stripReq := httptest.NewRequest(http.MethodPost, "https://slacker.fleet.example.com/mcp", nil)
	stripReq.Host = "slacker.fleet.example.com"
	stripReq.RemoteAddr = "10.213.0.2:54004"
	stripReq.Header.Set("X-Fleet-Caller-Group", "admin")
	stripReq.AddCookie(&http.Cookie{Name: auth.CookieNameHost, Value: validCookie})
	stripRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(stripRec, stripReq)
	if stripRec.Code != http.StatusOK || gotUpstreamCallerGroup != "" {
		t.Fatalf("expected X-Fleet-Caller-Group stripped (code=%d callerGroup=%q)", stripRec.Code, gotUpstreamCallerGroup)
	}

	// 5. Stale RevocationEpoch cookie is rejected with 401 and cleared.
	revEpoch.Store(3)
	revokedReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	revokedReq.Host = "fleet.example.com"
	revokedReq.RemoteAddr = "10.213.0.2:54005"
	revokedReq.Header.Set("Sec-Fetch-Mode", "cors")
	revokedReq.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: validCookie})
	revokedRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(revokedRec, revokedReq)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for stale RevocationEpoch cookie, got %d", revokedRec.Code)
	}

	// 6. Refresh fails closed on invalid refreshed ID token and on discovery failure past grace window.
	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:  true,
		Issuer:   idpURL,
		ClientID: "cid-sec",
	}); err != nil {
		t.Fatal(err)
	}
	revEpoch.Store(2)
	refreshHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:          "fleet.example.com",
			Enabled:         true,
			LighthouseIP:    "10.213.0.1",
			RevocationEpoch: 2,
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	badIDTokCookie, err := auth.SealSession(sessKey, auth.SessionData{
		Sub:              "user-1",
		AuthTime:         now.Unix(),
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RevocationEpoch:  2,
		RefreshToken:     "ref-bad-id",
		AccessExpiresAt:  now.Add(-1 * time.Minute).Unix(),
		SessionExpiresAt: now.Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	badIDReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	badIDReq.Host = "fleet.example.com"
	badIDReq.RemoteAddr = "10.213.0.2:54006"
	badIDReq.Header.Set("Sec-Fetch-Mode", "cors")
	badIDReq.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: badIDTokCookie})
	badIDRec := httptest.NewRecorder()
	refreshHandler.ServeHTTP(badIDRec, badIDReq)
	if badIDRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when refreshed ID token fails verification, got %d", badIDRec.Code)
	}

	failDiscover.Store(true)
	staleAccessCookie, err := auth.SealSession(sessKey, auth.SessionData{
		Sub:              "user-1",
		AuthTime:         now.Add(-2 * time.Hour).Unix(),
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RevocationEpoch:  2,
		RefreshToken:     "ref-disc-fail",
		AccessExpiresAt:  now.Add(-10 * time.Minute).Unix(),
		SessionExpiresAt: now.Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	discFailReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	discFailReq.Host = "fleet.example.com"
	discFailReq.RemoteAddr = "10.213.0.2:54007"
	discFailReq.Header.Set("Sec-Fetch-Mode", "cors")
	discFailReq.AddCookie(&http.Cookie{Name: auth.CookieNameParent, Value: staleAccessCookie})
	discFailRec := httptest.NewRecorder()
	refreshHandler.ServeHTTP(discFailRec, discFailReq)
	if discFailRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when discovery fails past 5m grace window, got %d", discFailRec.Code)
	}
}

func TestEdgeHostCookieHandoffRexAndStepUp(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	_, idPub, err := auth.EnsureIdentityKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureSessionKey(stateDir); err != nil {
		t.Fatal(err)
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "idp-key-handoff"
	const clientID = "fleet-edge-handoff"
	var idpURL string
	lastNonce := ""
	idpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(auth.DiscoveryDoc{
				Issuer:                idpURL,
				AuthorizationEndpoint: idpURL + "/authorize",
				TokenEndpoint:         idpURL + "/token",
				JWKSURI:               idpURL + "/jwks",
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": kid,
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
				}},
			})
		case "/token":
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
			claims := map[string]any{
				"iss":       idpURL,
				"sub":       "user-handoff",
				"aud":       clientID,
				"nonce":     lastNonce,
				"email":     "dat@example.com",
				"groups":    []string{"admin"},
				"amr":       []string{"hwk", "user"},
				"acr":       "urn:fleet:loa2",
				"auth_time": time.Now().Unix(),
				"exp":       time.Now().Add(time.Hour).Unix(),
			}
			cb, _ := json.Marshal(claims)
			pay := base64.RawURLEncoding.EncodeToString(cb)
			sum := sha256.Sum256([]byte(hdr + "." + pay))
			sig, sErr := rsa.SignPKCS1v15(rand.Reader, rsaKey, 5, sum[:])
			if sErr != nil {
				t.Fatal(sErr)
			}
			_ = json.NewEncoder(w).Encode(auth.OIDCTokenResponse{
				AccessToken:  "acc",
				RefreshToken: "ref",
				IDToken:      hdr + "." + pay + "." + base64.RawURLEncoding.EncodeToString(sig),
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       idpURL,
		ClientID:     clientID,
		ClientSecret: "sec",
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	var gotClaims auth.IdentityClaims
	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fleet:" + r.Host))
	}))
	defer fleetUpstream.Close()

	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, present, vErr := auth.VerifyIdentityHeader(r, idPub, time.Now().UTC())
		if !present || vErr != nil {
			http.Error(w, "invalid identity JWT", http.StatusUnauthorized)
			return
		}
		gotClaims = c
		_, _ = w.Write([]byte("isolated:" + r.URL.Path))
	}))
	defer pluginUpstream.Close()

	dir := filepath.Join(t.TempDir(), "isolated-app")
	_ = os.MkdirAll(dir, 0o755)
	manifest := `{"name":"isolated-app","version":"1.0.0","service":{"upstream":"` + pluginUpstream.URL + `"},"edge":{"subdomain":"iso","exposure":"admin_only","auth":{"mode":"sso","cookie_scope":"host"},"frame_ancestors":["https://fleet.example.com"]}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, dir); err != nil {
		t.Fatal(err)
	}

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "mac", IP: "10.213.0.2", Group: "workstation", CertID: "c1"},
				"10.213.0.3": {Name: "watch", IP: "10.213.0.3", Group: "mobile-watch", CertID: "c2"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Rex host blocks browser requests with 403 JSON and proxies non-browser requests directly.
	rexBrowser := httptest.NewRequest(http.MethodGet, "https://rex-mac.fleet.example.com/v1/rex", nil)
	rexBrowser.Host = "rex-mac.fleet.example.com"
	rexBrowser.RemoteAddr = "10.213.0.2:60001"
	rexBrowser.Header.Set("Origin", "https://evil.example")
	rexBrowserRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rexBrowserRec, rexBrowser)
	if rexBrowserRec.Code != http.StatusForbidden || !strings.Contains(rexBrowserRec.Body.String(), "browser requests blocked on rex endpoint") {
		t.Fatalf("expected 403 rex browser block, got %d %q", rexBrowserRec.Code, rexBrowserRec.Body.String())
	}
	rexCLI := httptest.NewRequest(http.MethodGet, "https://rex-mac.fleet.example.com/v1/rex", nil)
	rexCLI.Host = "rex-mac.fleet.example.com"
	rexCLI.RemoteAddr = "10.213.0.2:60002"
	rexCLIRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rexCLIRec, rexCLI)
	if rexCLIRec.Code != http.StatusOK || rexCLIRec.Body.String() != "fleet:rex-mac.fleet.example.com" {
		t.Fatalf("expected rex non-browser proxy 200, got %d %q", rexCLIRec.Code, rexCLIRec.Body.String())
	}

	// 2. mobile-watch is rejected on admin_only plugin, while workstation is allowed.
	watchReq := httptest.NewRequest(http.MethodGet, "https://iso.fleet.example.com/", nil)
	watchReq.Host = "iso.fleet.example.com"
	watchReq.RemoteAddr = "10.213.0.3:60003"
	watchRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(watchRec, watchReq)
	if watchRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mobile-watch on admin_only, got %d", watchRec.Code)
	}

	// 3. Single-callback OIDC handoff for cookie_scope: host + ?prompt=login.
	loginReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/login?prompt=login&return_to="+url.QueryEscape("https://iso.fleet.example.com/app"), nil)
	loginReq.Host = "fleet.example.com"
	loginReq.RemoteAddr = "10.213.0.2:60004"
	loginRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 login redirect, got %d", loginRec.Code)
	}
	authURL, _ := url.Parse(loginRec.Header().Get("Location"))
	if authURL.Query().Get("prompt") != "login" || authURL.Query().Get("max_age") != "0" {
		t.Fatalf("expected prompt=login&max_age=0 in authURL, got %s", authURL.String())
	}
	if authURL.Query().Get("redirect_uri") != "https://fleet.example.com/_fleet/auth/callback" {
		t.Fatalf("expected single parent callback URI, got %q", authURL.Query().Get("redirect_uri"))
	}
	lastNonce = authURL.Query().Get("nonce")

	cbReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/_fleet/auth/callback?code=c1&state="+url.QueryEscape(authURL.Query().Get("state")), nil)
	cbReq.Host = "fleet.example.com"
	cbReq.RemoteAddr = "10.213.0.2:60005"
	for _, c := range loginRec.Result().Cookies() {
		cbReq.AddCookie(c)
	}
	cbRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || !strings.HasPrefix(cbRec.Header().Get("Location"), "https://iso.fleet.example.com/_fleet/auth/handoff?code=") {
		t.Fatalf("expected handoff redirect to iso host, got %d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	handoffURL := cbRec.Header().Get("Location")

	// Consume handoff code once on iso.fleet.example.com -> sets __Host-fleet_sso.
	hoReq := httptest.NewRequest(http.MethodGet, handoffURL, nil)
	hoReq.Host = "iso.fleet.example.com"
	hoReq.RemoteAddr = "10.213.0.2:60006"
	hoRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(hoRec, hoReq)
	if hoRec.Code != http.StatusFound || hoRec.Header().Get("Location") != "https://iso.fleet.example.com/app" {
		t.Fatalf("expected handoff 302 to /app, got %d loc=%q", hoRec.Code, hoRec.Header().Get("Location"))
	}
	var hostCookie *http.Cookie
	for _, c := range hoRec.Result().Cookies() {
		if c.Name == auth.CookieNameHost {
			hostCookie = c
		}
	}
	if hostCookie == nil || hostCookie.Domain != "" {
		t.Fatalf("expected host-only %s cookie, got %+v", auth.CookieNameHost, hoRec.Result().Cookies())
	}

	// Replaying handoff code fails with 403.
	replayReq := httptest.NewRequest(http.MethodGet, handoffURL, nil)
	replayReq.Host = "iso.fleet.example.com"
	replayReq.RemoteAddr = "10.213.0.2:60007"
	replayRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on replayed handoff code, got %d", replayRec.Code)
	}

	// Authenticated request forwards AMR and ACR claims in signed Identity JWT.
	appReq := httptest.NewRequest(http.MethodGet, "https://iso.fleet.example.com/app", nil)
	appReq.Host = "iso.fleet.example.com"
	appReq.RemoteAddr = "10.213.0.2:60008"
	appReq.AddCookie(hostCookie)
	appRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK || gotClaims.ACR != "urn:fleet:loa2" || len(gotClaims.AMR) != 2 {
		t.Fatalf("expected 200 with AMR/ACR claims, got code=%d claims=%+v", appRec.Code, gotClaims)
	}

	// CSRF rejects arbitrary sibling subdomain, allows declared frame_ancestor.
	siblingPOST := httptest.NewRequest(http.MethodPost, "https://iso.fleet.example.com/save", nil)
	siblingPOST.Host = "iso.fleet.example.com"
	siblingPOST.RemoteAddr = "10.213.0.2:60009"
	siblingPOST.Header.Set("Origin", "https://other.fleet.example.com")
	siblingPOST.Header.Set("Sec-Fetch-Site", "same-site")
	siblingPOST.AddCookie(hostCookie)
	siblingRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(siblingRec, siblingPOST)
	if siblingRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for undeclared sibling subdomain CSRF, got %d", siblingRec.Code)
	}
	ancestorPOST := httptest.NewRequest(http.MethodPost, "https://iso.fleet.example.com/save", nil)
	ancestorPOST.Host = "iso.fleet.example.com"
	ancestorPOST.RemoteAddr = "10.213.0.2:60010"
	ancestorPOST.Header.Set("Origin", "https://fleet.example.com")
	ancestorPOST.Header.Set("Sec-Fetch-Site", "same-site")
	ancestorPOST.AddCookie(hostCookie)
	ancestorRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(ancestorRec, ancestorPOST)
	if ancestorRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for declared frame_ancestor origin, got %d", ancestorRec.Code)
	}
}

func TestWantsJSONAuthError(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		isPlugin bool
		headers  map[string]string
		want     bool
	}{
		{
			name: "direct document navigation",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Dest": "document",
				"Accept":         "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			},
			want: false,
		},
		{
			name: "service worker navigation on core root",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Dest": "empty",
				"Sec-Fetch-Site": "same-origin",
				"Accept":         "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			},
			want: false,
		},
		{
			name:     "service worker navigation on plugin path",
			url:      "https://bigboi.fleet.example.com/studio",
			isPlugin: true,
			headers: map[string]string{
				"Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Dest": "empty",
				"Sec-Fetch-Site": "same-origin",
				"Accept":         "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			},
			want: false,
		},
		{
			name: "iframe navigation",
			url:  "https://fleet.example.com/widget",
			headers: map[string]string{
				"Sec-Fetch-Dest": "iframe",
				"Accept":         "text/html",
			},
			want: false,
		},
		{
			name: "frame navigation",
			url:  "https://fleet.example.com/widget",
			headers: map[string]string{
				"Sec-Fetch-Dest": "frame",
				"Accept":         "text/html",
			},
			want: false,
		},
		{
			name: "fencedframe navigation",
			url:  "https://fleet.example.com/widget",
			headers: map[string]string{
				"Sec-Fetch-Dest": "fencedframe",
				"Accept":         "text/html",
			},
			want: false,
		},
		{
			name: "nested-document navigation",
			url:  "https://fleet.example.com/widget",
			headers: map[string]string{
				"Sec-Fetch-Dest": "nested-document",
				"Accept":         "text/html",
			},
			want: false,
		},
		{
			name: "core v1 API path without navigate",
			url:  "https://fleet.example.com/v1/overview",
			headers: map[string]string{
				"Sec-Fetch-Mode": "cors",
				"Sec-Fetch-Dest": "empty",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name: "core v1 API path even with navigate",
			url:  "https://fleet.example.com/v1/overview",
			headers: map[string]string{
				"Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Dest": "document",
				"Accept":         "text/html",
			},
			want: true,
		},
		{
			name: "browser fetch root build probe",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Sec-Fetch-Mode": "cors",
				"Sec-Fetch-Dest": "empty",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name:     "plugin API fetch same-origin",
			url:      "https://bigboi.fleet.example.com/api/items",
			isPlugin: true,
			headers: map[string]string{
				"Sec-Fetch-Mode": "same-origin",
				"Sec-Fetch-Dest": "empty",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name:     "plugin API fetch cors",
			url:      "https://bigboi.fleet.example.com/api/items",
			isPlugin: true,
			headers: map[string]string{
				"Sec-Fetch-Mode": "cors",
				"Sec-Fetch-Dest": "empty",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name: "script subresource",
			url:  "https://fleet.example.com/assets/app.js",
			headers: map[string]string{
				"Sec-Fetch-Mode": "no-cors",
				"Sec-Fetch-Dest": "script",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name: "serviceworker subresource",
			url:  "https://fleet.example.com/sw.js",
			headers: map[string]string{
				"Sec-Fetch-Mode": "same-origin",
				"Sec-Fetch-Dest": "serviceworker",
				"Accept":         "*/*",
			},
			want: true,
		},
		{
			name: "image subresource",
			url:  "https://fleet.example.com/icon.png",
			headers: map[string]string{
				"Sec-Fetch-Mode": "no-cors",
				"Sec-Fetch-Dest": "image",
				"Accept":         "image/png,*/*",
			},
			want: true,
		},
		{
			name: "explicit JSON accept without navigate",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Accept": "application/json",
			},
			want: true,
		},
		{
			name: "explicit JSON accept with navigate",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Dest": "empty",
				"Accept":         "application/json",
			},
			want: true,
		},
		{
			name: "plain HTTP client without fetch metadata",
			url:  "https://fleet.example.com/",
			headers: map[string]string{
				"Accept": "*/*",
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := wantsJSONAuthError(req, tc.isPlugin); got != tc.want {
				t.Fatalf("wantsJSONAuthError(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestEdgeAuthServiceWorkerNavigationRedirectsToLogin(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.EnsureIdentityKey(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureSessionKey(stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveConfig(stateDir, auth.Config{
		Enabled:      true,
		Issuer:       "https://id.fleet.example.com",
		ClientID:     "fleet-edge-sso",
		ClientSecret: "sec-1",
		CookieDomain: ".fleet.example.com",
	}); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	pluginDir := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"big-boi","version":"1.0.0","service":{"upstream":"` + upstream.URL + `"},"edge":{"subdomain":"bigboi","exposure":"mesh_only","auth":{"mode":"sso","cookie_scope":"parent"}}}`
	if err := os.WriteFile(filepath.Join(pluginDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, pluginDir); err != nil {
		t.Fatal(err)
	}

	proxyHandler, err := newHTTPSProxyWithTracker(upstream.URL, stateDir, newEdgeConnTracker(), nil, func(context.Context) (DNSSnapshot, error) {
		return DNSSnapshot{
			Domain:          "fleet.example.com",
			Enabled:         true,
			LighthouseIP:    "10.213.0.1",
			RevocationEpoch: 1,
			ActiveDevices: map[string]EdgeDeviceInfo{
				"10.213.0.2": {Name: "laptop", IP: "10.213.0.2", Group: "admin", Profile: "personal", CertID: "cert-1"},
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Core root navigation proxied through Chrome Service Worker -> 302 with no-store.
	coreReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/", nil)
	coreReq.Host = "fleet.example.com"
	coreReq.RemoteAddr = "10.213.0.2:51001"
	coreReq.Header.Set("Sec-Fetch-Mode", "navigate")
	coreReq.Header.Set("Sec-Fetch-Dest", "empty")
	coreReq.Header.Set("Sec-Fetch-Site", "same-origin")
	coreReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	coreRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(coreRec, coreReq)

	wantCoreLoc := "/_fleet/auth/login?return_to=" + url.QueryEscape("https://fleet.example.com/")
	if coreRec.Code != http.StatusFound || coreRec.Header().Get("Location") != wantCoreLoc {
		t.Fatalf("expected core SW nav 302 to %q, got %d loc=%q body=%q", wantCoreLoc, coreRec.Code, coreRec.Header().Get("Location"), coreRec.Body.String())
	}
	if gotCC := coreRec.Header().Get("Cache-Control"); gotCC != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on core redirect, got %q", gotCC)
	}

	// 2. Plugin subdomain navigation proxied through Chrome Service Worker -> 302 to canonical parent login with no-store.
	pluginReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/studio", nil)
	pluginReq.Host = "bigboi.fleet.example.com"
	pluginReq.RemoteAddr = "10.213.0.2:51002"
	pluginReq.Header.Set("Sec-Fetch-Mode", "navigate")
	pluginReq.Header.Set("Sec-Fetch-Dest", "empty")
	pluginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	pluginReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	pluginRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(pluginRec, pluginReq)

	wantPluginLoc := "https://fleet.example.com/_fleet/auth/login?return_to=" + url.QueryEscape("https://bigboi.fleet.example.com/studio")
	if pluginRec.Code != http.StatusFound || pluginRec.Header().Get("Location") != wantPluginLoc {
		t.Fatalf("expected plugin SW nav 302 to %q, got %d loc=%q body=%q", wantPluginLoc, pluginRec.Code, pluginRec.Header().Get("Location"), pluginRec.Body.String())
	}
	if gotCC := pluginRec.Header().Get("Cache-Control"); gotCC != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on plugin redirect, got %q", gotCC)
	}

	// 3. Unauthenticated fetch('/') build probe still gets 401 JSON with login_url.
	probeReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/", nil)
	probeReq.Host = "fleet.example.com"
	probeReq.RemoteAddr = "10.213.0.2:51003"
	probeReq.Header.Set("Sec-Fetch-Mode", "cors")
	probeReq.Header.Set("Sec-Fetch-Dest", "empty")
	probeReq.Header.Set("Accept", "*/*")
	probeRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(probeRec, probeReq)

	if probeRec.Code != http.StatusUnauthorized || !strings.Contains(probeRec.Body.String(), `"login_url":"/_fleet/auth/login"`) {
		t.Fatalf("expected fetch('/') probe 401 JSON with login_url, got %d %q", probeRec.Code, probeRec.Body.String())
	}
}

func TestIsMachineLaneRequestBoundariesAndDotDot(t *testing.T) {
	route := pluginRoute{
		pluginName: "obs",
		authCfg: &plugins.EdgeAuthConfig{
			Mode:         plugins.EdgeAuthModeSSO,
			MachinePaths: []string{"/healthz"},
		},
	}
	for _, tc := range []struct {
		path    string
		browser bool
		want    bool
	}{
		{"/healthz", false, true},
		{"/healthz/live", false, true},
		{"/healthz-admin", false, false},
		{"/healthz/../admin", false, false},
		{"/healthz/%2e%2e/admin", false, false},
		{"/healthz", true, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://obs.fleet.example.com"+tc.path, nil)
		if tc.browser {
			req.Header.Set("Sec-Fetch-Mode", "navigate")
		}
		if got := isMachineLaneRequest(req, true, route); got != tc.want {
			t.Errorf("isMachineLaneRequest(%q, browser=%v) = %v, want %v", tc.path, tc.browser, got, tc.want)
		}
	}
}
