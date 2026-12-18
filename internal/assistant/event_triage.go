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
	triageMaxTransientRetries = 2
	triageRetryBackoff        = 60 * time.Second
)

// TriageSweepOptions configures one execution of the single-path Digest Triage sweep.
type TriageSweepOptions struct {
	Mode     string `json:"mode,omitempty"` // sweep | briefing
	Force    bool   `json:"force,omitempty"`
	DigestID string `json:"digest_id,omitempty"`
}

// TriageStatus summarizes the latest single-path Digest -> Triage sweep and packet backlog.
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
	DigestID          string           `json:"digest_id"`
	Action            string           `json:"action"`      // noise | defer | create_briefing | update_briefing | resolve_briefing | research_briefing | escalate_topic
	NotifyMode        string           `json:"notify_mode"` // silent | notify | urgent
	TargetBriefingID  string           `json:"target_briefing_id,omitempty"`
	AbsorbBriefingIDs []string         `json:"absorb_briefing_ids,omitempty"`
	LinkDecision      string           `json:"link_decision,omitempty"` // attach | suggest | new
	SuggestBriefingID string           `json:"suggest_briefing_id,omitempty"`
	SuggestReason     string           `json:"suggest_reason,omitempty"`
	TrackStatus       string           `json:"track_status,omitempty"`
	TrackStatusLine   string           `json:"track_status_line,omitempty"`
	TrackLabel        string           `json:"track_label,omitempty"`
	Channel           string           `json:"channel,omitempty"`
	MatchedTopicID    string           `json:"matched_topic_id,omitempty"`
	GroupKey          string           `json:"group_key,omitempty"`
	GroupLabel        string           `json:"group_label,omitempty"`
	Headline          string           `json:"headline,omitempty"`
	Summary           string           `json:"summary,omitempty"`
	LiveStatus        string           `json:"live_status,omitempty"`
	SuggestedAction   string           `json:"suggested_action,omitempty"`
	Urgency           string           `json:"urgency,omitempty"` // action | fyi
	PriorityScore     int              `json:"priority_score,omitempty"`
	PriorityReason    string           `json:"priority_reason,omitempty"`
	Facts             []string         `json:"facts,omitempty"`
	OpenLoops         []PacketOpenLoop `json:"open_loops,omitempty"`
	WatchCondition    string           `json:"watch_condition,omitempty"`
	NextCheckMinutes  int              `json:"next_check_minutes,omitempty"`
	ResolutionReason  string           `json:"resolution_reason,omitempty"`
	DeferMinutes      int              `json:"defer_minutes,omitempty"`
	WaitFor           string           `json:"wait_for,omitempty"`
	OnTimeout         string           `json:"on_timeout,omitempty"` // re_evaluate | surface | noise
	Reason            string           `json:"reason,omitempty"`
	RuleID            string           `json:"-"`
	ActorType         string           `json:"-"`
	ActorID           string           `json:"-"`
}

type stage2LLMRequestPacket struct {
	Packet      DigestPacket
	Constraints TriageRuleConstraints
	ActiveBrief *BriefingItem
	EvalCtx     TriageRuleEvalContext
	Correlation CorrelationResult
}

func triageEnabled(cfg EventsConfig) bool {
	return cfg.Triage.Enabled == nil || *cfg.Triage.Enabled
}

// GetTriageStatus returns the current Triage queue and latest sweep status.
func (e *Engine) GetTriageStatus() TriageStatus {
	if e == nil || e.store == nil {
		return TriageStatus{}
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	var st TriageStatus
	if raw, _, err := e.store.GetMeta(metaKeyTriageLastStatus); err == nil && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &st)
	}
	st.Enabled = triageEnabled(cfg.Events)
	st.MaxPendingDigests = tCfg.MaxPendingPackets
	st.QuietHoursActive = inQuietHours(cfg.Events, e.nowUTC())
	if st.Enabled && cfg.Events.Enabled != nil && !*cfg.Events.Enabled {
		st.Enabled = false
	}
	if dead, ok := e.deps.(DeadEventAccess); ok && dead != nil {
		if deadList, dErr := dead.ListDeadEvents(events.DeadEventFilter{Status: events.DeadEventStatusDead, Limit: 200}); dErr == nil {
			st.DeadEventsCount = len(deadList)
		}
	}
	st.PendingDigestsCount = e.store.CountPendingDigests()
	st.OpenCount = e.store.CountActiveBriefingItems("")
	if page, pErr := e.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 200}); pErr == nil {
		nowISO := formatTimerUTC(e.nowUTC())
		for _, pkt := range page.Items {
			if pkt.SettleUntil == "" || pkt.SettleUntil <= nowISO {
				st.ReadyCount++
			} else {
				st.SettlingCount++
				if st.NextDueAt == "" || pkt.SettleUntil < st.NextDueAt {
					st.NextDueAt = pkt.SettleUntil
				}
			}
		}
	}
	return st
}

