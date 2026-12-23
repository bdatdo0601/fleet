package assistant

import (
	"bytes"
	"cmp"
	"context"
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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	webPushRecordSize     uint32 = 4096
	webPushMaxPayloadSize        = 2500
	webPushDefaultSubject        = "mailto:noreply@fleet.local"
	webPushDefaultTTLSec         = 86400
	webPushMaxConcurrent         = 8
)

// WebPushPayload is the JSON envelope encrypted inside an RFC 8291 Web Push message.
type WebPushPayload struct {
	V          int    `json:"v"`
	Kind       string `json:"kind"`
	Tag        string `json:"tag"`
	Category   string `json:"category,omitempty"`
	ChannelID  string `json:"channel_id,omitempty"`
	TopicID    string `json:"topic_id,omitempty"`
	MessageID  int64  `json:"message_id,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	OutboxID   int64  `json:"outbox_id,omitempty"`
	Priority   string `json:"priority,omitempty"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	URL        string `json:"url"`
}

// WebPushNotifier encrypts notifications per RFC 8291 (aes128gcm) and delivers them via RFC 8292 (VAPID).
type WebPushNotifier struct {
	store                *Store
	cfg                  NotificationsConfig
	httpClient           *http.Client
	allowInsecureTestURL bool
}

// NewWebPushNotifier creates a WebPushNotifier backed by store.
func NewWebPushNotifier(store *Store, cfg NotificationsConfig, httpClient *http.Client) *WebPushNotifier {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &WebPushNotifier{
		store:      store,
		cfg:        normalizeNotificationsConfig(cfg),
		httpClient: httpClient,
	}
}

func decodeWebPushKey(raw string) ([]byte, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, errors.New("key is empty")
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(clean); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 encoding")
}

// ValidatePushSubscriptionInput validates a browser PushSubscription endpoint and key material,
// returning canonical RawURLEncoding base64 strings for p256dh and auth.
func ValidatePushSubscriptionInput(endpoint, p256dh, auth string, allowInsecure bool) (normP256DH, normAuth string, err error) {
	ep := strings.TrimSpace(endpoint)
	u, uErr := url.Parse(ep)
	if uErr != nil || u.Hostname() == "" {
		return "", "", newErr("invalid push subscription endpoint URL", http.StatusBadRequest)
	}
	if u.Scheme != "https" && (!allowInsecure || u.Scheme != "http") {
		return "", "", newErr("push subscription endpoint must use https://", http.StatusBadRequest)
	}
	pubBytes, pErr := decodeWebPushKey(p256dh)
	if pErr != nil || len(pubBytes) != 65 {
		return "", "", newErr("push subscription p256dh must be a 65-byte uncompressed P-256 public key", http.StatusBadRequest)
	}
	if _, err := ecdh.P256().NewPublicKey(pubBytes); err != nil {
		return "", "", newErr("push subscription p256dh is not a valid P-256 public key", http.StatusBadRequest)
	}
	authBytes, aErr := decodeWebPushKey(auth)
	if aErr != nil || len(authBytes) != 16 {
		return "", "", newErr("push subscription auth secret must be 16 bytes", http.StatusBadRequest)
	}
	return base64.RawURLEncoding.EncodeToString(pubBytes), base64.RawURLEncoding.EncodeToString(authBytes), nil
}

func encryptWebPushPayload(plaintext, uaPubBytes, authSecret []byte) ([]byte, error) {
	if len(uaPubBytes) != 65 || len(authSecret) != 16 {
		return nil, errors.New("invalid user-agent Web Push key material")
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return encryptWebPushPayloadWithKeys(plaintext, uaPub, authSecret, asPriv, salt)
}

func encryptWebPushPayloadWithKeys(plaintext []byte, uaPub *ecdh.PublicKey, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	uaPubBytes := uaPub.Bytes()
	asPubBytes := asPriv.PublicKey().Bytes()

	shared, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, err
	}
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	record := append(slices.Clone(plaintext), 0x02)
	ciphertext := gcm.Seal(nil, nonce, record, nil)

	out := make([]byte, 0, 16+4+1+len(asPubBytes)+len(ciphertext))
	out = append(out, salt...)
	var rsBuf [4]byte
	binary.BigEndian.PutUint32(rsBuf[:], webPushRecordSize)
	out = append(out, rsBuf[:]...)
	out = append(out, byte(len(asPubBytes)))
	out = append(out, asPubBytes...)
	out = append(out, ciphertext...)
	return out, nil
}

func resolveVAPIDSubject(fleetBaseURL string) string {
	raw := strings.TrimSpace(fleetBaseURL)
	if u, err := url.Parse(raw); err == nil && u.Scheme == "https" && u.Hostname() != "" {
		return raw
	}
	return webPushDefaultSubject
}

