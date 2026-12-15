package slackerplugin

const slackerPluginSchema = `
CREATE TABLE IF NOT EXISTS slacker_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
  id                  TEXT PRIMARY KEY,
  enabled             INTEGER NOT NULL DEFAULT 1,
  authorized_user_id  TEXT NOT NULL DEFAULT '',
  authorized_user     TEXT NOT NULL DEFAULT '',
  bot_user_id         TEXT NOT NULL DEFAULT '',
  bot_user            TEXT NOT NULL DEFAULT '',
  team_id             TEXT NOT NULL DEFAULT '',
  team_name           TEXT NOT NULL DEFAULT '',
  team_url            TEXT NOT NULL DEFAULT '',
  allow_unmapped_send INTEGER NOT NULL DEFAULT 0,
  allow_self_events   INTEGER NOT NULL DEFAULT 0,
  updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_mappings (
  channel_key         TEXT PRIMARY KEY,
  account             TEXT NOT NULL,
  channel_id          TEXT NOT NULL,
  channel_name        TEXT NOT NULL DEFAULT '',
  enabled             INTEGER NOT NULL DEFAULT 1,
  devices_json        TEXT NOT NULL DEFAULT '[]',
  harness             TEXT NOT NULL DEFAULT '',
  backend             TEXT NOT NULL DEFAULT '',
  strategy            TEXT NOT NULL DEFAULT '',
  policy              TEXT NOT NULL DEFAULT 'auto',
  repo_path           TEXT NOT NULL DEFAULT '',
  use_tmux            INTEGER NOT NULL DEFAULT 0,
  allow_agent_read    INTEGER NOT NULL DEFAULT 1,
  allow_agent_send    INTEGER NOT NULL DEFAULT 1,
  allowed_devices_json TEXT NOT NULL DEFAULT '[]',
  reaction_emojis_json TEXT NOT NULL DEFAULT '[]',
  prompt_template     TEXT NOT NULL DEFAULT '',
  updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS emoji_mappings (
  emoji         TEXT PRIMARY KEY,
  harness       TEXT NOT NULL,
  backend       TEXT NOT NULL DEFAULT '',
  prompt_prefix TEXT NOT NULL DEFAULT '',
  policy        TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runtime_status (
  role          TEXT PRIMARY KEY,
  pid           INTEGER NOT NULL DEFAULT 0,
  connected     INTEGER NOT NULL DEFAULT 0,
  last_event_at TEXT NOT NULL DEFAULT '',
  last_error    TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tracked_contexts (
  context_key  TEXT PRIMARY KEY,
  account      TEXT NOT NULL,
  channel_id   TEXT NOT NULL,
  channel_type TEXT NOT NULL DEFAULT '',
  thread_ts    TEXT NOT NULL DEFAULT '',
  root_ts      TEXT NOT NULL DEFAULT '',
  topic_id     TEXT NOT NULL DEFAULT '',
  updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS event_outbox (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  event_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS slack_users (
  account      TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  username     TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  real_name    TEXT NOT NULL DEFAULT '',
  is_bot       INTEGER NOT NULL DEFAULT 0,
  updated_at   TEXT NOT NULL,
  PRIMARY KEY (account, user_id)
);
CREATE INDEX IF NOT EXISTS idx_slack_users_lookup ON slack_users(account, lower(username));

CREATE TABLE IF NOT EXISTS slack_channels (
  account      TEXT NOT NULL,
  channel_id   TEXT NOT NULL,
  name         TEXT NOT NULL DEFAULT '',
  channel_type TEXT NOT NULL DEFAULT '',
  is_private   INTEGER NOT NULL DEFAULT 0,
  dm_user_id   TEXT NOT NULL DEFAULT '',
  updated_at   TEXT NOT NULL,
  PRIMARY KEY (account, channel_id)
);
CREATE INDEX IF NOT EXISTS idx_slack_channels_name ON slack_channels(account, lower(name));
CREATE INDEX IF NOT EXISTS idx_slack_channels_dm ON slack_channels(account, dm_user_id);
`
