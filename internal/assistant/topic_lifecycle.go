package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	metaKeyTopicLifecycleLastRun = "topic_lifecycle_last_run_at"
	metaKeyTopicHygieneLastRun   = "topic_hygiene_last_run_at"
	metaKeyTopicHygieneLastError = "topic_hygiene_last_error_at"
	defaultTopicBoardSoftCap     = 8
	staleNeedsUserDecayHours     = 4
	topicHygieneMinInterval      = 30 * time.Minute
	topicHygieneErrorBackoff     = 15 * time.Minute
	topicHygieneMaxTokens        = 1024
	orphanTopicGraceWindow       = 5 * time.Minute
)

// TopicLifecycleReport summarizes the actions taken by one Topic Lifecycle pass.
type TopicLifecycleReport struct {
	Trigger       string   `json:"trigger"`
	Reconciled    int      `json:"reconciled"`
	OrphansPruned int      `json:"orphans_pruned"`
	Archived      int      `json:"archived"`
	Decayed       int      `json:"decayed"`
	Merged        int      `json:"merged"`
	MergedSlugs   []string `json:"merged_slugs,omitempty"`
	ArchivedSlugs []string `json:"archived_slugs,omitempty"`
	RanAt         string   `json:"ran_at"`
}

func (r TopicLifecycleReport) totalChanged() int {
	return r.Reconciled + r.OrphansPruned + r.Archived + r.Decayed + r.Merged
}

// maybeEmitTopicLifecycleEvent lets the Scheduler emit a periodic `schedule.topic_lifecycle`
// event into the Event Filter Stream rather than running topic mutations directly in the ticker.
func (e *Engine) maybeEmitTopicLifecycleEvent(ctx context.Context, cfg Config, now time.Time) {
	if e == nil {
		return
	}
	tcfg := normalizeTopicsConfig(cfg.Topics)
	if tcfg.AutoArchiveMinutes == nil || *tcfg.AutoArchiveMinutes <= 0 {
		return
	}
	nowUTC := now.UTC()
	e.emitScheduledEvent(ctx, events.Event{
		Type:      "schedule.topic_lifecycle",
		Severity:  "info",
		Source:    "scheduler",
		Subject:   "topics",
		DedupeKey: "sched-topic-lifecycle:" + nowUTC.Format("2006-01-02T15:04"),
		Title:     "Scheduled Topic Lifecycle pass",
		Summary:   "Reconcile resolved topics, archive idle threads, decay stale needs_user, and tidy board",
		Payload:   map[string]any{"trigger": "periodic"},
		CreatedAt: formatTimerUTC(nowUTC),
	})
}

// TriggerTopicLifecycleNow runs a full 3-tier Topic Lifecycle pass immediately (used by UI Tidy / Run Now / API)
// and emits a one-way audit notice to #events.
func (e *Engine) TriggerTopicLifecycleNow(ctx context.Context) (TopicLifecycleReport, error) {
	if e == nil || e.store == nil {
		return TopicLifecycleReport{}, newErr("assistant store unavailable", 503)
	}
	nowUTC := e.nowUTC()
	report := e.runTopicLifecyclePass(ctx, e.Config(), nowUTC, true)
	summary := fmt.Sprintf("reconciled=%d orphans=%d archived=%d decayed=%d merged=%d",
		report.Reconciled, report.OrphansPruned, report.Archived, report.Decayed, report.Merged)
	e.appendSystemChannelNotice("events", "schedule.topic_lifecycle", fmt.Sprintf("[INFO] `schedule.topic_lifecycle` [manual] — %s", summary))
	return report, nil
}

func (e *Engine) acquireTopicLifecycleSlot() bool {
	e.archiveMu.Lock()
	defer e.archiveMu.Unlock()
	if e.archiveRun {
		return false
	}
	e.archiveRun = true
	return true
}

func (e *Engine) releaseTopicLifecycleSlot() {
	e.archiveMu.Lock()
	e.archiveRun = false
	e.archiveMu.Unlock()
}

func isTopicDeferredAt(t Topic, nowUTC time.Time) bool {
	return t.DeferredUntil != "" && t.DeferredUntil > formatTimerUTC(nowUTC)
}

