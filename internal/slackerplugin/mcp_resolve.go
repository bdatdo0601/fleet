package slackerplugin

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
)

func matchUniqueAccount(runtimes []AccountRuntime, pred func(AccountRuntime) bool) (AccountRuntime, bool) {
	var matched []AccountRuntime
	for _, rt := range runtimes {
		if pred(rt) {
			matched = append(matched, rt)
		}
	}
	if len(matched) == 1 {
		return matched[0], true
	}
	return AccountRuntime{}, false
}

func matchUniqueRuntimeByAccounts(byID map[string]AccountRuntime, acctIDs []string) (AccountRuntime, bool) {
	var matched []AccountRuntime
	seen := make(map[string]bool, len(acctIDs))
	for _, acct := range acctIDs {
		if rt, ok := byID[acct]; ok && !seen[rt.ID] {
			seen[rt.ID] = true
			matched = append(matched, rt)
		}
	}
	if len(matched) == 1 {
		return matched[0], true
	}
	return AccountRuntime{}, false
}

func (s *PluginServer) resolveAccountByRef(runtimes []AccountRuntime, byID map[string]AccountRuntime, channelRef string) (AccountRuntime, bool) {
	ref := ParseSlackRef(channelRef)
	if ref.TeamID != "" {
		if rt, ok := matchUniqueAccount(runtimes, func(rt AccountRuntime) bool {
			return rt.TeamID != "" && strings.EqualFold(rt.TeamID, ref.TeamID)
		}); ok {
			return rt, true
		}
	}
	if ref.WorkspaceHost != "" && ref.WorkspaceHost != "app.slack.com" {
		if rt, ok := matchUniqueAccount(runtimes, func(rt AccountRuntime) bool {
			if rt.TeamURL == "" {
				return false
			}
			u, uErr := url.Parse(rt.TeamURL)
			return uErr == nil && strings.EqualFold(u.Hostname(), ref.WorkspaceHost)
		}); ok {
			return rt, true
		}
	}
	if rt, ok := s.resolveAccountFromMappings(byID, channelRef, ref); ok {
		return rt, true
	}
	return s.resolveAccountFromCache(byID, ref)
}

func (s *PluginServer) resolveAccountFromMappings(byID map[string]AccountRuntime, channelRef string, ref SlackRef) (AccountRuntime, bool) {
	channels, _ := s.store.ListChannels("")
	var accts []string
	rawName := strings.TrimPrefix(channelRef, "#")
	for _, ch := range channels {
		matchID := ref.ChannelID != "" && ch.ChannelID == ref.ChannelID
		matchName := ref.ChannelName != "" && strings.EqualFold(ch.ChannelName, ref.ChannelName)
		matchRaw := ch.ChannelID == channelRef || strings.EqualFold(ch.ChannelName, rawName)
		if matchID || matchName || matchRaw {
			accts = append(accts, ch.Account)
		}
	}
	return matchUniqueRuntimeByAccounts(byID, accts)
}

func (s *PluginServer) resolveAccountFromCache(byID map[string]AccountRuntime, ref SlackRef) (AccountRuntime, bool) {
	if ref.ChannelID != "" {
		if cached, err := s.store.FindSlackChannelsByID(ref.ChannelID); err == nil {
			accts := make([]string, 0, len(cached))
			for _, ch := range cached {
				accts = append(accts, ch.Account)
			}
			if rt, ok := matchUniqueRuntimeByAccounts(byID, accts); ok {
				return rt, true
			}
		}
	}
	if ref.ChannelName != "" {
		if cached, err := s.store.FindSlackChannelsByNameAnyAccount(ref.ChannelName); err == nil {
			accts := make([]string, 0, len(cached))
			for _, ch := range cached {
				accts = append(accts, ch.Account)
			}
			if rt, ok := matchUniqueRuntimeByAccounts(byID, accts); ok {
				return rt, true
			}
		}
	}
	return AccountRuntime{}, false
}

func (s *PluginServer) resolveAccount(accountHint, channelRef string) (AccountRuntime, error) {
	metas, err := s.store.ListAccounts()
	if err != nil {
		return AccountRuntime{}, err
	}
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	if len(runtimes) == 0 {
		return AccountRuntime{}, newSlackerErr("no Slack accounts configured", 400)
	}
	byID := make(map[string]AccountRuntime, len(runtimes))
	for _, rt := range runtimes {
		byID[rt.ID] = rt
	}
	if strings.TrimSpace(accountHint) != "" {
		id, err := NormalizeAccountID(accountHint)
		if err != nil {
			return AccountRuntime{}, err
		}
		rt, ok := byID[id]
		if !ok {
			return AccountRuntime{}, newSlackerErr(fmt.Sprintf("unknown Slack account %q", id), 404)
		}
		return rt, nil
	}
	if strings.TrimSpace(channelRef) != "" {
		if rt, ok := s.resolveAccountByRef(runtimes, byID, channelRef); ok {
			return rt, nil
		}
	}
	if len(runtimes) == 1 {
		return runtimes[0], nil
	}
	if rt, ok := byID[DefaultAccountID]; ok {
		return rt, nil
	}
	return AccountRuntime{}, newSlackerErr("multiple Slack accounts configured; specify account", 400)
}

