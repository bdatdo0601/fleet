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

	gotExp, rem, ok := CheckGCloudTokenExpiry(home, now)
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

	mgr.CheckOnce(now)
	mgr.CheckOnce(now) // deduped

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
	if len(events) != 3 {
		t.Fatalf("expected 3 events (expiring, url_ready, completed), got %+v", events)
	}
	if events[0].Status != "expiring" || events[1].Status != "url_ready" || events[2].Status != "completed" {
		t.Fatalf("unexpected event sequence: %+v", events)
	}
	if !strings.HasPrefix(events[1].AuthURL, "https://accounts.google.com/") {
		t.Fatalf("unexpected auth url: %q", events[1].AuthURL)
	}
}
