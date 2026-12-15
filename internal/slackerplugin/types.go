// Package slackerplugin implements the built-in Fleet Slacker plugin runtime:
// multi-account Slack Socket Mode listener, webhook verifier, Streamable HTTP MCP server,
// SSE event outbox stream, standalone management Web UI, and legacy slacker.json migration.
package slackerplugin

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

const (
	// PluginName is the built-in Fleet plugin name for Slacker.
	PluginName = "slacker"
	// DefaultAccountID is the implicit Slack account identifier used when none is specified.
	DefaultAccountID = "default"
	// DefaultSpawnPolicy is the default permission policy for Slack-triggered spawns when a channel omits policy.
	DefaultSpawnPolicy = string(session.PolicyAuto)
	// DefaultPort is the loopback port reserved for builtin:slacker.
	DefaultPort = 18421
	// ReadToolName is the canonical Fleet MCP tool name for reading Slack messages.
	ReadToolName = "mcp__slacker__read_messages"
	// SendToolName is the canonical Fleet MCP tool name for sending Slack messages.
	SendToolName = "mcp__slacker__send_message"
)

// SlackerError represents a caller-level error carrying an HTTP status code.
type SlackerError struct {
	Msg    string
	Status int
}

func (e *SlackerError) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *SlackerError) HTTPStatus() int { return e.Status }

func newSlackerErr(msg string, status int) *SlackerError {
	if status == 0 {
		status = 400
	}
	return &SlackerError{Msg: msg, Status: status}
}

