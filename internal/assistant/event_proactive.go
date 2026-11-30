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
	metaKeyProactiveMutes  = "events_proactive_mutes"
)

// EventMuteRule suppresses or snoozes proactive batching for matching event types or subjects.
type EventMuteRule struct {
	ID        string `json:"id"`
	Pattern   string `json:"pattern,omitempty"` // event type prefix, e.g. "github.push"
	Subject   string `json:"subject,omitempty"` // exact subject, e.g. "github:org/repo#42"
	Until     string `json:"until,omitempty"`   // RFC3339 expiry; empty means permanent mute
	Reason    string `json:"reason,omitempty"`
	CreatedAt string `json:"created_at"`
}

var defaultSalienceWeights = map[string]float64{
	"github.ci.failed":            3.5,
	"github.pr.review_requested":  3.0,
	"github.pr.changes_requested": 3.0,
	"slack.mention":               3.0,
	"slack.dm":                    3.0,
	"slack.self":                  2.0,
	"github.pr.comment":           2.0,
	"github.issue.comment":        2.0,
	"github.pr.review_submitted":  2.0,
	"github.pr.opened":            2.0,
	"slack.message":               1.5,
	"slack.webhook":               1.5,
	"external.event":              1.5,
	"github.push":                 0.5,
	"github.ci.succeeded":         0.5,
	"github.pr.merged":            0.5,
	"github.ping":                 0.2,
	"agent.transition":            0.5,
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

func eventMatchesMutes(ev events.Event, rules []EventMuteRule) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	for _, r := range rules {
		p := strings.ToLower(strings.TrimSpace(r.Pattern))
		s := strings.ToLower(strings.TrimSpace(r.Subject))
		if p != "" && s != "" {
			if strings.HasPrefix(evType, p) && subj == s {
				return true
			}
			continue
		}
		if p != "" && strings.HasPrefix(evType, p) {
			return true
		}
		if s != "" && subj == s {
			return true
		}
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
	if ev.Subject == "" || ev.Type == "agent.watch" || ev.Severity == "critical" {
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

// FlushProactiveBatchIfReady evaluates accumulated Lane-2 events once debounce or max-wait thresholds trigger.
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
	salienceReady := e.batchSalience >= pCfg.SalienceThreshold && now.Sub(e.batchLastAt) >= debounce
	maxWaitReady := e.batchSalience > 0 && now.Sub(e.batchFirstAt) >= maxWait
	if !force && !salienceReady && !maxWaitReady {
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
	if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
		e.appendSystemChannelNotice("fleet-ops", "event:batch",
			fmt.Sprintf("Deferred %d batched event(s) (salience %.1f) to `#briefing` digest — hourly proactive wake budget (%d/h) reached.",
				len(batch), salience, pCfg.MaxWakesPerHour))
		e.advanceProactiveCursor(maxID)
		return true
	}

	decision, targetChannel := e.triageEventBatchWithSystem1(ctx, batch, salience)
	e.executeBatchDecision(ctx, cfg.Events, batch, salience, decision, targetChannel, now)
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
		summaries = append(summaries, map[string]any{
			"type":     ev.Type,
			"severity": ev.Severity,
			"source":   ev.Source,
			"subject":  ev.Subject,
			"title":    ev.Title,
			"summary":  truncateText(ev.Summary, 160),
		})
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
			"suggest (do safe read-only prep then propose 1-tap next actions), or escalate (urgent human attention needed in #general).",
		Criteria: map[string]string{
			"sleep":      "Low-signal routine noise (pushes, passing CI, informational chatter) best left for the periodic digest",
			"quiet_prep": "Worth silently inspecting logs/diffs/PR context into #fleet-ops so findings are ready if the user asks",
			"suggest":    "Actionable item for the user (review request, changes requested, Slack mention, failed CI on active PR)",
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
	case "sleep", "quiet_prep", "suggest", "escalate":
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

func (e *Engine) executeBatchDecision(ctx context.Context, cfg EventsConfig, batch []events.Event, salience float64, decision, targetChannel string, now time.Time) {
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
	prompt := buildBatchInboxPrompt(batch, salience, decision, chID)
	dedupe := fmt.Sprintf("evbatch:%d:%d", maxEventID(batch), now.UTC().UnixNano())
	payload := map[string]any{
		"event_count": len(batch),
		"decision":    decision,
		"prompt":      prompt,
	}
	if _, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "event_batch", dedupe, payload, ""); qErr == nil && ins {
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
			"decision":    decision,
			"event_count": len(batch),
			"salience":    salience,
		}})
		e.notify()
	}
	if decision == "escalate" && len(batch) > 0 {
		headline := fmt.Sprintf("Proactive Alert (%d events)", len(batch))
		if len(batch) == 1 {
			headline = cmp.Or(batch[0].Title, batch[0].Type)
		}
		_, _ = e.EscalateToGeneral(ctx, headline, formatBatchSummaryLines(batch), "normal", "batch:"+cmp.Or(batch[0].Subject, batch[0].Type))
	}
}

