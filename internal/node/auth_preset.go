package node

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // register pure-Go sqlite driver for reading gcloud access_tokens.db

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	gcloudProbeCooldown   = 15 * time.Minute
	gcloudWatchInterval   = 5 * time.Minute
	presetCaptureAttempts = 20
	presetCaptureInterval = 500 * time.Millisecond
)

var gcloudReauthErrSubstrings = []string{
	"reauthentication failed",
	"reauthentication required",
	"reauth",
	"invalid_rapt",
	"rapt_required",
	"invalid_grant",
	"token has been expired or revoked",
	"gcloud auth login",
	"credentials have expired",
	"no credentialed accounts",
}

var (
	googleAuthURLRE  = regexp.MustCompile(`https://accounts\.google\.com/[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)
	genericAuthURLRE = regexp.MustCompile(`https://(?:github\.com/login/device|device\.sso\.[A-Za-z0-9.-]+/[^\s]+)`)
)

var authPresetCommands = map[string][]string{
	"gcloud":     {"gcloud", "auth", "login", "--no-launch-browser"},
	"gcloud-adc": {"gcloud", "auth", "application-default", "login", "--no-launch-browser"},
	"gh":         {"gh", "auth", "login"},
	"aws-sso":    {"aws", "sso", "login", "--no-browser"},
}

func extractPresetAuthURL(raw string) string {
	if raw == "" {
		return ""
	}
	clean := ansiEscapeRE.ReplaceAllString(raw, "")
	if m := googleAuthURLRE.FindString(clean); m != "" {
		return strings.TrimRight(m, ".,);]")
	}
	if m := genericAuthURLRE.FindString(clean); m != "" {
		return strings.TrimRight(m, ".,);]")
	}
	return ""
}

func parseGCloudExpiry(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func isGCloudServiceAccount(account string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(account)), ".gserviceaccount.com")
}

func isGCloudReauthError(output string) bool {
	low := strings.ToLower(output)
	for _, needle := range gcloudReauthErrSubstrings {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func readActiveGCloudAccount(homeDir string) (account string, configured bool) {
	gcloudDir := filepath.Join(homeDir, ".config", "gcloud")
	active := "default"
	if raw, err := os.ReadFile(filepath.Join(gcloudDir, "active_config")); err == nil {
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
			if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
				return "", false
			}
			active = trimmed
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	cfgRaw, err := os.ReadFile(filepath.Join(gcloudDir, "configurations", "config_"+active))
	if err != nil {
		return "", false
	}
	inCore := false
	for line := range strings.SplitSeq(string(cfgRaw), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			continue
		}
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			section := strings.ToLower(strings.TrimSpace(trim[1 : len(trim)-1]))
			inCore = section == "core"
			continue
		}
		if !inCore {
			continue
		}
		k, v, ok := strings.Cut(trim, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "account") {
			return strings.TrimSpace(v), true
		}
	}
	return "", true
}

func checkGCloudActiveTokenExpiry(homeDir string, now time.Time) (account string, expiresAt time.Time, remaining time.Duration, ok bool) {
	h := strings.TrimSpace(homeDir)
	if h == "" {
		if uh, err := os.UserHomeDir(); err == nil {
			h = uh
		}
	}
	if h == "" {
		return "", time.Time{}, 0, false
	}
	acct, configured := readActiveGCloudAccount(h)
	if (configured && acct == "") || isGCloudServiceAccount(acct) {
		return "", time.Time{}, 0, false
	}
	dbPath := filepath.Join(h, ".config", "gcloud", "access_tokens.db")
	if _, err := os.Stat(dbPath); err != nil {
		return "", time.Time{}, 0, false
	}
	dsn := "file:" + filepath.ToSlash(dbPath) + "?mode=ro&_busy_timeout=1000"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", time.Time{}, 0, false
	}
	defer func() { _ = db.Close() }()

	var raw string
	if acct != "" {
		if err := db.QueryRow("SELECT token_expiry FROM access_tokens WHERE account_id = ? LIMIT 1", acct).Scan(&raw); err != nil {
			return "", time.Time{}, 0, false
		}
	} else {
		var dbAcct string
		if err := db.QueryRow("SELECT account_id, token_expiry FROM access_tokens ORDER BY token_expiry DESC LIMIT 1").Scan(&dbAcct, &raw); err != nil {
			return "", time.Time{}, 0, false
		}
		if isGCloudServiceAccount(dbAcct) {
			return "", time.Time{}, 0, false
		}
		acct = strings.TrimSpace(dbAcct)
	}
	exp, parsed := parseGCloudExpiry(raw)
	if !parsed {
		return "", time.Time{}, 0, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return acct, exp, exp.Sub(now), true
}

