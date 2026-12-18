package assistant

import (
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
		}, "", true); err != nil {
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
	resolved := false
	for _, bid := range bids {
		ongoing, oErr := e.store.ListOngoingTopicIDsForBriefing(bid)
		if oErr != nil || len(ongoing) > 0 {
			continue
		}
		reason := fmt.Sprintf("Linked topic %s marked %s.", topicID, closedStatus)
		if _, rErr := e.store.ResolveBriefingItem(bid, BriefingStateResolved, "topic_sync", reason, ""); rErr == nil {
			resolved = true
		}
	}
	if resolved {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "action": "topic_closed"},
		})
	}
}
