package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const opsReconcileInterval = 5 * time.Minute

func isOpsChannel(channelID string) bool {
	clean := normalizeChannelIDValue(channelID)
	return clean != "" && clean != "general" && clean != "events" && clean != "briefing"
}

type opsAgentSnapshot struct {
	SessionID string `json:"session_id"`
	Device    string `json:"device"`
	Name      string `json:"name"`
	State     string `json:"state"`
}

func extractOpsBindingFromEvent(ev events.Event) (TopicBinding, bool) {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	subj := strings.TrimSpace(ev.Subject)
	switch {
	case evType == "agent.transition" || evType == "agent.watch" || evType == "agent.handoff":
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), subj))
		if sid == "" {
			return TopicBinding{}, false
		}
		dev := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["device"])))
		st := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
		chType := "session"
		if st == "waiting_permission" || st == "waiting_question" || ev.Source == "assistant_sweep" {
			chType = "waiting"
		}
		return TopicBinding{
			Provider:    "agent",
			Account:     cmp.Or(dev, "default"),
			ChannelID:   sid,
			ChannelType: chType,
			Subject:     sid,
		}, true
	case strings.HasPrefix(evType, "github.ci.") || strings.HasPrefix(evType, "github.check_") || strings.HasPrefix(evType, "github.workflow_"):
		if subj == "" {
			return TopicBinding{}, false
		}
		repo := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["repo"])))
		return TopicBinding{
			Provider:    "github",
			Account:     cmp.Or(repo, "default"),
			ChannelID:   subj,
			ChannelType: "ci",
			Subject:     subj,
		}, true
	case strings.HasPrefix(evType, "github.pr.") || strings.HasPrefix(evType, "github.issue."):
		if subj == "" {
			return TopicBinding{}, false
		}
		repo := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["repo"])))
		chType := "pr"
		if strings.HasPrefix(evType, "github.issue.") {
			chType = "issue"
		}
		return TopicBinding{
			Provider:    "github",
			Account:     cmp.Or(repo, "default"),
			ChannelID:   subj,
			ChannelType: chType,
			Subject:     subj,
		}, true
	case evType == "infra.device_degraded":
		if subj == "" {
			return TopicBinding{}, false
		}
		return TopicBinding{
			Provider:    "infra",
			Account:     "default",
			ChannelID:   subj,
			ChannelType: "device",
			Subject:     subj,
		}, true
	default:
		return TopicBinding{}, false
	}
}

func extractOpsBindingsFromEvents(evs []events.Event) []TopicBinding {
	byKey := make(map[string]TopicBinding)
	var keys []string
	for _, ev := range evs {
		b, ok := extractOpsBindingFromEvent(ev)
		if !ok {
			continue
		}
		k := b.Provider + ":" + strings.ToLower(b.ChannelID)
		if cur, exists := byKey[k]; exists {
			if b.ChannelType == "waiting" || cur.ChannelType == "" {
				cur.ChannelType = cmp.Or(b.ChannelType, cur.ChannelType)
			}
			cur.Account = cmp.Or(cur.Account, b.Account)
			cur.Subject = cmp.Or(cur.Subject, b.Subject)
			byKey[k] = cur
			continue
		}
		byKey[k] = b
		keys = append(keys, k)
	}
	out := make([]TopicBinding, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

func (e *Engine) bindTopicOpsContexts(topicID string, bindings []TopicBinding) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" || len(bindings) == 0 {
		return
	}
	for _, b := range bindings {
		b.TopicID = topicID
		_ = e.store.UpsertTopicBinding(b)
		if b.Provider == "agent" && strings.TrimSpace(b.Subject) != "" {
			e.bindTopicSession(topicID, b.Subject)
		}
	}
}

func (e *Engine) bindTopicOpsContextsFromPayload(topicID string, payload map[string]any) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	if bindings := decodeTopicBindingsFromPayload(payload, "ops_bindings"); len(bindings) > 0 {
		e.bindTopicOpsContexts(topicID, bindings)
	}
}

func (e *Engine) attachEventBindings(topicID string, ev events.Event, payload map[string]any) {
	bindings := extractConversationBindingsFromEvents([]events.Event{ev})
	opsBindings := extractOpsBindingsFromEvents([]events.Event{ev})
	if topicID != "" && len(bindings) > 0 {
		e.bindTopicConversationContexts(topicID, bindings)
	}
	if topicID != "" && len(opsBindings) > 0 {
		e.bindTopicOpsContexts(topicID, opsBindings)
	}
	if len(bindings) > 0 {
		payload["conversation_bindings"] = bindings
	}
	if len(opsBindings) > 0 {
		payload["ops_bindings"] = opsBindings
	}
}

