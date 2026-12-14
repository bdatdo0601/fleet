package assistant

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestListSchedulesAggregationAndBuiltinNextRuns(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// Fixed clock: 2026-12-08T15:00:00Z (10:00 AM America/New_York).
	fixedNow := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	eng.SetNowFunc(func() time.Time { return fixedNow })

	// Configure digest in America/New_York with 08:30 and 17:30 slots, heartbeat 30m, and one enabled + one disabled pull source.
	cfg := eng.Config()
	cfg.HeartbeatIntervalMinutes = 30
	cfg.Events.Enabled = new(true)
	cfg.Events.Timezone = "America/New_York"
	cfg.Events.Proactive.DigestEnabled = new(true)
	cfg.Events.Proactive.DigestTimes = []string{"08:30", "17:30"}
	cfg.Events.Inbox.PullSources = []PullSourceConfig{
		{Name: "gh-notifs", Kind: "http_json", URL: "https://example.com/feed.json", Enabled: new(true), IntervalMinutes: 15, DefaultChannel: "general"},
		{Name: "disabled-src", Kind: "http_json", URL: "https://example.com/disabled.json", Enabled: new(false), IntervalMinutes: 10},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	// Write non-empty _agent/HEARTBEAT.md so Heartbeat Checklist appears.
	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("_agent/HEARTBEAT.md", "Check waiting sessions and unread reminders."); err != nil {
		t.Fatal(err)
	}

	// Seed digest last slot and pull cursor.
	if err := eng.store.SetMeta(metaKeyDigestLastSlot, "2026-12-08@08:30"); err != nil {
		t.Fatal(err)
	}
	eng.savePullCursor("gh-notifs", pullSourceCursor{LastSyncAt: "2026-12-08T14:55:00Z"})

	// Create topic + bound active timer + disabled timer.
	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Weekly Brag"})
	if err != nil {
		t.Fatal(err)
	}
	cronTmr, err := eng.UpsertTimer(Timer{
		ChannelID:    "general",
		TopicID:      top.ID,
		Name:         "weekly-brag",
		Prompt:       "Draft weekly brag summary",
		ScheduleKind: "cron",
		CronExpr:     "0 16 * * 5",
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pausedTmr, err := eng.UpsertTimer(Timer{
		ChannelID:       "briefing",
		Name:            "paused-poll",
		Prompt:          "Check status",
		ScheduleKind:    "interval",
		IntervalSeconds: 300,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.DisableTimer(pausedTmr.ID); err != nil {
		t.Fatal(err)
	}

	// Create one event-only notify job (should be excluded) and one scheduled notify job (should be included).
	if _, err := eng.CreateNotifyJob(NotifyJob{
		Title:       "Event only",
		Description: "Only inbound events",
		Mode:        NotifyJobModeEvent,
		ChannelID:   "general",
	}); err != nil {
		t.Fatal(err)
	}
	schedJob, err := eng.CreateNotifyJob(NotifyJob{
		Title:           "Hourly PR sweep",
		Description:     "Check stale PRs",
		Mode:            NotifyJobModeSchedule,
		IntervalSeconds: 3600,
		ChannelID:       "general",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Active-only view.
	sv, err := eng.ListSchedules(false)
	if err != nil {
		t.Fatalf("ListSchedules(false) failed: %v", err)
	}
	if sv.Counts.ActiveTimers != 1 || sv.Counts.ActiveNotifyJobs != 1 || sv.Counts.ActiveBuiltin != 4 || sv.Counts.TotalActive != 6 {
		t.Fatalf("unexpected counts: %+v", sv.Counts)
	}
	if len(sv.Timers) != 1 || sv.Timers[0].ID != cronTmr.ID || sv.Timers[0].TopicSlug != top.Slug || sv.Timers[0].TopicTitle != top.Title {
		t.Fatalf("unexpected timers view: %+v", sv.Timers)
	}
	if len(sv.NotifyJobs) != 1 || sv.NotifyJobs[0].ID != schedJob.ID {
		t.Fatalf("expected only scheduled notify job, got %+v", sv.NotifyJobs)
	}
	if len(sv.Builtin) != 4 {
		t.Fatalf("expected 4 builtin schedules, got %+v", sv.Builtin)
	}

	var digestItem, hbItem, pullItem, lifecycleItem *BuiltinSchedule
	for i := range sv.Builtin {
		switch sv.Builtin[i].Kind {
		case "digest":
			digestItem = &sv.Builtin[i]
		case "heartbeat":
			hbItem = &sv.Builtin[i]
		case "pull_source":
			pullItem = &sv.Builtin[i]
		case "topic_lifecycle":
			lifecycleItem = &sv.Builtin[i]
		}
	}
	if digestItem == nil || digestItem.NextRunAt != "2026-12-08T22:30:00+00:00" || digestItem.LastRunAt != "2026-12-08T13:30:00+00:00" {
		t.Fatalf("unexpected digest schedule: %+v", digestItem)
	}
	if hbItem == nil || hbItem.IntervalSeconds != 1800 || hbItem.SettingsTab != "general" {
		t.Fatalf("unexpected heartbeat schedule: %+v", hbItem)
	}
	if pullItem == nil || pullItem.NextRunAt != "2026-12-08T15:10:00+00:00" {
		t.Fatalf("unexpected pull source schedule: %+v", pullItem)
	}
	if lifecycleItem == nil || lifecycleItem.ID != "builtin:topic_lifecycle" || lifecycleItem.IntervalSeconds != 120 {
		t.Fatalf("unexpected topic_lifecycle schedule: %+v", lifecycleItem)
	}
	if eng.ActiveScheduleCount() != 6 {
		t.Fatalf("expected ActiveScheduleCount=6, got %d", eng.ActiveScheduleCount())
	}

	// 2. Include inactive view returns disabled timer too, without changing active counts.
	svAll, err := eng.ListSchedules(true)
	if err != nil {
		t.Fatalf("ListSchedules(true) failed: %v", err)
	}
	if len(svAll.Timers) != 2 || svAll.Counts.ActiveTimers != 1 {
		t.Fatalf("unexpected includeInactive timers: len=%d counts=%+v", len(svAll.Timers), svAll.Counts)
	}

	// 3. Clearing HEARTBEAT.md hides Heartbeat Checklist from builtin schedules.
	if _, err := v.WriteFile("_agent/HEARTBEAT.md", "   \n"); err != nil {
		t.Fatal(err)
	}
	if cnt := eng.ActiveScheduleCount(); cnt != 5 {
		t.Fatalf("expected ActiveScheduleCount=5 without heartbeat, got %d", cnt)
	}
}

func TestUpdateTimerValidationAndSSE(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Bragging"})
	if err != nil {
		t.Fatal(err)
	}
	tmr, err := eng.UpsertTimer(Timer{
		ChannelID:    "general",
		TopicID:      top.ID,
		Name:         "weekly-brag",
		Prompt:       "Write weekly brag",
		ScheduleKind: "cron",
		CronExpr:     "0 16 * * 5",
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	drainTimerEvent := func(wantAction string) {
		t.Helper()
		deadline := time.After(time.Second)
		for {
			select {
			case ev := <-sub:
				if ev.Type == "timers_updated" {
					if m, ok := ev.Data.(map[string]any); ok && m["action"] == wantAction {
						return
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for timers_updated action=%q", wantAction)
			}
		}
	}
	drainTimerEvent("upserted")

	// Pause timer.
	paused, err := eng.UpdateTimer(tmr.ID, TimerPatch{Enabled: new(false)})
	if err != nil {
		t.Fatalf("UpdateTimer pause failed: %v", err)
	}
	if paused.Enabled || paused.NextRunAt != "" {
		t.Fatalf("expected paused timer with cleared next_run_at, got %+v", paused)
	}
	drainTimerEvent("updated")

	// Resume and switch to interval schedule.
	intSec := 900
	newPrompt := "Updated weekly brag prompt"
	resumed, err := eng.UpdateTimer(tmr.ID, TimerPatch{
		Enabled:         new(true),
		ScheduleKind:    new("interval"),
		IntervalSeconds: &intSec,
		Prompt:          &newPrompt,
	})
	if err != nil {
		t.Fatalf("UpdateTimer resume failed: %v", err)
	}
	if !resumed.Enabled || resumed.ScheduleKind != "interval" || resumed.IntervalSeconds != 900 || resumed.CronExpr != "" || resumed.NextRunAt == "" {
		t.Fatalf("unexpected resumed timer: %+v", resumed)
	}
	drainTimerEvent("updated")

	// Guard: topic-bound timer cannot move channels.
	var ae *AssistantError
	if _, err := eng.UpdateTimer(tmr.ID, TimerPatch{ChannelID: new("briefing")}); err == nil {
		t.Fatal("expected error moving topic-bound timer to another channel")
	} else if !errors.As(err, &ae) || ae.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("expected 400 AssistantError, got %v", err)
	}

	// Guard: missing timer returns 404.
	ae = nil
	if _, err := eng.UpdateTimer("tmr-missing", TimerPatch{Name: new("x")}); err == nil {
		t.Fatal("expected error for missing timer")
	} else if !errors.As(err, &ae) || ae.HTTPStatus() != http.StatusNotFound {
		t.Fatalf("expected 404 AssistantError, got %v", err)
	}

	// Delete emits timers_updated deleted.
	if err := eng.DeleteTimer(tmr.ID); err != nil {
		t.Fatal(err)
	}
	drainTimerEvent("deleted")
}

func TestPullSourceScheduleFallbackOmitsGitHubAPI(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.Events.Enabled = new(true)
	cfg.Events.Inbox.PullSources = []PullSourceConfig{
		{Name: "custom-pull", Kind: "plugin_pull", IntervalMinutes: 5, DefaultChannel: "general"},
	}
	eng.cfgMu.Lock()
	eng.cfg = cfg
	eng.cfgMu.Unlock()
	built := eng.buildBuiltinSchedules(cfg, time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC))
	var found bool
	for _, b := range built {
		if b.ID == "builtin:pull:custom-pull" {
			found = true
			if strings.Contains(b.Description, "GitHub API") || !strings.Contains(b.Description, "custom-pull") {
				t.Fatalf("unexpected pull source schedule description: %q", b.Description)
			}
		}
	}
	if !found {
		t.Fatalf("expected builtin:pull:custom-pull in %+v", built)
	}
}
