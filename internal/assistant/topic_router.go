package assistant

import (
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const continuationPredecessorWindow = 7 * 24 * time.Hour

// TopicRouteResult describes where an incoming event or DigestPacket routes.
// Topic is strictly ongoing or nil — closed (done/archived) topics are never matched as active targets,
// and appear at most as read-only Predecessor context for continuation topics.
type TopicRouteResult struct {
	Topic       *Topic
	ChannelID   string
	Reason      string
	Predecessor *Topic
}

func extractEventSessionID(ev events.Event) string {
	if sid := strings.TrimSpace(strVal(ev.Payload["session_id"])); sid != "" {
		return sid
	}
	if sid := strings.TrimSpace(eventEntityString(ev, "session_id")); sid != "" {
		return sid
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), "agent.") {
		return strings.TrimSpace(ev.Subject)
	}
	return ""
}

func extractNarrowEntityKeysFromEvent(ev events.Event) []string {
	var keys []string
	if sid := extractEventSessionID(ev); sid != "" {
		keys = appendUniqueNarrowKeys(keys, "agent:"+sid)
	}
	if tk := deriveEventTraceKey(ev); tk != "" {
		keys = appendUniqueNarrowKeys(keys, tk)
	}
	if subj := strings.TrimSpace(ev.Subject); subj != "" {
		keys = appendUniqueNarrowKeys(keys, subj)
		lowerSubj := strings.ToLower(subj)
		if !strings.Contains(lowerSubj, ":") && strings.ContainsAny(lowerSubj, "#@") {
			if strings.HasPrefix(strings.ToLower(ev.Type), "infra.") {
				keys = appendUniqueNarrowKeys(keys, "infra:"+subj)
			} else {
				keys = appendUniqueNarrowKeys(keys, "github:"+subj)
			}
		}
	}
	bindings := mergeDigestBindings(
		extractConversationBindingsFromEvents([]events.Event{ev}),
		extractOpsBindingsFromEvents([]events.Event{ev}),
	)
	for _, b := range bindings {
		if ek, _, ok := topicBindingToNarrowKey(b); ok {
			keys = appendUniqueNarrowKeys(keys, ek)
		}
	}
	return keys
}

func extractNarrowEntityKeysFromPacket(pkt DigestPacket) []string {
	var keys []string
	if sid := strings.TrimSpace(pkt.SessionID); sid != "" {
		keys = appendUniqueNarrowKeys(keys, "agent:"+sid)
	}
	if tk := strings.TrimSpace(pkt.TraceKey); tk != "" {
		keys = appendUniqueNarrowKeys(keys, tk)
	}
	if subj := strings.TrimSpace(pkt.Subject); subj != "" {
		keys = appendUniqueNarrowKeys(keys, subj)
	}
	for _, b := range pkt.Bindings {
		if ek, _, ok := topicBindingToNarrowKey(b); ok {
			keys = appendUniqueNarrowKeys(keys, ek)
		}
	}
	return keys
}

func (e *Engine) topicInActiveEpoch(top *Topic) bool {
	if e == nil || e.store == nil || top == nil {
		return false
	}
	if top.ChannelID == "" || top.ChannelID == "events" || top.ChannelID == "briefing" {
		return false
	}
	ch, err := e.store.GetChannel(top.ChannelID)
	return err == nil && ch != nil && ch.ContextEpoch == top.ContextEpoch
}

func (e *Engine) routeByExplicitTopicID(explicitTopicID string) (matched *Topic, closedPred *Topic) {
	cleanTID := strings.TrimSpace(explicitTopicID)
	if cleanTID == "" {
		return nil, nil
	}
	top, err := e.store.GetTopic(cleanTID)
	if err != nil || !e.topicInActiveEpoch(top) {
		return nil, nil
	}
	if top.Status == TopicStatusOngoing {
		return top, nil
	}
	return nil, top
}

