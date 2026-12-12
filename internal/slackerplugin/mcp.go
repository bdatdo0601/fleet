package slackerplugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

type mcpCaller struct {
	Name    string
	Group   string
	Kind    string
	Profile string
	IsAdmin bool
}

func parseMCPCaller(r *http.Request) mcpCaller {
	name := strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Name"))
	group := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Group")))
	return mcpCaller{
		Name:    name,
		Group:   group,
		Kind:    strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Kind")),
		Profile: strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Profile")),
		IsAdmin: group == "admin",
	}
}

type mcpToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func slackerMCPTools() []mcpToolSpec {
	return slices.Concat(messagingMCPTools(), configMCPTools())
}

func messagingMCPTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "list_accounts",
			Description: "List configured Slack workspace accounts visible to the caller.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_channels",
			Description: "List mapped Slack channels (and optionally all Slack workspace channels for admins with include_all=true).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":     map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"include_all": map[string]any{"type": "boolean", "description": "Admin only: also query Slack users.conversations."},
					"limit":       map[string]any{"type": "integer", "description": "Max workspace channels when include_all=true."},
					"detail":      map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "read_messages",
			Description: "Read Slack channel history, thread replies, or workspace search results (managed devices require an authorized channel).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":   map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":   map[string]any{"type": "string", "description": "Channel ID (e.g. C123) or #channel-name."},
					"thread_ts": map[string]any{"type": "string", "description": "Optional thread root timestamp."},
					"query":     map[string]any{"type": "string", "description": "Optional search/filter text."},
					"oldest":    map[string]any{"type": "string", "description": "Optional oldest Slack timestamp."},
					"limit":     map[string]any{"type": "integer", "description": "Max messages to return (default 20, max 100)."},
					"detail":    map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "send_message",
			Description: "Send a message or thread reply to a Slack channel.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel", "text"},
				"properties": map[string]any{
					"account":   map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":   map[string]any{"type": "string", "description": "Target channel ID or #channel-name."},
					"text":      map[string]any{"type": "string", "description": "Slack message text."},
					"thread_ts": map[string]any{"type": "string", "description": "Optional thread_ts to reply in thread."},
				},
			},
		},
		{
			Name:        "add_reaction",
			Description: "Add an emoji reaction to a Slack message (requires reactions:write scope).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel", "timestamp", "emoji"},
				"properties": map[string]any{
					"account":   map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":   map[string]any{"type": "string", "description": "Channel ID or #channel-name."},
					"timestamp": map[string]any{"type": "string", "description": "Target message Slack timestamp (ts)."},
					"emoji":     map[string]any{"type": "string", "description": "Emoji name (e.g. white_check_mark or eyes)."},
				},
			},
		},
	}
}

func configMCPTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "get_status",
			Description: "Admin only: inspect Slacker accounts, Socket Mode listener runtimes, and mapping/tracked counts.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_mappings",
			Description: "Admin only: list all configured Slack channel mappings and emoji-to-harness mappings.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Optional Slack account ID filter."},
				},
			},
		},
		{
			Name:        "set_channel_mapping",
			Description: "Admin only: create or update a Slack channel mapping (spawn devices, default harness, repo_path, policy, reaction emojis, and per-device ACLs). Accepts channel ID or #channel-name.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel"},
				"properties": map[string]any{
					"account":          map[string]any{"type": "string", "description": "Slack account ID (default resolved automatically if unambiguous)."},
					"channel":          map[string]any{"type": "string", "description": "Channel ID (C...) or #channel-name."},
					"channel_name":     map[string]any{"type": "string", "description": "Optional display name."},
					"enabled":          map[string]any{"type": "boolean", "description": "Enable/disable channel dispatch & ACLs (default true)."},
					"devices":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Target Fleet devices for spawns."},
					"harness":          map[string]any{"type": "string", "description": "Default harness for non-emoji-mapped reactions (claude|agy|codex)."},
					"backend":          map[string]any{"type": "string", "description": "Optional harness backend (e.g. app|rex|tmux)."},
					"strategy":         map[string]any{"type": "string", "description": "Device pick strategy (least_agents|round_robin)."},
					"policy":           map[string]any{"type": "string", "description": "Spawn permission policy (auto|bypass|safe)."},
					"repo_path":        map[string]any{"type": "string", "description": "Local repo path or workspace on target devices."},
					"use_tmux":         map[string]any{"type": "boolean", "description": "Prefer tmux session."},
					"allow_agent_read": map[string]any{"type": "boolean", "description": "Allow managed devices to read this channel (default true)."},
					"allow_agent_send": map[string]any{"type": "boolean", "description": "Allow managed devices to send/react in this channel (default true)."},
					"allowed_devices":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Device whitelist for MCP read/send/react (empty = all devices when allowed)."},
					"reaction_emojis":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Reaction emoji whitelist triggering channel default harness."},
					"prompt_template":  map[string]any{"type": "string", "description": "Optional instruction prefix prepended to spawned tasks."},
				},
			},
		},
		{
			Name:        "delete_channel_mapping",
			Description: "Admin only: remove a Slack channel mapping.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel"},
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel": map[string]any{"type": "string", "description": "Channel ID or #channel-name."},
				},
			},
		},
		{
			Name:        "set_emoji_mapping",
			Description: "Admin only: map a Slack emoji reaction name to an agent harness (claude|agy|codex) and optional backend/policy/prompt prefix.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"emoji", "harness"},
				"properties": map[string]any{
					"emoji":         map[string]any{"type": "string", "description": "Slack emoji name (with or without colons)."},
					"harness":       map[string]any{"type": "string", "description": "Target harness: claude, agy, or codex."},
					"backend":       map[string]any{"type": "string", "description": "Optional backend override."},
					"prompt_prefix": map[string]any{"type": "string", "description": "Optional prompt prefix for this reaction."},
					"policy":        map[string]any{"type": "string", "description": "Optional permission policy override (auto|bypass|safe)."},
				},
			},
		},
		{
			Name:        "delete_emoji_mapping",
			Description: "Admin only: delete a Slack emoji mapping.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"emoji"},
				"properties": map[string]any{
					"emoji": map[string]any{"type": "string", "description": "Slack emoji name."},
				},
			},
		},
		{
			Name:        "get_manifest",
			Description: "Admin only: return the Slack App Manifest (YAML or JSON) required for Socket Mode and reactions:write.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"format": map[string]any{"type": "string", "description": "yaml (default) or json."},
				},
			},
		},
	}
}

