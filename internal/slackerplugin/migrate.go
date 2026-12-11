package slackerplugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

type legacyAccountConfig struct {
	ID                string `json:"id"`
	Enabled           bool   `json:"enabled"`
	AppToken          string `json:"app_token,omitempty"`
	UserToken         string `json:"user_token,omitempty"`
	BotToken          string `json:"bot_token,omitempty"`
	AppTokenOPRef     string `json:"app_token_op_ref,omitempty"`
	UserTokenOPRef    string `json:"user_token_op_ref,omitempty"`
	BotTokenOPRef     string `json:"bot_token_op_ref,omitempty"`
	AuthorizedUserID  string `json:"authorized_user_id"`
	AuthorizedUser    string `json:"authorized_user,omitempty"`
	BotUserID         string `json:"bot_user_id,omitempty"`
	BotUser           string `json:"bot_user,omitempty"`
	TeamID            string `json:"team_id,omitempty"`
	TeamName          string `json:"team_name,omitempty"`
	AllowUnmappedSend bool   `json:"allow_unmapped_send,omitempty"`
	AllowSelfEvents   bool   `json:"allow_self_events,omitempty"`
}

type legacyChannelMapping struct {
	Account     string   `json:"account,omitempty"`
	ChannelID   string   `json:"channel_id"`
	ChannelName string   `json:"channel_name,omitempty"`
	Device      string   `json:"device,omitempty"`
	Devices     []string `json:"devices,omitempty"`
	Strategy    string   `json:"strategy,omitempty"`
	Policy      string   `json:"policy,omitempty"`
	RepoPath    string   `json:"repo_path,omitempty"`
	UseTmux     bool     `json:"use_tmux,omitempty"`
}

type legacyConfig struct {
	Accounts         map[string]legacyAccountConfig  `json:"accounts,omitempty"`
	Channels         map[string]legacyChannelMapping `json:"channels,omitempty"`
	Emojis           map[string]string               `json:"emojis,omitempty"`
	Enabled          bool                            `json:"enabled,omitempty"`
	AppToken         string                          `json:"app_token,omitempty"`
	UserToken        string                          `json:"user_token,omitempty"`
	BotToken         string                          `json:"bot_token,omitempty"`
	AppTokenOPRef    string                          `json:"app_token_op_ref,omitempty"`
	UserTokenOPRef   string                          `json:"user_token_op_ref,omitempty"`
	BotTokenOPRef    string                          `json:"bot_token_op_ref,omitempty"`
	AuthorizedUserID string                          `json:"authorized_user_id,omitempty"`
	AuthorizedUser   string                          `json:"authorized_user,omitempty"`
	BotUserID        string                          `json:"bot_user_id,omitempty"`
	BotUser          string                          `json:"bot_user,omitempty"`
	TeamID           string                          `json:"team_id,omitempty"`
	TeamName         string                          `json:"team_name,omitempty"`
}

// MigrationResult summarizes legacy slacker.json -> slacker.db migration.
type MigrationResult struct {
	Migrated bool     `json:"migrated"`
	Profiles []string `json:"profiles,omitempty"`
	Channels int      `json:"channels"`
	Emojis   int      `json:"emojis"`
	Warnings []string `json:"warnings,omitempty"`
}

func promoteTopLevelLegacyAccount(legacy *legacyConfig) {
	if len(legacy.Accounts) == 0 && (legacy.Enabled || legacy.AppToken != "" || legacy.UserToken != "" || legacy.AuthorizedUserID != "") {
		legacy.Accounts = map[string]legacyAccountConfig{
			DefaultAccountID: {
				ID:               DefaultAccountID,
				Enabled:          legacy.Enabled,
				AppToken:         legacy.AppToken,
				UserToken:        legacy.UserToken,
				BotToken:         legacy.BotToken,
				AppTokenOPRef:    legacy.AppTokenOPRef,
				UserTokenOPRef:   legacy.UserTokenOPRef,
				BotTokenOPRef:    legacy.BotTokenOPRef,
				AuthorizedUserID: legacy.AuthorizedUserID,
				AuthorizedUser:   legacy.AuthorizedUser,
				BotUserID:        legacy.BotUserID,
				BotUser:          legacy.BotUser,
				TeamID:           legacy.TeamID,
				TeamName:         legacy.TeamName,
			},
		}
	}
}

