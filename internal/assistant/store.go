package assistant

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const assistantSchema = `
CREATE TABLE IF NOT EXISTS assistant_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_channels (
  id            TEXT PRIMARY KEY,
  title         TEXT NOT NULL,
  description   TEXT NOT NULL DEFAULT '',
  model         TEXT NOT NULL DEFAULT '',
  context_epoch INTEGER NOT NULL DEFAULT 1,
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_messages (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id        TEXT NOT NULL,
  context_epoch     INTEGER NOT NULL DEFAULT 1,
  role              TEXT NOT NULL,
  content           TEXT NOT NULL DEFAULT '',
  model             TEXT NOT NULL DEFAULT '',
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  cached_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd          REAL NOT NULL DEFAULT 0,
  tool_calls_json   TEXT NOT NULL DEFAULT '',
  tool_call_id      TEXT NOT NULL DEFAULT '',
  widgets_json      TEXT NOT NULL DEFAULT '',
  source            TEXT NOT NULL DEFAULT '',
  external_id       TEXT NOT NULL DEFAULT '',
  observed          INTEGER NOT NULL DEFAULT 0,
  created_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_channel
  ON assistant_messages(channel_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_unobserved
  ON assistant_messages(channel_id, context_epoch, observed, id DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_created
  ON assistant_messages(created_at);

CREATE TABLE IF NOT EXISTS assistant_inbox (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id     TEXT NOT NULL,
  source         TEXT NOT NULL,
  dedupe_key     TEXT NOT NULL UNIQUE,
  payload_json   TEXT NOT NULL DEFAULT '{}',
  model_override TEXT NOT NULL DEFAULT '',
  status         TEXT NOT NULL DEFAULT 'queued',
  error          TEXT NOT NULL DEFAULT '',
  attempts       INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_inbox_status
  ON assistant_inbox(status, id ASC);

CREATE TABLE IF NOT EXISTS assistant_timers (
  id               TEXT PRIMARY KEY,
  channel_id       TEXT NOT NULL,
  topic_id         TEXT NOT NULL DEFAULT '',
  name             TEXT NOT NULL,
  prompt           TEXT NOT NULL,
  model            TEXT NOT NULL DEFAULT '',
  schedule_kind    TEXT NOT NULL,
  fire_at          TEXT NOT NULL DEFAULT '',
  interval_seconds INTEGER NOT NULL DEFAULT 0,
  cron_expr        TEXT NOT NULL DEFAULT '',
  max_runs         INTEGER NOT NULL DEFAULT 0,
  run_count        INTEGER NOT NULL DEFAULT 0,
  expires_at       TEXT NOT NULL DEFAULT '',
  enabled          INTEGER NOT NULL DEFAULT 1,
  last_run_at      TEXT NOT NULL DEFAULT '',
  next_run_at      TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_timers_due
  ON assistant_timers(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS assistant_approvals (
  id                     TEXT PRIMARY KEY,
  channel_id             TEXT NOT NULL,
  message_id             INTEGER NOT NULL DEFAULT 0,
  tool_name              TEXT NOT NULL,
  server_name            TEXT NOT NULL DEFAULT '',
  args_json              TEXT NOT NULL DEFAULT '{}',
  summary                TEXT NOT NULL DEFAULT '',
  risk_level             TEXT NOT NULL DEFAULT 'write',
  status                 TEXT NOT NULL DEFAULT 'pending',
  decision_note          TEXT NOT NULL DEFAULT '',
  result_json            TEXT NOT NULL DEFAULT '',
  run_id                 TEXT NOT NULL DEFAULT '',
  run_round              INTEGER NOT NULL DEFAULT 0,
  call_id                TEXT NOT NULL DEFAULT '',
  hitl_reason            TEXT NOT NULL DEFAULT '',
  hitl_rule              TEXT NOT NULL DEFAULT '',
  hitl_effect_class      TEXT NOT NULL DEFAULT '',
  hitl_scorecard_json    TEXT NOT NULL DEFAULT '',
  trigger_source         TEXT NOT NULL DEFAULT '',
  trigger_actor          TEXT NOT NULL DEFAULT '',
  trigger_digest_id      TEXT NOT NULL DEFAULT '',
  trigger_event_ids_json TEXT NOT NULL DEFAULT '[]',
  created_at             TEXT NOT NULL,
  decided_at             TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_assistant_approvals_status
  ON assistant_approvals(status, created_at DESC);

CREATE TABLE IF NOT EXISTS assistant_outbox (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id     TEXT NOT NULL,
  priority       TEXT NOT NULL DEFAULT 'normal',
  title          TEXT NOT NULL DEFAULT '',
  body           TEXT NOT NULL,
  actionable     INTEGER NOT NULL DEFAULT 0,
  time_sensitive INTEGER NOT NULL DEFAULT 0,
  expires_at     TEXT NOT NULL DEFAULT '',
  notify_action  TEXT NOT NULL DEFAULT '',
  notify_actor   TEXT NOT NULL DEFAULT '',
  notify_reason  TEXT NOT NULL DEFAULT '',
  delivered      INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL,
  delivered_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assistant_frontier_grants (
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
);

CREATE TABLE IF NOT EXISTS assistant_auth_grants (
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
);

CREATE TABLE IF NOT EXISTS assistant_topics (
  id                    TEXT PRIMARY KEY,
  channel_id            TEXT NOT NULL,
  context_epoch         INTEGER NOT NULL DEFAULT 1,
  slug                  TEXT NOT NULL,
  title                 TEXT NOT NULL,
  status                TEXT NOT NULL DEFAULT 'ongoing',
  summary               TEXT NOT NULL DEFAULT '',
  model                 TEXT NOT NULL DEFAULT '',
  pinned                INTEGER NOT NULL DEFAULT 0,
  title_refined         INTEGER NOT NULL DEFAULT 0,
  needs_user            INTEGER NOT NULL DEFAULT 0,
  archive_check_count   INTEGER NOT NULL DEFAULT 0,
  next_archive_check_at TEXT NOT NULL DEFAULT '',
  active_mcp_servers    TEXT NOT NULL DEFAULT '[]',
  created_at            TEXT NOT NULL,
  updated_at            TEXT NOT NULL,
  closed_at             TEXT NOT NULL DEFAULT '',
  UNIQUE(channel_id, context_epoch, slug)
);
CREATE INDEX IF NOT EXISTS idx_assistant_topics_lookup
  ON assistant_topics(channel_id, context_epoch, status, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_files (
  id           TEXT PRIMARY KEY,
  channel_id   TEXT NOT NULL,
  message_id   INTEGER NOT NULL DEFAULT 0,
  direction    TEXT NOT NULL,
  name         TEXT NOT NULL,
  mime_type    TEXT NOT NULL DEFAULT 'application/octet-stream',
  size_bytes   INTEGER NOT NULL DEFAULT 0,
  storage_path TEXT NOT NULL,
  created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_files_channel
  ON assistant_files(channel_id, created_at DESC);

CREATE TABLE IF NOT EXISTS assistant_sandbox_files (
  channel_id TEXT NOT NULL,
  rel_path   TEXT NOT NULL,
  topic_id   TEXT NOT NULL DEFAULT '',
  source     TEXT NOT NULL DEFAULT '',
  file_id    TEXT NOT NULL DEFAULT '',
  label      TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (channel_id, rel_path)
);
CREATE INDEX IF NOT EXISTS idx_assistant_sandbox_files_topic
  ON assistant_sandbox_files(channel_id, topic_id);
CREATE INDEX IF NOT EXISTS idx_assistant_sandbox_files_file
  ON assistant_sandbox_files(channel_id, file_id);

CREATE TABLE IF NOT EXISTS assistant_discord_state (
  channel_id         TEXT PRIMARY KEY,
  discord_channel_id TEXT NOT NULL,
  last_message_id    TEXT NOT NULL DEFAULT '',
  updated_at         TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_mcp_oauth_tokens (
  server_name   TEXT PRIMARY KEY,
  access_token  TEXT NOT NULL DEFAULT '',
  refresh_token TEXT NOT NULL DEFAULT '',
  token_type    TEXT NOT NULL DEFAULT 'Bearer',
  scope         TEXT NOT NULL DEFAULT '',
  expires_at    TEXT NOT NULL DEFAULT '',
  token_url     TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_vault_chunks (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  vault_name      TEXT NOT NULL,
  rel_path        TEXT NOT NULL,
  mtime_ns        INTEGER NOT NULL,
  size_bytes      INTEGER NOT NULL,
  heading         TEXT NOT NULL DEFAULT '',
  chunk_idx       INTEGER NOT NULL,
  text            TEXT NOT NULL,
  embedding       BLOB,
  embedding_model TEXT NOT NULL DEFAULT '',
  updated_at      TEXT NOT NULL,
  UNIQUE(vault_name, rel_path, chunk_idx)
);
CREATE INDEX IF NOT EXISTS idx_vault_chunks_lookup
  ON assistant_vault_chunks(vault_name, rel_path);

CREATE VIRTUAL TABLE IF NOT EXISTS assistant_vault_chunks_fts USING fts5(
  vault_name,
  rel_path,
  heading,
  text,
  content='assistant_vault_chunks',
  content_rowid='id',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS vault_chunks_ai AFTER INSERT ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END;

CREATE TRIGGER IF NOT EXISTS vault_chunks_ad AFTER DELETE ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
END;

CREATE TRIGGER IF NOT EXISTS vault_chunks_au AFTER UPDATE OF vault_name, rel_path, heading, text ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END;

CREATE TABLE IF NOT EXISTS assistant_digest_items (
  id                 TEXT PRIMARY KEY,
  category           TEXT NOT NULL DEFAULT 'other',
  suggested_channel  TEXT NOT NULL DEFAULT 'general',
  subject            TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL,
  summary            TEXT NOT NULL DEFAULT '',
  bullets_json       TEXT NOT NULL DEFAULT '[]',
  event_ids_json     TEXT NOT NULL DEFAULT '[]',
  event_count        INTEGER NOT NULL DEFAULT 1,
  session_id         TEXT NOT NULL DEFAULT '',
  repo               TEXT NOT NULL DEFAULT '',
  severity               TEXT NOT NULL DEFAULT 'info',
  status                 TEXT NOT NULL DEFAULT 'open',
  revision               INTEGER NOT NULL DEFAULT 1,
  reviewed_revision      INTEGER NOT NULL DEFAULT 0,
  hold_count             INTEGER NOT NULL DEFAULT 0,
  read_at                TEXT NOT NULL DEFAULT '',
  read_source        TEXT NOT NULL DEFAULT '',
  escalated_channel  TEXT NOT NULL DEFAULT '',
  escalated_topic_id TEXT NOT NULL DEFAULT '',
  escalated_inbox_id INTEGER NOT NULL DEFAULT 0,
  disposition_reason   TEXT NOT NULL DEFAULT '',
  trusted              INTEGER NOT NULL DEFAULT 1,
  reviewed_event_count INTEGER NOT NULL DEFAULT 0,
  last_reviewed_at     TEXT NOT NULL DEFAULT '',
  hold_until           TEXT NOT NULL DEFAULT '',
  defer_wait_for       TEXT NOT NULL DEFAULT '',
  defer_on_timeout     TEXT NOT NULL DEFAULT '',
  triage_note          TEXT NOT NULL DEFAULT '',
  briefing_message_id  INTEGER NOT NULL DEFAULT 0,
  briefing_group_key   TEXT NOT NULL DEFAULT '',
  briefing_group_label TEXT NOT NULL DEFAULT '',
  briefing_urgency         TEXT NOT NULL DEFAULT '',
  briefing_expires_at      TEXT NOT NULL DEFAULT '',
  briefing_expiry_condition TEXT NOT NULL DEFAULT '',
  briefing_line            TEXT NOT NULL DEFAULT '',
  briefing_suggested_action TEXT NOT NULL DEFAULT '',
  briefing_next_check_at   TEXT NOT NULL DEFAULT '',
  briefing_check_count     INTEGER NOT NULL DEFAULT 0,
  briefing_state           TEXT NOT NULL DEFAULT '',
  priority_score           INTEGER NOT NULL DEFAULT 0,
  priority_reason          TEXT NOT NULL DEFAULT '',
  live_status              TEXT NOT NULL DEFAULT '',
  watch_condition          TEXT NOT NULL DEFAULT '',
  watch_max_checks         INTEGER NOT NULL DEFAULT 6,
  bindings_json            TEXT NOT NULL DEFAULT '[]',
  untrusted_events_json TEXT NOT NULL DEFAULT '[]',
  brief_json           TEXT NOT NULL DEFAULT '',
  brief_revision       INTEGER NOT NULL DEFAULT 0,
  triage_tier          TEXT NOT NULL DEFAULT 'fast',
  first_unreviewed_at  TEXT NOT NULL DEFAULT '',
  settle_until         TEXT NOT NULL DEFAULT '',
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_digest_status
  ON assistant_digest_items(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_digest_subject
  ON assistant_digest_items(status, category, subject);

CREATE TABLE IF NOT EXISTS assistant_stream_feedback (
  pattern_key         TEXT PRIMARY KEY,
  category            TEXT NOT NULL DEFAULT '',
  event_type          TEXT NOT NULL DEFAULT '',
  escalated_count     INTEGER NOT NULL DEFAULT 0,
  dismissed_count     INTEGER NOT NULL DEFAULT 0,
  muted_count         INTEGER NOT NULL DEFAULT 0,
  preferred_channel   TEXT NOT NULL DEFAULT '',
  sample_prompts_json TEXT NOT NULL DEFAULT '[]',
  last_action_at      TEXT NOT NULL,
  distilled_at        TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assistant_custom_tools (
  name             TEXT PRIMARY KEY,
  content_sha256   TEXT NOT NULL,
  lang             TEXT NOT NULL DEFAULT 'python',
  internet         INTEGER NOT NULL DEFAULT 0,
  require_approval INTEGER NOT NULL DEFAULT 0,
  allow_background INTEGER NOT NULL DEFAULT 0,
  approved_by      TEXT NOT NULL DEFAULT 'chat',
  approved_at      TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_read_receipts (
  kind       TEXT NOT NULL,
  item_id    TEXT NOT NULL,
  channel_id TEXT NOT NULL DEFAULT '',
  message_id INTEGER NOT NULL DEFAULT 0,
  source     TEXT NOT NULL DEFAULT 'web',
  read_at    TEXT NOT NULL,
  PRIMARY KEY (kind, item_id)
);
CREATE INDEX IF NOT EXISTS idx_assistant_read_receipts_channel
  ON assistant_read_receipts(channel_id, read_at DESC);
`

