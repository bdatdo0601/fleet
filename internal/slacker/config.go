package slacker

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func normalizeAccounts(cfg *Config) {
	if len(cfg.Accounts) == 0 && (cfg.Enabled || cfg.AppToken != "" || cfg.UserToken != "" || cfg.AuthorizedUserID != "") {
		cfg.Accounts[DefaultAccountID] = AccountConfig{
			ID:               DefaultAccountID,
			Enabled:          cfg.Enabled,
			AppToken:         cfg.AppToken,
			UserToken:        cfg.UserToken,
			BotToken:         cfg.BotToken,
			AppTokenOPRef:    cfg.AppTokenOPRef,
			UserTokenOPRef:   cfg.UserTokenOPRef,
			BotTokenOPRef:    cfg.BotTokenOPRef,
			AuthorizedUserID: cfg.AuthorizedUserID,
			AuthorizedUser:   cfg.AuthorizedUser,
			BotUserID:        cfg.BotUserID,
			BotUser:          cfg.BotUser,
			TeamID:           cfg.TeamID,
			TeamName:         cfg.TeamName,
		}
	}
	for id, acct := range cfg.Accounts {
		acct.ID = id
		cfg.Accounts[id] = acct
	}
}

func normalizeChannelMappings(channels map[string]ChannelMapping) {
	for k, ch := range channels {
		if ch.Account == "" {
			ch.Account = DefaultAccountID
		}
		devs := agents.NormalizeDeviceList(ch.Devices)
		if len(devs) == 0 && strings.TrimSpace(ch.Device) != "" {
			devs = []string{strings.TrimSpace(ch.Device)}
		}
		ch.Devices = devs
		if len(devs) == 1 {
			ch.Device = devs[0]
		} else {
			ch.Device = ""
		}
		if strat, err := agents.NormalizeStrategy(ch.Strategy); err == nil {
			ch.Strategy = strat
		}
		if pol, err := agents.NormalizePolicy(ch.Policy); err == nil {
			ch.Policy = pol
		}
		channels[k] = ch
	}
}

func normalizeLoadedConfig(cfg *Config) {
	if cfg.Accounts == nil {
		cfg.Accounts = map[string]AccountConfig{}
	}
	if cfg.Channels == nil {
		cfg.Channels = map[string]ChannelMapping{}
	}
	if cfg.Emojis == nil {
		cfg.Emojis = map[string]string{}
	}
	normalizeAccounts(cfg)
	normalizeChannelMappings(cfg.Channels)
}

// LoadConfig reads ~/.fleet/slacker.json, returning an empty initialized Config if absent.
func LoadConfig(path string) (Config, error) {
	cfg := Config{
		Accounts: map[string]AccountConfig{},
		Channels: map[string]ChannelMapping{},
		Emojis:   map[string]string{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid slacker config %s: %w", path, err)
	}
	normalizeLoadedConfig(&cfg)
	return cfg, nil
}

// SaveConfig atomically writes Config with 0600 permissions.
func SaveConfig(path string, cfg Config) error {
	next := cloneConfig(cfg)
	normalizeLoadedConfig(&next)
	next.Enabled = false
	next.AppToken, next.UserToken, next.BotToken = "", "", ""
	next.AppTokenOPRef, next.UserTokenOPRef, next.BotTokenOPRef = "", "", ""
	next.AuthorizedUserID, next.AuthorizedUser, next.BotUserID, next.BotUser, next.TeamID, next.TeamName = "", "", "", "", "", ""

	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(path, append(b, '\n'), 0o600, nil, nil)
	return err
}

// SortedAccounts returns all configured accounts sorted by ID.
func (c Config) SortedAccounts() []AccountConfig {
	keys := make([]string, 0, len(c.Accounts))
	for k := range c.Accounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]AccountConfig, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.Accounts[k])
	}
	return out
}

// EnabledAccounts returns accounts that are enabled and have complete credentials.
func (c Config) EnabledAccounts() []AccountConfig {
	var out []AccountConfig
	for _, a := range c.SortedAccounts() {
		if a.Enabled && a.configured() {
			out = append(out, a)
		}
	}
	return out
}

func (c Config) primaryAccount() (AccountConfig, bool) {
	if a, ok := c.Accounts[DefaultAccountID]; ok {
		return a, true
	}
	sorted := c.SortedAccounts()
	if len(sorted) > 0 {
		return sorted[0], true
	}
	return AccountConfig{}, false
}

// EffectiveChannelDevices returns ch's explicit devices or falls back to ch.Device.
func EffectiveChannelDevices(ch ChannelMapping) []string {
	if devs := agents.NormalizeDeviceList(ch.Devices); len(devs) > 0 {
		return devs
	}
	if d := strings.TrimSpace(ch.Device); d != "" {
		return []string{d}
	}
	return nil
}

