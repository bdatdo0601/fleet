package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

// UpsertChannel creates or updates a Fleet channel and triggers Discord auto-sync if needed.
func (e *Engine) UpsertChannel(ctx context.Context, id, title, description, model string) (Channel, error) {
	ch, err := e.store.UpsertChannel(id, title, description, model)
	if err != nil {
		return Channel{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "channels_updated",
		ChannelID: ch.ID,
		Data:      map[string]any{"channel": ch},
	})
	d := e.Config().Discord
	if d.Enabled && (d.AutoSyncChannels == nil || *d.AutoSyncChannels) && d.Channels[ch.ID] == "" {
		e.spawnBG(ctx, 10*time.Second, func(syncCtx context.Context) {
			_, _ = e.SyncDiscordChannels(syncCtx)
		})
	}
	return ch, nil
}

// DeleteChannel cancels active work in id, deletes the channel, removes any Discord mapping, and broadcasts channels_updated.
func (e *Engine) DeleteChannel(ctx context.Context, id string) error {
	cleanID := normalizeChannelIDValue(id)
	if cleanID == "" {
		return newErr("channel id is required", http.StatusBadRequest)
	}
	if cleanID == "general" || cleanID == "events" {
		return newErr(fmt.Sprintf("system channel %q cannot be deleted", cleanID), http.StatusBadRequest)
	}
	_, _, _ = e.CancelChannelRun(cleanID, true)
	if err := e.store.DeleteChannel(cleanID); err != nil {
		return err
	}
	if e.removeDeletedChannelConfig(cleanID) {
		e.notifyDiscordReload()
	}
	e.publishEvent(StreamEvent{
		Type:      "channels_updated",
		ChannelID: cleanID,
		Data:      map[string]any{"deleted": true, "channel_id": cleanID},
	})
	_ = ctx
	return nil
}

// ResetChannel starts a fresh context epoch and optionally clears channel message history,
// leaving unified Fleet Memory untouched.
func (e *Engine) ResetChannel(id string, clearHistory bool) (Channel, error) {
	return e.resetChannelInternal(context.Background(), id, clearHistory, "web")
}

func (e *Engine) resetChannelInternal(ctx context.Context, id string, clearHistory bool, origin string) (Channel, error) {
	_, _, _ = e.CancelChannelRun(id, true)
	type resetExtractSnapshot struct {
		topicID string
		msgs    []Message
	}
	var snapshots []resetExtractSnapshot
	if ch, err := e.store.GetChannel(id); err == nil && ch != nil {
		if tops, tErr := e.store.ListTopics(ch.ID, ch.ContextEpoch, false); tErr == nil {
			for _, t := range tops {
				if t.Incognito {
					continue
				}
				if !clearHistory {
					e.enqueueTopicExtractionAsync(ch.ID, t.ID, ExtractionTriggerReset)
					continue
				}
				maxID := e.store.MaxTopicMessageID(t.ID)
				afterID := e.store.lastExtractedMsgID(t.ID)
				if maxID <= afterID {
					continue
				}
				if msgs, mErr := e.store.ListTopicMessagesRange(t.ID, afterID, maxID); mErr == nil && hasSubstantiveMessages(msgs) {
					snapshots = append(snapshots, resetExtractSnapshot{topicID: t.ID, msgs: msgs})
				}
			}
		}
	}
	var existingAuthGrants []AuthGrant
	if e.store != nil {
		existingAuthGrants = e.ListActiveAuthGrants(id)
	}
	e.ResolveOpenWidgetActionsForChannel(ctx, id, uidsl.WidgetActionStatusExpired, "Channel reset", origin)
	ch, err := e.store.ResetChannelContext(id, clearHistory)
	if err != nil {
		return Channel{}, err
	}
	for _, ag := range existingAuthGrants {
		e.logAuthEvent(
			"hitl.grant_ended",
			ag.ChannelID,
			ag.TopicID,
			cmp.Or(ag.ApprovalID, ag.ChannelID),
			"Domain authorization grant ended",
			fmt.Sprintf("%s %s grant ended (channel reset) — Purpose: %s", ag.Domain, ag.Mode, cmp.Or(ag.Purpose, "(none)")),
			map[string]any{
				"channel_id":  ag.ChannelID,
				"topic_id":    ag.TopicID,
				"domain":      ag.Domain,
				"mode":        ag.Mode,
				"scope":       ag.Scope,
				"purpose":     ag.Purpose,
				"approval_id": ag.ApprovalID,
				"reason":      "channel_reset",
			},
		)
	}
	e.publishEvent(StreamEvent{
		Type:      "channel_reset",
		ChannelID: ch.ID,
		Data:      map[string]any{"channel": ch, "cleared": clearHistory},
	})
	e.publishEvent(StreamEvent{
		Type:      "attention_updated",
		ChannelID: ch.ID,
		Data:      map[string]any{"kind": "channel", "channel_id": ch.ID},
	})
	if !clearHistory {
		e.notifyExtractor()
	} else if len(snapshots) > 0 {
		chID := ch.ID
		e.spawnBG(ctx, 45*time.Second, func(bgCtx context.Context) {
			cfg, cErr := e.resolveRuntimeConfig(bgCtx)
			if cErr != nil || !canRunBackgroundLLM(cfg) {
				return
			}
			for _, snap := range snapshots {
				if _, extErr := e.extractMemoriesFromTranscript(bgCtx, cfg, chID, snap.topicID, "", snap.msgs); extErr != nil {
					e.logExtractor("reset clear-history extraction (topic=%s) failed: %v", snap.topicID, extErr)
				}
			}
		})
	}
	e.clearActiveMCPServers(ch.ID, "")
	if origin != "discord" {
		cfg := e.Config()
		if cfg.Discord.Enabled && cfg.Discord.Channels[ch.ID] != "" {
			e.spawnBG(ctx, 15*time.Second, func(postCtx context.Context) {
				e.postDiscordContextCleared(postCtx, cfg, ch, origin, clearHistory)
			})
		}
	}
	return ch, nil
}

func (e *Engine) resolveWritableChannelID(chID string) string {
	clean := normalizeDigestChannel(chID)
	if clean == "" || clean == "events" || clean == "general" {
		return "general"
	}
	if e != nil && e.store != nil {
		if ch, err := e.store.GetChannel(clean); err == nil && ch != nil {
			return ch.ID
		}
	}
	return "general"
}