func migrateLegacyAccounts(
	ctx context.Context,
	stateDir string,
	store *Store,
	inst plugins.InstalledPlugin,
	runner plugins.CmdRunner,
	accounts map[string]legacyAccountConfig,
	res *MigrationResult,
) error {
	for rawID, acct := range accounts {
		id, nErr := NormalizeAccountID(cmp.Or(acct.ID, rawID))
		if nErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("skipped invalid account %q: %v", rawID, nErr))
			continue
		}
		if err := store.UpsertAccount(AccountMeta{
			ID:                id,
			Enabled:           acct.Enabled,
			AuthorizedUserID:  acct.AuthorizedUserID,
			AuthorizedUser:    acct.AuthorizedUser,
			BotUserID:         acct.BotUserID,
			BotUser:           acct.BotUser,
			TeamID:            acct.TeamID,
			TeamName:          acct.TeamName,
			AllowUnmappedSend: acct.AllowUnmappedSend,
			AllowSelfEvents:   acct.AllowSelfEvents,
		}); err != nil {
			return err
		}
		overrides := map[string]string{}
		if v := resolveMigratedSecret(ctx, runner, acct.AppToken, acct.AppTokenOPRef); v != "" {
			overrides["app_token"] = v
		}
		if v := resolveMigratedSecret(ctx, runner, acct.UserToken, acct.UserTokenOPRef); v != "" {
			overrides["user_token"] = v
		}
		if v := resolveMigratedSecret(ctx, runner, acct.BotToken, acct.BotTokenOPRef); v != "" {
			overrides["bot_token"] = v
		}
		if len(overrides) > 0 && inst.Manifest.Secrets != nil {
			if _, oErr := plugins.OnboardSecrets(ctx, stateDir, inst, plugins.OnboardOpts{
				Profile:   id,
				Overrides: overrides,
				Runner:    runner,
			}); oErr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("1Password onboarding for profile %q skipped (%v); run 'fleet plugin setup slacker --profile %s'", id, oErr, id))
				continue
			}
			res.Profiles = append(res.Profiles, id)
		} else if len(overrides) > 0 || acct.Enabled {
			res.Profiles = append(res.Profiles, id)
		}
	}
	return nil
}

func migrateLegacyChannels(store *Store, channels map[string]legacyChannelMapping, res *MigrationResult) {
	for rawKey, ch := range channels {
		acctID, nErr := NormalizeAccountID(ch.Account)
		if nErr != nil {
			acctID = DefaultAccountID
		}
		cid := strings.TrimSpace(ch.ChannelID)
		if cid == "" {
			if _, after, ok := strings.Cut(rawKey, ":"); ok {
				cid = strings.TrimSpace(after)
			} else {
				cid = strings.TrimSpace(rawKey)
			}
		}
		if cid == "" {
			continue
		}
		devs := agents.NormalizeDeviceList(ch.Devices)
		if len(devs) == 0 && strings.TrimSpace(ch.Device) != "" {
			devs = []string{strings.TrimSpace(ch.Device)}
		}
		if _, err := store.UpsertChannel(ChannelMapping{
			Account:        acctID,
			ChannelID:      cid,
			ChannelName:    ch.ChannelName,
			Enabled:        true,
			Devices:        devs,
			Strategy:       ch.Strategy,
			Policy:         cmp.Or(ch.Policy, DefaultSpawnPolicy),
			RepoPath:       ch.RepoPath,
			UseTmux:        ch.UseTmux,
			AllowAgentRead: true,
			AllowAgentSend: true,
			AllowedDevices: devs,
		}); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("channel %s migration warning: %v", cid, err))
			continue
		}
		res.Channels++
	}
}

// MigrateLegacy imports legacy <stateDir>/slacker.json into <dataDir>/slacker.db and
// 1Password plugin-slacker profiles via plugins.OnboardSecrets, then renames slacker.json
// to slacker.json.migrated (mode 0600).
func MigrateLegacy(ctx context.Context, stateDir, dataDir string, inst plugins.InstalledPlugin, runner plugins.CmdRunner) (MigrationResult, error) {
	var res MigrationResult
	legacyPath := filepath.Join(stateDir, "slacker.json")
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return res, nil
	}
	var legacy legacyConfig
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return res, fmt.Errorf("invalid legacy slacker.json: %w", err)
	}
	promoteTopLevelLegacyAccount(&legacy)

	store, err := Open(filepath.Join(dataDir, "slacker.db"))
	if err != nil {
		return res, err
	}
	defer func() { _ = store.Close() }()

	if err := migrateLegacyAccounts(ctx, stateDir, store, inst, runner, legacy.Accounts, &res); err != nil {
		return res, err
	}
	migrateLegacyChannels(store, legacy.Channels, &res)

	for rawEmoji, rawHarness := range legacy.Emojis {
		if _, err := store.UpsertEmoji(EmojiMapping{Emoji: rawEmoji, Harness: rawHarness}); err == nil {
			res.Emojis++
		}
	}

	migratedPath := legacyPath + ".migrated"
	if err := os.Chmod(legacyPath, 0o600); err != nil {
		res.Warnings = append(res.Warnings, err.Error())
	}
	if err := os.Rename(legacyPath, migratedPath); err != nil {
		if _, wErr := paths.WriteFileAtomic(migratedPath, raw, 0o600, nil, nil); wErr == nil {
			_ = os.Remove(legacyPath)
		} else {
			res.Warnings = append(res.Warnings, fmt.Sprintf("could not rename legacy slacker.json: %v", err))
		}
	}
	res.Migrated = true
	return res, nil
}

func resolveMigratedSecret(ctx context.Context, runner plugins.CmdRunner, direct, opRef string) string {
	val := strings.TrimSpace(direct)
	if val != "" && !strings.HasPrefix(val, "op://") {
		return val
	}
	ref := strings.TrimSpace(cmp.Or(opRef, val))
	if ref == "" || !strings.HasPrefix(ref, "op://") {
		return ""
	}
	if runner != nil {
		out, _, err := runner(ctx, nil, "op", "read", ref)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	out, err := exec.CommandContext(ctx, "op", "read", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
