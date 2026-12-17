package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) hasConversationBinding(topicID string) bool {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	bindings, err := e.store.ListTopicBindings(topicID)
	if err != nil {
		return false
	}
	for _, b := range bindings {
		switch b.Provider {
		case "agent", "github", "infra":
			continue
		default:
			if b.ChannelID != "" {
				return true
			}
		}
	}
	return false
}

func detectConversationSnapshotUpdate(b TopicBinding, snap conversationReadSnapshot) (latestTS string, latestMsg conversationReadMessage, hasNew, hasResReaction bool) {
	latestTS = b.LastTS
	for _, m := range snap.Messages {
		if compareConversationTS(m.TS, latestTS) > 0 {
			hasNew = true
			latestTS = m.TS
			latestMsg = m
		}
		if m.TS == b.RootTS || (b.ThreadTS != "" && m.TS == b.ThreadTS) {
			for _, r := range m.Reactions {
				if isResolutionEmojiName(r.Name) && r.Count > 0 {
					hasResReaction = true
				}
			}
		}
	}
	return latestTS, latestMsg, hasNew, hasResReaction
}

func (e *Engine) tryClearCaughtUpConversationTopic(ctx context.Context, b TopicBinding, snap conversationReadSnapshot) {
	if e == nil || e.store == nil || snap.LastRead == "" || b.LastTS == "" {
		return
	}
	if compareConversationTS(snap.LastRead, b.LastTS) < 0 {
		return
	}
	top, err := e.store.GetTopic(b.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing || !top.NeedsUser {
		return
	}
	ts, ok := parseMessageTime(top.UpdatedAt)
	if !ok || time.Since(ts) < convReadClearMinAge {
		return
	}
	provLabel := cmp.Or(b.Provider, "external")
	e.clearConversationSelfAttention(ctx, *top, fmt.Sprintf("Auto-cleared attention: caught up in %s.", provLabel))
}

func (e *Engine) reconcileConversationTopicBinding(ctx context.Context, b TopicBinding) {
	switch b.Provider {
	case "", "agent", "github", "infra":
		return
	}
	snap := e.fetchConversationSnapshot(ctx, b)
	latestTS, latestMsg, hasNew, hasResReaction := detectConversationSnapshotUpdate(b, snap)
	if !hasNew && !hasResReaction {
		e.tryClearCaughtUpConversationTopic(ctx, b, snap)
		return
	}
	signal := "reply"
	if hasResReaction && !hasNew {
		signal = "reaction"
	}
	synth := events.Event{
		Type:    b.Provider + "." + signal,
		Source:  "conversation_reconcile",
		Subject: b.Subject,
		Title:   fmt.Sprintf("Conversation update in %s", b.ChannelID),
		Summary: truncateText(cmp.Or(latestMsg.Text, "New activity or reaction in conversation"), 240),
		Actor:   cmp.Or(latestMsg.AuthorName, latestMsg.User),
		Payload: map[string]any{
			"conversation": map[string]any{
				"provider":      b.Provider,
				"account":       b.Account,
				"channel_id":    b.ChannelID,
				"channel_type":  b.ChannelType,
				"thread_id":     b.ThreadTS,
				"root_id":       b.RootTS,
				"message_id":    latestTS,
				"signal":        signal,
				"is_resolution": hasResReaction && !hasNew,
				"read_tool":     b.ReadTool,
			},
		},
	}
	_ = e.evaluateConversationTopicResolution(ctx, b, synth, snap)
}

func (e *Engine) reconcileOpenConversationTopics(ctx context.Context, topics []Topic) []Topic {
	if e == nil || e.store == nil || len(topics) == 0 {
		return topics
	}
	rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	kept := make([]Topic, 0, len(topics))
	for _, t := range topics {
		if rCtx.Err() != nil {
			kept = append(kept, t)
			continue
		}
		bindings, err := e.store.ListTopicBindings(t.ID)
		if err != nil || len(bindings) == 0 {
			kept = append(kept, t)
			continue
		}
		for _, b := range bindings {
			e.reconcileConversationTopicBinding(rCtx, b)
		}
		updated, gErr := e.store.GetTopic(t.ID)
		if gErr == nil && updated != nil && updated.Status == TopicStatusOngoing && updated.NeedsUser {
			kept = append(kept, *updated)
		}
	}
	return kept
}
