package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// ListTopicAliases returns merged alias_slug -> topic_id mappings for (channelID, epoch).
func (s *Store) ListTopicAliases(channelID string, epoch int) map[string]string {
	out := make(map[string]string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(
		`SELECT alias_slug, topic_id FROM assistant_topic_aliases WHERE channel_id = ? AND context_epoch = ?`,
		cmp.Or(strings.TrimSpace(channelID), "general"), max(epoch, 1),
	)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var slug, tid string
		if rows.Scan(&slug, &tid) == nil && slug != "" && tid != "" {
			out[slug] = tid
		}
	}
	_ = rows.Err()
	return out
}

func loadMergeTopicPairTx(tx *sql.Tx, srcID, dstID string) (src, dst Topic, err error) {
	src, err = scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, srcID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, Topic{}, newErr(fmt.Sprintf("source topic %q not found", srcID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, Topic{}, err
	}
	dst, err = scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, dstID))
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, Topic{}, newErr(fmt.Sprintf("target topic %q not found", dstID), http.StatusNotFound)
	}
	if err != nil {
		return Topic{}, Topic{}, err
	}
	return src, dst, nil
}

func applyMergedTopicFields(src Topic, dst *Topic, now string) {
	dst.Pinned = dst.Pinned || src.Pinned
	dst.NeedsUser = (dst.NeedsUser || src.NeedsUser) && dst.Status == TopicStatusOngoing
	if dst.Model == "" && src.Model != "" {
		dst.Model = src.Model
	}
	dst.UpdatedAt = max(dst.UpdatedAt, src.UpdatedAt, now)
	dst.ArchiveCheckCount = 0
	dst.NextArchiveCheckAt = ""
	dst.ActiveMCPServers = normalizeStringSlice(append(append([]string(nil), dst.ActiveMCPServers...), src.ActiveMCPServers...))
}

