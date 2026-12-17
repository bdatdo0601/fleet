package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

func sanitizeFleetChannelID(name string) string {
	raw := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "#")))
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if valid {
			b.WriteRune(r)
			prevDash = false
			continue
		}
		if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

func resolveDiscordGuildID(ctx context.Context, api *discordAPI, tok string, cfg DiscordConfig) (string, error) {
	if cfg.GuildID != "" {
		return cfg.GuildID, nil
	}
	guilds, err := api.GetCurrentUserGuilds(ctx, tok)
	if err != nil {
		return "", err
	}
	switch len(guilds) {
	case 0:
		return "", newErr("Discord bot is not in any server yet; invite the bot to your server first", http.StatusBadRequest)
	case 1:
		return guilds[0].ID, nil
	default:
		choices := make([]string, 0, len(guilds))
		for _, g := range guilds {
			choices = append(choices, fmt.Sprintf("%s (%s)", cmp.Or(g.Name, "server"), g.ID))
		}
		return "", newErr("Discord bot is in multiple servers ("+strings.Join(choices, ", ")+"); set discord.guild_id", http.StatusBadRequest)
	}
}

func ensureDiscordCategory(ctx context.Context, api *discordAPI, tok, guildID, categoryName string, guildChannels []discordChannel) (discordChannel, error) {
	for _, ch := range guildChannels {
		if ch.Type == 4 && strings.EqualFold(strings.TrimSpace(ch.Name), categoryName) {
			return ch, nil
		}
	}
	return api.CreateGuildChannel(ctx, tok, guildID, map[string]any{
		"name": categoryName,
		"type": 4,
	})
}

func indexGuildChannels(guildChannels []discordChannel, categoryID string) (map[string]discordChannel, map[string]discordChannel) {
	byID := make(map[string]discordChannel, len(guildChannels))
	catTextBySlug := make(map[string]discordChannel)
	for _, dc := range guildChannels {
		byID[dc.ID] = dc
		if dc.Type == 0 && dc.ParentID == categoryID {
			if slug := sanitizeFleetChannelID(dc.Name); slug != "" {
				if _, exists := catTextBySlug[slug]; !exists {
					catTextBySlug[slug] = dc
				}
			}
		}
	}
	return byID, catTextBySlug
}

// SyncDiscordChannels reconciles Fleet channels and Discord server channels under the configured category.
func (e *Engine) SyncDiscordChannels(ctx context.Context) (DiscordSyncResult, error) {
	e.discordSyncMu.Lock()
	defer e.discordSyncMu.Unlock()

	cfg := normalizeDiscordConfig(e.Config().Discord)
	if !cfg.Enabled {
		return DiscordSyncResult{}, newErr("discord bot is disabled", http.StatusBadRequest)
	}
	if err := ValidateDiscordConfig(cfg); err != nil {
		return DiscordSyncResult{}, err
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	api := e.discordClient()
	guildID, err := resolveDiscordGuildID(ctx, api, tok, cfg)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	guildChannels, err := api.GetGuildChannels(ctx, tok, guildID)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	cat, err := ensureDiscordCategory(ctx, api, tok, guildID, cfg.CategoryName, guildChannels)
	if err != nil {
		return DiscordSyncResult{}, err
	}
	e.discordMu.Lock()
	e.discordCategoryID = cat.ID
	e.discordMu.Unlock()

	byID, catTextBySlug := indexGuildChannels(guildChannels, cat.ID)

	nextMap := maps.Clone(cfg.Channels)
	if nextMap == nil {
		nextMap = make(map[string]string)
	}
	res := DiscordSyncResult{
		GuildID:      guildID,
		CategoryID:   cat.ID,
		CategoryName: cmp.Or(cat.Name, cfg.CategoryName),
	}

	var sErr error
	guildChannels, sErr = e.syncFleetToDiscord(ctx, api, tok, guildID, cat.ID, byID, catTextBySlug, guildChannels, nextMap, &res)
	if sErr != nil {
		return DiscordSyncResult{}, sErr
	}
	e.syncDiscordToFleet(cat.ID, guildChannels, nextMap, &res)

	res.Channels = maps.Clone(nextMap)
	if guildID != cfg.GuildID || !maps.Equal(nextMap, cfg.Channels) {
		if pErr := e.persistDiscordMapping(guildID, nextMap); pErr != nil {
			return DiscordSyncResult{}, pErr
		}
	}
	if len(res.CreatedInFleet) > 0 {
		e.publishEvent(StreamEvent{Type: "channels_updated"})
	}
	return res, nil
}

func (e *Engine) syncFleetToDiscord(
	ctx context.Context,
	api *discordAPI,
	tok, guildID, categoryID string,
	byID, catTextBySlug map[string]discordChannel,
	guildChannels []discordChannel,
	nextMap map[string]string,
	res *DiscordSyncResult,
) ([]discordChannel, error) {
	fleetChannels, err := e.store.ListChannels()
	if err != nil {
		return nil, err
	}
	for _, fch := range fleetChannels {
		if fch.ID == "events" {
			continue
		}
		if existingID := nextMap[fch.ID]; existingID != "" {
			if _, ok := byID[existingID]; ok {
				continue
			}
		}
		if adopted, ok := catTextBySlug[fch.ID]; ok {
			nextMap[fch.ID] = adopted.ID
			res.AdoptedInDiscord = append(res.AdoptedInDiscord, fch.ID)
			continue
		}
		payload := map[string]any{
			"name":      fch.ID,
			"type":      0,
			"parent_id": categoryID,
		}
		if desc := strings.TrimSpace(fch.Description); desc != "" {
			payload["topic"] = truncateText(desc, 1024)
		}
		created, cErr := api.CreateGuildChannel(ctx, tok, guildID, payload)
		if cErr != nil {
			return nil, cErr
		}
		nextMap[fch.ID] = created.ID
		byID[created.ID] = created
		catTextBySlug[fch.ID] = created
		guildChannels = append(guildChannels, created)
		res.CreatedInDiscord = append(res.CreatedInDiscord, fch.ID)
	}
	return guildChannels, nil
}

func (e *Engine) syncDiscordToFleet(
	categoryID string,
	guildChannels []discordChannel,
	nextMap map[string]string,
	res *DiscordSyncResult,
) {
	mappedDiscordIDs := make(map[string]bool, len(nextMap))
	for _, id := range nextMap {
		mappedDiscordIDs[id] = true
	}
	for _, dc := range guildChannels {
		if dc.Type != 0 || dc.ParentID != categoryID || mappedDiscordIDs[dc.ID] {
			continue
		}
		slug := sanitizeFleetChannelID(dc.Name)
		if slug == "" || slug == "events" || slug == "pings" || nextMap[slug] != "" || e.store.IsChannelDeleted(slug) {
			continue
		}
		if _, uErr := e.store.UpsertChannel(slug, "#"+slug, dc.Topic, ""); uErr != nil {
			continue
		}
		nextMap[slug] = dc.ID
		mappedDiscordIDs[dc.ID] = true
		res.CreatedInFleet = append(res.CreatedInFleet, slug)
	}
}
