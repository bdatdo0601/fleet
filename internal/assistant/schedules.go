package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	metaKeyHeartbeatMigrated   = "heartbeat_checklist_migrated_v1"
	legacyDefaultHeartbeatMins = 30
)

type legacyHeartbeatConfig struct {
	HeartbeatIntervalMinutes *int `json:"heartbeat_interval_minutes"`
	Models                   struct {
		Heartbeat string `json:"heartbeat"`
	} `json:"models"`
}

// ScheduleTimerView decorates a Timer with optional bound topic metadata for UI display.
type ScheduleTimerView struct {
	Timer
	TopicSlug  string `json:"topic_slug,omitempty"`
	TopicTitle string `json:"topic_title,omitempty"`
}

// BuiltinSchedule describes a built-in recurring assistant automation (digest, pull source, topic lifecycle).
type BuiltinSchedule struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"` // digest | pull_source | topic_lifecycle
	Name            string `json:"name"`
	Description     string `json:"description"`
	ScheduleLabel   string `json:"schedule_label"`
	Timezone        string `json:"timezone,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	ChannelID       string `json:"channel_id"`
	Enabled         bool   `json:"enabled"`
	LastRunAt       string `json:"last_run_at,omitempty"`
	NextRunAt       string `json:"next_run_at,omitempty"`
	SettingsTab     string `json:"settings_tab,omitempty"` // alerts | general
}

// SchedulesCounts summarizes active scheduled job counts across categories.
type SchedulesCounts struct {
	ActiveTimers     int `json:"active_timers"`
	ActiveNotifyJobs int `json:"active_notify_jobs"`
	ActiveEventRules int `json:"active_event_rules"`
	ActiveWatches    int `json:"active_watches"`
	ActiveBuiltin    int `json:"active_builtin"`
	TotalActive      int `json:"total_active"`
}

// SchedulesView aggregates all user timers, scheduled notify jobs, event rules, watches, and built-in automations.
type SchedulesView struct {
	ServerTimezone string              `json:"server_timezone"`
	ServerTZAbbr   string              `json:"server_tz_abbr"`
	ServerTZOffset string              `json:"server_tz_offset"`
	Now            string              `json:"now"`
	Timers         []ScheduleTimerView `json:"timers"`
	NotifyJobs     []NotifyJob         `json:"notify_jobs"`
	EventRules     []NotifyJob         `json:"event_rules,omitempty"`
	Watches        []AgentWatchInfo    `json:"watches,omitempty"`
	Builtin        []BuiltinSchedule   `json:"builtin"`
	Counts         SchedulesCounts     `json:"counts"`
}

// TimerPatch describes partial updates to an existing Timer.
type TimerPatch struct {
	Name            *string `json:"name,omitempty"`
	Prompt          *string `json:"prompt,omitempty"`
	ChannelID       *string `json:"channel_id,omitempty"`
	Model           *string `json:"model,omitempty"`
	ScheduleKind    *string `json:"schedule_kind,omitempty"`
	FireAt          *string `json:"fire_at,omitempty"`
	IntervalSeconds *int    `json:"interval_seconds,omitempty"`
	CronExpr        *string `json:"cron_expr,omitempty"`
	MaxRuns         *int    `json:"max_runs,omitempty"`
	ExpiresAt       *string `json:"expires_at,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
}

func formatUTCOffset(offsetSec int) string {
	sign := "+"
	if offsetSec < 0 {
		sign = "-"
		offsetSec = -offsetSec
	}
	hrs := offsetSec / 3600
	mins := (offsetSec % 3600) / 60
	return fmt.Sprintf("UTC%s%02d:%02d", sign, hrs, mins)
}

func formatIntervalLabel(seconds int) string {
	if seconds <= 0 {
		return "Scheduled"
	}
	if seconds%3600 == 0 && seconds >= 3600 {
		return fmt.Sprintf("Every %dh", seconds/3600)
	}
	if seconds%60 == 0 && seconds >= 60 {
		return fmt.Sprintf("Every %dm", seconds/60)
	}
	return fmt.Sprintf("Every %ds", seconds)
}

