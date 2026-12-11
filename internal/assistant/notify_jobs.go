package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	NotifyJobModeEvent    = "event"
	NotifyJobModeSchedule = "schedule"
	NotifyJobModeHybrid   = "hybrid"

	NotifyJobStatusActive    = "active"
	NotifyJobStatusExpired   = "expired"
	NotifyJobStatusCompleted = "completed"

	NotifyJobActionNotify        = "notify"
	NotifyJobActionWake          = "wake"
	NotifyJobActionAttachContext = "attach_context"
	NotifyJobActionResolve       = "resolve"
	NotifyJobActionIgnore        = "ignore"
	NotifyJobTopicAuto           = "auto"

	NotifyJobEvaluatorDeterministic = "deterministic"
	NotifyJobEvaluatorJev           = "jev"
	NotifyJobEvaluatorHaiku         = "haiku"
	NotifyJobEvaluatorLLM           = "llm"

	notifyJobMatchMinProb          = 0.65
	notifyJobStillRelevantMinProb  = 0.35
	notifyJobRelevanceCheckEvery   = 2 * time.Hour
	notifyJobMinIntervalSeconds    = 60
	notifyJobDefaultCooldownSec    = 60
	notifyJobMaxDebounceSeconds    = 600
	notifyJobInactiveRetentionDays = 7
	notifyJobEvalBatchSize         = 12
	notifyJobRecentEvalWindow      = 30 * time.Second
)

// NotifyJob defines a user-requested notification rule evaluated by Tier-0 query / Jev / Haiku / LLM against inbound events and/or periodic checks.
type NotifyJob struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Description     string   `json:"description"`
	Mode            string   `json:"mode"` // event | schedule | hybrid
	RoutingAction   string   `json:"routing_action,omitempty"`
	Sources         []string `json:"sources,omitempty"`
	MatchQuery      string   `json:"match_query,omitempty"`
	Evaluator       string   `json:"evaluator,omitempty"` // deterministic | jev | haiku | llm
	DebounceSeconds int      `json:"debounce_seconds,omitempty"`
	AutoComplete    bool     `json:"auto_complete,omitempty"`
	ChannelID       string   `json:"channel_id"`
	TopicID         string   `json:"topic_id,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	AlwaysNotify    bool     `json:"always_notify,omitempty"`
	Priority        string   `json:"priority"` // normal | urgent
	CooldownSeconds int      `json:"cooldown_seconds"`
	Indefinite      bool     `json:"indefinite,omitempty"`
	ExpiresAt       string   `json:"expires_at,omitempty"`
	AutoExpire      bool     `json:"auto_expire"`
	Status          string   `json:"status"` // active | expired | completed
	StatusReason    string   `json:"status_reason,omitempty"`
	TriggerCount    int      `json:"trigger_count"`
	LastMatchedAt   string   `json:"last_matched_at,omitempty"`
	LastCheckedAt   string   `json:"last_checked_at,omitempty"`
	NextCheckAt     string   `json:"next_check_at,omitempty"`
	NextRelevanceAt string   `json:"next_relevance_at,omitempty"`
	CreatedBy       string   `json:"created_by,omitempty"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

// NotifyJobPatch describes partial updates to an existing NotifyJob.
type NotifyJobPatch struct {
	Title           *string   `json:"title,omitempty"`
	Description     *string   `json:"description,omitempty"`
	Mode            *string   `json:"mode,omitempty"`
	RoutingAction   *string   `json:"routing_action,omitempty"`
	Sources         *[]string `json:"sources,omitempty"`
	MatchQuery      *string   `json:"match_query,omitempty"`
	Evaluator       *string   `json:"evaluator,omitempty"`
	DebounceSeconds *int      `json:"debounce_seconds,omitempty"`
	AutoComplete    *bool     `json:"auto_complete,omitempty"`
	ChannelID       *string   `json:"channel_id,omitempty"`
	TopicID         *string   `json:"topic_id,omitempty"`
	SessionID       *string   `json:"session_id,omitempty"`
	IntervalSeconds *int      `json:"interval_seconds,omitempty"`
	AlwaysNotify    *bool     `json:"always_notify,omitempty"`
	Priority        *string   `json:"priority,omitempty"`
	CooldownSeconds *int      `json:"cooldown_seconds,omitempty"`
	Indefinite      *bool     `json:"indefinite,omitempty"`
	ExpiresAt       *string   `json:"expires_at,omitempty"`
	AutoExpire      *bool     `json:"auto_expire,omitempty"`
	Status          *string   `json:"status,omitempty"`
	StatusReason    *string   `json:"status_reason,omitempty"`
}

// MatchedNotifyJob summarizes a NotifyJob that triggered an assistant turn.
type MatchedNotifyJob struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	Description   string  `json:"description,omitempty"`
	Priority      string  `json:"priority,omitempty"`
	Confidence    float64 `json:"confidence,omitempty"`
	Mode          string  `json:"mode,omitempty"`
	RoutingAction string  `json:"routing_action,omitempty"`
	AutoComplete  bool    `json:"auto_complete,omitempty"`
}

const notifyJobSelectCols = `id, title, description, mode, routing_action, sources_json, match_query, evaluator, debounce_seconds, auto_complete,
	channel_id, topic_id, session_id, interval_seconds, always_notify, priority, cooldown_seconds, indefinite, expires_at, auto_expire,
	status, status_reason, trigger_count, last_matched_at, last_checked_at, next_check_at, next_relevance_at,
	created_by, created_at, updated_at`

func scanNotifyJob(scanner interface{ Scan(...any) error }) (NotifyJob, error) {
	var j NotifyJob
	var sourcesJSON string
	var autoComplete, alwaysNotify, indefinite, autoExpire int
	if err := scanner.Scan(
		&j.ID, &j.Title, &j.Description, &j.Mode, &j.RoutingAction, &sourcesJSON, &j.MatchQuery, &j.Evaluator, &j.DebounceSeconds, &autoComplete,
		&j.ChannelID, &j.TopicID, &j.SessionID, &j.IntervalSeconds, &alwaysNotify, &j.Priority, &j.CooldownSeconds, &indefinite, &j.ExpiresAt, &autoExpire,
		&j.Status, &j.StatusReason, &j.TriggerCount, &j.LastMatchedAt, &j.LastCheckedAt, &j.NextCheckAt, &j.NextRelevanceAt,
		&j.CreatedBy, &j.CreatedAt, &j.UpdatedAt,
	); err != nil {
		return NotifyJob{}, err
	}
	j.AutoComplete = autoComplete != 0
	j.Evaluator = cmp.Or(strings.ToLower(strings.TrimSpace(j.Evaluator)), NotifyJobEvaluatorJev)
	j.AlwaysNotify = alwaysNotify != 0
	j.Indefinite = indefinite != 0
	j.AutoExpire = autoExpire != 0
	if strings.TrimSpace(sourcesJSON) != "" {
		_ = json.Unmarshal([]byte(sourcesJSON), &j.Sources)
	}
	return j, nil
}

func boolToSQLiteInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normalizeNotifyJobSources(sources []string) []string {
	if len(sources) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(sources))
	out := make([]string, 0, len(sources))
	for _, raw := range sources {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validateNotifyJobQueryAndDesc(j *NotifyJob) error {
	j.Title = truncateText(strings.TrimSpace(j.Title), 140)
	j.MatchQuery = truncateText(strings.TrimSpace(j.MatchQuery), 500)
	j.Evaluator = strings.ToLower(cmp.Or(strings.TrimSpace(j.Evaluator), NotifyJobEvaluatorJev))
	switch j.Evaluator {
	case NotifyJobEvaluatorDeterministic, NotifyJobEvaluatorJev, NotifyJobEvaluatorHaiku, NotifyJobEvaluatorLLM:
	default:
		return newErr(fmt.Sprintf("invalid evaluator %q (expected deterministic, jev, haiku, or llm)", j.Evaluator), http.StatusBadRequest)
	}
	if j.MatchQuery != "" {
		if _, err := parseStreamQuery(j.MatchQuery); err != nil {
			return newErr(fmt.Sprintf("invalid match_query: %v", err), http.StatusBadRequest)
		}
	}
	j.Description = truncateText(strings.TrimSpace(j.Description), 2000)
	if j.Title == "" {
		return newErr("title is required", http.StatusBadRequest)
	}
	if j.Description == "" {
		if j.Evaluator == NotifyJobEvaluatorDeterministic && j.MatchQuery != "" {
			j.Description = j.MatchQuery
		} else {
			return newErr("description is required", http.StatusBadRequest)
		}
	}
	if j.DebounceSeconds < 0 || j.DebounceSeconds > notifyJobMaxDebounceSeconds {
		return newErr(fmt.Sprintf("debounce_seconds must be between 0 and %d", notifyJobMaxDebounceSeconds), http.StatusBadRequest)
	}
	return nil
}

func validateNotifyJobCore(j *NotifyJob) error {
	if err := validateNotifyJobQueryAndDesc(j); err != nil {
		return err
	}
	j.Mode = strings.ToLower(cmp.Or(strings.TrimSpace(j.Mode), NotifyJobModeEvent))
	switch j.Mode {
	case NotifyJobModeEvent, NotifyJobModeSchedule, NotifyJobModeHybrid:
	default:
		return newErr(fmt.Sprintf("invalid mode %q (expected event, schedule, or hybrid)", j.Mode), http.StatusBadRequest)
	}
	if j.Evaluator == NotifyJobEvaluatorDeterministic && j.Mode == NotifyJobModeEvent && j.MatchQuery == "" && len(j.Sources) == 0 {
		return newErr("deterministic event rules require match_query or sources", http.StatusBadRequest)
	}
	j.RoutingAction = strings.ToLower(cmp.Or(strings.TrimSpace(j.RoutingAction), NotifyJobActionNotify))
	switch j.RoutingAction {
	case NotifyJobActionNotify, NotifyJobActionWake, NotifyJobActionAttachContext, NotifyJobActionResolve, NotifyJobActionIgnore:
	default:
		return newErr(fmt.Sprintf("invalid routing_action %q (expected notify, wake, attach_context, resolve, or ignore)", j.RoutingAction), http.StatusBadRequest)
	}
	if j.Mode == NotifyJobModeSchedule && (j.RoutingAction == NotifyJobActionAttachContext || j.RoutingAction == NotifyJobActionResolve || j.RoutingAction == NotifyJobActionIgnore) {
		return newErr(fmt.Sprintf("routing_action %q is not valid for schedule-only notify jobs", j.RoutingAction), http.StatusBadRequest)
	}
	j.Priority = strings.ToLower(cmp.Or(strings.TrimSpace(j.Priority), "normal"))
	if j.Priority != "urgent" {
		j.Priority = "normal"
	}
	j.ChannelID = cmp.Or(strings.TrimSpace(j.ChannelID), "general")
	if j.ChannelID == "events" {
		j.ChannelID = "general"
	}
	j.TopicID = strings.TrimSpace(j.TopicID)
	if strings.EqualFold(j.TopicID, NotifyJobTopicAuto) {
		j.TopicID = NotifyJobTopicAuto
	}
	j.SessionID = strings.TrimSpace(j.SessionID)
	j.Sources = normalizeNotifyJobSources(j.Sources)
	j.CreatedBy = cmp.Or(strings.TrimSpace(j.CreatedBy), "chat")
	return nil
}

func normalizeNotifyJobTiming(j *NotifyJob, now time.Time) error {
	if j.Mode == NotifyJobModeSchedule || j.Mode == NotifyJobModeHybrid {
		if j.IntervalSeconds <= 0 {
			return newErr("interval_seconds is required for schedule and hybrid notify jobs", http.StatusBadRequest)
		}
		j.IntervalSeconds = max(j.IntervalSeconds, notifyJobMinIntervalSeconds)
	} else {
		j.IntervalSeconds = 0
		j.AlwaysNotify = false
	}
	if j.CooldownSeconds < 0 {
		return newErr("cooldown_seconds must be >= 0", http.StatusBadRequest)
	}
	if j.CooldownSeconds == 0 {
		j.CooldownSeconds = notifyJobDefaultCooldownSec
	}
	if j.Indefinite {
		j.ExpiresAt = ""
		j.AutoExpire = false
	} else if j.ExpiresAt != "" {
		normExp, err := normalizeTimerTimestamp(j.ExpiresAt)
		if err != nil {
			return err
		}
		j.ExpiresAt = normExp
	}
	j.Status = cmp.Or(j.Status, NotifyJobStatusActive)
	if j.Status != NotifyJobStatusActive {
		return nil
	}
	if j.Mode == NotifyJobModeEvent {
		j.NextCheckAt = ""
	} else if j.NextCheckAt == "" {
		j.NextCheckAt = formatTimerUTC(now.UTC().Add(time.Duration(j.IntervalSeconds) * time.Second))
	}
	if j.Indefinite || !j.AutoExpire {
		j.NextRelevanceAt = ""
	} else if j.NextRelevanceAt == "" {
		j.NextRelevanceAt = formatTimerUTC(now.UTC().Add(notifyJobRelevanceCheckEvery))
	}
	return nil
}

func normalizeNotifyJobFields(j *NotifyJob, now time.Time) error {
	if err := validateNotifyJobCore(j); err != nil {
		return err
	}
	return normalizeNotifyJobTiming(j, now)
}

// CreateNotifyJob validates and persists a new NotifyJob.
func (s *Store) CreateNotifyJob(j NotifyJob) (NotifyJob, error) {
	now := time.Now().UTC()
	nowISO := formatTimerUTC(now)
	if err := normalizeNotifyJobFields(&j, now); err != nil {
		return NotifyJob{}, err
	}
	if j.ID == "" {
		j.ID = randomHexID("nj")
	}
	j.CreatedAt = cmp.Or(j.CreatedAt, nowISO)
	j.UpdatedAt = nowISO

	sourcesBytes, _ := json.Marshal(j.Sources)
	if len(j.Sources) == 0 {
		sourcesBytes = []byte("[]")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(
		`INSERT INTO assistant_notify_jobs(
			id, title, description, mode, routing_action, sources_json, match_query, evaluator, debounce_seconds, auto_complete,
			channel_id, topic_id, session_id, interval_seconds, always_notify, priority, cooldown_seconds, indefinite, expires_at, auto_expire,
			status, status_reason, trigger_count, last_matched_at, last_checked_at, next_check_at, next_relevance_at,
			created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Title, j.Description, j.Mode, j.RoutingAction, string(sourcesBytes), j.MatchQuery, j.Evaluator, j.DebounceSeconds, boolToSQLiteInt(j.AutoComplete),
		j.ChannelID, j.TopicID, j.SessionID, j.IntervalSeconds, boolToSQLiteInt(j.AlwaysNotify), j.Priority, j.CooldownSeconds,
		boolToSQLiteInt(j.Indefinite), j.ExpiresAt, boolToSQLiteInt(j.AutoExpire),
		j.Status, j.StatusReason, j.TriggerCount, j.LastMatchedAt, j.LastCheckedAt, j.NextCheckAt, j.NextRelevanceAt,
		j.CreatedBy, j.CreatedAt, j.UpdatedAt,
	); err != nil {
		return NotifyJob{}, err
	}
	return j, nil
}

// GetNotifyJob returns one NotifyJob by ID.
func (s *Store) GetNotifyJob(id string) (*NotifyJob, error) {
	return getStoreRowByID(s, id, "notify job", `SELECT `+notifyJobSelectCols+` FROM assistant_notify_jobs WHERE id = ?`, scanNotifyJob)
}

func (s *Store) queryNotifyJobs(query string, args ...any) ([]NotifyJob, error) {
	return queryStoreRows(s, scanNotifyJob, query, args...)
}

// ListNotifyJobs returns active (or all) NotifyJobs sorted active-first by updated_at DESC.
func (s *Store) ListNotifyJobs(includeInactive bool) ([]NotifyJob, error) {
	where := `WHERE status = 'active'`
	if includeInactive {
		where = ``
	}
	return s.queryNotifyJobs(
		`SELECT ` + notifyJobSelectCols + ` FROM assistant_notify_jobs ` + where +
			` ORDER BY CASE status WHEN 'active' THEN 0 ELSE 1 END, updated_at DESC`,
	)
}

// ListDueScheduledNotifyJobs returns active schedule/hybrid jobs whose next_check_at <= nowISO.
func (s *Store) ListDueScheduledNotifyJobs(nowISO string) ([]NotifyJob, error) {
	return s.queryNotifyJobs(
		`SELECT `+notifyJobSelectCols+` FROM assistant_notify_jobs
		 WHERE status = 'active' AND mode IN ('schedule', 'hybrid') AND next_check_at != '' AND next_check_at <= ?
		 ORDER BY next_check_at ASC`,
		nowISO,
	)
}

// ListDueRelevanceNotifyJobs returns active auto-expiring jobs whose next_relevance_at <= nowISO.
func (s *Store) ListDueRelevanceNotifyJobs(nowISO string) ([]NotifyJob, error) {
	return s.queryNotifyJobs(
		`SELECT `+notifyJobSelectCols+` FROM assistant_notify_jobs
		 WHERE status = 'active' AND indefinite = 0 AND auto_expire = 1 AND next_relevance_at != '' AND next_relevance_at <= ?
		 ORDER BY next_relevance_at ASC`,
		nowISO,
	)
}

func setStringPtr(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func setIntPtr(dst *int, src *int) {
	if src != nil {
		*dst = *src
	}
}

func setBoolPtr(dst *bool, src *bool) {
	if src != nil {
		*dst = *src
	}
}

func applyNotifyJobPatch(j *NotifyJob, patch NotifyJobPatch) {
	setStringPtr(&j.Title, patch.Title)
	setStringPtr(&j.Description, patch.Description)
	setStringPtr(&j.Mode, patch.Mode)
	setStringPtr(&j.RoutingAction, patch.RoutingAction)
	if patch.Sources != nil {
		j.Sources = *patch.Sources
	}
	setStringPtr(&j.MatchQuery, patch.MatchQuery)
	setStringPtr(&j.Evaluator, patch.Evaluator)
	setIntPtr(&j.DebounceSeconds, patch.DebounceSeconds)
	setBoolPtr(&j.AutoComplete, patch.AutoComplete)
	setStringPtr(&j.ChannelID, patch.ChannelID)
	setStringPtr(&j.TopicID, patch.TopicID)
	setStringPtr(&j.SessionID, patch.SessionID)
	setIntPtr(&j.IntervalSeconds, patch.IntervalSeconds)
	setBoolPtr(&j.AlwaysNotify, patch.AlwaysNotify)
	setStringPtr(&j.Priority, patch.Priority)
	setIntPtr(&j.CooldownSeconds, patch.CooldownSeconds)
	if patch.Indefinite != nil {
		j.Indefinite = *patch.Indefinite
		if j.Indefinite {
			j.AutoExpire = false
			j.ExpiresAt = ""
		}
	}
	setStringPtr(&j.ExpiresAt, patch.ExpiresAt)
	setBoolPtr(&j.AutoExpire, patch.AutoExpire)
	if patch.Status != nil {
		j.Status = strings.ToLower(strings.TrimSpace(*patch.Status))
	}
	if patch.StatusReason != nil {
		j.StatusReason = truncateText(strings.TrimSpace(*patch.StatusReason), 240)
	}
}

// UpdateNotifyJob applies partial updates to a NotifyJob.
func (s *Store) UpdateNotifyJob(id string, patch NotifyJobPatch) (NotifyJob, error) {
	cur, err := s.GetNotifyJob(id)
	if err != nil {
		return NotifyJob{}, err
	}
	now := time.Now().UTC()
	nowISO := formatTimerUTC(now)
	prevInterval := cur.IntervalSeconds
	prevMode := cur.Mode
	applyNotifyJobPatch(cur, patch)
	if cur.Mode != prevMode || cur.IntervalSeconds != prevInterval {
		cur.NextCheckAt = ""
	}
	if err := normalizeNotifyJobFields(cur, now); err != nil {
		return NotifyJob{}, err
	}
	switch cur.Status {
	case NotifyJobStatusActive, NotifyJobStatusExpired, NotifyJobStatusCompleted:
	default:
		return NotifyJob{}, newErr(fmt.Sprintf("invalid status %q", cur.Status), http.StatusBadRequest)
	}
	if cur.Status != NotifyJobStatusActive {
		cur.NextCheckAt = ""
		cur.NextRelevanceAt = ""
	}
	cur.UpdatedAt = nowISO

	sourcesBytes, _ := json.Marshal(cur.Sources)
	if len(cur.Sources) == 0 {
		sourcesBytes = []byte("[]")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(
		`UPDATE assistant_notify_jobs SET
			title = ?, description = ?, mode = ?, routing_action = ?, sources_json = ?, match_query = ?, evaluator = ?, debounce_seconds = ?, auto_complete = ?,
			channel_id = ?, topic_id = ?, session_id = ?, interval_seconds = ?, always_notify = ?, priority = ?, cooldown_seconds = ?, indefinite = ?, expires_at = ?, auto_expire = ?,
			status = ?, status_reason = ?, next_check_at = ?, next_relevance_at = ?, updated_at = ?
		 WHERE id = ?`,
		cur.Title, cur.Description, cur.Mode, cur.RoutingAction, string(sourcesBytes), cur.MatchQuery, cur.Evaluator, cur.DebounceSeconds, boolToSQLiteInt(cur.AutoComplete),
		cur.ChannelID, cur.TopicID, cur.SessionID, cur.IntervalSeconds, boolToSQLiteInt(cur.AlwaysNotify), cur.Priority, cur.CooldownSeconds,
		boolToSQLiteInt(cur.Indefinite), cur.ExpiresAt, boolToSQLiteInt(cur.AutoExpire),
		cur.Status, cur.StatusReason, cur.NextCheckAt, cur.NextRelevanceAt, cur.UpdatedAt, cur.ID,
	); err != nil {
		return NotifyJob{}, err
	}
	return *cur, nil
}

// DeleteNotifyJob permanently removes a NotifyJob by ID.
func (s *Store) DeleteNotifyJob(id string) error {
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_notify_jobs WHERE id = ?`, cleanID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("notify job %q not found", cleanID), http.StatusNotFound)
	}
	return nil
}

// MarkNotifyJobChecked records a scheduled check run timestamp and schedules the next check.
func (s *Store) MarkNotifyJobChecked(id, checkedAt, nextCheckAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_notify_jobs SET last_checked_at = ?, next_check_at = ?, updated_at = ? WHERE id = ? AND status = 'active'`,
		checkedAt, nextCheckAt, checkedAt, strings.TrimSpace(id),
	)
	return err
}

// MarkNotifyJobRelevanceChecked updates next_relevance_at after a periodic Jev relevance check.
func (s *Store) MarkNotifyJobRelevanceChecked(id, nextRelevanceAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_notify_jobs SET next_relevance_at = ? WHERE id = ? AND status = 'active'`,
		nextRelevanceAt, strings.TrimSpace(id),
	)
	return err
}