// AuthPresetOpts configures AuthPresetManager.
type AuthPresetOpts struct {
	Device        string
	HomeDir       string
	PolicyPath    string
	HubPubKeyPath string
	HubPubKey     ed25519.PublicKey
	RunCmdFn      RunCaptureCmdFn
	EmitResultFn  func(agents.AuthPresetResultFrame)
	CaptureWait   time.Duration
}

type activeAuthPreset struct {
	id        string
	preset    string
	rexSess   string
	rexBlock  string
	expiresAt time.Time
	timer     *time.Timer
	closeOnce sync.Once
}

// AuthPresetManager executes signed single-use CLI auth refresh presets inside isolated temp Rex blocks.
type AuthPresetManager struct {
	opts        AuthPresetOpts
	mu          sync.Mutex
	active      map[string]*activeAuthPreset
	lastWarned  time.Time
	lastProbeAt time.Time
}

// NewAuthPresetManager constructs an AuthPresetManager.
func NewAuthPresetManager(opts AuthPresetOpts) *AuthPresetManager {
	if opts.CaptureWait <= 0 {
		opts.CaptureWait = presetCaptureInterval
	}
	return &AuthPresetManager{
		opts:   opts,
		active: map[string]*activeAuthPreset{},
	}
}

func (m *AuthPresetManager) emit(res agents.AuthPresetResultFrame) {
	if m.opts.EmitResultFn != nil {
		m.opts.EmitResultFn(res)
	}
}

func (m *AuthPresetManager) loadHubPubKey() (ed25519.PublicKey, error) {
	if len(m.opts.HubPubKey) == ed25519.PublicKeySize {
		return m.opts.HubPubKey, nil
	}
	p := cmp.Or(strings.TrimSpace(m.opts.HubPubKeyPath), paths.DefaultHubIdentityPubPath)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read hub identity pubkey %s: %w", p, err)
	}
	return auth.DecodePublicKeyBase64(string(raw))
}

func (m *AuthPresetManager) runCmd(ctx context.Context, cmd []string) (stdout, stderr string, rc int) {
	if m.opts.RunCmdFn != nil {
		return m.opts.RunCmdFn(ctx, cmd)
	}
	d := &Daemon{}
	return d.runCaptureCmd(ctx, cmd)
}

func (m *AuthPresetManager) cleanupPreset(ctx context.Context, ap *activeAuthPreset, status, msg string) {
	ap.closeOnce.Do(func() {
		if ap.timer != nil {
			ap.timer.Stop()
		}
		m.mu.Lock()
		if m.active[ap.id] == ap {
			delete(m.active, ap.id)
		}
		m.mu.Unlock()
		killCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _, _ = m.runCmd(killCtx, []string{"rex", "kill", "-s", ap.rexSess})
		if status != "" {
			m.emit(agents.AuthPresetResultFrame{
				ID:      ap.id,
				Preset:  ap.preset,
				Status:  status,
				Message: msg,
			})
		}
	})
}

