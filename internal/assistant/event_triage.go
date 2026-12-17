package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	metaKeyTriageLastStatus   = "events_triage_last_status"
	triageMaxCardsPerSweep    = 20
	triageDecisionTimeout     = 25 * time.Second
	triageMaxTransientRetries = 3
	triageRetryBackoff        = 60 * time.Second
	triageTopicReopenWindow   = 24 * time.Hour
	maxTriageDefers           = 2
)

// TriageSweepOptions configures a single execution of the Digest-first Triage sweep.
type TriageSweepOptions struct {
	Mode  string `json:"mode,omitempty"` // sweep | briefing
	Force bool   `json:"force,omitempty"`
}

// TriageStatus summarizes the latest EDF Digest-first Triage sweep and open backlog.
type TriageStatus struct {
	Enabled             bool   `json:"enabled"`
	LastRunAt           string `json:"last_run_at,omitempty"`
	LastMode            string `json:"last_mode,omitempty"`
	ReviewedCount       int    `json:"reviewed_count"`
	DirectNotifiedCount int    `json:"direct_notified_count"`
	InvestigatedCount   int    `json:"investigated_count"`
	HandledCount        int    `json:"handled_count"`
	DeferredCount       int    `json:"deferred_count"`
	NoiseCount          int    `json:"noise_count"`
	StaleConflictsCount int    `json:"stale_conflicts_count"`
	OpenCount           int    `json:"open_count"`
	SettlingCount       int    `json:"settling_count"`
	PendingDigestsCount int    `json:"pending_digests_count"`
	ReadyCount          int    `json:"ready_count"`
	NextDueAt           string `json:"next_due_at,omitempty"`
	DeadEventsCount     int    `json:"dead_events_count"`
	MaxPendingDigests   int    `json:"max_pending_digests"`
	QuietHoursActive    bool   `json:"quiet_hours_active,omitempty"`
	LastError           string `json:"last_error,omitempty"`
}

type triageDecisionItem struct {
	ID                string `json:"id"`
	Action            string `json:"action"` // direct_notify | research_brief | investigate | defer | handled | noise
	MergeIntoDigestID string `json:"merge_into_digest_id,omitempty"`
	ResolveBriefingID string `json:"resolve_briefing_id,omitempty"`
	ResolutionReason  string `json:"resolution_reason,omitempty"`
	TraceKey          string `json:"trace_key,omitempty"`
	Channel           string `json:"channel,omitempty"`
	MatchedTopicID    string `json:"matched_topic_id,omitempty"`
	GroupKey          string `json:"group_key,omitempty"`
	Title             string `json:"title,omitempty"`
	BriefLine         string `json:"brief_line,omitempty"`
	Summary           string `json:"summary,omitempty"`
	SuggestedAction   string `json:"suggested_action,omitempty"`
	TriageNote        string `json:"triage_note,omitempty"`
	DeferMinutes      int    `json:"defer_minutes,omitempty"`
	WaitFor           string `json:"wait_for,omitempty"`
	OnTimeout         string `json:"on_timeout,omitempty"` // re_evaluate | briefing | handled
	Urgency           string `json:"urgency,omitempty"`    // action | fyi
	TTLHours          int    `json:"ttl_hours,omitempty"`
	ExpiryCondition   string `json:"expiry_condition,omitempty"`
	PriorityScore     int    `json:"priority_score,omitempty"`
	PriorityReason    string `json:"priority_reason,omitempty"`
	LiveStatus        string `json:"live_status,omitempty"`
	NextCheckMinutes  int    `json:"next_check_minutes,omitempty"`
	WatchCondition    string `json:"watch_condition,omitempty"`
	WatchMaxChecks    int    `json:"watch_max_checks,omitempty"`
	Silent            bool   `json:"silent,omitempty"`
	ActorType         string `json:"-"`
	ActorID           string `json:"-"`
}

func triageEnabled(cfg EventsConfig) bool {
	if cfg.Triage.Enabled == nil {
		return true
	}
	return *cfg.Triage.Enabled
}

