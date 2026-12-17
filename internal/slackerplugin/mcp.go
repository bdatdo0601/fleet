package slackerplugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type mcpCaller struct {
	Name    string
	Group   string
	Kind    string
	Profile string
	IsAdmin bool
}

func (s *PluginServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireSlackerMCPAuth(w, r) {
		return
	}
	caller := parseMCPCaller(r)

	body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32700, "message": "parse error"},
		})
		return
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]any{"name": "slacker", "version": cmp.Or(s.version, "1.0.0")},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"tools": slackerMCPTools()},
		})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				writeJSON(w, http.StatusOK, mcpErrorResult(req.ID, "invalid tool call parameters: "+err.Error()))
				return
			}
		}
		res, callErr := s.execMCPTool(r.Context(), caller, params.Name, params.Arguments)
		if callErr != nil {
			writeJSON(w, http.StatusOK, mcpErrorResult(req.ID, callErr.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  formatSlackerMCPResult(params.Name, params.Arguments, res),
		})
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": -32601, "message": "method not found: " + req.Method},
		})
	}
}

func callerCanAccessChannel(caller mcpCaller, ch *ChannelMapping, needSend bool) error {
	if caller.IsAdmin {
		return nil
	}
	if caller.Name == "" {
		return newSlackerErr("caller device identity required for non-admin access", 403)
	}
	if ch == nil {
		return newSlackerErr(fmt.Sprintf("%s is not authorized for unmapped Slack channel", caller.Name), 403)
	}
	if !ch.DeviceCanAccessChannel(caller.Name, needSend) {
		action := "read"
		if needSend {
			action = "send"
		}
		return newSlackerErr(fmt.Sprintf("%s is not permitted to %s Slack channel %q", caller.Name, action, cmp.Or(ch.ChannelName, ch.ChannelID)), 403)
	}
	return nil
}

func (s *PluginServer) execMCPTool(ctx context.Context, caller mcpCaller, tool string, args map[string]any) (any, error) {
	switch tool {
	case "list_accounts":
		return s.mcpListAccounts(caller)
	case "list_channels":
		return s.mcpListChannels(ctx, caller, args)
	case "read_messages":
		return s.mcpReadMessages(ctx, caller, args)
	case "send_message":
		return s.mcpSendMessage(ctx, caller, args)
	case "add_reaction":
		return s.mcpAddReaction(ctx, caller, args)
	case "resolve_identities":
		return s.mcpResolveIdentities(ctx, caller, args)
	case "get_status", "list_mappings", "set_channel_mapping", "delete_channel_mapping", "set_emoji_mapping", "delete_emoji_mapping", "get_manifest":
		if !caller.IsAdmin {
			return nil, errors.New("permission denied: admin role required")
		}
		switch tool {
		case "get_status":
			return s.buildStatusPayload()
		case "list_mappings":
			return s.mcpListMappings(args)
		case "set_channel_mapping":
			return s.mcpSetChannelMapping(ctx, args)
		case "delete_channel_mapping":
			return s.mcpDeleteChannelMapping(ctx, args)
		case "set_emoji_mapping":
			return s.mcpSetEmojiMapping(args)
		case "delete_emoji_mapping":
			return s.mcpDeleteEmojiMapping(args)
		case "get_manifest":
			return s.mcpGetManifest(args)
		}
	default:
		return nil, fmt.Errorf("unknown tool %q", tool)
	}
	return nil, fmt.Errorf("unhandled tool %q", tool)
}

