package assistant

import (
	"strings"
)

// ListOngoingTriageCandidateTopics returns strictly ongoing topics in active channel epochs for Stage 2 triage matching.
func (s *Store) ListOngoingTriageCandidateTopics(limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 25
	}
	rows, err := queryStoreRows(s, scanTopic,
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE t.status = 'ongoing'
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY t.updated_at DESC, t.rowid DESC
		 LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.hydrateTopicsSessionsLocked(rows)
	s.mu.Unlock()
	return rows, nil
}

func (s *Store) listOngoingConversationBindingsLocked(provider, acct, cleanCh string) ([]TopicBinding, error) {
	rows, err := s.db.Query(
		`SELECT tb.topic_id, tb.provider, tb.account, tb.channel_id, tb.channel_name, tb.channel_type, tb.thread_ts, tb.root_ts, tb.last_ts, tb.subject, tb.read_tool, tb.updated_at
		 FROM assistant_topic_bindings tb
		 JOIN assistant_topics t ON t.id = tb.topic_id
		 WHERE LOWER(tb.provider) = ?
		   AND (? = '' OR LOWER(tb.account) = ?)
		   AND LOWER(tb.channel_id) = ?
		   AND t.status = 'ongoing'
		 ORDER BY tb.updated_at DESC, tb.topic_id ASC`,
		provider, strings.ToLower(strings.TrimSpace(acct)), strings.ToLower(strings.TrimSpace(acct)), cleanCh,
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

// FindOngoingTopicsByConversation finds ongoing topics bound to an exact external thread or DM conversation.
// Threaded events never fall back to threadless public channel bindings.
func (s *Store) FindOngoingTopicsByConversation(provider, account, channelID, threadTS, msgTS string) ([]TopicBinding, error) {
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	cleanCh := strings.ToLower(strings.TrimSpace(channelID))
	cleanThread := strings.TrimSpace(threadTS)
	if s == nil || s.db == nil || cleanProv == "" || cleanCh == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.listOngoingConversationBindingsLocked(cleanProv, account, cleanCh)
	if err != nil {
		return nil, err
	}
	if cleanThread != "" {
		var exact []TopicBinding
		for _, b := range all {
			if strings.TrimSpace(b.ThreadTS) == cleanThread || strings.TrimSpace(b.RootTS) == cleanThread {
				exact = append(exact, b)
			}
		}
		return exact, nil
	}
	cleanMsg := strings.TrimSpace(msgTS)
	if cleanMsg != "" {
		for _, b := range all {
			if (b.ThreadTS != "" && b.ThreadTS == cleanMsg) || (b.RootTS != "" && b.RootTS == cleanMsg) {
				return []TopicBinding{b}, nil
			}
		}
	}
	var directOrDM []TopicBinding
	for _, b := range all {
		ct := strings.ToLower(strings.TrimSpace(b.ChannelType))
		isPublicRoom := (cleanProv == "slack" || cleanProv == "discord") && ct != "im" && ct != "mpim" && ct != "dm"
		if !isPublicRoom {
			directOrDM = append(directOrDM, b)
		}
	}
	return directOrDM, nil
}