func normalizeLLMGroupKey(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range clean {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ':' || r == '/' || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func deriveDeterministicGroupKey(it DigestItem) string {
	if repo := strings.ToLower(strings.TrimSpace(it.Repo)); repo != "" {
		return "repo:" + truncateText(repo, 120)
	}
	for _, b := range it.Bindings {
		prov := strings.ToLower(strings.TrimSpace(b.Provider))
		ch := strings.TrimSpace(b.ChannelID)
		if ch == "" {
			continue
		}
		switch prov {
		case "slack", "signal", "imessage", "discord":
			acct := cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
			thread := strings.TrimSpace(cmp.Or(b.ThreadTS, b.RootTS))
			if thread != "" {
				return truncateText("conv:"+prov+":"+acct+":"+strings.ToLower(ch)+":"+strings.ToLower(thread), 150)
			}
			return truncateText("conv:"+prov+":"+acct+":"+strings.ToLower(ch), 150)
		}
	}
	if sid := strings.ToLower(strings.TrimSpace(it.SessionID)); sid != "" {
		return "session:" + truncateText(sid, 120)
	}
	subj := strings.ToLower(strings.TrimSpace(it.Subject))
	for _, prefix := range []string{"infra:", "job:", "cron:", "device:"} {
		if strings.HasPrefix(subj, prefix) {
			return truncateText(subj, 120)
		}
	}
	return ""
}

func (e *Engine) populateTriageQueueStatus(now time.Time, st *TriageStatus) {
	if e == nil || st == nil {
		return
	}
	if now.IsZero() {
		now = e.nowUTC()
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	quietNow := (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	st.QuietHoursActive = quietNow
	st.MaxPendingDigests = tCfg.MaxPendingDigests
	nowISO := formatTimerUTC(now.UTC())
	if e.store != nil {
		st.OpenCount = e.store.CountOpenDigestItems()
		trig, _ := e.store.GetTriageTriggerState(nowISO, quietNow, tCfg.MaxPendingDigests)
		st.NextDueAt = trig.NextDueAt
		st.SettlingCount = trig.SettlingCount
		st.PendingDigestsCount = trig.PendingDigests
		st.DeferredCount = trig.DeferredCount
		due, _ := e.store.ListDigestItemsDueForTriageWithSettle(nowISO, false, !trig.MaxPendingReached, triageMaxCardsPerSweep)
		if quietNow {
			due = filterUrgentDigestItems(due)
		}
		st.ReadyCount = len(due)
	}
	if dead, ok := e.deps.(DeadEventAccess); ok {
		if rows, err := dead.ListDeadEvents(events.DeadEventFilter{Status: events.DeadEventStatusDead, Limit: 200}); err == nil {
			st.DeadEventsCount = len(rows)
		}
	}
}

// GetTriageStatus returns the current EDF Triage configuration summary and last sweep telemetry.
func (e *Engine) GetTriageStatus() TriageStatus {
	var st TriageStatus
	if e == nil {
		return st
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	if e.store != nil {
		if raw, ok, err := e.store.GetMeta(metaKeyTriageLastStatus); err == nil && ok && strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &st)
		}
	}
	e.populateTriageQueueStatus(e.nowUTC(), &st)
	st.Enabled = (cfg.Events.Enabled == nil || *cfg.Events.Enabled) && triageEnabled(cfg.Events)
	st.MaxPendingDigests = tCfg.MaxPendingDigests
	return st
}

func (e *Engine) saveTriageStatus(st TriageStatus) {
	if e == nil || e.store == nil {
		return
	}
	if b, err := json.Marshal(st); err == nil {
		_ = e.store.SetMeta(metaKeyTriageLastStatus, string(b))
	}
}

func (e *Engine) maybeRunTriageSweep(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	cfg := e.Config()
	if (cfg.Events.Enabled != nil && !*cfg.Events.Enabled) || !triageEnabled(cfg.Events) {
		return
	}
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	if now.IsZero() {
		now = time.Now()
	}
	inBackoff, pendingMode := e.triageRetryState(now)
	if inBackoff {
		return
	}
	if pendingMode == "briefing" {
		e.RunTriageSweep(ctx, now, TriageSweepOptions{Mode: "briefing", Force: false})
		return
	}
	urgentOnly := (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	trig, err := e.store.GetTriageTriggerState(formatTimerUTC(now.UTC()), urgentOnly, tCfg.MaxPendingDigests)
	if err != nil || !trig.DueNow {
		return
	}
	e.RunTriageSweep(ctx, now, TriageSweepOptions{Mode: "sweep", Force: false})
}

func filterUrgentDigestItems(items []DigestItem) []DigestItem {
	var out []DigestItem
	for _, it := range items {
		sev := strings.ToLower(strings.TrimSpace(it.Severity))
		if sev == "error" || sev == "critical" {
			out = append(out, it)
		}
	}
	return out
}

func (e *Engine) bumpTriageRetryCount(id string) int {
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.triageRetryCounts == nil {
		e.triageRetryCounts = make(map[string]int)
	}
	e.triageRetryCounts[id]++
	return e.triageRetryCounts[id]
}

func (e *Engine) setTriageRetryBackoff(until time.Time, mode string) {
	e.routerMu.Lock()
	e.triageRetryBackoffUntil = until
	e.triageRetryMode = mode
	e.routerMu.Unlock()
}

func (e *Engine) clearTriageRetryBackoff() {
	e.routerMu.Lock()
	e.triageRetryBackoffUntil = time.Time{}
	e.triageRetryMode = ""
	e.routerMu.Unlock()
}

func (e *Engine) triageRetryState(now time.Time) (inBackoff bool, pendingMode string) {
	e.routerMu.Lock()
	until := e.triageRetryBackoffUntil
	mode := e.triageRetryMode
	e.routerMu.Unlock()
	if until.IsZero() {
		return false, ""
	}
	if now.Before(until) {
		return true, mode
	}
	return false, mode
}

func (e *Engine) clearTriageRetryCounts(due []DigestItem) {
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, it := range due {
		delete(e.triageRetryCounts, it.ID)
	}
}

func extractLLMHTTPStatusCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	_, rest, ok := strings.Cut(err.Error(), "LLM HTTP ")
	if !ok || len(rest) < 3 {
		return 0, false
	}
	code, convErr := strconv.Atoi(rest[:3])
	if convErr != nil {
		return 0, false
	}
	return code, true
}

func isRetryableTriageError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if code, ok := extractLLMHTTPStatusCode(err); ok {
		return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
	}
	return true
}

func formatTriageRetryNote(model string, err error) string {
	modelLabel := cmp.Or(strings.TrimSpace(model), "LLM")
	if err == nil {
		return fmt.Sprintf("Transient LLM error (%s); retrying automatically", modelLabel)
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "truncated content"):
		return fmt.Sprintf("Triage output truncated (%s); retrying smaller batch", modelLabel)
	case strings.Contains(low, "empty content"):
		return fmt.Sprintf("LLM returned empty content (%s); retrying automatically", modelLabel)
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timed out") || strings.Contains(low, "timeout"):
		return fmt.Sprintf("LLM timeout (%s); retrying automatically", modelLabel)
	case strings.Contains(low, "429") || strings.Contains(low, "rate limit"):
		return fmt.Sprintf("LLM rate limit (%s); retrying automatically", modelLabel)
	default:
		if code, ok := extractLLMHTTPStatusCode(err); ok {
			return fmt.Sprintf("Transient LLM HTTP %d (%s); retrying automatically", code, modelLabel)
		}
		return fmt.Sprintf("Transient LLM error (%s); retrying automatically", modelLabel)
	}
}

func (e *Engine) deferTransientTriageBatch(due []DigestItem, now time.Time, model string, llmErr error) []DigestItem {
	nextSettleISO := formatTimerUTC(now.UTC().Add(triageRetryBackoff))
	nowISO := formatTimerUTC(now.UTC())
	note := formatTriageRetryNote(model, llmErr)
	traceReason := note
	if llmErr != nil {
		traceReason = truncateText(llmErr.Error(), 160)
	}
	var exhausted []DigestItem
	for _, it := range due {
		attempts := e.bumpTriageRetryCount(it.ID)
		if attempts < triageMaxTransientRetries {
			_, _ = e.store.DeferDigestTransientRetry(it.ID, it.Revision, nextSettleISO, nowISO, note)
			e.recordTriageDecisionTrace(it, triageDecisionItem{
				TriageNote: traceReason,
				ActorType:  ActorTypeSystem,
				ActorID:    "triage_retry",
			}, "retry_backoff", normalizeDigestChannel(it.SuggestedChannel), "", 0)
			continue
		}
		exhausted = append(exhausted, it)
	}
	return exhausted
}

func (e *Engine) autoResolveExpiredHandledDefers(due []DigestItem, nowISO string, st *TriageStatus) []DigestItem {
	remaining := make([]DigestItem, 0, len(due))
	for _, it := range due {
		if it.HoldUntil != "" && it.HoldUntil <= nowISO && it.Revision <= it.ReviewedRevision && it.DeferOnTimeout == "handled" && !importantNotice(it) {
			st.ReviewedCount++
			chID := normalizeDigestChannel(it.SuggestedChannel)
			dec := triageDecisionItem{
				ID:         it.ID,
				Action:     "handled",
				TriageNote: cmp.Or(it.TriageNote, "Deferred wait window expired with no escalation"),
				ActorType:  ActorTypeSystem,
				ActorID:    "triage_defer_timeout",
			}
			updated, committed, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
				Status:             DigestStatusHandled,
				SuggestedChannel:   chID,
				TriageNote:         dec.TriageNote,
				ClearDefer:         true,
				ReviewedEventCount: it.EventCount,
				ReadSource:         "triage",
				DispositionReason:  "triage_defer_timeout",
				NowISO:             nowISO,
			})
			if err != nil {
				remaining = append(remaining, it)
				continue
			}
			if !committed {
				st.StaleConflictsCount++
				e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
				continue
			}
			st.HandledCount++
			e.recordTriageDecisionTrace(updated, dec, "handled", chID, "", 0)
			e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": it.ID, "item": updated}})
			continue
		}
		remaining = append(remaining, it)
	}
	return remaining
}

