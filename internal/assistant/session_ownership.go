package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
)

func (e *Engine) publishSessionOwnershipChange(channelID, topicID, briefingID, sessionID, action string) {
	if e == nil {
		return
	}
	e.publishEvent(StreamEvent{
		Type:      "session_owners_updated",
		ChannelID: channelID,
		TopicID:   topicID,
		Data: map[string]any{
			"action":      action,
			"session_id":  sessionID,
			"topic_id":    topicID,
			"briefing_id": briefingID,
		},
	})
	if topicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: channelID, TopicID: topicID})
	}
	if briefingID != "" {
		e.publishEvent(StreamEvent{Type: "briefing_updated", ChannelID: channelID, TopicID: topicID, Data: map[string]any{"action": "sessions_changed", "id": briefingID}})
	}
}

// AttachSessionToTopic assigns sessionID exclusively to an ongoing Topic.
func (e *Engine) AttachSessionToTopic(sessionID, topicID, attachedBy string, explicitWatch bool) error {
	cleanSID := strings.TrimSpace(sessionID)
	cleanTID := strings.TrimSpace(topicID)
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanSID == "" || cleanTID == "" {
		return newErr("session_id and topic_id are required", http.StatusBadRequest)
	}
	top, err := e.store.GetTopic(cleanTID)
	if err != nil {
		return err
	}
	if top.Status != TopicStatusOngoing {
		return newErr(fmt.Sprintf("topic %q is %s; cannot attach session to a closed topic", top.ID, top.Status), http.StatusConflict)
	}
	if _, err := e.store.SetSessionOwner(cleanSID, SessionOwnerKindTopic, top.ID, explicitWatch, attachedBy); err != nil {
		return err
	}
	e.publishSessionOwnershipChange(top.ChannelID, top.ID, "", cleanSID, "attached_topic")
	if activeBriefs, bErr := e.store.ListActiveBriefingIDsForTopic(top.ID); bErr == nil && len(activeBriefs) > 0 {
		for _, bid := range activeBriefs {
			e.publishEvent(StreamEvent{Type: "briefing_updated", ChannelID: top.ChannelID, TopicID: top.ID, Data: map[string]any{"action": "sessions_changed", "id": bid}})
		}
	}
	return nil
}

// AttachSessionToBriefing assigns sessionID exclusively to a live Briefing.
func (e *Engine) AttachSessionToBriefing(sessionID, briefingID, attachedBy string, explicitWatch bool) error {
	cleanSID := strings.TrimSpace(sessionID)
	cleanBID := strings.TrimSpace(briefingID)
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanSID == "" || cleanBID == "" {
		return newErr("session_id and briefing_id are required", http.StatusBadRequest)
	}
	brief, err := e.store.GetBriefingItem(cleanBID)
	if err != nil {
		return err
	}
	if brief == nil {
		return newErr(fmt.Sprintf("briefing %q not found", cleanBID), http.StatusNotFound)
	}
	if !isLiveBriefingState(brief.State) {
		return newErr(fmt.Sprintf("briefing %q is %s; cannot attach session to an inactive briefing", brief.ID, brief.State), http.StatusConflict)
	}
	if _, err := e.store.SetSessionOwner(cleanSID, SessionOwnerKindBriefing, brief.ID, explicitWatch, attachedBy); err != nil {
		return err
	}
	e.publishSessionOwnershipChange(brief.ChannelID, "", brief.ID, cleanSID, "attached_briefing")
	return nil
}

