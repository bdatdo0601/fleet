package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/slacker"
)

func recordSlackerConfigPaths(fleet *core.Fleet, cfg slacker.Config, routing agents.RoutingConfig) {
	if fleet.Agents == nil {
		return
	}
	for _, ch := range cfg.Channels {
		for _, dev := range routing.EffectiveDevices(slacker.EffectiveChannelDevices(ch)) {
			if resolved, err := routing.ResolveRepoPath(dev, ch.RepoPath); err == nil && resolved != "" {
				_ = fleet.Agents.RecordPath(dev, resolved, agents.RepoNameFromPath(resolved), "slacker_config", false)
			}
		}
	}
}

func buildSlackerSummary(fleet *core.Fleet) map[string]any {
	cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
	if err != nil {
		return map[string]any{"configured": false, "enabled": false, "accounts": 0}
	}
	view := cfg.View()
	runtimes, _ := fleet.Slacker.ListRuntimes()
	listenerConnected := false
	for _, rt := range runtimes {
		if (rt.Role == "listener" || strings.HasPrefix(rt.Role, "listener:")) && rt.Connected {
			listenerConnected = true
			break
		}
	}
	return map[string]any{
		"enabled":            view.Enabled,
		"configured":         view.Configured,
		"accounts":           len(view.Accounts),
		"listener_connected": listenerConnected,
		"channels":           len(view.Channels),
		"emojis":             len(view.Emojis),
	}
}

func slackerClient(fleet *core.Fleet) *slacker.SlackClient {
	if fleet.SlackClient != nil {
		return fleet.SlackClient
	}
	return &slacker.SlackClient{}
}

func verifyAccountTokens(ctx context.Context, sc *slacker.SlackClient, acct *slacker.AccountConfig) error {
	if acct.UserToken != "" {
		authRes, err := sc.AuthTest(ctx, acct.UserToken)
		if err != nil {
			return &core.FleetError{Msg: fmt.Sprintf("Slack[%s] auth.test failed: %s", acct.ID, err.Error()), Status: http.StatusBadGateway}
		}
		if acct.AuthorizedUserID == "" {
			acct.AuthorizedUserID = authRes.UserID
		}
		acct.AuthorizedUser = cmp.Or(acct.AuthorizedUser, authRes.User)
		acct.TeamID = cmp.Or(acct.TeamID, authRes.TeamID)
		acct.TeamName = cmp.Or(acct.TeamName, authRes.Team)
	}
	if acct.BotToken != "" {
		botRes, err := sc.AuthTest(ctx, acct.BotToken)
		if err != nil {
			return &core.FleetError{Msg: fmt.Sprintf("Slack[%s] bot auth.test failed: %s", acct.ID, err.Error()), Status: http.StatusBadGateway}
		}
		acct.BotUserID = cmp.Or(botRes.UserID, acct.BotUserID)
		acct.BotUser = cmp.Or(botRes.User, acct.BotUser)
	}
	if acct.AppToken != "" {
		if _, err := sc.OpenSocketURL(ctx, acct.AppToken); err != nil {
			return &core.FleetError{Msg: fmt.Sprintf("Slack[%s] apps.connections.open failed: %s", acct.ID, err.Error()), Status: http.StatusBadGateway}
		}
	}
	return nil
}

func verifySlackerUpdate(ctx context.Context, fleet *core.Fleet, upd slacker.ConfigUpdate, next *slacker.Config) error {
	sc := slackerClient(fleet)
	targets := map[string]bool{}
	for rawID := range upd.Accounts {
		if id, err := slacker.NormalizeAccountID(rawID); err == nil {
			targets[id] = true
		}
	}
	if upd.Account != "" || len(targets) == 0 {
		if id, err := slacker.NormalizeAccountID(upd.Account); err == nil {
			if _, exists := next.Accounts[id]; exists {
				targets[id] = true
			}
		}
	}
	for id := range targets {
		acct, ok := next.Accounts[id]
		if !ok {
			continue
		}
		if err := verifyAccountTokens(ctx, sc, &acct); err != nil {
			return err
		}
		next.Accounts[id] = acct
	}
	return nil
}

func registerSlackerRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerSlackerAdminRoutes(mux, fleet, bridge, route)
	registerSlackerAgentRoutes(mux, fleet, route)
}

func registerSlackerAdminRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	var cfgMu sync.Mutex

	mux.HandleFunc("GET /v1/slacker/status", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		runtimes, err := fleet.Slacker.ListRuntimes()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config":   cfg.View(),
			"runtimes": runtimes,
		})
		return nil
	}))

	mux.HandleFunc("GET /v1/slacker/config", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": cfg.View(), "manifest_yaml": slacker.ManifestYAML()})
		return nil
	}))

	mux.HandleFunc("POST /v1/slacker/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var upd slacker.ConfigUpdate
		if err := readJSONBody(w, r, &upd); err != nil {
			return err
		}
		cfgMu.Lock()
		defer cfgMu.Unlock()
		prev, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		routing, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		activeDevs, err := fleet.ActiveDeviceNames()
		if err != nil {
			return err
		}
		next, err := slacker.ApplyUpdate(prev, upd, activeDevs, routing)
		if err != nil {
			return err
		}
		if upd.Verify {
			if err := verifySlackerUpdate(r.Context(), fleet, upd, &next); err != nil {
				return err
			}
		}
		if err := slacker.SaveConfig(fleet.SlackerConfigPath, next); err != nil {
			return err
		}
		recordSlackerConfigPaths(fleet, next, routing)
		writeJSON(w, http.StatusOK, map[string]any{"config": next.View()})
		return nil
	}))

	mux.HandleFunc("GET /v1/slacker/tracked", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		contexts := []slacker.TrackedContext{}
		if bridge != nil {
			if bindings, err := bridge.ActiveSlackBindings(r.Context()); err == nil {
				for _, b := range bindings {
					contexts = append(contexts, slacker.TrackedContext{
						Account:     b.Account,
						ChannelID:   b.ChannelID,
						ChannelType: b.ChannelType,
						ThreadTS:    b.ThreadTS,
						RootTS:      b.RootTS,
					})
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"contexts": contexts})
		return nil
	}))
}

func registerSlackerAgentRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/slacker/channels", route(false, handleSlackerChannels(fleet)))
	mux.HandleFunc("GET /v1/slacker/messages", route(false, handleSlackerMessages(fleet)))
	mux.HandleFunc("POST /v1/slacker/send", route(false, handleSlackerSend(fleet)))
}

func deviceAuthorizedForSlackerAccount(cfg slacker.Config, device, acctID string) bool {
	targetAcct := cmp.Or(strings.ToLower(strings.TrimSpace(acctID)), slacker.DefaultAccountID)
	for _, ch := range cfg.Channels {
		if cmp.Or(ch.Account, slacker.DefaultAccountID) != targetAcct {
			continue
		}
		if slices.Contains(slacker.EffectiveChannelDevices(ch), device) {
			return true
		}
	}
	return false
}

func deviceAuthorizedForSlackerChannel(cfg slacker.Config, device, acctID, channelID string) bool {
	ch, ok := cfg.FindChannel(acctID, channelID)
	if !ok {
		return false
	}
	return slices.Contains(slacker.EffectiveChannelDevices(ch), device)
}

func redactManagedSlackerAccountView(v slacker.AccountView) slacker.AccountView {
	v.AppTokenHint = ""
	v.UserTokenHint = ""
	v.BotTokenHint = ""
	v.AppTokenOPRef = ""
	v.UserTokenOPRef = ""
	v.BotTokenOPRef = ""
	return v
}

func handleSlackerChannels(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		isAdmin := core.IsAdmin(c)
		q := r.URL.Query()
		acctFilter := strings.ToLower(strings.TrimSpace(q.Get("account")))
		mapped := make([]slacker.ChannelMapping, 0, len(cfg.Channels))
		for _, ch := range cfg.SortedChannels() {
			if acctFilter != "" && cmp.Or(ch.Account, slacker.DefaultAccountID) != acctFilter {
				continue
			}
			if !isAdmin && !slices.Contains(slacker.EffectiveChannelDevices(ch), c.Name) {
				continue
			}
			mapped = append(mapped, ch)
		}
		view := cfg.View()
		accounts := make([]slacker.AccountView, 0, len(view.Accounts))
		for _, a := range cfg.SortedAccounts() {
			if !isAdmin && !deviceAuthorizedForSlackerAccount(cfg, c.Name, a.ID) {
				continue
			}
			av := view.Accounts[a.ID]
			if !isAdmin {
				av = redactManagedSlackerAccountView(av)
			}
			accounts = append(accounts, av)
		}
		resp := map[string]any{
			"accounts":        accounts,
			"mapped_channels": mapped,
		}
		if queryBool(r, "include_all") {
			if !isAdmin {
				return &core.FleetError{Msg: "include_all is only available to admin devices", Status: http.StatusForbidden}
			}
			acct, rErr := cfg.ResolveAccount(acctFilter, "")
			if rErr != nil {
				return rErr
			}
			if acct.UserToken == "" {
				return &core.FleetError{Msg: fmt.Sprintf("account %q has no user_token configured", acct.ID), Status: http.StatusBadRequest}
			}
			chs, lErr := slackerClient(fleet).ListUserChannels(r.Context(), acct.UserToken, queryInt(r, "limit"))
			if lErr != nil {
				return &core.FleetError{Msg: "Slack users.conversations failed: " + lErr.Error(), Status: http.StatusBadGateway}
			}
			resp["account"] = acct.ID
			resp["channels"] = chs
		}
		writeJSON(w, http.StatusOK, resp)
		return nil
	}
}

