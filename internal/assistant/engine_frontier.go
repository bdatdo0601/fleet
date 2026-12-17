package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type frontierEscalationArgs struct {
	OriginalPrompt string  `json:"original_prompt"`
	FrontierModel  string  `json:"frontier_model"`
	FallbackModel  string  `json:"fallback_model"`
	Probability    float64 `json:"probability"`
	TopicHint      string  `json:"topic_hint"`
	DailySpendUSD  float64 `json:"daily_spend_usd,omitempty"`
	GrantMaxTurns  int     `json:"grant_max_turns,omitempty"`
	GrantMaxCost   float64 `json:"grant_max_cost,omitempty"`
}

// ActiveTopicFrontierGrant returns the currently valid frontier topic grant for (channelID, topicID), if any.
func (e *Engine) ActiveTopicFrontierGrant(channelID, topicID string) *FrontierGrant {
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(channelID), "general"))
	if err != nil {
		return nil
	}
	g, err := e.store.GetActiveTopicFrontierGrant(ch.ID, topicID, ch.ContextEpoch, time.Now().UTC())
	if err != nil {
		return nil
	}
	return g
}

// RevokeTopicFrontierGrant clears the frontier grant for (channelID, topicID) (or all in channelID if topicID is empty).
func (e *Engine) RevokeTopicFrontierGrant(channelID, topicID string) error {
	clean := cmp.Or(strings.TrimSpace(channelID), "general")
	if err := e.store.DeleteTopicFrontierGrant(clean, topicID); err != nil {
		return err
	}
	e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: clean, TopicID: strings.TrimSpace(topicID)})
	return nil
}

// RetryWithFrontier re-runs a borderline prompt directly on the configured frontier model, optionally granting the topic.
func (e *Engine) RetryWithFrontier(channelID string, replaceMsgID int64, prompt string, grantTopic bool) (InboxEvent, error) {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return InboxEvent{}, newErr("prompt is required", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return InboxEvent{}, err
	}
	var topicID string
	var replyToID int64
	if replaceMsgID > 0 {
		if orig, mErr := e.store.GetMessageByID(replaceMsgID); mErr == nil && orig != nil && orig.ChannelID == ch.ID {
			topicID = orig.TopicID
			replyToID = orig.ReplyToID
		}
	}
	_ = e.store.CancelPendingTopicApprovalsByTool(ch.ID, topicID, FrontierEscalationTool)
	cfg := e.Config()
	if grantTopic {
		exp := formatTimerUTC(time.Now().Add(time.Duration(cfg.Routing.GrantIdleMinutes) * time.Minute))
		if _, gErr := e.store.UpsertFrontierGrant(FrontierGrant{
			ChannelID:    ch.ID,
			TopicID:      topicID,
			ContextEpoch: ch.ContextEpoch,
			TopicSummary: truncateText(prompt, 160),
			TurnsUsed:    0,
			MaxTurns:     cfg.Routing.GrantMaxTurns,
			CostUSD:      0,
			MaxCostUSD:   cfg.Routing.GrantMaxCostUSD,
			ExpiresAt:    exp,
		}); gErr != nil {
			return InboxEvent{}, gErr
		}
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ch.ID, TopicID: topicID})
	}
	payload := map[string]any{
		"content":              prompt,
		"retry_replace_msg_id": replaceMsgID,
		"use_grant":            grantTopic,
	}
	if replyToID > 0 {
		payload["reply_to_id"] = replyToID
	}
	ev, _, err := e.store.EnqueueInboxTopic(ch.ID, topicID, "chat", "", payload, cfg.Models.Frontier)
	if err != nil {
		return InboxEvent{}, err
	}
	e.notify()
	return ev, nil
}

func buildFrontierRetryWidget(prompt, frontierModel string, prob float64) WidgetPayload {
	return WidgetPayload{
		Kind:  "frontier_retry",
		Title: fmt.Sprintf("Borderline complexity (%.0f%%)", prob*100),
		Data: map[string]any{
			"prompt":         prompt,
			"frontier_model": frontierModel,
			"probability":    prob,
		},
	}
}

func (e *Engine) recordTurnGrantUsage(cfg Config, channelID, topicID string, costUSD float64, track bool) {
	if !track {
		return
	}
	exp := formatTimerUTC(time.Now().Add(time.Duration(normalizeRoutingConfig(cfg.Routing).GrantIdleMinutes) * time.Minute))
	if err := e.store.RecordTopicFrontierGrantUsage(channelID, topicID, costUSD, exp); err == nil {
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: channelID, TopicID: topicID})
	}
}

func (e *Engine) pauseForFrontierEscalation(ctx context.Context, ch Channel, esc *frontierEscalationArgs, opts turnOptions) error {
	liveCfg := e.Config()
	if !isUntrustedTurn(opts.TriggerSource, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(liveCfg, opts.AutoApprove, false, opts.TriggerSource, opts.UntrustedEvent, opts.UntrustedEventSet) {
		return e.runAgentTurn(ctx, liveCfg, ch, "chat", esc.OriginalPrompt, cmp.Or(esc.FrontierModel, liveCfg.Models.Frontier), turnOptions{
			EventID:         opts.EventID,
			TopicID:         opts.TopicID,
			ReplyToID:       opts.ReplyToID,
			UserMessageID:   opts.UserMessageID,
			AutoApprove:     true,
			TriggerSource:   opts.TriggerSource,
			TriggerUserText: esc.OriginalPrompt,
		})
	}
	rawArgs, err := json.Marshal(esc)
	if err != nil {
		return err
	}
	apr, err := e.store.CreateApproval(Approval{
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		MessageID: opts.UserMessageID,
		ToolName:  FrontierEscalationTool,
		ArgsJSON:  string(rawArgs),
		Summary:   fmt.Sprintf("Escalate to %s (%.0f%% complex)", esc.FrontierModel, esc.Probability*100),
		RiskLevel: "model",
	})
	if err != nil {
		return err
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data:      map[string]any{"status": "paused_approval"},
	})
	e.publishEvent(StreamEvent{Type: "approval", ChannelID: ch.ID, TopicID: opts.TopicID, Data: apr})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	e.dispatchApprovalNotification(ctx, ch, apr, opts.TriggerSource, false)
	return nil
}
