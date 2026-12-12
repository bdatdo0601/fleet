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
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	metaKeyProactiveCursor = "events_proactive_cursor"
	metaKeyDigestCursor    = "events_digest_cursor"
	metaKeyDigestLastSlot  = "events_digest_last_slot"
	metaKeyProactiveMutes  = "events_proactive_mutes"
	metaKeyHandledEventIDs = "events_handled_ids"
	maxHandledEventIDs     = 500

	eventTopicMatchMinProb = 0.70
	eventTopicNoneMaxProb  = 0.25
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
	"github.pr.comment":               1.5,
	"github.issue.comment":            1.5,
	"github.pr.review_submitted":      1.5,
	"github.pr.opened":                1.0,
	"external.event":                  1.0,
	"github.push":                     0.0,
	"github.star":                     0.0,
	"github.watch":                    0.0,
	"github.ci.succeeded":             0.0,
	"github.pr.merged":                1.0,
	"github.release":                  0.0,
	"github.release.published":        0.0,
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
	case evType == "github.release" || strings.HasPrefix(evType, "github.release."):
		action := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["action"])))
		return action != "published" && evType != "github.release.published"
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

func isActionableAgentCompletion(cfg EventProactiveConfig, ev events.Event) bool {
	if !strings.EqualFold(strings.TrimSpace(ev.Type), "agent.transition") || ev.Source == "assistant_sweep" {
		return false
	}
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	oldState := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["old_state"])))
	closeReason := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["close_reason"])))
	if !agentNotifyStateEnabled(cfg, newState) {
		return false
	}
	switch newState {
	case "idle", "working", "waiting_process":
		if oldState == newState {
			return false
		}
	case "closed":
		if closeReason == "stale_timeout" {
			return false
		}
	case "waiting_permission", "waiting_question":
		// Waiting states wake immediately via agent.watch or after dwell via assistant_sweep,
		// rather than entering the Lane-2 completion batch.
		return false
	default:
		return false
	}
	return strings.TrimSpace(strVal(ev.Payload["last_assistant"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["summary"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["title"])) != ""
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
	if evType == "agent.transition" {
		if isActionableAgentCompletion(cfg, ev) {
			return 5.0
		}
		return 0.0
	}
	if conv, ok := extractConversationPayload(ev); ok {
		if conv.IsBroadcast && !conv.IsMention {
			return 1.0
		}
		if conv.IsBot {
			return 1.5
		}
		switch conv.Signal {
		case "mention", "delegation", "dm", "reaction_unmapped":
			return 5.0
		case "self", "reply", "reaction", "message_deleted":
			return 0.0
		case "message", "webhook":
			return 1.0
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

type idleNotifyRecord struct {
	digestKey  string
	notifiedAt time.Time
	turnActive bool
}

const idleNotifyRetention = 24 * time.Hour

func idleEventDigestKey(ev events.Event) string {
	return strings.Join([]string{
		strings.TrimSpace(strVal(ev.Payload["last_assistant"])),
		strings.TrimSpace(strVal(ev.Payload["summary"])),
		strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])),
		strings.TrimSpace(strVal(ev.Payload["title"])),
	}, "\x00")
}

func idleNotifyKey(evType, sid string) string {
	return strings.ToLower(strings.TrimSpace(evType)) + ":" + strings.ToLower(strings.TrimSpace(sid))
}

func (e *Engine) markSessionTurnActive(sid string) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || cleanSID == "" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, evType := range []string{"agent.transition", "agent.watch"} {
		k := idleNotifyKey(evType, cleanSID)
		if st, ok := e.idleNotifyBySession[k]; ok {
			st.turnActive = true
			e.idleNotifyBySession[k] = st
		}
	}
}

func (e *Engine) clearIdleNotifyState(sid string) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || cleanSID == "" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, evType := range []string{"agent.transition", "agent.watch"} {
		delete(e.idleNotifyBySession, idleNotifyKey(evType, cleanSID))
	}
}

func agentEventSessionAndStates(ev events.Event) (evType, sid, oldState, newState string) {
	evType = strings.ToLower(strings.TrimSpace(ev.Type))
	sid = strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	oldState = strings.ToLower(strings.TrimSpace(strVal(ev.Payload["old_state"])))
	newState = strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	return evType, sid, oldState, newState
}

func (e *Engine) recordIdleNotified(ev events.Event, now time.Time) {
	if e == nil {
		return
	}
	evType, sid, _, newState := agentEventSessionAndStates(ev)
	if (evType != "agent.transition" && evType != "agent.watch") || sid == "" || newState != "idle" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.idleNotifyBySession == nil {
		e.idleNotifyBySession = make(map[string]idleNotifyRecord)
	}
	if len(e.idleNotifyBySession) > 500 {
		cutoff := now.Add(-idleNotifyRetention)
		for k, st := range e.idleNotifyBySession {
			if st.notifiedAt.Before(cutoff) {
				delete(e.idleNotifyBySession, k)
			}
		}
	}
	e.idleNotifyBySession[idleNotifyKey(evType, sid)] = idleNotifyRecord{
		digestKey:  idleEventDigestKey(ev),
		notifiedAt: now,
		turnActive: false,
	}
}

