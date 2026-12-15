package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	metaKeyTriageLastStatus = "events_triage_last_status"
	triageMaxCardsPerSweep  = 40
	triageDecisionTimeout   = 25 * time.Second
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
	HeldCount           int    `json:"held_count"`
	NoiseCount          int    `json:"noise_count"`
	DeferredCount       int    `json:"deferred_count"`
	StaleConflictsCount int    `json:"stale_conflicts_count"`
	OpenCount           int    `json:"open_count"`
	SettlingCount       int    `json:"settling_count"`
	PendingEventsCount  int    `json:"pending_events_count"`
	ReadyCount          int    `json:"ready_count"`
	NextDueAt           string `json:"next_due_at,omitempty"`
	DeadEventsCount     int    `json:"dead_events_count"`
	MaxEvents           int    `json:"max_events"`
	MaxHolds            int    `json:"max_holds"`
	MaxHoldHours        int    `json:"max_hold_hours"`
	QuietHoursActive    bool   `json:"quiet_hours_active,omitempty"`
	LastError           string `json:"last_error,omitempty"`
}

type triageDecisionItem struct {
	ID             string `json:"id"`
	Action         string `json:"action"` // direct_notify | investigate | hold | handled | noise
	Channel        string `json:"channel,omitempty"`
	MatchedTopicID string `json:"matched_topic_id,omitempty"`
	GroupKey       string `json:"group_key,omitempty"`
	Title          string `json:"title,omitempty"`
	Summary        string `json:"summary,omitempty"`
	TriageNote     string `json:"triage_note,omitempty"`
	HoldMinutes    int    `json:"hold_minutes,omitempty"`
	ActorType      string `json:"-"`
	ActorID        string `json:"-"`
}

func triageEnabled(cfg EventsConfig) bool {
	if cfg.Triage.Enabled == nil {
		return true
	}
	return *cfg.Triage.Enabled
}