func (s *PluginServer) mcpListAccounts(caller mcpCaller) (any, error) {
	if !caller.IsAdmin && caller.Name == "" {
		return nil, newSlackerErr("caller identity required", 403)
	}
	metas, err := s.store.ListAccounts()
	if err != nil {
		return nil, err
	}
	channels, err := s.store.ListChannels("")
	if err != nil {
		return nil, err
	}
	allowedAccts := map[string]bool{}
	if !caller.IsAdmin {
		for _, ch := range channels {
			if ch.DeviceCanAccessChannel(caller.Name, false) || ch.DeviceCanAccessChannel(caller.Name, true) {
				allowedAccts[ch.Account] = true
			}
		}
	}
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	out := make([]AccountView, 0, len(runtimes))
	for _, rt := range runtimes {
		if !caller.IsAdmin && !allowedAccts[rt.ID] {
			continue
		}
		v := rt.View()
		if !caller.IsAdmin {
			v = v.Redacted()
		}
		out = append(out, v)
	}
	return map[string]any{"accounts": out}, nil
}

func (s *PluginServer) mcpListChannels(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	if !caller.IsAdmin && caller.Name == "" {
		return nil, newSlackerErr("caller identity required", 403)
	}
	acctFilter := strings.ToLower(strings.TrimSpace(strArg(args, "account")))
	includeAll := boolArg(args, "include_all")
	limit := intArg(args, "limit", 100)

	if includeAll && !caller.IsAdmin {
		return nil, newSlackerErr("include_all is only available to admin callers", 403)
	}

	channels, err := s.store.ListChannels(acctFilter)
	if err != nil {
		return nil, err
	}
	mapped := make([]ChannelMapping, 0, len(channels))
	for _, ch := range channels {
		if !caller.IsAdmin && !ch.DeviceCanAccessChannel(caller.Name, false) && !ch.DeviceCanAccessChannel(caller.Name, true) {
			continue
		}
		mapped = append(mapped, ch)
	}
	mapped = s.enrichChannelMappings(mapped)
	resp := map[string]any{
		"mapped_channels": mapped,
	}
	if includeAll {
		rt, rErr := s.resolveAccount(acctFilter, "")
		if rErr != nil {
			return nil, rErr
		}
		if rt.Tokens.UserToken == "" {
			return nil, newSlackerErr(fmt.Sprintf("account %q has no user_token configured", rt.ID), 400)
		}
		live, lErr := s.slack.ListUserChannels(ctx, rt.Tokens.UserToken, limit)
		if lErr != nil {
			return nil, lErr
		}
		s.identityResolver().CacheChannelList(rt.ID, live)
		for i := range live {
			live[i].ChannelURL = ChannelURL(rt.AccountMeta, live[i].ID)
		}
		resp["account"] = rt.ID
		resp["channels"] = live
	}
	return resp, nil
}