func (e *Engine) shouldSuppressIdleFlap(ev events.Event) bool {
	if e == nil {
		return false
	}
	evType, sid, oldState, newState := agentEventSessionAndStates(ev)
	if (evType != "agent.transition" && evType != "agent.watch") || sid == "" || newState != "idle" || oldState != "waiting_process" {
		return false
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	st, ok := e.idleNotifyBySession[idleNotifyKey(evType, sid)]
	if !ok || st.turnActive {
		return false
	}
	return idleEventDigestKey(ev) == st.digestKey
}

type pendingBatchItem struct {
	Event      events.Event
	Weight     float64
	Trusted    bool
	ReceivedAt time.Time
}

func (e *Engine) enqueueProactiveBatch(ev events.Event, now time.Time) {
	if e == nil {
		return
	}
	cfg := e.Config().Events
	if eventMatchesMutes(ev, e.loadEventMutes(now)) {
		_ = e.recordNoiseDigest(resolveEventTargetChannel(cfg, ev), "muted", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		e.advanceProactiveCursor(ev.ID)
		return
	}
	weight := eventSalienceWeight(cfg.Proactive, ev)
	if bias, _ := e.streamSalienceBias(ev); bias != 0 {
		weight += bias
	}
	if weight <= 0 {
		_ = e.recordNoiseDigest(resolveEventTargetChannel(cfg, ev), "low_salience", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		e.advanceProactiveCursor(ev.ID)
		return
	}
	trusted := e.isEventTrusted(ev)
	var handledIDs []int64
	e.routerMu.Lock()
	if evType, sid, _, _ := agentEventSessionAndStates(ev); evType == "agent.transition" && sid != "" {
		// Coalesce multiple buffered transitions for the same session so salience isn't double-counted.
		if ids, _, cancelled := e.cancelPendingBatchAgentLocked(sid); cancelled {
			handledIDs = ids
		}
	}
	if len(e.pendingBatch) == 0 {
		e.batchFirstAt = now
	}
	e.pendingBatch = append(e.pendingBatch, pendingBatchItem{
		Event:      ev,
		Weight:     weight,
		Trusted:    trusted,
		ReceivedAt: now,
	})
	e.batchLastAt = now
	e.batchSalience += weight
	e.routerMu.Unlock()
	if len(handledIDs) > 0 {
		e.markEventsHandled(handledIDs...)
	}
}

func (e *Engine) shouldDebounceImmediate(cfg EventsConfig, action string, ev events.Event, now time.Time) bool {
	if conv, ok := extractConversationPayload(ev); ok && (conv.IsDelegation || conv.Signal == "reconcile_ambiguous") {
		return false
	}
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

func batchHasActionableAgentCompletion(cfg EventProactiveConfig, batch []events.Event) bool {
	return slices.ContainsFunc(batch, func(ev events.Event) bool {
		return isActionableAgentCompletion(cfg, ev)
	})
}

func batchIsOnlyInfoAgentCompletions(batch []events.Event) bool {
	if len(batch) == 0 {
		return false
	}
	for _, ev := range batch {
		if !strings.EqualFold(strings.TrimSpace(ev.Type), "agent.transition") || ev.Severity != "info" {
			return false
		}
	}
	return true
}

func (e *Engine) syncPendingBatchStatsLocked(items []pendingBatchItem) {
	e.pendingBatch = items
	if len(items) == 0 {
		e.batchSalience = 0
		e.batchFirstAt = time.Time{}
		e.batchLastAt = time.Time{}
		return
	}
	var salience float64
	var firstAt, lastAt time.Time
	for _, it := range items {
		salience += it.Weight
		if !it.ReceivedAt.IsZero() {
			if firstAt.IsZero() || it.ReceivedAt.Before(firstAt) {
				firstAt = it.ReceivedAt
			}
			if lastAt.IsZero() || it.ReceivedAt.After(lastAt) {
				lastAt = it.ReceivedAt
			}
		}
	}
	e.batchSalience = salience
	e.batchFirstAt = firstAt
	e.batchLastAt = lastAt
}

func (e *Engine) cancelPendingBatchAgentLocked(sid string) (handledIDs []int64, maxRemovedID int64, ok bool) {
	cleanSID := strings.TrimSpace(sid)
	if cleanSID == "" || len(e.pendingBatch) == 0 {
		return nil, 0, false
	}
	kept := make([]pendingBatchItem, 0, len(e.pendingBatch))
	for _, item := range e.pendingBatch {
		bev := item.Event
		evSID := strings.TrimSpace(cmp.Or(strVal(bev.Payload["session_id"]), bev.Subject))
		if strings.EqualFold(strings.TrimSpace(bev.Type), "agent.transition") && strings.EqualFold(evSID, cleanSID) {
			if bev.ID > 0 {
				handledIDs = append(handledIDs, bev.ID)
				maxRemovedID = max(maxRemovedID, bev.ID)
			}
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == len(e.pendingBatch) {
		return nil, 0, false
	}
	e.syncPendingBatchStatsLocked(kept)
	return handledIDs, maxRemovedID, true
}

func (e *Engine) cancelPendingBatchAgent(sid string) {
	if e == nil || strings.TrimSpace(sid) == "" {
		return
	}
	e.routerMu.Lock()
	handledIDs, maxRemovedID, cancelled := e.cancelPendingBatchAgentLocked(sid)
	e.routerMu.Unlock()
	if cancelled {
		e.advanceProactiveCursor(maxRemovedID)
		e.markEventsHandled(handledIDs...)
	}
}

func (e *Engine) releaseProactiveWake(now time.Time) {
	if e == nil {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if n := len(e.proactiveWakes); n > 0 && e.proactiveWakes[n-1].Equal(now) {
		e.proactiveWakes = e.proactiveWakes[:n-1]
	}
}

type proactiveBatchPartition struct {
	Key      string
	Trusted  bool
	FirstAt  time.Time
	LastAt   time.Time
	Items    []pendingBatchItem
	Events   []events.Event
	Salience float64
}

func proactiveEventGroupKey(cfg EventsConfig, ev events.Event) string {
	ch := resolveEventTargetChannel(cfg, ev)
	if b, ok := extractConversationBindingFromEvent(ev); ok {
		return ch + "|" + b.Provider + "|" + strings.ToLower(b.Account+":"+b.ChannelID+":"+b.ThreadTS)
	}
	if ob, ok := extractOpsBindingFromEvent(ev); ok {
		switch ob.Provider {
		case "github", "agent", "infra":
			return ch + "|" + ob.Provider + "|" + strings.ToLower(ob.Subject)
		}
	}
	return ch + "|other|" + strings.ToLower(cmp.Or(strings.TrimSpace(ev.Subject), strings.TrimSpace(ev.Type)))
}

func (e *Engine) proactiveBatchPartitionKey(cfg EventsConfig, item pendingBatchItem) string {
	trustKey := "untrusted"
	if item.Trusted {
		trustKey = "trusted"
	}
	ev := item.Event
	if e != nil && e.store != nil {
		if top, ok := e.findBoundTopicForEvent(ev); ok && top != nil && top.ID != "" {
			return top.ChannelID + "|" + trustKey + "|topic|" + top.ID
		}
	}
	return trustKey + "|" + proactiveEventGroupKey(cfg, ev)
}

func (e *Engine) partitionProactiveBatch(cfg EventsConfig, batch []pendingBatchItem) []proactiveBatchPartition {
	byKey := make(map[string]int, len(batch))
	parts := make([]proactiveBatchPartition, 0, len(batch))
	for _, item := range batch {
		k := e.proactiveBatchPartitionKey(cfg, item)
		w := item.Weight
		if idx, exists := byKey[k]; exists {
			parts[idx].Items = append(parts[idx].Items, item)
			parts[idx].Events = append(parts[idx].Events, item.Event)
			parts[idx].Salience += w
			if !item.ReceivedAt.IsZero() {
				if parts[idx].FirstAt.IsZero() || item.ReceivedAt.Before(parts[idx].FirstAt) {
					parts[idx].FirstAt = item.ReceivedAt
				}
				if parts[idx].LastAt.IsZero() || item.ReceivedAt.After(parts[idx].LastAt) {
					parts[idx].LastAt = item.ReceivedAt
				}
			}
			continue
		}
		byKey[k] = len(parts)
		parts = append(parts, proactiveBatchPartition{
			Key:      k,
			Trusted:  item.Trusted,
			FirstAt:  item.ReceivedAt,
			LastAt:   item.ReceivedAt,
			Items:    []pendingBatchItem{item},
			Events:   []events.Event{item.Event},
			Salience: w,
		})
	}
	return parts
}

func (e *Engine) collectReadyBatchPartitionsLocked(
	cfg EventsConfig,
	pCfg EventProactiveConfig,
	now time.Time,
	force bool,
) (ready, expired []proactiveBatchPartition, maxDroppedID, minRemainingID int64, shouldFlush bool) {
	if len(e.pendingBatch) == 0 {
		return nil, nil, 0, 0, false
	}
	parts := e.partitionProactiveBatch(cfg, e.pendingBatch)
	baseDebounce := time.Duration(max(pCfg.BatchDebounceSeconds, 1)) * time.Second
	agentDebounce := time.Duration(max(pCfg.AgentDebounceSeconds, 1)) * time.Second
	maxWait := time.Duration(max(pCfg.BatchMaxWaitMinutes, 1)) * time.Minute

	var remaining []pendingBatchItem
	for _, part := range parts {
		partDebounce := baseDebounce
		if batchHasActionableAgentCompletion(pCfg, part.Events) && agentDebounce < partDebounce {
			partDebounce = agentDebounce
		}
		firstAt := cmp.Or(part.FirstAt, e.batchFirstAt, now)
		lastAt := cmp.Or(part.LastAt, e.batchLastAt, firstAt)
		partDebounced := part.Salience >= pCfg.SalienceThreshold && now.Sub(lastAt) >= partDebounce
		partMaxWaited := now.Sub(firstAt) >= maxWait
		if force || partDebounced {
			ready = append(ready, part)
			continue
		}
		if partMaxWaited {
			if part.Salience >= pCfg.SalienceThreshold {
				ready = append(ready, part)
			} else {
				expired = append(expired, part)
				maxDroppedID = max(maxDroppedID, maxEventID(part.Events))
			}
			continue
		}
		remaining = append(remaining, part.Items...)
		for _, ev := range part.Events {
			if ev.ID > 0 && (minRemainingID == 0 || ev.ID < minRemainingID) {
				minRemainingID = ev.ID
			}
		}
	}
	if len(ready) == 0 && len(expired) == 0 {
		return nil, nil, 0, 0, false
	}
	e.syncPendingBatchStatsLocked(remaining)
	return ready, expired, maxDroppedID, minRemainingID, true
}

func (e *Engine) recordPartitionToDigest(ctx context.Context, cfg EventsConfig, part proactiveBatchPartition) {
	if e == nil || e.store == nil || len(part.Events) == 0 {
		return
	}
	chID := batchTargetChannelWithConfig(cfg, part.Events)
	subj := cmp.Or(strings.TrimSpace(part.Events[len(part.Events)-1].Subject), part.Events[len(part.Events)-1].Type)
	_ = e.recordUnreadDigest(ctx, chID, subj, "", "", "batch_deferred", part.Events, "")
	e.markEventsHandled(batchEventIDs(part.Events)...)
}

func (e *Engine) hasDecisionLLM(ctx context.Context) bool {
	if e == nil || e.llm == nil {
		return false
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	return err == nil && (strings.TrimSpace(rtCfg.APIKey) != "" || rtCfg.LocalLLM.Enabled)
}

func (e *Engine) deferRemainingBatchPartitions(ctx context.Context, cfg EventsConfig, remParts []proactiveBatchPartition, maxFlushedID, minRemainingID int64, maxPerHour int) {
	var deferredCount int
	var maxDefSalience float64
	maxDefID := maxFlushedID
	for _, rem := range remParts {
		deferredCount += len(rem.Events)
		if rem.Salience > maxDefSalience {
			maxDefSalience = rem.Salience
		}
		e.recordPartitionToDigest(ctx, cfg, rem)
		e.recordBatchIdleNotified(rem.Events, time.Now())
		maxDefID = max(maxDefID, maxEventID(rem.Events))
	}
	e.appendSystemChannelNotice("events", "event:batch",
		fmt.Sprintf("Deferred %d batched event(s) (salience %.1f) to Event Digest — hourly proactive wake budget (%d/h) reached.",
			deferredCount, maxDefSalience, maxPerHour))
	if minRemainingID == 0 || maxDefID < minRemainingID {
		e.advanceProactiveCursor(maxDefID)
	}
}

func (e *Engine) processFlushedBatchPartition(
	ctx context.Context,
	cfg EventsConfig,
	pCfg EventProactiveConfig,
	part proactiveBatchPartition,
	now time.Time,
	subThreshold bool,
) (wakeCapHit bool) {
	if len(part.Events) == 0 {
		return false
	}
	if subThreshold && !e.hasDecisionLLM(ctx) {
		e.recordPartitionToDigest(ctx, cfg, part)
		e.recordBatchIdleNotified(part.Events, now)
		return false
	}
	if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
		return true
	}
	res := e.triageEventBatchWithSystem1(ctx, part.Events, part.Salience)
	if subThreshold && res.Decision == "quiet_prep" {
		res.Decision = "fyi"
	}
	if res.Decision == "sleep" || res.Decision == "attach_context" || res.Decision == "resolve" || res.Decision == "fyi" {
		e.releaseProactiveWake(now)
	}
	e.executeBatchTriage(ctx, cfg, part.Events, part.Salience, res, now)
	e.recordBatchIdleNotified(part.Events, now)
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

	e.routerMu.Lock()
	ready, expired, maxDroppedID, minRemainingID, shouldFlush := e.collectReadyBatchPartitionsLocked(cfg.Events, pCfg, now, force)
	e.routerMu.Unlock()
	if !shouldFlush {
		return false
	}
	if len(ready) == 0 && len(expired) == 0 {
		e.advanceProactiveCursor(maxDroppedID)
		return false
	}

	type flushItem struct {
		part         proactiveBatchPartition
		subThreshold bool
	}
	all := make([]flushItem, 0, len(ready)+len(expired))
	for _, p := range ready {
		all = append(all, flushItem{part: p, subThreshold: false})
	}
	for _, p := range expired {
		all = append(all, flushItem{part: p, subThreshold: true})
	}

	maxFlushedID := maxDroppedID
	for i, item := range all {
		if e.processFlushedBatchPartition(ctx, cfg.Events, pCfg, item.part, now, item.subThreshold) {
			rem := make([]proactiveBatchPartition, 0, len(all)-i)
			for _, rest := range all[i:] {
				rem = append(rem, rest.part)
			}
			e.deferRemainingBatchPartitions(ctx, cfg.Events, rem, maxFlushedID, minRemainingID, pCfg.MaxWakesPerHour)
			return true
		}
		maxFlushedID = max(maxFlushedID, maxEventID(item.part.Events))
	}
	if minRemainingID == 0 || maxFlushedID < minRemainingID {
		e.advanceProactiveCursor(maxFlushedID)
	}
	return true
}

func (e *Engine) recordBatchIdleNotified(batch []events.Event, now time.Time) {
	for _, bev := range batch {
		if evType, _, _, newState := agentEventSessionAndStates(bev); evType == "agent.transition" && newState == "idle" {
			e.recordIdleNotified(bev, now)
		}
	}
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

type batchTriageResult struct {
	Decision              string
	TargetChannel         string
	MatchedTopicID        string
	MatchedTopicChannelID string
	MatchProb             float64
}

func (e *Engine) hasOngoingCandidateTopics() bool {
	if e == nil || e.store == nil {
		return false
	}
	topics, err := e.store.ListOngoingTopicsAllChannels(1)
	return err == nil && len(topics) > 0
}

func (e *Engine) loadCandidateOpenTopics(limit int, channelFilter string) (map[string]Topic, []map[string]any, map[string]string) {
	if e == nil || e.store == nil {
		return nil, nil, nil
	}
	var topics []Topic
	var err error
	if cleanCh := strings.TrimSpace(channelFilter); cleanCh != "" {
		ch, cErr := e.store.GetChannel(cleanCh)
		if cErr != nil || ch == nil {
			return nil, nil, nil
		}
		topics, err = e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
		if limit > 0 && len(topics) > limit {
			topics = topics[:limit]
		}
	} else {
		topics, err = e.store.ListOngoingTopicsAllChannels(limit)
	}
	if err != nil || len(topics) == 0 {
		return nil, nil, nil
	}
	candMap := make(map[string]Topic, len(topics))
	topicList := make([]map[string]any, 0, len(topics))
	criteria := make(map[string]string, len(topics)+1)
	criteria["none"] = "Event does not clearly belong to any of these open topics"
	for _, t := range topics {
		candMap[t.ID] = t
		msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 4)
		var recent []map[string]string
		var excerptParts []string
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			txt := truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 160)
			if txt == "" {
				continue
			}
			recent = append(recent, map[string]string{"role": m.Role, "text": txt})
			excerptParts = append(excerptParts, txt)
		}
		if len(recent) > 3 {
			recent = recent[len(recent)-3:]
		}
		cleanSummary := stripUntrustedEventFence(t.Summary)
		entry := map[string]any{
			"id":         t.ID,
			"channel_id": t.ChannelID,
			"slug":       t.Slug,
			"title":      t.Title,
			"summary":    truncateText(cmp.Or(cleanSummary, t.Title), 180),
			"needs_user": t.NeedsUser,
			"updated_at": t.UpdatedAt,
		}
		if len(t.ActiveSessions) > 0 {
			entry["active_sessions"] = t.ActiveSessions
		}
		if len(recent) > 0 {
			entry["recent_turns"] = recent
		}
		topicList = append(topicList, entry)
		snippet := cmp.Or(cleanSummary, strings.Join(excerptParts, " | "), t.Title)
		criteria[t.ID] = fmt.Sprintf("#%s $%s (%s): %s", t.ChannelID, t.Slug, t.Title, truncateText(snippet, 200))
	}
	return candMap, topicList, criteria
}

func buildMatchedTopicQuestion(criteria map[string]string) DecisionQuestion {
	return DecisionQuestion{
		ID:   "matched_topic",
		Type: "choice",
		Instructions: "Does this event belong to one of the open_topics (across any channel)? " +
			"Prefer matching an existing open topic when the event shares the same repo, service, PR, incident window, session, or Slack thread to avoid duplicate alert topics; otherwise pick none.",
		Criteria: criteria,
	}
}

func selectMatchedOpenTopic(ans DecisionAnswer, candMap map[string]Topic) (Topic, float64, bool) {
	chosen := strings.TrimSpace(ans.Value)
	if chosen == "" || strings.EqualFold(chosen, "none") {
		return Topic{}, 0, false
	}
	top, exists := candMap[chosen]
	if !exists {
		return Topic{}, 0, false
	}
	pChosen := ans.Prob(chosen)
	pNone := ans.Prob("none")
	if pChosen < eventTopicMatchMinProb || pNone >= eventTopicNoneMaxProb {
		return Topic{}, pChosen, false
	}
	return top, pChosen, true
}

func (e *Engine) findBoundTopicForEvent(ev events.Event) (*Topic, bool) {
	if tid := strings.TrimSpace(strVal(ev.Payload["topic_id"])); tid != "" {
		if top, err := e.store.GetTopic(tid); err == nil && top != nil && top.Status == TopicStatusOngoing {
			if ch, cErr := e.store.GetChannel(top.ChannelID); cErr == nil && ch != nil && ch.ContextEpoch == top.ContextEpoch {
				return top, true
			}
		}
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if strings.HasPrefix(evType, "agent.") {
		if top, ok := e.findBoundAgentTopic(ev); ok {
			return top, true
		}
	}
	if b, ok := extractConversationBindingFromEvent(ev); ok {
		if top, found := e.findBoundConversationTopic(ev, b); found {
			return top, true
		}
	}
	if ob, ok := extractOpsBindingFromEvent(ev); ok && ob.Provider != "agent" {
		if matches, err := e.store.FindOngoingTopicsByBinding(ob.Provider, ob.Subject); err == nil && len(matches) > 0 {
			top := matches[0]
			return &top, true
		}
	}
	return nil, false
}

func (e *Engine) findBoundAgentTopic(ev events.Event) (*Topic, bool) {
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	dev := strings.TrimSpace(strVal(ev.Payload["device"]))
	name := strings.TrimSpace(strVal(ev.Payload["name"]))
	refs := []string{sid}
	if dev != "" && name != "" {
		refs = append(refs, dev+"/"+name)
	}
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		if matches, err := e.store.FindOngoingTopicsBySession(ref); err == nil && len(matches) > 0 {
			top := matches[0]
			return &top, true
		}
	}
	return nil, false
}

func (e *Engine) findBoundConversationTopic(ev events.Event, b TopicBinding) (*Topic, bool) {
	matches, err := e.store.FindOngoingTopicsByConversation(b.Provider, b.Account, b.ChannelID, b.ThreadTS, b.LastTS)
	if err != nil || len(matches) == 0 {
		return nil, false
	}
	conv, _ := extractConversationPayload(ev)
	for _, m := range matches {
		isExact := (b.ThreadTS != "" && (m.ThreadTS == b.ThreadTS || m.RootTS == b.ThreadTS)) ||
			(b.LastTS != "" && (m.RootTS == b.LastTS || (m.ThreadTS != "" && m.ThreadTS == b.LastTS)))
		if isExact || conv.IsDM || b.ChannelType == "im" || b.ChannelType == "mpim" {
			if top, tErr := e.store.GetTopic(m.TopicID); tErr == nil && top != nil && top.Status == TopicStatusOngoing {
				return top, true
			}
		}
	}
	return nil, false
}

func (e *Engine) findBoundTopicForBatch(batch []events.Event) (*Topic, bool) {
	if e == nil || e.store == nil {
		return nil, false
	}
	for _, ev := range batch {
		if top, ok := e.findBoundTopicForEvent(ev); ok {
			return top, true
		}
	}
	return nil, false
}

func (e *Engine) bindBatchTopicsAndSessions(topicID string, batch []events.Event) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" || len(batch) == 0 {
		return
	}
	bindings := extractConversationBindingsFromEvents(batch)
	opsBindings := extractOpsBindingsFromEvents(batch)
	if len(bindings) > 0 {
		e.bindTopicConversationContexts(topicID, bindings)
	}
	if len(opsBindings) > 0 {
		e.bindTopicOpsContexts(topicID, opsBindings)
	}
}

func (e *Engine) applyEventTopicResolution(ctx context.Context, top Topic, note string) {
	if e == nil || e.store == nil {
		return
	}
	bindings, _ := e.store.ListTopicBindings(top.ID)
	hasWaiting := false
	for _, b := range bindings {
		if b.Provider == "agent" && b.ChannelType == "waiting" {
			hasWaiting = true
			break
		}
	}
	if isOpsChannel(top.ChannelID) || hasWaiting {
		_ = e.resolveOpsTopic(ctx, top, true, note)
		return
	}
	if top.NeedsUser {
		_ = e.resolveOpsTopic(ctx, top, false, note)
		return
	}
	e.appendSilentTopicNote(top, "event_resolution", note)
}

func formatBatchEventSummaries(batch []events.Event) []map[string]any {
	summaries := make([]map[string]any, 0, min(len(batch), 25))
	for _, ev := range batch[:min(len(batch), 25)] {
		item := map[string]any{
			"type":     ev.Type,
			"severity": ev.Severity,
			"source":   ev.Source,
			"subject":  ev.Subject,
			"title":    ev.Title,
			"summary":  truncateText(ev.Summary, 180),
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
		for _, k := range []string{"session_id", "name", "repo", "branch", "old_state", "new_state", "git_diff_stat", "last_assistant"} {
			if v := strings.TrimSpace(strVal(ev.Payload[k])); v != "" {
				limit := 160
				if k == "last_assistant" {
					limit = 240
				}
				item[k] = truncateText(v, limit)
			}
		}
		summaries = append(summaries, item)
	}
	return summaries
}

func formatSingleEventContextLine(ev events.Event) string {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if strings.HasPrefix(evType, "agent.") {
		label := cmp.Or(strVal(ev.Payload["name"]), strVal(ev.Payload["session_id"]), ev.Subject, "session")
		if !eventOriginTrusted(ev) {
			label = cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject, "session")
		}
		state := cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]), "updated")
		loc := ""
		if repo := strings.TrimSpace(strVal(ev.Payload["repo"])); repo != "" {
			loc = " [" + repo
			if branch := strings.TrimSpace(strVal(ev.Payload["branch"])); branch != "" {
				loc += "@" + branch
			}
			loc += "]"
		}
		excerpt := cmp.Or(strVal(ev.Payload["last_assistant"]), strVal(ev.Payload["summary"]), ev.Summary)
		excerpt = truncateText(strings.Join(strings.Fields(excerpt), " "), 220)
		line := fmt.Sprintf("- `%s` -> `%s`%s", label, state, loc)
		if diff := strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])); diff != "" {
			line += fmt.Sprintf(" (`%s`)", truncateText(diff, 80))
		}
		if excerpt != "" {
			line += ": " + excerpt
		}
		return line
	}
	headline := truncateText(cmp.Or(ev.Title, ev.Type), 120)
	summary := truncateText(strings.Join(strings.Fields(ev.Summary), " "), 180)
	if summary != "" && summary != headline {
		return fmt.Sprintf("- `%s` (%s): %s — %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline, summary)
	}
	return fmt.Sprintf("- `%s` (%s): %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline)
}

func formatEventContextNote(batch []events.Event, ruleTitle string) string {
	if len(batch) == 0 {
		return ""
	}
	header := "**Matched Event Update**\n"
	if ruleTitle != "" {
		header = fmt.Sprintf("**Event Context** _(rule: %s)_\n", ruleTitle)
	}
	var lines strings.Builder
	for _, ev := range batch[:min(len(batch), 4)] {
		lines.WriteString(formatSingleEventContextLine(ev))
		lines.WriteByte('\n')
	}
	return header + strings.TrimSpace(lines.String())
}

func formatEventResolveNote(batch []events.Event, ruleTitle string) string {
	if len(batch) == 0 {
		return "Auto-resolved from matched event."
	}
	last := batch[len(batch)-1]
	label := cmp.Or(strVal(last.Payload["name"]), last.Subject, last.Title, last.Type)
	if strings.HasPrefix(strings.ToLower(last.Type), "agent.") && !eventOriginTrusted(last) {
		label = cmp.Or(strVal(last.Payload["session_id"]), last.Subject, last.Type)
	}
	body := fmt.Sprintf("`%s` (`%s`): %s", last.Type, label, truncateText(cmp.Or(last.Summary, last.Title, "completed"), 160))
	header := "Auto-resolved from matched event"
	if ruleTitle != "" {
		header += fmt.Sprintf(" _(rule: %s)_", ruleTitle)
	}
	return header + ": " + body
}

func (e *Engine) prepareTriageTopicState(cfg EventsConfig, batch []events.Event, state map[string]any) (*Topic, map[string]Topic, map[string]string) {
	if boundTop, hasBound := e.findBoundTopicForBatch(batch); hasBound {
		state["bound_topic"] = map[string]any{
			"id":         boundTop.ID,
			"channel_id": boundTop.ChannelID,
			"slug":       boundTop.Slug,
			"title":      boundTop.Title,
			"needs_user": boundTop.NeedsUser,
		}
		return boundTop, nil, nil
	}
	candMap, openTopics, criteria := e.loadCandidateOpenTopics(10, explicitBatchTargetChannel(cfg, batch))
	if len(openTopics) > 0 {
		state["open_topics"] = openTopics
	}
	return nil, candMap, criteria
}

func normalizeBatchTriageDecision(res *batchTriageResult, batch []events.Event) {
	if (res.Decision == "attach_context" || res.Decision == "resolve") && res.MatchedTopicID == "" {
		switch {
		case batchIsOnlyInfoAgentCompletions(batch):
			res.Decision = "fyi"
		case batchHasErrorSeverity(batch):
			res.Decision = "quiet_prep"
		default:
			res.Decision = "fyi"
		}
	}
	if batchIsOnlyInfoAgentCompletions(batch) && res.MatchedTopicID == "" && res.Decision != "escalate" && res.Decision != "sleep" {
		res.Decision = "fyi"
	}
}

func (e *Engine) triageEventBatchWithSystem1(ctx context.Context, batch []events.Event, salience float64) batchTriageResult {
	cfg := e.Config()
	defaultTarget := batchTargetChannelWithConfig(cfg.Events, batch)
	res := batchTriageResult{Decision: "sleep", TargetChannel: defaultTarget}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		if batchHasErrorSeverity(batch) {
			res.Decision = "quiet_prep"
		}
		return res
	}

	pCfg := normalizeEventProactiveConfig(e.Config().Events.Proactive)
	state := map[string]any{
		"event_count":       len(batch),
		"total_salience":    salience,
		"events":            formatBatchEventSummaries(batch),
		"active_topic_refs": e.activeTopicHints(),
	}
	if pCfg.TriageNotes != "" {
		state["triage_notes"] = pCfg.TriageNotes
	}
	if prefs := e.loadLearnedStreamPrefs(); prefs != "" {
		state["learned_prefs"] = prefs
	}

	boundTop, candMap, criteria := e.prepareTriageTopicState(cfg.Events, batch, state)
	if boundTop != nil {
		res.MatchedTopicID = boundTop.ID
		res.MatchedTopicChannelID = boundTop.ChannelID
		res.MatchProb = 1.0
	}

	questions := []DecisionQuestion{{
		ID:   "action",
		Type: "choice",
		Instructions: "Triage this batch of inbound events for the user's proactive assistant (honoring triage_notes if present). Pick one: " +
			"sleep (ignore until scheduled briefing), " +
			"attach_context (append a silent context note to matched_topic with 0 LLM tokens; best for routine agent completions or progress updates), " +
			"resolve (clear needs_user or close matched_topic as done with 0 LLM tokens when this completes awaited work), " +
			"quiet_prep (run read-only investigation silently on the target topic with no alert), " +
			"fyi (record into the Event Digest without waking chat or pinging Discord), " +
			"suggest (do safe read-only prep then propose 1-tap next actions), or escalate (urgent human attention needed).",
		Criteria: map[string]string{
			"sleep":          "Low-signal routine noise, unrelated local agent sessions, or Slack DMs/mentions already resolved in the same batch",
			"attach_context": "Routine session completion or progress update relevant to an open topic that does not need an immediate reply or ping",
			"resolve":        "Event clearly finishes or resolves the work an open topic was waiting on",
			"quiet_prep":     "Worth silently inspecting logs/diffs/PR context on the target topic so findings are ready if the user asks",
			"fyi":            "Informational update worth batching into the Event Digest with no chat wakeup or Discord ping",
			"suggest":        "Actionable item for the user (review request, changes requested, unresolved Slack mention/DM, failed CI, or agent completion needing next step)",
			"escalate":       "Urgent incident, repeated failures, or time-sensitive blocker requiring an immediate alert",
		},
	}}
	if boundTop == nil && len(criteria) > 1 {
		questions = append(questions, buildMatchedTopicQuestion(criteria))
	}

	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.proactive_gate",
	})
	ans, err := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if err != nil {
		if batchHasErrorSeverity(batch) {
			res.Decision = "quiet_prep"
		}
		return res
	}
	if boundTop == nil && len(candMap) > 0 {
		if mt, ok := ans["matched_topic"]; ok {
			if top, prob, matched := selectMatchedOpenTopic(mt, candMap); matched {
				res.MatchedTopicID = top.ID
				res.MatchedTopicChannelID = top.ChannelID
				res.MatchProb = prob
			}
		}
	}

	switch strings.ToLower(strings.TrimSpace(ans["action"].Value)) {
	case "sleep", "attach_context", "resolve", "quiet_prep", "fyi", "suggest", "escalate":
		res.Decision = strings.ToLower(strings.TrimSpace(ans["action"].Value))
	default:
		if batchHasErrorSeverity(batch) {
			res.Decision = "quiet_prep"
		} else {
			res.Decision = "fyi"
		}
	}
	normalizeBatchTriageDecision(&res, batch)
	return res
}

