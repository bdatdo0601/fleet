package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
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
	evType := normalizeGitHubEventType(ev.Type)
	subj := strings.TrimSpace(ev.Subject)
	switch {
	case evType == "agent.transition" || evType == "agent.watch" || evType == "agent.handoff" || evType == "agent.waiting_dwell":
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

func (e *Engine) applyAgentTransitionStateForOps(_ context.Context, sid, source, newState string) bool {
	if newState == "waiting_permission" || newState == "waiting_question" {
		e.clearAttentionSessionAck(sid)
		return false
	}
	if source == "assistant_sweep" {
		return false
	}
	switch newState {
	case "waiting_process":
		return false
	case "working", "idle", "closed":
		return true
	default:
		return false
	}
}

func (e *Engine) reconcileOpsTopicOnResolutionEvent(ctx context.Context, ev events.Event) bool {
	if e == nil || e.store == nil {
		return false
	}
	evType := normalizeGitHubEventType(ev.Type)
	subj := strings.TrimSpace(ev.Subject)
	if subj == "" && evType != "infra.device_recovered" {
		return false
	}
	var provider, note string
	var lookupSubjs []string
	switch evType {
	case "github.ci.succeeded":
		provider = "github"
		note = fmt.Sprintf("Auto-resolved: CI passed for `%s`.", subj)
		lookupSubjs = []string{subj}
	case "github.pr.merged", "github.pr.closed":
		provider = "github"
		note = fmt.Sprintf("Auto-resolved: `%s` (%s).", subj, evType)
		lookupSubjs = []string{subj}
	case "github.issue.closed":
		provider = "github"
		note = fmt.Sprintf("Auto-resolved: issue `%s` closed.", subj)
		lookupSubjs = []string{subj}
	case "infra.device_recovered":
		provider = "infra"
		dev := extractInfraDeviceName(ev)
		label := cmp.Or(subj, "device:"+dev)
		note = fmt.Sprintf("Auto-resolved: `%s` recovered.", label)
		if subj != "" {
			lookupSubjs = appendUniqueString(lookupSubjs, subj)
		}
		if dev != "" {
			lookupSubjs = appendUniqueString(lookupSubjs, "device:"+dev)
			lookupSubjs = appendUniqueString(lookupSubjs, dev)
		}
	default:
		return false
	}
	seenTopics := make(map[string]bool)
	for _, ls := range lookupSubjs {
		matches, err := e.store.FindOngoingTopicsByBinding(provider, ls)
		if err != nil {
			continue
		}
		for _, top := range matches {
			if top.Status == TopicStatusOngoing && !seenTopics[top.ID] {
				seenTopics[top.ID] = true
				e.resolveOpsTopic(ctx, top, true, note)
			}
		}
	}
	if evType == "infra.device_recovered" {
		return e.resolveInfraDeviceBriefings(ctx, ev) > 0
	}
	return false
}

func infraDeviceMatchKeys(ev events.Event) map[string]bool {
	keys := make(map[string]bool)
	add := func(raw string) {
		if clean := strings.ToLower(strings.TrimSpace(raw)); clean != "" {
			keys[clean] = true
		}
	}
	add(ev.Subject)
	if dev := extractInfraDeviceName(ev); dev != "" {
		add(dev)
		add("device:" + dev)
		add("node:" + dev)
		add("infra.device_degraded:device:" + dev)
	}
	return keys
}

func briefingMatchesInfraDevice(b BriefingItem, matchKeys map[string]bool) bool {
	if len(matchKeys) == 0 {
		return false
	}
	isInfra := strings.EqualFold(b.Category, "infra") ||
		strings.HasPrefix(strings.ToLower(b.Subject), "device:") ||
		strings.HasPrefix(strings.ToLower(b.TraceKey), "device:") ||
		strings.HasPrefix(strings.ToLower(b.TraceKey), "infra.device_degraded:")
	if !isInfra {
		return false
	}
	if matchKeys[strings.ToLower(strings.TrimSpace(b.TraceKey))] ||
		matchKeys[strings.ToLower(strings.TrimSpace(b.Subject))] {
		return true
	}
	for _, ek := range b.EntityKeys {
		if matchKeys[strings.ToLower(strings.TrimSpace(ek))] {
			return true
		}
	}
	for _, tr := range b.Tracks {
		if matchKeys[strings.ToLower(strings.TrimSpace(tr.TraceKey))] {
			return true
		}
	}
	return false
}

func (e *Engine) resolveInfraDeviceBriefings(ctx context.Context, ev events.Event) int {
	if e == nil || e.store == nil {
		return 0
	}
	matchKeys := infraDeviceMatchKeys(ev)
	if len(matchKeys) == 0 {
		return 0
	}
	items, err := e.store.ListLiveBriefingItems("")
	if err != nil || len(items) == 0 {
		return 0
	}
	dev := extractInfraDeviceName(ev)
	label := cmp.Or(dev, strings.TrimSpace(ev.Subject), "device")
	statusLine := truncateText(cmp.Or(strings.TrimSpace(ev.Title), fmt.Sprintf("%s health recovered", label)), 160)
	reason := cmp.Or(strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Title), fmt.Sprintf("Device %s health recovered.", label))
	nowISO := formatTimerUTC(e.nowUTC())

	resolvedCount := 0
	for _, b := range items {
		if !briefingMatchesInfraDevice(b, matchKeys) {
			continue
		}
		hasOpenOtherTrack := false
		for _, tr := range b.Tracks {
			isTargetTrack := tr.Kind == "incident" || matchKeys[strings.ToLower(strings.TrimSpace(tr.TraceKey))]
			if isTargetTrack {
				if tr.Status != TrackStatusDone {
					_, _ = e.store.UpsertBriefingTrack(BriefingTrack{
						ID:         tr.ID,
						BriefingID: b.ID,
						TraceKey:   tr.TraceKey,
						Kind:       tr.Kind,
						Label:      tr.Label,
						Status:     TrackStatusDone,
						StatusLine: statusLine,
						SessionID:  tr.SessionID,
						Repo:       tr.Repo,
						Branch:     tr.Branch,
						Trusted:    tr.Trusted,
						UpdatedAt:  nowISO,
					})
				}
				continue
			}
			if tr.Status != TrackStatusDone && tr.Status != TrackStatusFailed {
				hasOpenOtherTrack = true
			}
		}
		if hasOpenOtherTrack {
			if updated, uErr := e.store.UpdateBriefingFromTriage(b.ID, BriefingUpdatePatch{
				ChannelID:    b.ChannelID,
				LiveStatus:   statusLine,
				Facts:        []string{statusLine},
				ReplaceFacts: true,
			}, "", ""); uErr == nil {
				if fresh, fErr := e.store.GetBriefingItem(updated.ID); fErr == nil && fresh != nil {
					updated = *fresh
				}
				e.refreshBriefingSeedMessages(updated.ID)
				e.publishEvent(StreamEvent{
					Type: "briefing_updated",
					Data: map[string]any{"action": "updated", "id": updated.ID, "item": updated},
				})
			}
			continue
		}
		resolved, rErr := e.store.ResolveBriefingItem(b.ID, BriefingStateResolved, "infra_recovered", reason, "")
		if rErr != nil {
			continue
		}
		if fresh, fErr := e.store.GetBriefingItem(resolved.ID); fErr == nil && fresh != nil {
			resolved = *fresh
		}
		resolvedCount++
		e.closeLinkedTopicsForBriefing(ctx, resolved.ID)
		e.refreshBriefingSeedMessages(resolved.ID)
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID:   ev.ID,
			BriefingID:   resolved.ID,
			Stage:        DecisionStageTriage,
			Outcome:      TriageOutcomeResolvedBriefing,
			ActorType:    ActorTypeSystem,
			ActorID:      "infra_recovered",
			Reason:       reason,
			TrustVerdict: TrustVerdictTrusted,
			ChannelID:    resolved.ChannelID,
			CreatedAt:    nowISO,
		})
		e.signalReceiptKeys(receiptKey("briefing", resolved.ID))
		e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": "briefing_closed", "briefing_id": resolved.ID}})
		e.publishEvent(StreamEvent{
			Type: "briefing_updated",
			Data: map[string]any{"action": "resolved", "id": resolved.ID, "item": resolved},
		})
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "id": resolved.ID, "action": "infra_recovered"},
		})
	}
	return resolvedCount
}