// EffectiveChannelPolicy returns ch's explicit policy or falls back to DefaultSpawnPolicy ("auto").
func EffectiveChannelPolicy(ch ChannelMapping) string {
	return cmp.Or(strings.TrimSpace(ch.Policy), DefaultSpawnPolicy)
}

// View returns a redacted ConfigView safe for HTTP/CLI display.
func (c Config) View() ConfigView {
	channels := make(map[string]ChannelMapping, len(c.Channels))
	for k, ch := range c.Channels {
		ch.Devices = slices.Clone(ch.Devices)
		channels[k] = ch
	}
	emojis := make(map[string]string, len(c.Emojis))
	maps.Copy(emojis, c.Emojis)
	accts := make(map[string]AccountView, len(c.Accounts))
	anyEnabled, anyConfigured := false, false
	for id, a := range c.Accounts {
		v := a.View()
		accts[id] = v
		if a.Enabled {
			anyEnabled = true
		}
		if v.Configured {
			anyConfigured = true
		}
	}
	view := ConfigView{
		Accounts:   accts,
		Enabled:    anyEnabled,
		Configured: anyConfigured,
		Channels:   channels,
		Emojis:     emojis,
		UpdatedAt:  c.UpdatedAt,
	}
	if p, ok := c.primaryAccount(); ok {
		pv := p.View()
		view.HasAppToken = pv.HasAppToken
		view.AppTokenHint = pv.AppTokenHint
		view.HasUserToken = pv.HasUserToken
		view.UserTokenHint = pv.UserTokenHint
		view.HasBotToken = pv.HasBotToken
		view.BotTokenHint = pv.BotTokenHint
		view.AppTokenOPRef = pv.AppTokenOPRef
		view.UserTokenOPRef = pv.UserTokenOPRef
		view.BotTokenOPRef = pv.BotTokenOPRef
		view.AuthorizedUserID = pv.AuthorizedUserID
		view.AuthorizedUser = pv.AuthorizedUser
		view.BotUserID = pv.BotUserID
		view.BotUser = pv.BotUser
		view.TeamID = pv.TeamID
		view.TeamName = pv.TeamName
		view.AllowUnmappedSend = pv.AllowUnmappedSend
		view.AllowSelfEvents = pv.AllowSelfEvents
	}
	return view
}

// FindChannel looks up a channel mapping for (account, channelID).
func (c Config) FindChannel(account, channelID string) (ChannelMapping, bool) {
	acct := strings.ToLower(strings.TrimSpace(cmp.Or(account, DefaultAccountID)))
	if ch, ok := c.Channels[ChannelKey(acct, channelID)]; ok {
		return ch, true
	}
	if ch, ok := c.Channels[channelID]; ok && cmp.Or(ch.Account, DefaultAccountID) == acct {
		return ch, true
	}
	for _, ch := range c.Channels {
		if ch.ChannelID == channelID && cmp.Or(ch.Account, DefaultAccountID) == acct {
			return ch, true
		}
	}
	return ChannelMapping{}, false
}

// ResolveAccount resolves the target Slack account from an explicit account name, a mapped channel, or defaults.
func (c Config) ResolveAccount(account, channelID string) (AccountConfig, error) {
	if strings.TrimSpace(account) != "" {
		id, err := NormalizeAccountID(account)
		if err != nil {
			return AccountConfig{}, err
		}
		acct, ok := c.Accounts[id]
		if !ok {
			return AccountConfig{}, newSlackerErr(fmt.Sprintf("unknown Slack account %q", id), 404)
		}
		return acct, nil
	}
	if channelID != "" {
		var matched []AccountConfig
		for _, ch := range c.Channels {
			if ch.ChannelID == channelID {
				acctID := cmp.Or(ch.Account, DefaultAccountID)
				if a, ok := c.Accounts[acctID]; ok {
					matched = append(matched, a)
				}
			}
		}
		if len(matched) == 1 {
			return matched[0], nil
		}
	}
	if len(c.Accounts) == 1 {
		for _, a := range c.Accounts {
			return a, nil
		}
	}
	if a, ok := c.Accounts[DefaultAccountID]; ok {
		return a, nil
	}
	if len(c.Accounts) == 0 {
		return AccountConfig{}, newSlackerErr("no Slack accounts configured", 400)
	}
	return AccountConfig{}, newSlackerErr("multiple Slack accounts configured; specify account", 400)
}

// CanSendToChannel reports whether outbound messages on accountID are permitted for channelID.
func (c Config) CanSendToChannel(accountID, channelID string) bool {
	acct, ok := c.Accounts[accountID]
	if !ok {
		return false
	}
	if acct.AllowUnmappedSend {
		return true
	}
	_, mapped := c.FindChannel(accountID, channelID)
	return mapped
}

// SortedChannels returns channel mappings sorted by ChannelKey.
func (c Config) SortedChannels() []ChannelMapping {
	keys := make([]string, 0, len(c.Channels))
	for k := range c.Channels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ChannelMapping, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.Channels[k])
	}
	return out
}