func nextDigestRunAt(cfg EventsConfig, now time.Time, lastSlot string) (nextRunUTC, lastRunUTC string) {
	loc := resolveEventsTimezone(cfg.Timezone)
	pCfg := normalizeEventProactiveConfig(cfg.Proactive)
	if lastSlot != "" {
		if parsed, err := time.ParseInLocation("2006-01-02@15:04", lastSlot, loc); err == nil {
			lastRunUTC = formatTimerUTC(parsed)
		}
	}
	if len(pCfg.DigestTimes) == 0 {
		return "", lastRunUTC
	}
	localNow := now.In(loc)
	var best time.Time
	for dayOffset := range 2 {
		for _, raw := range pCfg.DigestTimes {
			m, ok := parseHHMM(raw)
			if !ok {
				continue
			}
			cand := time.Date(localNow.Year(), localNow.Month(), localNow.Day()+dayOffset, m/60, m%60, 0, 0, loc)
			slotKey := cand.Format("2006-01-02@15:04")
			if lastSlot != "" && slotKey <= lastSlot {
				continue
			}
			if lastSlot == "" && !cand.After(localNow) {
				continue
			}
			if best.IsZero() || cand.Before(best) {
				best = cand
			}
		}
	}
	if !best.IsZero() {
		nextRunUTC = formatTimerUTC(best)
	}
	return nextRunUTC, lastRunUTC
}

func (e *Engine) buildBuiltinSchedules(cfg Config, now time.Time) []BuiltinSchedule {
	out := make([]BuiltinSchedule, 0, 2+len(cfg.Events.Inbox.PullSources))

	eventsEnabled := cfg.Events.Enabled == nil || *cfg.Events.Enabled
	digestEnabled := cfg.Events.Proactive.DigestEnabled == nil || *cfg.Events.Proactive.DigestEnabled
	pCfg := normalizeEventProactiveConfig(cfg.Events.Proactive)
	if eventsEnabled && digestEnabled && len(pCfg.DigestTimes) > 0 {
		lastSlot := ""
		if e.store != nil {
			lastSlot, _, _ = e.store.GetMeta(metaKeyDigestLastSlot)
		}
		nextRun, lastRun := nextDigestRunAt(cfg.Events, now, lastSlot)
		loc := resolveEventsTimezone(cfg.Events.Timezone)
		tzAbbr, _ := now.In(loc).Zone()
		out = append(out, BuiltinSchedule{
			ID:            "builtin:digest",
			Kind:          "digest",
			Name:          "Event Digest",
			Description:   "Compacts unhandled Fleet, Slack, and GitHub events into the Inbox Digest store for review or escalation.",
			ScheduleLabel: fmt.Sprintf("Daily at %s (%s)", strings.Join(pCfg.DigestTimes, ", "), tzAbbr),
			Timezone:      loc.String(),
			ChannelID:     "digest",
			Enabled:       true,
			LastRunAt:     lastRun,
			NextRunAt:     nextRun,
			SettingsTab:   "alerts",
		})
	}

	if sched := e.buildTopicLifecycleSchedule(cfg, now); sched != nil {
		out = append(out, *sched)
	}

	inboxCfg := e.EffectiveInboxConfig()
	for _, ps := range inboxCfg.PullSources {
		if ps.Enabled != nil && !*ps.Enabled {
			continue
		}
		intervalMins := max(ps.IntervalMinutes, 1)
		intervalSec := intervalMins * 60
		key := strings.ToLower(strings.TrimSpace(ps.Name))
		cur := e.loadPullCursor(ps.Name)
		var lastTime time.Time
		if cur.LastSyncAt != "" {
			if parsed, err := time.Parse(time.RFC3339, cur.LastSyncAt); err == nil {
				lastTime = parsed.UTC()
			}
		}
		if lastTime.IsZero() {
			e.pullMu.Lock()
			if memLast := e.pullLastRun[key]; !memLast.IsZero() {
				lastTime = memLast.UTC()
			}
			e.pullMu.Unlock()
		}
		lastRun := ""
		nextRun := formatTimerUTC(now.Add(time.Duration(intervalSec) * time.Second))
		if !lastTime.IsZero() {
			lastRun = formatTimerUTC(lastTime)
			nextRun = formatTimerUTC(lastTime.Add(time.Duration(intervalSec) * time.Second))
		}
		target := cmp.Or(strings.TrimSpace(ps.URL), strings.TrimSpace(ps.Name), ps.Kind, "pull source")
		if ps.Kind == "assistant" {
			target = "Assistant Prompt"
		}
		out = append(out, BuiltinSchedule{
			ID:              "builtin:pull:" + key,
			Kind:            "pull_source",
			Name:            fmt.Sprintf("Pull: %s", cmp.Or(strings.TrimSpace(ps.Name), ps.Kind)),
			Description:     fmt.Sprintf("%s adapter polling %s", cmp.Or(ps.Kind, "pull"), target),
			ScheduleLabel:   formatIntervalLabel(intervalSec),
			IntervalSeconds: intervalSec,
			ChannelID:       cmp.Or(strings.TrimSpace(ps.DefaultChannel), "general"),
			Enabled:         true,
			LastRunAt:       lastRun,
			NextRunAt:       nextRun,
			SettingsTab:     "alerts",
		})
	}

	return out
}

