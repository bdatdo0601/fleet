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
	installTestPlugin("ops-only", "opsonly", `,"auth":{"mode":"sso","groups":["ops"]}`)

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

	// 3. Browser HTML -> 302 to /_fleet/auth/login -> 302 to IdP -> callback sets SSO cookie.
	htmlReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/studio", nil)
	htmlReq.Host = "bigboi.fleet.example.com"
	htmlReq.RemoteAddr = "10.213.0.2:50004"
	htmlReq.Header.Set("Accept", "text/html")
	htmlRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusFound || !strings.HasPrefix(htmlRec.Header().Get("Location"), "/_fleet/auth/login?") {
		t.Fatalf("expected 302 to login, got %d %q", htmlRec.Code, htmlRec.Header().Get("Location"))
	}

	loginReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com"+htmlRec.Header().Get("Location"), nil)
	loginReq.Host = "bigboi.fleet.example.com"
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
	if obsHTMLRec.Code != http.StatusFound || !strings.HasPrefix(obsHTMLRec.Header().Get("Location"), "/_fleet/auth/login?") {
		t.Fatalf("expected legacy observability HTML 302 to login, got %d loc=%q", obsHTMLRec.Code, obsHTMLRec.Header().Get("Location"))
	}
}