// AccountMeta stores non-secret Slack workspace/user account metadata in slacker.db.
// Plaintext tokens are supplied at runtime via profile-prefixed environment variables.
type AccountMeta struct {
	ID                string `json:"id"`
	Enabled           bool   `json:"enabled"`
	AuthorizedUserID  string `json:"authorized_user_id"`
	AuthorizedUser    string `json:"authorized_user,omitempty"`
	BotUserID         string `json:"bot_user_id,omitempty"`
	BotUser           string `json:"bot_user,omitempty"`
	TeamID            string `json:"team_id,omitempty"`
	TeamName          string `json:"team_name,omitempty"`
	TeamURL           string `json:"team_url,omitempty"`
	AllowUnmappedSend bool   `json:"allow_unmapped_send"`
	AllowSelfEvents   bool   `json:"allow_self_events"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

// AccountTokens holds in-memory Slack credentials resolved from plugin secret profiles.
type AccountTokens struct {
	AccountID     string
	AppToken      string
	UserToken     string
	BotToken      string
	SigningSecret string
}

// AccountRuntime combines persisted AccountMeta with runtime AccountTokens.
type AccountRuntime struct {
	AccountMeta
	Tokens AccountTokens `json:"-"`
}

// Configured reports whether the account has the minimum credentials and identity for Socket Mode.
func (a AccountRuntime) Configured() bool {
	return a.Tokens.AppToken != "" && a.Tokens.UserToken != "" && a.AuthorizedUserID != ""
}

// AccountView is the redacted view of an account returned over HTTP/MCP APIs.
type AccountView struct {
	ID                string `json:"id"`
	Enabled           bool   `json:"enabled"`
	Configured        bool   `json:"configured"`
	HasAppToken       bool   `json:"has_app_token"`
	AppTokenHint      string `json:"app_token_hint,omitempty"`
	HasUserToken      bool   `json:"has_user_token"`
	UserTokenHint     string `json:"user_token_hint,omitempty"`
	HasBotToken       bool   `json:"has_bot_token"`
	BotTokenHint      string `json:"bot_token_hint,omitempty"`
	HasSigningSecret  bool   `json:"has_signing_secret"`
	SigningSecretHint string `json:"signing_secret_hint,omitempty"`
	AuthorizedUserID  string `json:"authorized_user_id"`
	AuthorizedUser    string `json:"authorized_user,omitempty"`
	BotUserID         string `json:"bot_user_id,omitempty"`
	BotUser           string `json:"bot_user,omitempty"`
	TeamID            string `json:"team_id,omitempty"`
	TeamName          string `json:"team_name,omitempty"`
	TeamURL           string `json:"team_url,omitempty"`
	AllowUnmappedSend bool   `json:"allow_unmapped_send"`
	AllowSelfEvents   bool   `json:"allow_self_events"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

// View returns the redacted AccountView for a.
func (a AccountRuntime) View() AccountView {
	return AccountView{
		ID:                a.ID,
		Enabled:           a.Enabled,
		Configured:        a.Configured(),
		HasAppToken:       a.Tokens.AppToken != "",
		AppTokenHint:      MaskSecret(a.Tokens.AppToken),
		HasUserToken:      a.Tokens.UserToken != "",
		UserTokenHint:     MaskSecret(a.Tokens.UserToken),
		HasBotToken:       a.Tokens.BotToken != "",
		BotTokenHint:      MaskSecret(a.Tokens.BotToken),
		HasSigningSecret:  a.Tokens.SigningSecret != "",
		SigningSecretHint: MaskSecret(a.Tokens.SigningSecret),
		AuthorizedUserID:  a.AuthorizedUserID,
		AuthorizedUser:    a.AuthorizedUser,
		BotUserID:         a.BotUserID,
		BotUser:           a.BotUser,
		TeamID:            a.TeamID,
		TeamName:          a.TeamName,
		TeamURL:           a.TeamURL,
		AllowUnmappedSend: a.AllowUnmappedSend,
		AllowSelfEvents:   a.AllowSelfEvents,
		UpdatedAt:         a.UpdatedAt,
	}
}

// Redacted returns a copy safe for non-admin device callers without token hints.
func (v AccountView) Redacted() AccountView {
	v.AppTokenHint = ""
	v.UserTokenHint = ""
	v.BotTokenHint = ""
	v.SigningSecretHint = ""
	return v
}

// TrackedContext identifies a Slack conversation currently bound to an open assistant topic.
type TrackedContext struct {
	Account     string `json:"account"`
	ChannelID   string `json:"channel_id"`
	ChannelType string `json:"channel_type,omitempty"`
	ThreadTS    string `json:"thread_ts,omitempty"`
	RootTS      string `json:"root_ts,omitempty"`
	TopicID     string `json:"topic_id,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// ChannelMapping maps a Slack (account, channel_id) pair to spawn routing and per-device ACLs.
type ChannelMapping struct {
	Account        string   `json:"account,omitempty"`
	ChannelID      string   `json:"channel_id"`
	ChannelName    string   `json:"channel_name,omitempty"`
	ChannelURL     string   `json:"channel_url,omitempty"`
	Enabled        bool     `json:"enabled"`
	Devices        []string `json:"devices,omitempty"`
	Device         string   `json:"device,omitempty"`
	Harness        string   `json:"harness,omitempty"`
	Backend        string   `json:"backend,omitempty"`
	Strategy       string   `json:"strategy,omitempty"`
	Policy         string   `json:"policy,omitempty"`
	RepoPath       string   `json:"repo_path,omitempty"`
	UseTmux        bool     `json:"use_tmux,omitempty"`
	AllowAgentRead bool     `json:"allow_agent_read"`
	AllowAgentSend bool     `json:"allow_agent_send"`
	AllowedDevices []string `json:"allowed_devices,omitempty"`
	ReactionEmojis []string `json:"reaction_emojis,omitempty"`
	PromptTemplate string   `json:"prompt_template,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

// EmojiMapping maps a Slack emoji reaction name to an agent harness and optional spawn overrides.
type EmojiMapping struct {
	Emoji        string `json:"emoji"`
	Harness      string `json:"harness"`
	Backend      string `json:"backend,omitempty"`
	PromptPrefix string `json:"prompt_prefix,omitempty"`
	Policy       string `json:"policy,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// CachedSlackUser stores a cached Slack user identity in slacker.db.
type CachedSlackUser struct {
	Account     string `json:"account"`
	UserID      string `json:"user_id"`
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	RealName    string `json:"real_name,omitempty"`
	IsBot       bool   `json:"is_bot,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// PreferredName returns the best human-readable name available for the cached Slack user.
func (u CachedSlackUser) PreferredName() string {
	return cmp.Or(strings.TrimSpace(u.DisplayName), strings.TrimSpace(u.RealName), strings.TrimSpace(u.Username), strings.TrimSpace(u.UserID))
}

// CachedSlackChannel stores a cached Slack channel or DM identity in slacker.db.
type CachedSlackChannel struct {
	Account     string `json:"account"`
	ChannelID   string `json:"channel_id"`
	Name        string `json:"name,omitempty"`
	ChannelType string `json:"channel_type,omitempty"`
	IsPrivate   bool   `json:"is_private,omitempty"`
	DMUserID    string `json:"dm_user_id,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// RuntimeStatus tracks Socket Mode listener liveness in slacker.db.
type RuntimeStatus struct {
	Role        string `json:"role"`
	PID         int    `json:"pid"`
	Connected   bool   `json:"connected"`
	LastEventAt string `json:"last_event_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	UpdatedAt   string `json:"updated_at"`
}

var (
	unsafeNameCharsRE    = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	accountIDRE          = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	slackChannelIDRE     = regexp.MustCompile(`^[CGD][A-Z0-9]{6,}$`)
	slackPathChannelIDRE = regexp.MustCompile(`^[CGD][A-Z0-9]{2,}$`)
)

// MaskSecret redacts a token/secret for display without leaking secret material.
func MaskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) >= 16 {
		return s[:8] + "..." + s[len(s)-4:]
	}
	return "***"
}

// NormalizeEmoji strips surrounding colons and lowercases the emoji name.
func NormalizeEmoji(raw string) string {
	return strings.Trim(strings.TrimSpace(strings.ToLower(raw)), ":")
}

// NormalizeAccountID validates and normalizes a Slack account identifier, defaulting empty to "default".
func NormalizeAccountID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" {
		return DefaultAccountID, nil
	}
	if !accountIDRE.MatchString(id) {
		return "", newSlackerErr("account id must be 1-32 lowercase letters, digits, dashes, or underscores", 400)
	}
	return id, nil
}