func (e *Engine) cancelPendingBatchSubjectLocked(subject, onlyTypePrefix string) (handledIDs []int64, maxRemovedID int64, ok bool) {
	cleanSubj := strings.TrimSpace(subject)
	if cleanSubj == "" || len(e.pendingBatch) == 0 {
		return nil, 0, false
	}
	kept := make([]pendingBatchItem, 0, len(e.pendingBatch))
	for _, item := range e.pendingBatch {
		bev := item.Event
		matchSubj := strings.EqualFold(strings.TrimSpace(bev.Subject), cleanSubj)
		matchType := onlyTypePrefix == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(bev.Type)), onlyTypePrefix)
		if matchSubj && matchType {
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

func (e *Engine) resolveOpsTopic(ctx context.Context, top Topic, closeDone bool, note string) bool {
	if closeDone {
		done := TopicStatusDone
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{Status: &done}); err != nil {
			return false
		}
	} else {
		cleared := false
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &cleared}); err != nil {
			return false
		}
	}
	e.appendSilentTopicNote(top, "ops_resolution", note)
	return true
}

func (e *Engine) cancelStaleAgentRespondApprovals(sid, dev, name string) {
	aprs, err := e.store.ListActivePendingApprovals(50)
	if err != nil || len(aprs) == 0 {
		return
	}
	devName := ""
	if dev != "" && name != "" {
		devName = dev + "/" + name
	}
	var cancelIDs []string
	for _, apr := range aprs {
		if apr.ToolName != "fleet_respond_agent" {
			continue
		}
		var args map[string]any
		if json.Unmarshal([]byte(apr.ArgsJSON), &args) != nil {
			continue
		}
		target := cmp.Or(strArg(args, "agent_id"), strArg(args, "to"), strArg(args, "session_id"))
		if target == "" {
			continue
		}
		if strings.EqualFold(target, sid) || (devName != "" && strings.EqualFold(target, devName)) {
			cancelIDs = append(cancelIDs, apr.ID)
		}
	}
	if len(cancelIDs) == 0 {
		return
	}
	if cancelled, cErr := e.store.CancelPendingApprovalsByIDs(cancelIDs, "agent session already resolved"); cErr == nil {
		e.cancelPendingApprovals(cancelled, "agent session already resolved")
	}
}

func (e *Engine) applyAgentTransitionStateForOps(sid, source, newState string) bool {
	if newState == "waiting_permission" || newState == "waiting_question" {
		e.markSessionTurnActive(sid)
		e.clearAttentionSessionAck(sid)
		return false
	}
	if source == "assistant_sweep" {
		return false
	}
	switch newState {
	case "working":
		e.markSessionTurnActive(sid)
		e.cancelPendingBatchAgent(sid)
		return true
	case "waiting_process":
		e.cancelPendingBatchAgent(sid)
		return false
	case "idle":
		return true
	case "closed":
		e.clearIdleNotifyState(sid)
		return true
	default:
		return false
	}
}

func (e *Engine) handleAgentTransitionResolution(ctx context.Context, ev events.Event) {
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	if sid == "" || !e.applyAgentTransitionStateForOps(sid, ev.Source, newState) {
		return
	}
	e.routerMu.Lock()
	delete(e.waitingAlerted, sid)
	delete(e.waitingWatchAlerted, sid)
	e.routerMu.Unlock()

	e.cancelStaleAgentRespondApprovals(sid, strings.TrimSpace(strVal(ev.Payload["device"])), strings.TrimSpace(strVal(ev.Payload["name"])))

	topics, err := e.store.FindOngoingTopicsBySession(sid)
	if err != nil || len(topics) == 0 {
		return
	}
	label := cmp.Or(strVal(ev.Payload["name"]), sid)
	changed := false
	for _, top := range topics {
		if !top.NeedsUser {
			continue
		}
		bindings, _ := e.store.ListTopicBindings(top.ID)
		hasWaitingBinding := false
		for _, b := range bindings {
			if b.Provider == "agent" && b.ChannelType == "waiting" {
				hasWaitingBinding = true
				break
			}
		}
		closeDone := hasWaitingBinding || (newState == "closed" && isOpsChannel(top.ChannelID))
		verb := "cleared attention"
		if closeDone {
			verb = "resolved"
		}
		if e.resolveOpsTopic(ctx, top, closeDone, fmt.Sprintf("Auto-%s: agent `%s` transitioned to `%s`.", verb, label, newState)) {
			changed = true
		}
	}
	if changed {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "agent", "session_id": sid, "state": newState},
		})
	}
}

