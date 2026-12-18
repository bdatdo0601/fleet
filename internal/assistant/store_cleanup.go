package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const metaKeyCleanHarnessTopicModels = "clean_harness_topic_models_v1"

// BriefingLinkedTopic summarizes one topic spawned from or linked to a live briefing card.
type BriefingLinkedTopic struct {
	TopicID   string `json:"topic_id"`
	ChannelID string `json:"channel_id"`
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	NeedsUser bool   `json:"needs_user,omitempty"`
}

// LinkBriefingTopic records a 1:N link between a briefing item and a spawned/associated topic.
func (s *Store) LinkBriefingTopic(briefingID, topicID string) error {
	cleanBriefing := strings.TrimSpace(briefingID)
	cleanTopic := strings.TrimSpace(topicID)
	if s == nil || cleanBriefing == "" || cleanTopic == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO assistant_briefing_topics(briefing_id, topic_id, created_at) VALUES (?, ?, ?)`,
		cleanBriefing, cleanTopic, registry.NowISO(),
	)
	return err
}

func (s *Store) queryIDList(query string, args ...any) ([]string, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr == nil && id != "" {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// ListOngoingTopicIDsForBriefing returns all ongoing topic IDs linked to briefingID.
func (s *Store) ListOngoingTopicIDsForBriefing(briefingID string) ([]string, error) {
	cleanBriefing := strings.TrimSpace(briefingID)
	if cleanBriefing == "" {
		return nil, nil
	}
	return s.queryIDList(
		`SELECT DISTINCT t.id
		 FROM assistant_topics t
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.briefing_id = ? AND bt.topic_id = t.id)
		 ORDER BY t.updated_at DESC, t.id ASC`,
		cleanBriefing,
	)
}

// ListActiveBriefingIDsForTopic returns briefing IDs linked to topicID that are still live.
func (s *Store) ListActiveBriefingIDsForTopic(topicID string) ([]string, error) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" {
		return nil, nil
	}
	return s.queryIDList(
		`SELECT DISTINCT b.id
		 FROM assistant_briefing_items b
		 JOIN assistant_briefing_topics bt ON bt.briefing_id = b.id
		 WHERE bt.topic_id = ?
		   AND b.state IN ('active', 'needs_input', 'watching', 'investigating', 'snoozed')`,
		cleanTopic,
	)
}

// ListLinkedTopicsForBriefings loads linked topic metadata for a batch of briefing IDs.
func (s *Store) ListLinkedTopicsForBriefings(briefingIDs []string) (map[string][]BriefingLinkedTopic, error) {
	out := make(map[string][]BriefingLinkedTopic)
	if s == nil || len(briefingIDs) == 0 {
		return out, nil
	}
	clean := make([]string, 0, len(briefingIDs))
	seenArg := make(map[string]bool, len(briefingIDs))
	for _, id := range briefingIDs {
		cid := strings.TrimSpace(id)
		if cid != "" && !seenArg[cid] {
			seenArg[cid] = true
			clean = append(clean, cid)
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat(",?", len(clean))[1:]
	args := make([]any, 0, len(clean))
	for _, id := range clean {
		args = append(args, id)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT bt.briefing_id, t.id, t.channel_id, t.slug, t.title, t.status, t.needs_user, t.updated_at
		 FROM assistant_briefing_topics bt
		 JOIN assistant_topics t ON t.id = bt.topic_id
		 WHERE bt.briefing_id IN (`+placeholders+`)
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END ASC, t.updated_at DESC, t.id ASC`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	seenPair := make(map[string]bool)
	for rows.Next() {
		var bid, updatedAt string
		var needsUser int
		var lt BriefingLinkedTopic
		if sErr := rows.Scan(&bid, &lt.TopicID, &lt.ChannelID, &lt.Slug, &lt.Title, &lt.Status, &needsUser, &updatedAt); sErr != nil {
			return out, sErr
		}
		k := bid + "|" + lt.TopicID
		if seenPair[k] {
			continue
		}
		seenPair[k] = true
		lt.NeedsUser = needsUser != 0 && lt.Status == TopicStatusOngoing
		lt.Title = cmp.Or(lt.Title, lt.Slug, lt.TopicID)
		out[bid] = append(out[bid], lt)
	}
	return out, rows.Err()
}

// ListLinkedBriefingsForTopics loads linked briefing summaries for a batch of topic IDs.
func (s *Store) ListLinkedBriefingsForTopics(topicIDs []string) (map[string][]TopicLinkedBriefing, error) {
	out := make(map[string][]TopicLinkedBriefing)
	if s == nil || len(topicIDs) == 0 {
		return out, nil
	}
	clean := make([]string, 0, len(topicIDs))
	seenArg := make(map[string]bool, len(topicIDs))
	for _, id := range topicIDs {
		cid := strings.TrimSpace(id)
		if cid != "" && !seenArg[cid] {
			seenArg[cid] = true
			clean = append(clean, cid)
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat(",?", len(clean))[1:]
	args := make([]any, 0, len(clean))
	for _, id := range clean {
		args = append(args, id)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT bt.topic_id, b.id, b.headline, b.state, b.urgency, b.live_status, b.channel_id, b.created_at
		 FROM assistant_briefing_topics bt
		 JOIN assistant_briefing_items b ON b.id = bt.briefing_id
		 WHERE bt.topic_id IN (`+placeholders+`)
		 ORDER BY CASE WHEN b.state IN ('active', 'needs_input', 'watching', 'investigating', 'snoozed') THEN 0 ELSE 1 END ASC, b.updated_at DESC, b.id ASC`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	seenPair := make(map[string]bool)
	for rows.Next() {
		var tid string
		var lb TopicLinkedBriefing
		if sErr := rows.Scan(&tid, &lb.BriefingID, &lb.Headline, &lb.State, &lb.Urgency, &lb.LiveStatus, &lb.ChannelID, &lb.CreatedAt); sErr != nil {
			return out, sErr
		}
		k := tid + "|" + lb.BriefingID
		if seenPair[k] {
			continue
		}
		seenPair[k] = true
		out[tid] = append(out[tid], lb)
	}
	return out, rows.Err()
}

// MigrateBriefingTopicsOnMergeTx re-points briefing-topic links from srcTopicID to dstTopicID inside an open merge transaction.
func MigrateBriefingTopicsOnMergeTx(tx *sql.Tx, srcTopicID, dstTopicID string) error {
	cleanSrc := strings.TrimSpace(srcTopicID)
	cleanDst := strings.TrimSpace(dstTopicID)
	if tx == nil || cleanSrc == "" || cleanDst == "" || cleanSrc == cleanDst {
		return nil
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_briefing_topics(briefing_id, topic_id, created_at)
		 SELECT briefing_id, ?, created_at FROM assistant_briefing_topics WHERE topic_id = ?`,
		cleanDst, cleanSrc,
	); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM assistant_briefing_topics WHERE topic_id = ?`, cleanSrc)
	return err
}