// ChannelKey builds the canonical key for an (account, channelID) mapping.
func ChannelKey(account, channelID string) string {
	acct := cmp.Or(strings.ToLower(strings.TrimSpace(account)), DefaultAccountID)
	cid := strings.TrimSpace(channelID)
	if acct == DefaultAccountID {
		return cid
	}
	return acct + ":" + cid
}

func sanitizeNameSegment(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = unsafeNameCharsRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if s == "" {
		return fallback
	}
	return s
}

// DeterministicSessionName derives a stable, valid session name scoped by account when non-default.
func DeterministicSessionName(account, channelID, messageTS string) string {
	acct := strings.ToLower(strings.TrimSpace(account))
	ch := sanitizeNameSegment(channelID, "chan")
	ts := sanitizeNameSegment(strings.ReplaceAll(messageTS, ".", "-"), "0")
	if acct == "" || acct == DefaultAccountID {
		return "slack-" + ch + "-" + ts
	}
	return "slack-" + sanitizeNameSegment(acct, "acct") + "-" + ch + "-" + ts
}

// DefaultEmojis returns starter emoji-to-harness mappings seeded when slacker.db is initialized.
func DefaultEmojis() []EmojiMapping {
	return []EmojiMapping{
		{Emoji: "claude", Harness: session.HarnessClaude},
		{Emoji: "agy", Harness: session.HarnessAgy},
		{Emoji: "antigravity", Harness: session.HarnessAgy},
		{Emoji: "codex", Harness: session.HarnessCodex},
	}
}

// EffectiveChannelDevices returns ch's normalized spawn device targets.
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