// Channel represents one persistent assistant conversation stream.
type Channel struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Model          string `json:"model"`
	ContextEpoch   int    `json:"context_epoch"`
	AttentionCount int    `json:"attention_count,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// WidgetPayload represents either a typed native UI card or a sandboxed generative HTML widget.
type WidgetPayload = uidsl.WidgetPayload

// WidgetActionState tracks reactive completion or expiry for an interactive widget.
type WidgetActionState = uidsl.WidgetActionState

// Message represents one stored user, assistant, or tool message.
type Message struct {
	ID               int64           `json:"id"`
	ChannelID        string          `json:"channel_id"`
	ContextEpoch     int             `json:"context_epoch"`
	TopicID          string          `json:"topic_id,omitempty"`
	ReplyToID        int64           `json:"reply_to_id,omitempty"`
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	SpokenText       string          `json:"spoken_text,omitempty"`
	Model            string          `json:"model,omitempty"`
	PromptTokens     int             `json:"prompt_tokens,omitempty"`
	CachedTokens     int             `json:"cached_tokens,omitempty"`
	CompletionTokens int             `json:"completion_tokens,omitempty"`
	CostUSD          float64         `json:"cost_usd,omitempty"`
	ToolCallsJSON    string          `json:"tool_calls_json,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Widgets          []WidgetPayload `json:"widgets,omitempty"`
	Source           string          `json:"source,omitempty"`
	ExternalID       string          `json:"external_id,omitempty"`
	Observed         bool            `json:"observed"`
	CreatedAt        string          `json:"created_at"`
}

// InboxEvent is a queued wakeup stimulus for the assistant workers.
type InboxEvent struct {
	ID            int64  `json:"id"`
	ChannelID     string `json:"channel_id"`
	TopicID       string `json:"topic_id,omitempty"`
	Source        string `json:"source"`
	DedupeKey     string `json:"dedupe_key"`
	PayloadJSON   string `json:"payload_json"`
	ModelOverride string `json:"model_override,omitempty"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
	Attempts      int    `json:"attempts,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// Timer represents a one-shot or recurring scheduled wakeup.
type Timer struct {
	ID              string `json:"id"`
	ChannelID       string `json:"channel_id"`
	TopicID         string `json:"topic_id,omitempty"`
	Name            string `json:"name"`
	Prompt          string `json:"prompt"`
	Model           string `json:"model,omitempty"`
	ScheduleKind    string `json:"schedule_kind"`
	FireAt          string `json:"fire_at,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	CronExpr        string `json:"cron_expr,omitempty"`
	MaxRuns         int    `json:"max_runs,omitempty"`
	RunCount        int    `json:"run_count,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	Enabled         bool   `json:"enabled"`
	LastRunAt       string `json:"last_run_at,omitempty"`
	NextRunAt       string `json:"next_run_at,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// Approval represents a deferred Human-in-the-Loop tool call authorization.
type Approval struct {
	ID               string              `json:"id"`
	ChannelID        string              `json:"channel_id"`
	TopicID          string              `json:"topic_id,omitempty"`
	MessageID        int64               `json:"message_id"`
	RunID            string              `json:"run_id,omitempty"`
	RunRound         int                 `json:"run_round,omitempty"`
	CallID           string              `json:"call_id,omitempty"`
	ToolName         string              `json:"tool_name"`
	ServerName       string              `json:"server_name,omitempty"`
	ArgsJSON         string              `json:"args_json"`
	Summary          string              `json:"summary"`
	RiskLevel        string              `json:"risk_level"`
	Domain           string              `json:"domain,omitempty"`
	UntrustedTurn    bool                `json:"untrusted_turn,omitempty"`
	UntrustedEvents  []UntrustedEventRef `json:"untrusted_events,omitempty"`
	HITLReason       string              `json:"hitl_reason,omitempty"`
	HITLRule         string              `json:"hitl_rule,omitempty"`
	HITLEffectClass  string              `json:"hitl_effect_class,omitempty"`
	Scorecard        *HITLScorecard      `json:"hitl_scorecard,omitempty"`
	TriggerSource    string              `json:"trigger_source,omitempty"`
	TriggerActor     string              `json:"trigger_actor,omitempty"`
	TriggerDigestID  string              `json:"trigger_digest_id,omitempty"`
	TriggerEventIDs  []int64             `json:"trigger_event_ids,omitempty"`
	AllowGrantScopes bool                `json:"allow_grant_scopes"`
	WebOnlyApproval  bool                `json:"web_only_approval,omitempty"`
	Status           string              `json:"status"`
	DecisionNote     string              `json:"decision_note,omitempty"`
	ResultJSON       string              `json:"result_json,omitempty"`
	CreatedAt        string              `json:"created_at"`
	DecidedAt        string              `json:"decided_at,omitempty"`
}

// OutboxItem records a proactive assistant notification.
type OutboxItem struct {
	ID            int64  `json:"id"`
	ChannelID     string `json:"channel_id"`
	Priority      string `json:"priority"`
	Title         string `json:"title,omitempty"`
	Body          string `json:"body"`
	Actionable    bool   `json:"actionable,omitempty"`
	TimeSensitive bool   `json:"time_sensitive,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	NotifyAction  string `json:"notify_action,omitempty"`
	NotifyActor   string `json:"notify_actor,omitempty"`
	NotifyReason  string `json:"notify_reason,omitempty"`
	Delivered     bool   `json:"delivered"`
	CreatedAt     string `json:"created_at"`
	DeliveredAt   string `json:"delivered_at,omitempty"`
}

// OutboxInput configures an outbound proactive notification stored in assistant_outbox.
type OutboxInput struct {
	ChannelID     string
	Priority      string
	Title         string
	Body          string
	Actionable    bool
	TimeSensitive bool
	ExpiresAt     string
	NotifyAction  string
	NotifyActor   string
	NotifyReason  string
	Delivered     bool
}

// FrontierGrant represents a context-scoped auto-approval grant for frontier model turns on a channel topic.
type FrontierGrant struct {
	ChannelID    string  `json:"channel_id"`
	TopicID      string  `json:"topic_id,omitempty"`
	ContextEpoch int     `json:"context_epoch"`
	TopicSummary string  `json:"topic_summary"`
	TurnsUsed    int     `json:"turns_used"`
	MaxTurns     int     `json:"max_turns"`
	CostUSD      float64 `json:"cost_usd"`
	MaxCostUSD   float64 `json:"max_cost_usd"`
	ExpiresAt    string  `json:"expires_at"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

const HostExecScopeOnce = "once"

const (
	AuthGrantScopeDomain = "domain"
	AuthGrantModeTTL15m  = "ttl_15m"
	AuthGrantModeTTL30m  = "ttl_30m"
	AuthGrantModeTTL2h   = "ttl_2h"
	AuthGrantModeTopic   = "topic"
	AuthGrantModeSession = "session"
)

// AuthGrant represents a domain-scoped authorization grant for non-host HITL domains.
type AuthGrant struct {
	ChannelID    string `json:"channel_id"`
	TopicID      string `json:"topic_id,omitempty"`
	Domain       string `json:"domain"`
	ContextEpoch int    `json:"context_epoch"`
	Mode         string `json:"mode"`
	Scope        string `json:"scope"`
	Purpose      string `json:"purpose,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	GrantedBy    string `json:"granted_by,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// SummaryCounts reports live assistant queue/approval counts for overview UI.
type SummaryCounts struct {
	Channels         int            `json:"channels"`
	PendingApprovals int            `json:"pending_approvals"`
	NeedsUserTopics  int            `json:"needs_user_topics"`
	UnreadDigest     int            `json:"unread_digest"`
	ChannelAttention map[string]int `json:"channel_attention,omitempty"`
	EnabledTimers    int            `json:"enabled_timers"`
	QueuedInbox      int            `json:"queued_inbox"`
	OutboxPending    int            `json:"outbox_pending"`
}

// AssistantFile represents an uploaded or sandbox-generated file attached to a channel.
type AssistantFile struct {
	ID          string `json:"id"`
	ChannelID   string `json:"channel_id"`
	MessageID   int64  `json:"message_id,omitempty"`
	Direction   string `json:"direction"`
	Name        string `json:"name"`
	MimeType    string `json:"mime_type"`
	SizeBytes   int64  `json:"size_bytes"`
	StoragePath string `json:"-"`
	URL         string `json:"url,omitempty"`
	IsImage     bool   `json:"is_image,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// MCPOAuthToken stores cached OAuth access/refresh tokens for an HTTP MCP server.
type MCPOAuthToken struct {
	ServerName   string `json:"server_name"`
	AccessToken  string `json:"-"`
	RefreshToken string `json:"-"`
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	TokenURL     string `json:"token_url,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// Store wraps SQLite persistence in ~/.fleet/assistant.db.
type Store struct {
	Path            string
	mu              sync.Mutex
	db              *sql.DB
	telemetrySinkMu sync.RWMutex
	telemetrySink   func(telemetry.InferenceCall)
}

func randomHexID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// OpenStore initializes assistant.db at path, applies v2 clean reset when upgrading from v1, and seeds default channels.
func OpenStore(path string) (*Store, error) {
	db, err := registry.OpenSQLite(path, `CREATE TABLE IF NOT EXISTS assistant_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`, "", nil)
	if err != nil {
		return nil, err
	}
	if err := ensureV2Schema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_assistant_messages_external ON assistant_messages(source, external_id) WHERE external_id != ''`); err != nil {
		_ = db.Close()
		return nil, err
	}
	_, _ = db.Exec(`DROP TABLE IF EXISTS assistant_inference_calls`)
	s := &Store{Path: path, db: db}
	if err := s.seedDefaultChannels(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func migrateOutboxSchema(db *sql.DB) error {
	for _, spec := range []struct {
		col, def string
	}{
		{"actionable", "INTEGER NOT NULL DEFAULT 0"},
		{"time_sensitive", "INTEGER NOT NULL DEFAULT 0"},
		{"expires_at", "TEXT NOT NULL DEFAULT ''"},
		{"notify_action", "TEXT NOT NULL DEFAULT ''"},
		{"notify_actor", "TEXT NOT NULL DEFAULT ''"},
		{"notify_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, "assistant_outbox", spec.col, spec.def); err != nil {
			return err
		}
	}
	return nil
}

func migrateVaultChunksTrigger(db *sql.DB) error {
	var triggerSQL string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'vault_chunks_au'`).Scan(&triggerSQL)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && strings.Contains(strings.ToUpper(triggerSQL), "UPDATE OF ") {
		return nil
	}
	if _, err := db.Exec(`DROP TRIGGER IF EXISTS vault_chunks_au`); err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TRIGGER IF NOT EXISTS vault_chunks_au AFTER UPDATE OF vault_name, rel_path, heading, text ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END`)
	return err
}

func isMissingMetaForReset(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func runV2SchemaMigrations(db *sql.DB) error {
	for _, fn := range []func(*sql.DB) error{
		migrateTopicsSchema,
		migrateDigestSchema,
		migrateBriefingLinksAndCleanup,
		migrateOutboxSchema,
		migrateRunsSchema,
		migrateEventDecisionsSchema,
		migrateVaultChunksTrigger,
	} {
		if err := fn(db); err != nil {
			return err
		}
	}
	return nil
}

func ensureV2Schema(db *sql.DB) error {
	var ver string
	err := db.QueryRow(`SELECT value FROM assistant_meta WHERE key = 'schema_version'`).Scan(&ver)
	if err == nil && ver == "2" {
		if _, err = db.Exec(assistantSchema); err != nil {
			return err
		}
		return runV2SchemaMigrations(db)
	}
	if err != nil && !isMissingMetaForReset(err) {
		return err
	}
	// Clean v2 reset: drop v1 conversation/delegation/inbox/outbox tables while preserving OAuth tokens & vault index.
	drops := []string{
		"DROP TABLE IF EXISTS assistant_delegations",
		"DROP TABLE IF EXISTS assistant_inbox",
		"DROP TABLE IF EXISTS assistant_outbox",
		"DROP TABLE IF EXISTS assistant_messages",
		"DROP TABLE IF EXISTS assistant_channels",
		"DROP TABLE IF EXISTS assistant_approvals",
		"DROP TABLE IF EXISTS assistant_timers",
		"DROP TABLE IF EXISTS assistant_frontier_grants",
		"DROP TABLE IF EXISTS assistant_host_exec_grants",
		"DROP TABLE IF EXISTS assistant_files",
		"DROP TABLE IF EXISTS assistant_sandbox_files",
		"DROP TABLE IF EXISTS assistant_discord_state",
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range drops {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(assistantSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(runsSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO assistant_meta(key, value) VALUES ('schema_version', '2')`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return runV2SchemaMigrations(db)
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

const metaKeyDeletedChannels = "deleted_channels"

func deletedChannelsQuery(qr interface {
	QueryRow(string, ...any) *sql.Row
},
) map[string]bool {
	out := make(map[string]bool)
	var raw string
	err := qr.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, metaKeyDeletedChannels).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return out
	}
	for _, id := range ids {
		if clean := normalizeChannelIDValue(id); clean != "" && clean != "general" && clean != "events" {
			out[clean] = true
		}
	}
	return out
}

func (s *Store) deletedChannelsLocked() map[string]bool {
	return deletedChannelsQuery(s.db)
}

func saveDeletedChannelsExec(exec interface {
	Exec(string, ...any) (sql.Result, error)
}, deleted map[string]bool,
) error {
	keys := make([]string, 0, len(deleted))
	for k, ok := range deleted {
		if ok && k != "" && k != "general" && k != "events" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = exec.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeyDeletedChannels, string(b),
	)
	return err
}

// IsChannelDeleted reports whether id was explicitly deleted by the user.
func (s *Store) IsChannelDeleted(id string) bool {
	clean := normalizeChannelIDValue(id)
	if clean == "" || clean == "general" || clean == "events" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deletedChannelsLocked()[clean]
}

func (s *Store) seedDefaultChannels() error {
	now := registry.NowISO()
	s.mu.Lock()
	deleted := s.deletedChannelsLocked()
	s.mu.Unlock()
	defaults := []Channel{
		{ID: "general", Title: "#general", Description: "Personal assistant conversation, errands, and high-signal alerts"},
		{ID: "work", Title: "#work", Description: "Work Slack triage, PRs/issues, and work coding sessions"},
		{ID: "events", Title: "#events", Description: "Live zero-token Fleet & assistant event feed"},
	}
	for _, ch := range defaults {
		if deleted[ch.ID] {
			continue
		}
		if _, err := s.db.Exec(
			`INSERT OR IGNORE INTO assistant_channels(id, title, description, model, context_epoch, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 1, ?, ?)`,
			ch.ID, ch.Title, ch.Description, ch.Model, now, now,
		); err != nil {
			return err
		}
	}
	return nil
}

// ListChannels returns all channels sorted with general, work, events first.
func (s *Store) ListChannels() ([]Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, title, description, model, context_epoch, created_at, updated_at
		FROM assistant_channels
		ORDER BY CASE id WHEN 'general' THEN 0 WHEN 'work' THEN 1 WHEN 'events' THEN 2 ELSE 3 END, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Channel
	for rows.Next() {
		var ch Channel
		if err := rows.Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// GetChannel returns one channel by ID.
func (s *Store) GetChannel(id string) (*Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, newErr("channel id is required", http.StatusBadRequest)
	}
	var ch Channel
	err := s.db.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, id,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("channel %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &ch, nil
}

// UpsertChannel creates or updates a channel.
func (s *Store) UpsertChannel(id, title, description, model string) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(id, "#")))
	if id == "" {
		return Channel{}, newErr("channel id is required", http.StatusBadRequest)
	}
	for _, r := range id {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if !valid {
			return Channel{}, newErr("channel id must contain only lowercase letters, digits, '-' or '_'", http.StatusBadRequest)
		}
	}
	now := registry.NowISO()
	title = cmp.Or(strings.TrimSpace(title), "#"+id)
	if _, err := s.db.Exec(
		`INSERT INTO assistant_channels(id, title, description, model, context_epoch, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   title = excluded.title,
		   description = excluded.description,
		   model = excluded.model,
		   updated_at = excluded.updated_at`,
		id, title, strings.TrimSpace(description), strings.TrimSpace(model), now, now,
	); err != nil {
		return Channel{}, err
	}
	var ch Channel
	if err := s.db.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, id,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return Channel{}, err
	}
	deleted := s.deletedChannelsLocked()
	if deleted[id] {
		delete(deleted, id)
		if err := saveDeletedChannelsExec(s.db, deleted); err != nil {
			return Channel{}, err
		}
	}
	return ch, nil
}

