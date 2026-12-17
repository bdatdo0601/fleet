package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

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
