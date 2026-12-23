package assistant

import (
	"cmp"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func normalizeNotificationsConfig(n NotificationsConfig) NotificationsConfig {
	n.FleetBaseURL = strings.TrimRight(strings.TrimSpace(n.FleetBaseURL), "/")
	if n.NotifyApprovals == nil {
		t := true
		n.NotifyApprovals = &t
	}
	switch strings.ToLower(strings.TrimSpace(n.MinPriority)) {
	case "low", "normal", "urgent":
		n.MinPriority = strings.ToLower(strings.TrimSpace(n.MinPriority))
	default:
		n.MinPriority = "normal"
	}
	if n.AsyncNotifyMinSeconds <= 0 {
		n.AsyncNotifyMinSeconds = DefaultAsyncNotifyMinSec
	} else {
		n.AsyncNotifyMinSeconds = min(n.AsyncNotifyMinSeconds, 3600)
	}
	if n.OutboxBatchMinutes == nil {
		d := DefaultOutboxBatchMinutes
		n.OutboxBatchMinutes = &d
	} else {
		v := max(0, min(*n.OutboxBatchMinutes, MaxOutboxBatchMinutes))
		n.OutboxBatchMinutes = &v
	}
	return n
}

func effectiveOutboxBatchWindow(n NotificationsConfig) time.Duration {
	if n.OutboxBatchMinutes == nil {
		return time.Duration(DefaultOutboxBatchMinutes) * time.Minute
	}
	if *n.OutboxBatchMinutes <= 0 {
		return 0
	}
	return time.Duration(min(*n.OutboxBatchMinutes, MaxOutboxBatchMinutes)) * time.Minute
}

func normalizeDiscordConfig(d DiscordConfig) DiscordConfig {
	d.BotTokenOPRef = strings.TrimSpace(d.BotTokenOPRef)
	d.AuthorizedUserID = strings.TrimSpace(d.AuthorizedUserID)
	d.GuildID = strings.TrimSpace(d.GuildID)
	d.CategoryName = cmp.Or(strings.TrimSpace(d.CategoryName), DefaultDiscordCategoryName)
	d.FleetBaseURL = strings.TrimRight(strings.TrimSpace(d.FleetBaseURL), "/")
	if d.AutoSyncChannels == nil {
		t := true
		d.AutoSyncChannels = &t
	}
	if d.AllowApprovals == nil {
		t := true
		d.AllowApprovals = &t
	}
	if len(d.Channels) > 0 {
		clean := make(map[string]string, len(d.Channels))
		for k, v := range d.Channels {
			ck := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(k, "#")))
			cv := strings.TrimSpace(v)
			if ck != "" && cv != "" {
				clean[ck] = cv
			}
		}
		d.Channels = clean
	}
	return d
}

// ValidateDiscordConfig validates DiscordConfig when enabled.
func ValidateDiscordConfig(d DiscordConfig) error {
	d = normalizeDiscordConfig(d)
	if !d.Enabled {
		return nil
	}
	if !strings.HasPrefix(d.BotTokenOPRef, "op://") {
		return newErr("discord.bot_token_op_ref must be an op:// 1Password reference", http.StatusBadRequest)
	}
	if !discordSnowflakeRE.MatchString(d.AuthorizedUserID) {
		return newErr("discord.authorized_user_id must be a numeric Discord user ID (15-22 digits)", http.StatusBadRequest)
	}
	if d.GuildID != "" && !discordSnowflakeRE.MatchString(d.GuildID) {
		return newErr("discord.guild_id must be a numeric Discord server ID (15-22 digits)", http.StatusBadRequest)
	}
	for ch, id := range d.Channels {
		if !discordSnowflakeRE.MatchString(id) {
			return newErr(fmt.Sprintf("discord.channels[%q] must be a numeric Discord channel ID", ch), http.StatusBadRequest)
		}
	}
	return nil
}