// DetachSessionOwner removes any direct owner for sessionID, returning it to standalone state.
func (e *Engine) DetachSessionOwner(sessionID string) error {
	cleanSID := strings.TrimSpace(sessionID)
	if e == nil || e.store == nil || cleanSID == "" {
		return nil
	}
	prev, _ := e.store.GetSessionOwner(cleanSID)
	if err := e.store.DeleteSessionOwner(cleanSID); err != nil {
		return err
	}
	if prev != nil {
		switch prev.OwnerKind {
		case SessionOwnerKindTopic:
			e.publishSessionOwnershipChange("", prev.OwnerID, "", cleanSID, "detached")
		case SessionOwnerKindBriefing:
			e.publishSessionOwnershipChange("", "", prev.OwnerID, cleanSID, "detached")
		}
	} else {
		e.publishSessionOwnershipChange("", "", "", cleanSID, "detached")
	}
	return nil
}

// AttachSessionIfUnowned attaches sessionID only if it has no live direct owner (active Topic or live Briefing).
func (e *Engine) AttachSessionIfUnowned(sessionID, ownerKind, ownerID, attachedBy string) error {
	cleanSID := strings.TrimSpace(sessionID)
	if e == nil || e.store == nil || cleanSID == "" || strings.TrimSpace(ownerID) == "" {
		return nil
	}
	cur, err := e.store.GetSessionOwner(cleanSID)
	if err == nil && cur != nil {
		switch cur.OwnerKind {
		case SessionOwnerKindTopic:
			if top, tErr := e.store.GetTopic(cur.OwnerID); tErr == nil && top != nil && top.Status == TopicStatusOngoing {
				return nil
			}
		case SessionOwnerKindBriefing:
			if brief, bErr := e.store.GetBriefingItem(cur.OwnerID); bErr == nil && brief != nil && isLiveBriefingState(brief.State) {
				return nil
			}
		}
	}
	switch ownerKind {
	case SessionOwnerKindTopic:
		return e.AttachSessionToTopic(cleanSID, ownerID, attachedBy, false)
	case SessionOwnerKindBriefing:
		return e.AttachSessionToBriefing(cleanSID, ownerID, attachedBy, false)
	default:
		return nil
	}
}

// PromoteBriefingSessionsToTopic moves all sessions directly owned by briefingID onto topicID.
func (e *Engine) PromoteBriefingSessionsToTopic(briefingID, topicID, attachedBy string) error {
	cleanBID := strings.TrimSpace(briefingID)
	cleanTID := strings.TrimSpace(topicID)
	if e == nil || e.store == nil || cleanBID == "" || cleanTID == "" {
		return nil
	}
	owners, err := e.store.ListSessionsOwnedBy(SessionOwnerKindBriefing, cleanBID)
	if err != nil || len(owners) == 0 {
		return err
	}
	for _, o := range owners {
		if err := e.AttachSessionToTopic(o.SessionID, cleanTID, cmp.Or(attachedBy, o.AttachedBy), o.ExplicitWatch); err != nil {
			return err
		}
	}
	return nil
}

func isLiveOrWatchedSessionState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working", "waiting_permission", "waiting_question", "waiting_process":
		return true
	default:
		return false
	}
}

func (e *Engine) partitionDemoteSessionOwners(owners []SessionOwner) (kept, dropped []SessionOwner, watches []AgentWatchInfo) {
	agentStates, statesLoaded := e.lookupOpsAgentStates()
	if e.deps != nil {
		watches, _ = e.deps.ListWatches("")
	}
	for _, o := range owners {
		live := e.deps != nil
		if statesLoaded {
			st := agentStates[strings.ToLower(strings.TrimSpace(o.SessionID))]
			live = isLiveOrWatchedSessionState(st)
		}
		if o.ExplicitWatch || live {
			kept = append(kept, o)
		} else {
			dropped = append(dropped, o)
		}
	}
	return kept, dropped, watches
}

