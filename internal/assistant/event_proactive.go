package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	metaKeyProactiveCursor = "events_proactive_cursor"
	metaKeyDigestCursor    = "events_digest_cursor"
	metaKeyDigestLastSlot  = "events_digest_last_slot"
	metaKeyProactiveMutes  = "events_proactive_mutes"
	metaKeyHandledEventIDs = "events_handled_ids"
	maxHandledEventIDs     = 500
)

// EventMuteRule suppresses or snoozes proactive batching for matching event types, subjects, or actors.
type EventMuteRule struct {
	ID        string `json:"id"`
	Pattern   string `json:"pattern,omitempty"` // event type prefix, e.g. "github.push"
	Subject   string `json:"subject,omitempty"` // exact subject or prefix*, e.g. "slack:work:C123*"
	Actor     string `json:"actor,omitempty"`   // exact actor match (case-insensitive)
	Until     string `json:"until,omitempty"`   // RFC3339 expiry; empty means permanent mute
	Reason    string `json:"reason,omitempty"`
	CreatedAt string `json:"created_at"`
}

var defaultSalienceWeights = map[string]float64{
	"github.ci.failed":                5.5,
	"github.pr.review_requested":      5.0,
	"github.pr.changes_requested":     5.0,
	"slack.mention":                   5.0,
	"slack.dm":                        5.0,
	"slack.self":                      0.0,
	"slack.reply":                     0.0,
	"slack.reaction":                  0.0,
	"slack.message_deleted":           0.0,
	"github.pr.comment":               1.5,
	"github.issue.comment":            1.5,
	"github.pr.review_submitted":      1.5,
	"github.pr.opened":                1.0,
	"slack.message":                   1.0,
	"slack.webhook":                   1.0,
	"external.event":                  1.0,
	"github.push":                     0.0,
	"github.ci.succeeded":             0.0,
	"github.pr.merged":                0.0,
	"github.ping":                     0.0,
	"github.workflow_job":             0.0,
	"github.workflow_run.requested":   0.0,
	"github.workflow_run.in_progress": 0.0,
	"github.workflow_run.queued":      0.0,
	"github.workflow_run.completed":   0.0,
	"github.check_run.created":        0.0,
	"github.check_run.queued":         0.0,
	"github.check_run.in_progress":    0.0,
	"github.check_run.completed":      0.0,
	"github.check_suite.requested":    0.0,
	"github.check_suite.rerequested":  0.0,
	"github.check_suite.completed":    0.0,
	"agent.transition":                0.0,
}

func isNoisyGitHubEvent(ev events.Event) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	switch {
	case evType == "github.ping",
		evType == "github.workflow_job",
		strings.HasPrefix(evType, "github.workflow_job."),
		strings.HasPrefix(evType, "github.workflow_run."),
		strings.HasPrefix(evType, "github.check_run."),
		strings.HasPrefix(evType, "github.check_suite."):
		return true
	case evType == "github.security_advisory":
		return strings.TrimSpace(strVal(ev.Payload["repo"])) == ""
	default:
		return false
	}
}

func proactiveEnabled(cfg EventsConfig) bool {
	if cfg.Proactive.Enabled == nil {
		return true
	}
	return *cfg.Proactive.Enabled
}

func eventSalienceWeight(cfg EventProactiveConfig, ev events.Event) float64 {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if w, ok := cfg.SalienceWeights[evType]; ok {
		return w
	}
	for k, w := range cfg.SalienceWeights {
		if strings.HasSuffix(k, "*") && strings.HasPrefix(evType, strings.TrimSuffix(k, "*")) {
			return w
		}
	}
	if isNoisyGitHubEvent(ev) {
		return 0.0
	}
	if strings.HasPrefix(evType, "slack.") {
		if boolVal(ev.Payload["is_broadcast"]) && !boolVal(ev.Payload["direct_mention"]) {
			return 1.0
		}
		if strings.TrimSpace(strVal(ev.Payload["bot_id"])) != "" {
			return 1.5
		}
	}
	if w, ok := defaultSalienceWeights[evType]; ok {
		return w
	}
	if strings.HasPrefix(evType, "github.notification.") {
		if ev.Severity == "warn" || ev.Severity == "error" {
			return 2.5
		}
		return 1.5
	}
	switch ev.Severity {
	case "error":
		return 3.0
	case "warn":
		return 2.0
	default:
		return 1.0
	}
}

