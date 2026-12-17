package assistant

import (
	"database/sql"
	"fmt"
	"strings"
)

func hasTableColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, col) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func ensureColumn(db *sql.DB, table, col, def string) error {
	exists, err := hasTableColumn(db, table, col)
	if err != nil || exists {
		return err
	}
	_, err = db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, col, def))
	return err
}

func migrateTopicsSchema(db *sql.DB) error {
	if err := ensureTopicsExtraColumns(db); err != nil {
		return err
	}
	if err := migrateFrontierAndAuthTables(db); err != nil {
		return err
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS assistant_topic_aliases (
			channel_id    TEXT NOT NULL,
			context_epoch INTEGER NOT NULL,
			alias_slug    TEXT NOT NULL,
			topic_id      TEXT NOT NULL,
			created_at    TEXT NOT NULL,
			PRIMARY KEY (channel_id, context_epoch, alias_slug)
		)`,
		`CREATE TABLE IF NOT EXISTS assistant_external_message_refs (
			source              TEXT NOT NULL,
			external_id         TEXT NOT NULL,
			external_channel_id TEXT NOT NULL DEFAULT '',
			message_id          INTEGER NOT NULL,
			channel_id          TEXT NOT NULL,
			topic_id            TEXT NOT NULL DEFAULT '',
			has_components      INTEGER NOT NULL DEFAULT 0,
			created_at          TEXT NOT NULL,
			PRIMARY KEY (source, external_id)
		)`,
		`CREATE TABLE IF NOT EXISTS assistant_topic_bindings (
			topic_id     TEXT NOT NULL,
			provider     TEXT NOT NULL,
			account      TEXT NOT NULL,
			channel_id   TEXT NOT NULL,
			channel_type TEXT NOT NULL DEFAULT '',
			thread_ts    TEXT NOT NULL DEFAULT '',
			root_ts      TEXT NOT NULL DEFAULT '',
			last_ts      TEXT NOT NULL DEFAULT '',
			subject      TEXT NOT NULL DEFAULT '',
			read_tool    TEXT NOT NULL DEFAULT '',
			created_at   TEXT NOT NULL,
			updated_at   TEXT NOT NULL,
			PRIMARY KEY (topic_id, provider, account, channel_id, thread_ts)
		)`,
		`CREATE TABLE IF NOT EXISTS assistant_widget_actions (
			message_id     INTEGER NOT NULL,
			widget_index   INTEGER NOT NULL,
			channel_id     TEXT NOT NULL,
			topic_id       TEXT NOT NULL DEFAULT '',
			status         TEXT NOT NULL DEFAULT 'open',
			selected_label TEXT NOT NULL DEFAULT '',
			reason         TEXT NOT NULL DEFAULT '',
			resolved_by    TEXT NOT NULL DEFAULT '',
			expires_at     TEXT NOT NULL DEFAULT '',
			created_at     TEXT NOT NULL,
			resolved_at    TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (message_id, widget_index)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_messages_topic ON assistant_messages(channel_id, context_epoch, topic_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_inbox_topic ON assistant_inbox(channel_id, topic_id, status, id ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_approvals_topic ON assistant_approvals(channel_id, topic_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_topic_aliases_topic ON assistant_topic_aliases(topic_id)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_topic_bindings_lookup ON assistant_topic_bindings(provider, account, channel_id, thread_ts)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_timers_topic ON assistant_timers(topic_id, enabled)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_digest_read_updated ON assistant_digest_items(read_at, updated_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_digest_inbox ON assistant_digest_items(escalated_inbox_id)`,
		`CREATE INDEX IF NOT EXISTS idx_ext_msg_refs_msg ON assistant_external_message_refs(source, message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_widget_actions_open_exp ON assistant_widget_actions(status, expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_widget_actions_topic ON assistant_widget_actions(topic_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_widget_actions_channel ON assistant_widget_actions(channel_id, topic_id, status)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	if err := migrateWidgetActionColumns(db); err != nil {
		return err
	}
	return runOnceMetaMigration(db, metaKeyTopicsLegacyDigestMigrated, func() error {
		if _, err := db.Exec(`UPDATE assistant_digest_items SET read_at = updated_at, read_source = status WHERE read_at = '' AND status IN ('dismissed', 'escalated', 'handled', 'noise')`); err != nil {
			return err
		}
		_, err := db.Exec(`UPDATE assistant_digest_items SET status = 'read' WHERE status = 'dismissed'`)
		return err
	})
}

func ensureTopicsExtraColumns(db *sql.DB) error {
	for _, spec := range []struct {
		table, col, def string
	}{
		{"assistant_messages", "topic_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_messages", "reply_to_id", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_inbox", "topic_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "topic_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "domain", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "untrusted_turn", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_approvals", "untrusted_events_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_approvals", "hitl_reason", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "hitl_rule", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "hitl_effect_class", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "hitl_scorecard_json", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "trigger_source", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "trigger_actor", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "trigger_digest_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_approvals", "trigger_event_ids_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_topics", "title_msg_count", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_topics", "title_locked", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_topics", "needs_user", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_topics", "approval_policy", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_topics", "deferred_until", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_topics", "model", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_topics", "active_mcp_servers", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_topics", "active_sessions", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_topics", "group_key", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_inbox", "attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_timers", "topic_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_timers", "max_runs", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_timers", "run_count", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_timers", "expires_at", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digest_items", "read_at", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digest_items", "read_source", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digest_items", "escalated_inbox_id", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_digest_items", "disposition_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, spec.table, spec.col, spec.def); err != nil {
			return err
		}
	}
	return nil
}

func migrateWidgetActionColumns(db *sql.DB) error {
	for _, spec := range []struct {
		table, col, def string
	}{
		{"assistant_external_message_refs", "external_channel_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_external_message_refs", "has_components", "INTEGER NOT NULL DEFAULT 0"},
		{"assistant_topic_bindings", "read_tool", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_topic_bindings", "channel_name", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, spec.table, spec.col, spec.def); err != nil {
			return err
		}
	}
	return nil
}

func migrateFrontierAndAuthTables(db *sql.DB) error {
	hasGrantTopic, err := hasTableColumn(db, "assistant_frontier_grants", "topic_id")
	if err != nil {
		return err
	}
	if !hasGrantTopic {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, stmt := range []string{
			`CREATE TABLE assistant_frontier_grants_new (
				channel_id    TEXT NOT NULL,
				topic_id      TEXT NOT NULL DEFAULT '',
				context_epoch INTEGER NOT NULL,
				topic_summary TEXT NOT NULL DEFAULT '',
				turns_used    INTEGER NOT NULL DEFAULT 0,
				max_turns     INTEGER NOT NULL DEFAULT 5,
				cost_usd      REAL NOT NULL DEFAULT 0,
				max_cost_usd  REAL NOT NULL DEFAULT 0.25,
				expires_at    TEXT NOT NULL,
				created_at    TEXT NOT NULL,
				updated_at    TEXT NOT NULL,
				PRIMARY KEY (channel_id, topic_id)
			)`,
			`INSERT INTO assistant_frontier_grants_new(
				channel_id, topic_id, context_epoch, topic_summary, turns_used, max_turns,
				cost_usd, max_cost_usd, expires_at, created_at, updated_at
			)
			SELECT channel_id, '', context_epoch, topic_summary, turns_used, max_turns,
			       cost_usd, max_cost_usd, expires_at, created_at, updated_at
			FROM assistant_frontier_grants`,
			`DROP TABLE assistant_frontier_grants`,
			`ALTER TABLE assistant_frontier_grants_new RENAME TO assistant_frontier_grants`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	if _, err := db.Exec(`DROP TABLE IF EXISTS assistant_host_exec_grants`); err != nil {
		return err
	}

	hasAuthDomain, err := hasTableColumn(db, "assistant_auth_grants", "domain")
	if err != nil || hasAuthDomain {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS assistant_auth_grants`,
		`CREATE TABLE assistant_auth_grants (
			channel_id    TEXT NOT NULL,
			topic_id      TEXT NOT NULL DEFAULT '',
			domain        TEXT NOT NULL DEFAULT '',
			context_epoch INTEGER NOT NULL,
			mode          TEXT NOT NULL,
			scope         TEXT NOT NULL DEFAULT 'domain',
			purpose       TEXT NOT NULL DEFAULT '',
			approval_id   TEXT NOT NULL DEFAULT '',
			granted_by    TEXT NOT NULL DEFAULT '',
			expires_at    TEXT NOT NULL DEFAULT '',
			created_at    TEXT NOT NULL,
			updated_at    TEXT NOT NULL,
			PRIMARY KEY (channel_id, topic_id, domain)
		)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