func (e *Engine) resolveOrCreateDemoteBriefing(top *Topic, kept []SessionOwner, allowCreateBriefing bool) string {
	if activeBriefIDs, err := e.store.ListActiveBriefingIDsForTopic(top.ID); err == nil && len(activeBriefIDs) > 0 {
		return activeBriefIDs[0]
	}
	if !allowCreateBriefing || len(kept) == 0 {
		return ""
	}
	nowISO := formatTimerUTC(e.nowUTC())
	created, err := e.store.CreateBriefingItem(BriefingItem{
		ChannelID:  top.ChannelID,
		TraceKey:   "agent:" + strings.ToLower(kept[0].SessionID),
		Category:   "agent",
		Subject:    kept[0].SessionID,
		Severity:   "info",
		Trusted:    true,
		GroupKey:   "topic:" + top.ID,
		GroupLabel: "Agents",
		State:      BriefingStateWatching,
		Urgency:    "fyi",
		Headline:   truncateText(cmp.Or(top.Title, "Watching attached session"), 200),
		Summary:    cmp.Or(top.ClosingSummary, top.Summary, "Watching session after topic closed"),
		LiveStatus: fmt.Sprintf("Watching %d active session(s) after $%s closed", len(kept), top.Slug),
		CreatedAt:  nowISO,
		UpdatedAt:  nowISO,
	}, "", "")
	if err != nil || created.ID == "" {
		return ""
	}
	_ = e.store.LinkBriefingTopic(created.ID, top.ID)
	return created.ID
}

// DemoteTopicSessionsOnClose implements Policy #1 when closing/archiving a Topic:
// live/watched sessions demote to a linked or newly created watching Briefing (when allowCreateBriefing),
// while idle/closed non-explicit sessions detach and clean up spawn watches.
func (e *Engine) DemoteTopicSessionsOnClose(_ context.Context, topicID string, allowCreateBriefing bool) {
	cleanTID := strings.TrimSpace(topicID)
	if e == nil || e.store == nil || cleanTID == "" {
		return
	}
	owners, err := e.store.ListSessionsOwnedBy(SessionOwnerKindTopic, cleanTID)
	if err != nil || len(owners) == 0 {
		return
	}
	top, tErr := e.store.GetTopic(cleanTID)
	if tErr != nil || top == nil {
		return
	}

	kept, dropped, watches := e.partitionDemoteSessionOwners(owners)
	for _, o := range dropped {
		_ = e.store.DeleteSessionOwner(o.SessionID)
		e.deleteSpawnWatchesForTopicSession(top.ChannelID, cleanTID, o.SessionID, watches)
	}

	targetBriefID := e.resolveOrCreateDemoteBriefing(top, kept, allowCreateBriefing)
	for _, o := range kept {
		if targetBriefID != "" {
			_, _ = e.store.SetSessionOwner(o.SessionID, SessionOwnerKindBriefing, targetBriefID, o.ExplicitWatch, cmp.Or(o.AttachedBy, "demote_on_close"))
		} else {
			_ = e.store.DeleteSessionOwner(o.SessionID)
			e.deleteSpawnWatchesForTopicSession(top.ChannelID, cleanTID, o.SessionID, watches)
		}
	}

	e.publishSessionOwnershipChange(top.ChannelID, cleanTID, targetBriefID, "", "demote_on_close")
}

func (e *Engine) deleteSpawnWatchesForTopicSession(channelID, topicID, sessionID string, watches []AgentWatchInfo) {
	if e == nil || e.deps == nil {
		return
	}
	cleanSID := strings.ToLower(strings.TrimSpace(sessionID))
	for _, w := range watches {
		if w.ExplicitEvents {
			continue
		}
		if w.TopicID != "" && w.TopicID != topicID {
			continue
		}
		wSess := strings.ToLower(strings.TrimSpace(w.TargetSession))
		wDevName := strings.ToLower(strings.TrimSpace(w.TargetDevice + "/" + w.TargetName))
		wName := strings.ToLower(strings.TrimSpace(w.TargetName))
		if w.TopicID == topicID && (cleanSID == "" || cleanSID == wSess || cleanSID == wDevName || cleanSID == wName || strings.HasSuffix(cleanSID, ":"+wName)) {
			_, _ = e.deps.DeleteWatch(cmp.Or(w.ChannelID, channelID), w.ID)
		}
	}
}