func handleSlackerMessages(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		q := r.URL.Query()
		channelID := strings.TrimSpace(q.Get("channel"))
		if !core.IsAdmin(c) && channelID == "" {
			return &core.FleetError{Msg: "channel is required: managed devices cannot search or read Slack without a channel", Status: http.StatusForbidden}
		}
		acct, err := cfg.ResolveAccount(q.Get("account"), channelID)
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			if !deviceAuthorizedForSlackerAccount(cfg, c.Name, acct.ID) {
				return &core.FleetError{
					Msg:    fmt.Sprintf("%s is not authorized for Slack account %q", c.Name, acct.ID),
					Status: http.StatusForbidden,
				}
			}
			if !deviceAuthorizedForSlackerChannel(cfg, c.Name, acct.ID, channelID) {
				return &core.FleetError{
					Msg:    fmt.Sprintf("%s is not authorized for Slack channel %q", c.Name, channelID),
					Status: http.StatusForbidden,
				}
			}
		}
		if acct.UserToken == "" {
			return &core.FleetError{Msg: fmt.Sprintf("account %q has no user_token configured", acct.ID), Status: http.StatusBadRequest}
		}
		res, err := slackerClient(fleet).ReadMessages(r.Context(), acct.UserToken, slacker.ReadMessagesOpts{
			ChannelID: channelID,
			ThreadTS:  q.Get("thread_ts"),
			Query:     q.Get("query"),
			Oldest:    q.Get("oldest"),
			Latest:    q.Get("latest"),
			Limit:     queryInt(r, "limit"),
		})
		if err != nil {
			if se, ok := errors.AsType[*slacker.SlackerError](err); ok {
				return se
			}
			return &core.FleetError{Msg: "Slack read failed: " + err.Error(), Status: http.StatusBadGateway}
		}
		res.Account = acct.ID
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func handleSlackerSend(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Account  string `json:"account"`
			Channel  string `json:"channel"`
			Text     string `json:"text"`
			ThreadTS string `json:"thread_ts"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		channelID := strings.TrimSpace(req.Channel)
		if channelID == "" || strings.TrimSpace(req.Text) == "" {
			return &core.FleetError{Msg: "channel and text are required", Status: http.StatusBadRequest}
		}
		cfg, err := slacker.LoadConfig(fleet.SlackerConfigPath)
		if err != nil {
			return err
		}
		acct, err := cfg.ResolveAccount(req.Account, channelID)
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			if !deviceAuthorizedForSlackerAccount(cfg, c.Name, acct.ID) {
				return &core.FleetError{
					Msg:    fmt.Sprintf("%s is not authorized for Slack account %q", c.Name, acct.ID),
					Status: http.StatusForbidden,
				}
			}
			if !deviceAuthorizedForSlackerChannel(cfg, c.Name, acct.ID, channelID) {
				return &core.FleetError{
					Msg:    fmt.Sprintf("%s is not authorized for Slack channel %q", c.Name, channelID),
					Status: http.StatusForbidden,
				}
			}
		}
		if !cfg.CanSendToChannel(acct.ID, channelID) {
			return &core.FleetError{
				Msg:    fmt.Sprintf("channel %q is not mapped on account %q (map it or enable allow_unmapped_send)", channelID, acct.ID),
				Status: http.StatusForbidden,
			}
		}
		tok := cmp.Or(acct.BotToken, acct.UserToken)
		if tok == "" {
			return &core.FleetError{Msg: fmt.Sprintf("account %q has no user_token or bot_token configured", acct.ID), Status: http.StatusBadRequest}
		}
		posted, err := slackerClient(fleet).PostMessage(r.Context(), tok, channelID, req.Text, req.ThreadTS)
		if err != nil {
			return &core.FleetError{Msg: "Slack chat.postMessage failed: " + err.Error(), Status: http.StatusBadGateway}
		}
		posted.Account = acct.ID
		writeJSON(w, http.StatusOK, posted)
		return nil
	}
}
