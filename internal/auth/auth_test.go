package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestIdentityJWTSignVerifyAndJWKS(t *testing.T) {
	dir := t.TempDir()
	priv, pub, err := EnsureIdentityKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	priv2, pub2, err := EnsureIdentityKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !priv.Equal(priv2) || !pub.Equal(pub2) {
		t.Fatal("expected EnsureIdentityKey to reload persisted keypair")
	}

	jwksRaw, err := BuildJWKS(pub)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jwksRaw), `"Ed25519"`) || !strings.Contains(string(jwksRaw), KeyID(pub)) {
		t.Fatalf("unexpected JWKS: %s", string(jwksRaw))
	}

	now := time.Unix(1800000000, 0).UTC()
	tok, err := SignIdentityJWT(priv, IdentityClaims{
		ActorType: "human",
		Sub:       "user-1",
		Email:     "dat@example.com",
		Groups:    []string{"admin"},
		AuthTime:  now.Unix() - 10,
		Device: DeviceClaims{
			Name:    "laptop",
			IP:      "10.213.0.2",
			Group:   "admin",
			Profile: "personal",
		},
		RevocationEpoch: 3,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	claims, err := VerifyIdentityJWT(tok, pub, now.Add(30*time.Second))
	if err != nil {
		t.Fatalf("VerifyIdentityJWT: %v", err)
	}
	if claims.Sub != "user-1" || claims.Device.Name != "laptop" || claims.RevocationEpoch != 3 {
		t.Fatalf("unexpected verified claims: %+v", claims)
	}
	if _, err := VerifyIdentityJWT(tok, pub, now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected expired JWT to fail verification")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Header.Set(HeaderIdentity, tok)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := RequireIdentityMiddleware(pub, []string{"/healthz"}, h)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-current JWT, got %d", rec.Code)
	}

	// Now mint with real time.Now() and expect 200 unconditionally.
	liveTok, err := SignIdentityJWT(priv, IdentityClaims{
		ActorType: "machine",
		Device:    DeviceClaims{Name: "laptop", IP: "10.213.0.2", Group: "admin"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(HeaderIdentity, liveTok)
	rec2 := httptest.NewRecorder()
	wrapped.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with live JWT, got %d", rec2.Code)
	}

	// /healthz bypasses RequireIdentityMiddleware.
	hReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	hRec := httptest.NewRecorder()
	wrapped.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", hRec.Code)
	}
}

func TestSessionSealAndDeviceRevocationBinding(t *testing.T) {
	key, err := EnsureSessionKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	val, err := SealSession(key, SessionData{
		Sub:              "u1",
		Email:            "u1@example.com",
		Groups:           []string{"admin"},
		AuthTime:         now.Unix(),
		DeviceName:       "laptop",
		DeviceCertID:     "cert-1",
		RevocationEpoch:  4,
		SessionExpiresAt: now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnsealSession(key, val)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidateSessionForDeviceAtEpoch(got, "laptop", "cert-1", 0, now) {
		t.Fatal("expected valid session for matching device and cert")
	}
	if ValidateSessionForDeviceAtEpoch(got, "office", "cert-1", 0, now) {
		t.Fatal("expected session rejected for mismatched device")
	}
	if ValidateSessionForDeviceAtEpoch(got, "laptop", "cert-2", 0, now) {
		t.Fatal("expected session rejected when device cert changed after re-approval")
	}
	if !ValidateSessionForDeviceAtEpoch(got, "laptop", "cert-1", 4, now) {
		t.Fatal("expected session valid at matching revocation epoch")
	}
	if ValidateSessionForDeviceAtEpoch(got, "laptop", "cert-1", 5, now) {
		t.Fatal("expected session rejected at superseded revocation epoch")
	}

	// Cookie round-trip, tamper rejection, and clearing.
	recW := httptest.NewRecorder()
	WriteSessionCookie(recW, val, ".fleet.example.com", false, time.Hour)
	reqParent := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range recW.Result().Cookies() {
		reqParent.AddCookie(c)
	}
	if _, ok := ReadSessionCookie(reqParent, key, false); ok {
		t.Fatal("expected parent cookie ignored when allowParent=false")
	}
	if s, ok := ReadSessionCookie(reqParent, key, true); !ok || s.Sub != "u1" {
		t.Fatalf("expected parent cookie accepted when allowParent=true, got ok=%v s=%+v", ok, s)
	}
	reqTamper := httptest.NewRequest(http.MethodGet, "/", nil)
	reqTamper.AddCookie(&http.Cookie{Name: CookieNameHost, Value: val + "tampered"})
	if _, ok := ReadSessionCookie(reqTamper, key, true); ok {
		t.Fatal("expected tampered AES-GCM cookie rejected")
	}
	recClear := httptest.NewRecorder()
	ClearSessionCookies(recClear, ".fleet.example.com")
	cleared := 0
	for _, c := range recClear.Result().Cookies() {
		if (c.Name == CookieNameHost || c.Name == CookieNameParent) && c.MaxAge < 0 {
			cleared++
		}
	}
	if cleared != 2 {
		t.Fatalf("expected both host and parent cookies cleared, got %d", cleared)
	}
}

func TestOIDCDiscoveryExchangeAndIDTokenVerification(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "kid-1"
	const clientID = "fleet-edge-client"
	const wantNonce = "nonce-xyz"

	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(DiscoveryDoc{
				Issuer:                baseURL,
				AuthorizationEndpoint: baseURL + "/authorize",
				TokenEndpoint:         baseURL + "/token",
				UserinfoEndpoint:      baseURL + "/userinfo",
				JWKSURI:               baseURL + "/jwks",
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]string{
					{
						"kty": "RSA",
						"kid": kid,
						"use": "sig",
						"alg": "RS256",
						"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
						"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
					},
				},
			})
		case "/token":
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
			claimsMap := map[string]any{
				"iss":       baseURL,
				"sub":       "pocket-sub-1",
				"aud":       clientID,
				"nonce":     wantNonce,
				"email":     "owner@example.com",
				"groups":    []string{"admin"},
				"auth_time": time.Now().Unix(),
				"exp":       time.Now().Add(time.Hour).Unix(),
			}
			cBytes, _ := json.Marshal(claimsMap)
			pay := base64.RawURLEncoding.EncodeToString(cBytes)
			sum := sha256.Sum256([]byte(hdr + "." + pay))
			sig, sErr := rsa.SignPKCS1v15(rand.Reader, rsaKey, 5, sum[:]) // crypto.SHA256 == 5
			if sErr != nil {
				t.Fatal(sErr)
			}
			idTok := hdr + "." + pay + "." + base64.RawURLEncoding.EncodeToString(sig)
			_ = json.NewEncoder(w).Encode(OIDCTokenResponse{
				AccessToken:  "acc-123",
				RefreshToken: "ref-123",
				IDToken:      idTok,
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	oidc := NewOIDCClient(srv.Client())
	doc, err := oidc.Discover(context.Background(), baseURL)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	tokResp, err := oidc.ExchangeCode(context.Background(), doc, clientID, "sec", "https://fleet.example.com/_fleet/auth/callback", "code-1", "verifier-1")
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	idClaims, err := oidc.VerifyIDToken(context.Background(), doc, clientID, wantNonce, tokResp.IDToken)
	if err != nil {
		t.Fatalf("VerifyIDToken: %v", err)
	}
	if idClaims.Subject != "pocket-sub-1" || idClaims.Email != "owner@example.com" || len(idClaims.Groups) != 1 || idClaims.Groups[0] != "admin" {
		t.Fatalf("unexpected ID token claims: %+v", idClaims)
	}

	if got := ValidateReturnTo("https://evil.com/steal", "fleet.example.com"); got != "/" {
		t.Fatalf("expected open redirect rejected, got %q", got)
	}
	for _, bad := range []string{`/\evil.com`, `\\evil.com`, `/foo\bar`, "/\tevil.com", "//evil.com"} {
		if got := ValidateReturnTo(bad, "fleet.example.com"); got != "/" {
			t.Fatalf("expected open redirect %q rejected, got %q", bad, got)
		}
	}
	if got := ValidateReturnTo("/chat?topic=1", "fleet.example.com"); got != "/chat?topic=1" {
		t.Fatalf("expected valid relative return_to preserved, got %q", got)
	}
	if got := ValidateReturnTo("https://bigboi.fleet.example.com/posts", "fleet.example.com"); got != "https://bigboi.fleet.example.com/posts" {
		t.Fatalf("expected subdomain return_to allowed, got %q", got)
	}

	// BuildAuthURLWithOpts includes offline_access by default or when advertised, and omits when excluded.
	defaultAuthURL, err := BuildAuthURLWithOpts(doc, clientID, "https://fleet.example.com/_fleet/auth/callback", "s1", "n1", "ch1", AuthURLOpts{})
	if err != nil {
		t.Fatalf("BuildAuthURLWithOpts default: %v", err)
	}
	if u, pErr := url.Parse(defaultAuthURL); pErr != nil || !strings.Contains(u.Query().Get("scope"), "offline_access") {
		t.Fatalf("expected offline_access in default scope, got %q (err=%v)", defaultAuthURL, pErr)
	}

	supportedDoc := doc
	supportedDoc.ScopesSupported = []string{"openid", "profile", "email", "groups", "offline_access"}
	supportedAuthURL, err := BuildAuthURLWithOpts(supportedDoc, clientID, "https://fleet.example.com/_fleet/auth/callback", "s1", "n1", "ch1", AuthURLOpts{})
	if err != nil {
		t.Fatalf("BuildAuthURLWithOpts supported: %v", err)
	}
	if u, pErr := url.Parse(supportedAuthURL); pErr != nil || !strings.Contains(u.Query().Get("scope"), "offline_access") {
		t.Fatalf("expected offline_access when advertised, got %q (err=%v)", supportedAuthURL, pErr)
	}

	noOfflineDoc := doc
	noOfflineDoc.ScopesSupported = []string{"openid", "profile", "email", "groups"}
	noOfflineURL, err := BuildAuthURLWithOpts(noOfflineDoc, clientID, "https://fleet.example.com/_fleet/auth/callback", "s1", "n1", "ch1", AuthURLOpts{})
	if err != nil {
		t.Fatalf("BuildAuthURLWithOpts no-offline: %v", err)
	}
	if u, pErr := url.Parse(noOfflineURL); pErr != nil || strings.Contains(u.Query().Get("scope"), "offline_access") {
		t.Fatalf("expected offline_access omitted when unsupported, got %q (err=%v)", noOfflineURL, pErr)
	}
}

func TestSSHUserCACertSigningAndCLISessionTokens(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEET_CACHE_DIR", t.TempDir())

	caSigner, caPub, err := EnsureSSHCA(dir)
	if err != nil {
		t.Fatalf("EnsureSSHCA: %v", err)
	}
	if !strings.HasPrefix(caPub, "ssh-ed25519 ") || LoadSSHCAPub(dir) != caPub {
		t.Fatalf("unexpected SSH CA pub: %q", caPub)
	}

	userPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(userPub)
	if err != nil {
		t.Fatal(err)
	}
	authKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	now := time.Now().UTC()
	signed, err := SignSSHUserCert(caSigner, authKey, []string{"datdo"}, "dat@example.com", 24, now)
	if err != nil {
		t.Fatalf("SignSSHUserCert: %v", err)
	}
	if !strings.Contains(signed.Certificate, "-cert-v01@openssh.com ") {
		t.Fatalf("expected OpenSSH cert format, got %q", signed.Certificate)
	}
	parsedPub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(signed.Certificate))
	if err != nil {
		t.Fatalf("ParseAuthorizedKey cert: %v", err)
	}
	cert, ok := parsedPub.(*ssh.Certificate)
	if !ok {
		t.Fatalf("expected *ssh.Certificate, got %T", parsedPub)
	}
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			return string(auth.Marshal()) == string(caSigner.PublicKey().Marshal())
		},
	}
	if cErr := checker.CheckCert("datdo", cert); cErr != nil {
		t.Fatalf("CheckCert failed: %v", cErr)
	}
	if cErr := checker.CheckCert("otheruser", cert); cErr == nil {
		t.Fatal("expected CheckCert to reject wrong principal")
	}

	priv, pub, err := EnsureIdentityKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := SignCLISessionToken(priv, "laptop", "dat@example.com", 3, 15*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveCLISessionToken(tok); err != nil || ReadCLISessionToken() != tok {
		t.Fatalf("expected cached CLI session token roundtrip, err=%v", err)
	}
	got, err := VerifyCLISessionToken(tok, pub, "laptop", 3, now.Add(5*time.Minute))
	if err != nil || got.DeviceName != "laptop" {
		t.Fatalf("VerifyCLISessionToken: %+v err=%v", got, err)
	}
	if _, err := VerifyCLISessionToken(tok, pub, "office", 3, now); err == nil {
		t.Fatal("expected wrong device rejected")
	}
	if _, err := VerifyCLISessionToken(tok, pub, "laptop", 4, now); err == nil {
		t.Fatal("expected superseded revocation epoch rejected")
	}
	for _, badPrincipal := range []string{"root", "ROOT", "admin", "wheel", "sudo", "bad user", "1abc"} {
		if _, sErr := SignSSHUserCert(caSigner, authKey, []string{badPrincipal}, "dat@example.com", 1, now); sErr == nil {
			t.Fatalf("expected SignSSHUserCert to reject principal %q", badPrincipal)
		}
	}

	// WrapPluginAuthFromEnv fails closed if FLEET_AUTH_REQUIRED=true without valid pubkey.
	t.Setenv("FLEET_AUTH_REQUIRED", "true")
	t.Setenv("FLEET_IDENTITY_PUBKEY", "not-base64")
	if _, wErr := WrapPluginAuthFromEnv(http.NotFoundHandler()); wErr == nil {
		t.Fatal("expected WrapPluginAuthFromEnv to reject invalid FLEET_IDENTITY_PUBKEY")
	}
	t.Setenv("FLEET_IDENTITY_PUBKEY", EncodePublicKeyBase64(pub))
	wrappedPlugin, wErr := WrapPluginAuthFromEnv(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "/healthz")
	if wErr != nil {
		t.Fatalf("WrapPluginAuthFromEnv: %v", wErr)
	}
	recSkip := httptest.NewRecorder()
	wrappedPlugin.ServeHTTP(recSkip, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recSkip.Code != http.StatusOK {
		t.Fatalf("expected /healthz skip 200, got %d", recSkip.Code)
	}
	recDeny := httptest.NewRecorder()
	wrappedPlugin.ServeHTTP(recDeny, httptest.NewRequest(http.MethodGet, "/api/data", nil))
	if recDeny.Code != http.StatusUnauthorized {
		t.Fatalf("expected /api/data without JWT 401, got %d", recDeny.Code)
	}
}

func TestVerifyServiceTicketIsolation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	rexTok, err := SignRexTicket(priv, RexLeaseTicket{
		LeaseID:      "lease-rex",
		TargetDevice: "mbp",
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyServiceTicket(pub, rexTok, "mbp", "rex", now); err != nil {
		t.Fatalf("expected rex ticket valid for rex: %v", err)
	}
	if _, err := VerifyServiceTicket(pub, rexTok, "mbp", "vnc", now); err == nil {
		t.Fatal("expected rex ticket rejected for vnc")
	}

	vncTok, err := SignRexTicket(priv, RexLeaseTicket{
		LeaseID:      "lease-vnc",
		Service:      "vnc",
		TargetDevice: "mbp",
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyServiceTicket(pub, vncTok, "mbp", "vnc", now); err != nil {
		t.Fatalf("expected vnc ticket valid for vnc: %v", err)
	}
	if _, err := VerifyServiceTicket(pub, vncTok, "mbp", "rex", now); err == nil {
		t.Fatal("expected vnc ticket rejected for rex")
	}
}
