package slackerplugin

import (
	"cmp"
	"net/url"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func strMapVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func inferTeamURLFromSlackURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "app.slack.com" && strings.HasSuffix(host, ".slack.com") {
		return "https://" + host
	}
	return ""
}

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

	var conv map[string]any
	var meta map[string]string
	if ev.Payload != nil {
		if rawConv, ok := ev.Payload["conversation"].(map[string]any); ok {
			conv = rawConv
		}
		if rawMeta, ok := ev.Payload["meta"].(map[string]string); ok {
			meta = rawMeta
		}
	}

	if ev.URL == "" {
		ev.URL = cmp.Or(
			strArg(ev.Payload, "permalink"),
			strArg(ev.Payload, "channel_url"),
			strMapVal(conv, "permalink"),
			strMapVal(conv, "channel_url"),
		)
		if ev.URL == "" && meta != nil {
			ev.URL = cmp.Or(strings.TrimSpace(meta["permalink"]), strings.TrimSpace(meta["channel_url"]))
		}
	}

	acct := cmp.Or(strArg(ev.Payload, "account"), strMapVal(conv, "account"))
	teamID := strArg(ev.Payload, "team_id")
	chID := cmp.Or(strArg(ev.Payload, "channel_id"), strMapVal(conv, "channel_id"))
	chName := cmp.Or(strArg(ev.Payload, "channel_name"), strMapVal(conv, "channel_name"))
	chType := cmp.Or(strArg(ev.Payload, "channel_type"), strMapVal(conv, "channel_type"))
	msgTS := cmp.Or(strArg(ev.Payload, "ts"), strArg(ev.Payload, "message_ts"), strMapVal(conv, "message_id"))
	thID := cmp.Or(strArg(ev.Payload, "thread_id"), strArg(ev.Payload, "thread_ts"), strMapVal(conv, "thread_id"), strMapVal(conv, "root_id"), msgTS)
	if meta != nil {
		acct = cmp.Or(acct, strings.TrimSpace(meta["account"]))
		teamID = cmp.Or(teamID, strings.TrimSpace(meta["team_id"]))
		chID = cmp.Or(chID, strings.TrimSpace(meta["channel_id"]))
		chName = cmp.Or(chName, strings.TrimSpace(meta["channel_name"]))
		msgTS = cmp.Or(msgTS, strings.TrimSpace(meta["message_ts"]))
		thID = cmp.Or(thID, strings.TrimSpace(meta["thread_ts"]))
	}

	if ev.Entity == nil && (acct != "" || chID != "" || thID != "") {
		ev.Entity = &events.EventEntity{
			Provider:  "slack",
			Account:   acct,
			ChannelID: chID,
			ThreadID:  thID,
		}
	}

	if len(ev.Links) == 0 && (chID != "" || ev.URL != "") {
		acctMeta := AccountMeta{
			TeamID:  teamID,
			TeamURL: inferTeamURLFromSlackURL(ev.URL),
		}
		chDisp := ""
		if chName != "" {
			chDisp = FormatChannelDisplay(chName, chType, chID)
		}
		ev.Links = BuildSlackEventLinks(acctMeta, chID, chDisp, msgTS, thID, ev.URL)
	}
	return ev
}
