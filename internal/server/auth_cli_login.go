package server

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	cliLoginChallengeTTL  = 5 * time.Minute
	maxCLILoginChallenges = 64
	cliApprovePageCSP     = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
)

type cliLoginChallenge struct {
	ID         string
	SecretHash [32]byte
	CSRFToken  string
	DeviceName string
	TTLMinutes int
	ExpiresAt  time.Time
	Status     string // "pending", "approved", "denied"
	Token      string
	Subject    string
	TokenExp   int64
	RevEpoch   uint64
}

type cliLoginChallengeStore struct {
	mu         sync.Mutex
	challenges map[string]*cliLoginChallenge
}

func newCLILoginChallengeStore() *cliLoginChallengeStore {
	return &cliLoginChallengeStore{
		challenges: make(map[string]*cliLoginChallenge),
	}
}

func (s *cliLoginChallengeStore) pruneExpiredLocked(now time.Time) {
	for id, ch := range s.challenges {
		if now.After(ch.ExpiresAt) {
			delete(s.challenges, id)
		}
	}
}

var cliApprovePageTmpl = template.Must(template.New("cli_approve").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Approve Fleet CLI Login</title>
<style>
body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;background:#0f172a;color:#e2e8f0;margin:0;padding:24px}
.card{max-width:460px;margin:48px auto;background:#1e293b;border:1px solid #334155;border-radius:12px;padding:24px}
h1{font-size:18px;margin:0 0 12px}
p{font-size:14px;line-height:1.5;color:#cbd5e1;margin:0 0 16px}
.meta{background:#0f172a;border-radius:8px;padding:12px;font-size:13px;margin-bottom:20px}
.row{display:flex;justify-content:space-between;gap:12px;margin:4px 0}
.k{color:#94a3b8}
.actions{display:flex;gap:10px}
button{flex:1;padding:10px 14px;border-radius:8px;border:0;font-weight:600;cursor:pointer;font-size:14px}
.approve{background:#22c55e;color:#052e16}
.deny{background:#334155;color:#f8fafc}
</style>
</head>
<body>
<div class="card">
<h1>{{.Title}}</h1>
{{if .Done}}
<p>{{.Message}}</p>
{{else}}
<p>Confirm granting a short-lived CLI admin session.</p>
<div class="meta">
<div class="row"><span class="k">Device</span><span>{{.DeviceName}}</span></div>
<div class="row"><span class="k">Signed-in user</span><span>{{.Subject}}</span></div>
<div class="row"><span class="k">Lifetime</span><span>{{.TTLMinutes}} minutes</span></div>
</div>
<form method="POST" action="/auth/cli-approve">
<input type="hidden" name="challenge_id" value="{{.ChallengeID}}">
<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
<div class="actions">
<button class="approve" type="submit" name="decision" value="approve">Approve CLI Login</button>
<button class="deny" type="submit" name="decision" value="deny">Deny</button>
</div>
</form>
{{end}}
</div>
</body>
</html>`))

type cliApprovePageData struct {
	Title       string
	Done        bool
	Message     string
	ChallengeID string
	CSRFToken   string
	DeviceName  string
	Subject     string
	TTLMinutes  int
}

func renderCLIApprovePage(w http.ResponseWriter, status int, data cliApprovePageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", cliApprovePageCSP)
	w.WriteHeader(status)
	_ = cliApprovePageTmpl.Execute(w, data)
}

func buildCLIApproveURL(r *http.Request, fleet *core.Fleet, challengeID string) string {
	if dom := detectFleetDomain(fleet); dom != "" {
		return "https://" + dom + "/auth/cli-approve?challenge=" + url.QueryEscape(challengeID)
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/auth/cli-approve?challenge=" + url.QueryEscape(challengeID)
}

func handleStartCLISession(fleet *core.Fleet, store *cliLoginChallengeStore) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			TTLMinutes int `json:"ttl_minutes"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.TTLMinutes < 0 {
			return &core.FleetError{Msg: "ttl_minutes must be non-negative", Status: http.StatusBadRequest}
		}
		cfg, _ := auth.LoadConfig(fleet.Root)
		if !cfg.Enabled {
			return &core.FleetError{Msg: "core edge auth is not enabled", Status: http.StatusBadRequest}
		}
		ttlMin := clampCLISessionTTL(req.TTLMinutes, cfg.CLIAdminSessionTTLMinutes)
		id, err := auth.RandomURLToken(18)
		if err != nil {
			return err
		}
		secret, err := auth.RandomURLToken(32)
		if err != nil {
			return err
		}
		csrf, err := auth.RandomURLToken(24)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		exp := now.Add(cliLoginChallengeTTL)

		store.mu.Lock()
		store.pruneExpiredLocked(now)
		if len(store.challenges) >= maxCLILoginChallenges {
			store.mu.Unlock()
			return &core.FleetError{Msg: "too many pending CLI login challenges; try again shortly", Status: http.StatusTooManyRequests}
		}
		store.challenges[id] = &cliLoginChallenge{
			ID:         id,
			SecretHash: sha256.Sum256([]byte(secret)),
			CSRFToken:  csrf,
			DeviceName: caller.Name,
			TTLMinutes: ttlMin,
			ExpiresAt:  exp,
			Status:     "pending",
		}
		store.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"challenge_id":  id,
			"secret":        secret,
			"authorize_url": buildCLIApproveURL(r, fleet, id),
			"expires_at":    exp.Format(time.RFC3339),
		})
		return nil
	}
}

func handlePollCLISession(_ *core.Fleet, store *cliLoginChallengeStore) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			ChallengeID string `json:"challenge_id"`
			Secret      string `json:"secret"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		id := strings.TrimSpace(req.ChallengeID)
		if id == "" || strings.TrimSpace(req.Secret) == "" {
			return &core.FleetError{Msg: "challenge_id and secret are required", Status: http.StatusBadRequest}
		}
		gotHash := sha256.Sum256([]byte(strings.TrimSpace(req.Secret)))
		now := time.Now().UTC()

		store.mu.Lock()
		store.pruneExpiredLocked(now)
		ch, ok := store.challenges[id]
		if !ok {
			store.mu.Unlock()
			return &core.FleetError{Msg: "CLI login challenge not found or expired", Status: http.StatusNotFound}
		}
		if !strings.EqualFold(ch.DeviceName, caller.Name) || subtle.ConstantTimeCompare(gotHash[:], ch.SecretHash[:]) != 1 {
			store.mu.Unlock()
			return &core.FleetError{Msg: "forbidden: CLI login challenge secret or device mismatch", Status: http.StatusForbidden}
		}
		status := ch.Status
		if status == "pending" {
			store.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
			return nil
		}
		snapshot := *ch
		delete(store.challenges, id)
		store.mu.Unlock()

		if snapshot.Status != "approved" {
			writeJSON(w, http.StatusOK, map[string]any{"status": "denied"})
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":           "approved",
			"token":            snapshot.Token,
			"device":           snapshot.DeviceName,
			"subject":          snapshot.Subject,
			"expires_at":       time.Unix(snapshot.TokenExp, 0).UTC().Format(time.RFC3339),
			"revocation_epoch": snapshot.RevEpoch,
		})
		return nil
	}
}

func requireHumanCLIApprover(r *http.Request, fleet *core.Fleet, caller *registry.Device) (auth.IdentityClaims, error) {
	cfg, err := auth.LoadConfig(fleet.Root)
	if err != nil || !cfg.Enabled {
		return auth.IdentityClaims{}, &core.FleetError{Msg: "core edge auth is not configured", Status: http.StatusServiceUnavailable}
	}
	_, pub, kErr := auth.LoadIdentityKey(fleet.Root)
	if kErr != nil || len(pub) != 32 {
		return auth.IdentityClaims{}, &core.FleetError{Msg: "identity verification key unavailable", Status: http.StatusServiceUnavailable}
	}
	claims, ok := verifyHumanIdentity(r, fleet, caller, pub, time.Now().UTC())
	if !ok {
		return auth.IdentityClaims{}, &core.FleetError{Msg: "human OIDC authentication required", Status: http.StatusUnauthorized}
	}
	return claims, nil
}

func handleCLIApprovePage(fleet *core.Fleet, store *cliLoginChallengeStore) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		claims, err := requireHumanCLIApprover(r, fleet, caller)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(r.URL.Query().Get("challenge"))
		if id == "" {
			renderCLIApprovePage(w, http.StatusBadRequest, cliApprovePageData{
				Title:   "Invalid CLI Login Request",
				Done:    true,
				Message: "Missing challenge parameter.",
			})
			return nil
		}
		now := time.Now().UTC()
		store.mu.Lock()
		store.pruneExpiredLocked(now)
		ch, ok := store.challenges[id]
		var deviceName, csrf string
		var ttlMin int
		pending := ok && ch.Status == "pending"
		if pending {
			deviceName = ch.DeviceName
			csrf = ch.CSRFToken
			ttlMin = ch.TTLMinutes
		}
		store.mu.Unlock()

		if !pending {
			renderCLIApprovePage(w, http.StatusNotFound, cliApprovePageData{
				Title:   "CLI Login Expired",
				Done:    true,
				Message: "This CLI login challenge is missing, expired, or already completed.",
			})
			return nil
		}
		renderCLIApprovePage(w, http.StatusOK, cliApprovePageData{
			Title:       "Approve Fleet CLI Login",
			ChallengeID: id,
			CSRFToken:   csrf,
			DeviceName:  deviceName,
			Subject:     cmp.Or(claims.Email, claims.Sub),
			TTLMinutes:  ttlMin,
		})
		return nil
	}
}

func handleCLIApproveSubmit(fleet *core.Fleet, store *cliLoginChallengeStore) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		claims, err := requireHumanCLIApprover(r, fleet, caller)
		if err != nil {
			return err
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
		if err := r.ParseForm(); err != nil {
			return &core.FleetError{Msg: "invalid approval form submission", Status: http.StatusBadRequest}
		}
		id := strings.TrimSpace(r.FormValue("challenge_id"))
		csrf := strings.TrimSpace(r.FormValue("csrf_token"))
		decision := strings.ToLower(strings.TrimSpace(r.FormValue("decision")))
		if id == "" || csrf == "" || (decision != "approve" && decision != "deny") {
			return &core.FleetError{Msg: "missing or invalid approval fields", Status: http.StatusBadRequest}
		}

		priv, _, kErr := auth.EnsureIdentityKey(fleet.Root)
		if kErr != nil {
			return kErr
		}
		now := time.Now().UTC()
		sub := cmp.Or(claims.Email, claims.Sub)
		revEpoch := fleet.CurrentRevocationEpoch()

		store.mu.Lock()
		store.pruneExpiredLocked(now)
		ch, ok := store.challenges[id]
		if !ok || ch.Status != "pending" {
			store.mu.Unlock()
			renderCLIApprovePage(w, http.StatusNotFound, cliApprovePageData{
				Title:   "CLI Login Expired",
				Done:    true,
				Message: "This CLI login challenge is missing, expired, or already completed.",
			})
			return nil
		}
		if len(csrf) != len(ch.CSRFToken) || subtle.ConstantTimeCompare([]byte(csrf), []byte(ch.CSRFToken)) != 1 {
			store.mu.Unlock()
			return &core.FleetError{Msg: "invalid CSRF token", Status: http.StatusForbidden}
		}
		if decision == "deny" {
			ch.Status = "denied"
			devName := ch.DeviceName
			store.mu.Unlock()
			renderCLIApprovePage(w, http.StatusOK, cliApprovePageData{
				Title:   "CLI Login Denied",
				Done:    true,
				Message: "Denied CLI admin login for " + devName + ". You may close this window.",
			})
			return nil
		}
		tok, exp, sErr := auth.SignCLISessionToken(priv, ch.DeviceName, sub, revEpoch, time.Duration(ch.TTLMinutes)*time.Minute, now)
		if sErr != nil {
			store.mu.Unlock()
			return sErr
		}
		ch.Status = "approved"
		ch.Token = tok
		ch.Subject = sub
		ch.TokenExp = exp
		ch.RevEpoch = revEpoch
		devName := ch.DeviceName
		store.mu.Unlock()

		renderCLIApprovePage(w, http.StatusOK, cliApprovePageData{
			Title:   "CLI Login Approved",
			Done:    true,
			Message: "Approved CLI admin login for " + devName + ". Return to your terminal and close this window.",
		})
		return nil
	}
}