func (s *PluginServer) findMappedChannel(acctID, chID string) *ChannelMapping {
	if ch, ok, err := s.store.FindChannel(acctID, chID); err == nil && ok {
		return &ch
	}
	return nil
}

func (s *PluginServer) resolveNamedChannelInput(ctx context.Context, rt AccountRuntime, clean, rawChannel string, ref SlackRef) (string, *ChannelMapping, error) {
	targetName := cmp.Or(strings.ToLower(ref.ChannelName), strings.TrimPrefix(strings.ToLower(clean), "#"))
	if channels, lErr := s.store.ListChannels(rt.ID); lErr == nil {
		for i := range channels {
			if strings.EqualFold(channels[i].ChannelName, targetName) {
				ch := channels[i]
				return ch.ChannelID, &ch, nil
			}
		}
	}
	if cached, ok, cErr := s.store.FindSlackChannelByName(rt.ID, targetName); cErr == nil && ok && cached.ChannelID != "" {
		return cached.ChannelID, s.findMappedChannel(rt.ID, cached.ChannelID), nil
	}
	if rt.Tokens.UserToken == "" {
		return clean, nil, nil
	}
	channels, lErr := s.slack.ListUserChannels(ctx, rt.Tokens.UserToken, 500)
	if lErr != nil {
		return "", nil, lErr
	}
	s.identityResolver().CacheChannelList(rt.ID, channels)
	for _, ch := range channels {
		if strings.EqualFold(strings.TrimPrefix(ch.Name, "#"), targetName) || strings.EqualFold(ch.ID, clean) {
			return ch.ID, s.findMappedChannel(rt.ID, ch.ID), nil
		}
	}
	return "", nil, newSlackerErr(fmt.Sprintf("channel %q not found in Slack workspace", rawChannel), 404)
}

func (s *PluginServer) resolveChannelInput(ctx context.Context, rt AccountRuntime, rawChannel string) (chID string, mapped *ChannelMapping, ref SlackRef, err error) {
	clean := strings.TrimSpace(rawChannel)
	if clean == "" {
		return "", nil, SlackRef{}, newSlackerErr("channel is required", 400)
	}
	ref = ParseSlackRef(clean)
	if ref.ChannelID != "" {
		if ref.ChannelName != "" && s.store != nil {
			_ = s.store.UpsertSlackChannel(CachedSlackChannel{
				Account:   rt.ID,
				ChannelID: ref.ChannelID,
				Name:      ref.ChannelName,
			})
		}
		return ref.ChannelID, s.findMappedChannel(rt.ID, ref.ChannelID), ref, nil
	}
	if ref.UserMention != "" {
		dmCh, ok := s.identityResolver().ResolveDMChannelByUserName(ctx, rt, ref.UserMention)
		if !ok {
			return "", nil, ref, newSlackerErr(fmt.Sprintf("DM channel for @%s not found in Slack cache", ref.UserMention), 404)
		}
		return dmCh.ChannelID, s.findMappedChannel(rt.ID, dmCh.ChannelID), ref, nil
	}
	if ch := s.findMappedChannel(rt.ID, clean); ch != nil {
		return ch.ChannelID, ch, ref, nil
	}
	chID, mapped, err = s.resolveNamedChannelInput(ctx, rt, clean, rawChannel, ref)
	return chID, mapped, ref, err
}

func (s *PluginServer) accountMap() map[string]AccountRuntime {
	metas, _ := s.store.ListAccounts()
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	out := make(map[string]AccountRuntime, len(runtimes))
	for _, rt := range runtimes {
		out[rt.ID] = rt
	}
	return out
}

func (s *PluginServer) enrichChannelMappings(channels []ChannelMapping) []ChannelMapping {
	accts := s.accountMap()
	for i := range channels {
		acct := cmp.Or(channels[i].Account, DefaultAccountID)
		if channels[i].ChannelName == "" && s.store != nil {
			if cached, ok, err := s.store.GetSlackChannel(acct, channels[i].ChannelID); err == nil && ok && cached.Name != "" {
				channels[i].ChannelName = cached.Name
			}
		}
		if rt, ok := accts[acct]; ok {
			channels[i].ChannelURL = ChannelURL(rt.AccountMeta, channels[i].ChannelID)
		}
	}
	return channels
}