func (e *Engine) loadEventMutes(now time.Time) []EventMuteRule {
	if e == nil || e.store == nil {
		return nil
	}
	raw, ok, err := e.store.GetMeta(metaKeyProactiveMutes)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var rules []EventMuteRule
	if json.Unmarshal([]byte(raw), &rules) != nil {
		return nil
	}
	active := make([]EventMuteRule, 0, len(rules))
	changed := false
	for _, r := range rules {
		if r.Until != "" {
			if exp, pErr := time.Parse(time.RFC3339, r.Until); pErr == nil && !exp.After(now) {
				changed = true
				continue
			}
		}
		active = append(active, r)
	}
	if changed {
		_ = e.saveEventMutes(active)
	}
	return active
}

func (e *Engine) saveEventMutes(rules []EventMuteRule) error {
	if e == nil || e.store == nil {
		return nil
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return e.store.SetMeta(metaKeyProactiveMutes, string(b))
}

func muteSubjectMatches(subj, ruleSubj string) bool {
	if prefix, hasWildcard := strings.CutSuffix(ruleSubj, "*"); hasWildcard {
		return strings.HasPrefix(subj, prefix)
	}
	return subj == ruleSubj
}

func eventMatchesMutes(ev events.Event, rules []EventMuteRule) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	actor := strings.ToLower(strings.TrimSpace(ev.Actor))
	for _, r := range rules {
		p := strings.ToLower(strings.TrimSpace(r.Pattern))
		s := strings.ToLower(strings.TrimSpace(r.Subject))
		a := strings.ToLower(strings.TrimSpace(r.Actor))
		if p == "" && s == "" && a == "" {
			continue
		}
		if p != "" && !strings.HasPrefix(evType, p) {
			continue
		}
		if s != "" && !muteSubjectMatches(subj, s) {
			continue
		}
		if a != "" && actor != a {
			continue
		}
		return true
	}
	return false
}

func (e *Engine) enqueueProactiveBatch(ev events.Event, now time.Time) {
	if e == nil {
		return
	}
	cfg := e.Config().Events
	if eventMatchesMutes(ev, e.loadEventMutes(now)) {
		e.advanceProactiveCursor(ev.ID)
		return
	}
	weight := eventSalienceWeight(cfg.Proactive, ev)
	if weight <= 0 {
		e.advanceProactiveCursor(ev.ID)
		return
	}
	e.routerMu.Lock()
	if len(e.pendingBatch) == 0 {
		e.batchFirstAt = now
	}
	e.pendingBatch = append(e.pendingBatch, ev)
	e.batchLastAt = now
	e.batchSalience += weight
	e.routerMu.Unlock()
}

func (e *Engine) shouldDebounceImmediate(cfg EventsConfig, action string, ev events.Event, now time.Time) bool {
	if ev.Subject == "" || ev.Type == "agent.watch" || ev.Type == "agent.handoff" || ev.Severity == "critical" {
		return false
	}
	if action != routeWakeOps && action != routeTriage {
		return false
	}
	win := time.Duration(max(cfg.Proactive.ImmediateDebounceSec, 0)) * time.Second
	if win <= 0 {
		return false
	}
	key := action + ":" + ev.Type + ":" + ev.Subject
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	last := e.lastImmediateBySub[key]
	if !last.IsZero() && now.Sub(last) < win {
		return true
	}
	e.lastImmediateBySub[key] = now
	return false
}