// RecordNotifyJobMatch increments trigger_count and updates last_matched_at.
func (s *Store) RecordNotifyJobMatch(id, matchedAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_notify_jobs SET trigger_count = trigger_count + 1, last_matched_at = ?, updated_at = ? WHERE id = ?`,
		matchedAt, matchedAt, strings.TrimSpace(id),
	)
	return err
}

// RetireNotifyJob marks an active NotifyJob as expired or completed with a reason.
func (s *Store) RetireNotifyJob(id, status, reason, nowISO string) (NotifyJob, error) {
	cleanStatus := strings.ToLower(cmp.Or(strings.TrimSpace(status), NotifyJobStatusExpired))
	if cleanStatus != NotifyJobStatusExpired && cleanStatus != NotifyJobStatusCompleted {
		cleanStatus = NotifyJobStatusExpired
	}
	cleanReason := truncateText(strings.TrimSpace(reason), 240)
	s.mu.Lock()
	res, err := s.db.Exec(
		`UPDATE assistant_notify_jobs
		 SET status = ?, status_reason = ?, next_check_at = '', next_relevance_at = '', updated_at = ?
		 WHERE id = ? AND status = 'active'`,
		cleanStatus, cleanReason, nowISO, strings.TrimSpace(id),
	)
	if err != nil {
		s.mu.Unlock()
		return NotifyJob{}, err
	}
	n, _ := res.RowsAffected()
	s.mu.Unlock()
	if n == 0 {
		cur, gErr := s.GetNotifyJob(id)
		if gErr != nil {
			return NotifyJob{}, gErr
		}
		return *cur, nil
	}
	cur, gErr := s.GetNotifyJob(id)
	if gErr != nil {
		return NotifyJob{}, gErr
	}
	return *cur, nil
}

// ExpireDueNotifyJobs retires any active non-indefinite jobs past expires_at and returns retired jobs.
func (s *Store) ExpireDueNotifyJobs(nowISO string) ([]NotifyJob, error) {
	due, err := s.queryNotifyJobs(
		`SELECT `+notifyJobSelectCols+` FROM assistant_notify_jobs
		 WHERE status = 'active' AND indefinite = 0 AND expires_at != '' AND expires_at <= ?`,
		nowISO,
	)
	if err != nil || len(due) == 0 {
		return nil, err
	}
	retired := make([]NotifyJob, 0, len(due))
	for _, j := range due {
		if r, rErr := s.RetireNotifyJob(j.ID, NotifyJobStatusExpired, "Time limit reached", nowISO); rErr == nil {
			retired = append(retired, r)
		}
	}
	return retired, nil
}

// PruneInactiveNotifyJobs deletes expired/completed jobs older than cutoffISO.
func (s *Store) PruneInactiveNotifyJobs(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`DELETE FROM assistant_notify_jobs WHERE status != 'active' AND updated_at < ?`,
		cutoffISO,
	)
	return err
}

func (e *Engine) publishNotifyJobsUpdated(action string, job *NotifyJob) {
	if e == nil {
		return
	}
	data := map[string]any{"action": action}
	if job != nil {
		data["job"] = *job
		data["id"] = job.ID
	}
	e.publishEvent(StreamEvent{Type: "notify_jobs_updated", Data: data})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "notify_job", "action": action}})
}

// ListActiveNotifyJobs returns all currently active NotifyJobs after expiring any past time limits.
func (e *Engine) ListActiveNotifyJobs() []NotifyJob {
	if e == nil || e.store == nil {
		return []NotifyJob{}
	}
	nowISO := formatTimerUTC(time.Now().UTC())
	if retired, _ := e.store.ExpireDueNotifyJobs(nowISO); len(retired) > 0 {
		e.publishNotifyJobsUpdated("expired", nil)
	}
	jobs, err := e.store.ListNotifyJobs(false)
	if err != nil || jobs == nil {
		return []NotifyJob{}
	}
	return jobs
}

// ListNotifyJobs returns active (or all) NotifyJobs after expiring any past time limits.
func (e *Engine) ListNotifyJobs(includeInactive bool) ([]NotifyJob, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	nowISO := formatTimerUTC(time.Now().UTC())
	if retired, _ := e.store.ExpireDueNotifyJobs(nowISO); len(retired) > 0 {
		e.publishNotifyJobsUpdated("expired", nil)
	}
	jobs, err := e.store.ListNotifyJobs(includeInactive)
	if err != nil {
		return nil, err
	}
	if jobs == nil {
		jobs = []NotifyJob{}
	}
	return jobs, nil
}

// CreateNotifyJob creates a NotifyJob and broadcasts live UI updates.
func (e *Engine) CreateNotifyJob(j NotifyJob) (NotifyJob, error) {
	if e == nil || e.store == nil {
		return NotifyJob{}, newErr("assistant store unavailable", 503)
	}
	created, err := e.store.CreateNotifyJob(j)
	if err != nil {
		return NotifyJob{}, err
	}
	e.publishNotifyJobsUpdated("created", &created)
	return created, nil
}

// UpdateNotifyJob updates a NotifyJob and broadcasts live UI updates.
func (e *Engine) UpdateNotifyJob(id string, patch NotifyJobPatch) (NotifyJob, error) {
	if e == nil || e.store == nil {
		return NotifyJob{}, newErr("assistant store unavailable", 503)
	}
	updated, err := e.store.UpdateNotifyJob(id, patch)
	if err != nil {
		return NotifyJob{}, err
	}
	e.publishNotifyJobsUpdated("updated", &updated)
	return updated, nil
}

// CompleteNotifyJob marks a NotifyJob completed and broadcasts live UI updates.
func (e *Engine) CompleteNotifyJob(id, reason string) (NotifyJob, error) {
	if e == nil || e.store == nil {
		return NotifyJob{}, newErr("assistant store unavailable", 503)
	}
	completed, err := e.store.RetireNotifyJob(id, NotifyJobStatusCompleted, cmp.Or(strings.TrimSpace(reason), "Completed"), formatTimerUTC(time.Now().UTC()))
	if err != nil {
		return NotifyJob{}, err
	}
	e.publishNotifyJobsUpdated("completed", &completed)
	return completed, nil
}

// DeleteNotifyJob deletes a NotifyJob and broadcasts live UI updates.
func (e *Engine) DeleteNotifyJob(id string) error {
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", 503)
	}
	if err := e.store.DeleteNotifyJob(id); err != nil {
		return err
	}
	e.publishEvent(StreamEvent{Type: "notify_jobs_updated", Data: map[string]any{"action": "deleted", "id": strings.TrimSpace(id)}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "notify_job", "action": "deleted", "id": strings.TrimSpace(id)}})
	return nil
}

func notifyJobAcceptsEvents(mode string) bool {
	return mode == NotifyJobModeEvent || mode == NotifyJobModeHybrid
}

func notifyJobMatchesSourceToken(token, evType, evSource string) bool {
	switch token {
	case "", "*", "all":
		return true
	case "slack":
		return strings.HasPrefix(evType, "slack.") || strings.HasPrefix(evSource, "slack:")
	case "github":
		return strings.HasPrefix(evType, "github.") || strings.HasPrefix(evSource, "github")
	case "agent", "agents":
		return strings.HasPrefix(evType, "agent.") || strings.HasPrefix(evSource, "agent")
	case "infra":
		return strings.HasPrefix(evType, "infra.") || evSource == "infra"
	case "external":
		return strings.HasPrefix(evType, "external.")
	case "slacker":
		return strings.HasPrefix(evType, "slacker.") || strings.HasPrefix(evSource, "slacker")
	default:
		clean := strings.TrimSuffix(token, "*")
		return strings.HasPrefix(evType, clean) || strings.HasPrefix(evSource, clean)
	}
}

func notifyJobMatchesEventSource(j NotifyJob, ev events.Event) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	evSource := strings.ToLower(strings.TrimSpace(ev.Source))
	explicitExact := slices.Contains(j.Sources, evType)
	if !explicitExact {
		if evType == "slack.self" || evType == "slack.message_deleted" || evType == "slack.reaction" ||
			evType == "slack.reconcile_ambiguous" ||
			evType == "agent.watch" || evType == "agent.handoff" || isNoisyGitHubEvent(ev) {
			return false
		}
	}
	if len(j.Sources) == 0 {
		return true
	}
	for _, src := range j.Sources {
		if notifyJobMatchesSourceToken(src, evType, evSource) {
			return true
		}
	}
	return false
}

func notifyJobInCooldown(j NotifyJob, now time.Time) bool {
	if j.CooldownSeconds <= 0 || strings.TrimSpace(j.LastMatchedAt) == "" {
		return false
	}
	last, ok := parseMessageTime(j.LastMatchedAt)
	if !ok {
		return false
	}
	return now.UTC().Sub(last.UTC()) < time.Duration(j.CooldownSeconds)*time.Second
}

func (e *Engine) notifyJobInFlightCooldown(j NotifyJob, now time.Time) bool {
	if e == nil || j.CooldownSeconds <= 0 {
		return false
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.notifyJobInFlight == nil {
		return false
	}
	ts := e.notifyJobInFlight[j.ID]
	return !ts.IsZero() && now.Sub(ts) < time.Duration(j.CooldownSeconds)*time.Second
}

func (e *Engine) markNotifyJobInFlight(matched []MatchedNotifyJob, now time.Time) {
	if e == nil || len(matched) == 0 {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.notifyJobInFlight == nil {
		e.notifyJobInFlight = make(map[string]time.Time)
	}
	cutoff := now.Add(-24 * time.Hour)
	for k, ts := range e.notifyJobInFlight {
		if ts.Before(cutoff) {
			delete(e.notifyJobInFlight, k)
		}
	}
	for _, m := range matched {
		if m.ID != "" {
			e.notifyJobInFlight[m.ID] = now
		}
	}
}

func (e *Engine) recentNotifyJobEval(jobID string, ev events.Event, now time.Time) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	evKey := cmp.Or(strings.TrimSpace(ev.DedupeKey), strings.TrimSpace(ev.Subject), fmt.Sprint(ev.ID))
	if strings.HasPrefix(evType, "agent.") {
		sid := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject)))
		st := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
		if sid != "" {
			evKey = sid + ":" + st
		}
	}
	key := jobID + ":" + evKey
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.notifyJobRecentEval == nil {
		e.notifyJobRecentEval = make(map[string]time.Time)
	}
	cutoff := now.Add(-notifyJobRecentEvalWindow)
	for k, ts := range e.notifyJobRecentEval {
		if ts.Before(cutoff) {
			delete(e.notifyJobRecentEval, k)
		}
	}
	if ts := e.notifyJobRecentEval[key]; !ts.IsZero() && now.Sub(ts) < notifyJobRecentEvalWindow {
		return true
	}
	e.notifyJobRecentEval[key] = now
	return false
}

func (e *Engine) filterCandidateNotifyJobsForEvent(ev events.Event, jobs []NotifyJob, now time.Time) []NotifyJob {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	evSessID := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	out := make([]NotifyJob, 0, len(jobs))
	for _, j := range jobs {
		if j.Status != NotifyJobStatusActive || !notifyJobAcceptsEvents(j.Mode) {
			continue
		}
		if j.SessionID != "" && strings.HasPrefix(evType, "agent.") && !strings.EqualFold(j.SessionID, evSessID) {
			continue
		}
		if notifyJobInCooldown(j, now) || e.notifyJobInFlightCooldown(j, now) || !notifyJobMatchesEventSource(j, ev) {
			continue
		}
		if j.MatchQuery != "" && !matchStreamQuery(j.MatchQuery, ev) {
			continue
		}
		if e.recentNotifyJobEval(j.ID, ev, now) {
			continue
		}
		out = append(out, j)
	}
	return out
}

func buildNotifyJobEventState(ev events.Event) map[string]any {
	state := map[string]any{
		"type":     ev.Type,
		"severity": ev.Severity,
		"source":   ev.Source,
		"actor":    ev.Actor,
		"subject":  ev.Subject,
		"title":    truncateText(ev.Title, 200),
		"summary":  truncateText(ev.Summary, 400),
	}
	if len(ev.Payload) > 0 {
		compact := make(map[string]any)
		for _, k := range []string{"account", "channel_id", "channel_name", "channel_type", "text", "message", "repo", "branch", "cwd", "status", "state", "old_state", "new_state", "session_id", "name", "title", "git_diff_stat", "last_assistant"} {
			if v, ok := ev.Payload[k]; ok && v != nil {
				if s, isStr := v.(string); isStr {
					compact[k] = truncateText(s, 400)
				} else {
					compact[k] = v
				}
			}
		}
		if len(compact) > 0 {
			state["payload"] = compact
		}
	}
	return state
}

func isStaticBoundTopicID(topicID string) bool {
	clean := strings.TrimSpace(topicID)
	return clean != "" && !strings.EqualFold(clean, NotifyJobTopicAuto)
}

func notifyJobWantsAutoTopic(j NotifyJob) bool {
	if strings.EqualFold(strings.TrimSpace(j.TopicID), NotifyJobTopicAuto) {
		return true
	}
	return strings.TrimSpace(j.TopicID) == "" &&
		(j.RoutingAction == NotifyJobActionAttachContext || j.RoutingAction == NotifyJobActionResolve)
}

func buildNotifyJobDecisionQuestions(batch []NotifyJob) []DecisionQuestion {
	questions := make([]DecisionQuestion, 0, len(batch)+1)
	for _, j := range batch {
		actionVerb := "notify the user now"
		switch j.RoutingAction {
		case NotifyJobActionIgnore:
			actionVerb = "suppress/ignore this event now"
		case NotifyJobActionAttachContext:
			actionVerb = "attach this event as context to a topic"
		case NotifyJobActionResolve:
			actionVerb = "resolve/clear attention on a matching topic"
		case NotifyJobActionWake:
			actionVerb = "wake the assistant for this event"
		}
		questions = append(questions, DecisionQuestion{
			ID:   "job_" + j.ID,
			Type: "noul",
			Instructions: fmt.Sprintf(
				"Notification/Routing Rule %q: %s\nDoes this incoming event satisfy this rule's criteria to %s? "+
					"Answer true ONLY when the event clearly matches the rule's criteria.",
				j.Title, truncateText(j.Description, 500), actionVerb,
			),
			Criteria: map[string]string{
				"true":  "Event clearly matches this rule's criteria",
				"false": "Event is unrelated, routine noise, or does not clearly match this rule",
			},
		})
	}
	return questions
}

func collectMatchedNotifyJobs(batch []NotifyJob, ans map[string]DecisionAnswer) []MatchedNotifyJob {
	var matched []MatchedNotifyJob
	for _, j := range batch {
		a, ok := ans["job_"+j.ID]
		if !ok {
			continue
		}
		p := a.Prob("true")
		if p < notifyJobMatchMinProb {
			continue
		}
		matched = append(matched, MatchedNotifyJob{
			ID:            j.ID,
			Title:         j.Title,
			Description:   j.Description,
			Priority:      j.Priority,
			Confidence:    p,
			Mode:          j.Mode,
			RoutingAction: cmp.Or(j.RoutingAction, NotifyJobActionNotify),
			AutoComplete:  j.AutoComplete,
		})
	}
	return matched
}

func (e *Engine) evaluateNotifyJobBatchWithJev(ctx context.Context, ev events.Event, batch []NotifyJob) ([]MatchedNotifyJob, *Topic) {
	if e == nil || e.llm == nil || len(batch) == 0 {
		return nil, nil
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || strings.TrimSpace(rtCfg.APIKey) == "" || strings.TrimSpace(rtCfg.Models.Decision) == "" {
		return nil, nil
	}
	wantsTopic := slices.ContainsFunc(batch, notifyJobWantsAutoTopic)
	var boundTop *Topic
	var candMap map[string]Topic
	var openTopics []map[string]any
	var criteria map[string]string
	if wantsTopic {
		if bt, ok := e.findBoundTopicForBatch([]events.Event{ev}); ok {
			boundTop = bt
		} else {
			explicitCh := explicitEventTargetChannel(e.Config().Events, ev)
			candMap, openTopics, criteria = e.loadCandidateOpenTopics(10, explicitCh)
		}
	}

	questions := buildNotifyJobDecisionQuestions(batch)
	state := map[string]any{"event": buildNotifyJobEventState(ev)}
	if len(openTopics) > 0 {
		state["open_topics"] = openTopics
		questions = append(questions, buildMatchedTopicQuestion(criteria))
	}
	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "notify_jobs",
		Stream: "notify_jobs.match",
	})
	ans, dErr := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if dErr != nil {
		return nil, boundTop
	}
	matched := collectMatchedNotifyJobs(batch, ans)
	matchedTop := boundTop
	if matchedTop == nil && len(candMap) > 0 {
		if mt, ok := ans["matched_topic"]; ok {
			if top, _, ok := selectMatchedOpenTopic(mt, candMap); ok {
				matchedTop = &top
			}
		}
	}
	return matched, matchedTop
}

func buildNotifyJobEventPrompt(ev events.Event, matched []MatchedNotifyJob, targetCh string) string {
	var b strings.Builder
	names := make([]string, 0, len(matched))
	for _, m := range matched {
		names = append(names, fmt.Sprintf("%q (%s)", m.Title, m.ID))
	}
	fmt.Fprintf(&b, "Inbound event matched active Notification Job(s): %s.\n", strings.Join(names, ", "))
	for _, m := range matched {
		fmt.Fprintf(&b, "- Criteria (%s): %s\n", m.Title, truncateText(m.Description, 300))
	}
	body := fmt.Sprintf("Event [%s] severity=%s source=%s subject=%s\nTitle: %s\nSummary: %s",
		ev.Type, cmp.Or(ev.Severity, "info"), ev.Source, ev.Subject, ev.Title, ev.Summary)
	if len(ev.Payload) > 0 {
		if raw, err := json.Marshal(ev.Payload); err == nil {
			body += "\nPayload: " + truncateText(string(raw), 700)
		}
	}
	b.WriteString(wrapUntrustedEventData(body))
	if len(matched) > 0 && matched[0].RoutingAction == NotifyJobActionWake {
		fmt.Fprintf(&b, "\nRun brief read-only verification if helpful (e.g. `fleet_slack_read` or `fleet_inspect_agent`). "+
			"If this is a false positive or already resolved, reply exact `%s`. "+
			"Otherwise summarize or take the next step concisely in #%s with a 1-line headline (<=80 chars) + <=3 short bullets.",
			SilentTurnToken, targetCh)
	} else {
		fmt.Fprintf(&b, "\nRun brief read-only verification if helpful (e.g. `fleet_slack_read` or `fleet_inspect_agent`). "+
			"If this is a false positive or already resolved, reply exact `%s`. "+
			"Otherwise notify the user concisely in #%s with a 1-line headline (<=80 chars) + <=3 short bullets.",
			SilentTurnToken, targetCh)
	}
	return b.String()
}

func (e *Engine) recordNotifyJobMatches(matched []MatchedNotifyJob, now time.Time) {
	if e == nil || e.store == nil || len(matched) == 0 {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	for _, mj := range matched {
		_ = e.store.RecordNotifyJobMatch(mj.ID, nowISO)
	}
	e.publishNotifyJobsUpdated("matched", nil)
}

func (e *Engine) resolveNotifyJobTargetTopic(primary NotifyJob, autoMatched *Topic, ev events.Event) (string, *Channel, string, *Topic) {
	if isStaticBoundTopicID(primary.TopicID) {
		chID := cmp.Or(strings.TrimSpace(primary.ChannelID), "general")
		ch, cErr := e.store.GetChannel(chID)
		if cErr != nil || ch == nil {
			chID = "general"
			ch, _ = e.store.GetChannel(chID)
		}
		var topicID string
		var top *Topic
		if ch != nil {
			topicID = e.resumeTopicByID(*ch, primary.TopicID)
			if topicID != "" {
				top, _ = e.store.GetTopic(topicID)
			}
		}
		return chID, ch, topicID, top
	}
	if notifyJobWantsAutoTopic(primary) && autoMatched != nil {
		ch, cErr := e.store.GetChannel(autoMatched.ChannelID)
		if cErr == nil && ch != nil {
			if tid := e.resumeTopicByID(*ch, autoMatched.ID); tid != "" {
				top, _ := e.store.GetTopic(tid)
				return ch.ID, ch, tid, top
			}
		}
	}
	chID := cmp.Or(strings.TrimSpace(primary.ChannelID), "general")
	ch, cErr := e.store.GetChannel(chID)
	if cErr != nil || ch == nil {
		chID = "general"
		ch, _ = e.store.GetChannel(chID)
	}
	var topicID string
	var top *Topic
	if ch != nil {
		topicID = e.resolveEventTopicID(*ch, ev)
		if topicID != "" {
			top, _ = e.store.GetTopic(topicID)
		}
	}
	return chID, ch, topicID, top
}

func (e *Engine) evaluateAndDispatchNotifyJobsForEvent(ctx context.Context, cfg Config, ev events.Event, now time.Time) bool {
	if e == nil || e.store == nil {
		return false
	}
	if eventMatchesMutes(ev, e.loadEventMutes(now)) {
		return false
	}
	nowISO := formatTimerUTC(now.UTC())
	if retired, _ := e.store.ExpireDueNotifyJobs(nowISO); len(retired) > 0 {
		e.publishNotifyJobsUpdated("expired", nil)
	}
	active, err := e.store.ListNotifyJobs(false)
	if err != nil || len(active) == 0 {
		return false
	}
	candidates := e.filterCandidateNotifyJobsForEvent(ev, active, now)
	if len(candidates) == 0 {
		return false
	}
	var immediate []NotifyJob
	var debouncedCount int
	skipDebounce := ev.Source == "stream_debounce"
	for _, j := range candidates {
		if !skipDebounce && j.DebounceSeconds > 0 && e.eventStream != nil {
			e.eventStream.bufferRuleEvent(j, ev, now)
			debouncedCount++
			continue
		}
		immediate = append(immediate, j)
	}
	if len(immediate) == 0 {
		return debouncedCount > 0
	}
	return e.evaluateImmediateNotifyJobs(ctx, cfg, ev, immediate, now) || debouncedCount > 0
}

func (e *Engine) matchNotifyJobCandidates(ctx context.Context, ev events.Event, candidates []NotifyJob) ([]MatchedNotifyJob, *Topic) {
	var matched []MatchedNotifyJob
	var autoMatchedTopic *Topic
	var jevBatch, llmBatch []NotifyJob
	for _, j := range candidates {
		switch strings.ToLower(cmp.Or(j.Evaluator, NotifyJobEvaluatorJev)) {
		case NotifyJobEvaluatorDeterministic:
			matched = append(matched, MatchedNotifyJob{
				ID:            j.ID,
				Title:         j.Title,
				Description:   j.Description,
				Priority:      j.Priority,
				Confidence:    1.0,
				Mode:          j.Mode,
				RoutingAction: cmp.Or(j.RoutingAction, NotifyJobActionNotify),
				AutoComplete:  j.AutoComplete,
			})
		case NotifyJobEvaluatorHaiku, NotifyJobEvaluatorLLM:
			llmBatch = append(llmBatch, j)
		default:
			jevBatch = append(jevBatch, j)
		}
	}
	for i := 0; i < len(jevBatch); i += notifyJobEvalBatchSize {
		end := min(i+notifyJobEvalBatchSize, len(jevBatch))
		m, top := e.evaluateNotifyJobBatchWithJev(ctx, ev, jevBatch[i:end])
		matched = append(matched, m...)
		if autoMatchedTopic == nil && top != nil {
			autoMatchedTopic = top
		}
	}
	for _, j := range llmBatch {
		if m, ok := e.evaluateNotifyJobWithLLM(ctx, ev, j); ok {
			matched = append(matched, m)
		}
	}
	return matched, autoMatchedTopic
}

func (e *Engine) retireAutoCompletedNotifyJobs(matched []MatchedNotifyJob, nowISO string) {
	for _, m := range matched {
		if m.AutoComplete {
			if r, rErr := e.store.RetireNotifyJob(m.ID, NotifyJobStatusCompleted, "Auto-completed on match", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
		}
	}
}

func (e *Engine) applyMatchedNotifyJobNonWakeAction(ctx context.Context, action string, primary NotifyJob, matched []MatchedNotifyJob, targetTop *Topic, chID, topicID string, ev events.Event, now time.Time) (handled bool, ok bool) {
	nowISO := formatTimerUTC(now.UTC())
	switch action {
	case NotifyJobActionIgnore:
		e.recordNotifyJobMatches(matched, now)
		e.retireAutoCompletedNotifyJobs(matched, nowISO)
		_ = e.recordNoiseDigest(chID, "notify_job_ignore", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
			"decision": "notify_job_ignore", "matched_notify_jobs": matched, "event_type": ev.Type,
		}})
		return true, true
	case NotifyJobActionAttachContext:
		if targetTop == nil {
			return true, false
		}
		e.bindBatchTopicsAndSessions(targetTop.ID, []events.Event{ev})
		e.appendSilentTopicNote(*targetTop, "event_context", formatEventContextNote([]events.Event{ev}, primary.Title))
		e.recordNotifyJobMatches(matched, now)
		e.retireAutoCompletedNotifyJobs(matched, nowISO)
		_ = e.recordSilentActionDigest(targetTop.ChannelID, targetTop.ID, "notify_job_attach", []events.Event{ev})
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: targetTop.ChannelID, TopicID: targetTop.ID, Data: map[string]any{
			"decision": "notify_job_attach_context", "matched_notify_jobs": matched, "event_type": ev.Type,
		}})
		return true, true
	case NotifyJobActionResolve:
		if targetTop == nil {
			return true, false
		}
		e.bindBatchTopicsAndSessions(targetTop.ID, []events.Event{ev})
		e.applyEventTopicResolution(ctx, *targetTop, formatEventResolveNote([]events.Event{ev}, primary.Title))
		e.recordNotifyJobMatches(matched, now)
		e.retireAutoCompletedNotifyJobs(matched, nowISO)
		_ = e.recordSilentActionDigest(targetTop.ChannelID, targetTop.ID, "notify_job_resolve", []events.Event{ev})
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: targetTop.ChannelID, TopicID: targetTop.ID, Data: map[string]any{
			"decision": "notify_job_resolve", "matched_notify_jobs": matched, "event_type": ev.Type,
		}})
		return true, true
	default:
		return false, false
	}
}

func (e *Engine) evaluateImmediateNotifyJobs(ctx context.Context, cfg Config, ev events.Event, candidates []NotifyJob, now time.Time) bool {
	if len(candidates) == 0 {
		return false
	}
	matched, autoMatchedTopic := e.matchNotifyJobCandidates(ctx, ev, candidates)
	if len(matched) == 0 {
		return false
	}
	primary := candidates[0]
	for _, c := range candidates {
		if c.ID == matched[0].ID {
			primary = c
			break
		}
	}
	action := cmp.Or(primary.RoutingAction, NotifyJobActionNotify)
	chID, _, topicID, targetTop := e.resolveNotifyJobTargetTopic(primary, autoMatchedTopic, ev)
	if handled, ok := e.applyMatchedNotifyJobNonWakeAction(ctx, action, primary, matched, targetTop, chID, topicID, ev, now); handled {
		return ok
	}

	trusted := e.isEventTrusted(ev)
	payload := map[string]any{
		"event_id":              ev.ID,
		"event_type":            ev.Type,
		"subject":               ev.Subject,
		"matched_notify_jobs":   matched,
		"critical_system_alert": isCriticalSystemEvent(ev),
		"untrusted_event":       !trusted,
		"prompt":                buildNotifyJobEventPrompt(ev, matched, chID),
	}
	e.attachEventBindings(topicID, ev, payload)
	dedupe := fmt.Sprintf("nj-ev:%s:%d:%d", matched[0].ID, ev.ID, now.UTC().UnixNano())
	if inboxEv, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "event", dedupe, payload, ""); qErr == nil && ins {
		_ = e.recordEscalatedDigest(chID, topicID, inboxEv.ID, "notify_job", []events.Event{ev})
		e.markNotifyJobInFlight(matched, now)
		e.retireAutoCompletedNotifyJobs(matched, formatTimerUTC(now.UTC()))
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
			"decision":            "notify_job",
			"matched_notify_jobs": matched,
			"event_type":          ev.Type,
		}})
		e.notify()
		return true
	}
	_ = cfg
	return false
}

func buildNotifyJobSchedulePrompt(j NotifyJob, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scheduled Notification Job %q (id=%s, mode=%s, now=%s).\n", j.Title, j.ID, j.Mode, now.UTC().Format(time.RFC3339))
	if j.SessionID != "" {
		fmt.Fprintf(&b, "Target session: %s\n", j.SessionID)
	}
	fmt.Fprintf(&b, "Criteria / Task: %s\n", j.Description)
	if j.AlwaysNotify {
		fmt.Fprintf(&b, "Instructions: Use read-only inspection tools (`fleet_list_agents`, `fleet_inspect_agent`, `fleet_session_events`, etc.; do NOT send status-check `fleet_follow_up` pokes) to check progress and write a concise summary (1-line headline <=80 chars + <=4 short bullets). "+
			"If the monitored work is completely finished and no further summaries are needed, call `fleet_notify_job(action=\"complete\", id=%q, reason=\"...\")` alongside your final summary.", j.ID)
	} else {
		fmt.Fprintf(&b, "Instructions: Run read-only checks relevant to this job (including active MCP tools if applicable). Avoid repeating items already reported earlier in this topic. "+
			"If nothing new matches the criteria, reply exact `%s` (suppressed silently). "+
			"If something new matches, deliver a concise headline (<=80 chars) + <=3 short bullets. "+
			"If the job's goal has concluded, call `fleet_notify_job(action=\"complete\", id=%q, reason=\"...\")`.", SilentTurnToken, j.ID)
	}
	return b.String()
}

