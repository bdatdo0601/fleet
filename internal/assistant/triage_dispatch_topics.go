package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SetTopicGroupKey sets the normalized grouping key on topicID.
func (s *Store) SetTopicGroupKey(topicID, groupKey string) error {
	cleanID := strings.TrimSpace(topicID)
	cleanKey := truncateText(strings.TrimSpace(groupKey), 160)
	if s == nil || s.db == nil || cleanID == "" || cleanKey == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_topics SET group_key = ? WHERE id = ?`, cleanKey, cleanID)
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

func (e *Engine) matchTopicByGroupKey(it DigestItem, rawGroupKey, sinceISO string) (string, string) {
	for _, gk := range []string{deriveDeterministicGroupKey(it), normalizeLLMGroupKey(rawGroupKey)} {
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

func (e *Engine) validateMatchedTriageTopic(rawTopicID string, candMap map[string]Topic, it DigestItem, rawGroupKey string, now time.Time) (string, string) {
	sinceISO := formatTimerUTC(now.UTC().Add(-24 * time.Hour))
	if tid := strings.TrimSpace(rawTopicID); tid != "" {
		if top, ok := candMap[tid]; ok && topicEligibleForTriageReopen(&top, sinceISO) {
			return top.ID, top.ChannelID
		}
		if top, err := e.store.GetTopic(tid); err == nil && topicEligibleForTriageReopen(top, sinceISO) {
			return top.ID, top.ChannelID
		}
	}
	if topID, chID := e.matchTopicByGroupKey(it, rawGroupKey, sinceISO); topID != "" {
		return topID, chID
	}
	if it.SessionID != "" {
		if matches, err := e.store.FindRecentTopicsBySession(it.SessionID, sinceISO); err == nil && len(matches) > 0 {
			return matches[0].ID, matches[0].ChannelID
		}
	}
	return e.matchTopicByBindings(it.Bindings, sinceISO)
}

func resolveTopicPersistGroupKey(it DigestItem, dec triageDecisionItem) string {
	if dk := deriveDeterministicGroupKey(it); dk != "" {
		return dk
	}
	if lk := normalizeLLMGroupKey(dec.GroupKey); lk != "" {
		if strings.Contains(lk, ":") {
			return lk
		}
		return "llm:" + lk
	}
	return ""
}

func resolveTriageGroupKey(it DigestItem, dec triageDecisionItem, matchedTopicID string) string {
	if matchedTopicID != "" {
		return "topic:" + matchedTopicID
	}
	if gk := resolveTopicPersistGroupKey(it, dec); gk != "" {
		return gk
	}
	return it.ID
}

func (e *Engine) commitDirectTopicBatchCards(top Topic, ch Channel, group []resolvedTriageCard, nowISO string, st *TriageStatus) []resolvedTriageCard {
	var committedGroup []resolvedTriageCard
	for _, g := range group {
		topScore := g.Decision.PriorityScore
		if topScore <= 0 {
			topScore = fallbackPriorityScoreForItem(g.Item, g.Decision.Urgency)
		}
		updated, committed, cErr := e.store.CommitDigestTriageDecision(g.Item.ID, g.Item.Revision, TriageDigestUpdate{
			Status:             DigestStatusNotified,
			SuggestedChannel:   ch.ID,
			EscalatedChannel:   ch.ID,
			EscalatedTopicID:   top.ID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Posted direct update to open topic"),
			PriorityScore:      &topScore,
			PriorityReason:     g.Decision.PriorityReason,
			LiveStatus:         strings.TrimSpace(g.Decision.LiveStatus),
			ReviewedEventCount: g.Item.EventCount,
			ReadSource:         "triage",
			DispositionReason:  "triage_direct_notify",
			NowISO:             nowISO,
		})
		if cErr != nil {
			continue
		}
		if !committed {
			st.StaleConflictsCount++
			e.recordTriageDecisionTrace(g.Item, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", ch.ID, top.ID, 0)
			continue
		}
		e.attachDigestBindings(top.ID, &updated)
		_ = e.store.LinkBriefingTopic(updated.ID, top.ID)
		g.Item = updated
		committedGroup = append(committedGroup, g)
	}
	return committedGroup
}

func (e *Engine) flushDirectTriageTopicBatch(ctx context.Context, group []resolvedTriageCard, mode string, now time.Time, nowISO string, st *TriageStatus) (int, NotificationDecision, string, string, []string) {
	if len(group) == 0 {
		return 0, NotificationDecision{}, "", "", nil
	}
	top, err := e.store.GetTopic(strings.TrimSpace(group[0].TopicID))
	if err != nil || top == nil || top.Status == TopicStatusArchived {
		return 0, NotificationDecision{}, "", "", nil
	}
	ch, err := e.store.GetChannel(top.ChannelID)
	if err != nil || ch == nil || e.resumeTopicByID(*ch, top.ID) == "" {
		return 0, NotificationDecision{}, "", "", nil
	}
	if top.GroupKey == "" {
		if gk := resolveTopicPersistGroupKey(group[0].Item, group[0].Decision); gk != "" {
			_ = e.store.SetTopicGroupKey(top.ID, gk)
		}
	}
	committedGroup := e.commitDirectTopicBatchCards(*top, *ch, group, nowISO, st)
	if len(committedGroup) == 0 {
		return 0, NotificationDecision{}, "", "", nil
	}
	lines, titles, digestIDs, allTrusted := formatDirectTopicBatchLines(committedGroup)
	content := strings.TrimSpace(strings.Join(lines, "\n\n"))
	if !allTrusted && content != "" {
		content = wrapUntrustedEventData(content)
	}
	if msg, aErr := e.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: top.ID, Role: "assistant", Content: content, Source: "triage",
	}); aErr == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: top.ID, Data: msg})
	}
	hasUrgent := triageGroupHasUrgentCard(committedGroup)
	alertDec, actorType, actorID := e.resolveTriageBriefingDeliveryWithGate(ctx, e.Config(), ch.ID, mode, strings.Join(titles, "; "), content, hasUrgent, now, committedGroup)
	for _, g := range committedGroup {
		e.recordTriageDecisionTrace(g.Item, g.Decision, "direct_notify", ch.ID, top.ID, 0)
		e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: top.ID, Data: map[string]any{"action": "notified", "id": g.Item.ID, "item": g.Item}})
	}
	e.recordNotifyDecisionTrace(nil, digestIDs, top.ID, ch.ID, string(alertDec.Action), actorType, actorID, alertDec.Reason)
	return len(committedGroup), alertDec, actorType, actorID, titles
}

func formatDirectTopicBatchLines(committedGroup []resolvedTriageCard) (lines, titles, digestIDs []string, allTrusted bool) {
	allTrusted = true
	lines = make([]string, 0, len(committedGroup))
	titles = make([]string, 0, len(committedGroup))
	digestIDs = make([]string, 0, len(committedGroup))
	for _, g := range committedGroup {
		if !g.Item.IsTrusted() {
			allTrusted = false
		}
		title := cmp.Or(g.Decision.Title, g.Item.Title)
		titles = append(titles, title)
		digestIDs = append(digestIDs, g.Item.ID)
		if summary := strings.TrimSpace(g.Decision.Summary); summary != "" {
			lines = append(lines, fmt.Sprintf("**%s**\n%s", title, summary))
		} else {
			lines = append(lines, fmt.Sprintf("**%s**", title))
		}
	}
	return lines, titles, digestIDs, allTrusted
}

func (s *Store) listConversationChannelBindingsLocked(provider, acct, cleanCh, sinceISO string) ([]TopicBinding, error) {
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	statusClause := `t.status = 'ongoing'`
	args := []any{cleanProv, acct, cleanCh}
	if cleanSince := strings.TrimSpace(sinceISO); cleanSince != "" {
		statusClause = `(t.status = 'ongoing' OR (t.status = 'done' AND t.updated_at >= ?))`
		args = append(args, cleanSince)
	}
	rows, err := s.db.Query(
		`SELECT b.topic_id, b.provider, b.account, b.channel_id, b.channel_name, b.channel_type, b.thread_ts, b.root_ts, b.last_ts, b.subject, b.read_tool, b.created_at, b.updated_at
		 FROM assistant_topic_bindings b
		 JOIN assistant_topics t ON t.id = b.topic_id
		 WHERE LOWER(TRIM(b.provider)) = ?
		   AND b.account = ?
		   AND b.channel_id = ?
		   AND `+statusClause+`
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, b.updated_at DESC`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanTopicBindings(rows)
}

// FindOngoingTopicsByConversation finds ongoing topic bindings matching an external conversation message/thread/DM/channel.
func (s *Store) FindOngoingTopicsByConversation(provider, account, channelID, threadTS, msgTS string) ([]TopicBinding, error) {
	return s.findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, "")
}

// FindRecentTopicsByConversation finds ongoing or recently done (sinceISO) topic bindings matching an external conversation.
func (s *Store) FindRecentTopicsByConversation(provider, account, channelID, threadTS, msgTS, sinceISO string) ([]TopicBinding, error) {
	return s.findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, sinceISO)
}

func (s *Store) findTopicsByConversationSince(provider, account, channelID, threadTS, msgTS, sinceISO string) ([]TopicBinding, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	cleanCh := strings.TrimSpace(channelID)
	if cleanProv == "" || cleanCh == "" {
		return nil, nil
	}
	acct := cmp.Or(strings.ToLower(strings.TrimSpace(account)), "default")
	cleanThread := strings.TrimSpace(threadTS)
	cleanMsg := strings.TrimSpace(msgTS)

	s.mu.Lock()
	all, err := s.listConversationChannelBindingsLocked(cleanProv, acct, cleanCh, sinceISO)
	s.mu.Unlock()
	if err != nil || len(all) == 0 {
		return nil, err
	}

	var exact []TopicBinding
	var fallback []TopicBinding
	for _, b := range all {
		isExact := false
		if cleanThread != "" && (b.ThreadTS == cleanThread || b.RootTS == cleanThread) {
			isExact = true
		}
		if cleanMsg != "" && (b.RootTS == cleanMsg || (b.ThreadTS != "" && b.ThreadTS == cleanMsg)) {
			isExact = true
		}
		if isExact {
			exact = append(exact, b)
			continue
		}
		if b.ChannelType == "im" || b.ChannelType == "mpim" || b.ThreadTS == "" {
			fallback = append(fallback, b)
		}
	}
	if len(exact) > 0 {
		return exact, nil
	}
	if len(fallback) > 5 {
		fallback = fallback[:5]
	}
	return fallback, nil
}
