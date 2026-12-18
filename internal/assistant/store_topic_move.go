package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func deduplicateTopicSlugForChannelTx(tx *sql.Tx, channelID string, epoch int, baseSlug, excludeID string) (string, error) {
	cleanBase := cmp.Or(sanitizeSlug(baseSlug), "topic")
	cand := cleanBase
	for suffix := 2; suffix <= 99; suffix++ {
		var existing string
		err := tx.QueryRow(
			`SELECT id FROM assistant_topics WHERE channel_id = ? AND context_epoch = ? AND slug = ? AND id != ?`,
			channelID, epoch, cand, excludeID,
		).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return cand, nil
		}
		if err != nil {
			return "", err
		}
		cand = fmt.Sprintf("%s-%d", trimSlugPrefix(cleanBase, 28), suffix)
	}
	return cand, nil
}

// MoveTopicChannel atomically moves a topic (and all linked messages/runs/inbox/approvals/timers/grants)
// to targetChannelID's active context epoch, clearing any topic auth grants.
func (s *Store) MoveTopicChannel(topicID, targetChannelID string) (Topic, error) {
	cleanID := strings.TrimSpace(topicID)
	targetCh := normalizeChannelIDValue(targetChannelID)
	if cleanID == "" || targetCh == "" || targetCh == "events" {
		return Topic{}, newErr("valid topic_id and non-events target channel_id are required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return Topic{}, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, newErr(fmt.Sprintf("topic %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, err
	}
	var targetEpoch int
	if err := tx.QueryRow(`SELECT context_epoch FROM assistant_channels WHERE id = ?`, targetCh).Scan(&targetEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Topic{}, newErr(fmt.Sprintf("channel %q not found", targetCh), http.StatusNotFound)
		}
		return Topic{}, err
	}
	targetEpoch = max(targetEpoch, 1)
	if cur.ChannelID == targetCh && cur.ContextEpoch == targetEpoch {
		return cur, nil
	}

	nextSlug, err := deduplicateTopicSlugForChannelTx(tx, targetCh, targetEpoch, cur.Slug, cur.ID)
	if err != nil {
		return Topic{}, err
	}
	oldChannel := cur.ChannelID
	oldSlug := cur.Slug
	now := registry.NowISO()

	cur.ChannelID = targetCh
	cur.ContextEpoch = targetEpoch
	cur.Slug = nextSlug
	cur.UpdatedAt = now

	if _, err := tx.Exec(
		`UPDATE assistant_topics SET channel_id = ?, context_epoch = ?, slug = ?, updated_at = ? WHERE id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.Slug, cur.UpdatedAt, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_messages SET channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		cur.ChannelID, cur.ContextEpoch, cur.ID,
	); err != nil {
		return Topic{}, err
	}
	for _, q := range []string{
		`UPDATE assistant_inbox SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_approvals SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_external_message_refs SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_widget_actions SET channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_timers SET channel_id = ? WHERE topic_id = ?`,
	} {
		if _, err := tx.Exec(q, cur.ChannelID, cur.ID); err != nil {
			return Topic{}, err
		}
	}
	if err := migrateSandboxFilesTx(tx, oldChannel, cur.ChannelID, cur.ID, cur.ID); err != nil {
		return Topic{}, err
	}
	if err := migrateTopicAliasesOnMoveTx(tx, cur, oldSlug, now); err != nil {
		return Topic{}, err
	}
	if err := moveFrontierGrantChannelTx(tx, oldChannel, cur.ChannelID, cur.ContextEpoch, cur.ID); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`, oldChannel, cur.ID); err != nil {
		return Topic{}, err
	}
	if err := tx.Commit(); err != nil {
		return Topic{}, err
	}
	s.hydrateTopicSessionsLocked(&cur)
	return cur, nil
}

func migrateTopicAliasesOnMoveTx(tx *sql.Tx, dst Topic, oldSlug, now string) error {
	aliases, err := readTopicAliasesTx(tx, dst.ID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, dst.ID); err != nil {
		return err
	}
	return rewriteTopicAliasesTx(tx, aliases, dst, oldSlug, now)
}

func moveFrontierGrantChannelTx(tx *sql.Tx, oldChannel, newChannel string, newEpoch int, topicID string) error {
	var exp string
	err := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, oldChannel, topicID).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, newChannel, topicID); err != nil {
		return err
	}
	_, err = tx.Exec(
		`UPDATE assistant_frontier_grants SET channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
		newChannel, newEpoch, oldChannel, topicID,
	)
	return err
}