func (e *Engine) loadAgentStatesIfNeeded(topics []Topic) (map[string]string, bool) {
	if e == nil || e.deps == nil {
		return nil, false
	}
	for _, t := range topics {
		if len(t.ActiveSessions) > 0 {
			return e.lookupOpsAgentStates()
		}
	}
	return nil, false
}

func (e *Engine) topicHasLiveOwnedSession(t Topic, agentStates map[string]string, statesLoaded bool) bool {
	if e != nil && e.store != nil {
		if owners, err := e.store.ListSessionsOwnedBy(SessionOwnerKindTopic, t.ID); err == nil {
			for _, o := range owners {
				if o.ExplicitWatch {
					return true
				}
				if statesLoaded && isLiveOrWatchedSessionState(agentStates[strings.ToLower(strings.TrimSpace(o.SessionID))]) {
					return true
				}
			}
		}
	}
	if statesLoaded {
		for _, sid := range t.ActiveSessions {
			if isLiveOrWatchedSessionState(agentStates[strings.ToLower(strings.TrimSpace(sid))]) {
				return true
			}
		}
	}
	return false
}

func (e *Engine) hasCommonLifecycleBlocker(t Topic, nowUTC time.Time, agentStates map[string]string, statesLoaded bool) bool {
	if e.ActiveRunForTopic(t.ChannelID, t.ID) != nil {
		return true
	}
	if queued := e.store.CountQueuedInboxByTopic(t.ChannelID); queued[t.ID] > 0 {
		return true
	}
	if pending := e.store.PendingApprovalsByTopic(t.ChannelID); pending[t.ID] > 0 {
		return true
	}
	if timers := e.store.ActiveTimersByTopic(t.ChannelID); timers[t.ID] > 0 {
		return true
	}
	if isTopicDeferredAt(t, nowUTC) {
		return true
	}
	if e.topicHasActiveWatch(t) {
		return true
	}
	return e.topicHasLiveOwnedSession(t, agentStates, statesLoaded)
}

func (e *Engine) topicHasActiveWatch(t Topic) bool {
	if e.deps == nil {
		return false
	}
	watches, wErr := e.deps.ListWatches(t.ChannelID)
	if wErr != nil {
		return false
	}
	for _, w := range watches {
		if topicMatchesWatch(t, t.Summary, w) {
			return true
		}
	}
	return false
}

func (e *Engine) scheduleArchiveRetry(t Topic, nowUTC time.Time, delay time.Duration, bumpCount bool) {
	nextAt := formatTimerUTC(nowUTC.Add(delay))
	cnt := t.ArchiveCheckCount
	if bumpCount {
		cnt++
	}
	_, _ = e.store.UpdateTopic(t.ID, TopicPatch{
		ArchiveCheckCount:  &cnt,
		NextArchiveCheckAt: &nextAt,
	})
}

func (e *Engine) closeTopicOnAutoPass(ctx context.Context, t Topic, status, nowISO string) {
	empty := []string{}
	if _, uErr := e.store.UpdateTopic(t.ID, TopicPatch{Status: &status, ClosedAt: &nowISO, ActiveMCPServers: &empty}); uErr == nil {
		_ = e.store.DeleteTopicFrontierGrant(t.ChannelID, t.ID)
		_ = e.RevokeAuthGrant(t.ChannelID, t.ID, "", "topic_closed")
		if n, _ := e.store.DeleteTimersForTopic(t.ID); n > 0 {
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: t.ChannelID,
				TopicID:   t.ID,
				Data:      map[string]any{"action": "deleted", "topic_id": t.ID},
			})
		}
		e.clearActiveMCPServers(t.ChannelID, t.ID)
		reason := "Topic resolved"
		if status == TopicStatusArchived {
			reason = "Topic archived"
		}
		e.ResolveOpenWidgetActionsForTopic(ctx, t.ID, uidsl.WidgetActionStatusResolved, reason, "lifecycle", "")
		e.emitTopicBindingsClosed(t.ID)
		e.DemoteTopicSessionsOnClose(ctx, t.ID, true)
		e.syncBriefingsOnTopicClosed(ctx, t.ID, status)
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: t.ChannelID, TopicID: t.ID, Data: map[string]any{"reason": "topic_closed", "topic_id": t.ID}})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: t.ChannelID, TopicID: t.ID})
		e.enqueueTopicExtractionAsync(t.ChannelID, t.ID, ExtractionTriggerTopicClose)
	}
}