// DeviceCanAccessChannel checks non-admin device permissions for reading or sending on ch.
// Empty AllowedDevices permits any device when allowFlag is true.
func (ch ChannelMapping) DeviceCanAccessChannel(deviceName string, needSend bool) bool {
	if !ch.Enabled {
		return false
	}
	if needSend {
		if !ch.AllowAgentSend {
			return false
		}
	} else if !ch.AllowAgentRead {
		return false
	}
	if len(ch.AllowedDevices) == 0 {
		return true
	}
	return slices.Contains(ch.AllowedDevices, deviceName)
}

func normalizeChannelMapping(ch ChannelMapping) (ChannelMapping, error) {
	acctID, err := NormalizeAccountID(ch.Account)
	if err != nil {
		return ch, err
	}
	cid := strings.TrimSpace(ch.ChannelID)
	if cid == "" {
		return ch, newSlackerErr("channel_id is required", 400)
	}
	devs := agents.NormalizeDeviceList(ch.Devices)
	if len(devs) == 0 && strings.TrimSpace(ch.Device) != "" {
		devs = []string{strings.TrimSpace(ch.Device)}
	}
	strat, err := agents.NormalizeStrategy(ch.Strategy)
	if err != nil {
		return ch, newSlackerErr(err.Error(), 400)
	}
	pol, err := agents.NormalizePolicy(ch.Policy)
	if err != nil {
		return ch, newSlackerErr(err.Error(), 400)
	}
	var harness string
	if strings.TrimSpace(ch.Harness) != "" {
		h, ok := session.NormalizeHarness(ch.Harness)
		if !ok {
			return ch, newSlackerErr("invalid harness (expected claude, agy, or codex)", 400)
		}
		harness = h
	}
	allowedDevs := agents.NormalizeDeviceList(ch.AllowedDevices)
	var emojis []string
	seenEmoji := map[string]bool{}
	for _, raw := range ch.ReactionEmojis {
		if em := NormalizeEmoji(raw); em != "" && !seenEmoji[em] {
			seenEmoji[em] = true
			emojis = append(emojis, em)
		}
	}

	ch.Account = acctID
	ch.ChannelID = cid
	ch.ChannelName = strings.TrimPrefix(strings.TrimSpace(ch.ChannelName), "#")
	ch.Devices = devs
	if len(devs) == 1 {
		ch.Device = devs[0]
	} else {
		ch.Device = ""
	}
	ch.Harness = harness
	ch.Backend = strings.TrimSpace(ch.Backend)
	ch.Strategy = strat
	ch.Policy = cmp.Or(pol, DefaultSpawnPolicy)
	ch.RepoPath = strings.TrimSpace(ch.RepoPath)
	ch.AllowedDevices = allowedDevs
	ch.ReactionEmojis = emojis
	ch.PromptTemplate = strings.TrimSpace(ch.PromptTemplate)
	return ch, nil
}

func normalizeEmojiMapping(em EmojiMapping) (EmojiMapping, error) {
	name := NormalizeEmoji(em.Emoji)
	if name == "" {
		return em, newSlackerErr("emoji name is required", 400)
	}
	h, ok := session.NormalizeHarness(em.Harness)
	if !ok {
		return em, newSlackerErr("invalid harness (expected claude, agy, or codex)", 400)
	}
	pol := ""
	if strings.TrimSpace(em.Policy) != "" {
		normPol, err := agents.NormalizePolicy(em.Policy)
		if err != nil {
			return em, newSlackerErr(err.Error(), 400)
		}
		pol = normPol
	}
	em.Emoji = name
	em.Harness = h
	em.Backend = strings.TrimSpace(em.Backend)
	em.PromptPrefix = strings.TrimSpace(em.PromptPrefix)
	em.Policy = pol
	return em, nil
}

func isResolutionEmoji(raw string) bool {
	switch NormalizeEmoji(raw) {
	case "white_check_mark", "heavy_check_mark", "ballot_box_with_check", "done", "check", "+1", "thumbsup", "ok_hand":
		return true
	default:
		return false
	}
}