func migrateSandboxFilesTx(tx *sql.Tx, srcChannelID, dstChannelID, srcTopicID, dstTopicID string) error {
	if srcChannelID == dstChannelID {
		_, err := tx.Exec(`UPDATE assistant_sandbox_files SET topic_id = ? WHERE topic_id = ?`, dstTopicID, srcTopicID)
		return err
	}
	if _, err := tx.Exec(
		`UPDATE OR IGNORE assistant_sandbox_files SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		dstTopicID, dstChannelID, srcTopicID,
	); err != nil {
		return err
	}
	_, err := tx.Exec(
		`DELETE FROM assistant_sandbox_files WHERE topic_id = ? AND channel_id = ?`,
		srcTopicID, srcChannelID,
	)
	return err
}

func readTopicAliasesTx(tx *sql.Tx, topicID string) ([]string, error) {
	rows, err := tx.Query(`SELECT alias_slug FROM assistant_topic_aliases WHERE topic_id = ?`, topicID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var aliases []string
	for rows.Next() {
		var alias string
		if sErr := rows.Scan(&alias); sErr == nil && alias != "" {
			aliases = append(aliases, alias)
		}
	}
	return aliases, rows.Err()
}

func rewriteTopicAliasesTx(tx *sql.Tx, aliases []string, dst Topic, extraAlias, now string) error {
	for _, alias := range aliases {
		if alias == dst.Slug {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			dst.ChannelID, dst.ContextEpoch, alias, dst.ID, now,
		); err != nil {
			return err
		}
	}
	if extraAlias != "" && extraAlias != dst.Slug {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			dst.ChannelID, dst.ContextEpoch, extraAlias, dst.ID, now,
		); err != nil {
			return err
		}
	}
	return nil
}

func migrateTopicAliasesOnMergeTx(tx *sql.Tx, src, dst Topic, now string) error {
	oldAliases, err := readTopicAliasesTx(tx, src.ID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, src.ID); err != nil {
		return err
	}
	return rewriteTopicAliasesTx(tx, oldAliases, dst, src.Slug, now)
}

// MergeTopics atomically merges sourceID into targetID (same or cross-channel), moving messages/runs/inbox/approvals/timers/grants, recording slug aliases, and deleting sourceID.
func (s *Store) MergeTopics(sourceID, targetID string) (Topic, error) {
	srcID := strings.TrimSpace(sourceID)
	dstID := strings.TrimSpace(targetID)
	if srcID == "" || dstID == "" {
		return Topic{}, newErr("source and target topic IDs are required", http.StatusBadRequest)
	}
	if srcID == dstID {
		return Topic{}, newErr("cannot merge a topic into itself", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return Topic{}, err
	}
	defer func() { _ = tx.Rollback() }()

	src, dst, err := loadMergeTopicPairTx(tx, srcID, dstID)
	if err != nil {
		return Topic{}, err
	}
	if dst.Status != TopicStatusOngoing {
		return Topic{}, newErr("cannot merge into a closed target topic; reopen it first", http.StatusConflict)
	}
	if src.Incognito != dst.Incognito {
		return Topic{}, newErr("cannot merge an incognito topic with a non-incognito topic", http.StatusConflict)
	}

	if _, err := tx.Exec(
		`UPDATE assistant_messages SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, src.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE topic_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, src.ID,
	); err != nil {
		return Topic{}, err
	}
	for _, q := range []string{
		`UPDATE assistant_inbox SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_approvals SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_external_message_refs SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_widget_actions SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
		`UPDATE assistant_timers SET topic_id = ?, channel_id = ? WHERE topic_id = ?`,
	} {
		if _, err := tx.Exec(q, dst.ID, dst.ChannelID, src.ID); err != nil {
			return Topic{}, err
		}
	}
	if err := migrateSandboxFilesTx(tx, src.ChannelID, dst.ChannelID, src.ID, dst.ID); err != nil {
		return Topic{}, err
	}
	now := registry.NowISO()
	if err := finalizeTopicMergeSideEffectsTx(tx, src, dst, now); err != nil {
		return Topic{}, err
	}
	applyMergedTopicFields(src, &dst, now)
	if _, err := tx.Exec(
		`UPDATE assistant_topics
		 SET status = ?, model = ?, pinned = ?, needs_user = ?, archive_check_count = 0, next_archive_check_at = '', active_mcp_servers = ?, updated_at = ?, closed_at = ?
		 WHERE id = ?`,
		dst.Status, dst.Model, boolToInt(dst.Pinned), boolToInt(dst.NeedsUser), marshalStringSliceJSON(dst.ActiveMCPServers), dst.UpdatedAt, dst.ClosedAt, dst.ID,
	); err != nil {
		return Topic{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topics WHERE id = ?`, src.ID); err != nil {
		return Topic{}, err
	}
	if err := tx.Commit(); err != nil {
		return Topic{}, err
	}
	s.hydrateTopicSessionsLocked(&dst)
	return dst, nil
}