func buildVAPIDAuthHeader(endpoint, subject, pubB64, privB64 string, now time.Time) (string, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid endpoint URL for VAPID audience")
	}
	aud := u.Scheme + "://" + u.Host
	pubBytes, err := decodeWebPushKey(pubB64)
	if err != nil || len(pubBytes) != 65 {
		return "", errors.New("invalid VAPID public key")
	}
	privBytes, err := decodeWebPushKey(privB64)
	if err != nil || len(privBytes) != 32 {
		return "", errors.New("invalid VAPID private key")
	}
	ecdhPriv, err := ecdh.P256().NewPrivateKey(privBytes)
	if err != nil {
		return "", err
	}
	pubCanonical := ecdhPriv.PublicKey().Bytes()
	privKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), privBytes)
	if err != nil {
		return "", err
	}

	hdrJSON := `{"typ":"JWT","alg":"ES256"}`
	claimsJSON, err := json.Marshal(map[string]any{
		"aud": aud,
		"exp": now.Add(12 * time.Hour).Unix(),
		"sub": cmp.Or(strings.TrimSpace(subject), webPushDefaultSubject),
	})
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(hdrJSON)) + "." +
		base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, privKey, digest[:])
	if err != nil {
		return "", err
	}
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	jwt := unsigned + "." + base64.RawURLEncoding.EncodeToString(sig[:])
	return "vapid t=" + jwt + ", k=" + base64.RawURLEncoding.EncodeToString(pubCanonical), nil
}

func webPushTag(n Notification) string {
	if tag := strings.TrimSpace(n.Tag); tag != "" {
		return tag
	}
	if id := strings.TrimSpace(n.ApprovalID); id != "" {
		return "approval:" + id
	}
	if n.OutboxID > 0 {
		return fmt.Sprintf("outbox:%d", n.OutboxID)
	}
	if n.MessageID > 0 {
		return fmt.Sprintf("msg:%d", n.MessageID)
	}
	return "fleet-" + cmp.Or(strings.TrimSpace(n.ChannelID), "general")
}

func webPushUrgencyHeader(priority string) string {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "urgent":
		return "high"
	case "low":
		return "low"
	default:
		return "normal"
	}
}

