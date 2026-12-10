package assistant

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

// WidgetActionSelection identifies which message widget/button was invoked by a user action.
type WidgetActionSelection struct {
	MessageID   int64  `json:"message_id"`
	WidgetIndex int    `json:"widget_index"`
	Label       string `json:"label,omitempty"`
	ButtonID    string `json:"button_id,omitempty"`
	ChoiceIndex *int   `json:"choice_index,omitempty"`
}

var reHTMLFleetAction = regexp.MustCompile(`(?i)(window\.fleet\.(submit|sendPrompt)|data-fleet-action\s*=)`)

func htmlHasInteractiveFleetAction(html string) bool {
	return reHTMLFleetAction.MatchString(html)
}

func widgetIsActionable(w WidgetPayload) bool {
	switch strings.ToLower(strings.TrimSpace(w.Kind)) {
	case "choices":
		_, _, ok := lookupWidgetChoice(w, 0)
		return ok
	case "a2ui":
		dataMap, _ := w.Data.(map[string]any)
		return uidsl.HasA2UIInteractiveElements(dataMap)
	case "html":
		return w.ActionState != nil || htmlHasInteractiveFleetAction(w.HTML)
	default:
		return false
	}
}

func widgetStateStatus(st *uidsl.WidgetActionState) string {
	if st == nil {
		return uidsl.WidgetActionStatusOpen
	}
	return cmp.Or(strings.ToLower(strings.TrimSpace(st.Status)), uidsl.WidgetActionStatusOpen)
}

func widgetStateIsOpen(st *uidsl.WidgetActionState) bool {
	return widgetStateStatus(st) == uidsl.WidgetActionStatusOpen
}

func widgetStateIsOverdue(st *uidsl.WidgetActionState, now time.Time) bool {
	if st == nil || !widgetStateIsOpen(st) || strings.TrimSpace(st.ExpiresAt) == "" {
		return false
	}
	exp, ok := parseMessageTime(st.ExpiresAt)
	if !ok {
		return false
	}
	return !now.Before(exp)
}

func applyWidgetActionTTLArg(wp *WidgetPayload, args map[string]any, now time.Time) {
	if wp == nil || args == nil {
		return
	}
	rawTTL, hasTTL := args["ttl_minutes"]
	if !hasTTL || rawTTL == nil {
		return
	}
	ttl := intArg(args, "ttl_minutes", 0)
	st := &uidsl.WidgetActionState{
		Status: uidsl.WidgetActionStatusOpen,
	}
	if ttl > 0 {
		clamped := min(ttl, MaxWidgetActionTTLMinutes)
		st.ExpiresAt = now.UTC().Add(time.Duration(clamped) * time.Minute).Format(time.RFC3339)
	}
	wp.ActionState = st
}

func (e *Engine) prepareTurnWidgetActions(cfg Config, now time.Time, widgets []WidgetPayload) []int {
	if len(widgets) == 0 {
		return nil
	}
	ttlMins := effectiveWidgetActionTTLMinutes(cfg)
	var idxs []int
	for i := range widgets {
		if !widgetIsActionable(widgets[i]) {
			continue
		}
		if widgets[i].ActionState == nil {
			st := &uidsl.WidgetActionState{Status: uidsl.WidgetActionStatusOpen}
			if ttlMins > 0 {
				st.ExpiresAt = now.UTC().Add(time.Duration(ttlMins) * time.Minute).Format(time.RFC3339)
			}
			widgets[i].ActionState = st
		} else if strings.TrimSpace(widgets[i].ActionState.Status) == "" {
			widgets[i].ActionState.Status = uidsl.WidgetActionStatusOpen
		}
		idxs = append(idxs, i)
	}
	return idxs
}

