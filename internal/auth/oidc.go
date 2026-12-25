package auth

import (
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// DiscoveryDoc describes an OpenID Connect provider's discovery metadata.
type DiscoveryDoc struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	ScopesSupported       []string `json:"scopes_supported,omitempty"`
}

// OIDCState stores PKCE verifier, state, nonce, and return destination in an encrypted cookie.
type OIDCState struct {
	State     string `json:"state"`
	Nonce     string `json:"nonce"`
	Verifier  string `json:"verifier"`
	ReturnTo  string `json:"return_to"`
	ExpiresAt int64  `json:"expires_at"`
}

// OIDCTokenResponse represents the OAuth2/OIDC token endpoint response.
type OIDCTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

// IDTokenClaims holds standard OIDC claims verified from an ID token or userinfo response.
type IDTokenClaims struct {
	Issuer   string   `json:"iss"`
	Subject  string   `json:"sub"`
	Audience any      `json:"aud"`
	Nonce    string   `json:"nonce"`
	Email    string   `json:"email"`
	Groups   []string `json:"groups"`
	AMR      []string `json:"amr,omitempty"`
	ACR      string   `json:"acr,omitempty"`
	AuthTime int64    `json:"auth_time"`
	Exp      int64    `json:"exp"`
}

// AuthURLOpts holds optional OIDC authorization request parameters for step-up authentication.
type AuthURLOpts struct {
	Prompt string
	MaxAge *int
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// OIDCClient is a zero-dependency standard OIDC PKCE Relying Party.
type OIDCClient struct {
	HTTPClient *http.Client
	Now        func() time.Time

	mu        sync.Mutex
	discByIss map[string]cachedDiscovery
	jwksByURI map[string]cachedJWKS
}

type cachedDiscovery struct {
	doc       DiscoveryDoc
	fetchedAt time.Time
}

type cachedJWKS struct {
	keys      map[string]crypto.PublicKey
	anyKeys   []crypto.PublicKey
	fetchedAt time.Time
}

// NewOIDCClient constructs a reusable OIDC client with discovery and JWKS caching.
func NewOIDCClient(httpClient *http.Client) *OIDCClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &OIDCClient{
		HTTPClient: httpClient,
		Now:        time.Now,
		discByIss:  make(map[string]cachedDiscovery),
		jwksByURI:  make(map[string]cachedJWKS),
	}
}

func (c *OIDCClient) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// RandomURLToken returns n random bytes encoded as unpadded base64url.
func RandomURLToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// PKCEChallengeS256 derives the S256 code_challenge for verifier.
func PKCEChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ValidateReturnTo ensures redirect destinations stay within the Fleet mesh domain or relative paths.
func ValidateReturnTo(rawURL, domain string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.Contains(trimmed, "\\") {
		return "/"
	}
	for i := range len(trimmed) {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "/"
		}
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
			return "/"
		}
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return "/"
	}
	host := strings.ToLower(u.Hostname())
	dom := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if dom == "" {
		return "/"
	}
	if host == dom || strings.HasSuffix(host, "."+dom) {
		return u.String()
	}
	return "/"
}