func (e *Engine) activeTopicHints() []string {
	var hints []string
	if e == nil || e.store == nil {
		return nil
	}
	channels, err := e.store.ListChannels()
	if err != nil {
		return nil
	}
	for _, ch := range channels {
		if ch.ID == "events" || ch.ID == "briefing" {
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

func (e *Engine) tryExecuteSilentBatchTopicAction(ctx context.Context, chID, topicID, decision string, batch []events.Event, salience float64, ids []int64) bool {
	if topicID == "" {
		return false
	}
	top, tErr := e.store.GetTopic(topicID)
	if tErr != nil || top == nil {
		return false
	}
	if decision == "attach_context" {
		e.appendSilentTopicNote(*top, "event_context", formatEventContextNote(batch, ""))
	} else {
		e.applyEventTopicResolution(ctx, *top, formatEventResolveNote(batch, ""))
	}
	e.markEventsHandled(ids...)
	e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
		"decision":    decision,
		"event_count": len(batch),
		"salience":    salience,
	}})
	return true
}

func (e *Engine) resolveBatchTargetChannelAndTopic(batch []events.Event, res batchTriageResult) (string, string) {
	chID := cmp.Or(res.MatchedTopicChannelID, res.TargetChannel, "general")
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, _ = e.store.GetChannel(chID)
	}
	var topicID string
	if ch != nil && res.MatchedTopicID != "" {
		topicID = e.resumeTopicByID(*ch, res.MatchedTopicID)
	}
	if ch != nil && topicID == "" {
		for _, ev := range batch {
			if tid := e.resolveEventTopicID(*ch, ev); tid != "" {
				topicID = tid
				break
			}
		}
	}
	return chID, topicID
}

