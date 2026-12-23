package node

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
)

func TestLoadNodePolicyDefaultsAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	pol, err := LoadNodePolicy(missing)
	if err != nil || !pol.AllowRexTunnel || !pol.AllowsPreset("gcloud") {
		t.Fatalf("expected default policy when missing, got %+v err=%v", pol, err)
	}

	ttl, idle := pol.ClampLease(24*time.Hour, 2*time.Hour)
	if ttl != 12*time.Hour || idle != 60*time.Minute {
		t.Fatalf("unexpected clamp: ttl=%s idle=%s", ttl, idle)
	}

	// Group/world writable file must fail closed.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"allow_rex_tunnel":true}`), 0o666); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(bad, 0o666)
	polBad, err := LoadNodePolicy(bad)
	if err == nil || polBad.AllowRexTunnel {
		t.Fatalf("expected fail-closed error for writable policy, got %+v err=%v", polBad, err)
	}

	// Valid restrictive policy.
	good := filepath.Join(dir, "good.json")
	content := `{"version":1,"allow_rex_tunnel":true,"max_rex_lease_ttl_minutes":30,"max_rex_idle_timeout_minutes":10,"allowed_auth_presets":["gcloud"],"auth_preset_ttl_minutes":5}`
	if err := os.WriteFile(good, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	polGood, err := LoadNodePolicy(good)
	if err != nil {
		t.Fatalf("load good policy: %v", err)
	}
	if !polGood.AllowsPreset("gcloud") || polGood.AllowsPreset("aws-sso") {
		t.Fatalf("unexpected preset policy: %+v", polGood.AllowedAuthPresets)
	}
	ttl, idle = polGood.ClampLease(2*time.Hour, 30*time.Minute)
	if ttl != 30*time.Minute || idle != 10*time.Minute {
		t.Fatalf("expected 30m/10m clamp, got %s/%s", ttl, idle)
	}
}