func mcpResolveStringSlice(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	var out []string
	switch v := raw.(type) {
	case []string:
		out = v
	case []any:
		out = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (s *PluginServer) resolveChannelFromRuntime(ctx context.Context, rt AccountRuntime, cleanID string) (CachedSlackChannel, bool) {
	if m := s.findMappedChannel(rt.ID, cleanID); m != nil && m.ChannelName != "" {
		chType := ""
		if cached, ok, _ := s.store.GetSlackChannel(rt.ID, cleanID); ok {
			chType = cached.ChannelType
		}
		return CachedSlackChannel{Account: rt.ID, ChannelID: cleanID, Name: m.ChannelName, ChannelType: chType}, true
	}
	info := s.identityResolver().ResolveChannel(ctx, rt, cleanID, "")
	if info.Name != "" || info.ChannelType != "" {
		return info, true
	}
	return CachedSlackChannel{}, false
}

func (s *PluginServer) resolveChannelFromCachedAccounts(
	ctx context.Context,
	accts map[string]AccountRuntime,
	cleanID string,
) (CachedSlackChannel, bool) {
	if s.store == nil {
		return CachedSlackChannel{}, false
	}
	cachedList, err := s.store.FindSlackChannelsByID(cleanID)
	if err != nil {
		return CachedSlackChannel{}, false
	}
	var fallback CachedSlackChannel
	var hasFallback bool
	for _, c := range cachedList {
		if rt, ok := accts[c.Account]; ok {
			if m, ok := s.resolveChannelFromRuntime(ctx, rt, cleanID); ok && m.Name != "" {
				return m, true
			}
		}
		if c.Name != "" || c.ChannelType != "" {
			fallback, hasFallback = c, true
		}
	}
	return fallback, hasFallback
}

func formatResolvedChannelEntry(matched CachedSlackChannel, rt *AccountRuntime, cleanID string) map[string]string {
	entry := map[string]string{
		"name":         matched.Name,
		"channel_type": matched.ChannelType,
		"display":      FormatChannelDisplay(matched.Name, matched.ChannelType, cleanID),
	}
	if rt != nil {
		if tid := strings.TrimSpace(rt.TeamID); tid != "" {
			entry["team_id"] = tid
		}
		if turl := NormalizeTeamURL(rt.TeamURL); turl != "" {
			entry["team_url"] = turl
		}
	}
	return entry
}

func (s *PluginServer) resolveChannelAcrossAccounts(ctx context.Context, rtHint *AccountRuntime, accts map[string]AccountRuntime, chID string) map[string]string {
	cleanID := strings.TrimSpace(chID)
	if cleanID == "" {
		return nil
	}
	if rtHint != nil {
		if matched, ok := s.resolveChannelFromRuntime(ctx, *rtHint, cleanID); ok {
			return formatResolvedChannelEntry(matched, rtHint, cleanID)
		}
	}
	matched, found := s.resolveChannelFromCachedAccounts(ctx, accts, cleanID)
	if !found && rtHint == nil {
		for _, rt := range accts {
			if m, ok := s.resolveChannelFromRuntime(ctx, rt, cleanID); ok && m.Name != "" {
				matched, found = m, true
				break
			}
		}
	}
	if !found {
		return nil
	}
	var rtMatch *AccountRuntime
	if rt, ok := accts[matched.Account]; ok {
		rtCopy := rt
		rtMatch = &rtCopy
	}
	return formatResolvedChannelEntry(matched, rtMatch, cleanID)
}

func (s *PluginServer) mcpResolveIdentities(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	if !caller.IsAdmin && caller.Name == "" {
		return nil, newSlackerErr("caller identity required", 403)
	}
	acctHint := strings.TrimSpace(strArg(args, "account"))
	accts := s.accountMap()
	var rtPtr *AccountRuntime
	if acctHint != "" {
		rt, err := s.resolveAccount(acctHint, "")
		if err != nil {
			return nil, err
		}
		rtPtr = &rt
	} else if len(accts) == 1 {
		for _, rt := range accts {
			copyRT := rt
			rtPtr = &copyRT
		}
	}

	channelsOut := make(map[string]map[string]string)
	for _, cid := range mcpResolveStringSlice(args, "channel_ids") {
		clean := strings.TrimSpace(cid)
		if clean == "" {
			continue
		}
		if entry := s.resolveChannelAcrossAccounts(ctx, rtPtr, accts, clean); entry != nil {
			channelsOut[clean] = entry
		}
	}

	usersOut := make(map[string]string)
	for _, uid := range mcpResolveStringSlice(args, "user_ids") {
		clean := strings.TrimSpace(uid)
		if clean == "" {
			continue
		}
		var resolved string
		if rtPtr != nil {
			resolved = s.identityResolver().ResolveUserName(ctx, *rtPtr, clean, "")
		} else {
			for _, rt := range accts {
				cand := s.identityResolver().ResolveUserName(ctx, rt, clean, "")
				if cand != "" && cand != clean {
					resolved = cand
					break
				}
			}
		}
		if resolved != "" && resolved != clean {
			usersOut[clean] = resolved
		}
	}

	textsIn := mcpResolveStringSlice(args, "texts")
	textsOut := make([]string, len(textsIn))
	for i, txt := range textsIn {
		resolved := txt
		if rtPtr != nil {
			resolved = s.identityResolver().ResolveTextMentions(ctx, *rtPtr, txt)
		} else {
			for _, rt := range accts {
				resolved = s.identityResolver().ResolveTextMentions(ctx, rt, resolved)
			}
		}
		textsOut[i] = resolved
	}

	return map[string]any{
		"channels": channelsOut,
		"users":    usersOut,
		"texts":    textsOut,
	}, nil
}