func (e *Engine) isCITopicMatch(top Topic) bool {
	bindings, _ := e.store.ListTopicBindings(top.ID)
	hasCI := false
	hasNonCI := false
	for _, b := range bindings {
		if b.Provider != "github" {
			continue
		}
		if b.ChannelType == "ci" {
			hasCI = true
		} else {
			hasNonCI = true
		}
	}
	return hasCI || (isOpsChannel(top.ChannelID) && !hasNonCI)
}

func (e *Engine) finishOpsRecoveryBatch(ev events.Event, handledIDs []int64, maxRemovedID int64) {
	if ev.ID > 0 {
		handledIDs = append(handledIDs, ev.ID)
		maxRemovedID = max(maxRemovedID, ev.ID)
	}
	e.advanceProactiveCursor(maxRemovedID)
	e.markEventsHandled(handledIDs...)
}

func (e *Engine) handleBindingRecoveryEvent(ctx context.Context, ev events.Event, provider, batchPrefix string, filter func(Topic) bool, note string) bool {
	subj := strings.TrimSpace(ev.Subject)
	if subj == "" {
		return false
	}
	e.routerMu.Lock()
	handledIDs, maxRemovedID, cancelled := e.cancelPendingBatchSubjectLocked(subj, batchPrefix)
	e.routerMu.Unlock()

	resolved := false
	var firstResolvedTop *Topic
	topics, _ := e.store.FindOngoingTopicsByBinding(provider, subj)
	for _, top := range topics {
		if !top.NeedsUser {
			continue
		}
		if filter != nil && !filter(top) {
			continue
		}
		if e.resolveOpsTopic(ctx, top, true, note) {
			resolved = true
			if firstResolvedTop == nil {
				tCopy := top
				firstResolvedTop = &tCopy
			}
		}
	}
	if !cancelled && !resolved {
		return false
	}
	if firstResolvedTop != nil {
		_ = e.recordSilentActionDigest(firstResolvedTop.ChannelID, firstResolvedTop.ID, "ops_auto_resolve", []events.Event{ev})
	} else {
		_ = e.recordNoiseDigest("general", "ops_recovery_cancelled", []events.Event{ev}, time.Now())
	}
	e.finishOpsRecoveryBatch(ev, handledIDs, maxRemovedID)
	return true
}

func (e *Engine) handleIncomingOpsResolutionEvent(ctx context.Context, ev events.Event, now time.Time) bool {
	if e == nil || e.store == nil {
		return false
	}
	_ = now
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	subj := strings.TrimSpace(ev.Subject)
	switch evType {
	case "agent.transition":
		e.handleAgentTransitionResolution(ctx, ev)
		return false
	case "github.ci.succeeded":
		note := fmt.Sprintf("Auto-resolved: CI succeeded on `%s` (%s).", subj, cmp.Or(ev.Title, "CI passed"))
		return e.handleBindingRecoveryEvent(ctx, ev, "github", "github.ci.failed", e.isCITopicMatch, note)
	case "github.pr.merged", "github.pr.closed", "github.issue.closed":
		note := fmt.Sprintf("Auto-resolved: %s.", cmp.Or(ev.Title, evType))
		return e.handleBindingRecoveryEvent(ctx, ev, "github", "github.", nil, note)
	case "infra.device_recovered":
		note := fmt.Sprintf("Auto-resolved: %s.", cmp.Or(ev.Title, subj+" recovered"))
		return e.handleBindingRecoveryEvent(ctx, ev, "infra", "infra.device_degraded", nil, note)
	default:
		return false
	}
}