// DeleteChannel removes a custom or non-core channel, cleans active queue/grant state, and records it as deleted so seedDefaultChannels does not recreate it.
func (s *Store) DeleteChannel(id string) error {
	cleanID := normalizeChannelIDValue(id)
	if cleanID == "" {
		return newErr("channel id is required", http.StatusBadRequest)
	}
	if cleanID == "general" || cleanID == "events" {
		return newErr(fmt.Sprintf("system channel %q cannot be deleted", cleanID), http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`DELETE FROM assistant_channels WHERE id = ?`, cleanID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("channel %q not found", cleanID), http.StatusNotFound)
	}
	for _, stmt := range []string{
		`DELETE FROM assistant_inbox WHERE channel_id = ? AND status = 'queued'`,
		`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`,
		`DELETE FROM assistant_auth_grants WHERE channel_id = ?`,
		`DELETE FROM assistant_timers WHERE channel_id = ?`,
	} {
		if _, err := tx.Exec(stmt, cleanID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ? WHERE channel_id = ? AND status = 'pending'`,
		now, cleanID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET status = 'cancelled', updated_at = ? WHERE channel_id = ? AND status IN ('running', 'waiting_approval', 'paused_limit')`,
		now, cleanID,
	); err != nil {
		return err
	}
	deleted := deletedChannelsQuery(tx)
	deleted[cleanID] = true
	if err := saveDeletedChannelsExec(tx, deleted); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetChannelContext increments context_epoch so active LLM context starts fresh,
// and optionally clears channel scrollback & pending approvals without touching long-term memory.
func (s *Store) ResetChannelContext(id string, clearHistory bool) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanID := strings.TrimSpace(id)
	now := registry.NowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return Channel{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE assistant_channels SET context_epoch = context_epoch + 1, updated_at = ? WHERE id = ?`,
		now, cleanID,
	)
	if err != nil {
		return Channel{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Channel{}, newErr(fmt.Sprintf("channel %q not found", id), http.StatusNotFound)
	}
	if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ?`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_timers WHERE channel_id = ? AND topic_id != ''`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_topics SET status = 'done', closed_at = ?, updated_at = ?
		 WHERE channel_id = ? AND status != 'done'`,
		now, now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ? WHERE channel_id = ? AND status = 'pending'`,
		now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET status = 'cancelled', updated_at = ?
		 WHERE channel_id = ? AND status IN ('running', 'waiting_approval', 'paused_limit')`,
		now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if clearHistory {
		if _, err := tx.Exec(
			`DELETE FROM assistant_run_steps WHERE run_id IN (SELECT id FROM assistant_runs WHERE channel_id = ?)`,
			cleanID,
		); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_runs WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_topics WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_messages WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_widget_actions WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
	}
	var ch Channel
	if err := tx.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, cleanID,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return Channel{}, err
	}
	if err := tx.Commit(); err != nil {
		return Channel{}, err
	}
	return ch, nil
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func appendMessageExec(exec sqlExecer, m Message) (Message, error) {
	if m.CreatedAt == "" {
		m.CreatedAt = registry.NowISO()
	}
	widgetsRaw := ""
	if len(m.Widgets) > 0 {
		b, err := json.Marshal(m.Widgets)
		if err != nil {
			return Message{}, err
		}
		widgetsRaw = string(b)
	}
	obs := 0
	if m.Observed {
		obs = 1
	}
	res, err := exec.Exec(
		`INSERT INTO assistant_messages(
			channel_id, context_epoch, topic_id, reply_to_id, role, content, model,
			prompt_tokens, cached_tokens, completion_tokens, cost_usd,
			tool_calls_json, tool_call_id, widgets_json, source, external_id, observed, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ChannelID, max(m.ContextEpoch, 1), strings.TrimSpace(m.TopicID), m.ReplyToID, m.Role, m.Content, m.Model,
		m.PromptTokens, m.CachedTokens, m.CompletionTokens, m.CostUSD,
		m.ToolCallsJSON, m.ToolCallID, widgetsRaw, m.Source, m.ExternalID, obs, m.CreatedAt,
	)
	if err != nil {
		return Message{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Message{}, err
	}
	m.ID = id
	return m, nil
}

// AppendMessage persists a new message in a channel.
func (s *Store) AppendMessage(m Message) (Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return appendMessageExec(s.db, m)
}

// UpdateMessageContent updates the text content of an existing stored message.
func (s *Store) UpdateMessageContent(id int64, content string) error {
	if id <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_messages SET content = ? WHERE id = ?`, content, id)
	return err
}

const messageSelectCols = `id, channel_id, context_epoch, topic_id, reply_to_id, role, content, model,
	prompt_tokens, cached_tokens, completion_tokens, cost_usd,
	tool_calls_json, tool_call_id, widgets_json, source, external_id, observed, created_at`

type rawScannedMessage struct {
	msg        Message
	widgetsRaw string
}

func scanMessageRaw(scanner interface{ Scan(...any) error }) (rawScannedMessage, error) {
	var out rawScannedMessage
	var obs int
	if err := scanner.Scan(
		&out.msg.ID, &out.msg.ChannelID, &out.msg.ContextEpoch, &out.msg.TopicID, &out.msg.ReplyToID, &out.msg.Role, &out.msg.Content, &out.msg.Model,
		&out.msg.PromptTokens, &out.msg.CachedTokens, &out.msg.CompletionTokens, &out.msg.CostUSD,
		&out.msg.ToolCallsJSON, &out.msg.ToolCallID, &out.widgetsRaw, &out.msg.Source, &out.msg.ExternalID, &obs, &out.msg.CreatedAt,
	); err != nil {
		return rawScannedMessage{}, err
	}
	out.msg.Observed = obs != 0
	return out, nil
}

func (r rawScannedMessage) decode() Message {
	if r.widgetsRaw != "" {
		_ = json.Unmarshal([]byte(r.widgetsRaw), &r.msg.Widgets)
	}
	return r.msg
}

func scanMessage(scanner interface{ Scan(...any) error }) (Message, error) {
	raw, err := scanMessageRaw(scanner)
	if err != nil {
		return Message{}, err
	}
	return raw.decode(), nil
}

// ListMessages returns chronological messages for a channel (capped by limit).
func (s *Store) ListMessages(channelID string, limit int) ([]Message, error) {
	return s.ListMessagesByTopic(channelID, "", limit)
}

// GetMessageWidgets returns the persisted widgets array for a specific message in a channel.
func (s *Store) GetMessageWidgets(channelID string, msgID int64) ([]WidgetPayload, error) {
	if msgID <= 0 {
		return nil, newErr("message_id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	var raw string
	err := s.db.QueryRow(`SELECT widgets_json FROM assistant_messages WHERE id = ? AND channel_id = ?`, msgID, cleanCh).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr("message not found", http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var widgets []WidgetPayload
	if err := json.Unmarshal([]byte(raw), &widgets); err != nil {
		return nil, err
	}
	return widgets, nil
}

// ListContextMessages returns unobserved messages for the active (channel_id, context_epoch).
func (s *Store) ListContextMessages(channelID string, epoch, limit int) ([]Message, error) {
	return s.ListTopicContextMessages(channelID, epoch, "", limit)
}

// ListUnobservedMessages returns unobserved user/assistant messages across channels for Observational Memory.
func (s *Store) ListUnobservedMessages(channelID string, limit int) ([]Message, error) {
	return s.listUnobservedWhere(channelID, "", limit)
}

// MarkMessagesObserved marks message IDs <= maxID as observed.
func (s *Store) MarkMessagesObserved(channelID string, maxID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if channelID != "" {
		_, err := s.db.Exec(`UPDATE assistant_messages SET observed = 1 WHERE channel_id = ? AND id <= ? AND observed = 0`, channelID, maxID)
		return err
	}
	_, err := s.db.Exec(`UPDATE assistant_messages SET observed = 1 WHERE id <= ? AND observed = 0`, maxID)
	return err
}

// EnqueueInbox inserts an event into assistant_inbox (deduplicating on dedupe_key).
func (s *Store) EnqueueInbox(channelID, source, dedupeKey string, payload any, modelOverride string) (InboxEvent, bool, error) {
	return s.EnqueueInboxTopic(channelID, "", source, dedupeKey, payload, modelOverride)
}

// RecoverRunningInbox resets stale 'running' inbox rows back to 'queued' on daemon startup.
// Call this only from the process that owns the assistant worker loop (Engine.Start).
func (s *Store) RecoverRunningInbox() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(`UPDATE assistant_inbox SET status = 'queued', updated_at = ? WHERE status = 'running'`, registry.NowISO())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ClaimNextInbox atomically claims the oldest queued inbox event whose channel/topic is not
// listed in any optional busyChannels exclusion set, coalescing same-topic same-trust
// automated wakeups when present.
func (s *Store) ClaimNextInbox(busyChannels ...map[string]struct{}) (*InboxEvent, error) {
	var busy map[string]struct{}
	if len(busyChannels) > 0 {
		busy = busyChannels[0]
	}
	return s.ClaimNextInboxWithLimits(busy, true)
}

// ClaimNextInboxWithLimits claims the next queued inbox item respecting busy run keys and allowBackground gating.
func (s *Store) ClaimNextInboxWithLimits(busy map[string]struct{}, allowBackground bool) (*InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	chosen, err := s.nextQueuedInboxLocked(busy, allowBackground)
	if err != nil || chosen == nil {
		return nil, err
	}
	now := registry.NowISO()
	mergedIDs, mergedPayload, hasMerge, mergeErr := s.prepareCoalescedInboxLocked(*chosen)
	if mergeErr != nil {
		return nil, mergeErr
	}
	if hasMerge {
		tx, txErr := s.db.Begin()
		if txErr != nil {
			return nil, txErr
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(
			`UPDATE assistant_inbox SET status = 'running', payload_json = ?, updated_at = ? WHERE id = ?`,
			mergedPayload, now, chosen.ID,
		); err != nil {
			return nil, err
		}
		note := fmt.Sprintf("coalesced into inbox #%d", chosen.ID)
		for _, secID := range mergedIDs {
			if _, err := tx.Exec(
				`UPDATE assistant_inbox SET status = 'done', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
				note, now, secID,
			); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(
				`UPDATE assistant_digest_items SET escalated_inbox_id = ? WHERE escalated_inbox_id = ?`,
				chosen.ID, secID,
			); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(chosen.TopicID) != "" {
			if _, err := tx.Exec(
				`UPDATE assistant_digest_items SET escalated_topic_id = ? WHERE escalated_inbox_id = ? AND escalated_topic_id = ''`,
				strings.TrimSpace(chosen.TopicID), chosen.ID,
			); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		chosen.PayloadJSON = mergedPayload
	} else {
		if _, err := s.db.Exec(`UPDATE assistant_inbox SET status = 'running', updated_at = ? WHERE id = ?`, now, chosen.ID); err != nil {
			return nil, err
		}
	}
	chosen.Status = "running"
	chosen.UpdatedAt = now
	return chosen, nil
}

func isCoalescableInboxSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch", "agent_watch", "agent_handoff", "conversation_delegation":
		return true
	default:
		return false
	}
}

func inboxPayloadUntrusted(source, payloadJSON string) bool {
	var p map[string]any
	if strings.TrimSpace(payloadJSON) != "" && json.Unmarshal([]byte(payloadJSON), &p) == nil {
		if v, ok := p["untrusted_event"].(bool); ok {
			return v
		}
	}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch":
		return true
	default:
		return false
	}
}

func mergeInboxObjectSlice(dst map[string]any, key string, extra any, keyFn func(map[string]any) string) {
	extraItems, ok := extra.([]any)
	if !ok || len(extraItems) == 0 {
		return
	}
	existing, _ := dst[key].([]any)
	seen := make(map[string]bool, len(existing)+len(extraItems))
	out := make([]any, 0, len(existing)+len(extraItems))
	for _, raw := range existing {
		m, isMap := raw.(map[string]any)
		if isMap {
			if k := keyFn(m); k != "" {
				seen[k] = true
			}
		}
		out = append(out, raw)
	}
	for _, raw := range extraItems {
		m, isMap := raw.(map[string]any)
		if isMap {
			if k := keyFn(m); k != "" {
				if seen[k] {
					continue
				}
				seen[k] = true
			}
		}
		out = append(out, raw)
	}
	dst[key] = out
}

type coalescableInboxCand struct {
	id          int64
	source      string
	payloadJSON string
}

func (s *Store) listCoalescableInboxCandsLocked(chosen InboxEvent, chosenUntrusted bool) ([]coalescableInboxCand, error) {
	rows, err := s.db.Query(
		`SELECT id, source, payload_json, model_override
		 FROM assistant_inbox
		 WHERE status = 'queued' AND id != ? AND channel_id = ? AND topic_id = ?
		 ORDER BY id ASC`,
		chosen.ID, chosen.ChannelID, chosen.TopicID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var cands []coalescableInboxCand
	for rows.Next() {
		var r coalescableInboxCand
		var modelOv string
		if scanErr := rows.Scan(&r.id, &r.source, &r.payloadJSON, &modelOv); scanErr != nil {
			return nil, scanErr
		}
		if !isCoalescableInboxSource(r.source) {
			continue
		}
		if strings.TrimSpace(modelOv) != strings.TrimSpace(chosen.ModelOverride) {
			continue
		}
		if inboxPayloadUntrusted(r.source, r.payloadJSON) != chosenUntrusted {
			continue
		}
		cands = append(cands, r)
	}
	if rowErr := rows.Err(); rowErr != nil {
		return nil, rowErr
	}
	return cands, nil
}

func (s *Store) prepareCoalescedInboxLocked(chosen InboxEvent) (mergedIDs []int64, mergedPayload string, ok bool, err error) {
	if strings.TrimSpace(chosen.TopicID) == "" || !isCoalescableInboxSource(chosen.Source) {
		return nil, "", false, nil
	}
	chosenUntrusted := inboxPayloadUntrusted(chosen.Source, chosen.PayloadJSON)
	cands, err := s.listCoalescableInboxCandsLocked(chosen, chosenUntrusted)
	if err != nil || len(cands) == 0 {
		return nil, "", false, err
	}

	base := make(map[string]any)
	if strings.TrimSpace(chosen.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(chosen.PayloadJSON), &base)
	}
	base["untrusted_event"] = chosenUntrusted
	totalEvents := max(intArg(base, "event_count", 1), 1)
	var promptBuf strings.Builder
	basePrompt := strings.TrimSpace(cmp.Or(strArg(base, "prompt"), strArg(base, "content")))
	if basePrompt != "" {
		promptBuf.WriteString(basePrompt)
	}

	for _, c := range cands {
		sec := make(map[string]any)
		if strings.TrimSpace(c.payloadJSON) != "" {
			_ = json.Unmarshal([]byte(c.payloadJSON), &sec)
		}
		secPrompt := strings.TrimSpace(cmp.Or(strArg(sec, "prompt"), strArg(sec, "content")))
		if secPrompt != "" {
			if promptBuf.Len() > 0 {
				promptBuf.WriteString("\n\n---\n")
			}
			fmt.Fprintf(&promptBuf, "[Coalesced wakeup #%d (%s)]\n%s", c.id, c.source, secPrompt)
		}
		totalEvents += max(intArg(sec, "event_count", 1), 1)
		mergeInboxObjectSlice(base, "conversation_bindings", sec["conversation_bindings"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s:%s:%s:%s:%s", strArg(m, "provider"), strArg(m, "account"), strArg(m, "channel_id"), strArg(m, "thread_ts"), strArg(m, "root_ts")))
		})
		mergeInboxObjectSlice(base, "ops_bindings", sec["ops_bindings"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s:%s:%s", strArg(m, "provider"), strArg(m, "channel_id"), strArg(m, "subject")))
		})
		mergeInboxObjectSlice(base, "untrusted_events", sec["untrusted_events"], func(m map[string]any) string {
			return strings.ToLower(fmt.Sprintf("%s\x00%s\x00%s", strArg(m, "source"), strArg(m, "type"), strArg(m, "actor")))
		})
		mergedIDs = append(mergedIDs, c.id)
	}
	if promptBuf.Len() > 0 {
		base["prompt"] = promptBuf.String()
	}
	base["event_count"] = totalEvents
	base["coalesced_inbox_ids"] = mergedIDs
	b, mErr := json.Marshal(base)
	if mErr != nil {
		return nil, "", false, mErr
	}
	return mergedIDs, string(b), true, nil
}

// FinishInbox marks an inbox event as done, failed, or cancelled.
func (s *Store) FinishInbox(id int64, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = ?, error = ?, updated_at = ? WHERE id = ?`,
		status, errMsg, registry.NowISO(), id,
	)
	return err
}

// CountQueuedInbox returns the number of queued inbox items waiting for channelID.
func (s *Store) CountQueuedInbox(channelID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_inbox WHERE channel_id = ? AND status = 'queued'`, strings.TrimSpace(channelID)).Scan(&n)
	return n
}

// CancelQueuedInbox marks queued inbox items for channelID as cancelled.
func (s *Store) CancelQueuedInbox(channelID, reason string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND status = 'queued'`,
		reason, registry.NowISO(), strings.TrimSpace(channelID),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// CancelInboxItem atomically cancels a single queued inbox row by ID.
func (s *Store) CancelInboxItem(id int64, reason string) (InboxEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return InboxEvent{}, false, errors.New("assistant store is closed")
	}
	now := registry.NowISO()
	res, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE id = ? AND status = 'queued'`,
		reason, now, id,
	)
	if err != nil {
		return InboxEvent{}, false, err
	}
	n, _ := res.RowsAffected()
	ev, rowErr := scanInboxEvent(s.db.QueryRow(
		`SELECT `+inboxSelectCols+` FROM assistant_inbox WHERE id = ?`,
		id,
	))
	if rowErr != nil {
		return InboxEvent{}, false, rowErr
	}
	return ev, n > 0, nil
}

// InboxStatusCounts returns row counts in assistant_inbox grouped by status.
func (s *Store) InboxStatusCounts() map[string]int {
	counts := map[string]int{
		"queued":    0,
		"running":   0,
		"done":      0,
		"failed":    0,
		"cancelled": 0,
	}
	if s == nil {
		return counts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return counts
	}
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM assistant_inbox GROUP BY status`)
	if err != nil {
		return counts
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var st string
		var cnt int
		if rows.Scan(&st, &cnt) == nil && st != "" {
			counts[st] = cnt
		}
	}
	_ = rows.Err()
	return counts
}

func parseCronField(field string, minVal, maxVal int, wrapSeven bool) (map[int]bool, error) {
	allowed := make(map[int]bool)
	for part := range strings.SplitSeq(strings.TrimSpace(field), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty cron segment in %q", field)
		}
		base, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(strings.TrimSpace(stepStr))
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("invalid cron step %q", part)
			}
			step = n
		}
		lo, hi, err := parseCronRange(base, minVal, maxVal, wrapSeven)
		if err != nil {
			return nil, err
		}
		for v := lo; v <= hi; v += step {
			val := v
			if wrapSeven && val == 7 {
				val = 0
			}
			allowed[val] = true
		}
	}
	return allowed, nil
}

func parseCronRange(base string, minVal, maxVal int, wrapSeven bool) (int, int, error) {
	if base == "*" {
		return minVal, maxVal, nil
	}
	hiMax := maxVal
	if wrapSeven && maxVal < 7 {
		hiMax = 7
	}
	loStr, hiStr, isRange := strings.Cut(base, "-")
	lo, err := strconv.Atoi(strings.TrimSpace(loStr))
	if err != nil || lo < minVal || lo > hiMax {
		return 0, 0, fmt.Errorf("invalid cron value %q", base)
	}
	if !isRange {
		return lo, lo, nil
	}
	hi, err := strconv.Atoi(strings.TrimSpace(hiStr))
	if err != nil || hi < lo || hi > hiMax {
		return 0, 0, fmt.Errorf("invalid cron range %q", base)
	}
	return lo, hi, nil
}

// NextCronRun computes the next matching timestamp strictly after `after` (in after's location) for a 5-field cron expression.
func NextCronRun(expr string, after time.Time) (time.Time, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return time.Time{}, newErr("cron_expr must have 5 space-separated fields (min hour dom mon dow)", http.StatusBadRequest)
	}
	mins, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return time.Time{}, newErr(err.Error(), http.StatusBadRequest)
	}
	hrs, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return time.Time{}, newErr(err.Error(), http.StatusBadRequest)
	}
	doms, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return time.Time{}, newErr(err.Error(), http.StatusBadRequest)
	}
	mons, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return time.Time{}, newErr(err.Error(), http.StatusBadRequest)
	}
	dows, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return time.Time{}, newErr(err.Error(), http.StatusBadRequest)
	}
	cand := after.Truncate(time.Minute).Add(time.Minute)
	limit := cand.Add(366 * 24 * time.Hour)
	for !cand.After(limit) {
		if mons[int(cand.Month())] && doms[cand.Day()] && dows[int(cand.Weekday())] && hrs[cand.Hour()] && mins[cand.Minute()] {
			return cand.UTC(), nil
		}
		cand = cand.Add(time.Minute)
	}
	return time.Time{}, newErr("cron_expr did not match any date within 366 days", http.StatusBadRequest)
}