// FlushProactiveBatchIfReady evaluates accumulated Lane-2 events once salience + debounce or max-wait thresholds trigger.
func (e *Engine) FlushProactiveBatchIfReady(ctx context.Context, now time.Time, force bool) bool {
	if e == nil || e.store == nil {
		return false
	}
	cfg := e.Config()
	if cfg.Events.Enabled != nil && !*cfg.Events.Enabled {
		return false
	}
	pCfg := normalizeEventProactiveConfig(cfg.Events.Proactive)
	if !force && inQuietHours(cfg.Events, now) {
		return false
	}

	e.routerMu.Lock()
	if len(e.pendingBatch) == 0 {
		e.routerMu.Unlock()
		return false
	}
	debounce := time.Duration(max(pCfg.BatchDebounceSeconds, 1)) * time.Second
	maxWait := time.Duration(max(pCfg.BatchMaxWaitMinutes, 1)) * time.Minute
	aboveThreshold := e.batchSalience >= pCfg.SalienceThreshold
	debounced := aboveThreshold && now.Sub(e.batchLastAt) >= debounce
	maxWaited := now.Sub(e.batchFirstAt) >= maxWait
	if !force && !debounced && !maxWaited {
		e.routerMu.Unlock()
		return false
	}
	batch := slices.Clone(e.pendingBatch)
	salience := e.batchSalience
	e.pendingBatch = nil
	e.batchFirstAt = time.Time{}
	e.batchLastAt = time.Time{}
	e.batchSalience = 0
	e.routerMu.Unlock()

	maxID := maxEventID(batch)
	// Low-salience batches expire silently into the scheduled #briefing digest instead of waking an LLM.
	if !force && !aboveThreshold {
		e.advanceProactiveCursor(maxID)
		return false
	}
	if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
		e.appendSystemChannelNotice("events", "event:batch",
			fmt.Sprintf("Deferred %d batched event(s) (salience %.1f) to `#briefing` digest — hourly proactive wake budget (%d/h) reached.",
				len(batch), salience, pCfg.MaxWakesPerHour))
		e.advanceProactiveCursor(maxID)
		return true
	}

	decision, targetChannel := e.triageEventBatchWithSystem1(ctx, batch, salience)
	e.executeBatchDecision(cfg.Events, batch, salience, decision, targetChannel, now)
	e.advanceProactiveCursor(maxID)
	return true
}

func (e *Engine) allowHourlySlot(slots *[]time.Time, maxPerHour int, now time.Time) bool {
	if maxPerHour <= 0 {
		return true
	}
	cutoff := now.Add(-time.Hour)
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	kept := make([]time.Time, 0, len(*slots)+1)
	for _, ts := range *slots {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxPerHour {
		*slots = kept
		return false
	}
	kept = append(kept, now)
	*slots = kept
	return true
}

func (e *Engine) allowProactiveWake(maxPerHour int, now time.Time) bool {
	return e.allowHourlySlot(&e.proactiveWakes, maxPerHour, now)
}

func (e *Engine) allowGeneralPing(maxPerHour int, now time.Time) bool {
	return e.allowHourlySlot(&e.proactiveGeneralPings, maxPerHour, now)
}

func (e *Engine) advanceProactiveCursor(id int64) {
	if e == nil || e.store == nil || id <= 0 {
		return
	}
	_ = e.store.SetMeta(metaKeyProactiveCursor, fmt.Sprint(id))
}

func (e *Engine) triageEventBatchWithSystem1(ctx context.Context, batch []events.Event, salience float64) (string, string) {
	defaultTarget := batchTargetChannel(batch)
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		if batchHasSeverity(batch, "error") {
			return "quiet_prep", defaultTarget
		}
		return "sleep", defaultTarget
	}

	summaries := make([]map[string]any, 0, min(len(batch), 25))
	for _, ev := range batch[:min(len(batch), 25)] {
		item := map[string]any{
			"type":     ev.Type,
			"severity": ev.Severity,
			"source":   ev.Source,
			"subject":  ev.Subject,
			"title":    ev.Title,
			"summary":  truncateText(ev.Summary, 160),
		}
		if ev.Actor != "" {
			item["actor"] = ev.Actor
		}
		if boolVal(ev.Payload["self"]) {
			item["self"] = true
		}
		if r := strVal(ev.Payload["reaction"]); r != "" {
			item["reaction"] = r
		}
		if ct := strVal(ev.Payload["channel_type"]); ct != "" {
			item["channel_type"] = ct
		}
		summaries = append(summaries, item)
	}
	state := map[string]any{
		"event_count":       len(batch),
		"total_salience":    salience,
		"events":            summaries,
		"active_topic_refs": e.activeTopicHints(),
	}
	questions := []DecisionQuestion{{
		ID:   "action",
		Type: "choice",
		Instructions: "Triage this batch of inbound events for the user's proactive assistant. Pick one: " +
			"sleep (ignore until scheduled briefing), quiet_prep (run read-only investigation silently in #fleet-ops with no alert), " +
			"fyi (post a 1-line FYI summary in #fleet-ops with no needs_user badge and no Discord ping), " +
			"suggest (do safe read-only prep then propose 1-tap next actions), or escalate (urgent human attention needed in #general).",
		Criteria: map[string]string{
			"sleep":      "Low-signal routine noise (pushes, passing CI, informational chatter) or Slack DMs/mentions already answered or resolved by a slack.self reply or resolution reaction in the same batch",
			"quiet_prep": "Worth silently inspecting logs/diffs/PR context into #fleet-ops so findings are ready if the user asks",
			"fyi":        "Informational Slack or external update worth a 1-line summary in #fleet-ops with no needs_user badge and no Discord ping",
			"suggest":    "Actionable item for the user (review request, changes requested, unresolved Slack mention/DM, failed CI on active PR)",
			"escalate":   "Urgent incident, repeated failures, or time-sensitive blocker requiring an immediate #general/Discord ping",
		},
	}}
	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ans, err := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if err != nil {
		if batchHasSeverity(batch, "error") {
			return "quiet_prep", defaultTarget
		}
		return "sleep", defaultTarget
	}
	switch ans["action"].Value {
	case "sleep", "quiet_prep", "fyi", "suggest", "escalate":
		return ans["action"].Value, defaultTarget
	default:
		return "quiet_prep", defaultTarget
	}
}