func (s *PluginServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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

func (s *PluginServer) resolveAccount(accountHint, channelID string) (AccountRuntime, error) {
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
	if channelID != "" {
		channels, _ := s.store.ListChannels("")
		var matched []AccountRuntime
		seen := map[string]bool{}
		for _, ch := range channels {
			if ch.ChannelID == channelID || strings.EqualFold(ch.ChannelName, strings.TrimPrefix(channelID, "#")) {
				if rt, ok := byID[ch.Account]; ok && !seen[rt.ID] {
					seen[rt.ID] = true
					matched = append(matched, rt)
				}
			}
		}
		if len(matched) == 1 {
			return matched[0], nil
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

func (s *PluginServer) resolveChannelInput(ctx context.Context, rt AccountRuntime, rawChannel string) (chID string, mapped *ChannelMapping, err error) {
	clean := strings.TrimSpace(rawChannel)
	if clean == "" {
		return "", nil, newSlackerErr("channel is required", 400)
	}
	if ch, ok, fErr := s.store.FindChannel(rt.ID, clean); fErr == nil && ok {
		return ch.ChannelID, &ch, nil
	}
	targetName := strings.TrimPrefix(strings.ToLower(clean), "#")
	if channels, lErr := s.store.ListChannels(rt.ID); lErr == nil {
		for i := range channels {
			if strings.EqualFold(channels[i].ChannelName, targetName) {
				ch := channels[i]
				return ch.ChannelID, &ch, nil
			}
		}
	}
	if rt.Tokens.UserToken != "" {
		resolvedID, _, rErr := s.slack.ResolveChannelID(ctx, rt.Tokens.UserToken, clean)
		if rErr != nil {
			return "", nil, rErr
		}
		if ch, ok, fErr := s.store.FindChannel(rt.ID, resolvedID); fErr == nil && ok {
			return resolvedID, &ch, nil
		}
		return resolvedID, nil, nil
	}
	return clean, nil, nil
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
		resp["account"] = rt.ID
		resp["channels"] = live
	}
	return resp, nil
}

func (s *PluginServer) mcpReadMessages(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := strArg(args, "channel")
	query := strArg(args, "query")
	threadTS := strArg(args, "thread_ts")
	oldest := strArg(args, "oldest")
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
	if strings.TrimSpace(rawCh) != "" {
		chID, chMap, err = s.resolveChannelInput(ctx, rt, rawCh)
		if err != nil {
			return nil, err
		}
		if err := callerCanAccessChannel(caller, chMap, false); err != nil {
			return nil, err
		}
	} else if !caller.IsAdmin {
		return nil, newSlackerErr("channel is required for managed devices", 403)
	}
	if rt.Tokens.UserToken == "" {
		return nil, newSlackerErr(fmt.Sprintf("account %q has no user_token configured", rt.ID), 400)
	}
	res, err := s.slack.ReadMessages(ctx, rt.Tokens.UserToken, ReadMessagesOpts{
		ChannelID: chID,
		ThreadTS:  threadTS,
		Query:     query,
		Oldest:    oldest,
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	res.Account = rt.ID
	return res, nil
}

func (s *PluginServer) mcpSendMessage(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := strArg(args, "channel")
	text := strArg(args, "text")
	threadTS := strArg(args, "thread_ts")
	if strings.TrimSpace(rawCh) == "" || strings.TrimSpace(text) == "" {
		return nil, newSlackerErr("channel and text are required", 400)
	}
	rt, err := s.resolveAccount(acctArg, rawCh)
	if err != nil {
		return nil, err
	}
	chID, chMap, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		return nil, err
	}
	if err := callerCanAccessChannel(caller, chMap, true); err != nil {
		return nil, err
	}
	if chMap == nil && !rt.AllowUnmappedSend {
		return nil, newSlackerErr(fmt.Sprintf("channel %q is not mapped on account %q (map it with set_channel_mapping or enable allow_unmapped_send)", chID, rt.ID), 403)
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
	return posted, nil
}

func (s *PluginServer) mcpAddReaction(ctx context.Context, caller mcpCaller, args map[string]any) (any, error) {
	acctArg := strArg(args, "account")
	rawCh := strArg(args, "channel")
	ts := strArg(args, "timestamp")
	emoji := NormalizeEmoji(strArg(args, "emoji"))
	if strings.TrimSpace(rawCh) == "" || strings.TrimSpace(ts) == "" || emoji == "" {
		return nil, newSlackerErr("channel, timestamp, and emoji are required", 400)
	}
	rt, err := s.resolveAccount(acctArg, rawCh)
	if err != nil {
		return nil, err
	}
	chID, chMap, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		return nil, err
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
	return map[string]any{"ok": true, "account": rt.ID, "channel": chID, "timestamp": ts, "emoji": emoji}, nil
}

func (s *PluginServer) mcpListMappings(args map[string]any) (any, error) {
	acctFilter := strings.ToLower(strings.TrimSpace(strArg(args, "account")))
	channels, err := s.store.ListChannels(acctFilter)
	if err != nil {
		return nil, err
	}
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
	rawCh := strArg(args, "channel")
	if strings.TrimSpace(rawCh) == "" {
		return nil, newSlackerErr("channel is required", 400)
	}
	rt, err := s.resolveAccount(strArg(args, "account"), rawCh)
	if err != nil {
		return nil, err
	}
	chID, existing, err := s.resolveChannelInput(ctx, rt, rawCh)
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
		if !slackChannelIDRE.MatchString(rawCh) {
			next.ChannelName = strings.TrimPrefix(strings.TrimSpace(rawCh), "#")
		}
	}
	if chName := strArg(args, "channel_name"); chName != "" {
		next.ChannelName = chName
	} else if next.ChannelName == "" && rt.Tokens.UserToken != "" {
		if name, _ := s.slack.fetchChannelInfo(ctx, rt.Tokens.UserToken, chID); name != "" {
			next.ChannelName = name
		}
	}
	applyChannelMappingArgs(&next, args)
	saved, err := s.store.UpsertChannel(next)
	if err != nil {
		return nil, err
	}
	s.hub.emitTrackedPaths()
	s.hub.TriggerReconcile()
	return map[string]any{"channel": saved}, nil
}

func (s *PluginServer) mcpDeleteChannelMapping(ctx context.Context, args map[string]any) (any, error) {
	rawCh := strArg(args, "channel")
	if strings.TrimSpace(rawCh) == "" {
		return nil, newSlackerErr("channel is required", 400)
	}
	rt, err := s.resolveAccount(strArg(args, "account"), rawCh)
	if err != nil {
		return nil, err
	}
	chID, _, err := s.resolveChannelInput(ctx, rt, rawCh)
	if err != nil {
		chID = rawCh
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