func (e *Engine) runTopicLifecyclePass(ctx context.Context, cfg Config, now time.Time, manual bool) TopicLifecycleReport {
	trigger := "periodic"
	if manual {
		trigger = "manual"
	}
	nowUTC := now.UTC()
	report := TopicLifecycleReport{
		Trigger: trigger,
		RanAt:   nowUTC.Format(time.RFC3339),
	}
	if e == nil || e.store == nil || !e.acquireTopicLifecycleSlot() {
		return report
	}
	defer e.releaseTopicLifecycleSlot()

	if rtCfg, rErr := e.resolveRuntimeConfig(ctx); rErr == nil {
		cfg = rtCfg
	}
	tcfg := normalizeTopicsConfig(cfg.Topics)
	if !manual && (tcfg.AutoArchiveMinutes == nil || *tcfg.AutoArchiveMinutes <= 0) {
		return report
	}

	// Tier 0: Deterministic resolution (ops/conversation reconcile + empty orphan pruning).
	report.Reconciled = e.reconcileOpenOpsTopicsForLifecycle(ctx, nowUTC, manual)
	report.OrphansPruned = e.pruneEmptyOrphanTopics(nowUTC)

	// Tier 1: Jev Decisions API (idle ongoing archive + stale needs_user decay).
	otherBoardHints := e.buildLifecycleBoardHints(12)
	canDecide := strings.TrimSpace(cfg.APIKey) != "" && strings.TrimSpace(cfg.Models.Decision) != ""
	if tcfg.AutoArchiveMinutes != nil && *tcfg.AutoArchiveMinutes > 0 {
		e.runTier1IdleArchive(ctx, cfg, nowUTC, tcfg, canDecide, otherBoardHints, &report)
	}
	e.runTier1StaleNeedsUserDecay(ctx, cfg, nowUTC, tcfg, canDecide, otherBoardHints, &report)

	// Tier 2: Fast LLM (Haiku) board-level hygiene (merge duplicates / prune superseded topics).
	e.runTier2BoardHygiene(ctx, cfg, nowUTC, manual, &report)

	_ = e.store.SetMeta(metaKeyTopicLifecycleLastRun, report.RanAt)
	if report.totalChanged() > 0 || manual {
		e.publishEvent(StreamEvent{Type: "topics_updated"})
		e.publishEvent(StreamEvent{Type: "timers_updated", Data: map[string]any{"action": "topic_lifecycle"}})
	}
	return report
}

func (e *Engine) pruneEmptyOrphanTopics(nowUTC time.Time) int {
	cutoffISO := formatTimerUTC(nowUTC.Add(-orphanTopicGraceWindow))
	orphans, err := e.store.FindEmptyOrphanTopics(cutoffISO, 15)
	if err != nil || len(orphans) == 0 {
		return 0
	}
	pruned := 0
	for _, t := range orphans {
		if t.NeedsUser || isTopicDeferredAt(t, nowUTC) || len(t.ActiveSessions) > 0 || e.ActiveRunForTopic(t.ChannelID, t.ID) != nil {
			continue
		}
		if queued := e.store.CountQueuedInboxByTopic(t.ChannelID); queued[t.ID] > 0 {
			continue
		}
		if deleted, dErr := e.store.DeleteEmptyTopic(t.ID); dErr == nil && deleted {
			pruned++
		}
	}
	return pruned
}

func (e *Engine) buildLifecycleBoardHints(limit int) []string {
	open, err := e.store.ListOngoingTopicsAllChannels(limit)
	if err != nil || len(open) == 0 {
		return nil
	}
	hints := make([]string, 0, len(open))
	for _, t := range open {
		hints = append(hints, fmt.Sprintf("#%s/$%s: %s", t.ChannelID, t.Slug, truncateText(t.Title, 48)))
	}
	return hints
}