// ListSessionOwnerSummaries returns active session ownership keyed by session_id for UI hydration.
func (e *Engine) ListSessionOwnerSummaries() map[string]SessionOwnerSummary {
	out := make(map[string]SessionOwnerSummary)
	if e == nil || e.store == nil {
		return out
	}
	rows, err := e.store.ListAllSessionOwners()
	if err != nil {
		return out
	}
	for _, r := range rows {
		if r.SessionID == "" {
			continue
		}
		switch r.OwnerKind {
		case SessionOwnerKindTopic:
			top, err := e.store.GetTopic(r.OwnerID)
			if err != nil || top == nil || top.Status != TopicStatusOngoing {
				continue
			}
		case SessionOwnerKindBriefing:
			brief, err := e.store.GetBriefingItem(r.OwnerID)
			if err != nil || brief == nil || !isLiveBriefingState(brief.State) {
				continue
			}
		}
		out[r.SessionID] = r
	}
	return out
}

func (e *Engine) hydrateBriefingAttachedSessions(items []BriefingItem) {
	if e == nil || e.store == nil || len(items) == 0 {
		return
	}
	briefingIDs := make([]string, 0, len(items))
	var topicIDs []string
	seenTopic := make(map[string]bool)
	for i := range items {
		items[i].AttachedSessions = nil
		if items[i].ID != "" {
			briefingIDs = append(briefingIDs, items[i].ID)
		}
		for _, lt := range items[i].LinkedTopics {
			if lt.Status == TopicStatusOngoing && lt.TopicID != "" && !seenTopic[lt.TopicID] {
				seenTopic[lt.TopicID] = true
				topicIDs = append(topicIDs, lt.TopicID)
			}
		}
	}
	directOwners, _ := e.store.ListSessionOwnersByIDs(SessionOwnerKindBriefing, briefingIDs)
	topicOwners, _ := e.store.ListSessionOwnersByIDs(SessionOwnerKindTopic, topicIDs)

	directByBrief := make(map[string][]SessionOwner)
	for _, o := range directOwners {
		directByBrief[o.OwnerID] = append(directByBrief[o.OwnerID], o)
	}
	byTopic := make(map[string][]SessionOwner)
	for _, o := range topicOwners {
		byTopic[o.OwnerID] = append(byTopic[o.OwnerID], o)
	}

	for i := range items {
		seenSess := make(map[string]bool)
		var attached []AttachedSessionSummary
		for _, o := range directByBrief[items[i].ID] {
			key := strings.ToLower(o.SessionID)
			if seenSess[key] {
				continue
			}
			seenSess[key] = true
			attached = append(attached, AttachedSessionSummary{
				SessionID:     o.SessionID,
				OwnerKind:     o.OwnerKind,
				OwnerID:       o.OwnerID,
				Source:        "direct",
				ExplicitWatch: o.ExplicitWatch,
				AttachedBy:    o.AttachedBy,
				UpdatedAt:     o.UpdatedAt,
			})
		}
		for _, lt := range items[i].LinkedTopics {
			if lt.Status != TopicStatusOngoing {
				continue
			}
			for _, o := range byTopic[lt.TopicID] {
				key := strings.ToLower(o.SessionID)
				if seenSess[key] {
					continue
				}
				seenSess[key] = true
				attached = append(attached, AttachedSessionSummary{
					SessionID:     o.SessionID,
					OwnerKind:     o.OwnerKind,
					OwnerID:       o.OwnerID,
					Source:        "topic",
					TopicID:       lt.TopicID,
					TopicSlug:     lt.Slug,
					ExplicitWatch: o.ExplicitWatch,
					AttachedBy:    o.AttachedBy,
					UpdatedAt:     o.UpdatedAt,
				})
			}
		}
		if len(attached) > 0 {
			items[i].AttachedSessions = attached
		}
	}
}