func (e *Engine) registerMessageWidgetActions(ctx context.Context, msg Message, actionableIdxs []int) {
	if e == nil || e.store == nil || msg.ID <= 0 || len(actionableIdxs) == 0 {
		return
	}
	rows := make([]WidgetActionRow, 0, len(actionableIdxs))
	createdAt := cmp.Or(strings.TrimSpace(msg.CreatedAt), e.nowUTC().Format(time.RFC3339))
	for _, idx := range actionableIdxs {
		if idx < 0 || idx >= len(msg.Widgets) {
			continue
		}
		var expiresAt string
		if st := msg.Widgets[idx].ActionState; st != nil {
			expiresAt = st.ExpiresAt
		}
		rows = append(rows, WidgetActionRow{
			MessageID:   msg.ID,
			WidgetIndex: idx,
			ChannelID:   msg.ChannelID,
			TopicID:     msg.TopicID,
			Status:      uidsl.WidgetActionStatusOpen,
			ExpiresAt:   expiresAt,
			CreatedAt:   createdAt,
		})
	}
	if len(rows) > 0 {
		e.warnErr("insert widget actions failed", e.store.InsertWidgetActions(rows), "message_id", msg.ID)
	}
	if strings.TrimSpace(msg.TopicID) != "" && len(rows) > 0 {
		e.resolveOpenWidgetActionsForTopicExcluding(
			ctx,
			msg.TopicID,
			msg.ID,
			uidsl.WidgetActionStatusSuperseded,
			"Superseded by newer action",
			"assistant",
			"",
		)
	}
}

func (e *Engine) publishMessageWidgetsUpdated(msg Message) {
	e.publishEvent(StreamEvent{
		Type:      "message.updated",
		ChannelID: msg.ChannelID,
		TopicID:   msg.TopicID,
		Data: map[string]any{
			"id":       msg.ID,
			"topic_id": msg.TopicID,
			"widgets":  msg.Widgets,
		},
	})
}

func (e *Engine) expireOverdueWidgetsLocked(msg *Message, selIdx int, now time.Time, nowISO string) bool {
	var expiredKeys [][2]int64
	for i := range msg.Widgets {
		if !widgetIsActionable(msg.Widgets[i]) {
			continue
		}
		if i == selIdx || widgetStateIsOverdue(msg.Widgets[i].ActionState, now) {
			prevExp := ""
			if msg.Widgets[i].ActionState != nil {
				prevExp = msg.Widgets[i].ActionState.ExpiresAt
			}
			msg.Widgets[i].ActionState = &uidsl.WidgetActionState{
				Status:     uidsl.WidgetActionStatusExpired,
				Reason:     "Action expired",
				ResolvedBy: "ttl",
				ExpiresAt:  prevExp,
				ResolvedAt: nowISO,
			}
			expiredKeys = append(expiredKeys, [2]int64{msg.ID, int64(i)})
		}
	}
	if err := e.store.UpdateMessageWidgets(msg.ID, msg.Widgets); err != nil {
		return false
	}
	_, _ = e.store.MarkWidgetActionsResolved(expiredKeys, uidsl.WidgetActionStatusExpired, "", "Action expired", "ttl", nowISO)
	return true
}

func (e *Engine) supersedeSiblingWidgetsLocked(msg *Message, selIdx int, resolvedBy, nowISO string) [][2]int64 {
	var keys [][2]int64
	for i := range msg.Widgets {
		if i == selIdx || !widgetIsActionable(msg.Widgets[i]) || !widgetStateIsOpen(msg.Widgets[i].ActionState) {
			continue
		}
		otherExp := ""
		if msg.Widgets[i].ActionState != nil {
			otherExp = msg.Widgets[i].ActionState.ExpiresAt
		}
		msg.Widgets[i].ActionState = &uidsl.WidgetActionState{
			Status:     uidsl.WidgetActionStatusSuperseded,
			Reason:     "Another action selected",
			ResolvedBy: resolvedBy,
			ExpiresAt:  otherExp,
			ResolvedAt: nowISO,
		}
		keys = append(keys, [2]int64{msg.ID, int64(i)})
	}
	return keys
}