func batchEventIDs(batch []events.Event) []int64 {
	ids := make([]int64, 0, len(batch))
	for _, ev := range batch {
		if ev.ID > 0 {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

func (e *Engine) recordBatchToUnreadDigest(ctx context.Context, chID, reason string, batch []events.Event) {
	if e == nil || len(batch) == 0 {
		return
	}
	subj := cmp.Or(strings.TrimSpace(batch[len(batch)-1].Subject), batch[len(batch)-1].Type)
	_ = e.recordUnreadDigest(ctx, chID, subj, "", "", reason, batch, "")
}

func (e *Engine) resolveOngoingBatchTargetTopic(res batchTriageResult) (string, string) {
	tid := strings.TrimSpace(res.MatchedTopicID)
	if tid == "" || e == nil || e.store == nil {
		return "", ""
	}
	top, err := e.store.GetTopic(tid)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return "", ""
	}
	ch, err := e.store.GetChannel(top.ChannelID)
	if err != nil || ch == nil || ch.ContextEpoch != top.ContextEpoch {
		return "", ""
	}
	return ch.ID, top.ID
}

func (e *Engine) resolveBatchDigestChannel(res batchTriageResult) string {
	chID := cmp.Or(strings.TrimSpace(res.MatchedTopicChannelID), strings.TrimSpace(res.TargetChannel), "general")
	if e != nil && e.store != nil {
		if ch, err := e.store.GetChannel(chID); err != nil || ch == nil {
			return "general"
		}
	}
	return chID
}

func buildEventTopicTitle(batch []events.Event) string {
	if len(batch) == 0 {
		return "Event Update"
	}
	ev := batch[len(batch)-1]
	raw := cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Type))
	clean := strings.Join(strings.Fields(stripUntrustedEventFence(raw)), " ")
	if clean == "" {
		return "Event Update"
	}
	if len([]rune(clean)) > 64 {
		clean = strings.TrimRight(trimRunesAtWord(clean, 64, 14), ".,:;!?- ") + "…"
	}
	return clean
}

