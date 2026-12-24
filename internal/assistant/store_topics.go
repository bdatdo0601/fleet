package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	TopicStatusOngoing  = "ongoing"
	TopicStatusArchived = "archived"
	TopicStatusDone     = "done"
)

// Topic represents one lightweight conversation thread/topic inside a channel.
type Topic struct {
	ID                   string   `json:"id"`
	ChannelID            string   `json:"channel_id"`
	ContextEpoch         int      `json:"context_epoch"`
	Slug                 string   `json:"slug"`
	Title                string   `json:"title"`
	Status               string   `json:"status"`
	Origin               string   `json:"origin,omitempty"`
	ContinuedFromTopicID string   `json:"continued_from_topic_id,omitempty"`
	ClosingSummary       string   `json:"closing_summary,omitempty"`
	Summary              string   `json:"summary,omitempty"`
	Model                string   `json:"model,omitempty"`
	Pinned               bool     `json:"pinned"`
	Incognito            bool     `json:"incognito,omitempty"`
	TitleRefined         bool     `json:"title_refined,omitempty"`
	TitleMsgCount        int      `json:"title_msg_count,omitempty"`
	TitleLocked          bool     `json:"title_locked,omitempty"`
	NeedsUser            bool     `json:"needs_user,omitempty"`
	ApprovalPolicy       string   `json:"approval_policy,omitempty"`
	DeferredUntil        string   `json:"deferred_until,omitempty"`
	ArchiveCheckCount    int      `json:"archive_check_count,omitempty"`
	NextArchiveCheckAt   string   `json:"next_archive_check_at,omitempty"`
	ActiveMCPServers     []string `json:"active_mcp_servers,omitempty"`
	ActiveSessions       []string `json:"active_sessions,omitempty"`
	CreatedAt            string   `json:"created_at"`
	UpdatedAt            string   `json:"updated_at"`
	ClosedAt             string   `json:"closed_at,omitempty"`
}

// TopicView enriches Topic with live attention state, counts, and running status for the UI.
type TopicView struct {
	Topic
	AttentionState   string                   `json:"attention_state"`
	PendingApprovals int                      `json:"pending_approvals,omitempty"`
	QueuedCount      int                      `json:"queued_count,omitempty"`
	ActiveTimers     int                      `json:"active_timers,omitempty"`
	ActiveRun        *ActiveRun               `json:"active_run,omitempty"`
	MessageCount     int                      `json:"message_count,omitempty"`
	LastPreview      string                   `json:"last_preview,omitempty"`
	LinkedBriefings  []TopicLinkedBriefing    `json:"linked_briefings,omitempty"`
	AttachedSessions []AttachedSessionSummary `json:"attached_sessions,omitempty"`
}

