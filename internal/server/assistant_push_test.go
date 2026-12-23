package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAssistantPushRoutesFlow(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	// 1. Fetch VAPID public key.
	st, _, raw := doRawReq(t, srv.URL+"/v1/assistant/push/vapid-public-key", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET vapid-public-key expected 200, got %d (%s)", st, raw)
	}
	var keyResp struct {
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal(raw, &keyResp); err != nil || keyResp.PublicKey == "" {
		t.Fatalf("unexpected vapid-public-key response: %s (err=%v)", raw, err)
	}
	pubDecoded, err := base64.RawURLEncoding.DecodeString(keyResp.PublicKey)
	if err != nil || len(pubDecoded) != 65 {
		t.Fatalf("expected 65-byte VAPID public key, got len=%d err=%v", len(pubDecoded), err)
	}

	// 2. TestNotification fails with 400 when 0 subscriptions are registered.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/notifications/test", http.MethodPost, `{}`, nil, ""); st != http.StatusBadRequest {
		t.Fatalf("POST notifications/test with 0 subs expected 400, got %d", st)
	}

	// 3. Register a subscription via POST (auto-enables notifications.enabled).
	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	endpoint := "https://push.example.com/send/super-secret-path"
	p256dh := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(auth)
	payload := fmt.Sprintf(`{"endpoint":%q,"keys":{"p256dh":%q,"auth":%q},"label":"iPhone PWA"}`, endpoint, p256dh, authB64)

	st, _, raw = doRawReq(t, srv.URL+"/v1/assistant/push/subscriptions", http.MethodPost, payload, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("POST push/subscriptions expected 201, got %d (%s)", st, raw)
	}
	var createResp struct {
		Subscription struct {
			ID           string `json:"id"`
			EndpointHost string `json:"endpoint_host"`
			Label        string `json:"label"`
		} `json:"subscription"`
	}
	if err := json.Unmarshal(raw, &createResp); err != nil || createResp.Subscription.ID == "" {
		t.Fatalf("unexpected create response: %s (err=%v)", raw, err)
	}
	if createResp.Subscription.EndpointHost != "push.example.com" || createResp.Subscription.Label != "iPhone PWA" {
		t.Fatalf("unexpected created subscription view: %+v", createResp.Subscription)
	}
	if strings.Contains(string(raw), "super-secret-path") || strings.Contains(string(raw), authB64) {
		t.Fatalf("POST response leaked secret endpoint token or auth: %s", raw)
	}
	if !eng.Config().Notifications.Enabled {
		t.Fatal("expected registering first push subscription to enable notifications.enabled")
	}

	// 4. List subscriptions returns redacted views.
	st, _, raw = doRawReq(t, srv.URL+"/v1/assistant/push/subscriptions", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET push/subscriptions expected 200, got %d (%s)", st, raw)
	}
	if strings.Contains(string(raw), "super-secret-path") || strings.Contains(string(raw), authB64) {
		t.Fatalf("GET response leaked secret endpoint token or auth: %s", raw)
	}
	var listResp struct {
		Enabled       bool `json:"enabled"`
		Subscriptions []struct {
			ID string `json:"id"`
		} `json:"subscriptions"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil || !listResp.Enabled || len(listResp.Subscriptions) != 1 {
		t.Fatalf("unexpected list response: %s (err=%v)", raw, err)
	}

	// 5. Delete by ID.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/push/subscriptions/"+createResp.Subscription.ID, http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE push/subscriptions/{id} expected 200, got %d", st)
	}
	if eng.Store().CountPushSubscriptions() != 0 {
		t.Fatal("expected 0 subscriptions after DELETE by ID")
	}

	// 6. Re-register and delete by endpoint JSON body.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/push/subscriptions", http.MethodPost, payload, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("re-register expected 201, got %d", st)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/push/subscriptions", http.MethodDelete, fmt.Sprintf(`{"endpoint":%q}`, endpoint), nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE push/subscriptions by endpoint expected 200, got %d", st)
	}
	if eng.Store().CountPushSubscriptions() != 0 {
		t.Fatal("expected 0 subscriptions after DELETE by endpoint")
	}
}