func isHoldExhausted(it DigestItem, tCfg EventTriageConfig, now time.Time) bool {
	maxHolds := max(tCfg.MaxHolds, 1)
	if it.HoldCount >= maxHolds {
		return true
	}
	maxHoldHrs := max(tCfg.MaxHoldHours, 1)
	first := parseStoreTimestampUTC(cmp.Or(it.FirstUnreviewedAt, it.CreatedAt), now)
	return now.UTC().Sub(first) >= time.Duration(maxHoldHrs)*time.Hour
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
	st.MaxEvents = tCfg.MaxEvents
	nowISO := formatTimerUTC(now.UTC())
	if e.store != nil {
		st.OpenCount = e.store.CountOpenDigestItems()
		trig, _ := e.store.GetTriageTriggerState(nowISO, quietNow, tCfg.MaxEvents)
		st.NextDueAt = trig.NextDueAt
		st.SettlingCount = trig.SettlingCount
		st.PendingEventsCount = trig.PendingEvents
		due, _ := e.store.ListDigestItemsDueForTriageWithSettle(nowISO, false, !trig.MaxEventsReached, triageMaxCardsPerSweep)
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
	st.MaxEvents = tCfg.MaxEvents
	st.MaxHolds = tCfg.MaxHolds
	st.MaxHoldHours = tCfg.MaxHoldHours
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
	urgentOnly := (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	trig, err := e.store.GetTriageTriggerState(formatTimerUTC(now.UTC()), urgentOnly, tCfg.MaxEvents)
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
		Enabled:      (cfg.Events.Enabled == nil || *cfg.Events.Enabled) && triageEnabled(cfg.Events),
		MaxEvents:    tCfg.MaxEvents,
		MaxHolds:     tCfg.MaxHolds,
		MaxHoldHours: tCfg.MaxHoldHours,
		LastRunAt:    formatTimerUTC(now.UTC()),
		LastMode:     mode,
	}
	nowISO := formatTimerUTC(now.UTC())
	if !opts.Force && !st.Enabled {
		e.populateTriageQueueStatus(now, &st)
		return st
	}

	e.routerMu.Lock()
	e.triageLastSweepAt = now
	e.routerMu.Unlock()

	quietNow := !opts.Force && (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	trig, _ := e.store.GetTriageTriggerState(nowISO, quietNow, tCfg.MaxEvents)
	respectSettle := !opts.Force && !trig.MaxEventsReached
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
	if len(due) == 0 {
		e.populateTriageQueueStatus(now, &st)
		e.saveTriageStatus(st)
		return st
	}

	candMap, openTopics := e.loadCandidateOpenTopics(25, "")
	decisions, llmErr := e.decideTriageBatch(ctx, cfg, tCfg, due, openTopics, mode, now)
	if llmErr != nil {
		st.LastError = llmErr.Error()
	}

	e.executeTriageDecisions(ctx, cfg, tCfg, due, decisions, candMap, mode, opts.Force, now, &st)
	e.populateTriageQueueStatus(now, &st)
	e.saveTriageStatus(st)
	e.publishEvent(StreamEvent{Type: "triage_updated", Data: st})
	return st
}

func (e *Engine) decideTriageBatch(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	due []DigestItem,
	openTopics []map[string]any,
	mode string,
	now time.Time,
) (map[string]triageDecisionItem, error) {
	if e.llm == nil {
		return fallbackTriageDecisions(due), nil
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		return fallbackTriageDecisions(due), nil
	}
	model := cmp.Or(strings.TrimSpace(tCfg.Model), strings.TrimSpace(rtCfg.Models.Fast), strings.TrimSpace(rtCfg.Models.DefaultChat))
	if model == "" {
		return fallbackTriageDecisions(due), nil
	}

	cardViews := make([]map[string]any, 0, len(due))
	for _, it := range due {
		canHold := !isHoldExhausted(it, tCfg, now)
		entry := map[string]any{
			"id":                it.ID,
			"category":          it.Category,
			"suggested_channel": it.SuggestedChannel,
			"subject":           it.Subject,
			"title":             it.Title,
			"summary":           truncateText(it.Summary, 240),
			"bullets":           it.Bullets,
			"event_count":       it.EventCount,
			"severity":          it.Severity,
			"trusted":           it.IsTrusted(),
			"hold_count":        it.HoldCount,
			"can_hold":          canHold,
		}
		if rawEvs, rErr := e.store.ListDigestRawEvents(it.ID); rErr == nil && len(rawEvs) > 0 {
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

	payload := map[string]any{
		"mode":        mode,
		"cards":       cardViews,
		"open_topics": openTopics,
	}
	if notes := strings.TrimSpace(cfg.Events.Proactive.TriageNotes); notes != "" {
		payload["triage_notes"] = notes
	}
	if prefs := e.loadLearnedStreamPrefs(); prefs != "" {
		payload["learned_prefs"] = prefs
	}
	payloadJSON, _ := json.Marshal(payload)

	sysPrompt := `You are Fleet's Chief of Staff Triage engine. Review all digest cards together against mode, open_topics, triage_notes, and learned_prefs.
Always follow triage_notes and learned_prefs first as overriding rules.
For EACH card ID, choose one action:
- "direct_notify": self-explanatory update that requires user action, reply, or immediate awareness without tool investigation (e.g. direct actionable request, important PR merged/blocked). Do NOT use for casual personal-chat banter, small talk, routine status chatter, or already-answered messages.
- "investigate": needs read-only tool inspection (CI failure, bug report, ambiguous Slack/agent blocker) before reporting.
- "hold": non-urgent update or waiting for more context/reply; keep open until hold_minutes (default 15 if 0) or the scheduled briefing expires. Only use "hold" when can_hold is true!
- "handled": already answered/resolved (e.g. "[You replied]" present, self-resolved back-and-forth, or open topic already closed/handled).
- "noise": low-signal clutter, casual banter, or routine acknowledgements to archive silently.

Prefer matching an existing open topic (matched_topic_id) when relevant. For multiple related "investigate" cards, assign the same short "group_key" so they share one topic.
Return JSON ONLY as {"decisions":[{"id":"...","action":"direct_notify|investigate|hold|handled|noise","channel":"general|work","matched_topic_id":"","group_key":"","title":"<=90 chars","summary":"1-2 crisp sentences","triage_note":"<=120 chars reason","hold_minutes":15}]}.`

	tCtx, cancel := context.WithTimeout(ctx, triageDecisionTimeout)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.triage_sweep",
	})
	out, cErr := e.llm.CompleteText(tCtx, rtCfg, model, sysPrompt, string(payloadJSON), 1600)
	if cErr != nil {
		return fallbackTriageDecisions(due), cErr
	}
	parsed, pErr := parseTriageDecisionsJSON(out)
	if pErr != nil || len(parsed) == 0 {
		return fallbackTriageDecisions(due), pErr
	}
	for k, d := range parsed {
		d.ActorType = ActorTypeJev
		d.ActorID = model
		parsed[k] = d
	}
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
	case "direct_notify", "investigate", "hold", "handled", "noise":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "hold"
	}
}

func fallbackTriageDecisions(due []DigestItem) map[string]triageDecisionItem {
	out := make(map[string]triageDecisionItem, len(due))
	for _, it := range due {
		sev := strings.ToLower(strings.TrimSpace(it.Severity))
		action := "hold"
		note := "Held pending review"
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
