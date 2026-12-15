package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	TopicStatusOngoing  = "ongoing"
	TopicStatusArchived = "archived"
	TopicStatusDone     = "done"
)

// Topic represents one lightweight conversation thread/topic inside a channel.
type Topic struct {
	ID                 string   `json:"id"`
	ChannelID          string   `json:"channel_id"`
	ContextEpoch       int      `json:"context_epoch"`
	Slug               string   `json:"slug"`
	Title              string   `json:"title"`
	Status             string   `json:"status"`
	GroupKey           string   `json:"group_key,omitempty"`
	Summary            string   `json:"summary,omitempty"`
	Model              string   `json:"model,omitempty"`
	Pinned             bool     `json:"pinned"`
	TitleRefined       bool     `json:"title_refined,omitempty"`
	TitleMsgCount      int      `json:"title_msg_count,omitempty"`
	TitleLocked        bool     `json:"title_locked,omitempty"`
	NeedsUser          bool     `json:"needs_user,omitempty"`
	ApprovalPolicy     string   `json:"approval_policy,omitempty"`
	DeferredUntil      string   `json:"deferred_until,omitempty"`
	ArchiveCheckCount  int      `json:"archive_check_count,omitempty"`
	NextArchiveCheckAt string   `json:"next_archive_check_at,omitempty"`
	ActiveMCPServers   []string `json:"active_mcp_servers,omitempty"`
	ActiveSessions     []string `json:"active_sessions,omitempty"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
	ClosedAt           string   `json:"closed_at,omitempty"`
}

// TopicView enriches Topic with live attention state, counts, and running status for the UI.
type TopicView struct {
	Topic
	AttentionState   string     `json:"attention_state"`
	PendingApprovals int        `json:"pending_approvals,omitempty"`
	QueuedCount      int        `json:"queued_count,omitempty"`
	ActiveTimers     int        `json:"active_timers,omitempty"`
	ActiveRun        *ActiveRun `json:"active_run,omitempty"`
	MessageCount     int        `json:"message_count,omitempty"`
	LastPreview      string     `json:"last_preview,omitempty"`
}

// TopicPatch holds optional updates to a stored Topic.
type TopicPatch struct {
	Title              *string   `json:"title,omitempty"`
	Slug               *string   `json:"slug,omitempty"`
	Status             *string   `json:"status,omitempty"`
	Summary            *string   `json:"summary,omitempty"`
	Model              *string   `json:"model,omitempty"`
	Pinned             *bool     `json:"pinned,omitempty"`
	TitleRefined       *bool     `json:"title_refined,omitempty"`
	TitleMsgCount      *int      `json:"title_msg_count,omitempty"`
	TitleLocked        *bool     `json:"title_locked,omitempty"`
	NeedsUser          *bool     `json:"needs_user,omitempty"`
	ApprovalPolicy     *string   `json:"approval_policy,omitempty"`
	DeferredUntil      *string   `json:"deferred_until,omitempty"`
	ArchiveCheckCount  *int      `json:"archive_check_count,omitempty"`
	NextArchiveCheckAt *string   `json:"next_archive_check_at,omitempty"`
	ActiveMCPServers   *[]string `json:"active_mcp_servers,omitempty"`
	ActiveSessions     *[]string `json:"active_sessions,omitempty"`
	ClosedAt           *string   `json:"closed_at,omitempty"`
}

// TopicBinding links an assistant topic to an external conversation thread or resource.
type TopicBinding struct {
	TopicID     string `json:"topic_id"`
	Provider    string `json:"provider"`
	Account     string `json:"account"`
	ChannelID   string `json:"channel_id"`
	ChannelName string `json:"channel_name,omitempty"`
	ChannelType string `json:"channel_type,omitempty"`
	ThreadTS    string `json:"thread_ts,omitempty"`
	RootTS      string `json:"root_ts,omitempty"`
	LastTS      string `json:"last_ts,omitempty"`
	Subject     string `json:"subject,omitempty"`
	ReadTool    string `json:"read_tool,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

func runKey(channelID, topicID string) string {
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	top := strings.TrimSpace(topicID)
	if top != "" {
		return ch + ":" + top
	}
	return ch
}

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

const topicSelectCols = `id, channel_id, context_epoch, slug, title, status, group_key, summary, model,
	pinned, title_refined, title_msg_count, title_locked, needs_user, approval_policy, deferred_until, archive_check_count, next_archive_check_at, active_mcp_servers, active_sessions, created_at, updated_at, closed_at`

func normalizeStringSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func marshalStringSliceJSON(items []string) string {
	norm := normalizeStringSlice(items)
	if len(norm) == 0 {
		return "[]"
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func normalizeSessionRefs(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		key := strings.ToLower(clean)
		if clean == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
	}
	if len(out) > 8 {
		out = out[len(out)-8:]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func marshalSessionRefsJSON(items []string) string {
	norm := normalizeSessionRefs(items)
	if len(norm) == 0 {
		return "[]"
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func scanTopic(scanner interface{ Scan(...any) error }) (Topic, error) {
	var t Topic
	var pinned, refined, locked, needsUser int
	var activeMCPJSON, activeSessionsJSON string
	if err := scanner.Scan(
		&t.ID, &t.ChannelID, &t.ContextEpoch, &t.Slug, &t.Title, &t.Status, &t.GroupKey, &t.Summary, &t.Model,
		&pinned, &refined, &t.TitleMsgCount, &locked, &needsUser, &t.ApprovalPolicy, &t.DeferredUntil, &t.ArchiveCheckCount, &t.NextArchiveCheckAt, &activeMCPJSON, &activeSessionsJSON, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
	); err != nil {
		return Topic{}, err
	}
	t.Pinned = pinned != 0
	t.TitleRefined = refined != 0
	t.TitleLocked = locked != 0
	t.NeedsUser = needsUser != 0
	if strings.TrimSpace(activeMCPJSON) != "" && activeMCPJSON != "[]" {
		var list []string
		if json.Unmarshal([]byte(activeMCPJSON), &list) == nil {
			t.ActiveMCPServers = normalizeStringSlice(list)
		}
	}
	if strings.TrimSpace(activeSessionsJSON) != "" && activeSessionsJSON != "[]" {
		var list []string
		if json.Unmarshal([]byte(activeSessionsJSON), &list) == nil {
			t.ActiveSessions = normalizeSessionRefs(list)
		}
	}
	return t, nil
}

// CreateTopic inserts a new topic inside (channel_id, context_epoch), deduplicating slug if needed.
func (s *Store) CreateTopic(t Topic) (Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.ID == "" {
		t.ID = randomHexID("top")
	}
	t.ChannelID = cmp.Or(strings.TrimSpace(t.ChannelID), "general")
	t.ContextEpoch = max(t.ContextEpoch, 1)
	t.Title = cmp.Or(strings.TrimSpace(t.Title), "New Topic")
	baseSlug := cmp.Or(sanitizeSlug(t.Slug), makeTopicSlugBase(t.Title))
	t.Status = normalizeTopicStatus(t.Status)
	t.Model = strings.TrimSpace(t.Model)
	now := registry.NowISO()
	t.CreatedAt = cmp.Or(normalizeUTCISO(t.CreatedAt), now)
	t.UpdatedAt = cmp.Or(normalizeUTCISO(t.UpdatedAt), now)
	t.NextArchiveCheckAt = normalizeUTCISO(t.NextArchiveCheckAt)
	t.DeferredUntil = normalizeUTCISO(t.DeferredUntil)
	pinned := 0
	if t.Pinned {
		pinned = 1
	}
	refined := 0
	if t.TitleRefined {
		refined = 1
	}
	locked := 0
	if t.TitleLocked {
		locked = 1
	}
	needsUser := 0
	if t.NeedsUser && t.Status == TopicStatusOngoing {
		needsUser = 1
	}

	slug := baseSlug
	for suffix := 2; suffix <= 99; suffix++ {
		var existing string
		err := s.db.QueryRow(
			`SELECT id FROM assistant_topics WHERE channel_id = ? AND context_epoch = ? AND slug = ?`,
			t.ChannelID, t.ContextEpoch, slug,
		).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return Topic{}, err
		}
		slug = fmt.Sprintf("%s-%d", trimSlugPrefix(baseSlug, 28), suffix)
	}
	t.Slug = slug

	t.GroupKey = truncateText(strings.TrimSpace(t.GroupKey), 160)
	t.ActiveMCPServers = normalizeStringSlice(t.ActiveMCPServers)
	t.ActiveSessions = normalizeSessionRefs(t.ActiveSessions)
	if _, err := s.db.Exec(
		`INSERT INTO assistant_topics(
			id, channel_id, context_epoch, slug, title, status, group_key, summary, model,
			pinned, title_refined, title_msg_count, title_locked, needs_user, approval_policy, deferred_until, archive_check_count, next_archive_check_at, active_mcp_servers, active_sessions, created_at, updated_at, closed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ChannelID, t.ContextEpoch, t.Slug, t.Title, t.Status, t.GroupKey, t.Summary, t.Model,
		pinned, refined, t.TitleMsgCount, locked, needsUser, NormalizeApprovalPolicy(t.ApprovalPolicy), t.DeferredUntil, t.ArchiveCheckCount, t.NextArchiveCheckAt, marshalStringSliceJSON(t.ActiveMCPServers), marshalSessionRefsJSON(t.ActiveSessions), t.CreatedAt, t.UpdatedAt, t.ClosedAt,
	); err != nil {
		return Topic{}, err
	}
	return t, nil
}

func normalizeTopicStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TopicStatusArchived:
		return TopicStatusArchived
	case TopicStatusDone:
		return TopicStatusDone
	default:
		return TopicStatusOngoing
	}
}

// GetTopic fetches a topic by ID.
func (s *Store) GetTopic(id string) (*Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := scanTopic(s.db.QueryRow(
		`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("topic %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetTopicBySlug fetches a topic by slug within (channelID, epoch).
func (s *Store) GetTopicBySlug(channelID string, epoch int, slug string) (*Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := scanTopic(s.db.QueryRow(
		`SELECT `+topicSelectCols+` FROM assistant_topics WHERE channel_id = ? AND context_epoch = ? AND slug = ?`,
		cmp.Or(strings.TrimSpace(channelID), "general"), max(epoch, 1), strings.ToLower(strings.TrimSpace(slug)),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListTopics lists topics in (channelID, epoch) ordered by pinned DESC, updated_at DESC.
func (s *Store) ListTopics(channelID string, epoch int, includeArchived bool) ([]Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query := `SELECT ` + topicSelectCols + ` FROM assistant_topics WHERE channel_id = ? AND context_epoch = ?`
	args := []any{cmp.Or(strings.TrimSpace(channelID), "general"), max(epoch, 1)}
	if !includeArchived {
		query += ` AND status = 'ongoing'`
	}
	query += ` ORDER BY pinned DESC, updated_at DESC, created_at DESC, rowid DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, err := scanTopic(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) applyTopicSlugPatchLocked(cur *Topic, requestedSlug, now string) {
	baseSlug := sanitizeSlug(requestedSlug)
	if baseSlug == "" || baseSlug == cur.Slug {
		return
	}
	candidate := baseSlug
	found := false
	for suffix := 2; suffix <= 99; suffix++ {
		var existing string
		err := s.db.QueryRow(
			`SELECT id FROM assistant_topics WHERE channel_id = ? AND context_epoch = ? AND slug = ? AND id != ?`,
			cur.ChannelID, cur.ContextEpoch, candidate, cur.ID,
		).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			found = true
			break
		}
		if err != nil {
			return
		}
		candidate = fmt.Sprintf("%s-%d", trimSlugPrefix(baseSlug, 28), suffix)
	}
	if !found || candidate == cur.Slug {
		return
	}
	oldSlug := cur.Slug
	cur.Slug = candidate
	if oldSlug != "" {
		_, _ = s.db.Exec(
			`INSERT OR REPLACE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			cur.ChannelID, cur.ContextEpoch, oldSlug, cur.ID, now,
		)
	}
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func applyTopicPatchFields(cur *Topic, patch TopicPatch, now string) {
	if patch.Title != nil {
		if clean := strings.TrimSpace(*patch.Title); clean != "" {
			cur.Title = clean
		}
	}
	if patch.Status != nil {
		nextStatus := normalizeTopicStatus(*patch.Status)
		cur.Status = nextStatus
		if nextStatus == TopicStatusOngoing {
			cur.ClosedAt = ""
			cur.ArchiveCheckCount = 0
			cur.NextArchiveCheckAt = ""
		} else {
			cur.NeedsUser = false
			if cur.ClosedAt == "" {
				cur.ClosedAt = now
			}
		}
	}
	if patch.Summary != nil {
		cur.Summary = strings.TrimSpace(*patch.Summary)
	}
	if patch.Pinned != nil {
		cur.Pinned = *patch.Pinned
	}
	if patch.NeedsUser != nil {
		cur.NeedsUser = *patch.NeedsUser && cur.Status == TopicStatusOngoing
		if *patch.NeedsUser {
			cur.DeferredUntil = ""
		}
	}
	if patch.DeferredUntil != nil {
		cur.DeferredUntil = normalizeUTCISO(*patch.DeferredUntil)
	}
	if cur.Status != TopicStatusOngoing {
		cur.DeferredUntil = ""
	}
	applyTopicMetaPatchFields(cur, patch)
	if patch.Title != nil || patch.Slug != nil || patch.Status != nil || patch.Summary != nil || patch.Pinned != nil || patch.ClosedAt != nil {
		cur.UpdatedAt = now
	}
}

func applyTopicMetaPatchFields(cur *Topic, patch TopicPatch) {
	if patch.Model != nil {
		cur.Model = strings.TrimSpace(*patch.Model)
	}
	if patch.ApprovalPolicy != nil {
		cur.ApprovalPolicy = NormalizeApprovalPolicy(*patch.ApprovalPolicy)
	}
	if patch.TitleRefined != nil {
		cur.TitleRefined = *patch.TitleRefined
	}
	if patch.TitleMsgCount != nil {
		cur.TitleMsgCount = max(*patch.TitleMsgCount, 0)
	}
	if patch.TitleLocked != nil {
		cur.TitleLocked = *patch.TitleLocked
	}
	if patch.ArchiveCheckCount != nil {
		cur.ArchiveCheckCount = max(*patch.ArchiveCheckCount, 0)
	}
	if patch.NextArchiveCheckAt != nil {
		cur.NextArchiveCheckAt = normalizeUTCISO(*patch.NextArchiveCheckAt)
	}
	if patch.ActiveMCPServers != nil {
		cur.ActiveMCPServers = normalizeStringSlice(*patch.ActiveMCPServers)
	}
	if patch.ActiveSessions != nil {
		cur.ActiveSessions = normalizeSessionRefs(*patch.ActiveSessions)
	}
	if patch.ClosedAt != nil {
		cur.ClosedAt = strings.TrimSpace(*patch.ClosedAt)
	}
}

// UpdateTopic applies partial updates to a topic row, automatically aliasing replaced slugs.
func (s *Store) UpdateTopic(id string, patch TopicPatch) (Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := scanTopic(s.db.QueryRow(
		`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, newErr(fmt.Sprintf("topic %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, err
	}
	now := registry.NowISO()
	if patch.Slug != nil {
		s.applyTopicSlugPatchLocked(&cur, *patch.Slug, now)
	}
	applyTopicPatchFields(&cur, patch, now)
	pinned := 0
	if cur.Pinned {
		pinned = 1
	}
	refined := 0
	if cur.TitleRefined {
		refined = 1
	}
	locked := 0
	if cur.TitleLocked {
		locked = 1
	}
	needsUser := 0
	if cur.NeedsUser && cur.Status == TopicStatusOngoing {
		needsUser = 1
	}
	if _, err := s.db.Exec(
		`UPDATE assistant_topics SET
			slug = ?, title = ?, status = ?, summary = ?, model = ?,
			pinned = ?, title_refined = ?, title_msg_count = ?, title_locked = ?, needs_user = ?, approval_policy = ?, deferred_until = ?,
			archive_check_count = ?, next_archive_check_at = ?, active_mcp_servers = ?, active_sessions = ?,
			updated_at = ?, closed_at = ?
		 WHERE id = ?`,
		cur.Slug, cur.Title, cur.Status, cur.Summary, cur.Model,
		pinned, refined, cur.TitleMsgCount, locked, needsUser, cur.ApprovalPolicy, cur.DeferredUntil,
		cur.ArchiveCheckCount, cur.NextArchiveCheckAt, marshalStringSliceJSON(cur.ActiveMCPServers), marshalSessionRefsJSON(cur.ActiveSessions),
		cur.UpdatedAt, cur.ClosedAt, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	return cur, nil
}

// CountTopicDialogMessages returns the count of user/assistant messages inside (channelID, topicID).
func (s *Store) CountTopicDialogMessages(channelID, topicID string) (int, error) {
	cleanTop := strings.TrimSpace(topicID)
	if cleanTop == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var cnt int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_messages WHERE channel_id = ? AND topic_id = ? AND role IN ('user', 'assistant')`,
		cmp.Or(strings.TrimSpace(channelID), "general"), cleanTop,
	).Scan(&cnt)
	return cnt, err
}

// TouchTopic bumps updated_at, resets archive backoff, optionally updates summary, and reopens archived/done topics when reopen is true.
func (s *Store) TouchTopic(id, summary string, reopen bool) error {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	cleanSummary := strings.TrimSpace(summary)
	if reopen {
		_, err := s.db.Exec(
			`UPDATE assistant_topics SET
				status = 'ongoing',
				closed_at = '',
				deferred_until = '',
				archive_check_count = 0,
				next_archive_check_at = '',
				summary = CASE WHEN ? != '' THEN ? ELSE summary END,
				updated_at = ?
			 WHERE id = ?`,
			cleanSummary, cleanSummary, now, cleanID,
		)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_topics SET
			deferred_until = '',
			archive_check_count = 0,
			next_archive_check_at = '',
			summary = CASE WHEN ? != '' THEN ? ELSE summary END,
			updated_at = ?
		 WHERE id = ?`,
		cleanSummary, cleanSummary, now, cleanID,
	)
	return err
}

// FindAutoArchiveCandidates returns unpinned ongoing topics idle since idleCutoffISO whose next_archive_check_at is due.
func (s *Store) FindAutoArchiveCandidates(nowISO, idleCutoffISO string, limit int) ([]Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.db.Query(
		`SELECT `+topicSelectCols+`
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.status = 'ongoing'
		   AND t.pinned = 0
		   AND t.updated_at <= ?
		   AND (t.next_archive_check_at = '' OR t.next_archive_check_at <= ?)
		 ORDER BY t.updated_at ASC
		 LIMIT ?`,
		normalizeUTCISO(idleCutoffISO), normalizeUTCISO(nowISO), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, err := scanTopic(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListNeedsUserTopics returns ongoing topics marked needs_user=1 inside active channel epochs (excluding actively deferred topics).
func (s *Store) ListNeedsUserTopics(channelID string, limit int) ([]Topic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	nowISO := registry.NowISO()
	query := `SELECT ` + topicSelectCols + `
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.needs_user = 1
		   AND (t.deferred_until = '' OR t.deferred_until <= ?)`
	args := []any{nowISO}
	if cleanCh := strings.TrimSpace(channelID); cleanCh != "" {
		query += ` AND t.channel_id = ?`
		args = append(args, cleanCh)
	}
	query += ` ORDER BY t.updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, err := scanTopic(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ChannelAttentionCounts returns pending approvals plus ongoing needs_user topics per channel.
func (s *Store) ChannelAttentionCounts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, byChannel := s.channelAttentionCountsLocked()
	return byChannel
}

func (s *Store) scanChannelCountsLocked(query string) (int, map[string]int) {
	counts := make(map[string]int)
	rows, err := s.db.Query(query)
	if err != nil {
		return 0, counts
	}
	defer func() { _ = rows.Close() }()
	total := 0
	for rows.Next() {
		var chID string
		var cnt int
		if rows.Scan(&chID, &cnt) == nil && chID != "" && cnt > 0 {
			counts[chID] += cnt
			total += cnt
		}
	}
	_ = rows.Err()
	return total, counts
}

func (s *Store) channelAttentionCountsLocked() (int, map[string]int) {
	_, byChannel := s.scanChannelCountsLocked(`SELECT channel_id, COUNT(*) FROM assistant_approvals WHERE ` + activePendingApprovalWhere + ` GROUP BY channel_id`)
	totalNeeds, needsByCh := s.scanChannelCountsLocked(
		`SELECT t.channel_id, COUNT(*)
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.needs_user = 1
		   AND NOT EXISTS (SELECT 1 FROM assistant_approvals a WHERE a.topic_id = t.id AND a.status = 'pending')
		 GROUP BY t.channel_id`,
	)
	for chID, cnt := range needsByCh {
		byChannel[chID] += cnt
	}
	return totalNeeds, byChannel
}

func (s *Store) queryMessagesRawLocked(query string, args []any) ([]rawScannedMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var rev []rawScannedMessage
	for rows.Next() {
		raw, err := scanMessageRaw(rows)
		if err != nil {
			return nil, err
		}
		rev = append(rev, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rev, nil
}

func decodeReversedMessages(rev []rawScannedMessage) []Message {
	if len(rev) == 0 {
		return nil
	}
	out := make([]Message, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i].decode()
	}
	return out
}

// ListMessagesByTopic returns chronological messages for a channel, optionally filtered to topicID.
func (s *Store) ListMessagesByTopic(channelID, topicID string, limit int) ([]Message, error) {
	return s.ListMessagesByTopicWithOptions(channelID, topicID, limit, false)
}

// ListMessagesByTopicWithOptions returns chronological messages for a channel, optionally filtering out done/archived topics when browsing All messages.
func (s *Store) ListMessagesByTopicWithOptions(channelID, topicID string, limit int, excludeClosedTopics bool) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + messageSelectCols + ` FROM assistant_messages WHERE channel_id = ?`
	args := []any{channelID}
	if cleanTopic := strings.TrimSpace(topicID); cleanTopic != "" {
		query += ` AND topic_id = ?`
		args = append(args, cleanTopic)
	} else {
		query += ` AND source != 'split'`
		if excludeClosedTopics {
			query += ` AND (topic_id = '' OR NOT EXISTS (SELECT 1 FROM assistant_topics t WHERE t.id = assistant_messages.topic_id AND t.status IN ('done', 'archived')))`
		}
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rev, err := s.queryMessagesRawLocked(query, args)
	if err != nil {
		return nil, err
	}
	return decodeReversedMessages(rev), nil
}

// ListTopicContextMessages returns unobserved messages for (channel_id, context_epoch), optionally scoped to topicID.
func (s *Store) ListTopicContextMessages(channelID string, epoch int, topicID string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 40
	}
	query := `SELECT ` + messageSelectCols + ` FROM assistant_messages WHERE channel_id = ? AND context_epoch = ? AND observed = 0`
	args := []any{channelID, max(epoch, 1)}
	if cleanTopic := strings.TrimSpace(topicID); cleanTopic != "" {
		query += ` AND topic_id = ?`
		args = append(args, cleanTopic)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rev, err := s.queryMessagesRawLocked(query, args)
	if err != nil {
		return nil, err
	}
	return decodeReversedMessages(rev), nil
}

// GetMessageByID loads a single message by ID.
func (s *Store) GetMessageByID(id int64) (*Message, error) {
	if id <= 0 {
		return nil, newErr("message id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := scanMessage(s.db.QueryRow(`SELECT `+messageSelectCols+` FROM assistant_messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("message %d not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// FindMessageByExternalID finds an ingested or mirrored message by (source, external_id).
func (s *Store) FindMessageByExternalID(source, externalID string) (*Message, error) {
	cleanSource := strings.TrimSpace(source)
	cleanExt := strings.TrimSpace(externalID)
	if cleanSource == "" || cleanExt == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := scanMessage(s.db.QueryRow(
		`SELECT `+messageSelectCols+` FROM assistant_messages WHERE source = ? AND external_id = ? AND external_id != '' LIMIT 1`,
		cleanSource, cleanExt,
	))
	if err == nil {
		return &m, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var msgID int64
	refErr := s.db.QueryRow(
		`SELECT message_id FROM assistant_external_message_refs WHERE source = ? AND external_id = ? LIMIT 1`,
		cleanSource, cleanExt,
	).Scan(&msgID)
	if errors.Is(refErr, sql.ErrNoRows) {
		return nil, nil
	}
	if refErr != nil {
		return nil, refErr
	}
	linked, lErr := scanMessage(s.db.QueryRow(`SELECT `+messageSelectCols+` FROM assistant_messages WHERE id = ?`, msgID))
	if errors.Is(lErr, sql.ErrNoRows) {
		return nil, nil
	}
	if lErr != nil {
		return nil, lErr
	}
	return &linked, nil
}

// SetMessageTopic sets topic_id on a single message row.
func (s *Store) SetMessageTopic(msgID int64, topicID string) error {
	if msgID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanTopic := strings.TrimSpace(topicID)
	if _, err := s.db.Exec(`UPDATE assistant_messages SET topic_id = ? WHERE id = ?`, cleanTopic, msgID); err != nil {
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_sandbox_files SET topic_id = ?
		 WHERE file_id != '' AND file_id IN (SELECT id FROM assistant_files WHERE message_id = ?)`,
		cleanTopic, msgID,
	)
	return err
}

// MoveMessageToTopic updates topic_id (and channel_id/context_epoch if cross-channel) on msgID and any directly linked assistant replies/approvals.
func (s *Store) MoveMessageToTopic(msgID int64, newTopicID string) error {
	if msgID <= 0 {
		return newErr("invalid message id", http.StatusBadRequest)
	}
	cleanTopic := strings.TrimSpace(newTopicID)
	if cleanTopic == "" {
		return newErr("target topic id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	dst, err := scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, cleanTopic))
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(fmt.Sprintf("target topic %q not found", cleanTopic), http.StatusNotFound)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_messages SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE id = ? OR reply_to_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_widget_actions SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_external_message_refs SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE OR IGNORE assistant_sandbox_files SET topic_id = ?, channel_id = ?
		 WHERE file_id != '' AND file_id IN (
		   SELECT id FROM assistant_files
		   WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)
		 )`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_sandbox_files SET topic_id = ?
		 WHERE file_id != '' AND channel_id = ? AND file_id IN (
		   SELECT id FROM assistant_files
		   WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)
		 )`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// ListUnobservedTopicMessages returns unobserved user/assistant messages for a specific topic.
func (s *Store) ListUnobservedTopicMessages(channelID, topicID string, limit int) ([]Message, error) {
	return s.listUnobservedWhere(strings.TrimSpace(channelID), strings.TrimSpace(topicID), limit)
}

func (s *Store) listUnobservedWhere(channelID, topicID string, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 200
	}
	query := `SELECT ` + messageSelectCols + `
	 FROM assistant_messages
	 WHERE observed = 0 AND role IN ('user', 'assistant')`
	var args []any
	if channelID != "" {
		query += " AND channel_id = ?"
		args = append(args, channelID)
	}
	if topicID != "" {
		query += " AND topic_id = ?"
		args = append(args, topicID)
	}
	query += " ORDER BY id ASC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkMessageIDsObserved marks an explicit set of message IDs as observed.
func (s *Store) MarkMessageIDsObserved(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, err := tx.Exec(`UPDATE assistant_messages SET observed = 1 WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// EnqueueInboxTopic inserts an event into assistant_inbox with optional topicID scoping.
func (s *Store) EnqueueInboxTopic(channelID, topicID, source, dedupeKey string, payload any, modelOverride string) (InboxEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dedupeKey == "" {
		dedupeKey = randomHexID("ev")
	}
	rawPayload := "{}"
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return InboxEvent{}, false, err
		}
		rawPayload = string(b)
	}
	now := registry.NowISO()
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	top := strings.TrimSpace(topicID)
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO assistant_inbox(channel_id, topic_id, source, dedupe_key, payload_json, model_override, status, error, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 'queued', '', ?, ?)`,
		ch, top, source, dedupeKey, rawPayload, strings.TrimSpace(modelOverride), now, now,
	)
	if err != nil {
		return InboxEvent{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return InboxEvent{}, false, nil
	}
	id, _ := res.LastInsertId()
	return InboxEvent{
		ID:            id,
		ChannelID:     ch,
		TopicID:       top,
		Source:        source,
		DedupeKey:     dedupeKey,
		PayloadJSON:   rawPayload,
		ModelOverride: strings.TrimSpace(modelOverride),
		Status:        "queued",
		CreatedAt:     now,
		UpdatedAt:     now,
	}, true, nil
}

// RequeueInboxWithTopic assigns topicID and returns a running inbox event back to queued when its target topic is busy.
func (s *Store) RequeueInboxWithTopic(id int64, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET topic_id = ?, status = 'queued', updated_at = ? WHERE id = ?`,
		strings.TrimSpace(topicID), registry.NowISO(), id,
	)
	return err
}

// SetInboxTopic updates topic_id on an inbox event without changing status.
func (s *Store) SetInboxTopic(id int64, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET topic_id = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(topicID), registry.NowISO(), id,
	)
	return err
}

func (s *Store) topicCountsByQuery(query, channelID string) map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int)
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(query, strings.TrimSpace(channelID))
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid string
		var cnt int
		if err := rows.Scan(&tid, &cnt); err == nil {
			out[tid] = cnt
		}
	}
	_ = rows.Err()
	return out
}

// CountQueuedInboxByTopic returns queued inbox counts keyed by topic_id for channelID.
func (s *Store) CountQueuedInboxByTopic(channelID string) map[string]int {
	return s.topicCountsByQuery(`SELECT topic_id, COUNT(*) FROM assistant_inbox WHERE channel_id = ? AND status = 'queued' GROUP BY topic_id`, channelID)
}

// ListQueuedTopicChatInbox returns queued interactive chat inbox events for (channelID, topicID) in FIFO order.
func (s *Store) ListQueuedTopicChatInbox(channelID, topicID string) ([]InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	if cleanTop == "" {
		return nil, nil
	}
	rows, err := s.db.Query(
		`SELECT `+inboxSelectCols+`
		 FROM assistant_inbox
		 WHERE channel_id = ? AND topic_id = ? AND source = 'chat' AND status = 'queued'
		 ORDER BY id ASC`,
		cleanCh, cleanTop,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []InboxEvent
	for rows.Next() {
		ev, scanErr := scanInboxEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// CancelTopicQueuedInbox cancels queued inbox items for channelID (or only topicID when non-empty).
func (s *Store) CancelTopicQueuedInbox(channelID, topicID, reason string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	var res sql.Result
	var err error
	if cleanTop != "" {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND topic_id = ? AND status = 'queued'`,
			reason, registry.NowISO(), cleanCh, cleanTop,
		)
	} else {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND status = 'queued'`,
			reason, registry.NowISO(), cleanCh,
		)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// PendingApprovalsByTopic returns pending approval counts keyed by topic_id for channelID.
func (s *Store) PendingApprovalsByTopic(channelID string) map[string]int {
	return s.topicCountsByQuery(`SELECT topic_id, COUNT(*) FROM assistant_approvals WHERE channel_id = ? AND status = 'pending' GROUP BY topic_id`, channelID)
}

// TopicMessageStats returns message counts and latest content preview per topic_id in (channelID, epoch).
func (s *Store) TopicMessageStats(channelID string, epoch int) (counts map[string]int, previews map[string]string) {
	counts = make(map[string]int)
	previews = make(map[string]string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return counts, previews
	}
	maxIDs := s.queryTopicMaxIDsLocked(channelID, epoch, counts)
	for tid, mid := range maxIDs {
		var content string
		if err := s.db.QueryRow(`SELECT content FROM assistant_messages WHERE id = ?`, mid).Scan(&content); err == nil {
			previews[tid] = truncateText(strings.Join(strings.Fields(stripUntrustedEventFence(content)), " "), 120)
		}
	}
	return counts, previews
}

func (s *Store) queryTopicMaxIDsLocked(channelID string, epoch int, counts map[string]int) map[string]int64 {
	maxIDs := make(map[string]int64)
	rows, err := s.db.Query(
		`SELECT topic_id, COUNT(*), MAX(id) FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND topic_id != ''
		 GROUP BY topic_id`,
		strings.TrimSpace(channelID), max(epoch, 1),
	)
	if err != nil {
		return maxIDs
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid string
		var cnt int
		var maxID int64
		if err := rows.Scan(&tid, &cnt, &maxID); err == nil {
			counts[tid] = cnt
			maxIDs[tid] = maxID
		}
	}
	_ = rows.Err()
	return maxIDs
}

// FindTopicByMessageSubstring returns the most recent topic_id in (channelID, epoch) containing needle.
func (s *Store) FindTopicByMessageSubstring(channelID string, epoch int, needle string) string {
	cleanNeedle := strings.TrimSpace(needle)
	if cleanNeedle == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var tid string
	_ = s.db.QueryRow(
		`SELECT topic_id FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND topic_id != '' AND instr(content, ?) > 0
		 ORDER BY id DESC LIMIT 1`,
		strings.TrimSpace(channelID), epoch, cleanNeedle,
	).Scan(&tid)
	return strings.TrimSpace(tid)
}

// GetActiveTopicFrontierGrant returns an active grant for (channelID, topicID), checking channel-wide fallback when needed.
func (s *Store) GetActiveTopicFrontierGrant(channelID, topicID string, epoch int, now time.Time) (*FrontierGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	effEpoch := max(epoch, 1)

	lookup := func(tid string) (*FrontierGrant, error) {
		var g FrontierGrant
		err := s.db.QueryRow(
			`SELECT channel_id, topic_id, context_epoch, topic_summary, turns_used, max_turns,
			        cost_usd, max_cost_usd, expires_at, created_at, updated_at
			 FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`,
			cleanCh, tid,
		).Scan(
			&g.ChannelID, &g.TopicID, &g.ContextEpoch, &g.TopicSummary, &g.TurnsUsed, &g.MaxTurns,
			&g.CostUSD, &g.MaxCostUSD, &g.ExpiresAt, &g.CreatedAt, &g.UpdatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if g.ContextEpoch != effEpoch || g.TurnsUsed >= g.MaxTurns || g.CostUSD >= g.MaxCostUSD {
			return nil, nil
		}
		exp, pErr := time.Parse(time.RFC3339, g.ExpiresAt)
		if pErr == nil && now.UTC().Before(exp.UTC()) {
			return &g, nil
		}
		return nil, nil
	}

	if cleanTop != "" {
		if g, err := lookup(cleanTop); err != nil || g != nil {
			return g, err
		}
		return lookup("")
	}
	if g, err := lookup(""); err != nil || g != nil {
		return g, err
	}
	var latestTopicID string
	if err := s.db.QueryRow(
		`SELECT topic_id FROM assistant_messages WHERE channel_id = ? AND context_epoch = ? AND topic_id != '' ORDER BY id DESC LIMIT 1`,
		cleanCh, effEpoch,
	).Scan(&latestTopicID); err == nil && latestTopicID != "" {
		return lookup(latestTopicID)
	}
	return nil, nil
}

// RecordTopicFrontierGrantUsage increments turns_used and cost_usd for (channelID, topicID) or channel-wide fallback.
func (s *Store) RecordTopicFrontierGrantUsage(channelID, topicID string, addCostUSD float64, newExpiresAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	now := registry.NowISO()
	exp := normalizeUTCISO(newExpiresAt)
	res, err := s.db.Exec(
		`UPDATE assistant_frontier_grants
		 SET turns_used = turns_used + 1,
		     cost_usd = cost_usd + ?,
		     expires_at = CASE WHEN ? != '' THEN ? ELSE expires_at END,
		     updated_at = ?
		 WHERE channel_id = ? AND topic_id = ?`,
		max(addCostUSD, 0.0), exp, exp, now, cleanCh, cleanTop,
	)
	if err != nil || cleanTop == "" {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.Exec(
			`UPDATE assistant_frontier_grants
			 SET turns_used = turns_used + 1,
			     cost_usd = cost_usd + ?,
			     expires_at = CASE WHEN ? != '' THEN ? ELSE expires_at END,
			     updated_at = ?
			 WHERE channel_id = ? AND topic_id = ''`,
			max(addCostUSD, 0.0), exp, exp, now, cleanCh,
		)
	}
	return err
}

// DeleteTopicFrontierGrant removes a specific topic's grant (or all grants for channelID when topicID is empty).
func (s *Store) DeleteTopicFrontierGrant(channelID, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	if cleanTop != "" {
		_, err := s.db.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, cleanCh, cleanTop)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`, cleanCh)
	return err
}

func isAuthGrantExpired(g AuthGrant, epoch int, now time.Time) bool {
	if g.ContextEpoch != epoch || g.Scope != AuthGrantScopeDomain || strings.TrimSpace(g.Domain) == "" || g.Domain == "host" {
		return true
	}
	switch g.Mode {
	case AuthGrantModeTTL15m, AuthGrantModeTTL30m, AuthGrantModeTTL2h:
		exp, err := time.Parse(time.RFC3339, g.ExpiresAt)
		return err != nil || !now.Before(exp)
	case AuthGrantModeTopic:
		return strings.TrimSpace(g.TopicID) == ""
	case AuthGrantModeSession:
		return strings.TrimSpace(g.TopicID) != ""
	default:
		return true
	}
}

func scanAuthGrant(row interface{ Scan(...any) error }) (AuthGrant, error) {
	var g AuthGrant
	err := row.Scan(
		&g.ChannelID, &g.TopicID, &g.Domain, &g.ContextEpoch, &g.Mode, &g.Scope,
		&g.Purpose, &g.ApprovalID, &g.GrantedBy, &g.ExpiresAt, &g.CreatedAt, &g.UpdatedAt,
	)
	return g, err
}

// UpsertAuthGrant stores or refreshes a domain-scoped authorization grant.
func (s *Store) UpsertAuthGrant(g AuthGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	dom := strings.ToLower(strings.TrimSpace(g.Domain))
	if dom == "" || dom == "host" {
		return newErr("grant domain must be a non-host HITL domain", http.StatusBadRequest)
	}
	now := registry.NowISO()
	chID := cmp.Or(strings.TrimSpace(g.ChannelID), "general")
	topID := strings.TrimSpace(g.TopicID)
	scope := cmp.Or(strings.TrimSpace(g.Scope), AuthGrantScopeDomain)
	_, err := s.db.Exec(
		`INSERT INTO assistant_auth_grants(
			channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, topic_id, domain) DO UPDATE SET
			context_epoch = excluded.context_epoch,
			mode = excluded.mode,
			scope = excluded.scope,
			purpose = excluded.purpose,
			approval_id = excluded.approval_id,
			granted_by = excluded.granted_by,
			expires_at = excluded.expires_at,
			updated_at = excluded.updated_at`,
		chID, topID, dom, g.ContextEpoch, strings.TrimSpace(g.Mode), scope, strings.TrimSpace(g.Purpose),
		strings.TrimSpace(g.ApprovalID), strings.TrimSpace(g.GrantedBy), normalizeUTCISO(g.ExpiresAt), now, now,
	)
	return err
}

// GetActiveAuthGrant checks topic-scoped then channel-wide domain grants for (channelID, topicID, domain, epoch) at now,
// pruning and returning any expired grants in expiredOut so callers can emit termination events.
func (s *Store) GetActiveAuthGrant(channelID, topicID, domain string, epoch int, now time.Time) (active *AuthGrant, expiredOut []AuthGrant, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, errors.New("assistant store is closed")
	}
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	if cleanDom == "" || cleanDom == "host" {
		return nil, nil, nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	keys := []string{""}
	if cleanTop != "" {
		keys = []string{cleanTop, ""}
	}
	for _, k := range keys {
		row := s.db.QueryRow(
			`SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
			 FROM assistant_auth_grants
			 WHERE channel_id = ? AND topic_id = ? AND domain = ?`,
			cleanCh, k, cleanDom,
		)
		g, qErr := scanAuthGrant(row)
		if errors.Is(qErr, sql.ErrNoRows) {
			continue
		}
		if qErr != nil {
			return nil, expiredOut, qErr
		}
		if isAuthGrantExpired(g, epoch, now) {
			_, _ = s.db.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ? AND domain = ?`, cleanCh, k, cleanDom)
			expiredOut = append(expiredOut, g)
			continue
		}
		return &g, expiredOut, nil
	}
	return nil, expiredOut, nil
}

// ListChannelAuthGrants returns currently valid grants for channelID at epoch, deleting any expired rows.
func (s *Store) ListChannelAuthGrants(channelID string, epoch int, now time.Time) (active, expiredOut []AuthGrant, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	rows, qErr := s.db.Query(
		`SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		 FROM assistant_auth_grants
		 WHERE channel_id = ?`,
		cleanCh,
	)
	if qErr != nil {
		return nil, nil, qErr
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		g, sErr := scanAuthGrant(rows)
		if sErr != nil {
			return nil, expiredOut, sErr
		}
		if isAuthGrantExpired(g, epoch, now) {
			expiredOut = append(expiredOut, g)
		} else {
			active = append(active, g)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, expiredOut, rErr
	}
	for _, ex := range expiredOut {
		_, _ = s.db.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ? AND domain = ?`, ex.ChannelID, ex.TopicID, ex.Domain)
	}
	return active, expiredOut, nil
}

// DeleteAuthGrant removes domain grant(s) for (channelID, topicID, domain) and returns the removed rows.
// When domain is empty, all grants matching (channelID, topicID) are removed.
func (s *Store) DeleteAuthGrant(channelID, topicID, domain string) ([]AuthGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	query := `SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		 FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`
	args := []any{cleanCh, cleanTop}
	if cleanDom != "" {
		query += ` AND domain = ?`
		args = append(args, cleanDom)
	}
	removed, err := queryAuthGrants(s.db, query, args...)
	if err != nil || len(removed) == 0 {
		return nil, err
	}
	delQuery := `DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`
	if cleanDom != "" {
		delQuery += ` AND domain = ?`
	}
	if _, err := s.db.Exec(delQuery, args...); err != nil {
		return nil, err
	}
	return removed, nil
}

func queryAuthGrants(db *sql.DB, query string, args ...any) ([]AuthGrant, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AuthGrant
	for rows.Next() {
		g, sErr := scanAuthGrant(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// CancelPendingTopicApprovalsByTool cancels pending approvals for toolName in (channelID, topicID), or channel-wide when topicID is empty.
func (s *Store) CancelPendingTopicApprovalsByTool(channelID, topicID, toolName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	cleanTool := strings.TrimSpace(toolName)
	now := registry.NowISO()
	if cleanTop != "" {
		_, err := s.db.Exec(
			`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ?
			 WHERE channel_id = ? AND topic_id = ? AND tool_name = ? AND status = 'pending'`,
			now, cleanCh, cleanTop, cleanTool,
		)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ?
		 WHERE channel_id = ? AND tool_name = ? AND status = 'pending'`,
		now, cleanCh, cleanTool,
	)
	return err
}

// RecordExternalMessageRef maps an external mirrored message (e.g. a Discord bot chunk ID) back to an assistant message & topic.
func (s *Store) RecordExternalMessageRef(source, externalID string, messageID int64, channelID, topicID string) error {
	return s.RecordExternalMessageRefWithMeta(ExternalMessageRef{
		Source:     source,
		ExternalID: externalID,
		MessageID:  messageID,
		ChannelID:  channelID,
		TopicID:    topicID,
	})
}

// UpdateMessageWidgets overwrites widgets_json for a stored message.
func (s *Store) UpdateMessageWidgets(msgID int64, widgets []WidgetPayload) error {
	if msgID <= 0 {
		return nil
	}
	var wJSON string
	if len(widgets) > 0 {
		raw, err := json.Marshal(widgets)
		if err != nil {
			return err
		}
		wJSON = string(raw)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`UPDATE assistant_messages SET widgets_json = ? WHERE id = ?`, wJSON, msgID)
	return err
}

// ListTopicAliases returns merged alias_slug -> topic_id mappings for (channelID, epoch).
func (s *Store) ListTopicAliases(channelID string, epoch int) map[string]string {
	out := make(map[string]string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(
		`SELECT alias_slug, topic_id FROM assistant_topic_aliases WHERE channel_id = ? AND context_epoch = ?`,
		cmp.Or(strings.TrimSpace(channelID), "general"), max(epoch, 1),
	)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var slug, tid string
		if rows.Scan(&slug, &tid) == nil && slug != "" && tid != "" {
			out[slug] = tid
		}
	}
	_ = rows.Err()
	return out
}

func loadMergeTopicPairTx(tx *sql.Tx, srcID, dstID string) (src, dst Topic, err error) {
	src, err = scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, srcID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, Topic{}, newErr(fmt.Sprintf("source topic %q not found", srcID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, Topic{}, err
	}
	dst, err = scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, dstID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, Topic{}, newErr(fmt.Sprintf("target topic %q not found", dstID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, Topic{}, err
	}
	return src, dst, nil
}

func applyMergedTopicFields(src Topic, dst *Topic, now string) {
	dst.Pinned = dst.Pinned || src.Pinned
	if dst.Status != TopicStatusOngoing && src.Status == TopicStatusOngoing {
		dst.Status = TopicStatusOngoing
		dst.ClosedAt = ""
	}
	dst.NeedsUser = (dst.NeedsUser || src.NeedsUser) && dst.Status == TopicStatusOngoing
	if dst.Model == "" && src.Model != "" {
		dst.Model = src.Model
	}
	dst.UpdatedAt = max(dst.UpdatedAt, src.UpdatedAt, now)
	dst.ArchiveCheckCount = 0
	dst.NextArchiveCheckAt = ""
	dst.ActiveMCPServers = normalizeStringSlice(append(append([]string(nil), dst.ActiveMCPServers...), src.ActiveMCPServers...))
	dst.ActiveSessions = normalizeSessionRefs(append(append([]string(nil), dst.ActiveSessions...), src.ActiveSessions...))
}

func migrateSandboxFilesTx(tx *sql.Tx, srcChannelID, dstChannelID, srcTopicID, dstTopicID string) error {
	if srcChannelID == dstChannelID {
		_, err := tx.Exec(`UPDATE assistant_sandbox_files SET topic_id = ? WHERE topic_id = ?`, dstTopicID, srcTopicID)
		return err
	}
	if _, err := tx.Exec(
		`UPDATE OR IGNORE assistant_sandbox_files SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		dstTopicID, dstChannelID, srcTopicID,
	); err != nil {
		return err
	}
	_, err := tx.Exec(
		`DELETE FROM assistant_sandbox_files WHERE topic_id = ? AND channel_id = ?`,
		srcTopicID, srcChannelID,
	)
	return err
}

func readTopicAliasesTx(tx *sql.Tx, topicID string) ([]string, error) {
	rows, err := tx.Query(`SELECT alias_slug FROM assistant_topic_aliases WHERE topic_id = ?`, topicID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var aliases []string
	for rows.Next() {
		var alias string
		if sErr := rows.Scan(&alias); sErr == nil && alias != "" {
			aliases = append(aliases, alias)
		}
	}
	return aliases, rows.Err()
}

func rewriteTopicAliasesTx(tx *sql.Tx, aliases []string, dst Topic, extraAlias, now string) error {
	for _, alias := range aliases {
		if alias == dst.Slug {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			dst.ChannelID, dst.ContextEpoch, alias, dst.ID, now,
		); err != nil {
			return err
		}
	}
	if extraAlias != "" && extraAlias != dst.Slug {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			dst.ChannelID, dst.ContextEpoch, extraAlias, dst.ID, now,
		); err != nil {
			return err
		}
	}
	return nil
}

func migrateTopicAliasesOnMergeTx(tx *sql.Tx, src, dst Topic, now string) error {
	oldAliases, err := readTopicAliasesTx(tx, src.ID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, src.ID); err != nil {
		return err
	}
	return rewriteTopicAliasesTx(tx, oldAliases, dst, src.Slug, now)
}

// MergeTopics atomically merges sourceID into targetID (same or cross-channel), moving messages/runs/inbox/approvals/timers/grants, recording slug aliases, and deleting sourceID.
func (s *Store) MergeTopics(sourceID, targetID string) (Topic, error) {
	srcID := strings.TrimSpace(sourceID)
	dstID := strings.TrimSpace(targetID)
	if srcID == "" || dstID == "" {
		return Topic{}, newErr("source and target topic IDs are required", http.StatusBadRequest)
	}
	if srcID == dstID {
		return Topic{}, newErr("cannot merge a topic into itself", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return Topic{}, err
	}
	defer func() { _ = tx.Rollback() }()

	src, dst, err := loadMergeTopicPairTx(tx, srcID, dstID)
	if err != nil {
		return Topic{}, err
	}

	if _, err := tx.Exec(
		`UPDATE assistant_messages SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, src.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, src.ID,
	); err != nil {
		return Topic{}, err
	}
	for _, q := range []string{
		`UPDATE assistant_inbox SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_approvals SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_external_message_refs SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_widget_actions SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_timers SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
	} {
		if _, err := tx.Exec(q, dst.ID, dst.ChannelID, src.ID); err != nil {
			return Topic{}, err
		}
	}
	if err := migrateSandboxFilesTx(tx, src.ChannelID, dst.ChannelID, src.ID, dst.ID); err != nil {
		return Topic{}, err
	}
	now := registry.NowISO()
	if err := finalizeTopicMergeSideEffectsTx(tx, src, dst, now); err != nil {
		return Topic{}, err
	}
	applyMergedTopicFields(src, &dst, now)
	if _, err := tx.Exec(
		`UPDATE assistant_topics
		 SET status = ?, model = ?, pinned = ?, needs_user = ?, archive_check_count = 0, next_archive_check_at = '', active_mcp_servers = ?, active_sessions = ?, updated_at = ?, closed_at = ?
		 WHERE id = ?`,
		dst.Status, dst.Model, boolToInt(dst.Pinned), boolToInt(dst.NeedsUser), marshalStringSliceJSON(dst.ActiveMCPServers), marshalSessionRefsJSON(dst.ActiveSessions), dst.UpdatedAt, dst.ClosedAt, dst.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topics WHERE id = ?`, src.ID); err != nil {
		return Topic{}, err
	}
	if err := tx.Commit(); err != nil {
		return Topic{}, err
	}
	return dst, nil
}

func finalizeTopicMergeSideEffectsTx(tx *sql.Tx, src, dst Topic, now string) error {
	if err := mergeFrontierGrantsTx(tx, src.ChannelID, dst.ChannelID, dst.ContextEpoch, src.ID, dst.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`, src.ChannelID, src.ID); err != nil {
		return err
	}
	if err := mergeTopicBindingsTx(tx, src.ID, dst.ID); err != nil {
		return err
	}
	if err := MigrateBriefingTopicsOnMergeTx(tx, src.ID, dst.ID); err != nil {
		return err
	}
	if err := migrateTopicAliasesOnMergeTx(tx, src, dst, now); err != nil {
		return err
	}
	if err := rewriteSplitWidgetsOnMergeTx(tx, dst.ChannelID, dst.ContextEpoch, src.ID, dst); err != nil {
		return err
	}
	if src.ChannelID != dst.ChannelID || src.ContextEpoch != dst.ContextEpoch {
		return rewriteSplitWidgetsOnMergeTx(tx, src.ChannelID, src.ContextEpoch, src.ID, dst)
	}
	return nil
}

func mergeFrontierGrantsTx(tx *sql.Tx, srcChannelID, dstChannelID string, dstEpoch int, srcID, dstID string) error {
	var srcExp, dstExp string
	srcErr := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, srcChannelID, srcID).Scan(&srcExp)
	dstErr := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, dstChannelID, dstID).Scan(&dstExp)
	if errors.Is(srcErr, sql.ErrNoRows) {
		return nil
	}
	if srcErr != nil {
		return srcErr
	}
	if errors.Is(dstErr, sql.ErrNoRows) {
		_, err := tx.Exec(
			`UPDATE assistant_frontier_grants SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
			dstID, dstChannelID, dstEpoch, srcChannelID, srcID,
		)
		return err
	}
	if dstErr != nil {
		return dstErr
	}
	if srcExp > dstExp {
		if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, dstChannelID, dstID); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE assistant_frontier_grants SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
			dstID, dstChannelID, dstEpoch, srcChannelID, srcID,
		)
		return err
	}
	_, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, srcChannelID, srcID)
	return err
}

type splitWidgetRow struct {
	id  int64
	raw string
}

func loadSplitWidgetMessagesTx(tx *sql.Tx, channelID string, epoch int) ([]splitWidgetRow, error) {
	rows, err := tx.Query(
		`SELECT id, widgets_json FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND widgets_json LIKE '%topic_split%'`,
		channelID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var list []splitWidgetRow
	for rows.Next() {
		var mw splitWidgetRow
		if err := rows.Scan(&mw.id, &mw.raw); err != nil {
			return nil, err
		}
		list = append(list, mw)
	}
	return list, rows.Err()
}

func rewriteSplitWidgetsOnMergeTx(tx *sql.Tx, channelID string, epoch int, srcID string, dst Topic) error {
	list, err := loadSplitWidgetMessagesTx(tx, channelID, epoch)
	if err != nil {
		return err
	}
	for _, mw := range list {
		updated, changed := rewriteSplitWidgetPayload(mw.raw, srcID, dst)
		if !changed {
			continue
		}
		if _, err := tx.Exec(`UPDATE assistant_messages SET widgets_json = ? WHERE id = ?`, updated, mw.id); err != nil {
			return err
		}
	}
	return nil
}

func rewriteSplitWidgetPayload(rawJSON, srcID string, dst Topic) (string, bool) {
	if !strings.Contains(rawJSON, srcID) {
		return rawJSON, false
	}
	var widgets []WidgetPayload
	if json.Unmarshal([]byte(rawJSON), &widgets) != nil {
		return rawJSON, false
	}
	out := make([]WidgetPayload, 0, len(widgets))
	changed := false
	for _, w := range widgets {
		if w.Kind != "topic_split" {
			out = append(out, w)
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			out = append(out, w)
			continue
		}
		rawParts, ok := dataMap["parts"].([]any)
		if !ok {
			out = append(out, w)
			continue
		}
		seen := make(map[string]bool)
		var nextParts []any
		for _, item := range rawParts {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tid, _ := pm["topic_id"].(string)
			if tid == srcID {
				pm["topic_id"] = dst.ID
				pm["slug"] = dst.Slug
				pm["title"] = dst.Title
				tid = dst.ID
				changed = true
			}
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			nextParts = append(nextParts, pm)
		}
		if len(nextParts) > 1 {
			dataMap["parts"] = nextParts
			w.Data = dataMap
			out = append(out, w)
		} else {
			changed = true
		}
	}
	if !changed {
		return rawJSON, false
	}
	if len(out) == 0 {
		return "", true
	}
	enc, err := json.Marshal(out)
	if err != nil {
		return rawJSON, false
	}
	return string(enc), true
}

func compareConversationTS(a, b string) int {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == cb {
		return 0
	}
	if ca == "" {
		return -1
	}
	if cb == "" {
		return 1
	}
	secStrA, fracA, _ := strings.Cut(ca, ".")
	secStrB, fracB, _ := strings.Cut(cb, ".")
	secA, errA := strconv.ParseInt(secStrA, 10, 64)
	secB, errB := strconv.ParseInt(secStrB, 10, 64)
	if errA == nil && errB == nil {
		if secA != secB {
			return cmp.Compare(secA, secB)
		}
		maxFrac := max(len(fracA), len(fracB))
		if maxFrac > 0 {
			pa := fracA + strings.Repeat("0", maxFrac-len(fracA))
			pb := fracB + strings.Repeat("0", maxFrac-len(fracB))
			return cmp.Compare(pa, pb)
		}
		return 0
	}
	return cmp.Compare(ca, cb)
}

func normalizeTopicBinding(b TopicBinding) TopicBinding {
	b.TopicID = strings.TrimSpace(b.TopicID)
	b.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(b.Provider)), "external")
	b.Account = cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
	b.ChannelID = strings.TrimSpace(b.ChannelID)
	b.ChannelType = strings.ToLower(strings.TrimSpace(b.ChannelType))
	b.ThreadTS = strings.TrimSpace(b.ThreadTS)
	b.RootTS = cmp.Or(strings.TrimSpace(b.RootTS), b.ThreadTS)
	b.LastTS = cmp.Or(strings.TrimSpace(b.LastTS), b.RootTS)
	b.Subject = strings.TrimSpace(b.Subject)
	b.ReadTool = strings.TrimSpace(b.ReadTool)
	return b
}

func upsertTopicBindingSQL(execer interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}, b TopicBinding, now string,
) (bool, error) {
	b = normalizeTopicBinding(b)
	if b.TopicID == "" || b.ChannelID == "" {
		return false, nil
	}
	var curType, curName, curRoot, curLast, curSubj, curReadTool string
	err := execer.QueryRow(
		`SELECT channel_type, channel_name, root_ts, last_ts, subject, read_tool
		 FROM assistant_topic_bindings
		 WHERE topic_id = ? AND provider = ? AND account = ? AND channel_id = ? AND thread_ts = ?`,
		b.TopicID, b.Provider, b.Account, b.ChannelID, b.ThreadTS,
	).Scan(&curType, &curName, &curRoot, &curLast, &curSubj, &curReadTool)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		createdAt := cmp.Or(b.CreatedAt, now)
		updatedAt := cmp.Or(b.UpdatedAt, now)
		_, execErr := execer.Exec(
			`INSERT INTO assistant_topic_bindings(
				topic_id, provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			b.TopicID, b.Provider, b.Account, b.ChannelID, strings.TrimSpace(b.ChannelName), b.ChannelType, b.ThreadTS, b.RootTS, b.LastTS, b.Subject, b.ReadTool, createdAt, updatedAt,
		)
		return execErr == nil, execErr
	}
	nextType := cmp.Or(curType, b.ChannelType)
	nextName := cmp.Or(strings.TrimSpace(b.ChannelName), curName)
	nextRoot := cmp.Or(curRoot, b.RootTS)
	nextLast := curLast
	if compareConversationTS(b.LastTS, curLast) > 0 {
		nextLast = b.LastTS
	}
	nextSubj := cmp.Or(curSubj, b.Subject)
	nextReadTool := cmp.Or(b.ReadTool, curReadTool)
	_, execErr := execer.Exec(
		`UPDATE assistant_topic_bindings
		 SET channel_type = ?, channel_name = ?, root_ts = ?, last_ts = ?, subject = ?, read_tool = ?, updated_at = ?
		 WHERE topic_id = ? AND provider = ? AND account = ? AND channel_id = ? AND thread_ts = ?`,
		nextType, nextName, nextRoot, nextLast, nextSubj, nextReadTool, now,
		b.TopicID, b.Provider, b.Account, b.ChannelID, b.ThreadTS,
	)
	return false, execErr
}

func readTopicBindingsForMergeTx(tx *sql.Tx, srcID, dstID string) ([]TopicBinding, error) {
	rows, err := tx.Query(
		`SELECT provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
		 FROM assistant_topic_bindings WHERE topic_id = ?`,
		srcID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TopicBinding
	for rows.Next() {
		var b TopicBinding
		b.TopicID = dstID
		if sErr := rows.Scan(&b.Provider, &b.Account, &b.ChannelID, &b.ChannelName, &b.ChannelType, &b.ThreadTS, &b.RootTS, &b.LastTS, &b.Subject, &b.ReadTool, &b.CreatedAt, &b.UpdatedAt); sErr != nil {
			return nil, sErr
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func mergeTopicBindingsTx(tx *sql.Tx, srcID, dstID string) error {
	srcBindings, err := readTopicBindingsForMergeTx(tx, srcID, dstID)
	if err != nil {
		return err
	}
	now := registry.NowISO()
	for _, b := range srcBindings {
		if _, err := upsertTopicBindingSQL(tx, b, now); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM assistant_topic_bindings WHERE topic_id = ?`, srcID)
	return err
}

func scanTopicBindings(rows *sql.Rows) ([]TopicBinding, error) {
	var out []TopicBinding
	for rows.Next() {
		var b TopicBinding
		if err := rows.Scan(
			&b.TopicID, &b.Provider, &b.Account, &b.ChannelID, &b.ChannelName, &b.ChannelType,
			&b.ThreadTS, &b.RootTS, &b.LastTS, &b.Subject, &b.ReadTool, &b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UpsertTopicBinding inserts or updates an external conversation binding for a topic.
func (s *Store) UpsertTopicBinding(b TopicBinding) error {
	_, err := s.UpsertTopicBindingWithStatus(b)
	return err
}

// UpsertTopicBindingWithStatus inserts or updates a topic binding and reports whether a new row was created.
func (s *Store) UpsertTopicBindingWithStatus(b TopicBinding) (bool, error) {
	if s == nil || s.db == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return upsertTopicBindingSQL(s.db, b, registry.NowISO())
}

// ListTopicBindings returns all external conversation bindings for topicID.
func (s *Store) ListTopicBindings(topicID string) ([]TopicBinding, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	clean := strings.TrimSpace(topicID)
	if clean == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT topic_id, provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
		 FROM assistant_topic_bindings
		 WHERE topic_id = ?
		 ORDER BY updated_at DESC`,
		clean,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanTopicBindings(rows)
}

// ListActiveBindings returns external conversation bindings attached to ongoing topics in active channel epochs.
// When provider is non-empty, results are filtered to that provider; otherwise all non-ops/non-agent bindings or all matching bindings are returned.
func (s *Store) ListActiveBindings(provider string) ([]TopicBinding, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	s.mu.Lock()
	defer s.mu.Unlock()
	query := `SELECT b.topic_id, b.provider, b.account, b.channel_id, b.channel_name, b.channel_type, b.thread_ts, b.root_ts, b.last_ts, b.subject, b.read_tool, b.created_at, b.updated_at
		 FROM assistant_topic_bindings b
		 JOIN assistant_topics t ON t.id = b.topic_id
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)`
	var args []any
	if cleanProv != "" {
		query += ` AND LOWER(TRIM(b.provider)) = ?`
		args = append(args, cleanProv)
	} else {
		query += ` AND LOWER(TRIM(b.provider)) NOT IN ('agent', 'github', 'infra')`
	}
	query += ` ORDER BY b.updated_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanTopicBindings(rows)
}

// FindOngoingTopicsByBinding returns ongoing topics in active channel epochs bound to (provider, subject).
func (s *Store) FindOngoingTopicsByBinding(provider, subject string) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	cleanSubj := strings.ToLower(strings.TrimSpace(subject))
	if cleanProv == "" || cleanSubj == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT DISTINCT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 JOIN assistant_topic_bindings b ON b.topic_id = t.id
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND LOWER(TRIM(b.provider)) = ?
		   AND (LOWER(TRIM(b.subject)) = ? OR LOWER(TRIM(b.channel_id)) = ?)
		 ORDER BY t.updated_at DESC, t.rowid DESC`,
		cleanProv, cleanSubj, cleanSubj,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindOngoingTopicsBySession returns ongoing topics in active channel epochs linked to sessionRef
// via active_sessions or an agent binding.
func (s *Store) FindOngoingTopicsBySession(sessionRef string) ([]Topic, error) {
	return s.findTopicsBySessionSince(sessionRef, "")
}

// FindRecentTopicsBySession finds ongoing or recently done (sinceISO) topics in active epochs linked to sessionRef.
func (s *Store) FindRecentTopicsBySession(sessionRef, sinceISO string) ([]Topic, error) {
	return s.findTopicsBySessionSince(sessionRef, sinceISO)
}

func (s *Store) findTopicsBySessionSince(sessionRef, sinceISO string) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanRef := strings.ToLower(strings.TrimSpace(sessionRef))
	if cleanRef == "" {
		return nil, nil
	}
	statusClause := `t.status = 'ongoing'`
	args := []any{cleanRef, cleanRef, cleanRef}
	if cleanSince := strings.TrimSpace(sinceISO); cleanSince != "" {
		statusClause = `(t.status = 'ongoing' OR (t.status = 'done' AND t.updated_at >= ?))`
		args = append([]any{cleanSince}, args...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT DISTINCT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 LEFT JOIN assistant_topic_bindings b ON b.topic_id = t.id AND LOWER(TRIM(b.provider)) = 'agent'
		 WHERE `+statusClause+`
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND (
		     LOWER(TRIM(b.subject)) = ?
		     OR LOWER(TRIM(b.channel_id)) = ?
		     OR EXISTS (
		       SELECT 1 FROM json_each(t.active_sessions) je
		       WHERE LOWER(TRIM(CAST(je.value AS TEXT))) = ?
		     )
		   )
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListOngoingTopicsAllChannels returns ongoing topics in active channel epochs across channels
// (excluding system #events and #briefing), ordered by updated_at DESC.
func (s *Store) ListOngoingTopicsAllChannels(limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE t.status = 'ongoing'
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY t.updated_at DESC, t.rowid DESC
		 LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func deduplicateTopicSlugForChannelTx(tx *sql.Tx, channelID string, epoch int, baseSlug, excludeID string) (string, error) {
	cleanBase := cmp.Or(sanitizeSlug(baseSlug), "topic")
	cand := cleanBase
	for suffix := 2; suffix <= 99; suffix++ {
		var existing string
		err := tx.QueryRow(
			`SELECT id FROM assistant_topics WHERE channel_id = ? AND context_epoch = ? AND slug = ? AND id != ?`,
			channelID, epoch, cand, excludeID,
		).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return cand, nil
		}
		if err != nil {
			return "", err
		}
		cand = fmt.Sprintf("%s-%d", trimSlugPrefix(cleanBase, 28), suffix)
	}
	return cand, nil
}

// MoveTopicChannel atomically moves a topic (and all linked messages/runs/inbox/approvals/timers/grants)
// to targetChannelID's active context epoch, clearing any topic auth grants.
func (s *Store) MoveTopicChannel(topicID, targetChannelID string) (Topic, error) {
	cleanID := strings.TrimSpace(topicID)
	targetCh := normalizeChannelIDValue(targetChannelID)
	if cleanID == "" || targetCh == "" || targetCh == "events" {
		return Topic{}, newErr("valid topic_id and non-events target channel_id are required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return Topic{}, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, newErr(fmt.Sprintf("topic %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, err
	}
	var targetEpoch int
	if err := tx.QueryRow(`SELECT context_epoch FROM assistant_channels WHERE id = ?`, targetCh).Scan(&targetEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Topic{}, newErr(fmt.Sprintf("channel %q not found", targetCh), http.StatusNotFound)
		}
		return Topic{}, err
	}
	targetEpoch = max(targetEpoch, 1)
	if cur.ChannelID == targetCh && cur.ContextEpoch == targetEpoch {
		return cur, nil
	}

	nextSlug, err := deduplicateTopicSlugForChannelTx(tx, targetCh, targetEpoch, cur.Slug, cur.ID)
	if err != nil {
		return Topic{}, err
	}
	oldChannel := cur.ChannelID
	oldSlug := cur.Slug
	now := registry.NowISO()

	cur.ChannelID = targetCh
	cur.ContextEpoch = targetEpoch
	cur.Slug = nextSlug
	cur.UpdatedAt = now

	if _, err := tx.Exec(
		`UPDATE assistant_topics SET channel_id = ?, context_epoch = ?, slug = ?, updated_at = ? WHERE id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.Slug, cur.UpdatedAt, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_messages SET channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	for _, q := range []string{
		`UPDATE assistant_inbox SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_approvals SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_external_message_refs SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_widget_actions SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_timers SET channel_id = ? WHERE topic_id = ?`,
	} {
		if _, err := tx.Exec(q, cur.ChannelID, cur.ID); err != nil {
			return Topic{}, err
		}
	}
	if err := migrateSandboxFilesTx(tx, oldChannel, cur.ChannelID, cur.ID, cur.ID); err != nil {
		return Topic{}, err
	}
	if err := migrateTopicAliasesOnMoveTx(tx, cur, oldSlug, now); err != nil {
		return Topic{}, err
	}
	if err := moveFrontierGrantChannelTx(tx, oldChannel, cur.ChannelID, cur.ContextEpoch, cur.ID); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`, oldChannel, cur.ID); err != nil {
		return Topic{}, err
	}
	if err := tx.Commit(); err != nil {
		return Topic{}, err
	}
	return cur, nil
}

func migrateTopicAliasesOnMoveTx(tx *sql.Tx, dst Topic, oldSlug, now string) error {
	aliases, err := readTopicAliasesTx(tx, dst.ID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, dst.ID); err != nil {
		return err
	}
	return rewriteTopicAliasesTx(tx, aliases, dst, oldSlug, now)
}

func moveFrontierGrantChannelTx(tx *sql.Tx, oldChannel, newChannel string, newEpoch int, topicID string) error {
	var exp string
	err := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, oldChannel, topicID).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, newChannel, topicID); err != nil {
		return err
	}
	_, err = tx.Exec(
		`UPDATE assistant_frontier_grants SET channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
		newChannel, newEpoch, oldChannel, topicID,
	)
	return err
}

// DeleteEmptyTopic removes topicID when it has zero messages, approvals, timers, bindings, or active runs.
func (s *Store) DeleteEmptyTopic(topicID string) (bool, error) {
	cleanID := strings.TrimSpace(topicID)
	if cleanID == "" || s == nil || s.db == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, q := range []string{
		`SELECT COUNT(*) FROM assistant_messages WHERE topic_id = ?`,
		`SELECT COUNT(*) FROM assistant_approvals WHERE topic_id = ? AND status = 'pending'`,
		`SELECT COUNT(*) FROM assistant_timers WHERE topic_id = ? AND enabled = 1`,
		`SELECT COUNT(*) FROM assistant_topic_bindings WHERE topic_id = ?`,
		`SELECT COUNT(*) FROM assistant_runs WHERE topic_id = ? AND status IN ('running', 'waiting_approval')`,
	} {
		var cnt int
		if err := tx.QueryRow(q, cleanID).Scan(&cnt); err != nil {
			return false, err
		}
		if cnt > 0 {
			return false, nil
		}
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, cleanID); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM assistant_topics WHERE id = ?`, cleanID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FindTopicByRefAnyChannel resolves a topic by exact ID, slug, alias, or unambiguous slug prefix across all writable channels.
func (s *Store) FindTopicByRefAnyChannel(ref string) (*Topic, error) {
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "$"))
	if clean == "" || s == nil || s.db == nil {
		return nil, newErr("topic reference is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if top, err := scanTopic(s.db.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, clean)); err == nil {
		return &top, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	all, err := s.listTopicsForAnyChannelLookup()
	if err != nil {
		return nil, err
	}

	lower := strings.ToLower(clean)
	for i := range all {
		if strings.EqualFold(all[i].Slug, lower) {
			cp := all[i]
			return &cp, nil
		}
	}

	aliases := s.loadAliasesForAnyChannelLookup()
	if matched := resolveTopicByTokenWithAliases(all, aliases, lower); matched != nil {
		cp := *matched
		return &cp, nil
	}
	return nil, newErr(fmt.Sprintf("topic %q not found", ref), http.StatusNotFound)
}

func (s *Store) listTopicsForAnyChannelLookup() ([]Topic, error) {
	rows, err := s.db.Query(
		`SELECT t.` + strings.ReplaceAll(topicSelectCols, ", ", ", t.") + `
		 FROM assistant_topics t
		 WHERE t.channel_id != 'events'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		all = append(all, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return all, nil
}

func (s *Store) loadAliasesForAnyChannelLookup() map[string]string {
	aliasRows, err := s.db.Query(
		`SELECT a.alias_slug, a.topic_id
		 FROM assistant_topic_aliases a
		 JOIN assistant_topics t ON t.id = a.topic_id
		 WHERE t.channel_id != 'events'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)`,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = aliasRows.Close() }()
	aliases := make(map[string]string)
	for aliasRows.Next() {
		var slug, tid string
		if aliasRows.Scan(&slug, &tid) == nil && slug != "" && tid != "" {
			aliases[slug] = tid
		}
	}
	if aliasRows.Err() != nil {
		return nil
	}
	return aliases
}

// FindEmptyOrphanTopics returns unpinned ongoing topics created before olderThanISO with zero messages/approvals/timers/bindings.
func (s *Store) FindEmptyOrphanTopics(olderThanISO string, limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.pinned = 0
		   AND t.created_at <= ?
		   AND NOT EXISTS (SELECT 1 FROM assistant_messages m WHERE m.topic_id = t.id)
		   AND NOT EXISTS (SELECT 1 FROM assistant_approvals a WHERE a.topic_id = t.id AND a.status = 'pending')
		   AND NOT EXISTS (SELECT 1 FROM assistant_timers tm WHERE tm.topic_id = t.id AND tm.enabled = 1)
		   AND NOT EXISTS (SELECT 1 FROM assistant_topic_bindings b WHERE b.topic_id = t.id)
		 ORDER BY t.created_at ASC
		 LIMIT ?`,
		normalizeUTCISO(olderThanISO), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindStaleNeedsUserTopics returns unpinned ongoing topics with needs_user=1 idle since idleCutoffISO whose next check is due and without pending approvals.
func (s *Store) FindStaleNeedsUserTopics(nowISO, idleCutoffISO string, limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.pinned = 0
		   AND t.needs_user = 1
		   AND t.updated_at <= ?
		   AND (t.next_archive_check_at = '' OR t.next_archive_check_at <= ?)
		 AND NOT EXISTS (SELECT 1 FROM assistant_approvals a WHERE a.topic_id = t.id AND a.status = 'pending')
		 ORDER BY t.updated_at ASC
		 LIMIT ?`,
		normalizeUTCISO(idleCutoffISO), normalizeUTCISO(nowISO), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TopicHasUserMessage reports whether topicID contains at least one user-authored message.
func (s *Store) TopicHasUserMessage(topicID string) bool {
	if s == nil || s.db == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var exists int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_messages WHERE topic_id = ? AND role = 'user' LIMIT 1`,
		strings.TrimSpace(topicID),
	).Scan(&exists)
	return err == nil && exists == 1
}
