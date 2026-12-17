package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) runScheduler(ctx context.Context) {
	defer e.wg.Done()
	lastObserverCheck := time.Now().Add(-observerCheckInterval)
	var tickCount int
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			tickCount++
			e.runSchedulerTick(ctx, now, tickCount, &lastObserverCheck)
		}
	}
}

// PruneSandboxWorkspaces removes sandbox /work/in and /work/out files older than the configured retention period.
func (e *Engine) PruneSandboxWorkspaces(now time.Time) SandboxCleanupStats {
	if e.sandbox == nil {
		return SandboxCleanupStats{}
	}
	days := effectiveSandboxRetentionDays(e.Config().Sandbox)
	if days <= 0 {
		return SandboxCleanupStats{}
	}
	stats, removed := e.sandbox.PruneOldFiles(now, time.Duration(days)*24*time.Hour, "")
	for ch, rels := range removed {
		_ = e.store.DeleteSandboxFileMeta(ch, rels...)
	}
	return stats
}

func (e *Engine) runSchedulerTick(ctx context.Context, now time.Time, tickCount int, lastObserverCheck *time.Time) {
	e.SweepExpiredWidgetActions(ctx, now)
	e.PruneLiveBriefingBoard(now)
	cfg := e.Config()
	if e.sandbox != nil && tickCount%120 == 2 {
		e.PruneSandboxWorkspaces(now)
	}
	if tickCount%120 == 3 && e.store != nil {
		stepCut := formatTimerUTC(now.Add(-runStepRetention))
		runCut := formatTimerUTC(now.Add(-runRowRetention))
		_, pruneErr := e.store.PruneOldRuns(stepCut, runCut)
		e.warnErr("prune old runs failed", pruneErr)
		inboxCut := formatTimerUTC(now.Add(-30 * 24 * time.Hour))
		_, inboxPruneErr := e.store.PruneOldInboxItems(inboxCut)
		e.warnErr("prune old inbox items failed", inboxPruneErr)
	}
	if tickCount%10 == 1 {
		e.SyncAllVaultIndexes(ctx)
	}
	if !cfg.Enabled || (strings.TrimSpace(cfg.APIKey) == "" && strings.TrimSpace(cfg.APIKeyOPRef) == "" && !cfg.LocalLLM.Enabled) {
		if e.deps != nil {
			e.deps.SweepStaleAgents(now)
		}
		return
	}
	e.runEventSweeps(ctx, now, tickCount)
	e.runPullSources(ctx, e.EffectiveInboxConfig(), now)
	e.maybeRunTriageSweep(ctx, now)
	e.maybeRunDueBriefingRechecks(ctx, now)
	e.FlushDeferredOutboxNotifications(ctx, now)
	e.dispatchDueTimers(ctx, now)
	e.maybeScheduleStreamLearn(ctx, now)
	if cfg.ObserverIdleMinutes > 0 && now.Sub(*lastObserverCheck) >= observerCheckInterval {
		*lastObserverCheck = now
		e.maybeScheduleIdleObserve(ctx, cfg, now)
	}
	if tickCount%4 == 0 {
		e.maybeEmitTopicLifecycleEvent(ctx, cfg, now)
	}
	e.maybeScheduleDigest(ctx, cfg, now)
}

// UpsertTimer validates any topic binding, persists a scheduled timer, and broadcasts topic updates.
func (e *Engine) UpsertTimer(t Timer) (Timer, error) {
	if cleanTopic := strings.TrimSpace(t.TopicID); cleanTopic != "" {
		top, err := e.store.GetTopic(cleanTopic)
		if err != nil {
			return Timer{}, err
		}
		if cleanCh := strings.TrimSpace(t.ChannelID); cleanCh != "" && cleanCh != top.ChannelID {
			return Timer{}, newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
		}
		t.ChannelID = top.ChannelID
		t.TopicID = top.ID
	}
	saved, err := e.store.UpsertTimer(t)
	if err != nil {
		return Timer{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "timers_updated",
		ChannelID: saved.ChannelID,
		TopicID:   saved.TopicID,
		Data:      map[string]any{"action": "upserted", "id": saved.ID},
	})
	if saved.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: saved.ChannelID, TopicID: saved.TopicID})
	}
	return saved, nil
}