func (e *Engine) buildTopicLifecycleSchedule(cfg Config, now time.Time) *BuiltinSchedule {
	tcfg := normalizeTopicsConfig(cfg.Topics)
	if tcfg.AutoArchiveMinutes == nil || *tcfg.AutoArchiveMinutes <= 0 {
		return nil
	}
	lastRun := ""
	nextRun := formatTimerUTC(now.Add(2 * time.Minute))
	if e.store != nil {
		if rawLast, _, _ := e.store.GetMeta(metaKeyTopicLifecycleLastRun); rawLast != "" {
			if parsed, pErr := time.Parse(time.RFC3339, rawLast); pErr == nil {
				lastRun = formatTimerUTC(parsed.UTC())
				nextAt := parsed.UTC().Add(2 * time.Minute)
				if nextAt.Before(now) {
					nextAt = now.Add(2 * time.Minute)
				}
				nextRun = formatTimerUTC(nextAt)
			}
		}
	}
	return &BuiltinSchedule{
		ID:              "builtin:topic_lifecycle",
		Kind:            "topic_lifecycle",
		Name:            "Topic Lifecycle",
		Description:     "Reconciles resolved Slack/ops topics, archives idle threads, decays stale needs_user topics, and consolidates duplicates.",
		ScheduleLabel:   "Every 2m",
		IntervalSeconds: 120,
		ChannelID:       "general",
		Enabled:         true,
		LastRunAt:       lastRun,
		NextRunAt:       nextRun,
		SettingsTab:     "general",
	}
}