// Discover fetches and caches <issuer>/.well-known/openid-configuration.
func (c *OIDCClient) Discover(ctx context.Context, issuer string) (DiscoveryDoc, error) {
	iss := strings.TrimRight(strings.TrimSpace(issuer), "/")
	if iss == "" {
		return DiscoveryDoc{}, errors.New("empty OIDC issuer")
	}
	c.mu.Lock()
	if cached, ok := c.discByIss[iss]; ok && c.now().Sub(cached.fetchedAt) < 10*time.Minute {
		c.mu.Unlock()
		return cached.doc, nil
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, iss+"/.well-known/openid-configuration", nil)
	if err != nil {
		return DiscoveryDoc{}, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return DiscoveryDoc{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return DiscoveryDoc{}, fmt.Errorf("OIDC discovery HTTP %d", resp.StatusCode)
	}
	var doc DiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&doc); err != nil {
		return DiscoveryDoc{}, err
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKSURI == "" {
		return DiscoveryDoc{}, errors.New("incomplete OIDC discovery document")
	}
	if docIss := strings.TrimRight(strings.TrimSpace(doc.Issuer), "/"); docIss != "" && docIss != iss {
		return DiscoveryDoc{}, fmt.Errorf("OIDC discovery issuer mismatch: got %q, want %q", docIss, iss)
	}
	c.mu.Lock()
	c.discByIss[iss] = cachedDiscovery{doc: doc, fetchedAt: c.now()}
	c.mu.Unlock()
	return doc, nil
}

// BuildAuthURLWithOpts constructs an OIDC PKCE authorization URL with optional prompt/max_age step-up hints.
func BuildAuthURLWithOpts(doc DiscoveryDoc, clientID, redirectURI, state, nonce, codeChallenge string, opts AuthURLOpts) (string, error) {
	u, err := url.Parse(doc.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	scope := "openid profile email groups"
	if len(doc.ScopesSupported) == 0 || slices.Contains(doc.ScopesSupported, "offline_access") {
		scope += " offline_access"
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	if p := strings.TrimSpace(opts.Prompt); p != "" {
		q.Set("prompt", p)
	}
	if opts.MaxAge != nil && *opts.MaxAge >= 0 {
		q.Set("max_age", fmt.Sprintf("%d", *opts.MaxAge))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ExchangeCode exchanges an authorization code + PKCE verifier at doc.TokenEndpoint.
func (c *OIDCClient) ExchangeCode(ctx context.Context, doc DiscoveryDoc, clientID, clientSecret, redirectURI, code, verifier string) (OIDCTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	return c.postTokenForm(ctx, doc.TokenEndpoint, form)
}

// RefreshTokens exchanges a refresh_token for a new token set.
func (c *OIDCClient) RefreshTokens(ctx context.Context, doc DiscoveryDoc, clientID, clientSecret, refreshToken string) (OIDCTokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", clientID)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	return c.postTokenForm(ctx, doc.TokenEndpoint, form)
}

func (c *OIDCClient) postTokenForm(ctx context.Context, endpoint string, form url.Values) (OIDCTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return OIDCTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return OIDCTokenResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return OIDCTokenResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return OIDCTokenResponse{}, fmt.Errorf("OIDC token endpoint HTTP %d", resp.StatusCode)
	}
	var out OIDCTokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return OIDCTokenResponse{}, err
	}
	return out, nil
}

// FetchUserinfo queries doc.UserinfoEndpoint when email or groups are omitted from the ID token.
func (c *OIDCClient) FetchUserinfo(ctx context.Context, doc DiscoveryDoc, accessToken string) (IDTokenClaims, error) {
	if doc.UserinfoEndpoint == "" || accessToken == "" {
		return IDTokenClaims{}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc.UserinfoEndpoint, nil)
	if err != nil {
		return IDTokenClaims{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return IDTokenClaims{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return IDTokenClaims{}, fmt.Errorf("userinfo HTTP %d", resp.StatusCode)
	}
	var claims IDTokenClaims
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&claims); err != nil {
		return IDTokenClaims{}, err
	}
	return claims, nil
}

func (c *OIDCClient) fetchJWKS(ctx context.Context, jwksURI string, force bool) (cachedJWKS, error) {
	c.mu.Lock()
	if !force {
		if cached, ok := c.jwksByURI[jwksURI]; ok && c.now().Sub(cached.fetchedAt) < 10*time.Minute {
			c.mu.Unlock()
			return cached, nil
		}
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return cachedJWKS{}, err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return cachedJWKS{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return cachedJWKS{}, fmt.Errorf("JWKS HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Keys []jwkEntry `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&doc); err != nil {
		return cachedJWKS{}, err
	}
	parsed := cachedJWKS{
		keys:      make(map[string]crypto.PublicKey),
		fetchedAt: c.now(),
	}
	for _, entry := range doc.Keys {
		pub, pErr := parseJWKPublicKey(entry)
		if pErr != nil {
			continue
		}
		if entry.Kid != "" {
			parsed.keys[entry.Kid] = pub
		}
		parsed.anyKeys = append(parsed.anyKeys, pub)
	}
	c.mu.Lock()
	c.jwksByURI[jwksURI] = parsed
	c.mu.Unlock()
	return parsed, nil
}

func parseJWKPublicKey(entry jwkEntry) (crypto.PublicKey, error) {
	switch entry.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(entry.N)
		if err != nil {
			return nil, err
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(entry.E)
		if err != nil {
			return nil, err
		}
		e := 0
		for _, b := range eBytes {
			e = (e << 8) | int(b)
		}
		if e <= 1 {
			return nil, errors.New("invalid RSA exponent")
		}
		return &rsa.PublicKey{
			N: new(big.Int).SetBytes(nBytes),
			E: e,
		}, nil
	case "EC":
		var curve ecdh.Curve
		var coordLen int
		switch entry.Crv {
		case "P-256":
			curve = ecdh.P256()
			coordLen = 32
		case "P-384":
			curve = ecdh.P384()
			coordLen = 48
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", entry.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(entry.X)
		if err != nil || len(xb) > coordLen {
			return nil, errors.New("invalid EC JWK x coordinate")
		}
		yb, err := base64.RawURLEncoding.DecodeString(entry.Y)
		if err != nil || len(yb) > coordLen {
			return nil, errors.New("invalid EC JWK y coordinate")
		}
		sec1 := make([]byte, 1+2*coordLen)
		sec1[0] = 0x04
		copy(sec1[1+coordLen-len(xb):1+coordLen], xb)
		copy(sec1[1+2*coordLen-len(yb):], yb)
		ecdhPub, err := curve.NewPublicKey(sec1)
		if err != nil {
			return nil, fmt.Errorf("invalid EC JWK point: %w", err)
		}
		der, err := x509.MarshalPKIXPublicKey(ecdhPub)
		if err != nil {
			return nil, err
		}
		pub, err := x509.ParsePKIXPublicKey(der)
		if err != nil {
			return nil, err
		}
		ek, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return nil, errors.New("parsed key is not ECDSA")
		}
		return ek, nil
	default:
		return nil, fmt.Errorf("unsupported JWK kty %q", entry.Kty)
	}
}

func verifyOIDCSig(alg string, pub crypto.PublicKey, signingInput, sig []byte) bool {
	switch alg {
	case "RS256":
		rk, ok := pub.(*rsa.PublicKey)
		if !ok {
			return false
		}
		sum := sha256.Sum256(signingInput)
		return rsa.VerifyPKCS1v15(rk, crypto.SHA256, sum[:], sig) == nil
	case "ES256", "ES384":
		ek, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return false
		}
		var h hash.Hash
		var keyBytes int
		if alg == "ES256" {
			if ek.Curve != elliptic.P256() {
				return false
			}
			h = sha256.New()
			keyBytes = 32
		} else {
			if ek.Curve != elliptic.P384() {
				return false
			}
			h = sha512.New384()
			keyBytes = 48
		}
		if len(sig) != 2*keyBytes {
			return false
		}
		h.Write(signingInput)
		r := new(big.Int).SetBytes(sig[:keyBytes])
		s := new(big.Int).SetBytes(sig[keyBytes:])
		return ecdsa.Verify(ek, h.Sum(nil), r, s)
	default:
		return false
	}
}

func matchAudience(aud any, want string) bool {
	switch v := aud.(type) {
	case string:
		return v == want
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

func matchJWKSKey(jwks cachedJWKS, alg, kid string, signingInput, sig []byte) bool {
	if kid != "" {
		pub, ok := jwks.keys[kid]
		return ok && verifyOIDCSig(alg, pub, signingInput, sig)
	}
	for _, pub := range jwks.anyKeys {
		if verifyOIDCSig(alg, pub, signingInput, sig) {
			return true
		}
	}
	return false
}

func (c *OIDCClient) verifyIDTokenSignature(ctx context.Context, jwksURI, alg, kid string, signingInput, sig []byte) error {
	for attempt := range 2 {
		jwks, err := c.fetchJWKS(ctx, jwksURI, attempt == 1)
		if err != nil {
			return err
		}
		if matchJWKSKey(jwks, alg, kid, signingInput, sig) {
			return nil
		}
	}
	return errors.New("ID token signature verification failed")
}

// VerifyIDToken validates the JWT signature against doc.JWKSURI plus iss, aud, nonce, and exp.
func (c *OIDCClient) VerifyIDToken(ctx context.Context, doc DiscoveryDoc, clientID, wantNonce, rawIDToken string) (IDTokenClaims, error) {
	parts := strings.Split(strings.TrimSpace(rawIDToken), ".")
	if len(parts) != 3 {
		return IDTokenClaims{}, errors.New("malformed ID token")
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return IDTokenClaims{}, err
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		return IDTokenClaims{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return IDTokenClaims{}, err
	}
	if err := c.verifyIDTokenSignature(ctx, doc.JWKSURI, hdr.Alg, hdr.Kid, []byte(parts[0]+"."+parts[1]), sig); err != nil {
		return IDTokenClaims{}, err
	}

	claimRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return IDTokenClaims{}, err
	}
	var claims IDTokenClaims
	if err := json.Unmarshal(claimRaw, &claims); err != nil {
		return IDTokenClaims{}, err
	}
	if strings.TrimRight(claims.Issuer, "/") != strings.TrimRight(doc.Issuer, "/") {
		return IDTokenClaims{}, fmt.Errorf("ID token issuer mismatch %q", claims.Issuer)
	}
	if !matchAudience(claims.Audience, clientID) {
		return IDTokenClaims{}, errors.New("ID token audience mismatch")
	}
	if wantNonce != "" && claims.Nonce != wantNonce {
		return IDTokenClaims{}, errors.New("ID token nonce mismatch")
	}
	if claims.Exp <= 0 || c.now().Unix() > claims.Exp+30 {
		return IDTokenClaims{}, errors.New("ID token expired")
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return IDTokenClaims{}, errors.New("ID token missing sub")
	}
	return claims, nil
}
