package core

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	_ "modernc.org/sqlite" // SQLite read-only driver for legacy slacker.db migration
)

func (f *Fleet) migrateSlackerRoutingAndJobsOnce() {
	f.migrateLegacyRoutingConfig()
	f.migrateLegacySlackerDB()
}

func (f *Fleet) migrateLegacyRoutingConfig() {
	if f.AgentConfigPath == "" || f.SlackerConfigPath == "" {
		return
	}
	if _, err := os.Stat(f.AgentConfigPath); err == nil {
		return
	}
	raw, err := os.ReadFile(f.SlackerConfigPath)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	var legacy struct {
		Devices         map[string]agents.DeviceWorkspace `json:"devices"`
		DefaultDevices  []string                          `json:"default_devices"`
		DefaultStrategy string                            `json:"default_strategy"`
		DefaultPolicy   string                            `json:"default_policy"`
		UpdatedAt       string                            `json:"updated_at"`
	}
	if json.Unmarshal(raw, &legacy) != nil {
		return
	}
	if len(legacy.Devices) == 0 && len(legacy.DefaultDevices) == 0 && legacy.DefaultStrategy == "" && legacy.DefaultPolicy == "" {
		return
	}
	_ = agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
		Devices:         legacy.Devices,
		DefaultDevices:  legacy.DefaultDevices,
		DefaultStrategy: legacy.DefaultStrategy,
		DefaultPolicy:   legacy.DefaultPolicy,
		UpdatedAt:       legacy.UpdatedAt,
	})
}

func sqliteTableExists(db *sql.DB, table string) bool {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

func (f *Fleet) migrateLegacySlackerDB() {
	if f.Registry == nil || f.Agents == nil {
		return
	}
	if v, ok, err := f.Registry.Setting("agent_jobs_migrated"); err != nil || (ok && v == "1") {
		return
	}
	slackerDBPath := filepath.Join(f.Root, "slacker.db")
	if _, err := os.Stat(slackerDBPath); err != nil {
		_ = f.Registry.SetSetting("agent_jobs_migrated", "1")
		return
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(slackerDBPath),
		RawQuery: "mode=ro&_pragma=busy_timeout(2000)",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return
	}
	defer func() { _ = db.Close() }()

	if sqliteTableExists(db, "slacker_jobs") {
		migrateLegacySlackerJobs(db, f.Agents)
	}
	if sqliteTableExists(db, "slacker_runtime") {
		migrateLegacySlackerWorkers(db, f.Agents)
	}
	if sqliteTableExists(db, "slacker_dispatch_state") {
		migrateLegacyDispatchState(db, f.Agents)
	}
	_ = f.Registry.SetSetting("agent_jobs_migrated", "1")
}

func migrateLegacySlackerJobs(db *sql.DB, hub *agents.Hub) {
	rows, err := db.Query(`
		SELECT id, account, event_id, channel_id, channel_name, message_ts, thread_ts, reaction, user_id,
		       target_device, repo_path, use_tmux, policy, model, harness, session_name, prompt, permalink,
		       status, attempt_count, claimed_by, claimed_at, lease_expires_at, receipt_id, backend, error,
		       created_at, updated_at
		FROM slacker_jobs
	`)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			id, acct, evID, chID, chName, msgTS, threadTS, reaction, userID string
			targetDev, repoPath, policy, model, harness, sessName, prompt   string
			permalink, status, claimedBy, claimedAt, leaseExp, receiptID    string
			backend, errStr, createdAt, updatedAt                           string
			useTmux, attempts                                               int
		)
		if rows.Scan(
			&id, &acct, &evID, &chID, &chName, &msgTS, &threadTS, &reaction, &userID,
			&targetDev, &repoPath, &useTmux, &policy, &model, &harness, &sessName, &prompt, &permalink,
			&status, &attempts, &claimedBy, &claimedAt, &leaseExp, &receiptID, &backend, &errStr,
			&createdAt, &updatedAt,
		) != nil {
			continue
		}
		source := "slack"
		if acct == "ui" || chName == "web-ui" {
			source = "ui"
		}
		action := "spawn"
		if reaction == "kill" || reaction == "kill-all" {
			action = reaction
		}
		msgKey := ""
		if chID != "" && msgTS != "" {
			msgKey = fmt.Sprintf("slack:%s:%s:%s", cmp.Or(acct, "default"), chID, msgTS)
		}
		var meta map[string]string
		if source == "slack" {
			meta = map[string]string{
				"account":      acct,
				"channel_id":   chID,
				"channel_name": chName,
				"message_ts":   msgTS,
				"thread_ts":    threadTS,
				"reaction":     reaction,
				"user_id":      userID,
				"permalink":    permalink,
			}
		}
		_ = hub.MigrateLegacyJob(agents.Job{
			ID:             id,
			Source:         source,
			Action:         action,
			DedupeKey:      evID,
			MessageKey:     msgKey,
			RequestedBy:    userID,
			TargetDevice:   targetDev,
			RepoPath:       repoPath,
			UseTmux:        useTmux != 0,
			Policy:         policy,
			Model:          model,
			Harness:        harness,
			SessionName:    sessName,
			Prompt:         prompt,
			Meta:           meta,
			Status:         status,
			AttemptCount:   attempts,
			ClaimedBy:      claimedBy,
			ClaimedAt:      claimedAt,
			LeaseExpiresAt: leaseExp,
			ReceiptID:      receiptID,
			Backend:        backend,
			Error:          errStr,
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
		})
	}
	_ = rows.Err()
}

func migrateLegacySlackerWorkers(db *sql.DB, hub *agents.Hub) {
	rows, err := db.Query(`SELECT role, pid, connected, last_poll_at, last_error, updated_at FROM slacker_runtime WHERE role LIKE 'worker:%'`)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var role, lastPoll, lastErr, updatedAt string
		var pid, conn int
		if rows.Scan(&role, &pid, &conn, &lastPoll, &lastErr, &updatedAt) != nil {
			continue
		}
		dev := strings.TrimPrefix(role, "worker:")
		if dev == "" {
			continue
		}
		_ = hub.MigrateLegacyWorker(agents.WorkerStatus{
			Device:     dev,
			PID:        pid,
			Connected:  conn != 0,
			LastPollAt: lastPoll,
			LastError:  lastErr,
			UpdatedAt:  updatedAt,
		})
	}
	_ = rows.Err()
}

func migrateLegacyDispatchState(db *sql.DB, hub *agents.Hub) {
	rows, err := db.Query(`SELECT scope, last_device FROM slacker_dispatch_state`)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var scope, lastDev string
		if rows.Scan(&scope, &lastDev) != nil {
			continue
		}
		if scope != "" && lastDev != "" {
			_ = hub.SetLastDevice(scope, lastDev)
		}
	}
	_ = rows.Err()
}