func (e *Engine) activeTopicHints() []string {
	var hints []string
	for _, chID := range []string{"fleet-ops", "general"} {
		ch, err := e.store.GetChannel(chID)
		if err != nil || ch == nil {
			continue
		}
		topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
		if err != nil {
			continue
		}
		for _, t := range topics[:min(len(topics), 6)] {
			hints = append(hints, fmt.Sprintf("#%s $%s: %s", ch.ID, t.Slug, t.Title))
		}
	}
	return hints
}

func (e *Engine) executeBatchDecision(cfg EventsConfig, batch []events.Event, salience float64, decision, targetChannel string, now time.Time) {
	if decision == "sleep" {
		return
	}
	if decision == "escalate" && !e.allowGeneralPing(cfg.Proactive.MaxGeneralPingsHour, now) {
		decision = "suggest"
	}

	chID := cmp.Or(targetChannel, "fleet-ops")
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "fleet-ops"
		ch, _ = e.store.GetChannel(chID)
	}
	var topicID string
	if ch != nil {
		for _, ev := range batch {
			if tid := e.resolveEventTopicID(*ch, ev); tid != "" {
				topicID = tid
				break
			}
		}
	}
	bindings := extractSlackBindingsFromEvents(batch)
	opsBindings := extractOpsBindingsFromEvents(batch)
	if topicID != "" && len(bindings) > 0 {
		e.bindTopicSlackContexts(topicID, bindings)
	}
	if topicID != "" && len(opsBindings) > 0 {
		e.bindTopicOpsContexts(topicID, opsBindings)
	}
	prompt := buildBatchInboxPrompt(batch, salience, decision, chID)
	dedupe := fmt.Sprintf("evbatch:%d:%d", maxEventID(batch), now.UTC().UnixNano())
	payload := map[string]any{
		"event_count": len(batch),
		"decision":    decision,
		"prompt":      prompt,
	}
	if len(bindings) > 0 {
		payload["slack_bindings"] = bindings
	}
	if len(opsBindings) > 0 {
		payload["ops_bindings"] = opsBindings
	}
	if _, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "event_batch", dedupe, payload, ""); qErr == nil && ins {
		ids := make([]int64, 0, len(batch))
		for _, ev := range batch {
			if ev.ID > 0 {
				ids = append(ids, ev.ID)
			}
		}
		e.markEventsHandled(ids...)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
			"decision":    decision,
			"event_count": len(batch),
			"salience":    salience,
		}})
		e.notify()
	}
}

