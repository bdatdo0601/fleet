package assistant

import (
	"cmp"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	metaWebPushVAPIDPub  = "webpush_vapid_pub"
	metaWebPushVAPIDPriv = "webpush_vapid_priv"
)

// PushSubscription stores one browser Web Push (RFC 8291) subscription.
type PushSubscription struct {
	ID            string `json:"id"`
	Endpoint      string `json:"endpoint"`
	P256DH        string `json:"p256dh"`
	Auth          string `json:"auth"`
	Label         string `json:"label,omitempty"`
	UserAgent     string `json:"user_agent,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

// PushSubscriptionView exposes a secret-free summary of a PushSubscription to API clients.
type PushSubscriptionView struct {
	ID            string `json:"id"`
	EndpointHost  string `json:"endpoint_host"`
	Label         string `json:"label,omitempty"`
	DeviceName    string `json:"device_name,omitempty"`
	UserAgent     string `json:"user_agent,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

// View returns a redacted PushSubscriptionView omitting endpoint path tokens and key material.
func (s PushSubscription) View() PushSubscriptionView {
	host := ""
	if u, err := url.Parse(strings.TrimSpace(s.Endpoint)); err == nil {
		host = u.Host
	}
	return PushSubscriptionView{
		ID:            s.ID,
		EndpointHost:  host,
		Label:         s.Label,
		DeviceName:    s.DeviceName,
		UserAgent:     s.UserAgent,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
		LastSuccessAt: s.LastSuccessAt,
		LastError:     s.LastError,
	}
}

// EnsureVAPIDKeys returns the persisted P-256 VAPID keypair, generating and storing it once if absent.
func (s *Store) EnsureVAPIDKeys() (pubB64, privB64 string, err error) {
	if s == nil || s.db == nil {
		return "", "", newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var pub, priv string
	errPub := s.db.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, metaWebPushVAPIDPub).Scan(&pub)
	errPriv := s.db.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, metaWebPushVAPIDPriv).Scan(&priv)
	if errPub == nil && errPriv == nil && strings.TrimSpace(pub) != "" && strings.TrimSpace(priv) != "" {
		return strings.TrimSpace(pub), strings.TrimSpace(priv), nil
	}
	if errPub != nil && !errors.Is(errPub, sql.ErrNoRows) {
		return "", "", errPub
	}
	if errPriv != nil && !errors.Is(errPriv, sql.ErrNoRows) {
		return "", "", errPriv
	}

	key, gErr := ecdh.P256().GenerateKey(rand.Reader)
	if gErr != nil {
		return "", "", gErr
	}
	pubB64 = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	privB64 = base64.RawURLEncoding.EncodeToString(key.Bytes())

	tx, tErr := s.db.Begin()
	if tErr != nil {
		return "", "", tErr
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaWebPushVAPIDPub, pubB64,
	); err != nil {
		return "", "", err
	}
	if _, err := tx.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaWebPushVAPIDPriv, privB64,
	); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return pubB64, privB64, nil
}