func (e *Engine) finishEmptyTriageSweep(ctx context.Context, now time.Time, nowISO string, st *TriageStatus, publish bool) TriageStatus {
	e.clearTriageRetryBackoff()
	e.enqueueDueBriefingRechecks(ctx, nowISO)
	e.populateTriageQueueStatus(now, st)
	e.saveTriageStatus(*st)
	if publish {
		e.publishEvent(StreamEvent{Type: "triage_updated", Data: *st})
	}
	return *st
}

func (e *Engine) decideTriageBatchWithFallback(
	ctx context.Context,
	rtCfg Config,
	tCfg EventTriageConfig,
	due []DigestItem,
	candTopics []map[string]any,
	recentGroupKeys []string,
	activeBriefings []DigestItem,
	jevScores map[string]jevCardScore,
	mode string,
	now time.Time,
	st *TriageStatus,
) (map[string]triageDecisionItem, bool) {
	due = e.limitTriageRetryBatch(due)
	decisions, llmErr := e.decideTriageBatchWithScores(ctx, rtCfg, tCfg, due, candTopics, recentGroupKeys, activeBriefings, jevScores, mode)
	if llmErr == nil {
		e.clearTriageRetryBackoff()
		e.clearTriageRetryCounts(due)
		return decisions, false
	}
	st.LastError = llmErr.Error()
	if isRetryableTriageError(llmErr) {
		failedModel := resolveTriageModelForBatch(rtCfg, tCfg, mode, maxJevPriorityScore(jevScores))
		due = e.deferTransientTriageBatch(due, now, failedModel, llmErr)
		if len(due) == 0 {
			e.setTriageRetryBackoff(now.Add(triageRetryBackoff), mode)
			e.populateTriageQueueStatus(now, st)
			e.saveTriageStatus(*st)
			e.publishEvent(StreamEvent{Type: "triage_updated", Data: *st})
			return nil, true
		}
	}
	e.clearTriageRetryBackoff()
	decisions = fallbackTriageDecisions(due)
	mergeJevScoresIntoDecisions(due, decisions, jevScores)
	e.clearTriageRetryCounts(due)
	return decisions, false
}