// HandlePresetReq verifies a signed cli_auth_preset ticket, spawns a temp Rex block, and returns its auth URL.
func (m *AuthPresetManager) HandlePresetReq(ctx context.Context, frame agents.AuthPresetReqFrame) error {
	pol, err := LoadNodePolicy(m.opts.PolicyPath)
	if err != nil {
		m.emit(agents.AuthPresetResultFrame{ID: frame.ID, Preset: frame.Preset, Status: "error", Error: err.Error()})
		return err
	}
	pub, err := m.loadHubPubKey()
	if err != nil {
		m.emit(agents.AuthPresetResultFrame{ID: frame.ID, Preset: frame.Preset, Status: "error", Error: err.Error()})
		return err
	}
	now := time.Now().UTC()
	ticket, err := auth.VerifyAuthPresetTicket(pub, frame.Ticket, m.opts.Device, now)
	if err != nil {
		m.emit(agents.AuthPresetResultFrame{ID: frame.ID, Preset: frame.Preset, Status: "error", Error: err.Error()})
		return err
	}
	preset := strings.ToLower(strings.TrimSpace(ticket.Preset))
	if !pol.AllowsPreset(preset) {
		err := fmt.Errorf("auth preset %q is disallowed by local node policy", preset)
		m.emit(agents.AuthPresetResultFrame{ID: ticket.ID, Preset: preset, Status: "error", Error: err.Error()})
		return err
	}
	cmdArgs, ok := authPresetCommands[preset]
	if !ok {
		err := fmt.Errorf("unsupported auth preset %q", preset)
		m.emit(agents.AuthPresetResultFrame{ID: ticket.ID, Preset: preset, Status: "error", Error: err.Error()})
		return err
	}

	ttl := min(time.Until(time.Unix(ticket.ExpiresAt, 0).UTC()), time.Duration(pol.AuthPresetTTLMinutes)*time.Minute)
	if ttl <= 0 {
		err := errors.New("auth preset ticket expired")
		m.emit(agents.AuthPresetResultFrame{ID: ticket.ID, Preset: preset, Status: "expired", Error: err.Error()})
		return err
	}

	sessName := "fleet-auth-" + ticket.ID
	blkName := "auth"
	spawnCmd := append([]string{"rex", "run", "-s", sessName, "-b", blkName, "--"}, cmdArgs...)
	if _, stderr, rc := m.runCmd(ctx, spawnCmd); rc != 0 {
		err := fmt.Errorf("start temp rex preset block failed (%d): %s", rc, stderr)
		m.emit(agents.AuthPresetResultFrame{ID: ticket.ID, Preset: preset, Status: "error", Error: err.Error()})
		return err
	}
	ap := &activeAuthPreset{
		id:        ticket.ID,
		preset:    preset,
		rexSess:   sessName,
		rexBlock:  blkName,
		expiresAt: now.Add(ttl),
	}
	ap.timer = time.AfterFunc(ttl, func() {
		m.cleanupPreset(ctx, ap, "expired", "auth preset timed out")
	})
	m.mu.Lock()
	m.active[ticket.ID] = ap
	m.mu.Unlock()

	authURL := ""
	for range presetCaptureAttempts {
		out, _, rc := m.runCmd(ctx, []string{"rex", "capture", "--trim", "-s", sessName, "-b", blkName})
		if rc == 0 {
			if u := extractPresetAuthURL(out); u != "" {
				authURL = u
				break
			}
		}
		t := time.NewTimer(m.opts.CaptureWait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			m.cleanupPreset(ctx, ap, "error", "canceled while waiting for auth URL")
			return ctx.Err()
		}
	}
	if authURL == "" {
		m.cleanupPreset(ctx, ap, "error", "timed out waiting for auth URL")
		return errors.New("timed out waiting for auth URL")
	}
	m.emit(agents.AuthPresetResultFrame{
		ID:      ticket.ID,
		Preset:  preset,
		Status:  "url_ready",
		AuthURL: authURL,
	})
	return nil
}