func (s *PluginServer) mcpReadMessages(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := cmp.Or(strArg(args, "channel"), strArg(args, "url"), strArg(args, "link"))
	query := strArg(args, "query")
	threadTS := strArg(args, "thread_ts")
	oldest := strArg(args, "oldest")
	extractTS := strArg(args, "extract_ts")
	if extractTS != "" && (!caller.IsAdmin || rawCh == "") {
		return nil, newSlackerErr("Attachment extraction requires an admin and a channel", 403)
	}
	limit := intArg(args, "limit", 20)

	if !caller.IsAdmin && strings.TrimSpace(rawCh) == "" {
		return nil, newSlackerErr("channel is required for managed devices", 403)
	}
	rt, err := s.resolveAccount(acctArg, rawCh)
	if err != nil {
		return nil, err
	}
	var chID string
	var chMap *ChannelMapping
	var ref SlackRef
	if strings.TrimSpace(rawCh) != "" {
		chID, chMap, ref, err = s.resolveChannelInput(ctx, rt, rawCh)
		if err != nil {
			return nil, err
		}
		if err := callerCanAccessChannel(caller, chMap, false); err != nil {
			return nil, err
		}
		if threadTS == "" {
			threadTS = cmp.Or(ref.ThreadTS, ref.MessageTS)
		}
	} else if !caller.IsAdmin {
		return nil, newSlackerErr("channel is required for managed devices", 403)
	}
	if rt.Tokens.UserToken == "" {
		return nil, newSlackerErr(fmt.Sprintf("account %q has no user_token configured", rt.ID), 400)
	}
	res, err := s.slack.ReadMessages(ctx, rt.Tokens.UserToken, ReadMessagesOpts{
		Account:   rt,
		Resolver:  s.identityResolver(),
		ChannelID: chID,
		ThreadTS:  threadTS,
		Query:     query,
		Oldest:    oldest,
		ExtractTS: extractTS,
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	res.Account = rt.ID
	if chMap != nil && res.ChannelName == "" {
		res.ChannelName = chMap.ChannelName
	}
	return res, nil
}

func (s *PluginServer) mcpSendMessage(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := cmp.Or(strArg(args, "channel"), strArg(args, "url"), strArg(args, "link"))
	text := strArg(args, "text")
	threadTS := strArg(args, "thread_ts")
	if strings.TrimSpace(rawCh) == "" || strings.TrimSpace(text) == "" {
		return nil, newSlackerErr("channel and text are required", 400)
	}
	rt, err := s.resolveAccount(acctArg, rawCh)
	if err != nil {
		return nil, err
	}
	chID, chMap, ref, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		return nil, err
	}
	if err := callerCanAccessChannel(caller, chMap, true); err != nil {
		return nil, err
	}
	if chMap == nil && !rt.AllowUnmappedSend {
		return nil, newSlackerErr(fmt.Sprintf("channel %q is not mapped on account %q (map it with set_channel_mapping or enable allow_unmapped_send)", chID, rt.ID), 403)
	}
	if threadTS == "" {
		threadTS = cmp.Or(ref.ThreadTS, ref.MessageTS)
	}
	tok := cmp.Or(rt.Tokens.BotToken, rt.Tokens.UserToken)
	if tok == "" {
		return nil, newSlackerErr(fmt.Sprintf("account %q has no bot_token or user_token configured", rt.ID), 400)
	}
	posted, err := s.slack.PostMessage(ctx, tok, chID, text, threadTS)
	if err != nil {
		return nil, err
	}
	posted.Account = rt.ID
	chInfo := s.identityResolver().ResolveChannel(ctx, rt, chID, "")
	chName := chInfo.Name
	if chName == "" && chMap != nil {
		chName = chMap.ChannelName
	}
	posted.ChannelName = chName
	posted.ChannelURL = ChannelURL(rt.AccountMeta, chID)
	posted.Permalink = cmp.Or(posted.Permalink, MessagePermalink(rt.AccountMeta, chID, posted.TS, posted.ThreadTS))
	return posted, nil
}

func (s *PluginServer) mcpAddReaction(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := cmp.Or(strArg(args, "channel"), strArg(args, "url"), strArg(args, "link"))
	ts := strArg(args, "timestamp")
	emoji := NormalizeEmoji(strArg(args, "emoji"))
	if strings.TrimSpace(rawCh) == "" || emoji == "" {
		return nil, newSlackerErr("channel and emoji are required", 400)
	}
	rt, err := s.resolveAccount(acctArg, rawCh)
	if err != nil {
		return nil, err
	}
	chID, chMap, ref, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		return nil, err
	}
	ts = cmp.Or(ts, ref.MessageTS)
	if strings.TrimSpace(ts) == "" {
		return nil, newSlackerErr("timestamp is required (or pass a Slack message permalink URL in channel)", 400)
	}
	if err := callerCanAccessChannel(caller, chMap, true); err != nil {
		return nil, err
	}
	if chMap == nil && !rt.AllowUnmappedSend {
		return nil, newSlackerErr(fmt.Sprintf("channel %q is not mapped on account %q", chID, rt.ID), 403)
	}
	tok := cmp.Or(rt.Tokens.BotToken, rt.Tokens.UserToken)
	if tok == "" {
		return nil, newSlackerErr(fmt.Sprintf("account %q has no bot_token or user_token configured", rt.ID), 400)
	}
	if err := s.slack.AddReaction(ctx, tok, chID, ts, emoji); err != nil {
		return nil, err
	}
	chInfo := s.identityResolver().ResolveChannel(ctx, rt, chID, "")
	chName := chInfo.Name
	if chName == "" && chMap != nil {
		chName = chMap.ChannelName
	}
	return map[string]any{
		"ok":           true,
		"account":      rt.ID,
		"channel":      chID,
		"channel_name": chName,
		"channel_url":  ChannelURL(rt.AccountMeta, chID),
		"permalink":    MessagePermalink(rt.AccountMeta, chID, ts, ref.ThreadTS),
		"timestamp":    ts,
		"emoji":        emoji,
	}, nil
}