// DeleteTimer removes a scheduled timer by ID and updates any bound topic.
func (e *Engine) DeleteTimer(id string) error {
	cleanID := strings.TrimSpace(id)
	tmr, _ := e.store.GetTimer(cleanID)
	if err := e.store.DeleteTimer(cleanID); err != nil {
		return err
	}
	chID, topID := "", ""
	if tmr != nil {
		chID = tmr.ChannelID
		topID = tmr.TopicID
	}
	e.publishEvent(StreamEvent{
		Type:      "timers_updated",
		ChannelID: chID,
		TopicID:   topID,
		Data:      map[string]any{"action": "deleted", "id": cleanID},
	})
	if topID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: topID})
	}
	return nil
}

func (e *Engine) timerTopicValid(t Timer) bool {
	if t.TopicID == "" {
		return true
	}
	top, tErr := e.store.GetTopic(t.TopicID)
	ch, cErr := e.store.GetChannel(t.ChannelID)
	if tErr != nil || cErr != nil || top == nil || ch == nil {
		return false
	}
	return top.ChannelID == ch.ID && top.ContextEpoch == ch.ContextEpoch && top.Status == TopicStatusOngoing
}

func buildTimerInboxPrompt(t Timer, now time.Time, finalRun bool) string {
	runNum := t.RunCount + 1
	runInfo := fmt.Sprintf("run %d", runNum)
	if t.MaxRuns > 0 {
		runInfo = fmt.Sprintf("run %d/%d", runNum, t.MaxRuns)
	}
	meta := []string{
		fmt.Sprintf("Scheduled timer %q (id=%s, kind=%s, %s, now=%s)", t.Name, t.ID, t.ScheduleKind, runInfo, formatTimerUTC(now)),
	}
	if t.ExpiresAt != "" {
		meta = append(meta, "expires_at="+t.ExpiresAt)
	}
	if finalRun && t.ScheduleKind != "once" {
		meta = append(meta, "final_run=true (timer will auto-disable after this turn)")
	}
	var b strings.Builder
	b.WriteString(strings.Join(meta, "; "))
	b.WriteString("\nTask: ")
	b.WriteString(t.Prompt)
	b.WriteString("\nInstructions: ")
	switch {
	case t.ScheduleKind == "once":
		b.WriteString("Execute the check/reminder and report concisely. Call `set_turn_alert(level=\"ping\", reason=\"...\")` if user attention is needed.")
	case finalRun:
		b.WriteString("This is the final scheduled run (run limit or TTL reached). Execute the check and report concisely; if the condition is still unmet, let the user know the scheduled check ended. Call `set_turn_alert(level=\"ping\", reason=\"...\")` if user attention is needed.")
	case t.TopicID != "" || t.MaxRuns > 0 || t.ExpiresAt != "" || t.ScheduleKind == "interval":
		fmt.Fprintf(&b, "If the condition is not yet met and nothing urgent changed, reply exact `%s` (suppressed silently). When the condition is met or needs user action, call `timer_cancel(id=%q)` to stop further checks, report concisely, and call `set_turn_alert(level=\"ping\", reason=\"...\")` if the user should be pinged.", SilentTurnToken, t.ID)
	default:
		fmt.Fprintf(&b, "Execute the scheduled task concisely, or reply exact `%s` if everything is routine.", SilentTurnToken)
	}
	return b.String()
}