func (e *Engine) handleAgentTransitionResolution(ctx context.Context, ev events.Event) {
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	oldState := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["old_state"])))
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	if sid != "" && e.store != nil {
		e.store.ObserveStepOutcomeBySession(sid, "agent.transition", fmt.Sprintf("agent transitioned to %s", cmp.Or(newState, "unknown")))
	}
	if sid == "" || !e.applyAgentTransitionStateForOps(ctx, sid, ev.Source, newState) {
		return
	}
	e.routerMu.Lock()
	e.ensureWaitingAlertedLoadedLocked()
	_, hadAlert := e.waitingAlerted[sid]
	delete(e.waitingAlerted, sid)
	delete(e.waitingWatchAlerted, sid)
	if hadAlert {
		e.persistWaitingAlertedLocked(nowOrNowUTC())
	}
	e.routerMu.Unlock()

	e.cancelStaleAgentRespondApprovals(sid, strings.TrimSpace(strVal(ev.Payload["device"])), strings.TrimSpace(strVal(ev.Payload["name"])))
	label := cmp.Or(strVal(ev.Payload["name"]), sid)

	// Policy & #257: waiting-only agent Briefings resolve ONLY when leaving permission/question into working, or on closed.
	if (newState == "working" && (oldState == "waiting_permission" || oldState == "waiting_question")) || newState == "closed" {
		e.resolveWaitingAgentBriefings(sid, label, newState)
	}

	topics, err := e.store.FindOngoingTopicsBySession(sid)
	if err != nil || len(topics) == 0 {
		return
	}
	changed := false
	for _, top := range topics {
		if !top.NeedsUser {
			continue
		}
		if e.resolveOpsTopic(ctx, top, false, fmt.Sprintf("Auto-cleared attention: agent `%s` transitioned to `%s`.", label, newState)) {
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

func (e *Engine) resolveWaitingAgentBriefings(sid, label, newState string) {
	if e == nil || e.store == nil || sid == "" {
		return
	}
	var candidateIDs []string
	if owner, err := e.store.GetSessionOwner(sid); err == nil && owner != nil && owner.OwnerKind == SessionOwnerKindBriefing {
		candidateIDs = appendUniqueString(candidateIDs, owner.OwnerID)
	}
	if b, err := e.store.FindMatchingActiveBriefing("agent:"+strings.ToLower(sid), "agent", sid); err == nil && b != nil {
		candidateIDs = appendUniqueString(candidateIDs, b.ID)
	}
	resolvedBy := "agent_" + newState
	reason := fmt.Sprintf("Agent %s transitioned to %s.", label, newState)
	for _, bid := range candidateIDs {
		b, err := e.store.GetBriefingItem(bid)
		if err != nil || b == nil || b.Category != "agent" || b.State != BriefingStateNeedsInput {
			continue
		}
		if resolved, rErr := e.store.ResolveBriefingItem(b.ID, BriefingStateResolved, resolvedBy, reason, ""); rErr == nil {
			if newState == "closed" {
				_ = e.DetachSessionOwner(sid)
			}
			e.publishEvent(StreamEvent{
				Type: "briefing_updated",
				Data: map[string]any{"action": "resolved", "id": resolved.ID, "item": resolved},
			})
			e.publishEvent(StreamEvent{
				Type: "attention_updated",
				Data: map[string]any{"kind": "briefing", "id": resolved.ID, "action": resolvedBy},
			})
		}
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