func TestGCloudExpiryAndAuthPresetFlow(t *testing.T) {
	home := t.TempDir()
	gcloudDir := filepath.Join(home, ".config", "gcloud")
	if err := os.MkdirAll(gcloudDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(gcloudDir, "access_tokens.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(15 * time.Minute)
	if _, err := db.Exec(`CREATE TABLE access_tokens (account_id TEXT, token_expiry TEXT); INSERT INTO access_tokens VALUES ('me@example.com', ?)`, exp.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	_, gotExp, rem, ok := checkGCloudActiveTokenExpiry(home, now)
	if !ok || !gotExp.Equal(exp) || rem != 15*time.Minute {
		t.Fatalf("unexpected gcloud expiry: exp=%v rem=%v ok=%v", gotExp, rem, ok)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []agents.AuthPresetResultFrame
	var cmds []string
	mgr := NewAuthPresetManager(AuthPresetOpts{
		Device:      "mbpppf2",
		HomeDir:     home,
		PolicyPath:  filepath.Join(home, "absent-policy.json"),
		HubPubKey:   pub,
		CaptureWait: time.Millisecond,
		RunCmdFn: func(_ context.Context, cmd []string) (string, string, int) {
			mu.Lock()
			cmds = append(cmds, strings.Join(cmd, " "))
			mu.Unlock()
			if len(cmd) >= 2 && cmd[0] == "rex" && cmd[1] == "capture" {
				return "Open:\nhttps://accounts.google.com/o/oauth2/auth?client_id=123\n", "", 0
			}
			if len(cmd) >= 2 && cmd[0] == "gcloud" && cmd[1] == "auth" {
				return "me@example.com", "", 0
			}
			return "", "", 0
		},
		EmitResultFn: func(res agents.AuthPresetResultFrame) {
			mu.Lock()
			events = append(events, res)
			mu.Unlock()
		},
	})

	// Active cached access token (+15m) must NOT alert or invoke gcloud print-access-token.
	mgr.CheckOnce(now)
	mu.Lock()
	evCount := len(events)
	cmdCount := len(cmds)
	mu.Unlock()
	if evCount != 0 || cmdCount != 0 {
		t.Fatalf("expected no events or probes for valid cached token, got events=%d cmds=%d", evCount, cmdCount)
	}

	ticket, err := auth.SignAuthPresetTicket(priv, auth.AuthPresetTicket{
		ID: "p1", TargetDevice: "mbpppf2", CallerDevice: "phone", CallerSub: "dat",
		Preset: "gcloud", IssuedAt: now.Unix(), ExpiresAt: now.Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.HandlePresetReq(context.Background(), agents.AuthPresetReqFrame{
		ID: "p1", Ticket: ticket, Preset: "gcloud", ExpiresAt: now.Add(10 * time.Minute).Unix(),
	}); err != nil {
		t.Fatalf("HandlePresetReq: %v", err)
	}
	if err := mgr.HandlePresetCode(context.Background(), agents.AuthPresetCodeFrame{
		ID: "p1", Code: "4/mock-code",
	}); err != nil {
		t.Fatalf("HandlePresetCode: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("expected 2 events (url_ready, completed), got %+v", events)
	}
	if events[0].Status != "url_ready" || events[1].Status != "completed" {
		t.Fatalf("unexpected event sequence: %+v", events)
	}
	if !strings.HasPrefix(events[0].AuthURL, "https://accounts.google.com/") {
		t.Fatalf("unexpected auth url: %q", events[0].AuthURL)
	}
}

func writeTestGCloudDB(t *testing.T, home string, rows map[string]time.Time) {
	t.Helper()
	gcloudDir := filepath.Join(home, ".config", "gcloud")
	if err := os.MkdirAll(gcloudDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(gcloudDir, "access_tokens.db")
	_ = os.Remove(dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE access_tokens (account_id TEXT, token_expiry TEXT)`); err != nil {
		t.Fatal(err)
	}
	for acct, exp := range rows {
		if _, err := db.Exec(`INSERT INTO access_tokens VALUES (?, ?)`, acct, exp.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
}

func writeTestGCloudConfig(t *testing.T, home, active, account string) {
	t.Helper()
	cfgDir := filepath.Join(home, ".config", "gcloud", "configurations")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "gcloud", "active_config"), []byte(active+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "[core]\nproject = test-proj\n"
	if account != "" {
		body += "account = " + account + "\n"
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config_"+active), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGCloudExpiryProbeBehavior(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("expired access token refreshed cleanly emits nothing", func(t *testing.T) {
		home := t.TempDir()
		writeTestGCloudDB(t, home, map[string]time.Time{"me@example.com": now.Add(-5 * time.Minute)})
		writeTestGCloudConfig(t, home, "default", "me@example.com")

		var events []agents.AuthPresetResultFrame
		var probes []string
		mgr := NewAuthPresetManager(AuthPresetOpts{
			Device:  "mini",
			HomeDir: home,
			RunCmdFn: func(_ context.Context, cmd []string) (string, string, int) {
				probes = append(probes, strings.Join(cmd, " "))
				return "ya29.secret-live-token", "", 0
			},
			EmitResultFn: func(res agents.AuthPresetResultFrame) { events = append(events, res) },
		})

		mgr.CheckOnce(now)
		if len(probes) != 1 || probes[0] != "gcloud auth print-access-token --quiet --account=me@example.com" {
			t.Fatalf("unexpected probe cmds: %v", probes)
		}
		if len(events) != 0 {
			t.Fatalf("expected no events on successful refresh, got %+v", events)
		}
	})

	t.Run("transient probe error emits nothing and honors cooldown", func(t *testing.T) {
		home := t.TempDir()
		writeTestGCloudDB(t, home, map[string]time.Time{"me@example.com": now.Add(-5 * time.Minute)})

		var events []agents.AuthPresetResultFrame
		probeCount := 0
		mgr := NewAuthPresetManager(AuthPresetOpts{
			Device:  "mini",
			HomeDir: home,
			RunCmdFn: func(_ context.Context, _ []string) (string, string, int) {
				probeCount++
				return "", "temporary network timeout contacting oauth2.googleapis.com", 1
			},
			EmitResultFn: func(res agents.AuthPresetResultFrame) { events = append(events, res) },
		})

		mgr.CheckOnce(now)
		mgr.CheckOnce(now.Add(5 * time.Minute)) // within 15m cooldown
		if probeCount != 1 {
			t.Fatalf("expected 1 probe within cooldown, got %d", probeCount)
		}
		if len(events) != 0 {
			t.Fatalf("expected no events on transient error, got %+v", events)
		}
		mgr.CheckOnce(now.Add(gcloudProbeCooldown + time.Second))
		if probeCount != 2 {
			t.Fatalf("expected 2nd probe after cooldown, got %d", probeCount)
		}
	})

	t.Run("reauth error emits single expiring event and dedupes", func(t *testing.T) {
		home := t.TempDir()
		writeTestGCloudDB(t, home, map[string]time.Time{"me@example.com": now.Add(-5 * time.Minute)})

		var events []agents.AuthPresetResultFrame
		probeCount := 0
		mgr := NewAuthPresetManager(AuthPresetOpts{
			Device:  "mini",
			HomeDir: home,
			RunCmdFn: func(_ context.Context, _ []string) (string, string, int) {
				probeCount++
				return "", "ERROR: (gcloud.auth.print-access-token) Reauthentication failed. Please run:\n  $ gcloud auth login", 1
			},
			EmitResultFn: func(res agents.AuthPresetResultFrame) { events = append(events, res) },
		})

		mgr.CheckOnce(now)
		mgr.CheckOnce(now.Add(gcloudProbeCooldown + time.Second)) // deduped by same exp
		if probeCount != 1 {
			t.Fatalf("expected dedupe to suppress re-probe for same exp, got %d", probeCount)
		}
		if len(events) != 1 || events[0].Status != "expiring" || events[0].Preset != "gcloud" {
			t.Fatalf("expected 1 expiring event, got %+v", events)
		}
		if strings.Contains(events[0].Message, "ERROR:") {
			t.Fatalf("expected sanitized message without raw stderr, got %q", events[0].Message)
		}
	})

	t.Run("active config filters account and skips service accounts", func(t *testing.T) {
		home := t.TempDir()
		stale := now.Add(-2 * time.Hour)
		fresh := now.Add(20 * time.Minute)
		writeTestGCloudDB(t, home, map[string]time.Time{
			"old-acct@example.com": stale,
			"active@example.com":   fresh,
		})
		writeTestGCloudConfig(t, home, "work", "active@example.com")

		_, gotExp, rem, ok := checkGCloudActiveTokenExpiry(home, now)
		if !ok || !gotExp.Equal(fresh) || rem != 20*time.Minute {
			t.Fatalf("expected active account expiry %v, got exp=%v rem=%v ok=%v", fresh, gotExp, rem, ok)
		}

		// Service account must be skipped even when expired.
		sa := "ci-bot@my-proj.iam.gserviceaccount.com"
		writeTestGCloudDB(t, home, map[string]time.Time{sa: stale})
		writeTestGCloudConfig(t, home, "work", sa)
		if _, _, _, ok := checkGCloudActiveTokenExpiry(home, now); ok {
			t.Fatalf("expected service account to be skipped")
		}

		// Fallback without active config must also skip service accounts.
		homeNoCfg := t.TempDir()
		writeTestGCloudDB(t, homeNoCfg, map[string]time.Time{sa: stale})
		if _, _, _, ok := checkGCloudActiveTokenExpiry(homeNoCfg, now); ok {
			t.Fatalf("expected service account to be skipped without active config")
		}
	})
}
