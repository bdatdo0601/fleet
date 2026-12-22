package registry

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// RexLease represents a Passkey-gated remote Rex or VNC access lease in fleet.db.
type RexLease struct {
	ID             string   `json:"id"`
	Service        string   `json:"service"`
	CallerDevice   string   `json:"caller_device"`
	CallerIP       string   `json:"caller_ip"`
	CallerSub      string   `json:"caller_sub"`
	TargetDevice   string   `json:"target_device"`
	AuthMode       string   `json:"auth_mode"`
	TokenHash      string   `json:"-"`
	TrustScore     int      `json:"trust_score"`
	TrustTier      string   `json:"trust_tier"`
	TrustFactors   []string `json:"trust_factors"`
	CreatedAt      string   `json:"created_at"`
	ExpiresAt      string   `json:"expires_at"`
	IdleTimeoutSec int      `json:"idle_timeout_sec"`
	LastActivityAt string   `json:"last_activity_at"`
	RevokedAt      *string  `json:"revoked_at,omitempty"`
	RevokedReason  *string  `json:"revoked_reason,omitempty"`
}

const rexLeaseCols = "id, service, caller_device, caller_ip, caller_sub, target_device, auth_mode, token_hash, trust_score, trust_tier, trust_factors, created_at, expires_at, idle_timeout_sec, last_activity_at, revoked_at, revoked_reason"

func scanRexLease(scanner interface{ Scan(...any) error }) (*RexLease, error) {
	var l RexLease
	var factorsJSON string
	err := scanner.Scan(
		&l.ID, &l.Service, &l.CallerDevice, &l.CallerIP, &l.CallerSub, &l.TargetDevice,
		&l.AuthMode, &l.TokenHash, &l.TrustScore, &l.TrustTier, &factorsJSON,
		&l.CreatedAt, &l.ExpiresAt, &l.IdleTimeoutSec, &l.LastActivityAt,
		&l.RevokedAt, &l.RevokedReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l.Service = cmp.Or(strings.ToLower(strings.TrimSpace(l.Service)), "rex")
	if strings.TrimSpace(factorsJSON) != "" {
		_ = json.Unmarshal([]byte(factorsJSON), &l.TrustFactors)
	}
	if l.TrustFactors == nil {
		l.TrustFactors = []string{}
	}
	return &l, nil
}

// CreateRexLease inserts a new Rex or VNC lease record.
func (r *Registry) CreateRexLease(l RexLease) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	l.Service = cmp.Or(strings.ToLower(strings.TrimSpace(l.Service)), "rex")
	factors := l.TrustFactors
	if factors == nil {
		factors = []string{}
	}
	fj, err := json.Marshal(factors)
	if err != nil {
		fj = []byte("[]")
	}
	now := NowISO()
	if l.CreatedAt == "" {
		l.CreatedAt = now
	}
	if l.LastActivityAt == "" {
		l.LastActivityAt = now
	}
	_, err = r.db.Exec(
		"INSERT INTO rex_leases("+rexLeaseCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		l.ID, l.Service, l.CallerDevice, l.CallerIP, l.CallerSub, l.TargetDevice,
		l.AuthMode, l.TokenHash, l.TrustScore, l.TrustTier, string(fj),
		l.CreatedAt, l.ExpiresAt, l.IdleTimeoutSec, l.LastActivityAt,
		l.RevokedAt, l.RevokedReason,
	)
	return err
}

// GetRexLease retrieves a lease by ID, or nil if not found.
func (r *Registry) GetRexLease(id string) (*RexLease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	return scanRexLease(r.db.QueryRow("SELECT "+rexLeaseCols+" FROM rex_leases WHERE id = ?", id))
}

// ListActiveRexLeases returns all non-revoked, unexpired leases as of nowISO.
func (r *Registry) ListActiveRexLeases(nowISO string) ([]RexLease, error) {
	return r.ListActiveLeasesByService(nowISO, "")
}

// ListActiveLeasesByService returns active leases filtered by service ("rex" or "vnc"), or all when empty.
func (r *Registry) ListActiveLeasesByService(nowISO, service string) ([]RexLease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	if nowISO == "" {
		nowISO = NowISO()
	}
	svc := strings.ToLower(strings.TrimSpace(service))
	query := "SELECT " + rexLeaseCols + " FROM rex_leases WHERE revoked_at IS NULL AND expires_at > ?"
	args := []any{nowISO}
	if svc != "" {
		query += " AND service = ?"
		args = append(args, svc)
	}
	query += " ORDER BY created_at DESC"
	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RexLease{}
	for rows.Next() {
		l, err := scanRexLease(rows)
		if err != nil {
			return nil, err
		}
		if l != nil {
			out = append(out, *l)
		}
	}
	return out, rows.Err()
}

// TouchRexLease updates last_activity_at on an active lease.
func (r *Registry) TouchRexLease(id, atISO string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	if atISO == "" {
		atISO = NowISO()
	}
	_, err := r.db.Exec("UPDATE rex_leases SET last_activity_at = ? WHERE id = ? AND revoked_at IS NULL", atISO, id)
	return err
}

// RevokeRexLease marks a single lease revoked with the given reason.
func (r *Registry) RevokeRexLease(id, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	_, err := r.db.Exec(
		"UPDATE rex_leases SET revoked_at = ?, revoked_reason = ? WHERE id = ? AND revoked_at IS NULL",
		NowISO(), reason, id,
	)
	return err
}

// RevokeRexLeasesForDevice revokes all active leases where device is either caller or target.
func (r *Registry) RevokeRexLeasesForDevice(device, reason string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return 0, errRegistryClosed
	}
	res, err := r.db.Exec(
		"UPDATE rex_leases SET revoked_at = ?, revoked_reason = ? WHERE revoked_at IS NULL AND (caller_device = ? OR target_device = ?)",
		NowISO(), reason, device, device,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RevokeAllRexLeases revokes every active Rex lease across the fleet.
func (r *Registry) RevokeAllRexLeases(reason string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return 0, errRegistryClosed
	}
	res, err := r.db.Exec(
		"UPDATE rex_leases SET revoked_at = ?, revoked_reason = ? WHERE revoked_at IS NULL",
		NowISO(), reason,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
