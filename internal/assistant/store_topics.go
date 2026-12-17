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