// ListSchedules returns all scheduled timers, scheduled/hybrid notify jobs, and built-in automations.
func (e *Engine) ListSchedules(includeInactive bool) (SchedulesView, error) {
	if e == nil || e.store == nil {
		return SchedulesView{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	now := e.nowUTC()
	localNow := now.Local()
	abbr, offsetSec := localNow.Zone()

	allTimers, err := e.store.ListTimers()
	if err != nil {
		return SchedulesView{}, err
	}
	topicCache := make(map[string]*Topic)
	timers := make([]ScheduleTimerView, 0, len(allTimers))
	activeTimers := 0
	for _, t := range allTimers {
		if t.Enabled {
			activeTimers++
		} else if !includeInactive {
			continue
		}
		item := ScheduleTimerView{Timer: t}
		if t.TopicID != "" {
			top, seen := topicCache[t.TopicID]
			if !seen {
				if fetched, gErr := e.store.GetTopic(t.TopicID); gErr == nil {
					top = fetched
				}
				topicCache[t.TopicID] = top
			}
			if top != nil {
				item.TopicSlug = top.Slug
				item.TopicTitle = top.Title
			}
		}
		timers = append(timers, item)
	}

	allJobs, err := e.ListNotifyJobs(includeInactive)
	if err != nil {
		return SchedulesView{}, err
	}
	notifyJobs := make([]NotifyJob, 0, len(allJobs))
	eventRules := make([]NotifyJob, 0, len(allJobs))
	activeNotifyJobs := 0
	activeEventRules := 0
	for _, j := range allJobs {
		mode := strings.ToLower(strings.TrimSpace(j.Mode))
		isActive := strings.EqualFold(cmp.Or(j.Status, NotifyJobStatusActive), NotifyJobStatusActive)
		if mode != NotifyJobModeSchedule && mode != NotifyJobModeHybrid {
			if isActive {
				activeEventRules++
			}
			eventRules = append(eventRules, j)
			continue
		}
		if isActive {
			activeNotifyJobs++
		}
		notifyJobs = append(notifyJobs, j)
	}

	var watches []AgentWatchInfo
	if e.deps != nil {
		if list, wErr := e.deps.ListWatches(""); wErr == nil {
			watches = list
		}
	}

	builtin := e.buildBuiltinSchedules(e.Config(), now)
	activeBuiltin := 0
	for _, b := range builtin {
		if b.Enabled {
			activeBuiltin++
		}
	}

	return SchedulesView{
		ServerTimezone: localNow.Location().String(),
		ServerTZAbbr:   abbr,
		ServerTZOffset: formatUTCOffset(offsetSec),
		Now:            formatTimerUTC(now),
		Timers:         timers,
		NotifyJobs:     notifyJobs,
		EventRules:     eventRules,
		Watches:        watches,
		Builtin:        builtin,
		Counts: SchedulesCounts{
			ActiveTimers:     activeTimers,
			ActiveNotifyJobs: activeNotifyJobs,
			ActiveEventRules: activeEventRules,
			ActiveWatches:    len(watches),
			ActiveBuiltin:    activeBuiltin,
			TotalActive:      activeTimers + activeNotifyJobs + activeBuiltin,
		},
	}, nil
}

// ActiveScheduleCount returns the total number of currently active scheduled/recurring jobs.
func (e *Engine) ActiveScheduleCount() int {
	sv, err := e.ListSchedules(false)
	if err != nil {
		return 0
	}
	return sv.Counts.TotalActive
}

func applyTimerSchedulePatch(updated *Timer, patch TimerPatch) (bool, error) {
	scheduleChanged := false
	if patch.ScheduleKind != nil {
		nextKind := strings.ToLower(strings.TrimSpace(*patch.ScheduleKind))
		scheduleChanged = scheduleChanged || nextKind != updated.ScheduleKind
		updated.ScheduleKind = nextKind
	}
	if patch.FireAt != nil {
		normFire, err := normalizeTimerTimestamp(*patch.FireAt)
		if err != nil {
			return false, err
		}
		scheduleChanged = scheduleChanged || normFire != updated.FireAt
		updated.FireAt = normFire
	}
	if patch.IntervalSeconds != nil {
		scheduleChanged = scheduleChanged || *patch.IntervalSeconds != updated.IntervalSeconds
		updated.IntervalSeconds = *patch.IntervalSeconds
	}
	if patch.CronExpr != nil {
		nextCron := strings.TrimSpace(*patch.CronExpr)
		scheduleChanged = scheduleChanged || nextCron != updated.CronExpr
		updated.CronExpr = nextCron
	}
	return scheduleChanged, nil
}

func applyTimerPatch(existing Timer, patch TimerPatch) (Timer, bool, error) {
	updated := existing
	if patch.Name != nil {
		updated.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Prompt != nil {
		updated.Prompt = strings.TrimSpace(*patch.Prompt)
	}
	if updated.Name == "" || updated.Prompt == "" {
		return Timer{}, false, newErr("name and prompt are required", http.StatusBadRequest)
	}
	if patch.ChannelID != nil {
		nextCh := cmp.Or(strings.TrimSpace(*patch.ChannelID), updated.ChannelID)
		if existing.TopicID != "" && nextCh != existing.ChannelID {
			return Timer{}, false, newErr("cannot move topic-bound timer to another channel", http.StatusBadRequest)
		}
		updated.ChannelID = nextCh
	}
	if patch.Model != nil {
		updated.Model = strings.TrimSpace(*patch.Model)
	}
	scheduleChanged, err := applyTimerSchedulePatch(&updated, patch)
	if err != nil {
		return Timer{}, false, err
	}
	if patch.MaxRuns != nil {
		if *patch.MaxRuns < 0 {
			return Timer{}, false, newErr("max_runs must be >= 0", http.StatusBadRequest)
		}
		updated.MaxRuns = *patch.MaxRuns
	}
	if patch.ExpiresAt != nil {
		normExp, err := normalizeTimerTimestamp(*patch.ExpiresAt)
		if err != nil {
			return Timer{}, false, err
		}
		updated.ExpiresAt = normExp
	}
	if patch.Enabled != nil {
		updated.Enabled = *patch.Enabled
	}
	return updated, scheduleChanged, nil
}

func validateTimerSchedule(t *Timer, now time.Time) error {
	switch t.ScheduleKind {
	case "once":
		if t.FireAt == "" {
			return newErr("fire_at is required for once timers", http.StatusBadRequest)
		}
		t.IntervalSeconds = 0
		t.CronExpr = ""
	case "interval":
		if t.IntervalSeconds <= 0 {
			return newErr("interval_seconds must be > 0 for interval timers", http.StatusBadRequest)
		}
		t.FireAt = ""
		t.CronExpr = ""
	case "cron":
		if t.CronExpr == "" {
			return newErr("cron_expr is required for cron timers", http.StatusBadRequest)
		}
		if _, err := NextCronRun(t.CronExpr, now.Local()); err != nil {
			return err
		}
		t.FireAt = ""
		t.IntervalSeconds = 0
	default:
		return newErr(fmt.Sprintf("invalid schedule_kind %q (expected once, interval, or cron)", t.ScheduleKind), http.StatusBadRequest)
	}
	return nil
}

// UpdateTimer applies partial updates to an existing timer, recomputes next_run_at when needed, and publishes SSE updates.
func (e *Engine) UpdateTimer(id string, patch TimerPatch) (Timer, error) {
	if e == nil || e.store == nil {
		return Timer{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	existing, err := e.store.GetTimer(id)
	if err != nil {
		return Timer{}, err
	}
	now := e.nowUTC()
	updated, scheduleChanged, err := applyTimerPatch(*existing, patch)
	if err != nil {
		return Timer{}, err
	}
	if err := validateTimerSchedule(&updated, now); err != nil {
		return Timer{}, err
	}
	if !updated.Enabled {
		updated.NextRunAt = ""
	} else if !existing.Enabled || scheduleChanged || updated.NextRunAt == "" {
		if scheduleChanged {
			updated.NextRunAt = ""
		}
		nextRun, nErr := computeInitialTimerNextRun(updated, formatTimerUTC(now))
		if nErr != nil {
			return Timer{}, nErr
		}
		updated.NextRunAt = nextRun
	}

	saved, err := e.store.UpdateTimer(updated)
	if err != nil {
		return Timer{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "timers_updated",
		ChannelID: saved.ChannelID,
		TopicID:   saved.TopicID,
		Data:      map[string]any{"action": "updated", "id": saved.ID},
	})
	if saved.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: saved.ChannelID, TopicID: saved.TopicID})
	}
	return saved, nil
}

// migrateLegacyHeartbeatChecklist performs a one-time startup migration of any non-empty _agent/HEARTBEAT.md into a recurring interval timer.
func (e *Engine) migrateLegacyHeartbeatChecklist() {
	if e == nil || e.store == nil {
		return
	}
	if val, ok, _ := e.store.GetMeta(metaKeyHeartbeatMigrated); ok && strings.TrimSpace(val) != "" {
		return
	}
	var legacy legacyHeartbeatConfig
	if cleanPath := strings.TrimSpace(e.configPath); cleanPath != "" {
		if b, err := os.ReadFile(cleanPath); err == nil {
			_ = json.Unmarshal(b, &legacy)
		}
	}
	if legacy.HeartbeatIntervalMinutes != nil && *legacy.HeartbeatIntervalMinutes <= 0 {
		_ = e.store.SetMeta(metaKeyHeartbeatMigrated, "disabled")
		return
	}
	v, err := e.vault()
	if err != nil {
		return
	}
	raw, err := v.ReadFile("_agent/HEARTBEAT.md")
	if err != nil || !NonEmptyBody(raw) {
		_ = e.store.SetMeta(metaKeyHeartbeatMigrated, "empty")
		return
	}
	intervalMins := legacyDefaultHeartbeatMins
	if legacy.HeartbeatIntervalMinutes != nil && *legacy.HeartbeatIntervalMinutes > 0 {
		intervalMins = *legacy.HeartbeatIntervalMinutes
	}
	cfg := e.Config()
	chID := e.defaultDigestChannel(cfg)
	model := ""
	if hbModel := strings.TrimSpace(legacy.Models.Heartbeat); hbModel != "" {
		upgraded := upgradeLegacyModel(hbModel, "")
		if upgraded != "" && upgraded != strings.TrimSpace(cfg.Models.Fast) {
			model = upgraded
		}
	}
	saved, err := e.UpsertTimer(Timer{
		ID:              "tmr_migrated_heartbeat",
		ChannelID:       chID,
		Name:            "Heartbeat Checklist",
		Prompt:          strings.TrimSpace(raw),
		Model:           model,
		ScheduleKind:    "interval",
		IntervalSeconds: intervalMins * 60,
		Enabled:         true,
	})
	if err != nil {
		e.warnErr("migrate legacy HEARTBEAT.md to scheduled timer failed", err)
		return
	}
	_ = e.store.SetMeta(metaKeyHeartbeatMigrated, saved.ID)
	e.log().Info("migrated legacy _agent/HEARTBEAT.md to scheduled timer", "timer_id", saved.ID, "interval_minutes", intervalMins, "channel_id", chID)
}