// ResolveWidgetActionBySelection atomically validates and resolves an interactive widget click.
func (e *Engine) ResolveWidgetActionBySelection(ctx context.Context, sel WidgetActionSelection, resolvedBy, skipDiscordExternalID string) (*Message, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if sel.MessageID <= 0 || sel.WidgetIndex < 0 {
		return nil, newErr("invalid widget action target", http.StatusBadRequest)
	}
	e.widgetActionMu.Lock()
	msg, err := e.store.GetMessageByID(sel.MessageID)
	if err != nil {
		e.widgetActionMu.Unlock()
		return nil, err
	}
	if msg == nil || sel.WidgetIndex >= len(msg.Widgets) {
		e.widgetActionMu.Unlock()
		return nil, newErr("widget action target not found", http.StatusNotFound)
	}
	target := &msg.Widgets[sel.WidgetIndex]
	if !widgetIsActionable(*target) {
		e.widgetActionMu.Unlock()
		return nil, newErr("widget has no interactive actions", http.StatusBadRequest)
	}

	now := e.nowUTC()
	nowISO := now.Format(time.RFC3339)

	if widgetStateIsOverdue(target.ActionState, now) {
		persisted := e.expireOverdueWidgetsLocked(msg, sel.WidgetIndex, now, nowISO)
		e.widgetActionMu.Unlock()
		if persisted {
			e.publishMessageWidgetsUpdated(*msg)
			e.syncDiscordWidgetActionsAsync(ctx, []Message{*msg}, skipDiscordExternalID)
		}
		return nil, newErr("Action has expired", http.StatusConflict)
	}

	if !widgetStateIsOpen(target.ActionState) {
		e.widgetActionMu.Unlock()
		return nil, newErr("Action is no longer active", http.StatusConflict)
	}

	prevExp := ""
	if target.ActionState != nil {
		prevExp = target.ActionState.ExpiresAt
	}
	cleanBy := cmp.Or(strings.TrimSpace(resolvedBy), "web")
	cleanLabel := strings.TrimSpace(sel.Label)
	var selIdxCopy *int
	if sel.ChoiceIndex != nil {
		v := *sel.ChoiceIndex
		selIdxCopy = &v
	}
	target.ActionState = &uidsl.WidgetActionState{
		Status:        uidsl.WidgetActionStatusSelected,
		SelectedLabel: cleanLabel,
		SelectedIndex: selIdxCopy,
		ButtonID:      strings.TrimSpace(sel.ButtonID),
		ResolvedBy:    cleanBy,
		ExpiresAt:     prevExp,
		ResolvedAt:    nowISO,
	}

	supersededKeys := e.supersedeSiblingWidgetsLocked(msg, sel.WidgetIndex, cleanBy, nowISO)
	if err := e.store.UpdateMessageWidgets(msg.ID, msg.Widgets); err != nil {
		e.widgetActionMu.Unlock()
		return nil, err
	}
	_, _ = e.store.MarkWidgetActionsResolved([][2]int64{{msg.ID, int64(sel.WidgetIndex)}}, uidsl.WidgetActionStatusSelected, cleanLabel, "", cleanBy, nowISO)
	if len(supersededKeys) > 0 {
		_, _ = e.store.MarkWidgetActionsResolved(supersededKeys, uidsl.WidgetActionStatusSuperseded, "", "Another action selected", cleanBy, nowISO)
	}
	e.widgetActionMu.Unlock()
	e.publishMessageWidgetsUpdated(*msg)
	e.syncDiscordWidgetActionsAsync(ctx, []Message{*msg}, skipDiscordExternalID)
	return msg, nil
}

// ResolveOpenWidgetActionsForTopic transitions all open widget actions in topicID to status.
func (e *Engine) ResolveOpenWidgetActionsForTopic(ctx context.Context, topicID, status, reason, resolvedBy, skipDiscordExternalID string) int {
	return e.resolveOpenWidgetActionsForTopicExcluding(ctx, topicID, 0, status, reason, resolvedBy, skipDiscordExternalID)
}

func (e *Engine) resolveOpenWidgetActionsForTopicExcluding(ctx context.Context, topicID string, excludeMsgID int64, status, reason, resolvedBy, skipDiscordExternalID string) int {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return 0
	}
	rows, err := e.store.ListOpenWidgetActionsByTopic(topicID, excludeMsgID)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return e.resolveWidgetActionRows(ctx, rows, status, reason, resolvedBy, skipDiscordExternalID)
}