func buildBatchInboxPrompt(batch []events.Event, salience float64, decision, channelID string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Proactive Event Batch (%d events, salience %.1f, triage=%s):\n", len(batch), salience, decision)
	b.WriteString(wrapUntrustedEventData(formatBatchSummaryLines(batch)))
	b.WriteString("\n")
	switch decision {
	case "quiet_prep":
		fmt.Fprintf(&b, "\nRun read-only investigation tools now to gather context and root cause without asking permission. Summarize in #%s using a 1-line headline (<=80 chars) + <=3 short bullets, or reply `NO_REPLY` if nothing needs follow-up. Do NOT call `escalate_to_general` unless you uncover an urgent blocker.", channelID)
	case "fyi":
		fmt.Fprintf(&b, "\nWrite a concise 1-line FYI summary in #%s (<=120 chars). Do NOT call `render_card`, `render_a2ui`, or `escalate_to_general`.", channelID)
	case "escalate":
		fmt.Fprintf(&b, "\nInvestigate immediately with read-only tools, then report root cause and fix in #%s using a 1-line headline (<=80 chars) + <=3 short bullets. Call `render_a2ui` (for structured incident/status triage + action buttons) or `render_card` (`choices`) as a tool (never fenced JSON in text) for follow-up actions plus `Snooze 4h` and `Mute similar` (handled with `fleet_events_mute`).", channelID)
	default:
		fmt.Fprintf(&b, "\nComplete safe read-only checks first without asking (use `fleet_slack_read` for Slack events). If the item is already resolved or answered, call `topic_resolve(status=\"done\", reason=\"...\")` and give a 1-line summary. Otherwise present a 1-line headline (<=80 chars) + <=3 short bullets in #%s and call `render_a2ui` or `render_card` (`choices`) as a tool (never fenced JSON in text) with concrete next actions plus `Snooze 4h` and `Mute similar` (handled with `fleet_events_mute`).", channelID)
	}
	return b.String()
}

func formatBatchSummaryLines(batch []events.Event) string {
	grouped := make(map[string][]events.Event)
	var keys []string
	for _, ev := range batch {
		k := cmp.Or(ev.Subject, ev.Type)
		if _, ok := grouped[k]; !ok {
			keys = append(keys, k)
		}
		grouped[k] = append(grouped[k], ev)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys[:min(len(keys), 12)] {
		evs := grouped[k]
		last := evs[len(evs)-1]
		if len(evs) == 1 {
			fmt.Fprintf(&b, "- [%s] `%s` (%s): %s — %s\n", strings.ToUpper(last.Severity), last.Type, k, cmp.Or(last.Title, last.Type), truncateText(last.Summary, 160))
		} else {
			fmt.Fprintf(&b, "- [%s] `%s` (%s x%d): latest %s — %s\n", strings.ToUpper(last.Severity), last.Type, k, len(evs), cmp.Or(last.Title, last.Type), truncateText(last.Summary, 140))
		}
	}
	return b.String()
}

func (e *Engine) loadHandledEventIDs() map[int64]bool {
	out := make(map[int64]bool)
	if e == nil || e.store == nil {
		return out
	}
	raw, ok, err := e.store.GetMeta(metaKeyHandledEventIDs)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []int64
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return out
	}
	for _, id := range ids {
		if id > 0 {
			out[id] = true
		}
	}
	return out
}

func (e *Engine) markEventsHandled(ids ...int64) {
	if e == nil || e.store == nil || len(ids) == 0 {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	seen := e.loadHandledEventIDs()
	changed := false
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			changed = true
		}
	}
	if !changed {
		return
	}
	all := make([]int64, 0, len(seen))
	for id := range seen {
		all = append(all, id)
	}
	slices.Sort(all)
	if len(all) > maxHandledEventIDs {
		all = all[len(all)-maxHandledEventIDs:]
	}
	if b, err := json.Marshal(all); err == nil {
		_ = e.store.SetMeta(metaKeyHandledEventIDs, string(b))
	}
}