func (e *Engine) lookupOpsAgentStates() (map[string]string, bool) {
	if e == nil || e.deps == nil {
		return nil, false
	}
	raw, err := e.deps.ListAgents("", "", "", "", true)
	if err != nil || raw == nil {
		return nil, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	var snaps []opsAgentSnapshot
	if json.Unmarshal(b, &snaps) != nil {
		return nil, false
	}
	states := make(map[string]string, len(snaps)*2)
	for _, s := range snaps {
		st := strings.ToLower(strings.TrimSpace(s.State))
		if sid := strings.ToLower(strings.TrimSpace(s.SessionID)); sid != "" {
			states[sid] = st
		}
		if s.Device != "" && s.Name != "" {
			key := strings.ToLower(strings.TrimSpace(s.Device + "/" + s.Name))
			if _, exists := states[key]; !exists {
				states[key] = st
			}
		}
	}
	return states, true
}

func (e *Engine) resolveAgentTopicRefs(top Topic) (refs []string, isWaitingOps bool) {
	bindings, _ := e.store.ListTopicBindings(top.ID)
	hasConversation := false
	hasNonAgent := false
	for _, b := range bindings {
		switch b.Provider {
		case "agent":
			if ref := strings.TrimSpace(cmp.Or(b.Subject, b.ChannelID)); ref != "" {
				refs = appendUniqueString(refs, ref)
			}
			if b.ChannelType == "waiting" {
				isWaitingOps = true
			}
		case "github", "infra":
			hasNonAgent = true
		default:
			if b.ChannelID != "" {
				hasConversation = true
			} else {
				hasNonAgent = true
			}
		}
	}
	if len(refs) == 0 && !hasConversation && !hasNonAgent && isOpsChannel(top.ChannelID) {
		for _, ref := range top.ActiveSessions {
			if clean := strings.TrimSpace(ref); clean != "" {
				refs = appendUniqueString(refs, clean)
			}
		}
		if len(refs) > 0 {
			isWaitingOps = true
		}
	}
	return refs, isWaitingOps && len(refs) > 0
}

func (e *Engine) reconcileOpenOpsTopics(ctx context.Context, topics []Topic) []Topic {
	if e == nil || e.store == nil || len(topics) == 0 {
		return topics
	}
	remaining := e.reconcileOpenConversationTopics(ctx, topics)
	if len(remaining) == 0 || e.deps == nil {
		return remaining
	}

	var agentStates map[string]string
	var agentLoaded bool
	kept := make([]Topic, 0, len(remaining))
	for _, top := range remaining {
		refs, isWaitingOps := e.resolveAgentTopicRefs(top)
		if !isWaitingOps {
			kept = append(kept, top)
			continue
		}
		if !agentLoaded {
			var ok bool
			agentStates, ok = e.lookupOpsAgentStates()
			agentLoaded = true
			if !ok {
				kept = append(kept, top)
				continue
			}
		}
		if agentStates == nil {
			kept = append(kept, top)
			continue
		}
		stillWaiting := false
		for _, ref := range refs {
			st := agentStates[strings.ToLower(ref)]
			if st == "waiting_permission" || st == "waiting_question" {
				stillWaiting = true
				break
			}
		}
		if stillWaiting {
			kept = append(kept, top)
			continue
		}
		if !e.resolveOpsTopic(ctx, top, true, "Auto-resolved: watched agent session is no longer waiting.") {
			kept = append(kept, top)
		}
	}
	return kept
}

func (e *Engine) reconcileOpenOpsTopicsForLifecycle(ctx context.Context, now time.Time, force bool) int {
	if e == nil || e.store == nil {
		return 0
	}
	e.routerMu.Lock()
	if !force && !e.lastOpsReconcileAt.IsZero() && now.Sub(e.lastOpsReconcileAt) < opsReconcileInterval {
		e.routerMu.Unlock()
		return 0
	}
	e.lastOpsReconcileAt = now
	e.routerMu.Unlock()

	openOps, err := e.store.ListNeedsUserTopics("", 20)
	if err != nil || len(openOps) == 0 {
		return 0
	}
	kept := e.reconcileOpenOpsTopics(ctx, openOps)
	return max(len(openOps)-len(kept), 0)
}

func (e *Engine) findOngoingTopicByOpsSubject(ch Channel, ev events.Event) string {
	subj := strings.TrimSpace(ev.Subject)
	if subj == "" {
		return ""
	}
	var provider string
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	switch {
	case strings.HasPrefix(evType, "github."):
		provider = "github"
	case evType == "agent.transition" || evType == "agent.watch" || evType == "agent.handoff":
		provider = "agent"
	case strings.HasPrefix(evType, "infra."):
		provider = "infra"
	default:
		return ""
	}
	var matches []Topic
	var err error
	if provider == "agent" {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), subj))
		matches, err = e.store.FindOngoingTopicsBySession(sid)
	} else {
		matches, err = e.store.FindOngoingTopicsByBinding(provider, subj)
	}
	if err != nil {
		return ""
	}
	for _, m := range matches {
		if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
			return e.resumeTopicByID(ch, m.ID)
		}
	}
	return ""
}

func shouldReuseOpsTopic(ev events.Event) bool {
	return !slices.Contains([]string{"github.push", "github.ping"}, strings.ToLower(strings.TrimSpace(ev.Type)))
}