func buildEventTopicSummary(batch []events.Event) string {
	if len(batch) == 0 {
		return ""
	}
	ev := batch[len(batch)-1]
	raw := cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Type))
	clean := strings.Join(strings.Fields(stripUntrustedEventFence(raw)), " ")
	return truncateText(clean, 160)
}

func (e *Engine) executeBatchTriage(ctx context.Context, cfg EventsConfig, batch []events.Event, salience float64, res batchTriageResult, now time.Time) {
	decision := res.Decision
	ids := batchEventIDs(batch)
	if decision == "sleep" {
		if len(batch) > 0 {
			chID := e.resolveBatchDigestChannel(res)
			_ = e.recordNoiseDigest(chID, "triage_sleep", batch, now)
			e.markEventsHandled(ids...)
		}
		return
	}
	if decision == "escalate" && !e.allowGeneralPing(cfg.Proactive.MaxGeneralPingsHour, now) {
		decision = "suggest"
	}

	if decision == "fyi" && len(batch) > 0 {
		chID := e.resolveBatchDigestChannel(res)
		e.recordBatchToUnreadDigest(ctx, chID, "triage_fyi", batch)
		e.markEventsHandled(ids...)
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, Data: map[string]any{
			"decision":    "digest",
			"event_count": len(batch),
			"salience":    salience,
		}})
		return
	}

	if decision == "attach_context" || decision == "resolve" {
		chID, topicID := e.resolveOngoingBatchTargetTopic(res)
		if topicID != "" {
			e.bindBatchTopicsAndSessions(topicID, batch)
			if e.tryExecuteSilentBatchTopicAction(ctx, chID, topicID, decision, batch, salience, ids) {
				_ = e.recordSilentActionDigest(chID, topicID, "batch_"+decision, batch)
				e.appendSystemChannelNotice("events", "event:stream",
					fmt.Sprintf("[STREAM] batch (%d event(s), salience %.1f) -> %s (#%s)", len(batch), salience, decision, chID))
				return
			}
		}
		if len(batch) > 0 {
			chID = e.resolveBatchDigestChannel(res)
			e.recordBatchToUnreadDigest(ctx, chID, "batch_fyi_fallback", batch)
			e.markEventsHandled(ids...)
			e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, Data: map[string]any{
				"decision":    "digest",
				"event_count": len(batch),
				"salience":    salience,
			}})
		}
		return
	}

	chID, topicID := e.resolveBatchTargetChannelAndTopic(batch, res)
	bindings := extractConversationBindingsFromEvents(batch)
	opsBindings := extractOpsBindingsFromEvents(batch)
	e.bindBatchTopicsAndSessions(topicID, batch)

	trusted := e.isBatchTrusted(batch)
	prompt := buildBatchInboxPromptWithTrust(batch, salience, decision, chID, trusted)
	dedupe := fmt.Sprintf("evbatch:%d:%d", maxEventID(batch), now.UTC().UnixNano())
	payload := map[string]any{
		"event_count":   len(batch),
		"decision":      decision,
		"prompt":        prompt,
		"topic_title":   buildEventTopicTitle(batch),
		"topic_summary": buildEventTopicSummary(batch),
	}
	e.setBatchPayloadEventTrust(payload, trusted, batch)
	if len(bindings) > 0 {
		payload["conversation_bindings"] = bindings
	}
	if len(opsBindings) > 0 {
		payload["ops_bindings"] = opsBindings
	}
	if inboxEv, ins, qErr := e.store.EnqueueInboxTopic(chID, topicID, "event_batch", dedupe, payload, ""); qErr == nil && ins {
		_ = e.recordEscalatedDigest(chID, topicID, inboxEv.ID, "batch_"+decision, batch)
		e.markEventsHandled(ids...)
		e.appendSystemChannelNotice("events", "event:stream",
			fmt.Sprintf("[STREAM] batch (%d event(s), salience %.1f) -> %s (#%s)", len(batch), salience, decision, chID))
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: map[string]any{
			"decision":    decision,
			"event_count": len(batch),
			"salience":    salience,
		}})
		e.notify()
	}
}

