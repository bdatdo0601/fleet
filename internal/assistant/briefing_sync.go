package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"
)

func (e *Engine) closeLinkedTopicsForBriefing(ctx context.Context, briefingID string) {
	if e == nil || e.store == nil {
		return
	}
	ids, err := e.store.ListOngoingTopicIDsForBriefing(briefingID)
	if err != nil || len(ids) == 0 {
		return
	}
	doneStatus := TopicStatusDone
	closedAt := formatTimerUTC(time.Now().UTC())
	for _, tid := range ids {
		top, gErr := e.store.GetTopic(tid)
		if gErr != nil || top == nil || top.Status != TopicStatusOngoing {
			continue
		}
		if _, err := e.updateChannelTopicWithSync(ctx, top.ID, TopicPatch{
			Status:   &doneStatus,
			ClosedAt: &closedAt,
		}, "", true, false); err != nil {
			e.warnErr("close topic linked to resolved briefing", err, "briefing_id", briefingID, "topic_id", tid)
		}
	}
}

func (e *Engine) syncBriefingsOnTopicClosed(_ context.Context, topicID, closedStatus string) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	bids, err := e.store.ListActiveBriefingIDsForTopic(topicID)
	if err != nil || len(bids) == 0 {
		return
	}
	top, _ := e.store.GetTopic(topicID)
	slugLabel := topicID
	if top != nil && top.Slug != "" {
		slugLabel = "$" + top.Slug
	}
	updatedAny := false
	for _, bid := range bids {
		brief, bErr := e.store.GetBriefingItem(bid)
		if bErr != nil || brief == nil || !isLiveBriefingState(brief.State) {
			continue
		}
		ongoing, _ := e.store.ListOngoingTopicIDsForBriefing(bid)
		directSessions, _ := e.store.ListSessionsOwnedBy(SessionOwnerKindBriefing, bid)

		patch := BriefingUpdatePatch{
			ChannelID: brief.ChannelID,
		}
		switch {
		case len(ongoing) > 0:
			patch.LiveStatus = fmt.Sprintf("Topic %s %s (%d active topic(s))", slugLabel, closedStatus, len(ongoing))
		case len(directSessions) > 0:
			if brief.State == BriefingStateInvestigating || brief.State == BriefingStateActive {
				patch.State = BriefingStateWatching
			}
			patch.LiveStatus = fmt.Sprintf("Watching %d attached session(s) after %s closed", len(directSessions), slugLabel)
		default:
			if brief.State == BriefingStateInvestigating {
				patch.State = BriefingStateActive
			}
			patch.LiveStatus = fmt.Sprintf("Topic %s %s", slugLabel, closedStatus)
		}
		if updated, uErr := e.store.UpdateBriefingFromTriage(bid, patch, "", ""); uErr == nil {
			updatedAny = true
			e.publishEvent(StreamEvent{
				Type: "briefing_updated",
				Data: map[string]any{"action": "topic_closed", "id": updated.ID, "item": updated, "topic_id": topicID},
			})
		}
	}
	if updatedAny {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "action": "topic_closed", "topic_id": topicID},
		})
	}
	_ = cmp.Or(slugLabel, closedStatus)
}
