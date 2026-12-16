package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"
)

// ResolveDigestItemByID marks an active (open/notified/investigating) digest item as handled.
func (s *Store) ResolveDigestItemByID(digestID, readSource, reason, nowISO string) (DigestItem, bool, error) {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || cleanID == "" {
		return DigestItem{}, false, nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	rs := cmp.Or(strings.TrimSpace(readSource), "topic_sync")
	rsn := cmp.Or(strings.TrimSpace(reason), "linked_topics_closed")

	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return DigestItem{}, false, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(
		`UPDATE assistant_digest_items
		 SET status = 'handled',
		     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
		     read_source = ?,
		     disposition_reason = ?,
		     updated_at = ?
		 WHERE id = ? AND status IN ('open', 'notified', 'investigating')`,
		ts, rs, rsn, ts, cleanID,
	)
	s.mu.Unlock()
	if err != nil {
		return DigestItem{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return DigestItem{}, false, nil
	}
	it, gErr := s.GetDigestItem(cleanID)
	if gErr != nil || it == nil {
		return DigestItem{ID: cleanID, Status: DigestStatusHandled, UpdatedAt: ts}, true, gErr
	}
	return *it, true, nil
}

// closeLinkedTopicsForDigest closes all ongoing topics spawned from or linked to digestID.
// Uses skipBriefingSync=true so closing topics from a briefing action never loops back.
func (e *Engine) closeLinkedTopicsForDigest(ctx context.Context, digestID string) {
	if e == nil || e.store == nil || strings.TrimSpace(digestID) == "" {
		return
	}
	topicIDs, err := e.store.ListOngoingTopicIDsForBriefing(digestID)
	if err != nil || len(topicIDs) == 0 {
		return
	}
	doneStatus := TopicStatusDone
	closedAt := formatTimerUTC(time.Now().UTC())
	for _, topicID := range topicIDs {
		_, _ = e.updateChannelTopicWithSync(ctx, topicID, TopicPatch{
			Status:   &doneStatus,
			ClosedAt: &closedAt,
		}, "", true)
	}
}

// syncBriefingsOnTopicClosed closes linked briefing cards once all of their ongoing linked topics are closed.
func (e *Engine) syncBriefingsOnTopicClosed(ctx context.Context, topicID, closedStatus string) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	nowISO := formatTimerUTC(time.Now().UTC())
	defer e.autoResolveBriefingForClosedTopic(topicID, closedStatus, nowISO)
	digestIDs, err := e.store.ListActiveBriefingIDsForTopic(topicID)
	if err != nil || len(digestIDs) == 0 {
		return
	}
	reason := "Linked topic closed"
	if strings.TrimSpace(closedStatus) != "" {
		reason = "Linked topic marked " + strings.TrimSpace(closedStatus)
	}
	resolved := 0
	for _, did := range digestIDs {
		remaining, rErr := e.store.ListOngoingTopicIDsForBriefing(did)
		if rErr != nil || len(remaining) > 0 {
			continue
		}
		item, ok, dErr := e.store.ResolveDigestItemByID(did, "topic_sync", reason, nowISO)
		if dErr != nil || !ok {
			continue
		}
		resolved++
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "done", "id": did, "item": item}})
	}
	if resolved > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing_topic_closed", "topic_id": topicID, "count": resolved}})
	}
	_ = ctx
}