func (s *PluginServer) mcpListMappings(args map[string]any) (any, error) {
	acctFilter := strings.ToLower(strings.TrimSpace(strArg(args, "account")))
	channels, err := s.store.ListChannels(acctFilter)
	if err != nil {
		return nil, err
	}
	channels = s.enrichChannelMappings(channels)
	emojis, err := s.store.ListEmojis()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"channels": channels,
		"emojis":   emojis,
	}, nil
}

func applyChannelMappingArgs(next *ChannelMapping, args map[string]any) {
	if v, ok := optBoolArg(args, "enabled"); ok {
		next.Enabled = v
	}
	if devs, ok := strSliceArg(args, "devices"); ok {
		next.Devices = devs
	}
	if h, ok := optStrArg(args, "harness"); ok {
		next.Harness = h
	}
	if b, ok := optStrArg(args, "backend"); ok {
		next.Backend = b
	}
	if st, ok := optStrArg(args, "strategy"); ok {
		next.Strategy = st
	}
	if p, ok := optStrArg(args, "policy"); ok {
		next.Policy = p
	}
	if rp, ok := optStrArg(args, "repo_path"); ok {
		next.RepoPath = rp
	}
	if v, ok := optBoolArg(args, "use_tmux"); ok {
		next.UseTmux = v
	}
	if v, ok := optBoolArg(args, "allow_agent_read"); ok {
		next.AllowAgentRead = v
	}
	if v, ok := optBoolArg(args, "allow_agent_send"); ok {
		next.AllowAgentSend = v
	}
	if devs, ok := strSliceArg(args, "allowed_devices"); ok {
		next.AllowedDevices = devs
	}
	if emojis, ok := strSliceArg(args, "reaction_emojis"); ok {
		next.ReactionEmojis = emojis
	}
	if tpl, ok := optStrArg(args, "prompt_template"); ok {
		next.PromptTemplate = tpl
	}
}

func (s *PluginServer) mcpSetChannelMapping(ctx context.Context, args map[string]any) (any, error) {
	rawCh := cmp.Or(strArg(args, "channel"), strArg(args, "url"), strArg(args, "link"))
	if strings.TrimSpace(rawCh) == "" {
		return nil, newSlackerErr("channel is required", 400)
	}
	rt, err := s.resolveAccount(strArg(args, "account"), rawCh)
	if err != nil {
		return nil, err
	}
	chID, existing, ref, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		return nil, err
	}
	var next ChannelMapping
	if existing != nil {
		next = *existing
	} else {
		next = ChannelMapping{
			Account:        rt.ID,
			ChannelID:      chID,
			Enabled:        true,
			Policy:         DefaultSpawnPolicy,
			AllowAgentRead: true,
			AllowAgentSend: true,
		}
		if ref.ChannelName != "" {
			next.ChannelName = ref.ChannelName
		}
	}
	if chName := strArg(args, "channel_name"); chName != "" {
		next.ChannelName = chName
	} else if next.ChannelName == "" {
		next.ChannelName = s.identityResolver().ResolveChannel(ctx, rt, chID, "").Name
	}
	applyChannelMappingArgs(&next, args)
	saved, err := s.store.UpsertChannel(next)
	if err != nil {
		return nil, err
	}
	saved.ChannelURL = ChannelURL(rt.AccountMeta, saved.ChannelID)
	s.hub.emitTrackedPaths()
	s.hub.TriggerReconcile()
	return map[string]any{"channel": saved}, nil
}

