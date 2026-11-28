package core

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	_ "modernc.org/sqlite"
)

func TestOpenMigratesLegacySlackerRoutingAndJobsOnce(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed legacy ~/.fleet/slacker.json containing routing defaults & devices alongside Slack accounts.
	slackerCfg := `{
  "accounts": {"default": {"id": "default", "enabled": true}},
  "devices": {
    "laptop": {"workspace_dir": "~/workspace"},
    "mbpppf2": {"workspace_dir": "~/src"}
  },
  "default_devices": ["laptop", "mbpppf2"],
  "default_strategy": "round_robin",
  "default_policy": "safe",
  "channels": {"C1": {"channel_id": "C1", "repo_path": "fleet"}}
}`
	if err := os.WriteFile(filepath.Join(stateDir, "slacker.json"), []byte(slackerCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed legacy ~/.fleet/slacker.db containing slacker_jobs, slacker_runtime, and slacker_dispatch_state.
	db, err := sql.Open("sqlite", filepath.Join(stateDir, "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE slacker_jobs (
  id TEXT PRIMARY KEY,
  account TEXT NOT NULL DEFAULT 'default',
  event_id TEXT NOT NULL,
  channel_id TEXT NOT NULL,
  channel_name TEXT NOT NULL DEFAULT '',
  message_ts TEXT NOT NULL,
  thread_ts TEXT NOT NULL DEFAULT '',
  reaction TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL DEFAULT '',
  target_device TEXT NOT NULL,
  repo_path TEXT NOT NULL,
  use_tmux INTEGER NOT NULL DEFAULT 0,
  policy TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL,
  session_name TEXT NOT NULL,
  prompt TEXT NOT NULL,
  permalink TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  attempt_count INTEGER NOT NULL DEFAULT 0,
  claimed_by TEXT NOT NULL DEFAULT '',
  claimed_at TEXT NOT NULL DEFAULT '',
  lease_expires_at TEXT NOT NULL DEFAULT '',
  receipt_id TEXT NOT NULL DEFAULT '',
  backend TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE slacker_runtime (
  role TEXT PRIMARY KEY,
  pid INTEGER NOT NULL DEFAULT 0,
  connected INTEGER NOT NULL DEFAULT 0,
  last_poll_at TEXT NOT NULL DEFAULT '',
  last_event_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
CREATE TABLE slacker_dispatch_state (
  scope TEXT PRIMARY KEY,
  last_device TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
INSERT INTO slacker_jobs(id, account, event_id, channel_id, channel_name, message_ts, reaction, user_id, target_device, repo_path, harness, session_name, prompt, status, created_at, updated_at)
VALUES ('job-legacy-1', 'default', 'EvLeg1', 'C1', 'eng', '10.1', 'claude', 'U1', 'laptop', '~/workspace/fleet', 'claude', 'slack-c1-10-1', 'legacy task', 'launched', '2026-01-01T00:00:00+00:00', '2026-01-01T00:00:00+00:00');
INSERT INTO slacker_runtime(role, pid, connected, last_poll_at, updated_at)
VALUES ('worker:laptop', 456, 1, '2026-01-01T00:00:00+00:00', '2026-01-01T00:00:00+00:00'),
       ('listener:default', 123, 1, '', '2026-01-01T00:00:00+00:00');
INSERT INTO slacker_dispatch_state(scope, last_device, updated_at)
VALUES ('default', 'laptop', '2026-01-01T00:00:00+00:00');
`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	_, miniPub := makeKeypair(t, tmp, "mini")
	f, err := Initialize(InitOpts{
		Root:             stateDir,
		Host:             "home.example.com",
		Port:             443,
		LanIP:            "192.168.1.50",
		Passphrase:       testPassphrase,
		LighthousePubkey: miniPub,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	// Verify routing config migrated into agents.json.
	rcfg, err := agents.LoadRoutingConfig(f.AgentConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if rcfg.DefaultStrategy != agents.StrategyRoundRobin || rcfg.DefaultPolicy != "safe" ||
		len(rcfg.DefaultDevices) != 2 || rcfg.Devices["mbpppf2"].WorkspaceDir != "~/src" {
		t.Fatalf("unexpected migrated agents.json: %+v", rcfg)
	}

	// Verify legacy job, worker (excluding listener runtime!), and dispatch cursor migrated into agents.db.
	job, err := f.Agents.GetJob("job-legacy-1")
	if err != nil || job == nil || job.Source != "slack" || job.MessageKey != "slack:default:C1:10.1" {
		t.Fatalf("unexpected migrated job: %+v err=%v", job, err)
	}
	workers, err := f.Agents.ListWorkers()
	if err != nil || len(workers) != 1 || workers[0].Device != "laptop" || workers[0].PID != 456 {
		t.Fatalf("expected only worker:laptop migrated as worker, got %+v err=%v", workers, err)
	}
	if last, _ := f.Agents.GetLastDevice("default"); last != "laptop" {
		t.Fatalf("expected dispatch cursor 'laptop', got %q", last)
	}

	// Verify SpawnAgent reports known active devices when target device has a typo (e.g. mbppf2 vs mbpppf2).
	_, mbpPub := makeKeypair(t, tmp, "mbpppf2")
	if _, err := f.Approve(ApproveOpts{Name: "mbpppf2", Pubkey: mbpPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase}); err != nil {
		t.Fatal(err)
	}
	caller, err := f.Registry.Lighthouse()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.SpawnAgent(t.Context(), caller, SpawnAgentRequest{
		Harness: "claude", Devices: []string{"mbppf2"}, RepoPath: "~/workspace",
	}); err == nil || !strings.Contains(err.Error(), "mbpppf2") {
		t.Fatalf("expected unknown device error listing active device mbpppf2, got %v", err)
	}
}