// HandlePresetCode feeds the user-entered verification code into the temp Rex block, verifies, and tears it down.
func (m *AuthPresetManager) HandlePresetCode(ctx context.Context, frame agents.AuthPresetCodeFrame) error {
	m.mu.Lock()
	ap := m.active[strings.TrimSpace(frame.ID)]
	m.mu.Unlock()
	if ap == nil {
		return errors.New("auth preset session not found or expired")
	}
	code := strings.TrimSpace(frame.Code)
	if code == "" {
		return errors.New("empty verification code")
	}
	if _, stderr, rc := m.runCmd(ctx, []string{"rex", "send", "-s", ap.rexSess, "-b", ap.rexBlock, code + "\n"}); rc != 0 {
		m.cleanupPreset(ctx, ap, "error", "failed to send verification code: "+stderr)
		return fmt.Errorf("rex send failed: %s", stderr)
	}
	msg := "verification code submitted"
	if ap.preset == "gcloud" || ap.preset == "gcloud-adc" {
		if out, _, rc := m.runCmd(ctx, []string{"gcloud", "auth", "list", "--format=value(account)"}); rc == 0 && strings.TrimSpace(out) != "" {
			msg = "gcloud credentials refreshed"
		}
	}
	m.cleanupPreset(ctx, ap, "completed", msg)
	return nil
}

// CheckOnce probes gcloud auth state when the cached access token is expired and emits expiring only on reauth failure.
func (m *AuthPresetManager) CheckOnce(now time.Time) {
	m.CheckOnceContext(context.Background(), now)
}

// CheckOnceContext probes gcloud auth state using ctx when the cached access token is expired.
func (m *AuthPresetManager) CheckOnceContext(ctx context.Context, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	acct, exp, rem, ok := checkGCloudActiveTokenExpiry(m.opts.HomeDir, now)
	if !ok {
		return
	}
	if rem > 0 {
		m.mu.Lock()
		m.lastWarned = time.Time{}
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	if !m.lastWarned.IsZero() && m.lastWarned.Equal(exp) {
		m.mu.Unlock()
		return
	}
	if !m.lastProbeAt.IsZero() && now.Sub(m.lastProbeAt) < gcloudProbeCooldown {
		m.mu.Unlock()
		return
	}
	m.lastProbeAt = now
	m.mu.Unlock()

	cmd := []string{"gcloud", "auth", "print-access-token", "--quiet"}
	if acct != "" {
		cmd = append(cmd, "--account="+acct)
	}
	// Never log, store, or emit stdout; it contains a live access token when rc == 0.
	stdout, stderr, rc := m.runCmd(ctx, cmd)
	if rc == 0 {
		m.mu.Lock()
		m.lastWarned = time.Time{}
		m.mu.Unlock()
		return
	}
	errText := cmp.Or(stderr, stdout)
	if !isGCloudReauthError(errText) {
		return
	}
	m.mu.Lock()
	m.lastWarned = exp
	m.mu.Unlock()

	m.emit(agents.AuthPresetResultFrame{
		Preset:  "gcloud",
		Status:  "expiring",
		Message: fmt.Sprintf("%s: GCP credentials expired — interactive login required", m.opts.Device),
	})
}

// RunWatcher periodically checks gcloud token expiry until ctx is canceled.
func (m *AuthPresetManager) RunWatcher(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = gcloudWatchInterval
	}
	m.CheckOnceContext(ctx, time.Now().UTC())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.CheckOnceContext(ctx, time.Now().UTC())
		}
	}
}

// CloseAll terminates any active temporary auth preset Rex blocks.
func (m *AuthPresetManager) CloseAll(ctx context.Context) {
	m.mu.Lock()
	list := make([]*activeAuthPreset, 0, len(m.active))
	for _, ap := range m.active {
		list = append(list, ap)
	}
	m.mu.Unlock()
	for _, ap := range list {
		m.cleanupPreset(ctx, ap, "", "")
	}
}