func resolveEventsTimezone(tz string) *time.Location {
	clean := strings.TrimSpace(tz)
	switch {
	case clean == "" || strings.EqualFold(clean, "Local"):
		return time.Local
	case strings.EqualFold(clean, "UTC"):
		return time.UTC
	default:
		if loc, err := time.LoadLocation(clean); err == nil {
			return loc
		}
		return time.Local
	}
}

func dueDigestSlot(cfg EventsConfig, now time.Time, lastSlot string) (string, bool) {
	pCfg := normalizeEventProactiveConfig(cfg.Proactive)
	if len(pCfg.DigestTimes) == 0 {
		return "", false
	}
	localNow := now.In(resolveEventsTimezone(cfg.Timezone))
	curMin := localNow.Hour()*60 + localNow.Minute()
	dayPrefix := localNow.Format("2006-01-02") + "@"
	bestMin := -1
	bestSlot := ""
	for _, raw := range pCfg.DigestTimes {
		m, ok := parseHHMM(raw)
		if !ok || m > curMin {
			continue
		}
		if m >= bestMin {
			bestMin = m
			bestSlot = dayPrefix + fmt.Sprintf("%02d:%02d", m/60, m%60)
		}
	}
	if bestSlot == "" || bestSlot <= lastSlot {
		return "", false
	}
	return bestSlot, true
}

func (e *Engine) buildHeartbeatChecklistPrompt() (string, bool) {
	v, err := e.vault()
	if err != nil {
		return "", false
	}
	raw, err := v.ReadFile("_agent/HEARTBEAT.md")
	if err != nil || !NonEmptyBody(raw) {
		return "", false
	}
	return strings.TrimSpace(raw), true
}

func (e *Engine) buildScheduledDigestPrompt(ctx context.Context, cfg Config, now time.Time) (string, int64, string, bool) {
	if e == nil || e.store == nil {
		return "", 0, "", false
	}
	if cfg.Events.Proactive.DigestEnabled != nil && !*cfg.Events.Proactive.DigestEnabled {
		return "", 0, "", false
	}
	lastSlot, _, _ := e.store.GetMeta(metaKeyDigestLastSlot)
	slotKey, due := dueDigestSlot(cfg.Events, now, lastSlot)
	if !due {
		return "", 0, "", false
	}
	prompt, maxID, ok := e.buildBriefingDigestPromptWithContext(ctx, cfg, now)
	if !ok {
		if maxID > 0 {
			_ = e.store.SetMeta(metaKeyDigestCursor, fmt.Sprint(maxID))
		}
		_ = e.store.SetMeta(metaKeyDigestLastSlot, slotKey)
		return "", 0, "", false
	}
	return prompt, maxID, slotKey, true
}

func (e *Engine) buildBriefingDigestPrompt(cfg Config, now time.Time) (string, int64, bool) {
	return e.buildBriefingDigestPromptWithContext(context.Background(), cfg, now)
}

func (e *Engine) buildBriefingDigestPromptWithContext(ctx context.Context, cfg Config, now time.Time) (string, int64, bool) {
	if e == nil || e.deps == nil {
		return "", 0, false
	}
	if cfg.Events.Proactive.DigestEnabled != nil && !*cfg.Events.Proactive.DigestEnabled {
		return "", 0, false
	}
	var openOpsTopics []Topic
	if e.store != nil {
		openOpsTopics, _ = e.store.ListNeedsUserTopics("fleet-ops", 8)
		openOpsTopics = e.reconcileOpenOpsTopics(ctx, openOpsTopics)
	}
	var sinceID int64
	if e.store != nil {
		if raw, ok, _ := e.store.GetMeta(metaKeyDigestCursor); ok {
			_, _ = fmt.Sscan(raw, &sinceID)
		}
	}
	evList, err := e.deps.ListEvents(events.Filter{SinceID: sinceID, Limit: 80})
	if err != nil {
		evList = nil
	}
	maxDigestID := maxEventID(evList)
	handled := e.loadHandledEventIDs()
	mutes := e.loadEventMutes(now)
	filtered := make([]events.Event, 0, len(evList))
	for _, ev := range evList {
		if handled[ev.ID] || eventMatchesMutes(ev, mutes) || isNoisyGitHubEvent(ev) {
			continue
		}
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		if evType == "slack.self" || evType == "slack.reply" || evType == "slack.reaction" || evType == "slack.message_deleted" {
			continue
		}
		filtered = append(filtered, ev)
	}
	if len(filtered) == 0 && len(openOpsTopics) == 0 {
		return "", maxDigestID, false
	}
	prompt := formatEventDigestPrompt(filtered, openOpsTopics)
	if prompt == "" {
		return "", maxDigestID, false
	}
	return prompt, maxDigestID, true
}