func (e *Engine) routeBySessionOwner(sessionID string) (res *TopicRouteResult, closedPred *Topic) {
	cleanSID := strings.TrimSpace(sessionID)
	if cleanSID == "" {
		return nil, nil
	}
	owner, err := e.store.GetSessionOwner(cleanSID)
	if err != nil || owner == nil {
		return nil, nil
	}
	switch owner.OwnerKind {
	case SessionOwnerKindTopic:
		top, tErr := e.store.GetTopic(owner.OwnerID)
		if tErr != nil || !e.topicInActiveEpoch(top) {
			return nil, nil
		}
		if top.Status == TopicStatusOngoing {
			return &TopicRouteResult{Topic: top, ChannelID: top.ChannelID, Reason: "session_owner"}, nil
		}
		return nil, top
	case SessionOwnerKindBriefing:
		// Policy #2: a session directly owned by a live Briefing must not bypass into another topic.
		if brief, bErr := e.store.GetBriefingItem(owner.OwnerID); bErr == nil && brief != nil && isLiveBriefingState(brief.State) {
			return &TopicRouteResult{Reason: "session_owned_by_briefing"}, nil
		}
	}
	return nil, nil
}

func (e *Engine) routeWithInputs(explicitTopicID, sessionID string, narrowKeys []string) TopicRouteResult {
	if e == nil || e.store == nil {
		return TopicRouteResult{}
	}
	matchedTop, pred := e.routeByExplicitTopicID(explicitTopicID)
	if matchedTop != nil {
		return TopicRouteResult{Topic: matchedTop, ChannelID: matchedTop.ChannelID, Reason: "explicit_topic_id"}
	}
	if ownerRes, ownerPred := e.routeBySessionOwner(sessionID); ownerRes != nil {
		ownerRes.Predecessor = pred
		return *ownerRes
	} else if pred == nil && ownerPred != nil {
		pred = ownerPred
	}
	if len(narrowKeys) > 0 {
		if top, matchedKey, err := e.store.FindOngoingTopicByEntityKey(narrowKeys); err == nil && top != nil {
			return TopicRouteResult{Topic: top, ChannelID: top.ChannelID, Reason: "narrow_key:" + matchedKey, Predecessor: pred}
		}
		if pred == nil {
			sinceISO := formatTimerUTC(e.nowUTC().Add(-continuationPredecessorWindow))
			if closedTop, _, err := e.store.FindRecentClosedTopicByEntityKey(narrowKeys, sinceISO); err == nil && closedTop != nil {
				pred = closedTop
			}
		}
	}
	return TopicRouteResult{Predecessor: pred}
}

// RouteEventToOngoingTopic resolves an ongoing Topic for an event without ever reopening closed topics.
func (e *Engine) RouteEventToOngoingTopic(ev events.Event) TopicRouteResult {
	explicitTID := strings.TrimSpace(strVal(ev.Payload["topic_id"]))
	if explicitTID == "" {
		explicitTID = strings.TrimSpace(eventEntityString(ev, "topic_id"))
	}
	return e.routeWithInputs(explicitTID, extractEventSessionID(ev), extractNarrowEntityKeysFromEvent(ev))
}

// RouteDigestPacketToOngoingTopic resolves an ongoing Topic for a DigestPacket without ever reopening closed topics.
func (e *Engine) RouteDigestPacketToOngoingTopic(pkt DigestPacket, explicitTopicID string) TopicRouteResult {
	return e.routeWithInputs(explicitTopicID, strings.TrimSpace(pkt.SessionID), extractNarrowEntityKeysFromPacket(pkt))
}

func (e *Engine) bindNarrowKeysToTopic(topicID string, rawKeys []string, bindings []TopicBinding) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	var keys []string
	keys = appendUniqueNarrowKeys(keys, rawKeys...)
	for _, b := range bindings {
		if ek, _, ok := topicBindingToNarrowKey(b); ok {
			keys = appendUniqueNarrowKeys(keys, ek)
		}
	}
	for _, k := range keys {
		_ = e.store.UpsertTopicKey(topicID, k)
	}
}