func buildBatchInboxPrompt(batch []events.Event, salience float64, decision, channelID string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Proactive Event Batch (%d events, salience %.1f, triage=%s):\n", len(batch), salience, decision)
	b.WriteString(formatBatchSummaryLines(batch))
	switch decision {
	case "quiet_prep":
		fmt.Fprintf(&b, "\nRun read-only investigation tools now to gather context and root cause without asking permission. Summarize findings concisely in #%s, and do NOT call `escalate_to_general` unless you uncover an urgent blocker.", channelID)
	case "escalate":
		fmt.Fprintf(&b, "\nInvestigate immediately with read-only tools, then report the root cause and concrete recommended fix in #%s. Include 1-tap `render_card` (`choices`) for follow-up actions (plus `Snooze 4h` / `Mute similar` via `fleet_events_mute`).", channelID)
	default:
		fmt.Fprintf(&b, "\nComplete any safe read-only checks first without asking. Then present a concise brief in #%s and attach a `render_card` (`choices`) offering concrete next actions (such as spawning a fix agent or reviewing) plus `Snooze 4h` and `Mute similar` (handled with `fleet_events_mute`).", channelID)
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

func (e *Engine) buildBriefingHeartbeatPrompt(cfg Config, now time.Time) (string, int64, bool) {
	var hb string
	if v, vErr := e.vault(); vErr == nil {
		if raw, rErr := v.ReadFile("_agent/HEARTBEAT.md"); rErr == nil && NonEmptyBody(raw) {
			hb = strings.TrimSpace(raw)
		}
	}

	var digestSection string
	var maxDigestID int64
	if cfg.Events.Proactive.DigestEnabled == nil || *cfg.Events.Proactive.DigestEnabled {
		if e.deps != nil {
			var sinceID int64
			if e.store != nil {
				if raw, ok, _ := e.store.GetMeta(metaKeyDigestCursor); ok {
					_, _ = fmt.Sscan(raw, &sinceID)
				}
			}
			evList, err := e.deps.ListEvents(events.Filter{SinceID: sinceID, Limit: 80})
			if err == nil && len(evList) > 0 {
				maxDigestID = maxEventID(evList)
				digestSection = formatEventDigestPrompt(evList)
			}
		}
	}

	if hb == "" && digestSection == "" {
		return "", 0, false
	}
	var out strings.Builder
	if hb != "" {
		out.WriteString(hb)
	}
	if digestSection != "" {
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(digestSection)
	}
	_ = now
	return out.String(), maxDigestID, true
}

func formatEventDigestPrompt(evList []events.Event) string {
	counts := make(map[string]int)
	var noteworthy []events.Event
	for _, ev := range evList {
		counts[ev.Type]++
		if ev.Severity != "info" || strings.HasPrefix(ev.Type, "github.") || strings.HasPrefix(ev.Type, "slack.") {
			noteworthy = append(noteworthy, ev)
		}
	}
	var types []string
	for k := range counts {
		types = append(types, k)
	}
	sort.Strings(types)

	var b strings.Builder
	fmt.Fprintf(&b, "## Unread Event Digest (%d events since last briefing)\nCounts: ", len(evList))
	parts := make([]string, 0, len(types))
	for _, t := range types[:min(len(types), 10)] {
		parts = append(parts, fmt.Sprintf("%s=%d", t, counts[t]))
	}
	b.WriteString(strings.Join(parts, ", ") + "\n")
	if len(noteworthy) > 0 {
		b.WriteString("Highlights:\n")
		for _, ev := range noteworthy[:min(len(noteworthy), 15)] {
			fmt.Fprintf(&b, "- [%s] `%s` (%s): %s\n", strings.ToUpper(ev.Severity), ev.Type, cmp.Or(ev.Subject, ev.Source), truncateText(cmp.Or(ev.Title, ev.Summary), 160))
		}
	}
	b.WriteString("Produce a concise `#briefing` digest if any items deserve awareness or follow-up; reply `NO_REPLY` if everything is routine.")
	return b.String()
}

func (e *Engine) execEventsMuteTool(args map[string]any) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "list"))
	now := time.Now().UTC()
	rules := e.loadEventMutes(now)

	switch action {
	case "list":
		return map[string]any{"mutes": rules}, nil
	case "mute", "snooze":
		pattern := strings.ToLower(strArg(args, "pattern"))
		subject := strArg(args, "subject")
		if pattern == "" && subject == "" {
			return nil, newErr("pattern or subject is required to mute or snooze", 400)
		}
		hours := intArg(args, "hours", 0)
		if action == "snooze" && hours <= 0 {
			hours = 4
		}
		var until string
		if hours > 0 {
			until = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
		}
		rule := EventMuteRule{
			ID:        fmt.Sprintf("m-%d", now.UnixNano()),
			Pattern:   pattern,
			Subject:   subject,
			Until:     until,
			Reason:    strArg(args, "reason"),
			CreatedAt: now.Format(time.RFC3339),
		}
		rules = append(rules, rule)
		if err := e.saveEventMutes(rules); err != nil {
			return nil, err
		}
		return map[string]any{"status": action + "d", "rule": rule, "total": len(rules)}, nil
	case "unmute":
		id := strArg(args, "id")
		pattern := strings.ToLower(strArg(args, "pattern"))
		subject := strArg(args, "subject")
		kept := make([]EventMuteRule, 0, len(rules))
		removed := 0
		for _, r := range rules {
			matchID := id != "" && r.ID == id
			matchRule := id == "" && ((pattern != "" && r.Pattern == pattern) || (subject != "" && strings.EqualFold(r.Subject, subject)))
			if matchID || matchRule {
				removed++
				continue
			}
			kept = append(kept, r)
		}
		if err := e.saveEventMutes(kept); err != nil {
			return nil, err
		}
		return map[string]any{"removed": removed, "total": len(kept)}, nil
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