// SupersedeOpenWidgetActionsOnReply marks older open widget actions in the same topic (or unscoped channel) as superseded.
func (e *Engine) SupersedeOpenWidgetActionsOnReply(ctx context.Context, channelID, topicID string, excludeMsgID, beforeMsgID int64, resolvedBy string) int {
	if e == nil || e.store == nil {
		return 0
	}
	var (
		rows []WidgetActionRow
		err  error
	)
	if strings.TrimSpace(topicID) != "" {
		rows, err = e.store.ListOpenWidgetActionsByTopic(topicID, excludeMsgID)
	} else {
		rows, err = e.store.ListOpenWidgetActionsByChannelUnscoped(channelID, beforeMsgID)
	}
	if err != nil || len(rows) == 0 {
		return 0
	}
	filtered := rows[:0]
	for _, r := range rows {
		if excludeMsgID > 0 && r.MessageID == excludeMsgID {
			continue
		}
		if beforeMsgID > 0 && r.MessageID >= beforeMsgID {
			continue
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return 0
	}
	return e.resolveWidgetActionRows(ctx, filtered, uidsl.WidgetActionStatusSuperseded, "Superseded by follow-up reply", cmp.Or(strings.TrimSpace(resolvedBy), "reply"), "")
}

// ResolveOpenWidgetActionsForChannel transitions all open widget actions in channelID to status.
func (e *Engine) ResolveOpenWidgetActionsForChannel(ctx context.Context, channelID, status, reason, resolvedBy string) int {
	if e == nil || e.store == nil || strings.TrimSpace(channelID) == "" {
		return 0
	}
	rows, err := e.store.ListOpenWidgetActionsByChannel(channelID)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return e.resolveWidgetActionRows(ctx, rows, status, reason, resolvedBy, "")
}

// SweepExpiredWidgetActions finds overdue open widget actions, marks them expired, and notifies UI + Discord.
func (e *Engine) SweepExpiredWidgetActions(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	rows, err := e.store.ListExpiredOpenWidgetActions(now.UTC().Format(time.RFC3339), 50)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return e.resolveWidgetActionRows(ctx, rows, uidsl.WidgetActionStatusExpired, "Action expired", "ttl", "")
}

func (e *Engine) resolveWidgetActionRows(ctx context.Context, rows []WidgetActionRow, status, reason, resolvedBy, skipDiscordExternalID string) int {
	if e == nil || e.store == nil || len(rows) == 0 {
		return 0
	}
	byMsg := make(map[int64][]WidgetActionRow)
	var msgIDs []int64
	for _, r := range rows {
		if _, seen := byMsg[r.MessageID]; !seen {
			msgIDs = append(msgIDs, r.MessageID)
		}
		byMsg[r.MessageID] = append(byMsg[r.MessageID], r)
	}
	slices.Sort(msgIDs)

	nowISO := e.nowUTC().Format(time.RFC3339)
	cleanReason := strings.TrimSpace(reason)
	cleanBy := strings.TrimSpace(resolvedBy)
	var allKeys [][2]int64
	var updatedMsgs []Message

	e.widgetActionMu.Lock()
	for _, msgID := range msgIDs {
		msg, err := e.store.GetMessageByID(msgID)
		if err != nil || msg == nil {
			for _, r := range byMsg[msgID] {
				allKeys = append(allKeys, [2]int64{r.MessageID, int64(r.WidgetIndex)})
			}
			continue
		}
		changed := false
		for _, r := range byMsg[msgID] {
			allKeys = append(allKeys, [2]int64{r.MessageID, int64(r.WidgetIndex)})
			if r.WidgetIndex < 0 || r.WidgetIndex >= len(msg.Widgets) {
				continue
			}
			w := &msg.Widgets[r.WidgetIndex]
			if !widgetIsActionable(*w) || !widgetStateIsOpen(w.ActionState) {
				continue
			}
			prevExp := ""
			if w.ActionState != nil {
				prevExp = w.ActionState.ExpiresAt
			}
			w.ActionState = &uidsl.WidgetActionState{
				Status:     status,
				Reason:     cleanReason,
				ResolvedBy: cleanBy,
				ExpiresAt:  prevExp,
				ResolvedAt: nowISO,
			}
			changed = true
		}
		if changed {
			if uErr := e.store.UpdateMessageWidgets(msg.ID, msg.Widgets); uErr == nil {
				updatedMsgs = append(updatedMsgs, *msg)
			}
		}
	}

	if len(allKeys) > 0 {
		_, _ = e.store.MarkWidgetActionsResolved(allKeys, status, "", cleanReason, cleanBy, nowISO)
	}
	e.widgetActionMu.Unlock()

	for _, msg := range updatedMsgs {
		e.publishMessageWidgetsUpdated(msg)
	}
	if len(updatedMsgs) > 0 {
		e.syncDiscordWidgetActionsAsync(ctx, updatedMsgs, skipDiscordExternalID)
	}
	return len(updatedMsgs)
}
