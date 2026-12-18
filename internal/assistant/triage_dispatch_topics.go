package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// SetTopicGroupKey sets a normalized group_key on an existing topic when blank.
func (s *Store) SetTopicGroupKey(topicID, groupKey string) error {
	cleanID := strings.TrimSpace(topicID)
	cleanGK := strings.TrimSpace(groupKey)
	if s == nil || cleanID == "" || cleanGK == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	_, err := s.db.Exec(
		`UPDATE assistant_topics SET group_key = ? WHERE id = ? AND group_key = ''`,
		cleanGK, cleanID,
	)
	return err
}

// FindRecentTopicByGroupKey finds an ongoing or recently done topic matching groupKey in active channel epochs.
func (s *Store) FindRecentTopicByGroupKey(groupKey, sinceISO string) (*Topic, error) {
	cleanKey := strings.ToLower(strings.TrimSpace(groupKey))
	if s == nil || s.db == nil || cleanKey == "" {
		return nil, nil
	}
	statusClause := `t.status = 'ongoing'`
	args := []any{cleanKey}
	if cleanSince := strings.TrimSpace(sinceISO); cleanSince != "" {
		statusClause = `(t.status = 'ongoing' OR (t.status = 'done' AND t.updated_at >= ?))`
		args = []any{cleanSince, cleanKey}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := scanTopic(s.db.QueryRow(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE `+statusClause+`
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND LOWER(TRIM(t.group_key)) = ?
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC
		 LIMIT 1`,
		args...,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListRecentTriageCandidateTopics returns ongoing topics and done topics updated at/after sinceISO in active channel epochs.
func (s *Store) ListRecentTriageCandidateTopics(sinceISO string, limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 25
	}
	cleanSince := strings.TrimSpace(sinceISO)
	statusClause := `t.status = 'ongoing'`
	var args []any
	if cleanSince != "" {
		statusClause = `(t.status = 'ongoing' OR (t.status = 'done' AND t.updated_at >= ?))`
		args = append(args, cleanSince)
	}
	args = append(args, limit)
	return queryStoreRows(s, scanTopic,
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE `+statusClause+`
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC
		 LIMIT ?`,
		args...,
	)
}

func topicEligibleForTriageReopen(top *Topic, sinceISO string) bool {
	if top == nil || top.Status == TopicStatusArchived {
		return false
	}
	if top.Status == TopicStatusOngoing {
		return true
	}
	return top.Status == TopicStatusDone && top.UpdatedAt >= sinceISO
}

func normalizeLLMGroupKey(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return ""
	}
	clean = strings.ReplaceAll(clean, " ", "_")
	return truncateText(clean, 80)
}

func (e *Engine) matchTopicByGroupKey(pkt DigestPacket, rawGroupKey, sinceISO string) (string, string) {
	for _, gk := range []string{strings.TrimSpace(pkt.TraceKey), normalizeLLMGroupKey(rawGroupKey)} {
		if gk == "" {
			continue
		}
		if top, err := e.store.FindRecentTopicByGroupKey(gk, sinceISO); err == nil && top != nil {
			return top.ID, top.ChannelID
		}
		if !strings.Contains(gk, ":") {
			if top, err := e.store.FindRecentTopicByGroupKey("llm:"+gk, sinceISO); err == nil && top != nil {
				return top.ID, top.ChannelID
			}
		}
	}
	return "", ""
}

func (e *Engine) matchTopicByBindings(bindings []TopicBinding, sinceISO string) (string, string) {
	for _, b := range bindings {
		if b.Provider == "" || b.ChannelID == "" {
			continue
		}
		matches, err := e.store.FindRecentTopicsByConversation(b.Provider, b.Account, b.ChannelID, b.ThreadTS, b.LastTS, sinceISO)
		if err != nil || len(matches) == 0 {
			continue
		}
		if top, tErr := e.store.GetTopic(matches[0].TopicID); tErr == nil && topicEligibleForTriageReopen(top, sinceISO) {
			return top.ID, top.ChannelID
		}
	}
	return "", ""
}

func (e *Engine) validateMatchedTriageTopic(rawTopicID string, candMap map[string]Topic, pkt DigestPacket, rawGroupKey string, now time.Time) (string, string) {
	sinceISO := formatTimerUTC(now.UTC().Add(-24 * time.Hour))
	if tid := strings.TrimSpace(rawTopicID); tid != "" {
		if top, ok := candMap[tid]; ok && topicEligibleForTriageReopen(&top, sinceISO) {
			return top.ID, top.ChannelID
		}
		if top, err := e.store.GetTopic(tid); err == nil && topicEligibleForTriageReopen(top, sinceISO) {
			return top.ID, top.ChannelID
		}
	}
	if topID, chID := e.matchTopicByGroupKey(pkt, rawGroupKey, sinceISO); topID != "" {
		return topID, chID
	}
	if pkt.SessionID != "" {
		if matches, err := e.store.FindRecentTopicsBySession(pkt.SessionID, sinceISO); err == nil && len(matches) > 0 {
			return matches[0].ID, matches[0].ChannelID
		}
	}
	return e.matchTopicByBindings(pkt.Bindings, sinceISO)
}

func resolveTopicPersistGroupKey(pkt DigestPacket, dec triageDecisionItem) string {
	if dk := strings.TrimSpace(pkt.TraceKey); dk != "" {
		return dk
	}
	if lk := normalizeLLMGroupKey(dec.GroupKey); lk != "" {
		if strings.Contains(lk, ":") {
			return lk
		}
		return "llm:" + lk
	}
	return cmp.Or(strings.TrimSpace(pkt.Subject), strings.TrimSpace(pkt.Category))
}

func (s *Store) listConversationChannelBindingsLocked(provider, acct, cleanCh, sinceISO string) ([]TopicBinding, error) {
	rows, err := s.db.Query(
		`SELECT tb.topic_id, tb.provider, tb.account, tb.channel_id, tb.channel_name, tb.channel_type, tb.thread_ts, tb.root_ts, tb.last_ts, tb.subject, tb.read_tool, tb.updated_at
		 FROM assistant_topic_bindings tb
		 JOIN assistant_topics t ON t.id = tb.topic_id
		 WHERE LOWER(tb.provider) = ?
		   AND (? = '' OR LOWER(tb.account) = ?)
		   AND LOWER(tb.channel_id) = ?
		   AND (t.status = 'ongoing' OR (? != '' AND t.status = 'done' AND t.updated_at >= ?))
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END ASC, tb.updated_at DESC, tb.topic_id ASC`,
		provider, strings.ToLower(strings.TrimSpace(acct)), strings.ToLower(strings.TrimSpace(acct)), cleanCh, sinceISO, sinceISO,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []TopicBinding
	for rows.Next() {
		var b TopicBinding
		if sErr := rows.Scan(&b.TopicID, &b.Provider, &b.Account, &b.ChannelID, &b.ChannelName, &b.ChannelType, &b.ThreadTS, &b.RootTS, &b.LastTS, &b.Subject, &b.ReadTool, &b.UpdatedAt); sErr != nil {
			return nil, sErr
		}
		all = append(all, b)
	}
	return all, rows.Err()
}

// FindOngoingTopicsByConversation finds ongoing topics bound to the conversation tuple.
func (s *Store) FindOngoingTopicsByConversation(provider, account, channelID, threadTS, msgTS string) ([]TopicBinding, error) {
	return s.findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, "")
}

// FindRecentTopicsByConversation finds ongoing or recently done topics (sinceISO) bound to the conversation tuple.
func (s *Store) FindRecentTopicsByConversation(provider, account, channelID, threadTS, msgTS, sinceISO string) ([]TopicBinding, error) {
	return s.findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, sinceISO)
}

func (s *Store) findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, sinceISO string) ([]TopicBinding, error) {
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	cleanCh := strings.ToLower(strings.TrimSpace(channelID))
	cleanThread := strings.TrimSpace(threadTS)
	if s == nil || s.db == nil || cleanProv == "" || cleanCh == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.listConversationChannelBindingsLocked(cleanProv, account, cleanCh, sinceISO)
	if err != nil {
		return nil, err
	}
	if cleanThread != "" {
		var exact []TopicBinding
		for _, b := range all {
			if strings.TrimSpace(b.ThreadTS) == cleanThread {
				exact = append(exact, b)
			}
		}
		if len(exact) > 0 {
			return exact, nil
		}
	}
	cleanMsg := strings.TrimSpace(msgTS)
	if cleanMsg != "" && cleanThread == "" {
		for _, b := range all {
			if b.ThreadTS != "" && b.ThreadTS == cleanMsg {
				return []TopicBinding{b}, nil
			}
		}
	}
	if cleanThread != "" {
		var threadless []TopicBinding
		for _, b := range all {
			if strings.TrimSpace(b.ThreadTS) == "" {
				threadless = append(threadless, b)
			}
		}
		return threadless, nil
	}
	return all, nil
}