func formatEventDigestPrompt(evList []events.Event, openOpsTopics []Topic) string {
	counts := make(map[string]int)
	var noteworthy []events.Event
	for _, ev := range evList {
		counts[ev.Type]++
		if ev.Severity != "info" || strings.HasPrefix(ev.Type, "github.") || strings.HasPrefix(ev.Type, "slack.") {
			noteworthy = append(noteworthy, ev)
		}
	}
	if len(noteworthy) == 0 && len(openOpsTopics) == 0 {
		return ""
	}

	var b strings.Builder
	if len(openOpsTopics) > 0 {
		fmt.Fprintf(&b, "## Open Unacted #fleet-ops Items (%d awaiting your action)\n", len(openOpsTopics))
		for _, t := range openOpsTopics {
			summary := truncateText(cmp.Or(t.Summary, t.Title), 140)
			fmt.Fprintf(&b, "- $%s (%s, updated %s): %s\n", t.Slug, t.Title, t.UpdatedAt, summary)
		}
	}
	if len(noteworthy) > 0 {
		var types []string
		for k := range counts {
			types = append(types, k)
		}
		sort.Strings(types)
		fmt.Fprintf(&b, "## Unread Event Digest (%d unhandled events since last briefing)\nCounts: ", len(evList))
		parts := make([]string, 0, len(types))
		for _, t := range types[:min(len(types), 10)] {
			parts = append(parts, fmt.Sprintf("%s=%d", t, counts[t]))
		}
		b.WriteString(strings.Join(parts, ", ") + "\n")
		b.WriteString("Highlights:\n")
		for _, ev := range noteworthy[:min(len(noteworthy), 15)] {
			fmt.Fprintf(&b, "- [%s] `%s` (%s): %s\n", strings.ToUpper(ev.Severity), ev.Type, cmp.Or(ev.Subject, ev.Source), truncateText(cmp.Or(ev.Title, ev.Summary), 160))
		}
	}
	b.WriteString("Produce a `#briefing` digest (1-line summary + max 8 single-line bullets, omit empty sections). ")
	b.WriteString("If open unacted `#fleet-ops` items or new actionable events need user action, group them under `Needs your attention` and attach `render_card` (`choices`) with concrete next steps. ")
	b.WriteString("For purely FYI digests with no user action needed, omit choice cards and `Needs your attention` (or reply exact `NO_REPLY` if everything is routine).")
	return b.String()
}

func containsAffirmativePhrase(low, phrase string) bool {
	offset := 0
	for {
		idx := strings.Index(low[offset:], phrase)
		if idx < 0 {
			return false
		}
		abs := offset + idx
		prefix := low[:abs]
		negated := false
		for _, neg := range []string{"no ", "no user ", "not ", "without "} {
			if strings.HasSuffix(prefix, neg) {
				negated = true
				break
			}
		}
		if !negated {
			return true
		}
		offset = abs + len(phrase)
	}
}

func isBriefingTurnActionable(content string, widgets []WidgetPayload) bool {
	if hasActionableChoiceWidgets(widgets) {
		return true
	}
	low := strings.ToLower(content)
	return containsAffirmativePhrase(low, "needs your attention") ||
		containsAffirmativePhrase(low, "needs your reply") ||
		containsAffirmativePhrase(low, "action needed")
}

// ListEventMutes returns currently active (non-expired) event mute rules.
func (e *Engine) ListEventMutes(now time.Time) []EventMuteRule {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return e.loadEventMutes(now.UTC())
}