const timerSelectCols = `id, channel_id, topic_id, name, prompt, model, schedule_kind, fire_at,
	interval_seconds, cron_expr, max_runs, run_count, expires_at, enabled, last_run_at, next_run_at, created_at, updated_at`

func formatTimerUTC(ts time.Time) string {
	return ts.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
}

func normalizeUTCISO(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	ts, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, trimmed)
	}
	if err != nil {
		return trimmed
	}
	return formatTimerUTC(ts)
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func normalizeTimerTimestamp(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	ts, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, trimmed)
	}
	if err != nil {
		return "", newErr(fmt.Sprintf("invalid RFC3339 timestamp %q", raw), http.StatusBadRequest)
	}
	return formatTimerUTC(ts), nil
}

func scanTimer(scanner interface{ Scan(...any) error }) (Timer, error) {
	var t Timer
	var en int
	if err := scanner.Scan(
		&t.ID, &t.ChannelID, &t.TopicID, &t.Name, &t.Prompt, &t.Model, &t.ScheduleKind, &t.FireAt,
		&t.IntervalSeconds, &t.CronExpr, &t.MaxRuns, &t.RunCount, &t.ExpiresAt, &en,
		&t.LastRunAt, &t.NextRunAt, &t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		return Timer{}, err
	}
	t.Enabled = en != 0
	return t, nil
}