func (e *Engine) dispatchDueNotifyJobs(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	due, err := e.store.ListDueScheduledNotifyJobs(nowISO)
	if err != nil || len(due) == 0 {
		return
	}
	for _, j := range due {
		if !j.Indefinite && j.ExpiresAt != "" && nowISO >= j.ExpiresAt {
			if r, rErr := e.store.RetireNotifyJob(j.ID, NotifyJobStatusExpired, "Time limit reached", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("expired", &r)
			}
			continue
		}
		if isStaticBoundTopicID(j.TopicID) && !e.notifyJobTopicActive(j.TopicID) {
			if r, rErr := e.store.RetireNotifyJob(j.ID, NotifyJobStatusCompleted, "Bound topic resolved", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
			continue
		}
		interval := max(j.IntervalSeconds, notifyJobMinIntervalSeconds)
		nextCheck := formatTimerUTC(now.UTC().Add(time.Duration(interval) * time.Second))
		chID := cmp.Or(strings.TrimSpace(j.ChannelID), "general")
		targetTopicID := ""
		if isStaticBoundTopicID(j.TopicID) {
			targetTopicID = j.TopicID
		}
		evPayload := map[string]any{
			"notify_job_id": j.ID,
			"channel_id":    chID,
			"topic_id":      targetTopicID,
			"session_id":    j.SessionID,
			"always_notify": j.AlwaysNotify,
			"auto_complete": j.AutoComplete,
			"dedupe_key":    fmt.Sprintf("nj:%s:%s", j.ID, nowISO),
			"matched_notify_jobs": []MatchedNotifyJob{{
				ID:            j.ID,
				Title:         j.Title,
				Description:   j.Description,
				Priority:      j.Priority,
				Confidence:    1.0,
				Mode:          j.Mode,
				RoutingAction: cmp.Or(j.RoutingAction, NotifyJobActionNotify),
				AutoComplete:  j.AutoComplete,
			}},
			"prompt": buildNotifyJobSchedulePrompt(j, now),
		}
		_ = e.store.MarkNotifyJobChecked(j.ID, nowISO, nextCheck)
		e.emitScheduledEvent(ctx, events.Event{
			Type:        "schedule.rule_check",
			Severity:    "info",
			Source:      "scheduler",
			Actor:       j.ID,
			Subject:     cmp.Or(j.SessionID, j.ID),
			ChannelHint: chID,
			DedupeKey:   fmt.Sprintf("sched-nj:%s:%s", j.ID, nowISO),
			Title:       fmt.Sprintf("Scheduled rule check: %s", j.Title),
			Summary:     truncateText(j.Description, 200),
			Payload:     evPayload,
			CreatedAt:   nowISO,
		})
	}
}

func (e *Engine) notifyJobTopicActive(topicID string) bool {
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil {
		return false
	}
	return top.Status == TopicStatusOngoing
}

func (e *Engine) sweepNotifyJobs(ctx context.Context, now time.Time, tickCount int) {
	if e == nil || e.store == nil {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	if retired, _ := e.store.ExpireDueNotifyJobs(nowISO); len(retired) > 0 {
		e.publishNotifyJobsUpdated("expired", nil)
	}
	e.sweepBoundNotifyJobs(nowISO)
	if tickCount%4 == 2 {
		e.sweepNotifyJobRelevance(ctx, now)
	}
	if tickCount%120 == 3 {
		cutoff := formatTimerUTC(now.UTC().Add(-time.Duration(notifyJobInactiveRetentionDays) * 24 * time.Hour))
		_ = e.store.PruneInactiveNotifyJobs(cutoff)
	}
}

func (e *Engine) sweepBoundNotifyJobs(nowISO string) {
	active, err := e.store.ListNotifyJobs(false)
	if err != nil || len(active) == 0 {
		return
	}
	var sessionStates map[string]string
	for _, j := range active {
		if isStaticBoundTopicID(j.TopicID) && !e.notifyJobTopicActive(j.TopicID) {
			if r, rErr := e.store.RetireNotifyJob(j.ID, NotifyJobStatusCompleted, "Bound topic resolved", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
			continue
		}
		if j.SessionID == "" || e.deps == nil {
			continue
		}
		if sessionStates == nil {
			sessionStates = make(map[string]string)
			if snaps, sErr := e.listAttentionAgentSnapshots(); sErr == nil {
				for _, s := range snaps {
					sessionStates[s.SessionID] = strings.ToLower(strings.TrimSpace(s.State))
				}
			} else {
				continue
			}
		}
		st, exists := sessionStates[j.SessionID]
		if !exists || st == "closed" {
			if r, rErr := e.store.RetireNotifyJob(j.ID, NotifyJobStatusCompleted, "Monitored session ended", nowISO); rErr == nil {
				e.publishNotifyJobsUpdated("completed", &r)
			}
		}
	}
}

func (e *Engine) sweepNotifyJobRelevance(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil || e.llm == nil {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	due, err := e.store.ListDueRelevanceNotifyJobs(nowISO)
	if err != nil || len(due) == 0 {
		return
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || strings.TrimSpace(rtCfg.APIKey) == "" || strings.TrimSpace(rtCfg.Models.Decision) == "" {
		return
	}

	var agentSnapSummary []map[string]string
	if e.deps != nil {
		if snaps, sErr := e.listAttentionAgentSnapshots(); sErr == nil {
			for _, s := range snaps[:min(len(snaps), 12)] {
				agentSnapSummary = append(agentSnapSummary, map[string]string{
					"session_id": s.SessionID,
					"name":       s.Name,
					"state":      s.State,
					"repo":       s.Repo,
				})
			}
		}
	}

	nextCheck := formatTimerUTC(now.UTC().Add(notifyJobRelevanceCheckEvery))
	for i := 0; i < len(due); i += notifyJobEvalBatchSize {
		end := min(i+notifyJobEvalBatchSize, len(due))
		batch := due[i:end]
		questions := make([]DecisionQuestion, 0, len(batch))
		jobStates := make([]map[string]any, 0, len(batch))
		for _, j := range batch {
			questions = append(questions, DecisionQuestion{
				ID:   "rel_" + j.ID,
				Type: "noul",
				Instructions: fmt.Sprintf(
					"Is Notification Job %q (%s) still relevant and worth keeping active? "+
						"Answer false ONLY if it clearly refers to finished, closed, or obsolete work (e.g. a task or session that has already ended).",
					j.Title, truncateText(j.Description, 400),
				),
				Criteria: map[string]string{
					"true":  "Job is still relevant or ongoing",
					"false": "Job is clearly obsolete or its target task/session has finished",
				},
			})
			jobStates = append(jobStates, map[string]any{
				"id":              j.ID,
				"title":           j.Title,
				"mode":            j.Mode,
				"created_at":      j.CreatedAt,
				"expires_at":      j.ExpiresAt,
				"trigger_count":   j.TriggerCount,
				"last_matched_at": j.LastMatchedAt,
			})
		}
		state := map[string]any{
			"now":           nowISO,
			"jobs":          jobStates,
			"live_sessions": agentSnapSummary,
		}
		tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
			Lane:   "background",
			Module: "notify_jobs",
			Stream: "notify_jobs.relevance",
		})
		ans, dErr := e.llm.DecideState(tCtx, rtCfg, state, questions)
		cancel()
		if dErr != nil {
			continue
		}
		for _, j := range batch {
			a, ok := ans["rel_"+j.ID]
			if !ok {
				_ = e.store.MarkNotifyJobRelevanceChecked(j.ID, nextCheck)
				continue
			}
			if a.Prob("true") < notifyJobStillRelevantMinProb {
				if r, rErr := e.store.RetireNotifyJob(j.ID, NotifyJobStatusExpired, "Auto-retired: no longer relevant", nowISO); rErr == nil {
					e.publishNotifyJobsUpdated("expired", &r)
				}
			} else {
				_ = e.store.MarkNotifyJobRelevanceChecked(j.ID, nextCheck)
			}
		}
	}
}

func extractMatchedNotifyJobs(payload map[string]any) []MatchedNotifyJob {
	raw, ok := payload["matched_notify_jobs"]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []MatchedNotifyJob
	if json.Unmarshal(b, &out) != nil || len(out) == 0 {
		return nil
	}
	return out
}

func (e *Engine) finalizeMatchedNotifyJobs(ctx context.Context, cfg Config, ch Channel, opts turnOptions, msg Message, discordNotified bool) {
	if e == nil || e.store == nil || len(opts.MatchedNotifyJobs) == 0 {
		return
	}
	nowISO := formatTimerUTC(time.Now().UTC())
	priority := "normal"
	for _, mj := range opts.MatchedNotifyJobs {
		_ = e.store.RecordNotifyJobMatch(mj.ID, nowISO)
		if strings.EqualFold(mj.Priority, "urgent") {
			priority = "urgent"
		}
	}
	e.publishNotifyJobsUpdated("matched", nil)

	if !hasPingNotifyJob(opts.MatchedNotifyJobs) {
		return
	}
	title := cmp.Or(matchedNotifyJobTitles(opts.MatchedNotifyJobs), "Notification")
	body := cmp.Or(extractNotificationHeadline(msg.Content), truncateText(strings.TrimSpace(msg.Content), 240))
	if item, err := e.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     ch.ID,
		Priority:      priority,
		Title:         title,
		Body:          body,
		Actionable:    true,
		TimeSensitive: priority == "urgent",
	}); err == nil {
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: ch.ID, Data: item})
		if discordNotified || e.IsMessageRead(ch.ID, msg.ID) {
			_ = e.store.MarkOutboxDelivered(item.ID)
		} else if cfg.Notifications.Enabled && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority) {
			e.dispatchOutboxNotification(ctx, item)
		}
	}
}

func stringSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if clean := strings.TrimSpace(p); clean != "" {
				out = append(out, clean)
			}
		}
		return out
	default:
		return nil
	}
}

func floatArg(args map[string]any, key string) float64 {
	raw, ok := args[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}

func resolveNotifyJobExpiresAt(args map[string]any, now time.Time) string {
	if exp := strings.TrimSpace(strArg(args, "expires_at")); exp != "" {
		return exp
	}
	if hrs := floatArg(args, "duration_hours"); hrs > 0 {
		return formatTimerUTC(now.UTC().Add(time.Duration(hrs * float64(time.Hour))))
	}
	if mins := floatArg(args, "duration_minutes"); mins > 0 {
		return formatTimerUTC(now.UTC().Add(time.Duration(mins * float64(time.Minute))))
	}
	return ""
}

func resolveNotifyJobIntervalSec(args map[string]any) int {
	if sec := intArg(args, "interval_seconds", 0); sec > 0 {
		return sec
	}
	if mins := floatArg(args, "interval_minutes"); mins > 0 {
		return int(mins * 60)
	}
	return 0
}

func (e *Engine) execFleetNotifyJobTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "list"))
	if isUntrustedEventTurn(tctx) && action != "list" {
		return nil, newErr("fleet_notify_job writes are forbidden during event-triggered turns", http.StatusForbidden)
	}
	if tctx != nil && tctx.Source == "notify_job" && action != "list" && action != "complete" {
		return nil, newErr("notify_job turns may only list or complete notification jobs", http.StatusForbidden)
	}

	switch action {
	case "list":
		jobs, err := e.ListNotifyJobs(boolArg(args, "include_inactive"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"jobs": jobs, "count": len(jobs)}, nil
	case "create":
		return e.execCreateNotifyJobTool(args, tctx)
	case "update":
		return e.execUpdateNotifyJobTool(args, tctx)
	case "complete":
		id := strings.TrimSpace(strArg(args, "id"))
		if id == "" {
			return nil, newErr("id is required for complete", http.StatusBadRequest)
		}
		job, err := e.CompleteNotifyJob(id, strArg(args, "reason"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "completed", "job": job}, nil
	case "remove", "delete":
		id := strings.TrimSpace(strArg(args, "id"))
		if id == "" {
			return nil, newErr("id is required for remove", http.StatusBadRequest)
		}
		if err := e.DeleteNotifyJob(id); err != nil {
			return nil, err
		}
		return map[string]any{"status": "removed", "id": id}, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_notify_job action %q", action), http.StatusBadRequest)
	}
}

func (e *Engine) execCreateNotifyJobTool(args map[string]any, tctx *toolExecContext) (any, error) {
	now := time.Now().UTC()
	sources := stringSliceArg(args, "sources")
	intervalSec := resolveNotifyJobIntervalSec(args)
	mode := strings.ToLower(strings.TrimSpace(strArg(args, "mode")))
	if mode == "" {
		switch {
		case intervalSec > 0 && len(sources) > 0:
			mode = NotifyJobModeHybrid
		case intervalSec > 0:
			mode = NotifyJobModeSchedule
		default:
			mode = NotifyJobModeEvent
		}
	}
	chID := strings.TrimSpace(strArg(args, "channel_id"))
	if chID == "" && tctx != nil {
		chID = strings.TrimSpace(tctx.ChannelID)
	}
	chID = cmp.Or(chID, "general")
	topicID := strings.TrimSpace(strArg(args, "topic_id"))
	if strings.EqualFold(topicID, "current") && tctx != nil {
		topicID = strings.TrimSpace(tctx.TopicID)
	}
	indefinite := boolArg(args, "indefinite")
	autoExpire := !indefinite
	if _, has := args["auto_expire"]; has {
		autoExpire = boolArg(args, "auto_expire")
	}
	expiresAt := ""
	if !indefinite {
		expiresAt = resolveNotifyJobExpiresAt(args, now)
	}
	createdBy := "chat"
	if tctx != nil && tctx.Source != "" {
		createdBy = tctx.Source
	}
	job, err := e.CreateNotifyJob(NotifyJob{
		Title:           strArg(args, "title"),
		Description:     strArg(args, "description"),
		Mode:            mode,
		RoutingAction:   strArg(args, "routing_action"),
		Sources:         sources,
		MatchQuery:      strArg(args, "match_query"),
		Evaluator:       strArg(args, "evaluator"),
		DebounceSeconds: intArg(args, "debounce_seconds", 0),
		AutoComplete:    boolArg(args, "auto_complete"),
		ChannelID:       chID,
		TopicID:         topicID,
		SessionID:       strArg(args, "session_id"),
		IntervalSeconds: intervalSec,
		AlwaysNotify:    boolArg(args, "always_notify"),
		Priority:        strArg(args, "priority"),
		CooldownSeconds: intArg(args, "cooldown_seconds", 0),
		Indefinite:      indefinite,
		ExpiresAt:       expiresAt,
		AutoExpire:      autoExpire,
		CreatedBy:       createdBy,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "created", "job": job}, nil
}

func buildNotifyJobPatchFromToolArgs(args map[string]any, tctx *toolExecContext) NotifyJobPatch {
	var patch NotifyJobPatch
	optStr := func(key string, dst **string) {
		if v, ok := args[key].(string); ok {
			*dst = &v
		}
	}
	optInt := func(key string, dst **int) {
		if _, ok := args[key]; ok {
			v := intArg(args, key, 0)
			*dst = &v
		}
	}
	optBool := func(key string, dst **bool) {
		if _, ok := args[key]; ok {
			v := boolArg(args, key)
			*dst = &v
		}
	}
	optStr("title", &patch.Title)
	optStr("description", &patch.Description)
	optStr("mode", &patch.Mode)
	optStr("routing_action", &patch.RoutingAction)
	if _, ok := args["sources"]; ok {
		s := stringSliceArg(args, "sources")
		patch.Sources = &s
	}
	optStr("match_query", &patch.MatchQuery)
	optStr("evaluator", &patch.Evaluator)
	optInt("debounce_seconds", &patch.DebounceSeconds)
	optBool("auto_complete", &patch.AutoComplete)
	optStr("channel_id", &patch.ChannelID)
	if v, ok := args["topic_id"].(string); ok {
		if strings.EqualFold(strings.TrimSpace(v), "current") && tctx != nil {
			v = tctx.TopicID
		}
		patch.TopicID = &v
	}
	optStr("session_id", &patch.SessionID)
	if sec := resolveNotifyJobIntervalSec(args); sec > 0 {
		patch.IntervalSeconds = &sec
	}
	optBool("always_notify", &patch.AlwaysNotify)
	optStr("priority", &patch.Priority)
	optInt("cooldown_seconds", &patch.CooldownSeconds)
	optBool("indefinite", &patch.Indefinite)
	optBool("auto_expire", &patch.AutoExpire)
	if exp := resolveNotifyJobExpiresAt(args, time.Now().UTC()); exp != "" {
		patch.ExpiresAt = &exp
	}
	return patch
}

func (e *Engine) execUpdateNotifyJobTool(args map[string]any, tctx *toolExecContext) (any, error) {
	id := strings.TrimSpace(strArg(args, "id"))
	if id == "" {
		return nil, newErr("id is required for update", http.StatusBadRequest)
	}
	job, err := e.UpdateNotifyJob(id, buildNotifyJobPatchFromToolArgs(args, tctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "updated", "job": job}, nil
}