func (e *Engine) saveTriageStatus(st TriageStatus) {
	if e == nil || e.store == nil {
		return
	}
	b, err := json.Marshal(st)
	if err == nil {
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
	pending := e.store.CountPendingDigests()
	if pending == 0 {
		return
	}
	e.triageMu.Lock()
	lastSweep := e.triageLastSweepAt
	backoffUntil := e.triageRetryBackoffUntil
	retryMode := e.triageRetryMode
	e.triageMu.Unlock()

	if !backoffUntil.IsZero() && now.Before(backoffUntil) {
		return
	}
	mode := cmp.Or(retryMode, "sweep")
	if pending < tCfg.MaxPendingPackets && !lastSweep.IsZero() && now.Sub(lastSweep) < 2*time.Second {
		return
	}
	e.RunTriageSweep(ctx, now, TriageSweepOptions{Mode: mode, Force: pending >= tCfg.MaxPendingPackets})
}

func (e *Engine) findActiveBriefingForPacket(pkt DigestPacket) *BriefingItem {
	if pkt.TraceKey != "" || (pkt.Subject != "" && !sharedSubject(pkt.Subject)) {
		activeBrief, _ := e.store.FindMatchingActiveBriefing(pkt.TraceKey, pkt.Category, pkt.Subject)
		return activeBrief
	}
	return nil
}

// tryImmediateStage0Triage evaluates immediate-tier packets against Stage 0 terminal rules synchronously.
func (e *Engine) tryImmediateStage0Triage(ctx context.Context, pkt DigestPacket, now time.Time) bool {
	if e == nil || e.store == nil || pkt.ID == "" {
		return false
	}
	cfg := e.Config()
	if (cfg.Events.Enabled != nil && !*cfg.Events.Enabled) || !triageEnabled(cfg.Events) {
		return false
	}
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	rules, err := e.store.ListTriageRules()
	if err != nil || len(rules) == 0 {
		return false
	}
	if len(pkt.RawEvents) == 0 {
		pkt.RawEvents, _ = e.store.ListDigestRawEvents(pkt.ID)
	}
	activeBrief := e.findActiveBriefingForPacket(pkt)
	evalCtx := e.buildTriageEvalContext(pkt)
	if activeBrief == nil {
		activeBrief = evalCtx.Correlation.TargetBriefing
	}
	termRule, _ := EvaluateTriageRulesForPacketWithContext(rules, pkt, pkt.RawEvents, e.loadBusEventsForRaw(pkt.RawEvents), activeBrief, evalCtx, now)
	if termRule == nil {
		return false
	}
	claimed, ok, cErr := e.store.ClaimSingleDigestPacket(pkt.ID, now)
	if cErr != nil || !ok {
		return false
	}
	return e.dispatchImmediateStage0Claimed(ctx, cfg, tCfg, rules, claimed, now)
}

func (e *Engine) dispatchImmediateStage0Claimed(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	rules []TriageRule,
	claimed DigestPacket,
	now time.Time,
) bool {
	activeBrief := e.findActiveBriefingForPacket(claimed)
	busMap := e.loadBusEventsForRaw(claimed.RawEvents)
	evalCtx := e.buildTriageEvalContext(claimed)
	if activeBrief == nil {
		activeBrief = evalCtx.Correlation.TargetBriefing
	}
	termRule, constraints := EvaluateTriageRulesForPacketWithContext(rules, claimed, claimed.RawEvents, busMap, activeBrief, evalCtx, now)
	nowISO := formatTimerUTC(now.UTC())
	for _, rid := range constraints.MatchedRuleIDs {
		_ = e.store.RecordTriageRuleHit(rid, nowISO)
	}
	if termRule == nil {
		_, _ = e.store.ResetDigestForRetriage(claimed.ID)
		return false
	}
	dec := buildDecisionFromTerminalRule(*termRule, claimed, activeBrief, tCfg)
	if dec.Action == "escalate_topic" && evalCtx.Route.Topic != nil {
		dec.MatchedTopicID = evalCtx.Route.Topic.ID
		dec.Channel = evalCtx.Route.Topic.ChannelID
	}
	card := resolvedTriageCard{
		Packet:       claimed,
		Decision:     dec,
		ActiveBrief:  activeBrief,
		Correlation:  evalCtx.Correlation,
		Channel:      cmp.Or(dec.Channel, claimed.SuggestedChannel, "general"),
		MatchedTopic: dec.MatchedTopicID,
	}
	candMap, _ := e.loadCandidateTriageTopics(12)
	st := e.GetTriageStatus()
	e.executeTriageDecisions(ctx, cfg, tCfg, []resolvedTriageCard{card}, candMap, "sweep", true, now, &st)
	st.ReviewedCount = 1
	st.PendingDigestsCount = e.store.CountPendingDigests()
	st.OpenCount = e.store.CountActiveBriefingItems("")
	e.saveTriageStatus(st)
	return true
}

// RunTriageSweep claims due Digest packets, executes Stage 0 rules -> Stage 1 compaction -> Stage 2 LLM reasoning, and mutates Briefing & notifications.
func (e *Engine) RunTriageSweep(ctx context.Context, now time.Time, opts TriageSweepOptions) TriageStatus {
	if e == nil || e.store == nil {
		return TriageStatus{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != "briefing" {
		mode = "sweep"
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)

	e.triageMu.Lock()
	e.triageLastSweepAt = now
	e.triageMu.Unlock()

	_, _ = e.store.PruneExpiredTriageRules(now)
	_, _ = e.store.ReclaimStuckTriagingDigests(now, 5*time.Minute)
	_, _ = e.store.UnsnoozeDueBriefingItems(now)

	st := e.GetTriageStatus()
	st.LastRunAt = formatTimerUTC(now.UTC())
	st.LastMode = mode
	st.ReviewedCount = 0
	st.DirectNotifiedCount = 0
	st.InvestigatedCount = 0
	st.HandledCount = 0
	st.DeferredCount = 0
	st.NoiseCount = 0
	st.LastError = ""

	var (
		due []DigestPacket
		err error
	)
	if cleanID := strings.TrimSpace(opts.DigestID); cleanID != "" {
		pkt, ok, cErr := e.store.ClaimSingleDigestPacket(cleanID, now)
		err = cErr
		if ok {
			due = []DigestPacket{pkt}
		}
	} else {
		due, err = e.store.ClaimDueDigestPackets(now, tCfg.MaxPendingPackets, triageMaxCardsPerSweep, opts.Force)
	}
	if err != nil {
		st.LastError = err.Error()
		e.saveTriageStatus(st)
		return st
	}
	if len(due) == 0 {
		e.saveTriageStatus(st)
		return st
	}

	rules, _ := e.store.ListTriageRules()
	nowISO := formatTimerUTC(now.UTC())
	stage0Decisions, stage2Queue := e.evaluateStage0TriageQueue(due, rules, tCfg, now, nowISO)

	var candMap map[string]Topic
	var stage2Decisions []resolvedTriageCard
	var llmErr error
	if len(stage2Queue) > 0 {
		var candTopics []map[string]any
		candMap, candTopics = e.loadCandidateTriageTopics(12)
		activeBoard, _ := e.store.ListLiveBriefingItems("")
		e.hydrateBriefingAttachedSessions(activeBoard)
		corrRules, _ := e.store.ListCorrelationRules()
		lessons, _ := e.store.ListRecentGroupingLessons(6)
		e.enrichStage2QueueWithCorrelation(ctx, cfg, tCfg, stage2Queue, activeBoard, corrRules, lessons)
		stage2Decisions, llmErr = e.evaluateStage2TriageLLM(ctx, cfg, tCfg, stage2Queue, candTopics, activeBoard, lessons, now)
		if llmErr != nil {
			st.LastError = llmErr.Error()
			// Requeue sealed packets back to collecting unless permanent failure so nothing is dropped.
			e.handleStage2TriageFailure(ctx, stage2Queue, mode, llmErr, now)
		}
	}

	allCards := make([]resolvedTriageCard, 0, len(stage0Decisions)+len(stage2Decisions))
	allCards = append(allCards, stage0Decisions...)
	allCards = append(allCards, stage2Decisions...)
	if len(allCards) > 0 {
		e.executeTriageDecisions(ctx, cfg, tCfg, allCards, candMap, mode, opts.Force, now, &st)
	}

	st.ReviewedCount = len(allCards)
	st.PendingDigestsCount = e.store.CountPendingDigests()
	st.OpenCount = e.store.CountActiveBriefingItems("")
	e.saveTriageStatus(st)

	if len(allCards) > 0 {
		e.publishEvent(StreamEvent{
			Type: "digest_updated",
			Data: map[string]any{"action": "triage_sweep", "reviewed": len(allCards), "mode": mode},
		})
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "action": "triage_sweep", "active_count": st.OpenCount},
		})
	}
	return st
}

