package toolplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SaveProvider upserts a Provider definition in toolplane.db.
func (s *Store) SaveProvider(p Provider) (Provider, error) {
	p.ID = strings.ToLower(strings.TrimSpace(p.ID))
	if p.ID == "" {
		return Provider{}, newErr(400, "bad_request", "provider id is required")
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	if p.AuthMethod == "" {
		p.AuthMethod = "1password"
	}
	if p.Placement == "" {
		p.Placement = "bearer"
	}
	hostsJSON, _ := json.Marshal(p.AllowedHosts)
	scopesJSON, _ := json.Marshal(p.OAuthScopes)
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.CreatedAt == "" {
		p.CreatedAt = nowISO()
	}
	_, err := s.db.Exec(`INSERT INTO tool_providers(id, name, auth_method, allowed_hosts_json, placement, health_url, oauth_auth_url, oauth_token_url, oauth_scopes_json, created_at)
VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, auth_method=excluded.auth_method, allowed_hosts_json=excluded.allowed_hosts_json,
placement=excluded.placement, health_url=excluded.health_url, oauth_auth_url=excluded.oauth_auth_url, oauth_token_url=excluded.oauth_token_url,
oauth_scopes_json=excluded.oauth_scopes_json`,
		p.ID, p.Name, p.AuthMethod, string(hostsJSON), p.Placement, p.HealthURL, p.OAuthAuthURL, p.OAuthTokURL, string(scopesJSON), p.CreatedAt)
	return p, err
}

// GetProvider returns one Provider by ID.
func (s *Store) GetProvider(id string) (Provider, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p Provider
	var hostsJSON, scopesJSON string
	err := s.db.QueryRow(`SELECT id, name, auth_method, allowed_hosts_json, placement, health_url, oauth_auth_url, oauth_token_url, oauth_scopes_json, created_at FROM tool_providers WHERE id=?`,
		strings.ToLower(strings.TrimSpace(id))).Scan(&p.ID, &p.Name, &p.AuthMethod, &hostsJSON, &p.Placement, &p.HealthURL, &p.OAuthAuthURL, &p.OAuthTokURL, &scopesJSON, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Provider{}, false, nil
	}
	if err != nil {
		return Provider{}, false, err
	}
	_ = json.Unmarshal([]byte(hostsJSON), &p.AllowedHosts)
	_ = json.Unmarshal([]byte(scopesJSON), &p.OAuthScopes)
	return p, true, nil
}

// ListProviders returns all configured Providers.
func (s *Store) ListProviders() ([]Provider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, name, auth_method, allowed_hosts_json, placement, health_url, oauth_auth_url, oauth_token_url, oauth_scopes_json, created_at FROM tool_providers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Provider
	for rows.Next() {
		var p Provider
		var hostsJSON, scopesJSON string
		if err := rows.Scan(&p.ID, &p.Name, &p.AuthMethod, &hostsJSON, &p.Placement, &p.HealthURL, &p.OAuthAuthURL, &p.OAuthTokURL, &scopesJSON, &p.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(hostsJSON), &p.AllowedHosts)
		_ = json.Unmarshal([]byte(scopesJSON), &p.OAuthScopes)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteProvider deletes one Provider by ID.
func (s *Store) DeleteProvider(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM tool_providers WHERE id=?`, strings.ToLower(strings.TrimSpace(id)))
	return err
}

// SaveAccount upserts an Account binding in toolplane.db.
func (s *Store) SaveAccount(a Account) (Account, error) {
	a.ID = strings.ToLower(strings.TrimSpace(a.ID))
	a.ProviderID = strings.ToLower(strings.TrimSpace(a.ProviderID))
	if a.ID == "" || a.ProviderID == "" {
		return Account{}, newErr(400, "bad_request", "account id and provider_id are required")
	}
	if a.Label == "" {
		a.Label = a.ID
	}
	if a.Status == "" {
		a.Status = "unverified"
	}
	now := nowISO()
	if a.CreatedAt == "" {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO tool_accounts(id, provider_id, label, op_ref, status, last_error, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET provider_id=excluded.provider_id, label=excluded.label, op_ref=excluded.op_ref,
status=excluded.status, last_error=excluded.last_error, updated_at=excluded.updated_at`,
		a.ID, a.ProviderID, a.Label, a.OPRef, a.Status, a.LastError, a.CreatedAt, a.UpdatedAt)
	return a, err
}

// GetAccount fetches one Account by ID.
func (s *Store) GetAccount(id string) (Account, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var a Account
	err := s.db.QueryRow(`SELECT id, provider_id, label, op_ref, status, last_error, created_at, updated_at FROM tool_accounts WHERE id=?`,
		strings.ToLower(strings.TrimSpace(id))).Scan(&a.ID, &a.ProviderID, &a.Label, &a.OPRef, &a.Status, &a.LastError, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, err
	}
	return a, true, nil
}

// ListAccounts returns all saved Accounts.
func (s *Store) ListAccounts() ([]Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, provider_id, label, op_ref, status, last_error, created_at, updated_at FROM tool_accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Account
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.ProviderID, &a.Label, &a.OPRef, &a.Status, &a.LastError, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAccount deletes one Account and any associated OAuth token.
func (s *Store) DeleteAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(id))
	_, _ = s.db.Exec(`DELETE FROM tool_oauth_tokens WHERE account_id=?`, key)
	_, err := s.db.Exec(`DELETE FROM tool_accounts WHERE id=?`, key)
	return err
}

// SaveOAuthToken stores an OAuth token bundle for an account.
func (s *Store) SaveOAuthToken(accountID, accessToken, refreshToken, tokenType, expiresAt string) error {
	if tokenType == "" {
		tokenType = "Bearer"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO tool_oauth_tokens(account_id, access_token, refresh_token, token_type, expires_at, updated_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(account_id) DO UPDATE SET access_token=excluded.access_token, refresh_token=excluded.refresh_token,
token_type=excluded.token_type, expires_at=excluded.expires_at, updated_at=excluded.updated_at`,
		strings.ToLower(strings.TrimSpace(accountID)), accessToken, refreshToken, tokenType, expiresAt, nowISO())
	return err
}

// GetOAuthToken returns the stored access token for an account.
func (s *Store) GetOAuthToken(accountID string) (accessToken, refreshToken, tokenType, expiresAt string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.db.QueryRow(`SELECT access_token, refresh_token, token_type, expires_at FROM tool_oauth_tokens WHERE account_id=?`,
		strings.ToLower(strings.TrimSpace(accountID))).Scan(&accessToken, &refreshToken, &tokenType, &expiresAt)
	return accessToken, refreshToken, tokenType, expiresAt, err == nil
}

// ResolveAccountSecret resolves the real secret in memory from 1Password or stored OAuth tokens.
func (svc *Service) ResolveAccountSecret(ctx context.Context, accountID string) (secret string, prov Provider, err error) {
	acc, ok, err := svc.store.GetAccount(accountID)
	if err != nil {
		return "", Provider{}, err
	}
	if !ok {
		return "", Provider{}, newErr(404, "account_not_found", fmt.Sprintf("account %q not found", accountID))
	}
	prov, ok, err = svc.store.GetProvider(acc.ProviderID)
	if err != nil {
		return "", Provider{}, err
	}
	if !ok {
		return "", Provider{}, newErr(404, "provider_not_found", fmt.Sprintf("provider %q not found", acc.ProviderID))
	}
	if strings.HasPrefix(strings.TrimSpace(acc.OPRef), "op://") {
		if svc.op == nil {
			return "", Provider{}, newErr(503, "op_unavailable", "1Password client unavailable")
		}
		secret, err = svc.op.Read(ctx, acc.OPRef)
		if err != nil {
			return "", Provider{}, err
		}
		return secret, prov, nil
	}
	if tok, _, _, _, hasTok := svc.store.GetOAuthToken(acc.ID); hasTok && tok != "" {
		return tok, prov, nil
	}
	return "", Provider{}, newErr(400, "account_unconfigured", fmt.Sprintf("account %q has no op_ref or OAuth token", accountID))
}

// CheckAccountHealth executes a dual-probe health check:
// 1. Authenticated request succeeds (2xx).
// 2. Unauthenticated request is refused (401/403).
func (svc *Service) CheckAccountHealth(ctx context.Context, accountID string) (Account, error) {
	acc, ok, err := svc.store.GetAccount(accountID)
	if err != nil {
		return Account{}, err
	}
	if !ok {
		return Account{}, newErr(404, "account_not_found", fmt.Sprintf("account %q not found", accountID))
	}
	secret, prov, err := svc.ResolveAccountSecret(ctx, accountID)
	if err != nil {
		acc.Status = "error"
		acc.LastError = err.Error()
		_, _ = svc.store.SaveAccount(acc)
		return acc, err
	}
	if strings.TrimSpace(prov.HealthURL) == "" {
		acc.Status = "healthy"
		acc.LastError = ""
		return svc.store.SaveAccount(acc)
	}
	if svc.secretProxy != nil {
		authRes, fErr := svc.secretProxy.FetchWithAccount(ctx, accountID, http.MethodGet, prov.HealthURL, nil, "")
		if fErr != nil {
			acc.Status = "error"
			acc.LastError = scrubSecret(fErr.Error(), secret)
			_, _ = svc.store.SaveAccount(acc)
			return acc, newErr(502, "health_probe_failed", acc.LastError)
		}
		if authRes.Status < 200 || authRes.Status >= 300 {
			acc.Status = "error"
			acc.LastError = fmt.Sprintf("authenticated probe returned HTTP %d", authRes.Status)
			_, _ = svc.store.SaveAccount(acc)
			return acc, newErr(502, "health_probe_failed", acc.LastError)
		}
		if unauthRes, uErr := svc.secretProxy.FetchWithAccount(ctx, "", http.MethodGet, prov.HealthURL, nil, ""); uErr == nil {
			if unauthRes.Status >= 200 && unauthRes.Status < 300 {
				acc.Status = "error"
				acc.LastError = fmt.Sprintf("unauthenticated probe unexpectedly returned HTTP %d", unauthRes.Status)
				_, _ = svc.store.SaveAccount(acc)
				return acc, newErr(502, "health_probe_weak", acc.LastError)
			}
		}
		acc.Status = "healthy"
		acc.LastError = ""
		return svc.store.SaveAccount(acc)
	}
	cli := svc.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 10 * time.Second}
	}
	authReq, err := http.NewRequestWithContext(ctx, http.MethodGet, prov.HealthURL, nil)
	if err != nil {
		return acc, err
	}
	applyPlacement(authReq, prov.Placement, secret)
	authResp, err := cli.Do(authReq)
	if err != nil {
		acc.Status = "error"
		acc.LastError = scrubSecret(err.Error(), secret)
		_, _ = svc.store.SaveAccount(acc)
		return acc, newErr(502, "health_probe_failed", acc.LastError)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode < 200 || authResp.StatusCode >= 300 {
		acc.Status = "error"
		acc.LastError = fmt.Sprintf("authenticated probe returned HTTP %d", authResp.StatusCode)
		_, _ = svc.store.SaveAccount(acc)
		return acc, newErr(502, "health_probe_failed", acc.LastError)
	}

	unauthReq, err := http.NewRequestWithContext(ctx, http.MethodGet, prov.HealthURL, nil)
	if err == nil {
		if unauthResp, uErr := cli.Do(unauthReq); uErr == nil {
			_ = unauthResp.Body.Close()
			if unauthResp.StatusCode >= 200 && unauthResp.StatusCode < 300 {
				acc.Status = "error"
				acc.LastError = fmt.Sprintf("unauthenticated probe unexpectedly returned HTTP %d", unauthResp.StatusCode)
				_, _ = svc.store.SaveAccount(acc)
				return acc, newErr(502, "health_probe_weak", acc.LastError)
			}
		}
	}
	acc.Status = "healthy"
	acc.LastError = ""
	return svc.store.SaveAccount(acc)
}
