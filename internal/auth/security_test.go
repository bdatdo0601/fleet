package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestJoinEnvelopeSignVerifyAndTamper(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	env := JoinEnvelope{
		Name:         "mbp",
		IP:           "10.213.0.10",
		API:          "https://fleet.example.com",
		DNSDomain:    "fleet.example.com",
		CAID:         "abcd-1234",
		ConfigSHA256: ConfigSHA256("pki:\n  ca: /etc/nebula/ca.crt\n"),
	}
	sig, err := SignJoinEnvelope(priv, env)
	if err != nil {
		t.Fatalf("SignJoinEnvelope: %v", err)
	}
	if err := VerifyJoinEnvelope(pub, env, sig); err != nil {
		t.Fatalf("VerifyJoinEnvelope valid failed: %v", err)
	}
	if err := VerifyJoinEnvelope(otherPub, env, sig); err == nil {
		t.Fatal("expected VerifyJoinEnvelope to reject wrong public key")
	}
	for _, tampered := range []JoinEnvelope{
		{Name: "other", IP: env.IP, API: env.API, DNSDomain: env.DNSDomain, CAID: env.CAID, ConfigSHA256: env.ConfigSHA256},
		{Name: env.Name, IP: env.IP, API: "https://evil.example.com", DNSDomain: "evil.example.com", CAID: env.CAID, ConfigSHA256: env.ConfigSHA256},
		{Name: env.Name, IP: env.IP, API: env.API, DNSDomain: env.DNSDomain, CAID: env.CAID, ConfigSHA256: ConfigSHA256("tampered")},
	} {
		if err := VerifyJoinEnvelope(pub, tampered, sig); err == nil {
			t.Fatalf("expected VerifyJoinEnvelope to reject tampered envelope %+v", tampered)
		}
	}
}

func TestOIDCVerifyIDTokenNegativeCasesAndDiscoverIssuer(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(DiscoveryDoc{
				Issuer:                "https://wrong-issuer.example.com",
				AuthorizationEndpoint: srvURL + "/authorize",
				TokenEndpoint:         srvURL + "/token",
				JWKSURI:               srvURL + "/jwks",
			})
		case "/jwks":
			xBytes := make([]byte, 48)
			yBytes := make([]byte, 48)
			ec384Key.X.FillBytes(xBytes)
			ec384Key.Y.FillBytes(yBytes)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{
					{
						"kty": "RSA",
						"kid": "rsa-1",
						"use": "sig",
						"alg": "RS256",
						"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
						"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
					},
					{
						"kty": "EC",
						"kid": "ec-384",
						"crv": "P-384",
						"x":   base64.RawURLEncoding.EncodeToString(xBytes),
						"y":   base64.RawURLEncoding.EncodeToString(yBytes),
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cli := NewOIDCClient(srv.Client())
	// 1. Discover must reject issuer mismatch.
	if _, err := cli.Discover(context.Background(), srvURL); err == nil {
		t.Fatal("expected Discover to reject mismatched doc.Issuer")
	}

	doc := DiscoveryDoc{Issuer: srvURL, JWKSURI: srvURL + "/jwks"}
	makeRSAToken := func(hdr map[string]any, claims map[string]any, tamperSig bool) string {
		hb, _ := json.Marshal(hdr)
		cb, _ := json.Marshal(claims)
		hEnc := base64.RawURLEncoding.EncodeToString(hb)
		cEnc := base64.RawURLEncoding.EncodeToString(cb)
		input := hEnc + "." + cEnc
		sum := sha256.Sum256([]byte(input))
		sig, sErr := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
		if sErr != nil {
			t.Fatal(sErr)
		}
		if tamperSig {
			sig[0] ^= 0xff
		}
		return input + "." + base64.RawURLEncoding.EncodeToString(sig)
	}
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   srvURL,
			"sub":   "user-1",
			"aud":   "fleet-client",
			"nonce": "nonce-123",
			"exp":   now.Add(5 * time.Minute).Unix(),
			"iat":   now.Unix(),
		}
	}

	// Valid baseline passes.
	validTok := makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, baseClaims(), false)
	if _, err := cli.VerifyIDToken(context.Background(), doc, "fleet-client", "nonce-123", validTok); err != nil {
		t.Fatalf("expected baseline valid RS256 token to verify: %v", err)
	}

	cases := []struct {
		name string
		tok  string
	}{
		{"tampered_sig", makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, baseClaims(), true)},
		{"alg_none", makeRSAToken(map[string]any{"alg": "none", "kid": "rsa-1"}, baseClaims(), false)},
		{"unknown_kid", makeRSAToken(map[string]any{"alg": "RS256", "kid": "missing"}, baseClaims(), false)},
		{"expired", func() string {
			c := baseClaims()
			c["exp"] = now.Add(-5 * time.Minute).Unix()
			return makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, c, false)
		}()},
		{"wrong_iss", func() string {
			c := baseClaims()
			c["iss"] = "https://attacker.example.com"
			return makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, c, false)
		}()},
		{"wrong_aud", func() string {
			c := baseClaims()
			c["aud"] = "other-client"
			return makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, c, false)
		}()},
		{"wrong_nonce", func() string {
			c := baseClaims()
			c["nonce"] = "different-nonce"
			return makeRSAToken(map[string]any{"alg": "RS256", "kid": "rsa-1"}, c, false)
		}()},
	}
	for _, tc := range cases {
		if _, err := cli.VerifyIDToken(context.Background(), doc, "fleet-client", "nonce-123", tc.tok); err == nil {
			t.Fatalf("expected VerifyIDToken failure for case %q", tc.name)
		}
	}

	// Curve mismatch: P-384 key must be rejected when alg=ES256.
	if verifyOIDCSig("ES256", &ec384Key.PublicKey, []byte("header.payload"), make([]byte, 64)) {
		t.Fatal("expected ES256 with P-384 key to fail curve check")
	}
}