func (e *Engine) runTier1IdleArchive(
	ctx context.Context,
	cfg Config,
	nowUTC time.Time,
	tcfg TopicsConfig,
	canDecide bool,
	boardHints []string,
	report *TopicLifecycleReport,
) {
	nowISO := formatTimerUTC(nowUTC)
	idleCutoffISO := formatTimerUTC(nowUTC.Add(-time.Duration(*tcfg.AutoArchiveMinutes) * time.Minute))
	cands, err := e.store.FindAutoArchiveCandidates(nowISO, idleCutoffISO, 10)
	if err != nil || len(cands) == 0 {
		return
	}
	agentStates, statesLoaded := e.loadAgentStatesIfNeeded(cands)
	for _, t := range cands {
		if ctx.Err() != nil {
			return
		}
		if isTopicDeferredAt(t, nowUTC) {
			continue
		}
		if t.NeedsUser {
			if e.hasConversationBinding(t.ID) {
				remaining := e.reconcileOpenConversationTopics(ctx, []Topic{t})
				if len(remaining) == 0 {
					report.Reconciled++
					continue
				}
				idx := min(t.ArchiveCheckCount, len(archiveBackoffs)-1)
				e.scheduleArchiveRetry(remaining[0], nowUTC, archiveBackoffs[idx], true)
			}
			continue
		}
		if e.hasCommonLifecycleBlocker(t, nowUTC, agentStates, statesLoaded) {
			continue
		}
		if !canDecide {
			e.scheduleArchiveRetry(t, nowUTC, time.Hour, false)
			continue
		}
		if e.evaluateTopicArchiveCandidate(ctx, cfg, nowUTC, nowISO, tcfg.AutoArchiveProb, *tcfg.AutoArchiveMinutes, t, boardHints) {
			report.Archived++
			report.ArchivedSlugs = append(report.ArchivedSlugs, t.Slug)
		}
	}
}

func (e *Engine) runTier1StaleNeedsUserDecay(
	ctx context.Context,
	cfg Config,
	nowUTC time.Time,
	tcfg TopicsConfig,
	canDecide bool,
	boardHints []string,
	report *TopicLifecycleReport,
) {
	if !canDecide {
		return
	}
	nowISO := formatTimerUTC(nowUTC)
	staleCutoffISO := formatTimerUTC(nowUTC.Add(-staleNeedsUserDecayHours * time.Hour))
	cands, err := e.store.FindStaleNeedsUserTopics(nowISO, staleCutoffISO, 8)
	if err != nil || len(cands) == 0 {
		return
	}
	agentStates, statesLoaded := e.loadAgentStatesIfNeeded(cands)
	minProb := max(tcfg.AutoArchiveProb, 0.72)
	for _, t := range cands {
		if ctx.Err() != nil {
			return
		}
		if e.hasCommonLifecycleBlocker(t, nowUTC, agentStates, statesLoaded) {
			continue
		}
		if e.hasConversationBinding(t.ID) {
			if ts, ok := parseMessageTime(t.UpdatedAt); ok && nowUTC.Sub(ts.UTC()) < 12*time.Hour {
				continue
			}
		}
		if e.evaluateTopicArchiveCandidate(ctx, cfg, nowUTC, nowISO, minProb, staleNeedsUserDecayHours*60, t, boardHints) {
			report.Decayed++
			report.ArchivedSlugs = append(report.ArchivedSlugs, t.Slug)
		}
	}
}