// UpsertPushSubscription inserts or updates a Web Push subscription keyed by endpoint URL.
func (s *Store) UpsertPushSubscription(sub PushSubscription) (PushSubscription, error) {
	if s == nil || s.db == nil {
		return PushSubscription{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	endpoint := strings.TrimSpace(sub.Endpoint)
	if endpoint == "" {
		return PushSubscription{}, newErr("push subscription endpoint is required", http.StatusBadRequest)
	}
	now := registry.NowISO()
	id := cmp.Or(strings.TrimSpace(sub.ID), randomHexID("push"))
	label := truncateText(strings.TrimSpace(sub.Label), 120)
	ua := truncateText(strings.TrimSpace(sub.UserAgent), 300)
	dev := truncateText(strings.TrimSpace(sub.DeviceName), 120)

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.Exec(
		`INSERT INTO assistant_push_subscriptions(
			id, endpoint, p256dh, auth, label, user_agent, device_name, created_at, updated_at, last_success_at, last_error
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', '')
		ON CONFLICT(endpoint) DO UPDATE SET
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			label = CASE WHEN excluded.label != '' THEN excluded.label ELSE assistant_push_subscriptions.label END,
			user_agent = CASE WHEN excluded.user_agent != '' THEN excluded.user_agent ELSE assistant_push_subscriptions.user_agent END,
			device_name = CASE WHEN excluded.device_name != '' THEN excluded.device_name ELSE assistant_push_subscriptions.device_name END,
			updated_at = excluded.updated_at,
			last_error = ''`,
		id, endpoint, strings.TrimSpace(sub.P256DH), strings.TrimSpace(sub.Auth), label, ua, dev, now, now,
	); err != nil {
		return PushSubscription{}, err
	}

	var out PushSubscription
	if err := s.db.QueryRow(
		`SELECT id, endpoint, p256dh, auth, label, user_agent, device_name, created_at, updated_at, last_success_at, last_error
		 FROM assistant_push_subscriptions WHERE endpoint = ?`,
		endpoint,
	).Scan(
		&out.ID, &out.Endpoint, &out.P256DH, &out.Auth, &out.Label, &out.UserAgent, &out.DeviceName,
		&out.CreatedAt, &out.UpdatedAt, &out.LastSuccessAt, &out.LastError,
	); err != nil {
		return PushSubscription{}, err
	}
	return out, nil
}

// ListPushSubscriptions returns all registered Web Push subscriptions ordered by most recently updated.
func (s *Store) ListPushSubscriptions() ([]PushSubscription, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	return queryStoreRows(
		s,
		func(row interface{ Scan(...any) error }) (PushSubscription, error) {
			var out PushSubscription
			err := row.Scan(
				&out.ID, &out.Endpoint, &out.P256DH, &out.Auth, &out.Label, &out.UserAgent, &out.DeviceName,
				&out.CreatedAt, &out.UpdatedAt, &out.LastSuccessAt, &out.LastError,
			)
			return out, err
		},
		`SELECT id, endpoint, p256dh, auth, label, user_agent, device_name, created_at, updated_at, last_success_at, last_error
		 FROM assistant_push_subscriptions
		 ORDER BY updated_at DESC`,
	)
}

// CountPushSubscriptions returns the number of registered Web Push subscriptions.
func (s *Store) CountPushSubscriptions() int {
	if s == nil || s.db == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_push_subscriptions`).Scan(&n)
	return n
}

// DeletePushSubscriptionByEndpoint removes the subscription matching endpoint.
func (s *Store) DeletePushSubscriptionByEndpoint(endpoint string) error {
	if s == nil || s.db == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	clean := strings.TrimSpace(endpoint)
	if clean == "" {
		return newErr("endpoint is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_push_subscriptions WHERE endpoint = ?`, clean)
	return err
}

// DeletePushSubscriptionByID removes the subscription matching id.
func (s *Store) DeletePushSubscriptionByID(id string) error {
	if s == nil || s.db == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	clean := strings.TrimSpace(id)
	if clean == "" {
		return newErr("subscription id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_push_subscriptions WHERE id = ?`, clean)
	return err
}

// RecordPushDeliverySuccess updates last_success_at and clears last_error for a subscription.
func (s *Store) RecordPushDeliverySuccess(id string) {
	if s == nil || s.db == nil || strings.TrimSpace(id) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(
		`UPDATE assistant_push_subscriptions SET last_success_at = ?, last_error = '' WHERE id = ?`,
		registry.NowISO(), strings.TrimSpace(id),
	)
}

// RecordPushDeliveryError records the latest delivery error string for a subscription.
func (s *Store) RecordPushDeliveryError(id, errMsg string) {
	if s == nil || s.db == nil || strings.TrimSpace(id) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(
		`UPDATE assistant_push_subscriptions SET last_error = ? WHERE id = ?`,
		truncateText(strings.TrimSpace(errMsg), 300), strings.TrimSpace(id),
	)
}