// ForceTriageDigestPacket seals and immediately triages one Digest packet on user command.
func (e *Engine) ForceTriageDigestPacket(ctx context.Context, digestID string) (DigestPacket, error) {
	if e == nil || e.store == nil {
		return DigestPacket{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if _, err := e.store.ResetDigestForRetriage(digestID); err != nil {
		return DigestPacket{}, err
	}
	e.RunTriageSweep(ctx, e.nowUTC(), TriageSweepOptions{Mode: "sweep", Force: true, DigestID: digestID})
	pkt, err := e.store.GetDigestPacket(digestID)
	if err != nil || pkt == nil {
		return DigestPacket{}, newErr(fmt.Sprintf("digest %q not found", digestID), http.StatusNotFound)
	}
	return *pkt, nil
}

func buildDecisionFromTerminalRule(r TriageRule, pkt DigestPacket, active *BriefingItem, tCfg EventTriageConfig) triageDecisionItem {
	dec := triageDecisionItem{
		DigestID:      pkt.ID,
		Channel:       cmp.Or(r.ActionParams.Channel, pkt.SuggestedChannel, "general"),
		Headline:      cmp.Or(r.ActionParams.Headline, pkt.Title),
		Summary:       pkt.Summary,
		Urgency:       cmp.Or(r.ActionParams.Urgency, "action"),
		NotifyMode:    cmp.Or(r.ActionParams.NotifyMode, "notify"),
		PriorityScore: r.ActionParams.Priority,
		Reason:        cmp.Or(r.Reason, r.Name),
		RuleID:        r.ID,
		ActorType:     ActorTypeRule,
		ActorID:       r.ID,
	}
	if active != nil {
		dec.TargetBriefingID = active.ID
	}
	switch r.Action {
	case TriageRuleActionNoise:
		dec.Action = "noise"
		dec.NotifyMode = "silent"
	case TriageRuleActionResolveBriefing:
		dec.Action = "resolve_briefing"
		dec.NotifyMode = cmp.Or(r.ActionParams.NotifyMode, "silent")
		dec.ResolutionReason = cmp.Or(r.ActionParams.ResolutionReason, r.Reason, "Resolved by rule "+r.Name)
		if active == nil {
			// Nothing live to resolve -> mark packet noise cleanly rather than inventing a Briefing item.
			dec.Action = "noise"
		}
	case TriageRuleActionSurfaceBriefing:
		if active != nil {
			dec.Action = "update_briefing"
		} else {
			dec.Action = "create_briefing"
		}
	case TriageRuleActionEscalateTopic:
		dec.Action = "escalate_topic"
		dec.Urgency = "action"
		if dec.PriorityScore <= 0 {
			dec.PriorityScore = 90
		}
	case TriageRuleActionDeferToSchedule:
		dec.Action = "defer"
		dec.NotifyMode = "silent"
		mins := r.ActionParams.DeferMinutes
		if mins <= 0 {
			mins = 60
		}
		dec.DeferMinutes = mins
		dec.WaitFor = cmp.Or(r.Reason, "rule:"+r.Name)
		dec.OnTimeout = "surface"
		if pkt.DeferCount >= tCfg.MaxDefers {
			dec.Action = "create_briefing"
			dec.NotifyMode = "notify"
		}
	}
	return dec
}

func (e *Engine) enrichStage2QueueWithCorrelation(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	queue []stage2LLMRequestPacket,
	activeBoard []BriefingItem,
	corrRules []CorrelationRule,
	lessons []string,
) {
	for i := range queue {
		busMap := e.loadBusEventsForRaw(queue[i].Packet.RawEvents)
		corr := e.resolveBriefingCorrelation(ctx, cfg, tCfg, queue[i].Packet, queue[i].Packet.RawEvents, busMap, activeBoard, corrRules, lessons)
		queue[i].Correlation = corr
		if queue[i].ActiveBrief == nil && corr.TargetBriefing != nil &&
			(corr.Verdict == "exact_track" || corr.Verdict == "deterministic" || corr.Verdict == "jev_attach") {
			queue[i].ActiveBrief = corr.TargetBriefing
		}
	}
}

func (e *Engine) evaluateStage2TriageLLM(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	queue []stage2LLMRequestPacket,
	candTopics []map[string]any,
	activeBoard []BriefingItem,
	lessons []string,
	now time.Time,
) ([]resolvedTriageCard, error) {
	if e.llm == nil || (strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled) {
		// Deterministic safe fallback when LLM is not configured (e.g. unit tests without fake/live LLM).
		out := make([]resolvedTriageCard, 0, len(queue))
		for _, item := range queue {
			out = append(out, buildDeterministicFallbackDecision(item, tCfg))
		}
		return out, nil
	}

	packetViews := make([]map[string]any, 0, len(queue))
	byID := make(map[string]stage2LLMRequestPacket, len(queue))
	for _, item := range queue {
		updatedItem, view := e.buildStage2PacketView(ctx, cfg, tCfg, item, now)
		byID[updatedItem.Packet.ID] = updatedItem
		packetViews = append(packetViews, view)
	}

	reqBody := map[string]any{
		"now":                formatTimerUTC(now.UTC()),
		"quiet_hours_active": inQuietHours(cfg.Events, now),
		"packets":            packetViews,
		"active_briefings":   buildActiveBriefingPromptViews(activeBoard),
		"candidate_topics":   candTopics,
	}
	if len(lessons) > 0 {
		reqBody["grouping_lessons"] = lessons
	}
	userBytes, _ := json.Marshal(reqBody)
	sysPrompt := BuildTriageSystemPrompt(cfg, tCfg)
	model := resolveTriageModel(cfg, tCfg)

	callCtx, cancel := context.WithTimeout(ctx, triageDecisionTimeout)
	defer cancel()
	sCtx := telemetry.WithInferenceMeta(callCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "triage.decision",
	})
	respText, err := e.llm.CompleteText(sCtx, cfg, model, sysPrompt, string(userBytes), 2200)
	if err != nil {
		return nil, err
	}

	rawJSON := extractJSONObject(respText)
	if rawJSON == "" {
		return nil, errors.New("triage LLM returned non-JSON response")
	}
	var parsed struct {
		Decisions       []triageDecisionItem   `json:"decisions"`
		RuleSuggestions []TriageRuleSuggestion `json:"rule_suggestions"`
	}
	if uErr := json.Unmarshal([]byte(rawJSON), &parsed); uErr != nil {
		return nil, fmt.Errorf("triage LLM returned invalid JSON: %w", uErr)
	}

	if tCfg.SuggestRules != nil && *tCfg.SuggestRules && e.store != nil {
		for _, sug := range parsed.RuleSuggestions {
			_, _ = e.store.CreateTriageRuleSuggestion(sug)
		}
	}

	decByID := make(map[string]triageDecisionItem, len(parsed.Decisions))
	for _, d := range parsed.Decisions {
		did := strings.TrimSpace(d.DigestID)
		if did == "" {
			continue
		}
		d.ActorType = ActorTypeLLM
		d.ActorID = model
		decByID[did] = d
	}

	out := make([]resolvedTriageCard, 0, len(queue))
	for _, item := range queue {
		dec, ok := decByID[item.Packet.ID]
		if !ok {
			card := buildDeterministicFallbackDecision(item, tCfg)
			out = append(out, card)
			continue
		}
		enforceStage2Constraints(&dec, item, tCfg)
		out = append(out, resolvedTriageCard{
			Packet:       item.Packet,
			Decision:     dec,
			ActiveBrief:  item.ActiveBrief,
			Correlation:  item.Correlation,
			Channel:      cmp.Or(item.Constraints.ForceChannel, dec.Channel, item.Packet.SuggestedChannel, "general"),
			MatchedTopic: dec.MatchedTopicID,
		})
	}
	return out, nil
}

func (e *Engine) evaluateStage0TriageQueue(
	due []DigestPacket,
	rules []TriageRule,
	tCfg EventTriageConfig,
	now time.Time,
	nowISO string,
) ([]resolvedTriageCard, []stage2LLMRequestPacket) {
	var stage2Queue []stage2LLMRequestPacket
	stage0Decisions := make([]resolvedTriageCard, 0, len(due))
	for i := range due {
		pkt := due[i]
		if len(pkt.RawEvents) == 0 {
			pkt.RawEvents, _ = e.store.ListDigestRawEvents(pkt.ID)
		}
		var activeBrief *BriefingItem
		if pkt.TraceKey != "" || (pkt.Subject != "" && !sharedSubject(pkt.Subject)) {
			activeBrief, _ = e.store.FindMatchingActiveBriefing(pkt.TraceKey, pkt.Category, pkt.Subject)
		}
		busMap := e.loadBusEventsForRaw(pkt.RawEvents)
		evalCtx := e.buildTriageEvalContext(pkt)
		if activeBrief == nil {
			activeBrief = evalCtx.Correlation.TargetBriefing
		}
		termRule, constraints := EvaluateTriageRulesForPacketWithContext(rules, pkt, pkt.RawEvents, busMap, activeBrief, evalCtx, now)
		for _, rid := range constraints.MatchedRuleIDs {
			_ = e.store.RecordTriageRuleHit(rid, nowISO)
		}
		if termRule != nil {
			dec := buildDecisionFromTerminalRule(*termRule, pkt, activeBrief, tCfg)
			if dec.Action == "escalate_topic" && evalCtx.Route.Topic != nil {
				dec.MatchedTopicID = evalCtx.Route.Topic.ID
				dec.Channel = evalCtx.Route.Topic.ChannelID
			}
			stage0Decisions = append(stage0Decisions, resolvedTriageCard{
				Packet:       pkt,
				Decision:     dec,
				ActiveBrief:  activeBrief,
				Correlation:  evalCtx.Correlation,
				Channel:      cmp.Or(dec.Channel, pkt.SuggestedChannel, "general"),
				MatchedTopic: dec.MatchedTopicID,
			})
			continue
		}
		stage2Queue = append(stage2Queue, stage2LLMRequestPacket{
			Packet:      pkt,
			Constraints: constraints,
			ActiveBrief: activeBrief,
			EvalCtx:     evalCtx,
			Correlation: evalCtx.Correlation,
		})
	}
	return stage0Decisions, stage2Queue
}

func (e *Engine) buildStage2PacketView(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	item stage2LLMRequestPacket,
	now time.Time,
) (stage2LLMRequestPacket, map[string]any) {
	pkt := item.Packet
	rawRows, summary, compacted := e.compactDigestPacketOnDemand(ctx, cfg, tCfg, &pkt)
	item.Packet = pkt
	view := map[string]any{
		"digest_id":       pkt.ID,
		"trace_key":       pkt.TraceKey,
		"category":        pkt.Category,
		"subject":         pkt.Subject,
		"severity":        pkt.Severity,
		"trusted":         pkt.Trusted,
		"event_count":     pkt.EventCount,
		"default_channel": pkt.SuggestedChannel,
		"defer_count":     pkt.DeferCount,
		"max_defers":      tCfg.MaxDefers,
	}
	if compacted && summary != nil {
		view["packet_summary"] = summary
	} else {
		view["events"] = rawRows
	}
	if item.ActiveBrief != nil {
		view["active_briefing"] = buildActiveBriefingPromptViews([]BriefingItem{*item.ActiveBrief})[0]
	} else if pkt.TraceKey != "" && e.store != nil {
		if prior, _ := e.store.FindRecentClosedBriefing(pkt.TraceKey, tCfg.PriorContextDays, now); prior != nil {
			view["prior_closed_briefing"] = buildPriorClosedBriefingView(prior)
		}
	}
	if len(item.Constraints.MatchedRuleIDs) > 0 {
		view["constraints"] = item.Constraints
	}
	if item.EvalCtx.Owner != nil {
		view["session_owner_kind"] = item.EvalCtx.Owner.OwnerKind
		view["session_owner_id"] = item.EvalCtx.Owner.OwnerID
	}
	hasActiveTopic := item.EvalCtx.Route.Topic != nil && item.EvalCtx.Route.Topic.Status == TopicStatusOngoing
	if pkt.SessionID != "" || hasActiveTopic {
		view["has_active_topic"] = hasActiveTopic
	}
	if hasActiveTopic {
		view["active_topic_id"] = item.EvalCtx.Route.Topic.ID
	}
	if item.Correlation.TrackKind != "" {
		view["track_kind"] = item.Correlation.TrackKind
	}
	if len(item.Correlation.EntityKeys) > 0 {
		view["entity_keys"] = keyStringSet(item.Correlation.EntityKeys)
	}
	if item.Correlation.RelatedSessionID != "" {
		view["related_session_id"] = item.Correlation.RelatedSessionID
	}
	if item.Correlation.TargetBriefing != nil && (item.Correlation.Verdict == "exact_track" || item.Correlation.Verdict == "deterministic" || item.Correlation.Verdict == "jev_attach") {
		view["correlated_briefing_id"] = item.Correlation.TargetBriefing.ID
		view["correlation_source"] = item.Correlation.LinkSource
		view["correlation_confidence"] = item.Correlation.Confidence
	}
	if len(item.Correlation.CandidateBriefings) > 0 {
		view["correlation_candidates"] = item.Correlation.CandidateBriefings
	}
	if len(item.Correlation.MergeCandidates) > 0 {
		view["merge_candidates"] = item.Correlation.MergeCandidates
	}
	return item, view
}

func resolveStage2NonNoiseAction(dec *triageDecisionItem, item stage2LLMRequestPacket) {
	if item.ActiveBrief != nil {
		dec.Action = "update_briefing"
		dec.TargetBriefingID = item.ActiveBrief.ID
		return
	}
	dec.Action = "create_briefing"
}

func enforceStage2Constraints(dec *triageDecisionItem, item stage2LLMRequestPacket, tCfg EventTriageConfig) {
	pkt := item.Packet
	c := item.Constraints
	dec.Action = strings.ToLower(strings.TrimSpace(dec.Action))
	if dec.Action == "" {
		dec.Action = "create_briefing"
	}
	if c.CannotMarkNoise && dec.Action == "noise" {
		resolveStage2NonNoiseAction(dec, item)
	}
	if dec.Action == "defer" && pkt.DeferCount >= tCfg.MaxDefers {
		switch {
		case strings.EqualFold(dec.OnTimeout, "noise") && !c.CannotMarkNoise:
			dec.Action = "noise"
		default:
			resolveStage2NonNoiseAction(dec, item)
		}
	}
	if c.MinUrgency == "action" {
		dec.Urgency = "action"
	}
	if dec.Urgency == "" {
		if pkt.Severity == "error" || pkt.Severity == "critical" || dec.Action == "escalate_topic" {
			dec.Urgency = "action"
		} else {
			dec.Urgency = "fyi"
		}
	}
	if c.ForceChannel != "" {
		dec.Channel = c.ForceChannel
	}
	enforceUntrustedSemanticAndAbsorb(dec, item, tCfg)
	normalizeStage2NotifyMode(dec, pkt)
}

func enforceUntrustedSemanticAndAbsorb(dec *triageDecisionItem, item stage2LLMRequestPacket, tCfg EventTriageConfig) {
	pkt := item.Packet
	gCfg := normalizeBriefingGroupingConfig(tCfg.Grouping)
	if !pkt.Trusted && dec.TargetBriefingID != "" && item.Correlation.LinkSource == LinkSourceJev &&
		item.ActiveBrief != nil && item.ActiveBrief.ID == dec.TargetBriefingID && item.ActiveBrief.Trusted &&
		gCfg.UntrustedSemanticMode == UntrustedSemanticSuggestOnly {
		dec.LinkDecision = "suggest"
		dec.SuggestBriefingID = dec.TargetBriefingID
		dec.SuggestReason = cmp.Or(dec.SuggestReason, dec.Reason, "Suggested semantic link (untrusted source)")
		dec.TargetBriefingID = ""
		if dec.Action == "update_briefing" {
			dec.Action = "create_briefing"
		}
	}
	if dec.Action == "update_briefing" || dec.Action == "create_briefing" || dec.Action == "escalate_topic" {
		for _, mc := range item.Correlation.MergeCandidates {
			if mc.Source == LinkSourceDeterministic && mc.BriefingID != "" && mc.BriefingID != dec.TargetBriefingID {
				dec.AbsorbBriefingIDs = appendUniqueString(dec.AbsorbBriefingIDs, mc.BriefingID)
			}
		}
	}
}

func normalizeStage2NotifyMode(dec *triageDecisionItem, pkt DigestPacket) {
	if dec.NotifyMode == "" {
		switch dec.Action {
		case "escalate_topic":
			dec.NotifyMode = "notify"
			if pkt.Severity == "critical" {
				dec.NotifyMode = "urgent"
			}
		case "create_briefing", "update_briefing", "research_briefing":
			if dec.Urgency == "action" {
				dec.NotifyMode = "notify"
			} else {
				dec.NotifyMode = "silent"
			}
		default:
			dec.NotifyMode = "silent"
		}
	}
	if !pkt.Trusted && dec.Action == "escalate_topic" && dec.Channel == "" {
		dec.Channel = "general"
	}
}

func buildDeterministicFallbackDecision(item stage2LLMRequestPacket, _ EventTriageConfig) resolvedTriageCard {
	pkt := item.Packet
	sev := strings.ToLower(strings.TrimSpace(pkt.Severity))
	act := "create_briefing"
	urgency := "fyi"
	notify := "silent"
	if item.ActiveBrief != nil {
		act = "update_briefing"
	}
	lastRaw, _, _ := extractEscalationRawMeta(pkt)
	switch {
	case isAgentAlertEventType(lastRaw.EventType):
		if item.EvalCtx.Route.Topic != nil && item.EvalCtx.Route.Topic.Status == TopicStatusOngoing {
			act = "escalate_topic"
			urgency = "action"
			notify = "urgent"
		} else {
			urgency = "action"
			notify = "notify"
		}
	case sev == "critical" || sev == "error":
		act = "escalate_topic"
		urgency = "action"
		notify = "urgent"
		if sev == "error" {
			notify = "notify"
		}
	case sev == "warn" || item.Constraints.MinUrgency == "action":
		urgency = "action"
		notify = "notify"
	}
	dec := triageDecisionItem{
		DigestID:        pkt.ID,
		Action:          act,
		NotifyMode:      notify,
		Channel:         cmp.Or(item.Constraints.ForceChannel, pkt.SuggestedChannel, "general"),
		Headline:        cmp.Or(pkt.Title, "Event Update"),
		Summary:         pkt.Summary,
		Urgency:         urgency,
		PriorityScore:   fallbackPriorityScoreForPacket(pkt, urgency),
		SuggestedAction: "",
		Reason:          "deterministic_fallback",
		ActorType:       ActorTypeSystem,
		ActorID:         "triage_fallback",
	}
	if act == "escalate_topic" && item.EvalCtx.Route.Topic != nil {
		dec.MatchedTopicID = item.EvalCtx.Route.Topic.ID
		dec.Channel = item.EvalCtx.Route.Topic.ChannelID
	}
	if item.ActiveBrief != nil {
		dec.TargetBriefingID = item.ActiveBrief.ID
	}
	for _, mc := range item.Correlation.MergeCandidates {
		if mc.Source == LinkSourceDeterministic && mc.BriefingID != "" && mc.BriefingID != dec.TargetBriefingID {
			dec.AbsorbBriefingIDs = appendUniqueString(dec.AbsorbBriefingIDs, mc.BriefingID)
		}
	}
	if dec.TargetBriefingID == "" && item.Correlation.Verdict == "jev_medium" && len(item.Correlation.CandidateBriefings) > 0 {
		dec.LinkDecision = "suggest"
		dec.SuggestBriefingID = item.Correlation.CandidateBriefings[0].BriefingID
		dec.SuggestReason = item.Correlation.CandidateBriefings[0].Reason
	}
	return resolvedTriageCard{
		Packet:       pkt,
		Decision:     dec,
		ActiveBrief:  item.ActiveBrief,
		Correlation:  item.Correlation,
		Channel:      dec.Channel,
		MatchedTopic: dec.MatchedTopicID,
	}
}

func isAgentAlertEventType(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "agent.handoff", "agent.watch", "agent.waiting_dwell":
		return true
	default:
		return false
	}
}