// TopicPatch holds optional updates to a stored Topic.
type TopicPatch struct {
	Title              *string   `json:"title,omitempty"`
	Slug               *string   `json:"slug,omitempty"`
	Status             *string   `json:"status,omitempty"`
	ClosingSummary     *string   `json:"closing_summary,omitempty"`
	Summary            *string   `json:"summary,omitempty"`
	Model              *string   `json:"model,omitempty"`
	Pinned             *bool     `json:"pinned,omitempty"`
	Incognito          *bool     `json:"incognito,omitempty"`
	TitleRefined       *bool     `json:"title_refined,omitempty"`
	TitleMsgCount      *int      `json:"title_msg_count,omitempty"`
	TitleLocked        *bool     `json:"title_locked,omitempty"`
	NeedsUser          *bool     `json:"needs_user,omitempty"`
	ApprovalPolicy     *string   `json:"approval_policy,omitempty"`
	DeferredUntil      *string   `json:"deferred_until,omitempty"`
	ArchiveCheckCount  *int      `json:"archive_check_count,omitempty"`
	NextArchiveCheckAt *string   `json:"next_archive_check_at,omitempty"`
	ActiveMCPServers   *[]string `json:"active_mcp_servers,omitempty"`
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

const topicSelectCols = `id, channel_id, context_epoch, slug, title, status, origin, continued_from_topic_id, closing_summary, summary, model, pinned, incognito, title_refined, title_msg_count, title_locked, needs_user, approval_policy, deferred_until, archive_check_count, next_archive_check_at, active_mcp_servers, created_at, updated_at, closed_at`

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

func hydrateScannedTopicFlags(t *Topic, pinned, refined, locked, needsUser int, activeMCPJSON string) {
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
}

func scanTopic(scanner interface{ Scan(...any) error }) (Topic, error) {
	var t Topic
	var pinned, incog, refined, locked, needsUser int
	var activeMCPJSON string
	if err := scanner.Scan(
		&t.ID, &t.ChannelID, &t.ContextEpoch, &t.Slug, &t.Title, &t.Status, &t.Origin, &t.ContinuedFromTopicID, &t.ClosingSummary, &t.Summary, &t.Model,
		&pinned, &incog, &refined, &t.TitleMsgCount, &locked, &needsUser, &t.ApprovalPolicy, &t.DeferredUntil, &t.ArchiveCheckCount, &t.NextArchiveCheckAt, &activeMCPJSON, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
	); err != nil {
		return Topic{}, err
	}
	t.Incognito = incog != 0
	hydrateScannedTopicFlags(&t, pinned, refined, locked, needsUser, activeMCPJSON)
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

	t.Origin = normalizeTopicOrigin(t.Origin)
	t.ContinuedFromTopicID = strings.TrimSpace(t.ContinuedFromTopicID)
	t.ClosingSummary = truncateText(strings.TrimSpace(t.ClosingSummary), 240)
	t.ActiveMCPServers = normalizeStringSlice(t.ActiveMCPServers)
	if _, err := s.db.Exec(
		`INSERT INTO assistant_topics(
			id, channel_id, context_epoch, slug, title, status, origin, continued_from_topic_id, closing_summary, summary, model,
			pinned, incognito, title_refined, title_msg_count, title_locked, needs_user, approval_policy, deferred_until, archive_check_count, next_archive_check_at, active_mcp_servers, created_at, updated_at, closed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ChannelID, t.ContextEpoch, t.Slug, t.Title, t.Status, t.Origin, t.ContinuedFromTopicID, t.ClosingSummary, t.Summary, t.Model,
		pinned, boolToInt(t.Incognito), refined, t.TitleMsgCount, locked, needsUser, NormalizeApprovalPolicy(t.ApprovalPolicy), t.DeferredUntil, t.ArchiveCheckCount, t.NextArchiveCheckAt, marshalStringSliceJSON(t.ActiveMCPServers), t.CreatedAt, t.UpdatedAt, t.ClosedAt,
	); err != nil {
		return Topic{}, err
	}
	if len(t.ActiveSessions) > 0 && t.Status == TopicStatusOngoing {
		var bound []string
		for _, rawRef := range t.ActiveSessions {
			sid := strings.TrimSpace(rawRef)
			if sid == "" {
				continue
			}
			_, _ = s.db.Exec(
				`INSERT INTO assistant_session_owners(session_id, owner_kind, owner_id, explicit_watch, attached_by, created_at, updated_at)
				 VALUES (?, 'topic', ?, 0, 'topic_create', ?, ?)
				 ON CONFLICT(session_id) DO UPDATE SET owner_kind = 'topic', owner_id = excluded.owner_id, updated_at = excluded.updated_at`,
				sid, t.ID, now, now,
			)
			if normKey, kind, ok := normalizeNarrowTopicKey("agent:" + sid); ok {
				_, _ = s.db.Exec(
					`INSERT INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
					 VALUES (?, ?, ?, ?, ?)
					 ON CONFLICT(topic_id, entity_key) DO UPDATE SET updated_at = excluded.updated_at`,
					t.ID, normKey, kind, now, now,
				)
			}
			bound = append(bound, sid)
		}
		t.ActiveSessions = bound
	} else {
		t.ActiveSessions = nil
	}
	return t, nil
}

func normalizeTopicOrigin(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "event", "briefing", "system":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "user"
	}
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
	s.hydrateTopicSessionsLocked(&t)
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
	s.hydrateTopicSessionsLocked(&t)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(out)
	return out, nil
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

func applyTopicStatusPatch(cur *Topic, patch TopicPatch, now string) {
	if patch.Status == nil {
		return
	}
	prevStatus := cur.Status
	nextStatus := normalizeTopicStatus(*patch.Status)
	cur.Status = nextStatus
	if nextStatus == TopicStatusOngoing {
		cur.ClosedAt = ""
		cur.ArchiveCheckCount = 0
		cur.NextArchiveCheckAt = ""
		return
	}
	cur.NeedsUser = false
	if cur.ClosedAt == "" {
		cur.ClosedAt = now
	}
	if prevStatus == TopicStatusOngoing && patch.ClosingSummary == nil && cur.ClosingSummary == "" {
		sumSrc := cur.Summary
		if patch.Summary != nil && strings.TrimSpace(*patch.Summary) != "" {
			sumSrc = strings.TrimSpace(*patch.Summary)
		}
		cur.ClosingSummary = truncateText(cmp.Or(strings.TrimSpace(sumSrc), strings.TrimSpace(cur.Title)), 240)
	}
}

func applyTopicPatchFields(cur *Topic, patch TopicPatch, now string) {
	if patch.Title != nil {
		if clean := strings.TrimSpace(*patch.Title); clean != "" {
			cur.Title = clean
		}
	}
	applyTopicStatusPatch(cur, patch, now)
	if patch.Summary != nil {
		cur.Summary = strings.TrimSpace(*patch.Summary)
	}
	if patch.ClosingSummary != nil {
		cur.ClosingSummary = truncateText(strings.TrimSpace(*patch.ClosingSummary), 240)
	}
	if patch.Pinned != nil {
		cur.Pinned = *patch.Pinned
	}
	becameNeedsUser := patch.NeedsUser != nil && *patch.NeedsUser && !cur.NeedsUser && cur.Status == TopicStatusOngoing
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
	if patch.Title != nil || patch.Slug != nil || patch.Status != nil || patch.Summary != nil || patch.Pinned != nil || patch.ClosedAt != nil || becameNeedsUser {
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
	if patch.ClosedAt != nil {
		cur.ClosedAt = strings.TrimSpace(*patch.ClosedAt)
	}
}

// UpdateTopic applies partial updates to a topic row, automatically aliasing replaced slugs.
// Transitioning a closed topic back to ongoing is forbidden here and requires explicit ReopenTopic.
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
	if cur.Status != TopicStatusOngoing && patch.Status != nil && normalizeTopicStatus(*patch.Status) == TopicStatusOngoing {
		return Topic{}, newErr("closed topics cannot be reopened via update; use explicit reopen", http.StatusConflict)
	}
	if cur.Incognito && patch.Incognito != nil && !*patch.Incognito {
		return Topic{}, newErr("incognito mode is immutable and cannot be disabled on a topic", http.StatusBadRequest)
	}
	if !cur.Incognito && patch.Incognito != nil && *patch.Incognito {
		cur.Incognito = true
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
			slug = ?, title = ?, status = ?, closing_summary = ?, summary = ?, model = ?,
			pinned = ?, incognito = ?, title_refined = ?, title_msg_count = ?, title_locked = ?, needs_user = ?, approval_policy = ?, deferred_until = ?,
			archive_check_count = ?, next_archive_check_at = ?, active_mcp_servers = ?,
			updated_at = ?, closed_at = ?
		 WHERE id = ?`,
		cur.Slug, cur.Title, cur.Status, cur.ClosingSummary, cur.Summary, cur.Model,
		pinned, boolToInt(cur.Incognito), refined, cur.TitleMsgCount, locked, needsUser, cur.ApprovalPolicy, cur.DeferredUntil,
		cur.ArchiveCheckCount, cur.NextArchiveCheckAt, marshalStringSliceJSON(cur.ActiveMCPServers),
		cur.UpdatedAt, cur.ClosedAt, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	s.hydrateTopicSessionsLocked(&cur)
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

// TouchTopic bumps updated_at, resets archive backoff, and optionally updates summary for an ongoing topic.
// It never transitions or reopens closed (done/archived) topics.
func (s *Store) TouchTopic(id, summary string) error {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	cleanSummary := strings.TrimSpace(summary)
	_, err := s.db.Exec(
		`UPDATE assistant_topics SET
			deferred_until = '',
			archive_check_count = 0,
			next_archive_check_at = '',
			summary = CASE WHEN ? != '' THEN ? ELSE summary END,
			updated_at = ?
		 WHERE id = ? AND status = 'ongoing'`,
		cleanSummary, cleanSummary, now, cleanID,
	)
	return err
}

// ReopenTopic is the sole store transition allowed to move a closed (done/archived) topic back to ongoing.
func (s *Store) ReopenTopic(id string) (Topic, error) {
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := scanTopic(s.db.QueryRow(
		`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, cleanID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, newErr(fmt.Sprintf("topic %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, err
	}
	if cur.Status == TopicStatusOngoing {
		s.hydrateTopicSessionsLocked(&cur)
		return cur, nil
	}
	now := registry.NowISO()
	if _, err := s.db.Exec(
		`UPDATE assistant_topics SET
			status = 'ongoing',
			closed_at = '',
			deferred_until = '',
			archive_check_count = 0,
			next_archive_check_at = '',
			updated_at = ?
		 WHERE id = ?`,
		now, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	cur.Status = TopicStatusOngoing
	cur.ClosedAt = ""
	cur.DeferredUntil = ""
	cur.ArchiveCheckCount = 0
	cur.NextArchiveCheckAt = ""
	cur.UpdatedAt = now
	s.hydrateTopicSessionsLocked(&cur)
	return cur, nil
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(out)
	return out, nil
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(out)
	return out, nil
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