func (e *Engine) evaluateTopicArchiveCandidate(
	ctx context.Context,
	cfg Config,
	nowUTC time.Time,
	nowISO string,
	minProb float64,
	defaultIdleMins int,
	t Topic,
	boardHints []string,
) bool {
	msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 6)
	recent := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "user" || m.Role == "assistant" {
			recent = append(recent, m.Role+": "+truncateText(formatMessageContentForLLM(m), 240))
		}
	}
	idleMins := max(defaultIdleMins, 1)
	if ts, ok := parseMessageTime(t.UpdatedAt); ok {
		idleMins = max(int(nowUTC.Sub(ts.UTC()).Minutes()), 1)
	}
	state := map[string]any{
		"topic_title":     t.Title,
		"topic_slug":      t.Slug,
		"topic_channel":   t.ChannelID,
		"needs_user":      t.NeedsUser,
		"idle_minutes":    idleMins,
		"recent_messages": recent,
	}
	if len(boardHints) > 0 {
		state["other_open_topics"] = boardHints
	}
	lCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "topics",
		Stream:    "topics.lifecycle_check",
		ChannelID: t.ChannelID,
		TopicID:   t.ID,
	})
	ans, dErr := e.llm.DecideState(lCtx, cfg, state, []DecisionQuestion{{
		ID:           "should_archive",
		Type:         "noul",
		Instructions: "Has this conversation topic reached a natural stopping point, been superseded by another topic in other_open_topics, or become stale so it can be archived out of the active topics list?",
		Criteria: map[string]string{
			"true":  "Concluded Q&A, completed lookup/config edit, resolved ops check, stale ignored alert, or superseded by another open topic",
			"false": "Ongoing multi-step project, open thread, or actively waiting on user follow-up",
		},
	}})
	if dErr != nil {
		e.scheduleArchiveRetry(t, nowUTC, time.Hour, false)
		return false
	}
	if ans["should_archive"].Prob("true") >= minProb {
		e.closeTopicOnAutoPass(ctx, t, TopicStatusArchived, nowISO)
		return true
	}
	idx := min(t.ArchiveCheckCount, len(archiveBackoffs)-1)
	e.scheduleArchiveRetry(t, nowUTC, archiveBackoffs[idx], true)
	return false
}

type boardHygienePlan struct {
	Merges []struct {
		SourceIDs []string `json:"source_ids"`
		TargetID  string   `json:"target_id"`
		Title     string   `json:"title"`
		Reason    string   `json:"reason"`
	} `json:"merges"`
	Archives []struct {
		TopicID string `json:"topic_id"`
		Reason  string `json:"reason"`
	} `json:"archives"`
}

func (e *Engine) shouldRunBoardHygiene(nowUTC time.Time, manual bool, eligibleCount int) bool {
	if eligibleCount < 2 {
		return false
	}
	if manual {
		return true
	}
	if eligibleCount <= defaultTopicBoardSoftCap {
		return false
	}
	errRaw, _, _ := e.store.GetMeta(metaKeyTopicHygieneLastError)
	if errRaw != "" {
		if errAt, ok := parseMessageTime(errRaw); ok && nowUTC.Sub(errAt) < topicHygieneErrorBackoff {
			return false
		}
	}
	lastRaw, _, _ := e.store.GetMeta(metaKeyTopicHygieneLastRun)
	if lastRaw == "" {
		return true
	}
	if lastAt, ok := parseMessageTime(lastRaw); ok {
		return nowUTC.Sub(lastAt) >= topicHygieneMinInterval
	}
	return true
}