func (e *Engine) handleStage2TriageFailure(ctx context.Context, queue []stage2LLMRequestPacket, mode string, err error, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	statusCode := statusCodeFromError(err)
	retryable := statusCode == 0 || statusCode == 429 || statusCode >= 500
	e.triageMu.Lock()
	if e.triageRetryCounts == nil {
		e.triageRetryCounts = make(map[string]int)
	}
	e.triageRetryBackoffUntil = now.Add(triageRetryBackoff)
	e.triageRetryMode = mode
	e.triageMu.Unlock()

	nowISO := formatTimerUTC(now.UTC())
	for _, item := range queue {
		pkt := item.Packet
		e.triageMu.Lock()
		attempts := e.triageRetryCounts[pkt.ID] + 1
		e.triageRetryCounts[pkt.ID] = attempts
		e.triageMu.Unlock()
		if retryable && attempts <= triageMaxTransientRetries {
			deferAt := formatTimerUTC(now.UTC().Add(triageRetryBackoff))
			_ = e.store.MarkDigestDeferred(pkt.ID, deferAt, "triage_llm_retry", "surface", ActorTypeSystem, err.Error(), nowISO)
			continue
		}
		// Permanent or exhausted retries: surface safely as fallback Briefing item so nothing is lost.
		fallback := buildDeterministicFallbackDecision(item, normalizeEventTriageConfig(e.Config().Events.Triage))
		e.executeTriageDecisions(ctx, e.Config(), normalizeEventTriageConfig(e.Config().Events.Triage), []resolvedTriageCard{fallback}, nil, mode, true, now, &TriageStatus{})
	}
}

func statusCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	var coded *AssistantError
	if errors.As(err, &coded) && coded.Status > 0 {
		return coded.Status
	}
	msg := err.Error()
	for _, code := range []int{400, 401, 403, 404, 429, 500, 502, 503} {
		if strings.Contains(msg, strconv.Itoa(code)) {
			return code
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 504
	}
	return 0
}
