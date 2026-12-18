package events

import (
	"database/sql"
	"strings"
)

const schema = `
CREATE TABLE IF NOT EXISTS fleet_events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  type         TEXT NOT NULL,
  severity     TEXT NOT NULL DEFAULT 'info',
  source       TEXT NOT NULL,
  actor        TEXT NOT NULL DEFAULT '',
  subject      TEXT NOT NULL DEFAULT '',
  channel_hint TEXT NOT NULL DEFAULT '',
  dedupe_key   TEXT NOT NULL UNIQUE,
  title        TEXT NOT NULL DEFAULT '',
  summary      TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_fleet_events_type ON fleet_events(type, id DESC);
CREATE INDEX IF NOT EXISTS idx_fleet_events_created ON fleet_events(created_at);

CREATE TABLE IF NOT EXISTS webhook_cursors (
  plugin_name   TEXT PRIMARY KEY,
  last_event_id INTEGER NOT NULL DEFAULT 0,
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_stream_configs (
  plugin_name TEXT PRIMARY KEY,
  config_json TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_stream_items (
  plugin_name TEXT NOT NULL,
  item_id     TEXT NOT NULL,
  item_json   TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  PRIMARY KEY (plugin_name, item_id)
);

CREATE TABLE IF NOT EXISTS plugin_stream_cursors (
  plugin_name TEXT NOT NULL,
  source_name TEXT NOT NULL,
  cursor      TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL,
  PRIMARY KEY (plugin_name, source_name)
);

CREATE TABLE IF NOT EXISTS event_consumer_cursors (
  consumer_name TEXT PRIMARY KEY,
  last_event_id INTEGER NOT NULL DEFAULT 0,
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS dead_events (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  stage            TEXT NOT NULL,
  consumer         TEXT NOT NULL,
  raw_event_id     INTEGER NOT NULL DEFAULT 0,
  digest_id        TEXT NOT NULL DEFAULT '',
  inbox_id         INTEGER NOT NULL DEFAULT 0,
  source           TEXT NOT NULL DEFAULT '',
  event_type       TEXT NOT NULL DEFAULT '',
  raw_payload_json TEXT NOT NULL DEFAULT '{}',
  headers_json     TEXT NOT NULL DEFAULT '{}',
  error_code       TEXT NOT NULL,
  error_message    TEXT NOT NULL DEFAULT '',
  attempts         INTEGER NOT NULL DEFAULT 1,
  status           TEXT NOT NULL DEFAULT 'dead',
  note             TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  replayed_at      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_dead_events_status ON dead_events(status, id DESC);
CREATE INDEX IF NOT EXISTS idx_dead_events_consumer ON dead_events(consumer, status);
CREATE INDEX IF NOT EXISTS idx_dead_events_raw ON dead_events(raw_event_id);
`

func existingEventColumns(db *sql.DB) (map[string]bool, error) {
	existing := make(map[string]bool)
	rows, err := db.Query(`PRAGMA table_info(fleet_events)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if sErr := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); sErr == nil {
			existing[strings.ToLower(name)] = true
		}
	}
	return existing, rows.Err()
}

func migrateEventsSchema(db *sql.DB) error {
	existing, err := existingEventColumns(db)
	if err != nil {
		return err
	}
	for _, spec := range []struct{ col, def string }{
		{"schema_version", "TEXT NOT NULL DEFAULT 'fleet.event.v1'"},
		{"kind", "TEXT NOT NULL DEFAULT 'custom'"},
		{"occurred_at", "TEXT NOT NULL DEFAULT ''"},
		{"url", "TEXT NOT NULL DEFAULT ''"},
		{"links_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"tags_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"visibility", "TEXT NOT NULL DEFAULT ''"},
		{"entity_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"trust_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"items_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"triage_hints_json", "TEXT NOT NULL DEFAULT '{}'"},
	} {
		if existing[spec.col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE fleet_events ADD COLUMN ` + spec.col + ` ` + spec.def); err != nil {
			return err
		}
	}
	return nil
}