// AddEventMute validates and stores a new proactive event mute or snooze rule.
func (e *Engine) AddEventMute(rule EventMuteRule) (EventMuteRule, error) {
	if e == nil || e.store == nil {
		return EventMuteRule{}, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	rule.Pattern = strings.ToLower(strings.TrimSpace(rule.Pattern))
	rule.Subject = strings.TrimSpace(rule.Subject)
	rule.Actor = strings.TrimSpace(rule.Actor)
	rule.Reason = strings.TrimSpace(rule.Reason)
	if rule.Pattern == "" && rule.Subject == "" && rule.Actor == "" {
		return EventMuteRule{}, newErr("pattern, subject, or actor is required to mute or snooze", 400)
	}
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("m-%d", now.UnixNano())
	}
	if rule.CreatedAt == "" {
		rule.CreatedAt = now.Format(time.RFC3339)
	}
	rules := e.loadEventMutes(now)
	rules = append(rules, rule)
	if err := e.saveEventMutes(rules); err != nil {
		return EventMuteRule{}, err
	}
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute", "rule": rule}})
	return rule, nil
}

// RemoveEventMute removes an active mute rule by ID or matching pattern/subject/actor.
func (e *Engine) RemoveEventMute(id, pattern, subject, actor string) (int, int, error) {
	if e == nil || e.store == nil {
		return 0, 0, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	rules := e.loadEventMutes(now)
	cleanID := strings.TrimSpace(id)
	cleanPattern := strings.ToLower(strings.TrimSpace(pattern))
	cleanSubject := strings.TrimSpace(subject)
	cleanActor := strings.TrimSpace(actor)

	kept := make([]EventMuteRule, 0, len(rules))
	removed := 0
	for _, r := range rules {
		matchID := cleanID != "" && r.ID == cleanID
		matchRule := cleanID == "" && ((cleanPattern != "" && r.Pattern == cleanPattern) ||
			(cleanSubject != "" && strings.EqualFold(r.Subject, cleanSubject)) ||
			(cleanActor != "" && strings.EqualFold(r.Actor, cleanActor)))
		if matchID || matchRule {
			removed++
			continue
		}
		kept = append(kept, r)
	}
	if err := e.saveEventMutes(kept); err != nil {
		return 0, 0, err
	}
	if removed > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute"}})
	}
	return removed, len(kept), nil
}

func (e *Engine) execEventsMuteTool(args map[string]any) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "list"))
	now := time.Now().UTC()

	switch action {
	case "list":
		return map[string]any{"mutes": e.ListEventMutes(now)}, nil
	case "mute", "snooze":
		hours := intArg(args, "hours", 0)
		if action == "snooze" && hours <= 0 {
			hours = 4
		}
		var until string
		if hours > 0 {
			until = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
		}
		rule, err := e.AddEventMute(EventMuteRule{
			Pattern: strArg(args, "pattern"),
			Subject: strArg(args, "subject"),
			Actor:   strArg(args, "actor"),
			Until:   until,
			Reason:  strArg(args, "reason"),
		})
		if err != nil {
			return nil, err
		}
		total := len(e.ListEventMutes(now))
		return map[string]any{"status": action + "d", "rule": rule, "total": total}, nil
	case "unmute":
		removed, total, err := e.RemoveEventMute(strArg(args, "id"), strArg(args, "pattern"), strArg(args, "subject"), strArg(args, "actor"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": removed, "total": total}, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_events_mute action %q", action), 400)
	}
}

func batchTargetChannel(batch []events.Event) string {
	for _, ev := range batch {
		if ch := strings.TrimSpace(ev.ChannelHint); ch != "" && ch != "events" {
			return ch
		}
	}
	return "fleet-ops"
}

func batchHasSeverity(batch []events.Event, sev string) bool {
	for _, ev := range batch {
		if ev.Severity == sev {
			return true
		}
	}
	return false
}

func maxEventID(batch []events.Event) int64 {
	var maxID int64
	for _, ev := range batch {
		if ev.ID > maxID {
			maxID = ev.ID
		}
	}
	return maxID
}