// RunTriageSweep evaluates due unread Digest cards in one batched reasoning pass and routes direct_notify vs investigate outputs.
func (e *Engine) RunTriageSweep(ctx context.Context, now time.Time, opts TriageSweepOptions) TriageStatus {
	if e == nil || e.store == nil {
		return TriageStatus{}
	}
	if now.IsZero() {
		now = time.Now()
	}
	e.triageMu.Lock()
	defer e.triageMu.Unlock()

	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	mode := strings.ToLower(cmp.Or(strings.TrimSpace(opts.Mode), "sweep"))
	if mode != "briefing" {
		mode = "sweep"
	}

	st := TriageStatus{
		Enabled:           (cfg.Events.Enabled == nil || *cfg.Events.Enabled) && triageEnabled(cfg.Events),
		MaxPendingDigests: tCfg.MaxPendingDigests,
		LastRunAt:         formatTimerUTC(now.UTC()),
		LastMode:          mode,
	}
	nowISO := formatTimerUTC(now.UTC())
	if !opts.Force && !st.Enabled {
		e.populateTriageQueueStatus(now, &st)
		return st
	}

	e.routerMu.Lock()
	e.triageLastSweepAt = now
	e.routerMu.Unlock()

	e.PruneLiveBriefingBoard(now)

	quietNow := !opts.Force && (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	trig, _ := e.store.GetTriageTriggerState(nowISO, quietNow, tCfg.MaxPendingDigests)
	respectSettle := !opts.Force && !trig.MaxPendingReached
	due, err := e.store.ListDigestItemsDueForTriageWithSettle(nowISO, mode == "briefing", respectSettle, triageMaxCardsPerSweep)
	if err != nil {
		st.LastError = err.Error()
		e.populateTriageQueueStatus(now, &st)
		e.saveTriageStatus(st)
		return st
	}
	if quietNow {
		due = filterUrgentDigestItems(due)
	}
	if mode == "sweep" && len(due) > 0 {
		due = e.autoResolveExpiredHandledDefers(due, nowISO, &st)
	}
	if len(due) == 0 {
		return e.finishEmptyTriageSweep(ctx, now, nowISO, &st, st.HandledCount > 0)
	}

	rtCfg := cfg
	if resolved, rErr := e.resolveRuntimeConfig(ctx); rErr == nil {
		rtCfg = resolved
	}
	activeBriefings, _ := e.store.ListLiveBriefingItems(24)
	due = e.enrichBriefingSlackDisplayNames(ctx, due)
	jevScores, _ := e.preScoreTriageBatchWithJev(ctx, rtCfg, tCfg, due, activeBriefings, mode)
	due = e.applyJevFastNoiseDrop(due, jevScores, nowISO, &st)
	if len(due) == 0 {
		return e.finishEmptyTriageSweep(ctx, now, nowISO, &st, true)
	}

	since24h := formatTimerUTC(now.UTC().Add(-triageTopicReopenWindow))
	candMap, candTopics, recentGroupKeys := e.loadCandidateTriageTopics(25, since24h)
	decisions, paused := e.decideTriageBatchWithFallback(ctx, rtCfg, tCfg, due, candTopics, recentGroupKeys, activeBriefings, jevScores, mode, now, &st)
	if paused {
		return st
	}

	e.executeTriageDecisions(ctx, cfg, tCfg, due, decisions, candMap, mode, opts.Force, now, &st)
	e.enqueueDueBriefingRechecks(ctx, nowISO)
	e.populateTriageQueueStatus(now, &st)
	e.saveTriageStatus(st)
	e.publishEvent(StreamEvent{Type: "triage_updated", Data: st})
	return st
}

func (e *Engine) enqueueDueBriefingRechecks(ctx context.Context, nowISO string) {
	if e == nil || e.store == nil || e.llm == nil {
		return
	}
	dueRecheck, err := e.store.ListDueBriefingRecheckItems(nowISO, 8)
	if err != nil || len(dueRecheck) == 0 {
		return
	}
	now := parseStoreTimestampUTC(nowISO, e.nowUTC())
	var filtered []DigestItem
	for _, it := range dueRecheck {
		// Recheck items whose active check timestamp is due (including legacy >2h items without next_check_at).
		if resolveDigestItemNextCheckAt(it, now) <= nowISO {
			filtered = append(filtered, it)
		}
	}
	if len(filtered) > 0 {
		_, _ = e.EnqueueBriefingWorkerJob(ctx, filtered, briefingRecheckSource, "scheduled active resolution check")
	}
}

func (e *Engine) buildTriageCardViews(due []DigestItem) []map[string]any {
	cardViews := make([]map[string]any, 0, len(due))
	prefs := e.activeMutePreferences(e.nowUTC())
	for _, it := range due {
		entry := map[string]any{
			"id":                it.ID,
			"category":          it.Category,
			"suggested_channel": it.SuggestedChannel,
			"subject":           it.Subject,
			"title":             it.Title,
			"summary":           truncateText(it.Summary, 700),
			"bullets":           it.Bullets,
			"event_count":       it.EventCount,
			"severity":          it.Severity,
			"trusted":           it.IsTrusted(),
			"hold_count":        it.HoldCount,
			"max_defers":        maxTriageDefers,
		}
		if it.DeferWaitFor != "" {
			entry["defer_wait_for"] = it.DeferWaitFor
		}
		if it.DeferOnTimeout != "" {
			entry["defer_on_timeout"] = it.DeferOnTimeout
		}
		if it.TriageNote != "" {
			entry["prior_triage_note"] = it.TriageNote
		}
		if gk := deriveDeterministicGroupKey(it); gk != "" {
			entry["structural_group_key"] = gk
		}
		if it.TraceKey != "" {
			entry["trace_key"] = it.TraceKey
		}
		rawEvs, _ := e.store.ListDigestRawEvents(it.ID)
		prefs.annotate(entry, it, rawEvs)
		if len(rawEvs) > 0 {
			sample := make([]map[string]any, 0, min(len(rawEvs), 5))
			for _, re := range rawEvs[:min(len(rawEvs), 5)] {
				sample = append(sample, map[string]any{
					"raw_event_id": re.RawEventID,
					"type":         re.EventType,
					"source":       re.Source,
					"actor":        re.Actor,
					"trusted":      re.Trusted,
					"title":        re.Title,
				})
			}
			entry["raw_events_sample"] = sample
		}
		if it.Repo != "" {
			entry["repo"] = it.Repo
		}
		if it.SessionID != "" {
			entry["session_id"] = it.SessionID
		}
		cardViews = append(cardViews, entry)
	}
	return cardViews
}

func triageDecisionMaxTokens(cardCount int) int {
	return min(max(2400, cardCount*200), 4096)
}

func (e *Engine) decideTriageBatchWithScores(
	ctx context.Context,
	rtCfg Config,
	tCfg EventTriageConfig,
	due []DigestItem,
	candidateTopics []map[string]any,
	recentGroupKeys []string,
	activeBriefings []DigestItem,
	jevScores map[string]jevCardScore,
	mode string,
) (map[string]triageDecisionItem, error) {
	if e.llm == nil {
		return fallbackTriageDecisions(due), nil
	}
	if strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled {
		return fallbackTriageDecisions(due), nil
	}
	model := resolveTriageModelForBatch(rtCfg, tCfg, mode, maxJevPriorityScore(jevScores))
	if model == "" {
		return fallbackTriageDecisions(due), nil
	}

	enriched := e.enrichBriefingSlackDisplayNames(ctx, due)
	cardViews := e.buildTriageCardViews(enriched)
	attachJevScoresToCardViews(cardViews, jevScores)

	payload := map[string]any{
		"mode":             mode,
		"cards":            cardViews,
		"candidate_topics": candidateTopics,
	}
	if len(activeBriefings) == 0 && e.store != nil {
		activeBriefings, _ = e.store.ListLiveBriefingItems(24)
	}
	if briefViews := buildActiveBriefingPromptViews(activeBriefings); len(briefViews) > 0 {
		payload["active_briefings"] = briefViews
	}
	if len(recentGroupKeys) > 0 {
		payload["recent_group_keys"] = recentGroupKeys
	}
	if notes := strings.TrimSpace(rtCfg.Events.Proactive.TriageNotes); notes != "" {
		payload["triage_notes"] = notes
	}
	if prefs := e.loadLearnedStreamPrefs(); prefs != "" {
		payload["learned_prefs"] = prefs
	}
	payloadJSON, _ := json.Marshal(payload)

	tCtx, cancel := context.WithTimeout(ctx, triageDecisionTimeout)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.triage_sweep",
	})
	out, cErr := e.llm.CompleteTextStrict(tCtx, rtCfg, model, triageDecisionSysPrompt, string(payloadJSON), triageDecisionMaxTokens(len(due)))
	if cErr != nil {
		return nil, cErr
	}
	parsed, pErr := parseTriageDecisionsJSON(out)
	if pErr != nil {
		return nil, pErr
	}
	if len(parsed) == 0 {
		return nil, newErr("empty triage response", http.StatusBadGateway)
	}
	for _, it := range due {
		if parsed[it.ID].Action == "" {
			return nil, newErr("incomplete triage decisions", http.StatusBadGateway)
		}
	}
	for k, d := range parsed {
		d.ActorType = ActorTypeJev
		d.ActorID = model
		parsed[k] = d
	}
	mergeJevScoresIntoDecisions(due, parsed, jevScores)
	return parsed, nil
}