func buildWebPushPayloadBytes(n Notification) ([]byte, error) {
	ch := cmp.Or(strings.TrimSpace(n.ChannelID), "general")
	targetURL := buildFleetRelativeDeepLink(ch, n.TopicID, n.MessageID)
	if rawLink := strings.TrimSpace(n.DeepLink); strings.HasPrefix(rawLink, "/") {
		targetURL = rawLink
	}
	p := WebPushPayload{
		V:          1,
		Kind:       "alert",
		Tag:        webPushTag(n),
		Category:   strings.TrimSpace(n.Category),
		ChannelID:  ch,
		TopicID:    strings.TrimSpace(n.TopicID),
		MessageID:  n.MessageID,
		ApprovalID: strings.TrimSpace(n.ApprovalID),
		OutboxID:   n.OutboxID,
		Priority:   cmp.Or(strings.ToLower(strings.TrimSpace(n.Priority)), "normal"),
		Title:      truncateText(cmp.Or(strings.TrimSpace(n.Title), "Fleet Assistant"), 120),
		Body:       truncateText(strings.TrimSpace(n.Summary), 600),
		URL:        targetURL,
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(b) <= webPushMaxPayloadSize {
		return b, nil
	}
	for maxBody := 300; maxBody >= 0 && len(b) > webPushMaxPayloadSize; maxBody -= 100 {
		p.Body = truncateText(strings.TrimSpace(n.Summary), maxBody)
		b, err = json.Marshal(p)
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (w *WebPushNotifier) sendOne(ctx context.Context, sub PushSubscription, plaintext []byte, pubB64, privB64, urgency string) (delivered, pruned bool, err error) {
	uaPub, err := decodeWebPushKey(sub.P256DH)
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, "invalid p256dh key")
		return false, false, err
	}
	authSecret, err := decodeWebPushKey(sub.Auth)
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, "invalid auth secret")
		return false, false, err
	}
	body, err := encryptWebPushPayload(plaintext, uaPub, authSecret)
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, "encrypt failed: "+err.Error())
		return false, false, err
	}
	authHeader, err := buildVAPIDAuthHeader(sub.Endpoint, resolveVAPIDSubject(w.cfg.FleetBaseURL), pubB64, privB64, time.Now().UTC())
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, "vapid failed: "+err.Error())
		return false, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, err.Error())
		return false, false, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", fmt.Sprint(webPushDefaultTTLSec))
	req.Header.Set("Urgency", urgency)
	req.Header.Set("Authorization", authHeader)

	resp, err := w.httpClient.Do(req)
	if err != nil {
		w.store.RecordPushDeliveryError(sub.ID, err.Error())
		return false, false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		w.store.RecordPushDeliverySuccess(sub.ID)
		return true, false, nil
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		_ = w.store.DeletePushSubscriptionByID(sub.ID)
		return false, true, nil
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	msg := fmt.Sprintf("web push HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	w.store.RecordPushDeliveryError(sub.ID, msg)
	return false, false, errors.New(msg)
}

// Send encrypts and pushes n to all registered Web Push subscriptions.
// Silent notifications are skipped (except category "test") because iOS/Safari Web Push
// revokes subscriptions that receive push events without displaying a visible notification.
func (w *WebPushNotifier) Send(ctx context.Context, n Notification) error {
	if w == nil || w.store == nil {
		return newErr("web push store unavailable", http.StatusServiceUnavailable)
	}
	if n.Silent && n.Category != "test" {
		return nil
	}
	subs, err := w.store.ListPushSubscriptions()
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}
	pubB64, privB64, err := w.store.EnsureVAPIDKeys()
	if err != nil {
		return err
	}
	plaintext, err := buildWebPushPayloadBytes(n)
	if err != nil {
		return err
	}
	urgency := webPushUrgencyHeader(n.Priority)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		sem       = make(chan struct{}, webPushMaxConcurrent)
		succeeded int
		pruned    int
		firstErr  error
	)
	for _, sub := range subs {
		if !w.allowInsecureTestURL && !strings.HasPrefix(sub.Endpoint, "https://") {
			mu.Lock()
			if firstErr == nil {
				firstErr = errors.New("refusing insecure non-https push endpoint")
			}
			mu.Unlock()
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(s PushSubscription) {
			defer wg.Done()
			defer func() { <-sem }()
			ok, gone, sErr := w.sendOne(ctx, s, plaintext, pubB64, privB64, urgency)
			mu.Lock()
			defer mu.Unlock()
			if ok {
				succeeded++
			}
			if gone {
				pruned++
			}
			if sErr != nil && firstErr == nil {
				firstErr = sErr
			}
		}(sub)
	}
	wg.Wait()
	if succeeded > 0 || pruned == len(subs) {
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return nil
}

// EnsureVAPIDPublicKey returns the assistant's persistent VAPID public key (base64url).
func (e *Engine) EnsureVAPIDPublicKey() (string, error) {
	if e == nil || e.store == nil {
		return "", newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	pub, _, err := e.store.EnsureVAPIDKeys()
	return pub, err
}

// RegisterPushSubscription validates and stores a Web Push subscription, enabling notifications if off.
func (e *Engine) RegisterPushSubscription(endpoint, p256dh, auth, label, userAgent, deviceName string) (PushSubscriptionView, error) {
	if e == nil || e.store == nil {
		return PushSubscriptionView{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	normP256DH, normAuth, err := ValidatePushSubscriptionInput(endpoint, p256dh, auth, false)
	if err != nil {
		return PushSubscriptionView{}, err
	}
	saved, err := e.store.UpsertPushSubscription(PushSubscription{
		Endpoint:   endpoint,
		P256DH:     normP256DH,
		Auth:       normAuth,
		Label:      label,
		UserAgent:  userAgent,
		DeviceName: deviceName,
	})
	if err != nil {
		return PushSubscriptionView{}, err
	}
	if !e.Config().Notifications.Enabled {
		_, _, _ = e.PatchConfig(context.Background(), map[string]any{
			"notifications": map[string]any{"enabled": true},
		}, false)
	}
	return saved.View(), nil
}

// ListPushSubscriptions returns secret-free views of all registered Web Push subscriptions.
func (e *Engine) ListPushSubscriptions() ([]PushSubscriptionView, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	subs, err := e.store.ListPushSubscriptions()
	if err != nil {
		return nil, err
	}
	views := make([]PushSubscriptionView, 0, len(subs))
	for _, s := range subs {
		views = append(views, s.View())
	}
	return views, nil
}

// DeletePushSubscriptionByEndpoint removes the Web Push subscription for endpoint.
func (e *Engine) DeletePushSubscriptionByEndpoint(endpoint string) error {
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	return e.store.DeletePushSubscriptionByEndpoint(endpoint)
}

// DeletePushSubscriptionByID removes the Web Push subscription matching id.
func (e *Engine) DeletePushSubscriptionByID(id string) error {
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	return e.store.DeletePushSubscriptionByID(id)
}