func (e *Engine) eligibleHygieneTopics(tcfg TopicsConfig, nowUTC time.Time, manual bool) []Topic {
	open, err := e.store.ListOngoingTopicsAllChannels(30)
	if err != nil || len(open) == 0 {
		return nil
	}
	agentStates, statesLoaded := e.loadAgentStatesIfNeeded(open)
	minIdleMins := DefaultTopicAutoArchiveMinutes
	if tcfg.AutoArchiveMinutes != nil && *tcfg.AutoArchiveMinutes > 0 {
		minIdleMins = *tcfg.AutoArchiveMinutes
	}
	minIdle := time.Duration(minIdleMins) * time.Minute

	out := make([]Topic, 0, len(open))
	for _, t := range open {
		if t.Pinned || e.hasCommonLifecycleBlocker(t, nowUTC, agentStates, statesLoaded) {
			continue
		}
		if !manual {
			// Periodic background hygiene must never preemptively close needs_user or recently active topics.
			if t.NeedsUser {
				continue
			}
			ts, ok := parseMessageTime(t.UpdatedAt)
			if !ok || nowUTC.Sub(ts.UTC()) < minIdle {
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

func (e *Engine) runTier2BoardHygiene(ctx context.Context, cfg Config, nowUTC time.Time, manual bool, report *TopicLifecycleReport) {
	if !canRunBackgroundLLM(cfg) {
		return
	}
	tcfg := normalizeTopicsConfig(cfg.Topics)
	eligible := e.eligibleHygieneTopics(tcfg, nowUTC, manual)
	if !e.shouldRunBoardHygiene(nowUTC, manual, len(eligible)) {
		return
	}
	model := cmp.Or(strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	if model == "" {
		return
	}

	candByID := make(map[string]Topic, len(eligible))
	rows := make([]map[string]any, 0, len(eligible))
	for _, t := range eligible {
		candByID[t.ID] = t
		rows = append(rows, map[string]any{
			"id":              t.ID,
			"channel_id":      t.ChannelID,
			"slug":            t.Slug,
			"title":           t.Title,
			"needs_user":      t.NeedsUser,
			"updated_at":      t.UpdatedAt,
			"active_sessions": t.ActiveSessions,
			"summary":         truncateText(cmp.Or(t.Summary, t.Title), 140),
		})
	}
	boardJSON, _ := json.Marshal(rows)
	sys := "Inspect this cross-channel list of open Fleet topics and propose conservative board hygiene ONLY when obvious.\n" +
		"- Merge ONLY clearly duplicate threads, split fragments of the same task, or clustered alerts belonging to the same incident/service.\n" +
		"- Archive ONLY clearly superseded or already-finished threads.\n" +
		"- Never merge unrelated work. Return empty arrays if the board is already clean.\n" +
		"Reply ONLY with valid JSON: {\"merges\":[{\"source_ids\":[\"id1\"],\"target_id\":\"id2\",\"title\":\"optional concise title\",\"reason\":\"...\"}],\"archives\":[{\"topic_id\":\"id\",\"reason\":\"...\"}]}"

	hCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	hCtx = telemetry.WithInferenceMeta(hCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "topics",
		Stream: "topics.hygiene_tidy",
	})
	raw, err := e.llm.CompleteTextStrict(hCtx, cfg, model, sys, "Open topics:\n"+string(boardJSON), topicHygieneMaxTokens)
	if err != nil {
		_ = e.store.SetMeta(metaKeyTopicHygieneLastError, nowUTC.Format(time.RFC3339))
		return
	}
	var plan boardHygienePlan
	if json.Unmarshal([]byte(extractJSONObjectText(raw)), &plan) != nil {
		_ = e.store.SetMeta(metaKeyTopicHygieneLastError, nowUTC.Format(time.RFC3339))
		return
	}
	_ = e.store.SetMeta(metaKeyTopicHygieneLastError, "")
	_ = e.store.SetMeta(metaKeyTopicHygieneLastRun, nowUTC.Format(time.RFC3339))

	consumed := make(map[string]bool)
	for _, m := range plan.Merges {
		dst, ok := candByID[strings.TrimSpace(m.TargetID)]
		if !ok || consumed[dst.ID] {
			continue
		}
		var srcIDs []string
		for _, rawSrc := range m.SourceIDs {
			sid := strings.TrimSpace(rawSrc)
			if sid == "" || sid == dst.ID || consumed[sid] {
				continue
			}
			if _, exists := candByID[sid]; exists {
				srcIDs = append(srcIDs, sid)
			}
		}
		if len(srcIDs) == 0 {
			continue
		}
		if _, mergedSources, mErr := e.MergeTopicsBatch(ctx, srcIDs, dst.ID, m.Title); mErr == nil {
			for _, ms := range mergedSources {
				consumed[ms.ID] = true
				report.Merged++
				report.MergedSlugs = append(report.MergedSlugs, ms.Slug)
			}
		}
	}

	nowISO := formatTimerUTC(nowUTC)
	for _, a := range plan.Archives {
		tid := strings.TrimSpace(a.TopicID)
		top, ok := candByID[tid]
		if !ok || consumed[tid] || slices.Contains(report.ArchivedSlugs, top.Slug) {
			continue
		}
		consumed[tid] = true
		e.closeTopicOnAutoPass(ctx, top, TopicStatusArchived, nowISO)
		report.Archived++
		report.ArchivedSlugs = append(report.ArchivedSlugs, top.Slug)
	}
}