func (s *PluginServer) mcpDeleteChannelMapping(ctx context.Context, args map[string]any) (any, error) {
	rawCh := cmp.Or(strArg(args, "channel"), strArg(args, "url"), strArg(args, "link"))
	if strings.TrimSpace(rawCh) == "" {
		return nil, newSlackerErr("channel is required", 400)
	}
	rt, err := s.resolveAccount(strArg(args, "account"), rawCh)
	if err != nil {
		return nil, err
	}
	chID, _, ref, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		chID = cmp.Or(ref.ChannelID, rawCh)
	}
	deleted, err := s.store.DeleteChannel(rt.ID, chID)
	if err != nil {
		return nil, err
	}
	s.hub.emitTrackedPaths()
	s.hub.TriggerReconcile()
	return map[string]any{"deleted": deleted, "account": rt.ID, "channel_id": chID}, nil
}

func (s *PluginServer) mcpSetEmojiMapping(args map[string]any) (any, error) {
	em, err := s.store.UpsertEmoji(EmojiMapping{
		Emoji:        strArg(args, "emoji"),
		Harness:      strArg(args, "harness"),
		Backend:      strArg(args, "backend"),
		PromptPrefix: strArg(args, "prompt_prefix"),
		Policy:       strArg(args, "policy"),
	})
	if err != nil {
		return nil, err
	}
	s.hub.TriggerReconcile()
	return map[string]any{"emoji": em}, nil
}

func (s *PluginServer) mcpDeleteEmojiMapping(args map[string]any) (any, error) {
	emoji := NormalizeEmoji(strArg(args, "emoji"))
	if emoji == "" {
		return nil, newSlackerErr("emoji is required", 400)
	}
	deleted, err := s.store.DeleteEmoji(emoji)
	if err != nil {
		return nil, err
	}
	s.hub.TriggerReconcile()
	return map[string]any{"deleted": deleted, "emoji": emoji}, nil
}

func (s *PluginServer) mcpGetManifest(args map[string]any) (any, error) {
	format := strings.ToLower(strings.TrimSpace(strArg(args, "format")))
	if format == "json" {
		return map[string]any{"format": "json", "manifest": ManifestJSON()}, nil
	}
	return map[string]any{"format": "yaml", "manifest": ManifestYAML()}, nil
}

func strArg(args map[string]any, key string) string {
	v, _ := optStrArg(args, key)
	return v
}

func optStrArg(args map[string]any, key string) (string, bool) {
	if args == nil {
		return "", false
	}
	raw, ok := args[key]
	if !ok || raw == nil {
		return "", false
	}
	s, ok := raw.(string)
	if !ok {
		return strings.TrimSpace(fmt.Sprint(raw)), true
	}
	return strings.TrimSpace(s), true
}

func boolArg(args map[string]any, key string) bool {
	v, _ := optBoolArg(args, key)
	return v
}

func optBoolArg(args map[string]any, key string) (bool, bool) {
	if args == nil {
		return false, false
	}
	raw, ok := args[key]
	if !ok || raw == nil {
		return false, false
	}
	b, ok := raw.(bool)
	return b, ok
}

func intArg(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return def
	}
}

func strSliceArg(args map[string]any, key string) ([]string, bool) {
	if args == nil {
		return nil, false
	}
	raw, ok := args[key]
	if !ok {
		return nil, false
	}
	if raw == nil {
		return []string{}, true
	}
	switch xs := raw.(type) {
	case []string:
		return xs, true
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" && s != "<nil>" {
				out = append(out, s)
			}
		}
		return out, true
	default:
		return nil, false
	}
}