func (e *Engine) dispatchDueTimers(ctx context.Context, now time.Time) {
	nowISO := formatTimerUTC(now)
	due, err := e.store.DueTimers(nowISO)
	if err != nil {
		return
	}
	for _, t := range due {
		if (t.ExpiresAt != "" && nowISO > t.ExpiresAt) || (t.MaxRuns > 0 && t.RunCount >= t.MaxRuns) {
			_ = e.store.DisableTimer(t.ID)
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: t.ChannelID,
				TopicID:   t.TopicID,
				Data:      map[string]any{"action": "disabled", "id": t.ID},
			})
			if t.TopicID != "" {
				e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: t.ChannelID, TopicID: t.TopicID})
			}
			continue
		}
		if !e.timerTopicValid(t) {
			_ = e.store.DisableTimer(t.ID)
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: t.ChannelID,
				TopicID:   t.TopicID,
				Data:      map[string]any{"action": "disabled", "id": t.ID},
			})
			continue
		}
		_, keepGoing := nextTimerRunAfter(t, now)
		finalRun := !keepGoing
		dedupe := fmt.Sprintf("tmr:%s:%s", t.ID, nowISO)
		chID := cmp.Or(strings.TrimSpace(t.ChannelID), "general")
		if chID == "events" {
			chID = "general"
		}
		evPayload := map[string]any{
			"timer_id":   t.ID,
			"timer_name": t.Name,
			"channel_id": chID,
			"topic_id":   t.TopicID,
			"model":      t.Model,
			"dedupe_key": dedupe,
			"final_run":  finalRun,
			"prompt":     buildTimerInboxPrompt(t, now, finalRun),
		}
		e.warnErr("mark timer run failed", e.store.MarkTimerRun(t, now), "timer_id", t.ID)
		e.publishEvent(StreamEvent{
			Type:      "timers_updated",
			ChannelID: chID,
			TopicID:   t.TopicID,
			Data:      map[string]any{"action": "ran", "id": t.ID},
		})
		if t.TopicID != "" && finalRun {
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: t.TopicID})
		}
		e.emitScheduledEvent(ctx, events.Event{
			Type:        "schedule.timer_due",
			Severity:    "info",
			Source:      "scheduler",
			Actor:       t.ID,
			Subject:     cmp.Or(t.TopicID, chID),
			ChannelHint: chID,
			DedupeKey:   "sched-" + dedupe,
			Title:       fmt.Sprintf("Timer due: %s", t.Name),
			Summary:     truncateText(t.Prompt, 200),
			Payload:     evPayload,
			CreatedAt:   nowISO,
		})
	}
}

func (e *Engine) maybeScheduleDigest(ctx context.Context, cfg Config, now time.Time) {
	if cfg.Events.Proactive.DigestEnabled == nil || *cfg.Events.Proactive.DigestEnabled {
		lastSlot := ""
		if e.store != nil {
			lastSlot, _, _ = e.store.GetMeta(metaKeyDigestLastSlot)
		}
		if slotKey, due := dueDigestSlot(cfg.Events, now, lastSlot); due {
			_ = e.store.SetMeta(metaKeyDigestLastSlot, slotKey)
			e.emitScheduledEvent(ctx, events.Event{
				Type:      "schedule.digest_flush",
				Severity:  "info",
				Source:    "scheduler",
				Subject:   "digest",
				DedupeKey: "sched-digest:" + slotKey,
				Title:     "Scheduled Event Digest flush",
				Summary:   "Compact unhandled events into Event Digest store",
				Payload:   map[string]any{"slot": slotKey},
				CreatedAt: formatTimerUTC(now.UTC()),
			})
		}
	}
}

func (e *Engine) maybeScheduleStreamLearn(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	if e.store.CountUndistilledFeedback() < streamFeedbackLearnMinCount {
		return
	}
	e.routerMu.Lock()
	cooldown := streamLearnCooldown(e.streamLearnFailStreak)
	if !e.lastStreamLearnAt.IsZero() && now.Sub(e.lastStreamLearnAt) < cooldown {
		e.routerMu.Unlock()
		return
	}
	e.lastStreamLearnAt = now
	e.routerMu.Unlock()
	e.emitScheduledEvent(ctx, events.Event{
		Type:      "schedule.stream_learn",
		Severity:  "info",
		Source:    "scheduler",
		Subject:   "stream_prefs",
		DedupeKey: fmt.Sprintf("sched-learn:%d", now.UTC().Unix()),
		Title:     "Distill stream filter preferences",
		Summary:   "Distill accumulated user escalation/dismissal feedback into STREAM_PREFS.md",
		CreatedAt: formatTimerUTC(now.UTC()),
	})
}