func buildBatchInboxPromptWithTrust(batch []events.Event, salience float64, decision, channelID string, trusted bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Proactive Event Batch (%d events, salience %.1f, triage=%s):\n", len(batch), salience, decision)
	summaryLines := formatBatchSummaryLines(batch)
	if !trusted {
		summaryLines = wrapUntrustedEventData(summaryLines)
	}
	b.WriteString(summaryLines)
	b.WriteString("\n")
	switch decision {
	case "quiet_prep":
		fmt.Fprintf(&b, "\nRun minimal read-only investigation tools (1-2 targeted calls max, no exploratory loops) to gather context and root cause without asking permission. Summarize in #%s using a 1-line headline (<=80 chars) + <=3 short bullets, or reply `NO_REPLY` if nothing needs follow-up. Do NOT call `escalate_to_general` unless you uncover an urgent blocker.", channelID)
	case "fyi":
		fmt.Fprintf(&b, "\nWrite a concise 1-line FYI summary in #%s (<=120 chars). Do NOT call `render_card`, `render_a2ui`, or `escalate_to_general`.", channelID)
	case "escalate":
		fmt.Fprintf(&b, "\nInvestigate immediately with read-only tools, then report root cause and fix in #%s using a 1-line headline (<=80 chars) + <=3 short bullets. Call `render_a2ui` (for structured incident/status triage + action buttons) or `render_card` (`choices`) as a tool (never fenced JSON in text) for follow-up actions plus `Snooze 4h` and `Mute similar` (handled with `fleet_events_mute`).", channelID)
	default:
		hasUnmappedReaction := false
		for _, ev := range batch {
			if conv, ok := extractConversationPayload(ev); ok && conv.Unmapped {
				hasUnmappedReaction = true
				break
			}
		}
		if hasUnmappedReaction {
			fmt.Fprintf(&b, "\nA user reacted in an unconfigured visible channel or with an unmapped emoji. Present a 1-line headline (<=80 chars) + <=3 short bullets in #%s, and call `render_card` (`choices`) offering to either configure routing for this channel/emoji (using the plugin's `set_channel_mapping` / `set_emoji_mapping` MCP tools) or read/investigate the message once (plus `Snooze 4h` and `Mute similar`).", channelID)
		} else {
			fmt.Fprintf(&b, "\nComplete brief read-only checks first (1-2 targeted calls max, no exploratory loops; use the conversation read tool for messaging events). If the item is already resolved or answered, call `topic_resolve(status=\"done\", reason=\"...\")` and give a 1-line summary. Otherwise present a 1-line headline (<=80 chars) + <=3 short bullets in #%s and call `render_a2ui` or `render_card` (`choices`) as a tool (never fenced JSON in text) with concrete next actions plus `Snooze 4h` and `Mute similar` (handled with `fleet_events_mute`).", channelID)
		}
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
	patKey := streamPatternKey("", rule.Pattern, "", "", cmp.Or(rule.Subject, rule.Actor))
	_ = e.store.RecordStreamFeedback(patKey, "", rule.Pattern, "mute", "", rule.Reason, now.Format(time.RFC3339))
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

func explicitBatchTargetChannel(cfg EventsConfig, batch []events.Event) string {
	for _, ev := range batch {
		if ch := explicitEventTargetChannel(cfg, ev); ch != "" {
			return ch
		}
	}
	return ""
}

func batchTargetChannelWithConfig(cfg EventsConfig, batch []events.Event) string {
	if ch := explicitBatchTargetChannel(cfg, batch); ch != "" {
		return ch
	}
	return "general"
}

func batchHasErrorSeverity(batch []events.Event) bool {
	for _, ev := range batch {
		if ev.Severity == "error" {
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