func inferTimerScheduleKind(t Timer) string {
	if kind := strings.ToLower(strings.TrimSpace(t.ScheduleKind)); kind != "" {
		return kind
	}
	switch {
	case t.CronExpr != "":
		return "cron"
	case t.FireAt != "" && t.IntervalSeconds <= 0:
		return "once"
	default:
		return "interval"
	}
}

func computeInitialTimerNextRun(t Timer, nowISO string) (string, error) {
	if t.ScheduleKind == "cron" {
		next, err := NextCronRun(t.CronExpr, time.Now())
		if err != nil {
			return "", err
		}
		return formatTimerUTC(next), nil
	}
	if t.NextRunAt != "" {
		return normalizeTimerTimestamp(t.NextRunAt)
	}
	switch {
	case t.FireAt != "":
		return t.FireAt, nil
	case t.IntervalSeconds > 0:
		return formatTimerUTC(time.Now().UTC().Add(time.Duration(t.IntervalSeconds) * time.Second)), nil
	default:
		return nowISO, nil
	}
}

// UpsertTimer creates or updates a scheduled timer.
func (s *Store) UpsertTimer(t Timer) (Timer, error) {
	now := registry.NowISO()
	if t.ID == "" {
		t.ID = randomHexID("tmr")
	}
	t.ChannelID = cmp.Or(strings.TrimSpace(t.ChannelID), "briefing")
	t.TopicID = strings.TrimSpace(t.TopicID)
	t.CronExpr = strings.TrimSpace(t.CronExpr)
	t.ScheduleKind = inferTimerScheduleKind(t)
	var err error
	if t.FireAt, err = normalizeTimerTimestamp(t.FireAt); err != nil {
		return Timer{}, err
	}
	if t.ExpiresAt, err = normalizeTimerTimestamp(t.ExpiresAt); err != nil {
		return Timer{}, err
	}
	if t.NextRunAt, err = computeInitialTimerNextRun(t, now); err != nil {
		return Timer{}, err
	}
	en := 0
	if t.Enabled {
		en = 1
	}
	t.CreatedAt = cmp.Or(t.CreatedAt, now)
	t.UpdatedAt = now

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(
		`INSERT INTO assistant_timers(
			id, channel_id, topic_id, name, prompt, model, schedule_kind, fire_at,
			interval_seconds, cron_expr, max_runs, run_count, expires_at, enabled,
			last_run_at, next_run_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			channel_id = excluded.channel_id,
			topic_id = excluded.topic_id,
			name = excluded.name,
			prompt = excluded.prompt,
			model = excluded.model,
			schedule_kind = excluded.schedule_kind,
			fire_at = excluded.fire_at,
			interval_seconds = excluded.interval_seconds,
			cron_expr = excluded.cron_expr,
			max_runs = excluded.max_runs,
			expires_at = excluded.expires_at,
			enabled = excluded.enabled,
			next_run_at = excluded.next_run_at,
			updated_at = excluded.updated_at`,
		t.ID, t.ChannelID, t.TopicID, t.Name, t.Prompt, t.Model, t.ScheduleKind, t.FireAt,
		t.IntervalSeconds, t.CronExpr, t.MaxRuns, t.RunCount, t.ExpiresAt, en,
		t.LastRunAt, t.NextRunAt, t.CreatedAt, t.UpdatedAt,
	); err != nil {
		return Timer{}, err
	}
	return t, nil
}

func getStoreRowByID[T any](s *Store, id, label, query string, scan func(interface{ Scan(...any) error }) (T, error)) (*T, error) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil, newErr(label+" id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, err := scan(s.db.QueryRow(query, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("%s %q not found", label, cleanID), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func queryStoreRows[T any](s *Store, scan func(interface{ Scan(...any) error }) (T, error), query string, args ...any) ([]T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) queryTimers(query string, args ...any) ([]Timer, error) {
	return queryStoreRows(s, scanTimer, query, args...)
}

