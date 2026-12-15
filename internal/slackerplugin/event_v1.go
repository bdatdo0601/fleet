package slackerplugin

import (
	"cmp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// normalizeSlackerEvent populates canonical fleet.event.v1 envelope metadata on outbox events.
func normalizeSlackerEvent(ev events.Event) events.Event {
	if ev.CreatedAt == "" {
		ev.CreatedAt = registry.NowISO()
	}
	if ev.OccurredAt == "" {
		ev.OccurredAt = ev.CreatedAt
	}
	ev.SchemaVersion = cmp.Or(strings.TrimSpace(ev.SchemaVersion), events.SchemaVersionV1)
	ev.Kind = events.NormalizeEventKind(ev.Kind, ev.Type, ev.Payload)
	if ev.Visibility == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), "slack.") {
		ev.Visibility = "private"
	}
	if ev.URL == "" && ev.Payload != nil {
		ev.URL = cmp.Or(strArg(ev.Payload, "permalink"), strArg(ev.Payload, "channel_url"))
		if ev.URL == "" {
			if conv, ok := ev.Payload["conversation"].(map[string]any); ok {
				ev.URL = cmp.Or(strArg(conv, "permalink"), strArg(conv, "channel_url"))
			}
		}
	}
	if ev.Entity == nil && ev.Payload != nil {
		acct := strArg(ev.Payload, "account")
		chID := strArg(ev.Payload, "channel_id")
		thID := cmp.Or(strArg(ev.Payload, "thread_id"), strArg(ev.Payload, "thread_ts"), strArg(ev.Payload, "ts"))
		if conv, ok := ev.Payload["conversation"].(map[string]any); ok {
			acct = cmp.Or(acct, strArg(conv, "account"))
			chID = cmp.Or(chID, strArg(conv, "channel_id"))
			thID = cmp.Or(thID, strArg(conv, "thread_id"), strArg(conv, "root_id"))
		}
		if acct != "" || chID != "" || thID != "" {
			ev.Entity = &events.EventEntity{
				Provider:  "slack",
				Account:   acct,
				ChannelID: chID,
				ThreadID:  thID,
			}
		}
	}
	return ev
}