func parseTriageDecisionsJSON(raw string) (map[string]triageDecisionItem, error) {
	clean := strings.TrimSpace(raw)
	if start := strings.IndexByte(clean, '{'); start >= 0 {
		if end := strings.LastIndexByte(clean, '}'); end > start {
			clean = clean[start : end+1]
		}
	}
	var env struct {
		Decisions []triageDecisionItem `json:"decisions"`
	}
	if err := json.Unmarshal([]byte(clean), &env); err != nil {
		return nil, err
	}
	out := make(map[string]triageDecisionItem, len(env.Decisions))
	for _, d := range env.Decisions {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		d.ID = id
		d.Action = normalizeTriageDecisionAction(d.Action)
		if ch := strings.TrimSpace(d.Channel); ch != "" {
			d.Channel = normalizeDigestChannel(ch)
		}
		out[id] = d
	}
	return out, nil
}

func normalizeTriageDecisionAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "direct_notify", "research_brief", "investigate", "defer", "handled", "noise":
		return strings.ToLower(strings.TrimSpace(raw))
	case "hold":
		return "defer"
	default:
		return ""
	}
}

func fallbackTriageDecisions(due []DigestItem) map[string]triageDecisionItem {
	out := make(map[string]triageDecisionItem, len(due))
	for _, it := range due {
		sev := strings.ToLower(strings.TrimSpace(it.Severity))
		action := "review"
		note := "Automatic triage unavailable. Review this update."
		switch sev {
		case "error", "critical":
			action = "investigate"
			note = "Escalated for investigation due to " + sev + " severity"
		case "warn":
			action = "direct_notify"
			note = "Surfaced warning update"
		}
		out[it.ID] = triageDecisionItem{
			ID:         it.ID,
			Action:     action,
			Channel:    normalizeDigestChannel(it.SuggestedChannel),
			Title:      it.Title,
			Summary:    it.Summary,
			TriageNote: note,
			ActorType:  ActorTypeSystem,
			ActorID:    "triage_fallback",
		}
	}
	return out
}