// GetTimer returns a timer by ID.
func (s *Store) GetTimer(id string) (*Timer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(`SELECT `+timerSelectCols+` FROM assistant_timers WHERE id = ?`, strings.TrimSpace(id))
	t, err := scanTimer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("timer %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListTimers returns all timers.
func (s *Store) ListTimers() ([]Timer, error) {
	return s.queryTimers(`SELECT ` + timerSelectCols + ` FROM assistant_timers ORDER BY created_at DESC`)
}

// DueTimers returns enabled timers whose next_run_at <= now.
func (s *Store) DueTimers(nowISO string) ([]Timer, error) {
	return s.queryTimers(
		`SELECT `+timerSelectCols+` FROM assistant_timers WHERE enabled = 1 AND next_run_at != '' AND next_run_at <= ?`,
		normalizeUTCISO(nowISO),
	)
}

// DisableTimer disables a timer and clears its next scheduled run.
func (s *Store) DisableTimer(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_timers SET enabled = 0, next_run_at = '', updated_at = ? WHERE id = ?`,
		registry.NowISO(), strings.TrimSpace(id),
	)
	return err
}

// DeleteTimersForTopic removes all timers bound to a topic and returns the deleted row count.
func (s *Store) DeleteTimersForTopic(topicID string) (int64, error) {
	cleanID := strings.TrimSpace(topicID)
	if cleanID == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_timers WHERE topic_id = ?`, cleanID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ActiveTimersByTopic returns counts of enabled timers grouped by topic_id for channelID.
func (s *Store) ActiveTimersByTopic(channelID string) map[string]int {
	return s.topicCountsByQuery(
		`SELECT topic_id, COUNT(*) FROM assistant_timers
		 WHERE channel_id = ? AND topic_id != '' AND enabled = 1
		 GROUP BY topic_id`,
		channelID,
	)
}

func nextTimerRunAfter(t Timer, now time.Time) (time.Time, bool) {
	nextCount := t.RunCount + 1
	if t.ScheduleKind == "once" || (t.ScheduleKind == "interval" && t.IntervalSeconds <= 0) {
		return time.Time{}, false
	}
	if t.MaxRuns > 0 && nextCount >= t.MaxRuns {
		return time.Time{}, false
	}
	var nextTS time.Time
	if t.ScheduleKind == "cron" {
		var err error
		nextTS, err = NextCronRun(t.CronExpr, now.Local())
		if err != nil {
			return time.Time{}, false
		}
	} else {
		nextTS = now.UTC().Add(time.Duration(t.IntervalSeconds) * time.Second).Truncate(time.Second)
	}
	if t.ExpiresAt != "" {
		if expTS, err := time.Parse(time.RFC3339, t.ExpiresAt); err == nil && nextTS.After(expTS) {
			return time.Time{}, false
		}
	}
	return nextTS, true
}

// MarkTimerRun updates run_count, last_run_at, and next_run_at (or disables exhausted/expired timers).
func (s *Store) MarkTimerRun(t Timer, now time.Time) error {
	nowISO := formatTimerUTC(now)
	nextCount := t.RunCount + 1
	enabled := 0
	nextRun := ""
	if nextTS, keepGoing := nextTimerRunAfter(t, now); keepGoing {
		enabled = 1
		nextRun = formatTimerUTC(nextTS)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_timers SET enabled = ?, run_count = ?, last_run_at = ?, next_run_at = ?, updated_at = ? WHERE id = ?`,
		enabled, nextCount, nowISO, nextRun, nowISO, t.ID,
	)
	return err
}

// UpdateTimer persists mutable fields on an existing timer, returning 404 if not found.
func (s *Store) UpdateTimer(t Timer) (Timer, error) {
	t.UpdatedAt = registry.NowISO()
	en := 0
	if t.Enabled {
		en = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_timers SET
			channel_id = ?, topic_id = ?, name = ?, prompt = ?, model = ?,
			schedule_kind = ?, fire_at = ?, interval_seconds = ?, cron_expr = ?,
			max_runs = ?, expires_at = ?, enabled = ?, next_run_at = ?, updated_at = ?
		 WHERE id = ?`,
		t.ChannelID, t.TopicID, t.Name, t.Prompt, t.Model,
		t.ScheduleKind, t.FireAt, t.IntervalSeconds, t.CronExpr,
		t.MaxRuns, t.ExpiresAt, en, t.NextRunAt, t.UpdatedAt,
		t.ID,
	)
	if err != nil {
		return Timer{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Timer{}, newErr(fmt.Sprintf("timer %q not found", t.ID), http.StatusNotFound)
	}
	return t, nil
}

// DeleteTimer removes a timer by ID.
func (s *Store) DeleteTimer(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_timers WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("timer %q not found", id), http.StatusNotFound)
	}
	return nil
}

func hydrateApprovalPolicyFlags(a *Approval) {
	if a == nil {
		return
	}
	if strings.TrimSpace(a.Domain) == "" {
		a.Domain = hitlDomainForRisk(a.RiskLevel)
	}
	a.WebOnlyApproval = isWebOnlyApprovalRiskLevel(a.RiskLevel)
	a.AllowGrantScopes = !a.UntrustedTurn && a.RiskLevel != "model" && !isOnceOnlyRiskLevel(a.RiskLevel)
	a.UntrustedEvents = NormalizeUntrustedEventRefs(a.UntrustedEvents)
}

func createApprovalExec(exec sqlExecer, a Approval) (Approval, error) {
	if a.ID == "" {
		a.ID = randomHexID("apr")
	}
	a.Status = cmp.Or(a.Status, "pending")
	a.RiskLevel = cmp.Or(a.RiskLevel, "write")
	a.Domain = cmp.Or(strings.TrimSpace(a.Domain), hitlDomainForRisk(a.RiskLevel))
	a.HITLEffectClass = cmp.Or(strings.TrimSpace(a.HITLEffectClass), hitlEffectClassForRisk(a.RiskLevel, a.ToolName))
	a.CreatedAt = cmp.Or(a.CreatedAt, registry.NowISO())
	hydrateApprovalPolicyFlags(&a)
	untrustedInt := 0
	if a.UntrustedTurn {
		untrustedInt = 1
	}
	triggerIDsJSON := "[]"
	if len(a.TriggerEventIDs) > 0 {
		if b, mErr := json.Marshal(a.TriggerEventIDs); mErr == nil {
			triggerIDsJSON = string(b)
		}
	}
	_, err := exec.Exec(
		`INSERT INTO assistant_approvals(
			id, channel_id, topic_id, message_id, run_id, run_round, call_id, tool_name, server_name, args_json, summary,
			risk_level, domain, untrusted_turn, untrusted_events_json,
			hitl_reason, hitl_rule, hitl_effect_class, hitl_scorecard_json, trigger_source, trigger_actor, trigger_digest_id, trigger_event_ids_json,
			status, decision_note, result_json, created_at, decided_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, '')`,
		a.ID, a.ChannelID, strings.TrimSpace(a.TopicID), a.MessageID, strings.TrimSpace(a.RunID), a.RunRound, strings.TrimSpace(a.CallID),
		a.ToolName, a.ServerName, a.ArgsJSON, a.Summary, a.RiskLevel, a.Domain, untrustedInt, marshalUntrustedEventsJSON(a.UntrustedEvents),
		strings.TrimSpace(a.HITLReason), strings.TrimSpace(a.HITLRule), a.HITLEffectClass, marshalScorecardJSON(a.Scorecard),
		strings.TrimSpace(a.TriggerSource), strings.TrimSpace(a.TriggerActor), strings.TrimSpace(a.TriggerDigestID), triggerIDsJSON,
		a.Status, a.CreatedAt,
	)
	return a, err
}

// CreateApproval stores a new pending HITL tool approval.
func (s *Store) CreateApproval(a Approval) (Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return createApprovalExec(s.db, a)
}

const approvalSelectCols = `id, channel_id, topic_id, message_id, run_id, run_round, call_id, tool_name, server_name, args_json, summary,
	risk_level, domain, untrusted_turn, untrusted_events_json,
	hitl_reason, hitl_rule, hitl_effect_class, hitl_scorecard_json, trigger_source, trigger_actor, trigger_digest_id, trigger_event_ids_json,
	status, decision_note, result_json, created_at, decided_at`

const activePendingApprovalWhere = `status = 'pending' AND channel_id != 'events' AND (topic_id = '' OR EXISTS (SELECT 1 FROM assistant_topics t JOIN assistant_channels c ON c.id = t.channel_id AND c.context_epoch = t.context_epoch WHERE t.id = assistant_approvals.topic_id AND t.status = 'ongoing'))`

func scanApproval(scanner interface{ Scan(...any) error }) (Approval, error) {
	var a Approval
	var untrustedInt int
	var untrustedEvJSON, scorecardJSON, triggerEvIDsJSON string
	err := scanner.Scan(
		&a.ID, &a.ChannelID, &a.TopicID, &a.MessageID, &a.RunID, &a.RunRound, &a.CallID, &a.ToolName, &a.ServerName, &a.ArgsJSON, &a.Summary,
		&a.RiskLevel, &a.Domain, &untrustedInt, &untrustedEvJSON,
		&a.HITLReason, &a.HITLRule, &a.HITLEffectClass, &scorecardJSON, &a.TriggerSource, &a.TriggerActor, &a.TriggerDigestID, &triggerEvIDsJSON,
		&a.Status, &a.DecisionNote, &a.ResultJSON, &a.CreatedAt, &a.DecidedAt,
	)
	if err == nil {
		a.UntrustedTurn = untrustedInt != 0
		a.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedEvJSON)
		a.Scorecard = unmarshalScorecardJSON(scorecardJSON)
		if strings.TrimSpace(triggerEvIDsJSON) != "" && triggerEvIDsJSON != "[]" {
			_ = json.Unmarshal([]byte(triggerEvIDsJSON), &a.TriggerEventIDs)
		}
		hydrateApprovalPolicyFlags(&a)
	}
	return a, err
}

// ListApprovals returns approvals filtered by status (all if empty).
func (s *Store) ListApprovals(status string, limit int) ([]Approval, error) {
	return s.ListApprovalsFiltered(status, "", false, limit)
}

// ListApprovalsFiltered returns approvals filtered by optional status, channelID, and activeOnly (pending excluding #events and closed/stale-epoch topics).
func (s *Store) ListApprovalsFiltered(status, channelID string, activeOnly bool, limit int) ([]Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	query := `SELECT ` + approvalSelectCols + ` FROM assistant_approvals`
	var clauses []string
	var args []any
	if activeOnly && status == "pending" {
		clauses = append(clauses, activePendingApprovalWhere)
	} else if status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}
	if cleanCh := strings.TrimSpace(channelID); cleanCh != "" {
		clauses = append(clauses, "channel_id = ?")
		args = append(args, cleanCh)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListActivePendingApprovals returns pending approvals excluding #events and closed/stale-epoch topics.
func (s *Store) ListActivePendingApprovals(limit int) ([]Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE `+activePendingApprovalWhere+` ORDER BY created_at DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CancelPendingTopicApprovals cancels all pending approvals in (channelID, topicID) and returns the cancelled rows.
func (s *Store) CancelPendingTopicApprovals(channelID, topicID, note string) ([]Approval, error) {
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	if cleanCh == "" || cleanTop == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	matched, err := func() ([]Approval, error) {
		rows, qErr := s.db.Query(
			`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE channel_id = ? AND topic_id = ? AND status = 'pending'`,
			cleanCh, cleanTop,
		)
		if qErr != nil {
			return nil, qErr
		}
		defer func() { _ = rows.Close() }()
		var out []Approval
		for rows.Next() {
			a, sErr := scanApproval(rows)
			if sErr != nil {
				return nil, sErr
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, nil
	}
	now := registry.NowISO()
	cleanNote := strings.TrimSpace(note)
	if _, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decision_note = ?, decided_at = ?
		 WHERE channel_id = ? AND topic_id = ? AND status = 'pending'`,
		cleanNote, now, cleanCh, cleanTop,
	); err != nil {
		return nil, err
	}
	for i := range matched {
		matched[i].Status = "cancelled"
		matched[i].DecisionNote = cleanNote
		matched[i].DecidedAt = now
	}
	return matched, nil
}

// CancelPendingApprovalsByIDs cancels pending approvals matching ids and returns the cancelled rows.
func (s *Store) CancelPendingApprovalsByIDs(ids []string, note string) ([]Approval, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cleanIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if c := strings.TrimSpace(id); c != "" {
			cleanIDs = append(cleanIDs, c)
		}
	}
	if len(cleanIDs) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	cleanNote := strings.TrimSpace(note)
	var cancelled []Approval
	for _, id := range cleanIDs {
		res, err := s.db.Exec(
			`UPDATE assistant_approvals SET status = 'cancelled', decision_note = ?, decided_at = ?
			 WHERE id = ? AND status = 'pending'`,
			cleanNote, now, id,
		)
		if err != nil {
			return cancelled, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		a, sErr := scanApproval(s.db.QueryRow(`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, id))
		if sErr == nil {
			cancelled = append(cancelled, a)
		}
	}
	return cancelled, nil
}

// GetApproval fetches one approval by ID.
func (s *Store) GetApproval(id string) (*Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := scanApproval(s.db.QueryRow(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("approval %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// DecideApproval transitions a pending approval to approved or denied.
func (s *Store) DecideApproval(id string, approve bool, note string) (Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := "denied"
	if approve {
		status = "approved"
	}
	now := registry.NowISO()
	res, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = ?, decision_note = ?, decided_at = ?
		 WHERE id = ? AND status = 'pending'`,
		status, strings.TrimSpace(note), now, strings.TrimSpace(id),
	)
	if err != nil {
		return Approval{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Approval{}, newErr("approval not found or already decided", http.StatusConflict)
	}
	a, err := scanApproval(s.db.QueryRow(
		`SELECT `+approvalSelectCols+` FROM assistant_approvals WHERE id = ?`, strings.TrimSpace(id),
	))
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

// SetApprovalResult records execution result after an approved tool runs.
func (s *Store) SetApprovalResult(id, status, resultJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = ?, result_json = ? WHERE id = ?`,
		status, resultJSON, id,
	)
	return err
}

// GetMessageModel returns the recorded model slug for a stored message ID.
func (s *Store) GetMessageModel(id int64) string {
	if id <= 0 {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var model string
	_ = s.db.QueryRow(`SELECT model FROM assistant_messages WHERE id = ?`, id).Scan(&model)
	return strings.TrimSpace(model)
}

// DailySpendUSD returns total assistant message cost_usd recorded at or after sinceISO.
func (s *Store) DailySpendUSD(sinceISO string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total float64
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(cost_usd), 0) FROM assistant_messages WHERE created_at >= ?`, normalizeUTCISO(sinceISO)).Scan(&total)
	return total
}

// UpsertFrontierGrant saves or replaces a topic-scoped frontier auto-approval grant for a channel.
func (s *Store) UpsertFrontierGrant(g FrontierGrant) (FrontierGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	g.ChannelID = cmp.Or(strings.TrimSpace(g.ChannelID), "general")
	g.TopicID = strings.TrimSpace(g.TopicID)
	g.ContextEpoch = max(g.ContextEpoch, 1)
	g.MaxTurns = max(g.MaxTurns, 1)
	if g.MaxCostUSD <= 0 {
		g.MaxCostUSD = DefaultFrontierGrantMaxCostUSD
	}
	g.ExpiresAt = normalizeUTCISO(g.ExpiresAt)
	g.CreatedAt = cmp.Or(normalizeUTCISO(g.CreatedAt), now)
	g.UpdatedAt = now
	if _, err := s.db.Exec(
		`INSERT INTO assistant_frontier_grants(
			channel_id, topic_id, context_epoch, topic_summary, turns_used, max_turns,
			cost_usd, max_cost_usd, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, topic_id) DO UPDATE SET
			context_epoch = excluded.context_epoch,
			topic_summary = excluded.topic_summary,
			turns_used = excluded.turns_used,
			max_turns = excluded.max_turns,
			cost_usd = excluded.cost_usd,
			max_cost_usd = excluded.max_cost_usd,
			expires_at = excluded.expires_at,
			created_at = excluded.created_at,
			updated_at = excluded.updated_at`,
		g.ChannelID, g.TopicID, g.ContextEpoch, g.TopicSummary, g.TurnsUsed, g.MaxTurns,
		g.CostUSD, g.MaxCostUSD, g.ExpiresAt, g.CreatedAt, g.UpdatedAt,
	); err != nil {
		return FrontierGrant{}, err
	}
	return g, nil
}

// GetActiveFrontierGrant returns the active frontier topic grant for channelID (legacy or most recent topic).
func (s *Store) GetActiveFrontierGrant(channelID string, epoch int, now time.Time) (*FrontierGrant, error) {
	return s.GetActiveTopicFrontierGrant(channelID, "", epoch, now)
}

// RecordFrontierGrantUsage increments turns_used and cost_usd for a channel grant.
func (s *Store) RecordFrontierGrantUsage(channelID string, addCostUSD float64, newExpiresAt string) error {
	return s.RecordTopicFrontierGrantUsage(channelID, "", addCostUSD, newExpiresAt)
}

// DeleteFrontierGrant removes all frontier topic grants for channelID.
func (s *Store) DeleteFrontierGrant(channelID string) error {
	return s.DeleteTopicFrontierGrant(channelID, "")
}

// AddOutbox stores an outbound proactive notification with priority-inferred metadata.
func (s *Store) AddOutbox(channelID, priority, title, body string) (OutboxItem, error) {
	cleanPriority := strings.ToLower(cmp.Or(strings.TrimSpace(priority), "normal"))
	return s.AddOutboxWithOptions(OutboxInput{
		ChannelID:     channelID,
		Priority:      cleanPriority,
		Title:         title,
		Body:          body,
		Actionable:    cleanPriority != "low",
		TimeSensitive: cleanPriority == "urgent",
	})
}

// AddOutboxWithOptions stores an outbound proactive notification with explicit actionability and expiry metadata.
func (s *Store) AddOutboxWithOptions(in OutboxInput) (OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	ch := cmp.Or(strings.TrimSpace(in.ChannelID), "briefing")
	prio := strings.ToLower(cmp.Or(strings.TrimSpace(in.Priority), "normal"))
	if prio != "low" && prio != "urgent" {
		prio = "normal"
	}
	actInt := 0
	if in.Actionable {
		actInt = 1
	}
	tsInt := 0
	if in.TimeSensitive {
		tsInt = 1
	}
	exp := normalizeUTCISO(in.ExpiresAt)
	delInt := 0
	delAt := ""
	if in.Delivered {
		delInt = 1
		delAt = now
	}
	notifyAct := strings.TrimSpace(in.NotifyAction)
	notifyActor := strings.TrimSpace(in.NotifyActor)
	notifyReason := strings.TrimSpace(in.NotifyReason)
	res, err := s.db.Exec(
		`INSERT INTO assistant_outbox(channel_id, priority, title, body, actionable, time_sensitive, expires_at, notify_action, notify_actor, notify_reason, delivered, created_at, delivered_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ch, prio, in.Title, in.Body, actInt, tsInt, exp, notifyAct, notifyActor, notifyReason, delInt, now, delAt,
	)
	if err != nil {
		return OutboxItem{}, err
	}
	id, _ := res.LastInsertId()
	return OutboxItem{
		ID:            id,
		ChannelID:     ch,
		Priority:      prio,
		Title:         in.Title,
		Body:          in.Body,
		Actionable:    in.Actionable,
		TimeSensitive: in.TimeSensitive,
		ExpiresAt:     exp,
		NotifyAction:  notifyAct,
		NotifyActor:   notifyActor,
		NotifyReason:  notifyReason,
		Delivered:     in.Delivered,
		CreatedAt:     now,
		DeliveredAt:   delAt,
	}, nil
}

// ListOutbox returns recent proactive notifications.
func (s *Store) ListOutbox(limit int, undeliveredOnly bool) ([]OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `SELECT id, channel_id, priority, title, body, actionable, time_sensitive, expires_at, notify_action, notify_actor, notify_reason, delivered, created_at, delivered_at FROM assistant_outbox`
	if undeliveredOnly {
		query += ` WHERE delivered = 0`
	}
	query += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.db.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		var act, ts, del int
		if err := rows.Scan(&it.ID, &it.ChannelID, &it.Priority, &it.Title, &it.Body, &act, &ts, &it.ExpiresAt, &it.NotifyAction, &it.NotifyActor, &it.NotifyReason, &del, &it.CreatedAt, &it.DeliveredAt); err != nil {
			return nil, err
		}
		it.Actionable = act != 0
		it.TimeSensitive = ts != 0
		it.Delivered = del != 0
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkOutboxDelivered marks an outbox notification as delivered.
func (s *Store) MarkOutboxDelivered(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE assistant_outbox SET delivered = 1, delivered_at = ? WHERE id = ?`, registry.NowISO(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("outbox item %d not found", id), http.StatusNotFound)
	}
	return nil
}

// IsOutboxDelivered reports whether an outbox item has already been marked delivered.
func (s *Store) IsOutboxDelivered(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var del int
	if err := s.db.QueryRow(`SELECT delivered FROM assistant_outbox WHERE id = ?`, id).Scan(&del); err != nil {
		return false
	}
	return del != 0
}

// HasExternalMessage reports whether a message from source with externalID has already been ingested.
func (s *Store) HasExternalMessage(source, externalID string) bool {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(externalID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_messages WHERE source = ? AND external_id = ? AND external_id != ''`, source, externalID).Scan(&n)
	return n > 0
}

// GetDiscordCursor returns the last processed Discord message snowflake for channelID.
func (s *Store) GetDiscordCursor(channelID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lastID string
	err := s.db.QueryRow(`SELECT last_message_id FROM assistant_discord_state WHERE channel_id = ?`, channelID).Scan(&lastID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return lastID, err
}

// SetDiscordCursor saves the latest processed Discord message snowflake for channelID.
func (s *Store) SetDiscordCursor(channelID, discordChannelID, lastMessageID string) error {
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(lastMessageID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_discord_state(channel_id, discord_channel_id, last_message_id, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(channel_id) DO UPDATE SET
		   discord_channel_id = excluded.discord_channel_id,
		   last_message_id = excluded.last_message_id,
		   updated_at = excluded.updated_at`,
		channelID, discordChannelID, lastMessageID, registry.NowISO(),
	)
	return err
}

// Summary returns aggregate counts for Fleet overview.
func (s *Store) Summary() SummaryCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sc SummaryCounts
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_channels`).Scan(&sc.Channels)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_approvals WHERE ` + activePendingApprovalWhere).Scan(&sc.PendingApprovals)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_timers WHERE enabled = 1`).Scan(&sc.EnabledTimers)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_inbox WHERE status = 'queued'`).Scan(&sc.QueuedInbox)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_outbox WHERE delivered = 0`).Scan(&sc.OutboxPending)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE read_at = '' AND status = 'open'`).Scan(&sc.UnreadDigest)
	needsCount, byChannel := s.channelAttentionCountsLocked()
	sc.NeedsUserTopics = needsCount
	if len(byChannel) > 0 {
		sc.ChannelAttention = byChannel
	}
	return sc
}

func decorateAssistantFile(f AssistantFile) AssistantFile {
	f.URL = "/v1/assistant/files/" + f.ID
	f.IsImage = isSafeInlineImageMIME(f.MimeType)
	return f
}

func scanAssistantFile(scanner interface{ Scan(...any) error }) (AssistantFile, error) {
	var f AssistantFile
	err := scanner.Scan(&f.ID, &f.ChannelID, &f.MessageID, &f.Direction, &f.Name, &f.MimeType, &f.SizeBytes, &f.StoragePath, &f.CreatedAt)
	if err != nil {
		return AssistantFile{}, err
	}
	return decorateAssistantFile(f), nil
}

// CreateFile persists an uploaded or generated file record in assistant_files.
func (s *Store) CreateFile(f AssistantFile) (AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.ID == "" {
		f.ID = randomHexID("file")
	}
	f.ChannelID = cmp.Or(strings.TrimSpace(f.ChannelID), "general")
	f.Direction = cmp.Or(strings.TrimSpace(f.Direction), "upload")
	f.MimeType = cmp.Or(strings.TrimSpace(f.MimeType), "application/octet-stream")
	if f.CreatedAt == "" {
		f.CreatedAt = registry.NowISO()
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_files(id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.ChannelID, f.MessageID, f.Direction, f.Name, f.MimeType, f.SizeBytes, f.StoragePath, f.CreatedAt,
	)
	if err != nil {
		return AssistantFile{}, err
	}
	return decorateAssistantFile(f), nil
}

// GetFile returns one AssistantFile by ID.
func (s *Store) GetFile(id string) (*AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := scanAssistantFile(s.db.QueryRow(
		`SELECT id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at
		 FROM assistant_files WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("file %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// ListChannelFiles returns recent files associated with channelID.
func (s *Store) ListChannelFiles(channelID string, limit int) ([]AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at
		 FROM assistant_files WHERE channel_id = ? ORDER BY created_at DESC LIMIT ?`,
		cmp.Or(strings.TrimSpace(channelID), "general"), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AssistantFile
	for rows.Next() {
		f, scanErr := scanAssistantFile(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AttachFilesToMessage links pending uploaded file IDs to msgID.
func (s *Store) AttachFilesToMessage(channelID string, msgID int64, fileIDs []string) error {
	if msgID <= 0 || len(fileIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range fileIDs {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE assistant_files SET message_id = ? WHERE id = ? AND channel_id = ? AND message_id = 0`,
			msgID, cleanID, cleanCh,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SandboxFileMeta stores topic and provenance metadata for a file inside a channel's sandbox /work workspace.
type SandboxFileMeta struct {
	ChannelID   string
	RelPath     string
	TopicID     string
	TopicSlug   string
	TopicTitle  string
	TopicStatus string
	Source      string
	FileID      string
	Label       string
	UpdatedAt   string
}

func normalizeSandboxMetaRelPath(relPath string) string {
	trimmed := strings.TrimSpace(relPath)
	trimmed = strings.ReplaceAll(trimmed, `\`, "/")
	trimmed = strings.TrimPrefix(trimmed, "/work/")
	if trimmed == "/work" || trimmed == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}

// UpsertSandboxFileMeta records or updates topic and source metadata for a sandbox workspace file.
func (s *Store) UpsertSandboxFileMeta(channelID, relPath, topicID, source, fileID, label string) error {
	cleanRel := normalizeSandboxMetaRelPath(relPath)
	if cleanRel == "" {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTopic := strings.TrimSpace(topicID)
	cleanSource := strings.TrimSpace(source)
	cleanFileID := strings.TrimSpace(fileID)
	cleanLabel := strings.TrimSpace(label)
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_sandbox_files(channel_id, rel_path, topic_id, source, file_id, label, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, rel_path) DO UPDATE SET
		   topic_id = CASE WHEN excluded.topic_id != '' THEN excluded.topic_id ELSE assistant_sandbox_files.topic_id END,
		   source = CASE WHEN excluded.source != '' THEN excluded.source ELSE assistant_sandbox_files.source END,
		   file_id = CASE WHEN excluded.file_id != '' THEN excluded.file_id ELSE assistant_sandbox_files.file_id END,
		   label = CASE WHEN excluded.label != '' THEN excluded.label ELSE assistant_sandbox_files.label END,
		   updated_at = excluded.updated_at`,
		cleanCh, cleanRel, cleanTopic, cleanSource, cleanFileID, cleanLabel, now,
	)
	return err
}

// AssignSandboxFilesTopicByFileIDs associates staged sandbox files matching fileIDs with topicID.
func (s *Store) AssignSandboxFilesTopicByFileIDs(channelID string, fileIDs []string, topicID string) error {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" || len(fileIDs) == 0 {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range fileIDs {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE assistant_sandbox_files SET topic_id = ?, updated_at = ? WHERE channel_id = ? AND file_id = ?`,
			cleanTopic, now, cleanCh, cleanID,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListSandboxFileMeta returns recorded sandbox file metadata keyed by /work-relative path for channelID.
func (s *Store) ListSandboxFileMeta(channelID string) (map[string]SandboxFileMeta, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT f.channel_id, f.rel_path, f.topic_id, COALESCE(t.slug, ''), COALESCE(t.title, ''), COALESCE(t.status, ''), f.source, f.file_id, f.label, f.updated_at
		 FROM assistant_sandbox_files f
		 LEFT JOIN assistant_topics t ON t.id = f.topic_id
		 WHERE f.channel_id = ?`,
		cleanCh,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]SandboxFileMeta)
	for rows.Next() {
		var m SandboxFileMeta
		if err := rows.Scan(&m.ChannelID, &m.RelPath, &m.TopicID, &m.TopicSlug, &m.TopicTitle, &m.TopicStatus, &m.Source, &m.FileID, &m.Label, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out[m.RelPath] = m
	}
	return out, rows.Err()
}

// DeleteSandboxFileMeta removes metadata rows for specific relPaths inside channelID.
func (s *Store) DeleteSandboxFileMeta(channelID string, relPaths ...string) error {
	if len(relPaths) == 0 {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, rel := range relPaths {
		cleanRel := normalizeSandboxMetaRelPath(rel)
		if cleanRel == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path = ?`, cleanCh, cleanRel); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteSandboxFileMetaByPrefix removes metadata rows in channelID matching rel_path prefix (e.g. "in/" or "out/").
func (s *Store) DeleteSandboxFileMetaByPrefix(channelID, prefix string) error {
	cleanPrefix := strings.TrimPrefix(strings.TrimSpace(prefix), "/work/")
	if cleanPrefix == "" {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path LIKE ? ESCAPE '\'`, cleanCh, escapeLikePattern(cleanPrefix)+"%")
	return err
}

func (s *Store) listSandboxFileRelPathsLocked(cleanCh string) ([]string, error) {
	rows, err := s.db.Query(`SELECT rel_path FROM assistant_sandbox_files WHERE channel_id = ?`, cleanCh)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var rels []string
	for rows.Next() {
		var rel string
		if scanErr := rows.Scan(&rel); scanErr != nil {
			return nil, scanErr
		}
		rels = append(rels, rel)
	}
	return rels, rows.Err()
}

// PruneSandboxFileMetaMissing deletes metadata rows in channelID whose rel_path no longer exists on disk.
func (s *Store) PruneSandboxFileMetaMissing(channelID string, existingPaths map[string]struct{}) error {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	recorded, err := s.listSandboxFileRelPathsLocked(cleanCh)
	if err != nil {
		return err
	}
	var stale []string
	for _, rel := range recorded {
		if _, ok := existingPaths[rel]; !ok {
			stale = append(stale, rel)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, rel := range stale {
		if _, err := tx.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path = ?`, cleanCh, rel); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetMCPOAuthToken loads the stored OAuth token record for serverName.
func (s *Store) GetMCPOAuthToken(serverName string) (MCPOAuthToken, bool, error) {
	clean := strings.ToLower(strings.TrimSpace(serverName))
	if clean == "" {
		return MCPOAuthToken{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var tok MCPOAuthToken
	err := s.db.QueryRow(
		`SELECT server_name, access_token, refresh_token, token_type, scope, expires_at, token_url, updated_at
		 FROM assistant_mcp_oauth_tokens WHERE server_name = ?`,
		clean,
	).Scan(&tok.ServerName, &tok.AccessToken, &tok.RefreshToken, &tok.TokenType, &tok.Scope, &tok.ExpiresAt, &tok.TokenURL, &tok.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPOAuthToken{}, false, nil
	}
	if err != nil {
		return MCPOAuthToken{}, false, err
	}
	return tok, true, nil
}

// UpsertMCPOAuthToken saves or updates the OAuth token record for an HTTP MCP server.
func (s *Store) UpsertMCPOAuthToken(tok MCPOAuthToken) error {
	clean := strings.ToLower(strings.TrimSpace(tok.ServerName))
	if clean == "" {
		return errors.New("server_name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_mcp_oauth_tokens(server_name, access_token, refresh_token, token_type, scope, expires_at, token_url, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(server_name) DO UPDATE SET
		   access_token = excluded.access_token,
		   refresh_token = excluded.refresh_token,
		   token_type = excluded.token_type,
		   scope = excluded.scope,
		   expires_at = excluded.expires_at,
		   token_url = excluded.token_url,
		   updated_at = excluded.updated_at`,
		clean,
		strings.TrimSpace(tok.AccessToken),
		strings.TrimSpace(tok.RefreshToken),
		cmp.Or(strings.TrimSpace(tok.TokenType), "Bearer"),
		strings.TrimSpace(tok.Scope),
		strings.TrimSpace(tok.ExpiresAt),
		strings.TrimSpace(tok.TokenURL),
		registry.NowISO(),
	)
	return err
}

// DeleteMCPOAuthToken removes any stored OAuth token for serverName.
func (s *Store) DeleteMCPOAuthToken(serverName string) error {
	clean := strings.ToLower(strings.TrimSpace(serverName))
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_mcp_oauth_tokens WHERE server_name = ?`, clean)
	return err
}

// GetMeta fetches a string value from assistant_meta by key.
func (s *Store) GetMeta(key string) (string, bool, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return "", false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var val string
	err := s.db.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, clean).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetMeta inserts or updates a key-value entry in assistant_meta.
func (s *Store) SetMeta(key, value string) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("meta key is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		clean, value,
	)
	return err
}

// DeleteMeta removes a key from assistant_meta.
func (s *Store) DeleteMeta(key string) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, clean)
	return err
}

// CustomToolTrust records the human-approved cryptographic digest and permission flags for one _tools/<name> bundle.
type CustomToolTrust struct {
	Name            string `json:"name"`
	ContentSHA256   string `json:"content_sha256"`
	Lang            string `json:"lang"`
	Internet        bool   `json:"internet"`
	RequireApproval bool   `json:"require_approval"`
	AllowBackground bool   `json:"allow_background"`
	ApprovedBy      string `json:"approved_by"`
	ApprovedAt      string `json:"approved_at"`
	UpdatedAt       string `json:"updated_at"`
}

// GetCustomToolTrust loads the stored trust record for name, if any.
func (s *Store) GetCustomToolTrust(name string) (CustomToolTrust, bool, error) {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return CustomToolTrust{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec CustomToolTrust
	var netInt, aprInt, bgInt int
	err := s.db.QueryRow(
		`SELECT name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at
		 FROM assistant_custom_tools WHERE name = ?`,
		clean,
	).Scan(&rec.Name, &rec.ContentSHA256, &rec.Lang, &netInt, &aprInt, &bgInt, &rec.ApprovedBy, &rec.ApprovedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomToolTrust{}, false, nil
	}
	if err != nil {
		return CustomToolTrust{}, false, err
	}
	rec.Internet = netInt != 0
	rec.RequireApproval = aprInt != 0
	rec.AllowBackground = bgInt != 0
	return rec, true, nil
}

// ListCustomToolTrusts returns all stored custom tool trust records keyed by name.
func (s *Store) ListCustomToolTrusts() (map[string]CustomToolTrust, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at
		 FROM assistant_custom_tools ORDER BY name ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]CustomToolTrust)
	for rows.Next() {
		var rec CustomToolTrust
		var netInt, aprInt, bgInt int
		if sErr := rows.Scan(&rec.Name, &rec.ContentSHA256, &rec.Lang, &netInt, &aprInt, &bgInt, &rec.ApprovedBy, &rec.ApprovedAt, &rec.UpdatedAt); sErr != nil {
			return nil, sErr
		}
		rec.Internet = netInt != 0
		rec.RequireApproval = aprInt != 0
		rec.AllowBackground = bgInt != 0
		out[rec.Name] = rec
	}
	return out, rows.Err()
}

// UpsertCustomToolTrust stores or updates the approved digest and permissions for a custom tool.
func (s *Store) UpsertCustomToolTrust(rec CustomToolTrust) error {
	clean := strings.TrimSpace(rec.Name)
	if clean == "" {
		return errors.New("custom tool name is required")
	}
	if strings.TrimSpace(rec.ContentSHA256) == "" {
		return errors.New("content_sha256 is required")
	}
	now := registry.NowISO()
	approvedAt := cmp.Or(strings.TrimSpace(rec.ApprovedAt), now)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_custom_tools(name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
		   content_sha256 = excluded.content_sha256,
		   lang = excluded.lang,
		   internet = excluded.internet,
		   require_approval = excluded.require_approval,
		   allow_background = excluded.allow_background,
		   approved_by = excluded.approved_by,
		   approved_at = excluded.approved_at,
		   updated_at = excluded.updated_at`,
		clean,
		strings.TrimSpace(rec.ContentSHA256),
		cmp.Or(strings.TrimSpace(rec.Lang), "python"),
		boolToInt(rec.Internet),
		boolToInt(rec.RequireApproval),
		boolToInt(rec.AllowBackground),
		cmp.Or(strings.TrimSpace(rec.ApprovedBy), "chat"),
		approvedAt,
		now,
	)
	return err
}

// DeleteCustomToolTrust removes the trust record for name.
func (s *Store) DeleteCustomToolTrust(name string) error {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_custom_tools WHERE name = ?`, clean)
	return err
}
