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

// TriageStatus summarizes the latest Triage sweep and current unread backlog.
type TriageStatus struct {
	Enabled             bool    `json:"enabled"`
	Mode                string  `json:"mode,omitempty"`
	IntervalMinutes     int     `json:"interval_minutes"`
	LastRunAt           string  `json:"last_run_at,omitempty"`
	LastMode            string  `json:"last_mode,omitempty"`
	ReviewedCount       int     `json:"reviewed_count"`
	DirectNotifiedCount int     `json:"direct_notified_count"`
	InvestigatedCount   int     `json:"investigated_count"`
	HandledCount        int     `json:"handled_count"`
	HeldCount           int     `json:"held_count"`
	NoiseCount          int     `json:"noise_count"`
	DeferredCount       int     `json:"deferred_count"`
	PendingUnreadCount  int     `json:"pending_unread_count"`
	SettlingCount       int     `json:"settling_count,omitempty"`
	NextDueAt           string  `json:"next_due_at,omitempty"`
	UnreadSalience      float64 `json:"unread_salience"`
	LastError           string  `json:"last_error,omitempty"`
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
}

func triageEnabled(cfg EventsConfig) bool {
	if cfg.Triage.Enabled == nil {
		return true
	}
	return *cfg.Triage.Enabled
}

func (e *Engine) recordUnreadSalience(evs []events.Event) {
	if e == nil || len(evs) == 0 {
		return
	}
	pCfg := normalizeEventProactiveConfig(e.Config().Events.Proactive)
	var total float64
	for _, ev := range evs {
		w := eventSalienceWeight(pCfg, ev)
		if bias, _ := e.streamSalienceBias(ev); bias != 0 {
			w += bias
		}
		if w > 0 {
			total += w
		}
	}
	if total <= 0 {
		return
	}
	e.routerMu.Lock()
	e.triageUnreadSalience += total
	e.routerMu.Unlock()
}

// GetTriageStatus returns the current Triage configuration summary and last sweep telemetry.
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
		st.PendingUnreadCount = e.store.CountUnreadDigestItems()
		_, st.NextDueAt, st.SettlingCount, _ = e.store.NextTriageTriggerState(formatTimerUTC(time.Now().UTC()), false)
	}
	e.routerMu.Lock()
	st.UnreadSalience = e.triageUnreadSalience
	e.routerMu.Unlock()
	st.Enabled = (cfg.Events.Enabled == nil || *cfg.Events.Enabled) && triageEnabled(cfg.Events)
	st.Mode = tCfg.Mode
	st.IntervalMinutes = tCfg.IntervalMinutes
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
	if tCfg.Mode == TriageModeInterval {
		e.routerMu.Lock()
		lastSweep := e.triageLastSweepAt
		salience := e.triageUnreadSalience
		e.routerMu.Unlock()

		intervalDue := lastSweep.IsZero() || now.Sub(lastSweep) >= time.Duration(tCfg.IntervalMinutes)*time.Minute
		earlyDue := salience >= tCfg.MinSalienceEarlyTrigger
		if !intervalDue && !earlyDue {
			return
		}
		e.RunTriageSweep(ctx, now, TriageSweepOptions{Mode: "sweep", Force: false})
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	urgentOnly := (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now)
	dueNow, _, _, err := e.store.NextTriageTriggerState(formatTimerUTC(now.UTC()), urgentOnly)
	if err != nil || !dueNow {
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
		Enabled:         (cfg.Events.Enabled == nil || *cfg.Events.Enabled) && triageEnabled(cfg.Events),
		Mode:            tCfg.Mode,
		IntervalMinutes: tCfg.IntervalMinutes,
		LastRunAt:       formatTimerUTC(now.UTC()),
		LastMode:        mode,
	}
	if !opts.Force && !st.Enabled {
		st.PendingUnreadCount = e.store.CountUnreadDigestItems()
		_, st.NextDueAt, st.SettlingCount, _ = e.store.NextTriageTriggerState(formatTimerUTC(now.UTC()), false)
		return st
	}

	e.routerMu.Lock()
	e.triageLastSweepAt = now
	e.triageUnreadSalience = 0
	e.routerMu.Unlock()

	nowISO := formatTimerUTC(now.UTC())
	respectSettle := !opts.Force && tCfg.Mode != TriageModeInterval
	due, err := e.store.ListDigestItemsDueForTriageWithSettle(nowISO, mode == "briefing", respectSettle, triageMaxCardsPerSweep)
	if err != nil {
		st.LastError = err.Error()
		st.PendingUnreadCount = e.store.CountUnreadDigestItems()
		_, st.NextDueAt, st.SettlingCount, _ = e.store.NextTriageTriggerState(nowISO, false)
		e.saveTriageStatus(st)
		return st
	}
	if !opts.Force && (tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours) && inQuietHours(cfg.Events, now) {
		due = filterUrgentDigestItems(due)
	}
	if len(due) == 0 {
		st.PendingUnreadCount = e.store.CountUnreadDigestItems()
		_, st.NextDueAt, st.SettlingCount, _ = e.store.NextTriageTriggerState(nowISO, false)
		e.saveTriageStatus(st)
		return st
	}

	candMap, openTopics, _ := e.loadCandidateOpenTopics(25, "")
	decisions, llmErr := e.decideTriageBatch(ctx, cfg, tCfg, due, openTopics, mode)
	if llmErr != nil {
		st.LastError = llmErr.Error()
	}

	e.executeTriageDecisions(ctx, cfg, tCfg, due, decisions, candMap, mode, opts.Force, now, &st)
	st.PendingUnreadCount = e.store.CountUnreadDigestItems()
	_, st.NextDueAt, st.SettlingCount, _ = e.store.NextTriageTriggerState(nowISO, false)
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
- "hold": non-urgent update or waiting for more context/reply; keep in unread digest until the scheduled briefing or hold_minutes expires. When mode="sweep", prefer "hold" over "direct_notify" unless genuinely time-sensitive or actionable now.
- "handled": already answered/resolved (e.g. "[You replied]" present, self-resolved back-and-forth, or open topic already closed/handled).
- "noise": low-signal clutter, casual banter, or routine acknowledgements to archive silently.

Prefer matching an existing open topic (matched_topic_id) when relevant. For multiple related "investigate" cards, assign the same short "group_key" so they share one topic.
Return JSON ONLY as {"decisions":[{"id":"...","action":"direct_notify|investigate|hold|handled|noise","channel":"general|work","matched_topic_id":"","group_key":"","title":"<=90 chars","summary":"1-2 crisp sentences","triage_note":"<=120 chars reason","hold_minutes":0}]}.`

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
		}
	}
	return out
}
