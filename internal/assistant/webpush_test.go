package assistant

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func decryptWebPushRFC8291(t *testing.T, body []byte, uaPriv *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(body) < 16+4+1+65+16 {
		t.Fatalf("encrypted body too short: %d", len(body))
	}
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	if rs != webPushRecordSize {
		t.Fatalf("unexpected record size %d", rs)
	}
	idLen := int(body[20])
	if idLen != 65 {
		t.Fatalf("unexpected server key length %d", idLen)
	}
	asPubBytes := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]

	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		t.Fatalf("invalid ephemeral server pubkey: %v", err)
	}
	shared, err := uaPriv.ECDH(asPub)
	if err != nil {
		t.Fatalf("ecdh failed: %v", err)
	}
	uaPubBytes := uaPriv.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		t.Fatal(err)
	}
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		t.Fatal(err)
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		t.Fatal(err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("aes128gcm decrypt failed: %v", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatalf("expected RFC 8188 delimiter 0x02, got %x", plain)
	}
	return bytes.TrimSuffix(plain, []byte{0x02})
}

func verifyVAPIDHeader(t *testing.T, authHeader, expectedAud, expectedSub, expectedPubB64 string) {
	t.Helper()
	if !strings.HasPrefix(authHeader, "vapid t=") {
		t.Fatalf("unexpected Authorization header: %q", authHeader)
	}
	rest := strings.TrimPrefix(authHeader, "vapid t=")
	jwtPart, keyPart, ok := strings.Cut(rest, ", k=")
	if !ok {
		t.Fatalf("missing , k= in VAPID header: %q", authHeader)
	}
	if keyPart != expectedPubB64 {
		t.Fatalf("VAPID public key mismatch: got %q want %q", keyPart, expectedPubB64)
	}
	parts := strings.Split(jwtPart, ".")
	if len(parts) != 3 {
		t.Fatalf("invalid JWT parts count: %d", len(parts))
	}
	pubBytes, err := base64.RawURLEncoding.DecodeString(keyPart)
	if err != nil || len(pubBytes) != 65 {
		t.Fatalf("invalid VAPID pubkey bytes: %v (len=%d)", err, len(pubBytes))
	}
	pubKey, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	if err != nil {
		t.Fatalf("invalid VAPID public key: %v", err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("invalid ES256 signature: %v (len=%d)", err, len(sig))
	}
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pubKey, digest[:], r, s) {
		t.Fatal("VAPID ES256 signature verification failed")
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != expectedAud {
		t.Fatalf("aud mismatch: got %q want %q", claims.Aud, expectedAud)
	}
	if claims.Sub != expectedSub {
		t.Fatalf("sub mismatch: got %q want %q", claims.Sub, expectedSub)
	}
	if claims.Exp <= time.Now().Unix() {
		t.Fatalf("expected future exp claim, got %d", claims.Exp)
	}
}

func TestVAPIDKeysAndSubscriptionCRUD(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	pub1, priv1, err := eng.store.EnsureVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	pub2, priv2, err := eng.store.EnsureVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	if pub1 != pub2 || priv1 != priv2 {
		t.Fatalf("expected stable persisted VAPID keys, got (%s) vs (%s)", pub1, pub2)
	}
	pubBytes, _ := base64.RawURLEncoding.DecodeString(pub1)
	privBytes, _ := base64.RawURLEncoding.DecodeString(priv1)
	if len(pubBytes) != 65 || len(privBytes) != 32 {
		t.Fatalf("unexpected VAPID key lengths: pub=%d priv=%d", len(pubBytes), len(privBytes))
	}

	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	normPub, normAuth, err := ValidatePushSubscriptionInput(
		"https://push.example.com/v1/secret-token",
		base64.StdEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		base64.StdEncoding.EncodeToString(auth),
		false,
	)
	if err != nil {
		t.Fatalf("ValidatePushSubscriptionInput failed: %v", err)
	}
	if _, _, err := ValidatePushSubscriptionInput("http://push.example.com/v1/a", normPub, normAuth, false); err == nil {
		t.Fatal("expected http endpoint rejected when allowInsecure=false")
	}

	sub, err := eng.store.UpsertPushSubscription(PushSubscription{
		Endpoint:   "https://push.example.com/v1/secret-token",
		P256DH:     normPub,
		Auth:       normAuth,
		Label:      "Pixel",
		DeviceName: "pixel-9",
	})
	if err != nil {
		t.Fatal(err)
	}
	view := sub.View()
	if view.EndpointHost != "push.example.com" || view.Label != "Pixel" || view.DeviceName != "pixel-9" {
		t.Fatalf("unexpected view: %+v", view)
	}
	rawView, _ := json.Marshal(view)
	if strings.Contains(string(rawView), "secret-token") || strings.Contains(string(rawView), normAuth) {
		t.Fatalf("expected redacted view without endpoint token or auth secret, got %s", rawView)
	}

	eng.store.RecordPushDeliveryError(sub.ID, "temporary timeout")
	list, _ := eng.store.ListPushSubscriptions()
	if len(list) != 1 || list[0].LastError != "temporary timeout" {
		t.Fatalf("expected recorded error, got %+v", list)
	}
	eng.store.RecordPushDeliverySuccess(sub.ID)
	list, _ = eng.store.ListPushSubscriptions()
	if len(list) != 1 || list[0].LastError != "" || list[0].LastSuccessAt == "" {
		t.Fatalf("expected cleared error and set last_success_at, got %+v", list)
	}

	if err := eng.store.DeletePushSubscriptionByEndpoint("https://push.example.com/v1/secret-token"); err != nil {
		t.Fatal(err)
	}
	if eng.store.CountPushSubscriptions() != 0 {
		t.Fatal("expected 0 subscriptions after delete by endpoint")
	}
}

func TestWebPushRoundTripFanOutPruneAndSilentSkip(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	if err := eng.TestNotification(t.Context()); err == nil {
		t.Fatal("expected TestNotification to fail when 0 push subscriptions exist")
	}

	pubB64, _, err := eng.store.EnsureVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}

	ua1Priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth1 := make([]byte, 16)
	_, _ = rand.Read(auth1)
	ua2Priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth2 := make([]byte, 16)
	_, _ = rand.Read(auth2)

	var okCalls, goneCalls atomic.Int32
	var receivedBody []byte
	var receivedAuth, receivedUrgency, receivedEnc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/ok":
			okCalls.Add(1)
			receivedBody = body
			receivedAuth = r.Header.Get("Authorization")
			receivedUrgency = r.Header.Get("Urgency")
			receivedEnc = r.Header.Get("Content-Encoding")
			w.WriteHeader(http.StatusCreated)
		case "/gone":
			goneCalls.Add(1)
			w.WriteHeader(http.StatusGone)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Notifications = NotificationsConfig{
		Enabled:      true,
		FleetBaseURL: "https://fleet.example.com",
		MinPriority:  "normal",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	notifier := NewWebPushNotifier(eng.store, cfg.Notifications, srv.Client())
	notifier.allowInsecureTestURL = true

	// Sending with 0 subscriptions returns nil.
	if err := notifier.Send(t.Context(), Notification{ChannelID: "general", Title: "No-op", Summary: "No subs"}); err != nil {
		t.Fatalf("expected nil error with 0 subs, got %v", err)
	}

	if _, err := eng.store.UpsertPushSubscription(PushSubscription{
		Endpoint: srv.URL + "/ok",
		P256DH:   base64.RawURLEncoding.EncodeToString(ua1Priv.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth1),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertPushSubscription(PushSubscription{
		Endpoint: srv.URL + "/gone",
		P256DH:   base64.RawURLEncoding.EncodeToString(ua2Priv.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth2),
	}); err != nil {
		t.Fatal(err)
	}

	// Silent notification is skipped (iOS Safari rule).
	if err := notifier.Send(t.Context(), Notification{
		ChannelID: "general",
		Title:     "Silent",
		Summary:   "Skip me",
		Silent:    true,
	}); err != nil {
		t.Fatal(err)
	}
	if okCalls.Load() != 0 || goneCalls.Load() != 0 {
		t.Fatalf("expected 0 requests for Silent=true, got ok=%d gone=%d", okCalls.Load(), goneCalls.Load())
	}

	// Urgent notification delivers to both, decrypts cleanly on /ok, verifies VAPID JWT, and prunes /gone (410).
	if err := notifier.Send(t.Context(), Notification{
		Category:   "approval",
		ChannelID:  "work",
		TopicID:    "top-1",
		ApprovalID: "apr-42",
		Priority:   "urgent",
		Title:      "Approval needed: shell_exec",
		Summary:    "Run migration script",
	}); err != nil {
		t.Fatalf("notifier.Send failed: %v", err)
	}
	if okCalls.Load() != 1 || goneCalls.Load() != 1 {
		t.Fatalf("expected fan-out ok=1 gone=1, got ok=%d gone=%d", okCalls.Load(), goneCalls.Load())
	}
	if receivedEnc != "aes128gcm" || receivedUrgency != "high" {
		t.Fatalf("unexpected headers enc=%q urgency=%q", receivedEnc, receivedUrgency)
	}
	verifyVAPIDHeader(t, receivedAuth, srv.URL, "https://fleet.example.com", pubB64)

	plain := decryptWebPushRFC8291(t, receivedBody, ua1Priv, auth1)
	var payload WebPushPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("invalid decrypted payload JSON: %v (%s)", err, plain)
	}
	if payload.V != 1 || payload.Tag != "approval:apr-42" || payload.Title != "Approval needed: shell_exec" || payload.Body != "Run migration script" || payload.URL != "/#chat/work?topic=top-1" {
		t.Fatalf("unexpected decrypted payload: %+v", payload)
	}

	// /gone subscription should have been auto-pruned.
	if eng.store.CountPushSubscriptions() != 1 {
		t.Fatalf("expected 1 remaining subscription after 410 prune, got %d", eng.store.CountPushSubscriptions())
	}
}