func finalizeTopicMergeSideEffectsTx(tx *sql.Tx, src, dst Topic, now string) error {
	if err := mergeFrontierGrantsTx(tx, src.ChannelID, dst.ChannelID, dst.ContextEpoch, src.ID, dst.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`, src.ChannelID, src.ID); err != nil {
		return err
	}
	if err := mergeTopicBindingsTx(tx, src.ID, dst.ID); err != nil {
		return err
	}
	if err := MergeTopicKeysAndSessionOwnersTx(tx, src.ID, dst.ID); err != nil {
		return err
	}
	if err := MigrateBriefingTopicsOnMergeTx(tx, src.ID, dst.ID); err != nil {
		return err
	}
	if err := migrateTopicAliasesOnMergeTx(tx, src, dst, now); err != nil {
		return err
	}
	if err := rewriteSplitWidgetsOnMergeTx(tx, dst.ChannelID, dst.ContextEpoch, src.ID, dst); err != nil {
		return err
	}
	if src.ChannelID != dst.ChannelID || src.ContextEpoch != dst.ContextEpoch {
		return rewriteSplitWidgetsOnMergeTx(tx, src.ChannelID, src.ContextEpoch, src.ID, dst)
	}
	return nil
}

func mergeFrontierGrantsTx(tx *sql.Tx, srcChannelID, dstChannelID string, dstEpoch int, srcID, dstID string) error {
	var srcExp, dstExp string
	srcErr := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, srcChannelID, srcID).Scan(&srcExp)
	dstErr := tx.QueryRow(`SELECT expires_at FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, dstChannelID, dstID).Scan(&dstExp)
	if errors.Is(srcErr, sql.ErrNoRows) {
		return nil
	}
	if srcErr != nil {
		return srcErr
	}
	if errors.Is(dstErr, sql.ErrNoRows) {
		_, err := tx.Exec(
			`UPDATE assistant_frontier_grants SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
			dstID, dstChannelID, dstEpoch, srcChannelID, srcID,
		)
		return err
	}
	if dstErr != nil {
		return dstErr
	}
	if srcExp > dstExp {
		if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, dstChannelID, dstID); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE assistant_frontier_grants SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE channel_id = ? AND topic_id = ?`,
			dstID, dstChannelID, dstEpoch, srcChannelID, srcID,
		)
		return err
	}
	_, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, srcChannelID, srcID)
	return err
}

type splitWidgetRow struct {
	id  int64
	raw string
}

func loadSplitWidgetMessagesTx(tx *sql.Tx, channelID string, epoch int) ([]splitWidgetRow, error) {
	rows, err := tx.Query(
		`SELECT id, widgets_json FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND widgets_json LIKE '%topic_split%'`,
		channelID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var list []splitWidgetRow
	for rows.Next() {
		var mw splitWidgetRow
		if err := rows.Scan(&mw.id, &mw.raw); err != nil {
			return nil, err
		}
		list = append(list, mw)
	}
	return list, rows.Err()
}

func rewriteSplitWidgetsOnMergeTx(tx *sql.Tx, channelID string, epoch int, srcID string, dst Topic) error {
	list, err := loadSplitWidgetMessagesTx(tx, channelID, epoch)
	if err != nil {
		return err
	}
	for _, mw := range list {
		updated, changed := rewriteSplitWidgetPayload(mw.raw, srcID, dst)
		if !changed {
			continue
		}
		if _, err := tx.Exec(`UPDATE assistant_messages SET widgets_json = ? WHERE id = ?`, updated, mw.id); err != nil {
			return err
		}
	}
	return nil
}

func rewriteSplitWidgetPayload(rawJSON, srcID string, dst Topic) (string, bool) {
	if !strings.Contains(rawJSON, srcID) {
		return rawJSON, false
	}
	var widgets []WidgetPayload
	if json.Unmarshal([]byte(rawJSON), &widgets) != nil {
		return rawJSON, false
	}
	out := make([]WidgetPayload, 0, len(widgets))
	changed := false
	for _, w := range widgets {
		if w.Kind != "topic_split" {
			out = append(out, w)
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			out = append(out, w)
			continue
		}
		rawParts, ok := dataMap["parts"].([]any)
		if !ok {
			out = append(out, w)
			continue
		}
		seen := make(map[string]bool)
		var nextParts []any
		for _, item := range rawParts {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tid, _ := pm["topic_id"].(string)
			if tid == srcID {
				pm["topic_id"] = dst.ID
				pm["slug"] = dst.Slug
				pm["title"] = dst.Title
				tid = dst.ID
				changed = true
			}
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			nextParts = append(nextParts, pm)
		}
		if len(nextParts) > 1 {
			dataMap["parts"] = nextParts
			w.Data = dataMap
			out = append(out, w)
		} else {
			changed = true
		}
	}
	if !changed {
		return rawJSON, false
	}
	if len(out) == 0 {
		return "", true
	}
	enc, err := json.Marshal(out)
	if err != nil {
		return rawJSON, false
	}
	return string(enc), true
}
