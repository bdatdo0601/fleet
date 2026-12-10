// Package assistant implements the lighthouse always-on personal assistant,
// OpenRouter streaming/tool loop, Decisions API routing, Obsidian vault skills
// & Observational Memory, stdio MCP client manager, and 1Password credential proxy.
package assistant

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	PrimaryVaultName = "agent"

	DefaultOpenRouterURL    = "https://openrouter.ai/api/v1"
	DefaultChatModel        = "anthropic/claude-haiku-5.5"
	DefaultFastModel        = "anthropic/claude-haiku-5.5"
	DefaultFrontierModel    = "openai/gpt-6.2-sol"
	DefaultDecisionModel    = "typesafe/jev-1.14"
	DefaultObserverModel    = "meta/muse-ember"
	DefaultHeartbeatMins    = 30
	DefaultObserveTokens    = 3000
	DefaultObserverIdleMins = 30
	DefaultReflectBytes     = 24000

	RoutingModeOff     = "off"
	RoutingModeHybrid  = "hybrid"
	RoutingModeGate    = "gate"
	RoutingModeAuto    = "auto"
	DefaultRoutingMode = RoutingModeHybrid

	DefaultFrontierBorderlineProb   = 0.60
	DefaultFrontierGateProb         = 0.80
	DefaultSameTopicProb            = 0.55
	DefaultFrontierGrantMaxTurns    = 5
	DefaultFrontierGrantMaxCostUSD  = 0.25
	DefaultFrontierGrantIdleMinutes = 25
	DefaultDecisionTimeoutMS        = 2000

	DefaultSandboxRetentionDays   = 7
	MaxSandboxRetentionDays       = 365
	DefaultSandboxMaxFileMB       = 50
	DefaultSandboxMaxTimeoutSec   = 300
	CodeModeOff                   = "off"
	CodeModeHybrid                = "hybrid"
	CodeModeOnly                  = "code_only"
	DefaultCodeMode               = CodeModeOnly
	DefaultCodeApprovalTimeoutSec = 120
	MinCodeApprovalTimeoutSec     = 15
	MaxCodeApprovalTimeoutSec     = 600

	DefaultTopicAutoArchiveMinutes = 30
	DefaultTopicAutoArchiveProb    = 0.60
	DefaultTopicSmartContinueProb  = 0.55

	DefaultLocalLLMURL       = "http://127.0.0.1:11434/v1"
	DefaultLocalLLMModel     = "qwen3:8b"
	DefaultLocalLLMKeepAlive = "2m"
	DefaultLocalLLMNumCtx    = 16384

	MCPApprovalPolicyAll        = "all"
	MCPApprovalPolicyWritesOnly = "writes_only"
	MCPApprovalPolicyNone       = "none"

	MCPLoadModeDefault  = "default"
	MCPLoadModeOnDemand = "on_demand"

	ExposureAssistantOnly   = "assistant_only"
	ExposurePersonalDevices = "personal_devices"
	ExposureTagged          = "tagged"

	DefaultEventsWaitingDwellMins     = 2
	DefaultEventsCooldownMins         = 30
	DefaultProactiveBatchDebounceSec  = 60
	DefaultProactiveAgentDebounceSec  = 30
	DefaultProactiveBatchMaxWaitMins  = 5
	DefaultProactiveSalienceThreshold = 5.0
	DefaultProactiveImmediateDebounce = 45
	DefaultProactiveMaxWakesPerHour   = 4
	DefaultProactiveMaxGeneralPingsHr = 2
	DefaultInboxPollWaitSeconds       = 20
	DefaultPullSourceIntervalMinutes  = 15

	HostPathModeReadOnly      = "read_only"
	HostPathModeReadWrite     = "read_write"
	DefaultHostExecTimeoutSec = 30
	MaxHostExecTimeoutSec     = 120
	DefaultHostReadMaxBytes   = 64 * 1024
	MaxHostReadBytes          = 256 * 1024
	MaxHostWriteBytes         = 512 * 1024
	HostExecOutputCapBytes    = 16 * 1024

	LocationPrecisionCoarse       = "coarse"
	LocationPrecisionExact        = "exact"
	DefaultLocationTTLMinutes     = 360
	MaxLocationTTLMinutes         = 10080
	DefaultWidgetActionTTLMinutes = 24 * 60
	MaxWidgetActionTTLMinutes     = 30 * 24 * 60
)

// AssistantError is an error carrying an HTTP status code for API handlers.
type AssistantError struct {
	Msg    string
	Status int
}

func (e *AssistantError) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *AssistantError) HTTPStatus() int { return cmp.Or(e.Status, http.StatusBadRequest) }

func newErr(msg string, status int) *AssistantError {
	return &AssistantError{Msg: msg, Status: cmp.Or(status, http.StatusBadRequest)}
}

// ModelConfig defines per-role OpenRouter model slugs and short slash aliases.
type ModelConfig struct {
	DefaultChat string            `json:"default_chat"`
	Fast        string            `json:"fast"`
	Frontier    string            `json:"frontier"`
	Decision    string            `json:"decision"`
	Observer    string            `json:"observer"`
	Reflector   string            `json:"reflector"`
	Heartbeat   string            `json:"heartbeat"`
	Aliases     map[string]string `json:"aliases,omitempty"`
}

// RoutingConfig controls automatic frontier escalation, hybrid retry, and topic-scoped HITL grants.
type RoutingConfig struct {
	Mode              string  `json:"mode"`
	BorderlineProb    float64 `json:"borderline_prob,omitempty"`
	GateProb          float64 `json:"gate_prob,omitempty"`
	GrantMaxTurns     int     `json:"grant_max_turns,omitempty"`
	GrantMaxCostUSD   float64 `json:"grant_max_cost_usd,omitempty"`
	GrantIdleMinutes  int     `json:"grant_idle_minutes,omitempty"`
	DailySoftCapUSD   float64 `json:"daily_soft_cap_usd,omitempty"`
	DecisionTimeoutMS int     `json:"decision_timeout_ms,omitempty"`
}

// TopicsConfig controls smart-continue topic routing and idle+decision auto-archiving.
type TopicsConfig struct {
	AutoArchiveMinutes *int    `json:"auto_archive_minutes,omitempty"`
	AutoArchiveProb    float64 `json:"auto_archive_prob,omitempty"`
	SmartContinueProb  float64 `json:"smart_continue_prob,omitempty"`
}

// MCPOAuthConfig configures OAuth 2.0 / 2.1 Authorization Code + PKCE for an HTTP MCP server.
type MCPOAuthConfig struct {
	Enabled           bool              `json:"enabled"`
	Provider          string            `json:"provider,omitempty"`
	AuthURL           string            `json:"auth_url,omitempty"`
	TokenURL          string            `json:"token_url,omitempty"`
	ClientID          string            `json:"client_id,omitempty"`
	ClientIDOPRef     string            `json:"client_id_op_ref,omitempty"`
	ClientSecret      string            `json:"client_secret,omitempty"`
	ClientSecretOPRef string            `json:"client_secret_op_ref,omitempty"`
	RefreshTokenOPRef string            `json:"refresh_token_op_ref,omitempty"`
	Scopes            []string          `json:"scopes,omitempty"`
	RedirectURI       string            `json:"redirect_uri,omitempty"`
	ExtraAuthParams   map[string]string `json:"extra_auth_params,omitempty"`
}

// MCPServerConfig describes one external stdio or Streamable HTTP/SSE MCP server managed by the assistant.
type MCPServerConfig struct {
	Name                 string            `json:"name"`
	Transport            string            `json:"transport,omitempty"`
	Command              string            `json:"command,omitempty"`
	Args                 []string          `json:"args,omitempty"`
	Env                  map[string]string `json:"env,omitempty"`
	EnvRefs              map[string]string `json:"env_refs,omitempty"`
	URL                  string            `json:"url,omitempty"`
	Headers              map[string]string `json:"headers,omitempty"`
	HeaderRefs           map[string]string `json:"header_refs,omitempty"`
	OAuth                *MCPOAuthConfig   `json:"oauth,omitempty"`
	Enabled              bool              `json:"enabled"`
	Exposure             string            `json:"exposure,omitempty"`
	FleetTags            []string          `json:"fleet_tags,omitempty"`
	RequirePersonal      *bool             `json:"require_personal,omitempty"`
	FleetRepos           []string          `json:"fleet_repos,omitempty"`
	LoadMode             string            `json:"load_mode,omitempty"`
	ApprovalPolicy       string            `json:"approval_policy,omitempty"`
	RequireApprovalTools []string          `json:"require_approval_tools,omitempty"`
}

// EventProactiveConfig controls the 3-lane batched event router, salience threshold, and wake/ping budgets.
type EventProactiveConfig struct {
	Enabled              *bool    `json:"enabled,omitempty"`
	BatchDebounceSeconds int      `json:"batch_debounce_seconds,omitempty"`
	AgentDebounceSeconds int      `json:"agent_debounce_seconds,omitempty"`
	BatchMaxWaitMinutes  int      `json:"batch_max_wait_minutes,omitempty"`
	SalienceThreshold    float64  `json:"salience_threshold,omitempty"`
	ImmediateDebounceSec int      `json:"immediate_debounce_seconds,omitempty"`
	MaxWakesPerHour      int      `json:"max_wakes_per_hour,omitempty"`
	MaxGeneralPingsHour  int      `json:"max_general_pings_per_hour,omitempty"`
	DigestEnabled        *bool    `json:"digest_enabled,omitempty"`
	DigestTimes          []string `json:"digest_times,omitempty"`
	DigestPing           *bool    `json:"digest_ping,omitempty"`
	TriageNotes          string   `json:"triage_notes,omitempty"`
	// AgentNotifyStates lists agent.transition target states that wake chat/triage by default
	// (valid: working, idle, waiting_permission, waiting_question, waiting_process, closed;
	// default: idle, waiting_permission, waiting_question).
	AgentNotifyStates []string           `json:"agent_notify_states"`
	SalienceWeights   map[string]float64 `json:"salience_weights,omitempty"`
	DigestChannel     string             `json:"digest_channel,omitempty"`
}

// InboxSourceConfig configures one push webhook source received via AWS HTTP API v2 -> SQS.
type InboxSourceConfig struct {
	Kind               string `json:"kind,omitempty"` // "" (built-in github/slack/generic) | plugin_webhook
	PluginName         string `json:"plugin_name,omitempty"`
	Enabled            *bool  `json:"enabled,omitempty"`
	WebhookSecretOPRef string `json:"webhook_secret_op_ref,omitempty"`
	AllowUnsigned      bool   `json:"allow_unsigned,omitempty"`
	ForwardURL         string `json:"forward_url,omitempty"`
	DefaultChannel     string `json:"default_channel,omitempty"`
}

// PullSourceConfig configures one scheduled outbound pull event adapter.
type PullSourceConfig struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"` // github_notifications | http_json | plugin_pull | rss | assistant
	PluginName      string `json:"plugin_name,omitempty"`
	Enabled         *bool  `json:"enabled,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	TokenOPRef      string `json:"token_op_ref,omitempty"`
	URL             string `json:"url,omitempty"`
	DefaultChannel  string `json:"default_channel,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
}

// EventInboxConfig configures the AWS SQS webhook consumer and scheduled pull adapters.
type EventInboxConfig struct {
	Enabled           bool                         `json:"enabled"`
	SQSQueueURL       string                       `json:"sqs_queue_url,omitempty"`
	AWSRegion         string                       `json:"aws_region,omitempty"`
	AWSAccessKeyOPRef string                       `json:"aws_access_key_op_ref,omitempty"`
	AWSSecretKeyOPRef string                       `json:"aws_secret_key_op_ref,omitempty"`
	PollWaitSeconds   int                          `json:"poll_wait_seconds,omitempty"`
	Sources           map[string]InboxSourceConfig `json:"sources,omitempty"`
	PullSources       []PullSourceConfig           `json:"pull_sources,omitempty"`
}

// ChannelAlertPolicy controls Discord #pings, per-channel notification loudness, and System-1 hints.
type ChannelAlertPolicy struct {
	DiscordPing           string `json:"discord_ping,omitempty"`   // opt_in | smart | always | action_only | urgent_only | never
	ChannelNotify         string `json:"channel_notify,omitempty"` // smart | silent | loud | off
	AllowQuietHoursBypass *bool  `json:"allow_quiet_hours_bypass,omitempty"`
	MentionOnUrgent       *bool  `json:"mention_on_urgent,omitempty"`
	Notes                 string `json:"notes,omitempty"`
}

const (
	// DefaultReadReceiptGraceSeconds is how long outbound notifications wait for a Web Console read receipt when a viewer is active.
	DefaultReadReceiptGraceSeconds = 3
	// MaxReadReceiptGraceSeconds caps the read receipt grace window.
	MaxReadReceiptGraceSeconds = 30
)

// AlertingConfig configures adaptive per-channel Discord ping and notification gating.
type AlertingConfig struct {
	SmartPingGate           *bool                         `json:"smart_ping_gate,omitempty"`
	ReadReceiptGraceSeconds *int                          `json:"read_receipt_grace_seconds,omitempty"`
	DefaultPolicy           ChannelAlertPolicy            `json:"default_policy,omitzero"`
	ChannelPolicies         map[string]ChannelAlertPolicy `json:"channel_policies,omitempty"`
}

// EventChannelRoute maps matching inbound events to a target Fleet assistant channel.
type EventChannelRoute struct {
	EventPrefix string `json:"event_prefix,omitempty"`
	Source      string `json:"source,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Repo        string `json:"repo,omitempty"`
	ChannelID   string `json:"channel_id"`
}

// EventsConfig controls the unified assistant event router, smart System-1 triage, quiet hours, proactive batching, and SQS inbox.
type EventsConfig struct {
	Enabled                   *bool                `json:"enabled,omitempty"`
	QuietHoursStart           string               `json:"quiet_hours_start,omitempty"`
	QuietHoursEnd             string               `json:"quiet_hours_end,omitempty"`
	Timezone                  string               `json:"timezone,omitempty"`
	WaitingDwellMinutes       int                  `json:"waiting_dwell_minutes,omitempty"`
	EscalationCooldownMinutes int                  `json:"escalation_cooldown_minutes,omitempty"`
	Routes                    map[string]string    `json:"routes,omitempty"`
	TrustRules                []EventTrustRule     `json:"trust_rules,omitempty"`
	Proactive                 EventProactiveConfig `json:"proactive,omitzero"`
	Alerting                  AlertingConfig       `json:"alerting,omitzero"`
	Inbox                     EventInboxConfig     `json:"inbox,omitzero"`
	ChannelRoutes             []EventChannelRoute  `json:"channel_routes,omitempty"`
}

// NotificationsConfig configures outbound-only notifications (e.g. Discord Webhook into read-only alert channels).
type NotificationsConfig struct {
	Enabled              bool              `json:"enabled"`
	FleetBaseURL         string            `json:"fleet_base_url,omitempty"`
	DiscordWebhookOPRef  string            `json:"discord_webhook_op_ref,omitempty"`
	DiscordChannelOPRefs map[string]string `json:"discord_channel_op_refs,omitempty"`
	NotifyApprovals      *bool             `json:"notify_approvals,omitempty"`
	MinPriority          string            `json:"min_priority,omitempty"`
}

const (
	// DefaultDiscordCategoryName is the Discord server category used to group auto-synced Fleet channels.
	DefaultDiscordCategoryName = "Fleet Assistant"
	// DefaultDiscordPingChannelName is the unmuted Discord alert channel for approvals, errors, and done pings.
	DefaultDiscordPingChannelName = "pings"
	// DefaultDiscordAsyncPingMinSec is the elapsed turn duration threshold for Web-to-Discord done pings.
	DefaultDiscordAsyncPingMinSec = 30
)

// DiscordConfig configures the outbound Discord Gateway bot for two-way 1-to-1 channel sync & approvals.
type DiscordConfig struct {
	Enabled             bool              `json:"enabled"`
	BotTokenOPRef       string            `json:"bot_token_op_ref,omitempty"`
	AuthorizedUserID    string            `json:"authorized_user_id,omitempty"`
	GuildID             string            `json:"guild_id,omitempty"`
	CategoryName        string            `json:"category_name,omitempty"`
	PingChannelID       string            `json:"ping_channel_id,omitempty"`
	PingChannelName     string            `json:"ping_channel_name,omitempty"`
	AutoSyncChannels    *bool             `json:"auto_sync_channels,omitempty"`
	Channels            map[string]string `json:"channels,omitempty"`
	AllowApprovals      *bool             `json:"allow_approvals,omitempty"`
	AutoApprove         bool              `json:"auto_approve,omitempty"`
	MirrorWebTurns      *bool             `json:"mirror_web_turns,omitempty"`
	SilentWebMirrors    *bool             `json:"silent_web_mirrors,omitempty"`
	AsyncPingMinSeconds int               `json:"async_ping_min_seconds,omitempty"`
	FleetBaseURL        string            `json:"fleet_base_url,omitempty"`
}

// CredentialPolicy defines a zero-exposure 1Password HTTP credential alias.
type CredentialPolicy struct {
	Alias           string   `json:"alias"`
	OPRef           string   `json:"op_ref"`
	AllowedHosts    []string `json:"allowed_hosts"`
	HeaderName      string   `json:"header_name,omitempty"`
	HeaderPrefix    string   `json:"header_prefix,omitempty"`
	RequireApproval bool     `json:"require_approval"`
}

// VaultMount configures an additional named Obsidian vault mounted alongside the primary agent vault.
type VaultMount struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	Exposure      string   `json:"exposure,omitempty"`
	ReadOnly      bool     `json:"read_only,omitempty"`
	AutoWriteDirs []string `json:"auto_write_dirs,omitempty"`
}

// LocalLLMConfig configures an optional local OpenAI-compatible/Ollama LLM endpoint for local/<model> routing.
type LocalLLMConfig struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url,omitempty"`
	Model     string `json:"model,omitempty"`
	KeepAlive string `json:"keep_alive,omitempty"`
	NumCtx    int    `json:"num_ctx,omitempty"`
}

// TranscribeConfig configures local audio/voice-note transcription via whisper-cli and ffmpeg.
type TranscribeConfig struct {
	Enabled        bool     `json:"enabled"`
	Command        string   `json:"command,omitempty"`
	ModelPath      string   `json:"model_path,omitempty"`
	Language       string   `json:"language,omitempty"`
	AutoTranscribe *bool    `json:"auto_transcribe,omitempty"`
	Vocabulary     []string `json:"vocabulary,omitempty"`
}

// TTSConfig configures server-side text-to-speech synthesis for voice clients.
type TTSConfig struct {
	Enabled  *bool   `json:"enabled,omitempty"`
	Provider string  `json:"provider,omitempty"` // "auto" (default), "openai", "say", "disabled"
	BaseURL  string  `json:"base_url,omitempty"`
	APIKey   string  `json:"api_key,omitempty"`
	Model    string  `json:"model,omitempty"`
	Voice    string  `json:"voice,omitempty"`
	Speed    float64 `json:"speed,omitempty"`
	SayVoice string  `json:"say_voice,omitempty"`
	MaxChars int     `json:"max_chars,omitempty"`
}

// TTSConfigView exposes non-secret TTS configuration to API clients.
type TTSConfigView struct {
	Enabled    bool    `json:"enabled"`
	Provider   string  `json:"provider"`
	BaseURL    string  `json:"base_url,omitempty"`
	APIKeyHint string  `json:"api_key_hint,omitempty"`
	Model      string  `json:"model"`
	Voice      string  `json:"voice"`
	Speed      float64 `json:"speed,omitempty"`
	SayVoice   string  `json:"say_voice,omitempty"`
	MaxChars   int     `json:"max_chars"`
}

// SandboxConfig configures native Seatbelt Code Mode execution inside the assistant user space.
type SandboxConfig struct {
	Enabled                bool   `json:"enabled"`
	UntrustedAllowNetwork  bool   `json:"untrusted_allow_network,omitempty"`
	CodeMode               string `json:"code_mode,omitempty"`
	CodeApprovalTimeoutSec int    `json:"code_approval_timeout_sec,omitempty"`
	RetentionDays          *int   `json:"retention_days,omitempty"`
	MaxTimeoutSec          int    `json:"max_timeout_sec,omitempty"`
	MaxFileMB              int    `json:"max_file_mb,omitempty"`
	PythonBin              string `json:"python_bin,omitempty"`
	BunBin                 string `json:"bun_bin,omitempty"`
}

// HostPathMount configures one explicitly allowlisted host directory for scoped file/exec tools.
type HostPathMount struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Mode    string   `json:"mode,omitempty"`
	Include []string `json:"include,omitempty"`
}

// HostAccessConfig configures scoped host file tools (Layer A) and Seatbelt-sandboxed host_exec (Layer B).
type HostAccessConfig struct {
	Enabled             bool            `json:"enabled"`
	AllowExec           bool            `json:"allow_exec"`
	AutoAllowReadExec   bool            `json:"auto_allow_read_exec"`
	ExecTimeoutSec      int             `json:"exec_timeout_sec,omitempty"`
	AllowedReadCommands []string        `json:"allowed_read_commands,omitempty"`
	Paths               []HostPathMount `json:"paths,omitempty"`
}

// LocationConfig configures opt-in user location sharing, precision, reverse geocoding, and travel defaults.
type LocationConfig struct {
	Precision       string   `json:"precision,omitempty"`
	ReverseGeocode  *bool    `json:"reverse_geocode,omitempty"`
	TTLMinutes      int      `json:"ttl_minutes,omitempty"`
	HomeLabel       string   `json:"home_label,omitempty"`
	HomeLat         *float64 `json:"home_lat,omitempty"`
	HomeLng         *float64 `json:"home_lng,omitempty"`
	HomeAirports    []string `json:"home_airports,omitempty"`
	DefaultTimezone string   `json:"default_timezone,omitempty"`
}

var (
	vaultNameRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	discordSnowflakeRE = regexp.MustCompile(`^[0-9]{15,22}$`)
	airportCodeRE      = regexp.MustCompile(`^[A-Z0-9]{3,4}$`)
)

// IsValidVaultName reports whether name is a valid mounted extra vault identifier.
func IsValidVaultName(name string) bool {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" || clean == PrimaryVaultName || clean == "all" {
		return false
	}
	return vaultNameRE.MatchString(clean)
}

// Config holds persistent configuration for the lighthouse assistant.
type Config struct {
	Enabled                  bool                `json:"enabled"`
	BaseURL                  string              `json:"base_url"`
	APIKey                   string              `json:"api_key,omitempty"`
	APIKeyOPRef              string              `json:"api_key_op_ref,omitempty"`
	ZDR                      bool                `json:"zdr"`
	AutoApprove              bool                `json:"auto_approve"`
	DataCollection           string              `json:"data_collection,omitempty"`
	VaultPath                string              `json:"vault_path,omitempty"`
	VaultExposure            string              `json:"vault_exposure,omitempty"`
	AutoWriteDirs            []string            `json:"auto_write_dirs,omitempty"`
	ExtraVaults              []VaultMount        `json:"extra_vaults,omitempty"`
	GitAutoCommit            bool                `json:"git_auto_commit"`
	HeartbeatIntervalMinutes int                 `json:"heartbeat_interval_minutes"`
	ObserverThresholdTokens  int                 `json:"observer_threshold_tokens"`
	ObserverIdleMinutes      int                 `json:"observer_idle_minutes"`
	ReflectorThresholdBytes  int                 `json:"reflector_threshold_bytes"`
	WidgetActionTTLMinutes   *int                `json:"widget_action_ttl_minutes,omitempty"`
	Models                   ModelConfig         `json:"models"`
	LocalLLM                 LocalLLMConfig      `json:"local_llm"`
	Embeddings               memory.EmbedConfig  `json:"embeddings"`
	Transcribe               TranscribeConfig    `json:"transcribe"`
	TTS                      TTSConfig           `json:"tts,omitzero"`
	Routing                  RoutingConfig       `json:"routing"`
	Topics                   TopicsConfig        `json:"topics"`
	Events                   EventsConfig        `json:"events"`
	MCPServers               []MCPServerConfig   `json:"mcp_servers,omitempty"`
	Credentials              []CredentialPolicy  `json:"credentials,omitempty"`
	Notifications            NotificationsConfig `json:"notifications"`
	Discord                  DiscordConfig       `json:"discord"`
	Sandbox                  SandboxConfig       `json:"sandbox"`
	HostAccess               HostAccessConfig    `json:"host_access"`
	Location                 LocationConfig      `json:"location"`
	HITL                     HITLPolicyConfig    `json:"hitl,omitzero"`
	UpdatedAt                string              `json:"updated_at,omitempty"`
}

// HITLDomainPolicy configures per-domain and per-risk HITL rules.
type HITLDomainPolicy struct {
	Domains map[string]string `json:"domains,omitempty"`
	Risks   map[string]string `json:"risks,omitempty"`
	Notes   string            `json:"notes,omitempty"`
}

// HITLPolicyConfig configures unified per-domain and per-channel HITL authorization policy.
type HITLPolicyConfig struct {
	DefaultGrantDuration string                      `json:"default_grant_duration,omitempty"`
	DefaultPolicy        HITLDomainPolicy            `json:"default_policy,omitzero"`
	ChannelPolicies      map[string]HITLDomainPolicy `json:"channel_policies,omitempty"`
}

// CredentialView is the secret-free view of a CredentialPolicy returned to API callers.
type CredentialView struct {
	Alias           string   `json:"alias"`
	OPRefHint       string   `json:"op_ref_hint"`
	AllowedHosts    []string `json:"allowed_hosts"`
	HeaderName      string   `json:"header_name"`
	HeaderPrefix    string   `json:"header_prefix"`
	RequireApproval bool     `json:"require_approval"`
}

// ConfigView exposes non-secret assistant configuration to CLI and web clients.
type ConfigView struct {
	Enabled                  bool                `json:"enabled"`
	Configured               bool                `json:"configured"`
	BaseURL                  string              `json:"base_url"`
	APIKeyHint               string              `json:"api_key_hint"`
	APIKeyOPRef              string              `json:"api_key_op_ref,omitempty"`
	ZDR                      bool                `json:"zdr"`
	AutoApprove              bool                `json:"auto_approve"`
	DataCollection           string              `json:"data_collection"`
	VaultPath                string              `json:"vault_path"`
	VaultExposure            string              `json:"vault_exposure"`
	EffectiveVaultPath       string              `json:"effective_vault_path"`
	AutoWriteDirs            []string            `json:"auto_write_dirs"`
	ExtraVaults              []VaultMount        `json:"extra_vaults"`
	GitAutoCommit            bool                `json:"git_auto_commit"`
	HeartbeatIntervalMinutes int                 `json:"heartbeat_interval_minutes"`
	ObserverThresholdTokens  int                 `json:"observer_threshold_tokens"`
	ObserverIdleMinutes      int                 `json:"observer_idle_minutes"`
	ReflectorThresholdBytes  int                 `json:"reflector_threshold_bytes"`
	WidgetActionTTLMinutes   int                 `json:"widget_action_ttl_minutes"`
	Models                   ModelConfig         `json:"models"`
	LocalLLM                 LocalLLMConfig      `json:"local_llm"`
	Embeddings               memory.EmbedConfig  `json:"embeddings"`
	Transcribe               TranscribeConfig    `json:"transcribe"`
	TTS                      TTSConfigView       `json:"tts"`
	Routing                  RoutingConfig       `json:"routing"`
	Topics                   TopicsConfig        `json:"topics"`
	Events                   EventsConfig        `json:"events"`
	MCPServers               []MCPServerConfig   `json:"mcp_servers"`
	Credentials              []CredentialView    `json:"credentials"`
	Notifications            NotificationsConfig `json:"notifications"`
	Discord                  DiscordConfig       `json:"discord"`
	Sandbox                  SandboxConfig       `json:"sandbox"`
	HostAccess               HostAccessConfig    `json:"host_access"`
	Location                 LocationConfig      `json:"location"`
	HITL                     HITLPolicyConfig    `json:"hitl"`
	UpdatedAt                string              `json:"updated_at,omitempty"`
}

// DefaultAliases returns built-in model shortcuts selectable in chat or via /alias.
func DefaultAliases() map[string]string {
	return map[string]string{
		"auto":         "auto",
		"local":        "local/default",
		"mini":         "thinkingmachines/inkling-2-mini",
		"inkling-mini": "thinkingmachines/inkling-2-mini",
		"nano":         DefaultFastModel,
		"inkling":      "thinkingmachines/inkling-2-small",
		"ember":        DefaultObserverModel,
		"muse":         "meta/muse-spark-open",
		"luna":         "openai/gpt-6-luna",
		"deepseek":     "deepseek/deepseek-v4.1-flash-1017",
		"terra":        "openai/gpt-6.1-terra",
		"haiku":        DefaultChatModel,
		"sonnet":       "anthropic/claude-sonnet-5.5",
		"sol":          DefaultFrontierModel,
		"opus":         "anthropic/claude-opus-5.5",
		"astra":        "openai/gpt-6.2-astra",
		"gemini":       "google/gemini-4-hydrogen",
		"neon":         "google/gemini-4-neon",
	}
}

var legacyAliasUpgrades = map[string]string{
	"openai/gpt-6-astra":          "openai/gpt-6.2-astra",
	"anthropic/claude-sonnet-4.6": "anthropic/claude-sonnet-5.5",
	"anthropic/claude-opus-4.5":   "anthropic/claude-opus-5.5",
	"anthropic/claude-haiku-4.5":  "anthropic/claude-haiku-5.5",
	"deepseek/deepseek-chat":      "deepseek/deepseek-v4.1-flash-1017",
	"openai/gpt-5-nano":           DefaultFastModel,
}

// NormalizeExposure normalizes an assistant capability exposure scope ("assistant_only", "personal_devices", or "tagged").
func NormalizeExposure(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ExposurePersonalDevices:
		return ExposurePersonalDevices
	case ExposureTagged:
		return ExposureTagged
	default:
		return ExposureAssistantOnly
	}
}

// ValidateExposure validates an optional exposure setting.
func ValidateExposure(raw, label string) error {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" || clean == ExposureAssistantOnly || clean == ExposurePersonalDevices || clean == ExposureTagged {
		return nil
	}
	return newErr(fmt.Sprintf("%s invalid exposure %q (expected %s, %s, or %s)", label, raw, ExposureAssistantOnly, ExposurePersonalDevices, ExposureTagged), http.StatusBadRequest)
}

var validAgentNotifyStates = []string{
	"working",
	"idle",
	"waiting_permission",
	"waiting_question",
	"waiting_process",
	"closed",
}

func defaultAgentNotifyStates() []string {
	return []string{"idle", "waiting_permission", "waiting_question"}
}

func normalizeAgentNotifyStates(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		clean := strings.ToLower(strings.TrimSpace(s))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func agentNotifyStateEnabled(p EventProactiveConfig, state string) bool {
	clean := strings.ToLower(strings.TrimSpace(state))
	if clean == "" {
		return false
	}
	states := p.AgentNotifyStates
	if states == nil {
		states = defaultAgentNotifyStates()
	}
	for _, st := range states {
		if strings.EqualFold(strings.TrimSpace(st), clean) {
			return true
		}
	}
	return false
}

func defaultProactiveDigestTimes() []string {
	return []string{"08:30", "17:30"}
}

// DefaultEventProactiveConfig returns default settings for the 3-lane proactive event batch router.
func DefaultEventProactiveConfig() EventProactiveConfig {
	on := true
	digest := true
	digestPing := false
	return EventProactiveConfig{
		Enabled:              &on,
		BatchDebounceSeconds: DefaultProactiveBatchDebounceSec,
		AgentDebounceSeconds: DefaultProactiveAgentDebounceSec,
		BatchMaxWaitMinutes:  DefaultProactiveBatchMaxWaitMins,
		SalienceThreshold:    DefaultProactiveSalienceThreshold,
		ImmediateDebounceSec: DefaultProactiveImmediateDebounce,
		MaxWakesPerHour:      DefaultProactiveMaxWakesPerHour,
		MaxGeneralPingsHour:  DefaultProactiveMaxGeneralPingsHr,
		DigestEnabled:        &digest,
		DigestTimes:          defaultProactiveDigestTimes(),
		DigestPing:           &digestPing,
		AgentNotifyStates:    defaultAgentNotifyStates(),
	}
}

// ParseSQSRegion extracts the AWS region from an SQS queue URL host (e.g. sqs.us-east-2.amazonaws.com).
func ParseSQSRegion(queueURL string) string {
	u, err := url.Parse(strings.TrimSpace(queueURL))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasPrefix(host, "sqs.") {
		return ""
	}
	if strings.HasSuffix(host, ".amazonaws.com") {
		reg := strings.TrimSuffix(strings.TrimPrefix(host, "sqs."), ".amazonaws.com")
		if reg != "" && !strings.Contains(reg, ".") {
			return reg
		}
	}
	if strings.HasSuffix(host, ".amazonaws.com.cn") {
		reg := strings.TrimSuffix(strings.TrimPrefix(host, "sqs."), ".amazonaws.com.cn")
		if reg != "" && !strings.Contains(reg, ".") {
			return reg
		}
	}
	return ""
}

// DefaultEventInboxConfig returns default settings for the SQS webhook inbox and scheduled pullers.
func DefaultEventInboxConfig() EventInboxConfig {
	return EventInboxConfig{
		PollWaitSeconds: DefaultInboxPollWaitSeconds,
	}
}

// DefaultAlertingConfig returns default smart alerting and per-channel notification settings.
func DefaultAlertingConfig() AlertingConfig {
	on := true
	off := false
	grace := DefaultReadReceiptGraceSeconds
	return AlertingConfig{
		SmartPingGate:           &on,
		ReadReceiptGraceSeconds: &grace,
		DefaultPolicy: ChannelAlertPolicy{
			DiscordPing:           "opt_in",
			ChannelNotify:         "smart",
			AllowQuietHoursBypass: &off,
			MentionOnUrgent:       &on,
		},
	}
}

func cloneIntPtr(src, fallback *int) *int {
	if src == nil {
		if fallback == nil {
			return nil
		}
		v := *fallback
		return &v
	}
	v := *src
	return &v
}

// DefaultEventsConfig returns default settings for the unified assistant event router.
func DefaultEventsConfig() EventsConfig {
	on := true
	return EventsConfig{
		Enabled:                   &on,
		QuietHoursStart:           "23:00",
		QuietHoursEnd:             "07:00",
		Timezone:                  "Local",
		WaitingDwellMinutes:       DefaultEventsWaitingDwellMins,
		EscalationCooldownMinutes: DefaultEventsCooldownMins,
		Proactive:                 DefaultEventProactiveConfig(),
		Alerting:                  DefaultAlertingConfig(),
		Inbox:                     DefaultEventInboxConfig(),
	}
}

func cloneBoolPtr(src, fallback *bool) *bool {
	if src == nil {
		if fallback == nil {
			return nil
		}
		v := *fallback
		return &v
	}
	v := *src
	return &v
}

func normalizeEventProactiveConfig(p EventProactiveConfig) EventProactiveConfig {
	def := DefaultEventProactiveConfig()
	p.Enabled = cloneBoolPtr(p.Enabled, def.Enabled)
	p.DigestEnabled = cloneBoolPtr(p.DigestEnabled, def.DigestEnabled)
	p.DigestPing = cloneBoolPtr(p.DigestPing, def.DigestPing)
	if p.DigestTimes == nil {
		p.DigestTimes = defaultProactiveDigestTimes()
	} else if len(p.DigestTimes) > 0 {
		p.DigestTimes = normalizeStringList(p.DigestTimes)
	}
	if p.AgentNotifyStates == nil {
		p.AgentNotifyStates = defaultAgentNotifyStates()
	} else {
		p.AgentNotifyStates = normalizeAgentNotifyStates(p.AgentNotifyStates)
	}
	if p.BatchDebounceSeconds <= 0 {
		p.BatchDebounceSeconds = def.BatchDebounceSeconds
	}
	if p.AgentDebounceSeconds <= 0 {
		p.AgentDebounceSeconds = def.AgentDebounceSeconds
	}
	if p.BatchMaxWaitMinutes <= 0 {
		p.BatchMaxWaitMinutes = def.BatchMaxWaitMinutes
	}
	if p.SalienceThreshold <= 0 {
		p.SalienceThreshold = def.SalienceThreshold
	}
	if p.ImmediateDebounceSec <= 0 {
		p.ImmediateDebounceSec = def.ImmediateDebounceSec
	}
	if p.MaxWakesPerHour <= 0 {
		p.MaxWakesPerHour = def.MaxWakesPerHour
	}
	if p.MaxGeneralPingsHour <= 0 {
		p.MaxGeneralPingsHour = def.MaxGeneralPingsHour
	}
	if len(p.SalienceWeights) > 0 {
		clean := make(map[string]float64, len(p.SalienceWeights))
		for k, v := range p.SalienceWeights {
			if ck := strings.ToLower(strings.TrimSpace(k)); ck != "" {
				clean[ck] = v
			}
		}
		p.SalienceWeights = clean
	}
	p.TriageNotes = truncateText(strings.TrimSpace(p.TriageNotes), 1000)
	p.DigestChannel = normalizeChannelIDValue(p.DigestChannel)
	return p
}

func normalizeChannelIDValue(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#")))
}

func isValidAssistantChannelID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func normalizeEventInboxConfig(in EventInboxConfig) EventInboxConfig {
	in.SQSQueueURL = strings.TrimSpace(in.SQSQueueURL)
	in.AWSRegion = cmp.Or(strings.TrimSpace(in.AWSRegion), ParseSQSRegion(in.SQSQueueURL))
	in.AWSAccessKeyOPRef = strings.TrimSpace(in.AWSAccessKeyOPRef)
	in.AWSSecretKeyOPRef = strings.TrimSpace(in.AWSSecretKeyOPRef)
	if in.PollWaitSeconds <= 0 {
		in.PollWaitSeconds = DefaultInboxPollWaitSeconds
	}
	in.PollWaitSeconds = min(max(in.PollWaitSeconds, 1), 20)
	if len(in.Sources) > 0 {
		clean := make(map[string]InboxSourceConfig, len(in.Sources))
		for k, src := range in.Sources {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			src.Kind = strings.ToLower(strings.TrimSpace(src.Kind))
			src.PluginName = strings.ToLower(strings.TrimSpace(src.PluginName))
			src.Enabled = cloneBoolPtr(src.Enabled, nil)
			src.WebhookSecretOPRef = strings.TrimSpace(src.WebhookSecretOPRef)
			src.ForwardURL = strings.TrimSpace(src.ForwardURL)
			src.DefaultChannel = strings.TrimSpace(src.DefaultChannel)
			clean[ck] = src
		}
		in.Sources = clean
	}
	if len(in.PullSources) > 0 {
		cleanPull := make([]PullSourceConfig, 0, len(in.PullSources))
		for _, ps := range in.PullSources {
			ps.Name = strings.TrimSpace(ps.Name)
			ps.Kind = strings.ToLower(strings.TrimSpace(ps.Kind))
			ps.PluginName = strings.ToLower(strings.TrimSpace(ps.PluginName))
			ps.Enabled = cloneBoolPtr(ps.Enabled, nil)
			if ps.IntervalMinutes <= 0 {
				ps.IntervalMinutes = DefaultPullSourceIntervalMinutes
			}
			ps.TokenOPRef = strings.TrimSpace(ps.TokenOPRef)
			ps.URL = strings.TrimSpace(ps.URL)
			ps.DefaultChannel = strings.TrimSpace(ps.DefaultChannel)
			ps.Prompt = strings.TrimSpace(ps.Prompt)
			cleanPull = append(cleanPull, ps)
		}
		in.PullSources = cleanPull
	}
	return in
}

func normalizeChannelAlertPolicy(p ChannelAlertPolicy, isDefault bool, def ChannelAlertPolicy) ChannelAlertPolicy {
	p.DiscordPing = strings.ToLower(strings.TrimSpace(p.DiscordPing))
	p.ChannelNotify = strings.ToLower(strings.TrimSpace(p.ChannelNotify))
	p.Notes = truncateText(strings.TrimSpace(p.Notes), 400)
	if isDefault {
		p.DiscordPing = cmp.Or(p.DiscordPing, def.DiscordPing)
		p.ChannelNotify = cmp.Or(p.ChannelNotify, def.ChannelNotify)
		p.AllowQuietHoursBypass = cloneBoolPtr(p.AllowQuietHoursBypass, def.AllowQuietHoursBypass)
		p.MentionOnUrgent = cloneBoolPtr(p.MentionOnUrgent, def.MentionOnUrgent)
	} else {
		p.AllowQuietHoursBypass = cloneBoolPtr(p.AllowQuietHoursBypass, nil)
		p.MentionOnUrgent = cloneBoolPtr(p.MentionOnUrgent, nil)
	}
	return p
}

func normalizeAlertingConfig(a AlertingConfig) AlertingConfig {
	def := DefaultAlertingConfig()
	a.SmartPingGate = cloneBoolPtr(a.SmartPingGate, def.SmartPingGate)
	a.ReadReceiptGraceSeconds = cloneIntPtr(a.ReadReceiptGraceSeconds, def.ReadReceiptGraceSeconds)
	a.DefaultPolicy = normalizeChannelAlertPolicy(a.DefaultPolicy, true, def.DefaultPolicy)
	if len(a.ChannelPolicies) > 0 {
		clean := make(map[string]ChannelAlertPolicy, len(a.ChannelPolicies))
		for k, pol := range a.ChannelPolicies {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			clean[ck] = normalizeChannelAlertPolicy(pol, false, def.DefaultPolicy)
		}
		a.ChannelPolicies = clean
	}
	return a
}

func normalizeEventsConfig(e EventsConfig) EventsConfig {
	def := DefaultEventsConfig()
	e.Enabled = cloneBoolPtr(e.Enabled, def.Enabled)
	e.QuietHoursStart = cmp.Or(strings.TrimSpace(e.QuietHoursStart), def.QuietHoursStart)
	e.QuietHoursEnd = cmp.Or(strings.TrimSpace(e.QuietHoursEnd), def.QuietHoursEnd)
	e.Timezone = cmp.Or(strings.TrimSpace(e.Timezone), def.Timezone)
	if e.WaitingDwellMinutes <= 0 {
		e.WaitingDwellMinutes = def.WaitingDwellMinutes
	}
	if e.EscalationCooldownMinutes <= 0 {
		e.EscalationCooldownMinutes = def.EscalationCooldownMinutes
	}
	if len(e.Routes) > 0 {
		clean := make(map[string]string, len(e.Routes))
		for k, v := range e.Routes {
			ck := strings.ToLower(strings.TrimSpace(k))
			cv := strings.ToLower(strings.TrimSpace(v))
			if ck != "" && cv != "" {
				clean[ck] = cv
			}
		}
		e.Routes = clean
	}
	e.Proactive = normalizeEventProactiveConfig(e.Proactive)
	e.Alerting = normalizeAlertingConfig(e.Alerting)
	e.Inbox = normalizeEventInboxConfig(e.Inbox)
	if len(e.ChannelRoutes) > 0 {
		cleanRoutes := make([]EventChannelRoute, 0, len(e.ChannelRoutes))
		for _, r := range e.ChannelRoutes {
			r.EventPrefix = strings.ToLower(strings.TrimSpace(r.EventPrefix))
			r.Source = strings.ToLower(strings.TrimSpace(r.Source))
			r.Subject = strings.ToLower(strings.TrimSpace(r.Subject))
			r.Repo = strings.ToLower(strings.TrimSpace(r.Repo))
			r.ChannelID = normalizeChannelIDValue(r.ChannelID)
			cleanRoutes = append(cleanRoutes, r)
		}
		e.ChannelRoutes = cleanRoutes
	}
	return e
}

func copyEventsConfig(e EventsConfig) EventsConfig {
	cp := normalizeEventsConfig(e)
	if len(cp.Routes) > 0 {
		cp.Routes = maps.Clone(cp.Routes)
	}
	if cp.Proactive.DigestTimes != nil {
		cp.Proactive.DigestTimes = slices.Clone(cp.Proactive.DigestTimes)
	}
	if cp.Proactive.AgentNotifyStates != nil {
		cp.Proactive.AgentNotifyStates = slices.Clone(cp.Proactive.AgentNotifyStates)
	}
	if len(cp.Proactive.SalienceWeights) > 0 {
		cp.Proactive.SalienceWeights = maps.Clone(cp.Proactive.SalienceWeights)
	}
	if len(cp.Alerting.ChannelPolicies) > 0 {
		cp.Alerting.ChannelPolicies = maps.Clone(cp.Alerting.ChannelPolicies)
	}
	if len(cp.Inbox.Sources) > 0 {
		cp.Inbox.Sources = maps.Clone(cp.Inbox.Sources)
	}
	if len(cp.Inbox.PullSources) > 0 {
		cp.Inbox.PullSources = slices.Clone(cp.Inbox.PullSources)
	}
	if len(cp.ChannelRoutes) > 0 {
		cp.ChannelRoutes = slices.Clone(cp.ChannelRoutes)
	}
	return cp
}

func parseHHMM(raw string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(parts[0])
	mm, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func validateInboxQueueURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return newErr("events.inbox.sqs_queue_url must be a valid URL", http.StatusBadRequest)
	}
	host := strings.ToLower(u.Hostname())
	isLocal := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme == "https" || (u.Scheme == "http" && isLocal) {
		return nil
	}
	return newErr("events.inbox.sqs_queue_url must use https://", http.StatusBadRequest)
}

func validateOPRefOptional(ref, field string) error {
	if strings.TrimSpace(ref) == "" {
		return nil
	}
	if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
		return newErr(fmt.Sprintf("%s must start with op://", field), http.StatusBadRequest)
	}
	return nil
}

func validateEventInboxConfig(in EventInboxConfig) error {
	if in.Enabled {
		if err := validateInboxQueueURL(in.SQSQueueURL); err != nil {
			return err
		}
		if strings.TrimSpace(in.AWSRegion) == "" {
			return newErr("events.inbox.aws_region is required when inbox is enabled", http.StatusBadRequest)
		}
		if !strings.HasPrefix(in.AWSAccessKeyOPRef, "op://") || !strings.HasPrefix(in.AWSSecretKeyOPRef, "op://") {
			return newErr("events.inbox.aws_access_key_op_ref and aws_secret_key_op_ref must start with op:// when inbox is enabled", http.StatusBadRequest)
		}
	} else if in.SQSQueueURL != "" {
		if err := validateInboxQueueURL(in.SQSQueueURL); err != nil {
			return err
		}
	}
	if err := validateOPRefOptional(in.AWSAccessKeyOPRef, "events.inbox.aws_access_key_op_ref"); err != nil {
		return err
	}
	if err := validateOPRefOptional(in.AWSSecretKeyOPRef, "events.inbox.aws_secret_key_op_ref"); err != nil {
		return err
	}
	for name, src := range in.Sources {
		if src.Kind != "" && src.Kind != "plugin_webhook" {
			return newErr(fmt.Sprintf("events.inbox.sources[%q].kind %q must be plugin_webhook or empty", name, src.Kind), http.StatusBadRequest)
		}
		if err := validateOPRefOptional(src.WebhookSecretOPRef, fmt.Sprintf("events.inbox.sources[%q].webhook_secret_op_ref", name)); err != nil {
			return err
		}
		if src.ForwardURL != "" {
			if err := validateHTTPURLField(src.ForwardURL, fmt.Sprintf("events.inbox.sources[%q].forward_url", name)); err != nil {
				return err
			}
			if !isLoopbackURL(src.ForwardURL) {
				return newErr(fmt.Sprintf("events.inbox.sources[%q].forward_url must target loopback", name), http.StatusBadRequest)
			}
		}
	}
	seenPull := make(map[string]struct{}, len(in.PullSources))
	for i, ps := range in.PullSources {
		if err := validateInboxPullSource(i, ps, seenPull); err != nil {
			return err
		}
	}
	return nil
}

func validateInboxPullSource(i int, ps PullSourceConfig, seenPull map[string]struct{}) error {
	if ps.Name == "" {
		return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].name is required", i), http.StatusBadRequest)
	}
	key := strings.ToLower(ps.Name)
	if _, dup := seenPull[key]; dup {
		return newErr(fmt.Sprintf("events.inbox.pull_sources duplicate name %q", ps.Name), http.StatusBadRequest)
	}
	seenPull[key] = struct{}{}
	switch ps.Kind {
	case "github_notifications":
		if ps.URL != "" {
			if err := validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i)); err != nil {
				return err
			}
		}
	case "http_json":
		return validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i))
	case "rss":
		if strings.TrimSpace(ps.URL) == "" {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].url is required for %s", i, ps.Kind), http.StatusBadRequest)
		}
		if err := validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i)); err != nil {
			return err
		}
	case "plugin_pull":
		if err := validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i)); err != nil {
			return err
		}
		if !isLoopbackURL(ps.URL) {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].url must target loopback for plugin_pull", i), http.StatusBadRequest)
		}
	case "assistant":
		if strings.TrimSpace(ps.Prompt) == "" {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].prompt is required for assistant", i), http.StatusBadRequest)
		}
	default:
		return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].kind %q must be github_notifications, http_json, plugin_pull, rss, or assistant", i, ps.Kind), http.StatusBadRequest)
	}
	return validateOPRefOptional(ps.TokenOPRef, fmt.Sprintf("events.inbox.pull_sources[%d].token_op_ref", i))
}

func validateEventProactiveConfig(p EventProactiveConfig) error {
	for k, w := range p.SalienceWeights {
		if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 || w > 100 {
			return newErr(fmt.Sprintf("events.proactive.salience_weights[%q] must be between 0 and 100", k), http.StatusBadRequest)
		}
	}
	if p.SalienceThreshold < 0.1 || p.SalienceThreshold > 100 {
		return newErr("events.proactive.salience_threshold must be between 0.1 and 100", http.StatusBadRequest)
	}
	for _, slot := range p.DigestTimes {
		if _, ok := parseHHMM(slot); !ok {
			return newErr(fmt.Sprintf("events.proactive.digest_times entry %q must be HH:MM (00:00-23:59)", slot), http.StatusBadRequest)
		}
	}
	for _, st := range p.AgentNotifyStates {
		if !slices.Contains(validAgentNotifyStates, st) {
			return newErr(fmt.Sprintf("events.proactive.agent_notify_states invalid state %q (expected %s)", st, strings.Join(validAgentNotifyStates, ", ")), http.StatusBadRequest)
		}
	}
	if p.DigestChannel != "" && (!isValidAssistantChannelID(p.DigestChannel) || p.DigestChannel == "events") {
		return newErr(fmt.Sprintf("events.proactive.digest_channel invalid channel %q", p.DigestChannel), http.StatusBadRequest)
	}
	return nil
}

// ValidateEventsConfig validates EventsConfig fields.
func ValidateEventsConfig(e EventsConfig) error {
	if e.Proactive.AgentDebounceSeconds < 0 || e.Proactive.AgentDebounceSeconds > 600 {
		return newErr("events.proactive.agent_debounce_seconds must be between 0 and 600", http.StatusBadRequest)
	}
	e = normalizeEventsConfig(e)
	if _, ok := parseHHMM(e.QuietHoursStart); !ok {
		return newErr(fmt.Sprintf("events.quiet_hours_start %q must be HH:MM (00:00-23:59)", e.QuietHoursStart), http.StatusBadRequest)
	}
	if _, ok := parseHHMM(e.QuietHoursEnd); !ok {
		return newErr(fmt.Sprintf("events.quiet_hours_end %q must be HH:MM (00:00-23:59)", e.QuietHoursEnd), http.StatusBadRequest)
	}
	if !strings.EqualFold(e.Timezone, "Local") && !strings.EqualFold(e.Timezone, "UTC") {
		if _, err := time.LoadLocation(e.Timezone); err != nil {
			return newErr(fmt.Sprintf("invalid events.timezone %q: %v", e.Timezone, err), http.StatusBadRequest)
		}
	}
	for evType, route := range e.Routes {
		switch route {
		case "events_only", "ops_notify", "batch", "triage", "wake_ops", "escalate_general":
		default:
			return newErr(fmt.Sprintf("events.routes[%q] invalid action %q (expected events_only, ops_notify, batch, triage, wake_ops, or escalate_general)", evType, route), http.StatusBadRequest)
		}
	}
	for i, r := range e.ChannelRoutes {
		if !isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events" {
			return newErr(fmt.Sprintf("events.channel_routes[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
		if r.EventPrefix == "" && r.Source == "" && r.Subject == "" && r.Repo == "" {
			return newErr(fmt.Sprintf("events.channel_routes[%d] must specify at least one matcher (event_prefix, source, subject, or repo)", i), http.StatusBadRequest)
		}
	}
	if err := validateEventProactiveConfig(e.Proactive); err != nil {
		return err
	}
	if err := validateAlertingConfig(e.Alerting); err != nil {
		return err
	}
	return validateEventInboxConfig(e.Inbox)
}

func validateAlertingConfig(a AlertingConfig) error {
	if a.ReadReceiptGraceSeconds != nil && (*a.ReadReceiptGraceSeconds < 0 || *a.ReadReceiptGraceSeconds > MaxReadReceiptGraceSeconds) {
		return newErr(fmt.Sprintf("events.alerting.read_receipt_grace_seconds must be between 0 and %d", MaxReadReceiptGraceSeconds), http.StatusBadRequest)
	}
	if err := validateChannelAlertPolicy("events.alerting.default_policy", a.DefaultPolicy); err != nil {
		return err
	}
	for chID, pol := range a.ChannelPolicies {
		if err := validateChannelAlertPolicy(fmt.Sprintf("events.alerting.channel_policies[%q]", chID), pol); err != nil {
			return err
		}
	}
	return nil
}

func validateChannelAlertPolicy(prefix string, p ChannelAlertPolicy) error {
	switch p.DiscordPing {
	case "", "opt_in", "smart", "always", "action_only", "urgent_only", "never":
	default:
		return newErr(fmt.Sprintf("%s.discord_ping invalid %q (expected opt_in, smart, always, action_only, urgent_only, or never)", prefix, p.DiscordPing), http.StatusBadRequest)
	}
	switch p.ChannelNotify {
	case "", "smart", "silent", "loud", "off":
	default:
		return newErr(fmt.Sprintf("%s.channel_notify invalid %q (expected smart, silent, loud, or off)", prefix, p.ChannelNotify), http.StatusBadRequest)
	}
	return nil
}

// DefaultConfig returns a baseline assistant configuration with safe defaults.
func DefaultConfig() Config {
	return Config{
		BaseURL:                  DefaultOpenRouterURL,
		ZDR:                      true,
		DataCollection:           "deny",
		VaultExposure:            ExposureAssistantOnly,
		AutoWriteDirs:            []string{"_agent", "_skills", "Daily", "Inbox"},
		GitAutoCommit:            true,
		HeartbeatIntervalMinutes: DefaultHeartbeatMins,
		ObserverThresholdTokens:  DefaultObserveTokens,
		ObserverIdleMinutes:      DefaultObserverIdleMins,
		ReflectorThresholdBytes:  DefaultReflectBytes,
		Models: ModelConfig{
			DefaultChat: DefaultChatModel,
			Fast:        DefaultFastModel,
			Frontier:    DefaultFrontierModel,
			Decision:    DefaultDecisionModel,
			Observer:    DefaultObserverModel,
			Reflector:   DefaultObserverModel,
			Heartbeat:   DefaultFastModel,
			Aliases:     DefaultAliases(),
		},
		LocalLLM:   normalizeLocalLLMConfig(LocalLLMConfig{}),
		Embeddings: normalizeAssistantEmbedConfig(memory.EmbedConfig{}),
		Transcribe: normalizeTranscribeConfig(TranscribeConfig{}),
		TTS:        normalizeTTSConfig(TTSConfig{}),
		Routing:    normalizeRoutingConfig(RoutingConfig{Mode: DefaultRoutingMode}),
		Topics:     normalizeTopicsConfig(TopicsConfig{}),
		Events:     DefaultEventsConfig(),
		Sandbox:    normalizeSandboxConfig(SandboxConfig{}),
		HostAccess: normalizeHostAccessConfig(HostAccessConfig{}),
		Location:   DefaultLocationConfig(),
		HITL:       DefaultHITLPolicyConfig(),
	}
}

// DefaultHITLPolicyConfig returns baseline unified HITL settings.
func DefaultHITLPolicyConfig() HITLPolicyConfig {
	return HITLPolicyConfig{
		DefaultGrantDuration: "ttl_30m",
	}
}

func isValidHITLDomain(domain string) bool {
	switch domain {
	case "vault", "sandbox", "agents", "external_mcp", "config_tools", "host":
		return true
	default:
		return false
	}
}

func isValidHITLMode(mode string) bool {
	switch mode {
	case "ask", "auto", "deny":
		return true
	default:
		return false
	}
}

func isValidHITLGrantDuration(mode string) bool {
	switch mode {
	case "ttl_15m", "ttl_30m", "ttl_2h", "topic", "session":
		return true
	default:
		return false
	}
}

func normalizeHITLStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		ck := strings.ToLower(strings.TrimSpace(k))
		cv := strings.ToLower(strings.TrimSpace(v))
		if ck != "" && cv != "" {
			out[ck] = cv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeHITLDomainPolicy(p HITLDomainPolicy) HITLDomainPolicy {
	return HITLDomainPolicy{
		Domains: normalizeHITLStringMap(p.Domains),
		Risks:   normalizeHITLStringMap(p.Risks),
		Notes:   strings.TrimSpace(p.Notes),
	}
}

func normalizeHITLPolicyConfig(h HITLPolicyConfig) HITLPolicyConfig {
	dur := strings.ToLower(strings.TrimSpace(h.DefaultGrantDuration))
	h.DefaultGrantDuration = cmp.Or(dur, "ttl_30m")
	h.DefaultPolicy = normalizeHITLDomainPolicy(h.DefaultPolicy)
	if len(h.ChannelPolicies) > 0 {
		clean := make(map[string]HITLDomainPolicy, len(h.ChannelPolicies))
		for k, pol := range h.ChannelPolicies {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			np := normalizeHITLDomainPolicy(pol)
			if len(np.Domains) == 0 && len(np.Risks) == 0 && np.Notes == "" {
				continue
			}
			clean[ck] = np
		}
		if len(clean) == 0 {
			h.ChannelPolicies = nil
		} else {
			h.ChannelPolicies = clean
		}
	}
	return h
}

func copyHITLDomainPolicy(p HITLDomainPolicy) HITLDomainPolicy {
	out := normalizeHITLDomainPolicy(p)
	if len(out.Domains) > 0 {
		out.Domains = maps.Clone(out.Domains)
	}
	if len(out.Risks) > 0 {
		out.Risks = maps.Clone(out.Risks)
	}
	return out
}

func copyHITLPolicyConfig(h HITLPolicyConfig) HITLPolicyConfig {
	out := normalizeHITLPolicyConfig(h)
	out.DefaultPolicy = copyHITLDomainPolicy(out.DefaultPolicy)
	if len(out.ChannelPolicies) > 0 {
		cp := make(map[string]HITLDomainPolicy, len(out.ChannelPolicies))
		for k, pol := range out.ChannelPolicies {
			cp[k] = copyHITLDomainPolicy(pol)
		}
		out.ChannelPolicies = cp
	}
	return out
}

func validateHITLDomainPolicy(prefix string, p HITLDomainPolicy) error {
	for dom, mode := range p.Domains {
		if !isValidHITLDomain(dom) {
			return newErr(fmt.Sprintf("%s.domains[%q] is not a valid HITL domain (expected vault, sandbox, agents, external_mcp, config_tools, or host)", prefix, dom), http.StatusBadRequest)
		}
		if !isValidHITLMode(mode) {
			return newErr(fmt.Sprintf("%s.domains[%q] invalid mode %q (expected ask, auto, or deny)", prefix, dom, mode), http.StatusBadRequest)
		}
	}
	for risk, mode := range p.Risks {
		if !isValidHITLMode(mode) {
			return newErr(fmt.Sprintf("%s.risks[%q] invalid mode %q (expected ask, auto, or deny)", prefix, risk, mode), http.StatusBadRequest)
		}
	}
	return nil
}

// ValidateHITLPolicyConfig validates unified HITL policy settings.
func ValidateHITLPolicyConfig(h HITLPolicyConfig) error {
	h = normalizeHITLPolicyConfig(h)
	if !isValidHITLGrantDuration(h.DefaultGrantDuration) {
		return newErr(fmt.Sprintf("hitl.default_grant_duration %q must be ttl_15m, ttl_30m, ttl_2h, topic, or session", h.DefaultGrantDuration), http.StatusBadRequest)
	}
	if err := validateHITLDomainPolicy("hitl.default_policy", h.DefaultPolicy); err != nil {
		return err
	}
	for chID, pol := range h.ChannelPolicies {
		if err := validateHITLDomainPolicy(fmt.Sprintf("hitl.channel_policies[%q]", chID), pol); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAssistantEmbedConfig(e memory.EmbedConfig) memory.EmbedConfig {
	norm, err := memory.NormalizeEmbedConfig(e, memory.EmbedConfig{})
	if err == nil {
		return norm
	}
	e.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(e.Provider)), memory.DefaultEmbedProvider)
	e.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(e.BaseURL), memory.DefaultEmbedBaseURL), "/")
	e.Model = cmp.Or(strings.TrimSpace(e.Model), memory.DefaultEmbedModel)
	e.KeepAlive = cmp.Or(strings.TrimSpace(e.KeepAlive), memory.DefaultEmbedKeepAlive)
	return e
}

func normalizeTopicsConfig(t TopicsConfig) TopicsConfig {
	if t.AutoArchiveMinutes == nil {
		mins := DefaultTopicAutoArchiveMinutes
		t.AutoArchiveMinutes = &mins
	} else {
		mins := min(max(*t.AutoArchiveMinutes, 0), 10080)
		t.AutoArchiveMinutes = &mins
	}
	if t.AutoArchiveProb <= 0 || t.AutoArchiveProb >= 1 {
		t.AutoArchiveProb = DefaultTopicAutoArchiveProb
	}
	if t.SmartContinueProb <= 0 || t.SmartContinueProb >= 1 {
		t.SmartContinueProb = DefaultTopicSmartContinueProb
	}
	return t
}

func copyTopicsConfig(t TopicsConfig) TopicsConfig {
	return normalizeTopicsConfig(t)
}

func normalizeRoutingConfig(r RoutingConfig) RoutingConfig {
	switch strings.ToLower(strings.TrimSpace(r.Mode)) {
	case RoutingModeOff, RoutingModeHybrid, RoutingModeGate, RoutingModeAuto:
		r.Mode = strings.ToLower(strings.TrimSpace(r.Mode))
	default:
		r.Mode = DefaultRoutingMode
	}
	if r.BorderlineProb <= 0 || r.BorderlineProb >= 1 {
		r.BorderlineProb = DefaultFrontierBorderlineProb
	}
	if r.GateProb <= 0 || r.GateProb >= 1 {
		r.GateProb = DefaultFrontierGateProb
	}
	if r.BorderlineProb >= r.GateProb {
		r.BorderlineProb = max(0.05, r.GateProb-0.15)
	}
	if r.GrantMaxTurns <= 0 {
		r.GrantMaxTurns = DefaultFrontierGrantMaxTurns
	}
	if r.GrantMaxCostUSD <= 0 {
		r.GrantMaxCostUSD = DefaultFrontierGrantMaxCostUSD
	}
	if r.GrantIdleMinutes <= 0 {
		r.GrantIdleMinutes = DefaultFrontierGrantIdleMinutes
	}
	if r.DailySoftCapUSD < 0 {
		r.DailySoftCapUSD = 0
	}
	if r.DecisionTimeoutMS <= 0 {
		r.DecisionTimeoutMS = DefaultDecisionTimeoutMS
	} else {
		r.DecisionTimeoutMS = min(max(r.DecisionTimeoutMS, 500), 10000)
	}
	return r
}

func concreteDefaultChat(cfg Config) string {
	chat := strings.TrimSpace(cfg.Models.DefaultChat)
	if chat == "" || strings.EqualFold(chat, "auto") {
		return DefaultChatModel
	}
	return chat
}

func upgradeLegacyModel(raw, fallback string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return fallback
	}
	if upgraded, ok := legacyAliasUpgrades[clean]; ok {
		return upgraded
	}
	return clean
}

// NormalizeConfig fills missing defaults and cleans fields.
func NormalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	cfg.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(cfg.BaseURL), def.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.APIKeyOPRef = strings.TrimSpace(cfg.APIKeyOPRef)
	if strings.TrimSpace(cfg.DataCollection) == "" {
		cfg.DataCollection = def.DataCollection
	}
	cfg.VaultPath = strings.TrimSpace(cfg.VaultPath)
	cfg.VaultExposure = NormalizeExposure(cfg.VaultExposure)
	if len(cfg.AutoWriteDirs) == 0 {
		cfg.AutoWriteDirs = append([]string(nil), def.AutoWriteDirs...)
	}
	if cfg.HeartbeatIntervalMinutes < 0 {
		cfg.HeartbeatIntervalMinutes = 0
	}
	if cfg.ObserverThresholdTokens <= 0 {
		cfg.ObserverThresholdTokens = def.ObserverThresholdTokens
	}
	if cfg.ObserverIdleMinutes < 0 {
		cfg.ObserverIdleMinutes = 0
	}
	if cfg.ReflectorThresholdBytes <= 0 {
		cfg.ReflectorThresholdBytes = def.ReflectorThresholdBytes
	}
	if cfg.WidgetActionTTLMinutes != nil {
		clamped := min(max(*cfg.WidgetActionTTLMinutes, 0), MaxWidgetActionTTLMinutes)
		cfg.WidgetActionTTLMinutes = &clamped
	}
	cfg.Models.DefaultChat = upgradeLegacyModel(cfg.Models.DefaultChat, def.Models.DefaultChat)
	cfg.Models.Fast = upgradeLegacyModel(cfg.Models.Fast, def.Models.Fast)
	cfg.Models.Frontier = upgradeLegacyModel(cfg.Models.Frontier, def.Models.Frontier)
	cfg.Models.Decision = cmp.Or(strings.TrimSpace(cfg.Models.Decision), def.Models.Decision)
	if cfg.ZDR && strings.Contains(strings.ToLower(cfg.BaseURL), "openrouter.ai") && cfg.Models.Decision == "google/gemini-decision-1" {
		cfg.Models.Decision = DefaultDecisionModel
	}
	cfg.Models.Observer = upgradeLegacyModel(cfg.Models.Observer, def.Models.Observer)
	cfg.Models.Reflector = upgradeLegacyModel(cfg.Models.Reflector, def.Models.Reflector)
	cfg.Models.Heartbeat = upgradeLegacyModel(cfg.Models.Heartbeat, def.Models.Heartbeat)
	aliases := DefaultAliases()
	for k, v := range cfg.Models.Aliases {
		if upgraded, ok := legacyAliasUpgrades[v]; ok {
			aliases[k] = upgraded
		} else {
			aliases[k] = v
		}
	}
	cfg.Models.Aliases = aliases
	cfg.LocalLLM = normalizeLocalLLMConfig(cfg.LocalLLM)
	cfg.Embeddings = normalizeAssistantEmbedConfig(cfg.Embeddings)
	cfg.Transcribe = normalizeTranscribeConfig(cfg.Transcribe)
	cfg.TTS = normalizeTTSConfig(cfg.TTS)
	cfg.Routing = normalizeRoutingConfig(cfg.Routing)
	cfg.Topics = normalizeTopicsConfig(cfg.Topics)
	cfg.Events = normalizeEventsConfig(cfg.Events)
	cfg.ExtraVaults = normalizeVaultMounts(cfg.ExtraVaults)
	cfg.MCPServers = normalizeMCPServers(cfg.MCPServers)
	cfg.Notifications = normalizeNotificationsConfig(cfg.Notifications)
	cfg.Discord = normalizeDiscordConfig(cfg.Discord)
	cfg.Sandbox = normalizeSandboxConfig(cfg.Sandbox)
	cfg.HostAccess = normalizeHostAccessConfig(cfg.HostAccess)
	cfg.Location = normalizeLocationConfig(cfg.Location)
	cfg.HITL = normalizeHITLPolicyConfig(cfg.HITL)
	return cfg
}

func normalizeTranscribeConfig(t TranscribeConfig) TranscribeConfig {
	t.Command = strings.TrimSpace(t.Command)
	t.ModelPath = strings.TrimSpace(t.ModelPath)
	t.Language = cmp.Or(strings.TrimSpace(t.Language), "auto")
	if t.AutoTranscribe == nil {
		on := true
		t.AutoTranscribe = &on
	}
	t.Vocabulary = normalizeVocabulary(t.Vocabulary, 200)
	return t
}

func normalizeVocabulary(in []string, limit int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const (
	// DefaultTTSModel is the default OpenAI-compatible speech model.
	DefaultTTSModel = "tts-1"
	// DefaultTTSVoice is the default OpenAI-compatible speech voice.
	DefaultTTSVoice = "alloy"
	// DefaultTTSMaxChars caps synthesized speech input length per request.
	DefaultTTSMaxChars = 1200
)

func normalizeTTSConfig(t TTSConfig) TTSConfig {
	if t.Enabled == nil {
		on := true
		t.Enabled = &on
	}
	provider := strings.ToLower(strings.TrimSpace(t.Provider))
	switch provider {
	case "", "auto", "openai", "say", "disabled":
	default:
		provider = "auto"
	}
	t.Provider = cmp.Or(provider, "auto")
	t.BaseURL = strings.TrimRight(strings.TrimSpace(t.BaseURL), "/")
	t.APIKey = strings.TrimSpace(t.APIKey)
	t.Model = cmp.Or(strings.TrimSpace(t.Model), DefaultTTSModel)
	t.Voice = cmp.Or(strings.TrimSpace(t.Voice), DefaultTTSVoice)
	t.SayVoice = strings.TrimSpace(t.SayVoice)
	if t.Speed < 0 {
		t.Speed = 0
	} else if t.Speed > 4.0 {
		t.Speed = 4.0
	}
	if t.MaxChars <= 0 {
		t.MaxChars = DefaultTTSMaxChars
	} else {
		t.MaxChars = min(max(t.MaxChars, 64), 4000)
	}
	return t
}

// ValidateTTSConfig validates normalized TTS settings.
func ValidateTTSConfig(t TTSConfig) error {
	norm := normalizeTTSConfig(t)
	if !*norm.Enabled || norm.Provider == "disabled" {
		return nil
	}
	if norm.BaseURL != "" {
		if err := validateHTTPURLField(norm.BaseURL, "tts.base_url"); err != nil {
			return err
		}
	}
	if norm.Provider == "openai" && norm.BaseURL == "" {
		return newErr("tts.base_url is required when tts.provider is \"openai\"", http.StatusBadRequest)
	}
	return nil
}

func (t TTSConfig) view() TTSConfigView {
	norm := normalizeTTSConfig(t)
	return TTSConfigView{
		Enabled:    *norm.Enabled && norm.Provider != "disabled",
		Provider:   norm.Provider,
		BaseURL:    norm.BaseURL,
		APIKeyHint: maskSecret(norm.APIKey),
		Model:      norm.Model,
		Voice:      norm.Voice,
		Speed:      norm.Speed,
		SayVoice:   norm.SayVoice,
		MaxChars:   norm.MaxChars,
	}
}

func normalizeLocalLLMConfig(l LocalLLMConfig) LocalLLMConfig {
	l.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(l.BaseURL), DefaultLocalLLMURL), "/")
	l.Model = cmp.Or(strings.TrimSpace(l.Model), DefaultLocalLLMModel)
	l.KeepAlive = cmp.Or(strings.TrimSpace(l.KeepAlive), DefaultLocalLLMKeepAlive)
	if l.NumCtx <= 0 {
		l.NumCtx = DefaultLocalLLMNumCtx
	} else {
		l.NumCtx = min(max(l.NumCtx, 2048), 65536)
	}
	return l
}

// ValidateLocalLLMConfig checks LocalLLMConfig when enabled.
func ValidateLocalLLMConfig(l LocalLLMConfig) error {
	l = normalizeLocalLLMConfig(l)
	if !l.Enabled {
		return nil
	}
	if err := validateHTTPURLField(l.BaseURL, "local_llm.base_url"); err != nil {
		return err
	}
	if strings.TrimSpace(l.Model) == "" {
		return newErr("local_llm.model is required when local_llm is enabled", http.StatusBadRequest)
	}
	return nil
}

func normalizeStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	slices.Sort(out)
	return out
}

// NormalizeCodeMode normalizes an assistant tool calling code mode string, defaulting empty or unknown values to code_only.
func NormalizeCodeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case CodeModeOff:
		return CodeModeOff
	case CodeModeHybrid:
		return CodeModeHybrid
	case "", CodeModeOnly:
		return CodeModeOnly
	default:
		return DefaultCodeMode
	}
}

// ValidateCodeMode checks whether mode is an accepted SandboxConfig.CodeMode value.
func ValidateCodeMode(mode string) error {
	clean := strings.ToLower(strings.TrimSpace(mode))
	switch clean {
	case "", CodeModeOff, CodeModeHybrid, CodeModeOnly:
		return nil
	default:
		return newErr(fmt.Sprintf("invalid sandbox.code_mode %q (valid: code_only, hybrid, off)", mode), http.StatusBadRequest)
	}
}

func effectiveSandboxRetentionDays(s SandboxConfig) int {
	if s.RetentionDays == nil {
		return DefaultSandboxRetentionDays
	}
	return min(max(*s.RetentionDays, 0), MaxSandboxRetentionDays)
}

func normalizeSandboxConfig(s SandboxConfig) SandboxConfig {
	cleanMode := strings.ToLower(strings.TrimSpace(s.CodeMode))
	if cleanMode == "" {
		s.CodeMode = DefaultCodeMode
	} else {
		s.CodeMode = cleanMode
	}
	if s.CodeApprovalTimeoutSec <= 0 {
		s.CodeApprovalTimeoutSec = DefaultCodeApprovalTimeoutSec
	} else {
		s.CodeApprovalTimeoutSec = min(max(s.CodeApprovalTimeoutSec, MinCodeApprovalTimeoutSec), MaxCodeApprovalTimeoutSec)
	}
	days := effectiveSandboxRetentionDays(s)
	s.RetentionDays = &days
	if s.MaxFileMB <= 0 {
		s.MaxFileMB = DefaultSandboxMaxFileMB
	} else {
		s.MaxFileMB = min(max(s.MaxFileMB, 1), 100)
	}
	if s.MaxTimeoutSec <= 0 {
		s.MaxTimeoutSec = DefaultSandboxMaxTimeoutSec
	} else {
		s.MaxTimeoutSec = min(max(s.MaxTimeoutSec, 15), 1800)
	}
	s.PythonBin = strings.TrimSpace(s.PythonBin)
	s.BunBin = strings.TrimSpace(s.BunBin)
	return s
}

func copySandboxConfig(s SandboxConfig) SandboxConfig {
	cp := normalizeSandboxConfig(s)
	if cp.RetentionDays != nil {
		days := *cp.RetentionDays
		cp.RetentionDays = &days
	}
	return cp
}

func normalizeVaultMounts(mounts []VaultMount) []VaultMount {
	if mounts == nil {
		return nil
	}
	out := make([]VaultMount, 0, len(mounts))
	for _, m := range mounts {
		m.Name = strings.ToLower(strings.TrimSpace(m.Name))
		m.Path = strings.TrimSpace(m.Path)
		m.Exposure = NormalizeExposure(m.Exposure)
		var dirs []string
		for _, d := range m.AutoWriteDirs {
			if clean := strings.Trim(strings.TrimSpace(d), "/"); clean != "" {
				dirs = append(dirs, clean)
			}
		}
		m.AutoWriteDirs = dirs
		out = append(out, m)
	}
	return out
}

func validateVaultMountPath(rawPath, label string) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return nil
	}
	resolved := ResolveVaultRoot(trimmed, "")
	if resolved == "" {
		return newErr(fmt.Sprintf("%s path is invalid", label), http.StatusBadRequest)
	}
	clean, realPath := canonicalizeHostPath(resolved)
	if clean == "/" || realPath == "/" {
		return newErr(fmt.Sprintf("%s cannot mount /", label), http.StatusForbidden)
	}
	if isDeniedHostPath(resolved, hostDeniedPaths("")) {
		return newErr(fmt.Sprintf("%s path is blocked by secret policy", label), http.StatusForbidden)
	}
	return nil
}

func validateExtraVaults(mounts []VaultMount) error {
	seen := make(map[string]struct{}, len(mounts))
	for _, m := range mounts {
		if !IsValidVaultName(m.Name) {
			return newErr(fmt.Sprintf("invalid extra vault name %q (must match [a-z0-9][a-z0-9_-]* and cannot be %q or \"all\")", m.Name, PrimaryVaultName), http.StatusBadRequest)
		}
		if _, dup := seen[m.Name]; dup {
			return newErr(fmt.Sprintf("duplicate extra vault name %q", m.Name), http.StatusBadRequest)
		}
		seen[m.Name] = struct{}{}
		if strings.TrimSpace(m.Path) == "" {
			return newErr(fmt.Sprintf("extra vault %q path is required", m.Name), http.StatusBadRequest)
		}
		if err := validateVaultMountPath(m.Path, fmt.Sprintf("extra vault %q", m.Name)); err != nil {
			return err
		}
		if err := ValidateExposure(m.Exposure, fmt.Sprintf("extra vault %q", m.Name)); err != nil {
			return err
		}
	}
	return nil
}

func copyVaultMounts(mounts []VaultMount) []VaultMount {
	out := make([]VaultMount, 0, len(mounts))
	for _, m := range mounts {
		cp := m
		if len(m.AutoWriteDirs) > 0 {
			cp.AutoWriteDirs = append([]string(nil), m.AutoWriteDirs...)
		}
		out = append(out, cp)
	}
	return out
}

// LoadConfig reads assistant.json from path, returning defaults when absent.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return DefaultConfig(), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return Config{}, err
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse assistant config: %w", err)
	}
	return NormalizeConfig(cfg), nil
}

// SaveConfig atomically writes assistant.json with owner-only permissions.
func SaveConfig(path string, cfg Config) error {
	if path == "" {
		return errors.New("assistant config path is required")
	}
	cfg = NormalizeConfig(cfg)
	cfg.UpdatedAt = registry.NowISO()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmpFile, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "..." + s[len(s)-4:]
}

func copyMCPOAuthConfig(o *MCPOAuthConfig) *MCPOAuthConfig {
	if o == nil {
		return nil
	}
	cp := *o
	if len(o.Scopes) > 0 {
		cp.Scopes = append([]string(nil), o.Scopes...)
	}
	if len(o.ExtraAuthParams) > 0 {
		cp.ExtraAuthParams = make(map[string]string, len(o.ExtraAuthParams))
		maps.Copy(cp.ExtraAuthParams, o.ExtraAuthParams)
	}
	return &cp
}

func redactMCPServers(servers []MCPServerConfig) []MCPServerConfig {
	out := make([]MCPServerConfig, 0, len(servers))
	for _, srv := range servers {
		copySrv := srv
		if len(srv.Env) > 0 {
			copySrv.Env = make(map[string]string, len(srv.Env))
			for k, v := range srv.Env {
				copySrv.Env[k] = maskSecret(v)
			}
		}
		if len(srv.Headers) > 0 {
			copySrv.Headers = make(map[string]string, len(srv.Headers))
			for k, v := range srv.Headers {
				copySrv.Headers[k] = maskSecret(v)
			}
		}
		if srv.OAuth != nil {
			copySrv.OAuth = copyMCPOAuthConfig(srv.OAuth)
			if copySrv.OAuth.ClientSecret != "" {
				copySrv.OAuth.ClientSecret = maskSecret(copySrv.OAuth.ClientSecret)
			}
		}
		out = append(out, copySrv)
	}
	return out
}

func isGoogleAPIHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com")
}

func normalizeMCPOAuthConfig(o *MCPOAuthConfig, serverURL string) *MCPOAuthConfig {
	if o == nil {
		return nil
	}
	cp := &MCPOAuthConfig{
		Enabled:           o.Enabled,
		Provider:          strings.ToLower(strings.TrimSpace(o.Provider)),
		AuthURL:           strings.TrimSpace(o.AuthURL),
		TokenURL:          strings.TrimSpace(o.TokenURL),
		ClientID:          strings.TrimSpace(o.ClientID),
		ClientIDOPRef:     strings.TrimSpace(o.ClientIDOPRef),
		ClientSecret:      strings.TrimSpace(o.ClientSecret),
		ClientSecretOPRef: strings.TrimSpace(o.ClientSecretOPRef),
		RefreshTokenOPRef: strings.TrimSpace(o.RefreshTokenOPRef),
		RedirectURI:       strings.TrimSpace(o.RedirectURI),
	}
	if len(o.Scopes) > 0 {
		seen := make(map[string]struct{}, len(o.Scopes))
		scopes := make([]string, 0, len(o.Scopes))
		for _, raw := range o.Scopes {
			for part := range strings.FieldsSeq(raw) {
				if _, ok := seen[part]; ok {
					continue
				}
				seen[part] = struct{}{}
				scopes = append(scopes, part)
			}
		}
		cp.Scopes = scopes
	}
	if len(o.ExtraAuthParams) > 0 {
		clean := make(map[string]string, len(o.ExtraAuthParams))
		for k, v := range o.ExtraAuthParams {
			ck := strings.TrimSpace(k)
			cv := strings.TrimSpace(v)
			if ck != "" && cv != "" {
				clean[ck] = cv
			}
		}
		if len(clean) > 0 {
			cp.ExtraAuthParams = clean
		}
	}
	if cp.Enabled && cp.Provider == "" && cp.AuthURL == "" && cp.TokenURL == "" && isGoogleAPIHost(serverURL) {
		cp.Provider = "google"
	}
	return cp
}

// NormalizeMCPLoadMode returns MCPLoadModeOnDemand if configured, else MCPLoadModeDefault.
func NormalizeMCPLoadMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), MCPLoadModeOnDemand) {
		return MCPLoadModeOnDemand
	}
	return MCPLoadModeDefault
}

// NormalizeMCPServerConfig cleans fields and defaults transport on an MCPServerConfig.
func normalizeRepoHints(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, r := range raw {
		clean := strings.ToLower(strings.TrimSpace(r))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	slices.Sort(out)
	return out
}

// NormalizeMCPServerConfig normalizes transport, exposure, tags, and OAuth defaults on MCPServerConfig.
func NormalizeMCPServerConfig(srv MCPServerConfig) MCPServerConfig {
	srv.Name = strings.ToLower(strings.TrimSpace(srv.Name))
	srv.Command = strings.TrimSpace(srv.Command)
	srv.URL = strings.TrimSpace(srv.URL)
	srv.Exposure = NormalizeExposure(srv.Exposure)
	if normTags, err := registry.NormalizeDeviceTags(srv.FleetTags); err == nil {
		srv.FleetTags = normTags
	}
	srv.FleetRepos = normalizeRepoHints(srv.FleetRepos)
	srv.LoadMode = strings.ToLower(strings.TrimSpace(srv.LoadMode))
	if srv.LoadMode == "" {
		srv.LoadMode = MCPLoadModeDefault
	}
	srv.ApprovalPolicy = strings.ToLower(strings.TrimSpace(srv.ApprovalPolicy))
	tr := strings.ToLower(strings.TrimSpace(srv.Transport))
	if tr == "sse" || tr == "http" || tr == "streamable-http" || tr == "streamable_http" || (tr == "" && srv.URL != "") {
		srv.Transport = "http"
	} else {
		srv.Transport = "stdio"
	}
	srv.OAuth = normalizeMCPOAuthConfig(srv.OAuth, srv.URL)
	return srv
}

// MergePluginInboxSources appends plugin-owned push_sources and pull_sources from installed plugins
// under stateDir without overwriting any explicitly configured user inbox source of the same name.
func MergePluginInboxSources(in EventInboxConfig, stateDir string) EventInboxConfig {
	out := normalizeEventInboxConfig(in)
	if strings.TrimSpace(stateDir) == "" {
		return out
	}
	installed, err := plugins.LoadAll(stateDir)
	if err != nil || len(installed) == 0 {
		return out
	}
	if out.Sources != nil {
		out.Sources = maps.Clone(out.Sources)
	}
	if out.PullSources != nil {
		out.PullSources = slices.Clone(out.PullSources)
	}
	seenPull := make(map[string]bool, len(out.PullSources))
	for _, ps := range out.PullSources {
		if k := strings.ToLower(strings.TrimSpace(ps.Name)); k != "" {
			seenPull[k] = true
		}
	}
	for _, p := range installed {
		if p.Manifest.Events == nil {
			continue
		}
		for _, ps := range p.Manifest.Events.PushSources {
			key := strings.ToLower(strings.TrimSpace(ps.Name))
			if key == "" {
				continue
			}
			if _, exists := out.Sources[key]; exists {
				continue
			}
			if out.Sources == nil {
				out.Sources = make(map[string]InboxSourceConfig)
			}
			out.Sources[key] = InboxSourceConfig{
				Kind:               cmp.Or(ps.Kind, "plugin_webhook"),
				PluginName:         p.Manifest.Name,
				Enabled:            cloneBoolPtr(ps.Enabled, nil),
				WebhookSecretOPRef: ps.WebhookSecretOPRef,
				AllowUnsigned:      ps.AllowUnsigned,
				ForwardURL:         ps.ForwardURL,
				DefaultChannel:     ps.DefaultChannel,
			}
		}
		for _, ps := range p.Manifest.Events.PullSources {
			key := strings.ToLower(strings.TrimSpace(ps.Name))
			if key == "" || seenPull[key] {
				continue
			}
			seenPull[key] = true
			interval := ps.IntervalMinutes
			if interval <= 0 {
				interval = DefaultPullSourceIntervalMinutes
			}
			out.PullSources = append(out.PullSources, PullSourceConfig{
				Name:            key,
				Kind:            ps.Kind,
				PluginName:      p.Manifest.Name,
				Enabled:         cloneBoolPtr(ps.Enabled, nil),
				IntervalMinutes: interval,
				TokenOPRef:      ps.TokenOPRef,
				URL:             ps.URL,
				DefaultChannel:  ps.DefaultChannel,
				Prompt:          ps.Prompt,
			})
		}
	}
	return normalizeEventInboxConfig(out)
}

// MergePluginMCPServers appends enabled MCPServerConfig entries from installed plugins under stateDir
// without overwriting any explicitly configured MCP server of the same name.
func MergePluginMCPServers(servers []MCPServerConfig, stateDir string) []MCPServerConfig {
	out := normalizeMCPServers(servers)
	if strings.TrimSpace(stateDir) == "" {
		return out
	}
	installed, err := plugins.LoadAll(stateDir)
	if err != nil || len(installed) == 0 {
		return out
	}
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		if s.Name != "" {
			seen[s.Name] = true
		}
	}
	for _, p := range installed {
		if p.Manifest.MCP == nil || strings.TrimSpace(p.Manifest.MCP.URL) == "" {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(p.Manifest.Name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, NormalizeMCPServerConfig(MCPServerConfig{
			Name:      name,
			Transport: p.Manifest.MCP.Transport,
			URL:       p.Manifest.MCP.URL,
			Enabled:   true,
			Exposure:  ExposurePersonalDevices,
			FleetTags: p.Manifest.MCP.Tags,
		}))
	}
	return out
}

func normalizeMCPServers(servers []MCPServerConfig) []MCPServerConfig {
	if servers == nil {
		return nil
	}
	out := make([]MCPServerConfig, 0, len(servers))
	for _, s := range servers {
		out = append(out, NormalizeMCPServerConfig(s))
	}
	return out
}

func normalizeNotificationsConfig(n NotificationsConfig) NotificationsConfig {
	n.FleetBaseURL = strings.TrimRight(strings.TrimSpace(n.FleetBaseURL), "/")
	n.DiscordWebhookOPRef = strings.TrimSpace(n.DiscordWebhookOPRef)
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
	if len(n.DiscordChannelOPRefs) > 0 {
		clean := make(map[string]string, len(n.DiscordChannelOPRefs))
		for k, v := range n.DiscordChannelOPRefs {
			ck := strings.ToLower(strings.TrimSpace(k))
			cv := strings.TrimSpace(v)
			if ck != "" && cv != "" {
				clean[ck] = cv
			}
		}
		n.DiscordChannelOPRefs = clean
	}
	return n
}

func normalizeDiscordConfig(d DiscordConfig) DiscordConfig {
	d.BotTokenOPRef = strings.TrimSpace(d.BotTokenOPRef)
	d.AuthorizedUserID = strings.TrimSpace(d.AuthorizedUserID)
	d.GuildID = strings.TrimSpace(d.GuildID)
	d.CategoryName = cmp.Or(strings.TrimSpace(d.CategoryName), DefaultDiscordCategoryName)
	d.PingChannelID = strings.TrimSpace(d.PingChannelID)
	d.PingChannelName = cmp.Or(sanitizeFleetChannelID(d.PingChannelName), DefaultDiscordPingChannelName)
	d.FleetBaseURL = strings.TrimRight(strings.TrimSpace(d.FleetBaseURL), "/")
	if d.AutoSyncChannels == nil {
		t := true
		d.AutoSyncChannels = &t
	}
	if d.AllowApprovals == nil {
		t := true
		d.AllowApprovals = &t
	}
	if d.MirrorWebTurns == nil {
		t := true
		d.MirrorWebTurns = &t
	}
	if d.SilentWebMirrors == nil {
		t := true
		d.SilentWebMirrors = &t
	}
	if d.AsyncPingMinSeconds <= 0 {
		d.AsyncPingMinSeconds = DefaultDiscordAsyncPingMinSec
	} else {
		d.AsyncPingMinSeconds = min(d.AsyncPingMinSeconds, 3600)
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
	if d.PingChannelID != "" && !discordSnowflakeRE.MatchString(d.PingChannelID) {
		return newErr("discord.ping_channel_id must be a numeric Discord channel ID (15-22 digits)", http.StatusBadRequest)
	}
	for ch, id := range d.Channels {
		if !discordSnowflakeRE.MatchString(id) {
			return newErr(fmt.Sprintf("discord.channels[%q] must be a numeric Discord channel ID", ch), http.StatusBadRequest)
		}
	}
	return nil
}

var blockedSelfSetupShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true,
	"csh": true, "tcsh": true, "ksh": true, "osascript": true,
	"python": true, "python3": true, "node": true, "ruby": true,
	"perl": true, "php": true, "lua": true, "env": true,
	"awk": true, "open": true, "curl": true, "wget": true,
}

func looksLikeSecretKey(k string) bool {
	up := strings.ToUpper(strings.TrimSpace(k))
	for _, marker := range []string{"TOKEN", "SECRET", "KEY", "PASSWORD", "AUTH", "CREDENTIAL", "COOKIE", "BEARER"} {
		if strings.Contains(up, marker) {
			return true
		}
	}
	return false
}

func urlEffectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return ""
}

func isFleetControlPort(port string) bool {
	return port == strconv.Itoa(paths.APIPort()) || port == strconv.Itoa(paths.HTTPSPort())
}

func isFleetControlTargetURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	if !isFleetControlPort(urlEffectivePort(u)) {
		return false
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || meshPrefix.Contains(ip)
	}
	return false
}

func validateMCPTransport(srv MCPServerConfig, selfSetup bool) error {
	if srv.Transport == "http" {
		u, err := url.Parse(srv.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return newErr(fmt.Sprintf("MCP server %q requires an http:// or https:// url", srv.Name), http.StatusBadRequest)
		}
		if isFleetControlTargetURL(u) {
			return newErr(fmt.Sprintf("MCP server %q cannot target Fleet API or HTTPS ports", srv.Name), http.StatusForbidden)
		}
		if selfSetup {
			if ip, pErr := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); pErr == nil && !ip.IsLoopback() && IsBlockedEgressAddr(ip) {
				return newErr(fmt.Sprintf("MCP server %q cannot target private/mesh IP %q during self-setup", srv.Name, u.Hostname()), http.StatusForbidden)
			}
		}
		return nil
	}
	if srv.Command == "" {
		return newErr(fmt.Sprintf("MCP server %q requires a command", srv.Name), http.StatusBadRequest)
	}
	if selfSetup && blockedSelfSetupShells[strings.ToLower(filepath.Base(srv.Command))] {
		return newErr(fmt.Sprintf("MCP server %q cannot invoke shell %q directly during self-setup", srv.Name, srv.Command), http.StatusBadRequest)
	}
	return nil
}

func validateMCPRefsAndSecrets(srv MCPServerConfig, selfSetup bool) error {
	for k, ref := range srv.EnvRefs {
		if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
			return newErr(fmt.Sprintf("MCP %q env_refs[%q] must be an op:// reference", srv.Name, k), http.StatusBadRequest)
		}
	}
	for k, ref := range srv.HeaderRefs {
		if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
			return newErr(fmt.Sprintf("MCP %q header_refs[%q] must be an op:// reference", srv.Name, k), http.StatusBadRequest)
		}
	}
	if !selfSetup {
		return nil
	}
	for k := range srv.Env {
		if looksLikeSecretKey(k) {
			return newErr(fmt.Sprintf("plain env[%q] rejected during self-setup: store secret in 1Password and use env_refs", k), http.StatusBadRequest)
		}
	}
	for k := range srv.Headers {
		if looksLikeSecretKey(k) {
			return newErr(fmt.Sprintf("plain headers[%q] rejected during self-setup: store secret in 1Password and use header_refs", k), http.StatusBadRequest)
		}
	}
	return nil
}

// ValidateMCPServerConfig checks MCPServerConfig fields and enforces self-setup safety rules when selfSetup is true.
func ValidateMCPServerConfig(srv MCPServerConfig, selfSetup bool) error {
	srv = NormalizeMCPServerConfig(srv)
	if !vaultNameRE.MatchString(srv.Name) {
		return newErr(fmt.Sprintf("invalid MCP server name %q (must match [a-z0-9][a-z0-9_-]*)", srv.Name), http.StatusBadRequest)
	}
	if err := validateMCPTransport(srv, selfSetup); err != nil {
		return err
	}
	if err := validateMCPRefsAndSecrets(srv, selfSetup); err != nil {
		return err
	}
	switch srv.LoadMode {
	case "", MCPLoadModeDefault, MCPLoadModeOnDemand:
	default:
		return newErr(fmt.Sprintf("MCP %q invalid load_mode %q (expected %s or %s)", srv.Name, srv.LoadMode, MCPLoadModeDefault, MCPLoadModeOnDemand), http.StatusBadRequest)
	}
	switch srv.ApprovalPolicy {
	case "", MCPApprovalPolicyAll, MCPApprovalPolicyWritesOnly, MCPApprovalPolicyNone:
	default:
		return newErr(fmt.Sprintf("MCP %q invalid approval_policy %q (expected all, writes_only, or none)", srv.Name, srv.ApprovalPolicy), http.StatusBadRequest)
	}
	if err := ValidateExposure(srv.Exposure, fmt.Sprintf("MCP %q", srv.Name)); err != nil {
		return err
	}
	if len(srv.FleetTags) > 0 {
		if _, err := registry.NormalizeDeviceTags(srv.FleetTags); err != nil {
			return newErr(fmt.Sprintf("MCP %q fleet_tags: %v", srv.Name, err), http.StatusBadRequest)
		}
	}
	if srv.Exposure == ExposureTagged && len(srv.FleetTags) == 0 {
		return newErr(fmt.Sprintf("MCP %q with exposure=%q requires at least one fleet_tags entry", srv.Name, ExposureTagged), http.StatusBadRequest)
	}
	return validateMCPOAuthConfig(srv, selfSetup)
}

func validateHTTPURLField(raw, label string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return newErr(fmt.Sprintf("%s must be a valid http:// or https:// URL", label), http.StatusBadRequest)
	}
	return nil
}

func validateMCPOAuthConfig(srv MCPServerConfig, selfSetup bool) error {
	o := srv.OAuth
	if o == nil || !o.Enabled {
		return nil
	}
	if srv.Transport != "http" {
		return newErr(fmt.Sprintf("MCP %q oauth requires transport \"http\"", srv.Name), http.StatusBadRequest)
	}
	if o.Provider != "" && o.Provider != "google" {
		return newErr(fmt.Sprintf("MCP %q unsupported oauth.provider %q (supported: \"\", \"google\")", srv.Name, o.Provider), http.StatusBadRequest)
	}
	for field, ref := range map[string]string{
		"oauth.client_id_op_ref":     o.ClientIDOPRef,
		"oauth.client_secret_op_ref": o.ClientSecretOPRef,
		"oauth.refresh_token_op_ref": o.RefreshTokenOPRef,
	} {
		if ref != "" && !strings.HasPrefix(ref, "op://") {
			return newErr(fmt.Sprintf("MCP %q %s must be an op:// reference", srv.Name, field), http.StatusBadRequest)
		}
	}
	if o.ClientID == "" && o.ClientIDOPRef == "" {
		return newErr(fmt.Sprintf("MCP %q oauth requires client_id or client_id_op_ref", srv.Name), http.StatusBadRequest)
	}
	for label, rawURL := range map[string]string{
		fmt.Sprintf("MCP %q oauth.auth_url", srv.Name):     o.AuthURL,
		fmt.Sprintf("MCP %q oauth.token_url", srv.Name):    o.TokenURL,
		fmt.Sprintf("MCP %q oauth.redirect_uri", srv.Name): o.RedirectURI,
	} {
		if err := validateHTTPURLField(rawURL, label); err != nil {
			return err
		}
	}
	if selfSetup && o.ClientSecret != "" {
		return newErr("plain oauth.client_secret rejected during self-setup: store secret in 1Password and use oauth.client_secret_op_ref", http.StatusBadRequest)
	}
	return nil
}

// View converts Config into a safe non-secret ConfigView.
func (c Config) View(effectiveVault string) ConfigView {
	creds := make([]CredentialView, 0, len(c.Credentials))
	for _, cp := range c.Credentials {
		creds = append(creds, CredentialView{
			Alias:           cp.Alias,
			OPRefHint:       maskSecret(cp.OPRef),
			AllowedHosts:    append([]string(nil), cp.AllowedHosts...),
			HeaderName:      cmp.Or(cp.HeaderName, "Authorization"),
			HeaderPrefix:    cmp.Or(cp.HeaderPrefix, "Bearer "),
			RequireApproval: cp.RequireApproval,
		})
	}
	embView := normalizeAssistantEmbedConfig(c.Embeddings)
	embView.APIKey = maskSecret(embView.APIKey)
	return ConfigView{
		Enabled:                  c.Enabled,
		Configured:               strings.TrimSpace(c.APIKey) != "" || strings.TrimSpace(c.APIKeyOPRef) != "" || c.LocalLLM.Enabled,
		BaseURL:                  c.BaseURL,
		APIKeyHint:               maskSecret(c.APIKey),
		APIKeyOPRef:              c.APIKeyOPRef,
		ZDR:                      c.ZDR,
		AutoApprove:              c.AutoApprove,
		DataCollection:           c.DataCollection,
		VaultPath:                c.VaultPath,
		VaultExposure:            NormalizeExposure(c.VaultExposure),
		EffectiveVaultPath:       effectiveVault,
		AutoWriteDirs:            append([]string(nil), c.AutoWriteDirs...),
		ExtraVaults:              copyVaultMounts(c.ExtraVaults),
		GitAutoCommit:            c.GitAutoCommit,
		HeartbeatIntervalMinutes: c.HeartbeatIntervalMinutes,
		ObserverThresholdTokens:  c.ObserverThresholdTokens,
		ObserverIdleMinutes:      c.ObserverIdleMinutes,
		ReflectorThresholdBytes:  c.ReflectorThresholdBytes,
		WidgetActionTTLMinutes:   effectiveWidgetActionTTLMinutes(c),
		Models:                   c.Models,
		LocalLLM:                 normalizeLocalLLMConfig(c.LocalLLM),
		Embeddings:               embView,
		Transcribe:               normalizeTranscribeConfig(c.Transcribe),
		TTS:                      c.TTS.view(),
		Routing:                  normalizeRoutingConfig(c.Routing),
		Topics:                   copyTopicsConfig(c.Topics),
		Events:                   copyEventsConfig(c.Events),
		MCPServers:               redactMCPServers(c.MCPServers),
		Credentials:              creds,
		Notifications:            normalizeNotificationsConfig(c.Notifications),
		Discord:                  normalizeDiscordConfig(c.Discord),
		Sandbox:                  copySandboxConfig(c.Sandbox),
		HostAccess:               copyHostAccessConfig(c.HostAccess),
		Location:                 copyLocationConfig(c.Location),
		HITL:                     copyHITLPolicyConfig(c.HITL),
		UpdatedAt:                c.UpdatedAt,
	}
}

func normalizeHostAccessConfig(h HostAccessConfig) HostAccessConfig {
	if h.ExecTimeoutSec <= 0 {
		h.ExecTimeoutSec = DefaultHostExecTimeoutSec
	} else {
		h.ExecTimeoutSec = min(max(h.ExecTimeoutSec, 1), MaxHostExecTimeoutSec)
	}
	h.AllowedReadCommands = normalizeStringList(h.AllowedReadCommands)
	if len(h.Paths) > 0 {
		out := make([]HostPathMount, 0, len(h.Paths))
		for _, m := range h.Paths {
			m.Name = strings.ToLower(strings.TrimSpace(m.Name))
			m.Path = strings.TrimSpace(m.Path)
			mode := strings.ToLower(strings.TrimSpace(m.Mode))
			switch mode {
			case "", "ro", HostPathModeReadOnly:
				m.Mode = HostPathModeReadOnly
			case "rw", HostPathModeReadWrite:
				m.Mode = HostPathModeReadWrite
			default:
				m.Mode = mode
			}
			m.Include = normalizeStringList(m.Include)
			out = append(out, m)
		}
		h.Paths = out
	}
	return h
}

func copyHostAccessConfig(h HostAccessConfig) HostAccessConfig {
	cp := normalizeHostAccessConfig(h)
	if len(cp.AllowedReadCommands) > 0 {
		cp.AllowedReadCommands = append([]string(nil), cp.AllowedReadCommands...)
	}
	if len(cp.Paths) > 0 {
		pathsCopy := make([]HostPathMount, len(cp.Paths))
		for i, m := range cp.Paths {
			pathsCopy[i] = m
			if len(m.Include) > 0 {
				pathsCopy[i].Include = append([]string(nil), m.Include...)
			}
		}
		cp.Paths = pathsCopy
	}
	return cp
}

// ValidateHostAccessConfig validates host_access mounts, modes, globs, and command allowlists.
func ValidateHostAccessConfig(h HostAccessConfig, stateRoot string) error {
	h = normalizeHostAccessConfig(h)
	for _, cmd := range h.AllowedReadCommands {
		if !hostReadCmdRE.MatchString(cmd) {
			return newErr(fmt.Sprintf("invalid host_access.allowed_read_commands entry %q", cmd), http.StatusBadRequest)
		}
	}
	seen := make(map[string]struct{}, len(h.Paths))
	denied := hostDeniedPaths(stateRoot)
	for _, m := range h.Paths {
		if !vaultNameRE.MatchString(m.Name) {
			return newErr(fmt.Sprintf("invalid host_access path name %q (must match [a-z0-9][a-z0-9_-]*)", m.Name), http.StatusBadRequest)
		}
		if _, dup := seen[m.Name]; dup {
			return newErr(fmt.Sprintf("duplicate host_access path name %q", m.Name), http.StatusBadRequest)
		}
		seen[m.Name] = struct{}{}
		if m.Path == "" {
			return newErr(fmt.Sprintf("host_access path %q requires a directory path", m.Name), http.StatusBadRequest)
		}
		if m.Mode != HostPathModeReadOnly && m.Mode != HostPathModeReadWrite {
			return newErr(fmt.Sprintf("host_access path %q invalid mode %q (expected %s or %s)", m.Name, m.Mode, HostPathModeReadOnly, HostPathModeReadWrite), http.StatusBadRequest)
		}
		resolved := ResolveVaultRoot(m.Path, "")
		if resolved == "/" {
			return newErr(fmt.Sprintf("host_access path %q cannot mount filesystem root /", m.Name), http.StatusBadRequest)
		}
		if isDeniedHostPath(resolved, denied) {
			return newErr(fmt.Sprintf("host_access path %q (%s) points to a protected secret location", m.Name, m.Path), http.StatusForbidden)
		}
		for _, pat := range m.Include {
			if _, err := filepath.Match(pat, "sample.txt"); err != nil {
				return newErr(fmt.Sprintf("host_access path %q invalid include glob %q: %v", m.Name, pat, err), http.StatusBadRequest)
			}
		}
	}
	return nil
}

// DefaultLocationConfig returns safe privacy-first location sharing defaults.
func DefaultLocationConfig() LocationConfig {
	on := true
	return LocationConfig{
		Precision:      LocationPrecisionCoarse,
		ReverseGeocode: &on,
		TTLMinutes:     DefaultLocationTTLMinutes,
	}
}

func normalizeLocationConfig(l LocationConfig) LocationConfig {
	l.Precision = cmp.Or(strings.ToLower(strings.TrimSpace(l.Precision)), LocationPrecisionCoarse)
	if l.ReverseGeocode == nil {
		on := true
		l.ReverseGeocode = &on
	} else {
		v := *l.ReverseGeocode
		l.ReverseGeocode = &v
	}
	if l.TTLMinutes <= 0 {
		l.TTLMinutes = DefaultLocationTTLMinutes
	} else if l.TTLMinutes > MaxLocationTTLMinutes {
		l.TTLMinutes = MaxLocationTTLMinutes
	}
	l.HomeLabel = strings.TrimSpace(l.HomeLabel)
	l.DefaultTimezone = strings.TrimSpace(l.DefaultTimezone)
	if len(l.HomeAirports) > 0 {
		seen := make(map[string]struct{}, len(l.HomeAirports))
		out := make([]string, 0, len(l.HomeAirports))
		for _, raw := range l.HomeAirports {
			code := strings.ToUpper(strings.TrimSpace(raw))
			if code == "" {
				continue
			}
			if _, ok := seen[code]; ok {
				continue
			}
			seen[code] = struct{}{}
			out = append(out, code)
		}
		l.HomeAirports = out
	}
	return l
}

func copyLocationConfig(l LocationConfig) LocationConfig {
	cp := normalizeLocationConfig(l)
	if l.HomeLat != nil {
		v := *l.HomeLat
		cp.HomeLat = &v
	}
	if l.HomeLng != nil {
		v := *l.HomeLng
		cp.HomeLng = &v
	}
	if len(cp.HomeAirports) > 0 {
		cp.HomeAirports = append([]string(nil), cp.HomeAirports...)
	}
	return cp
}

func isValidLatLng(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180
}

// ValidateLocationConfig validates user location settings, home coordinates, airports, and timezone.
func ValidateLocationConfig(l LocationConfig) error {
	l = normalizeLocationConfig(l)
	if l.Precision != LocationPrecisionCoarse && l.Precision != LocationPrecisionExact {
		return newErr(fmt.Sprintf("invalid location.precision %q (expected %s or %s)", l.Precision, LocationPrecisionCoarse, LocationPrecisionExact), http.StatusBadRequest)
	}
	if (l.HomeLat == nil) != (l.HomeLng == nil) {
		return newErr("location.home_lat and location.home_lng must both be set together", http.StatusBadRequest)
	}
	if l.HomeLat != nil && !isValidLatLng(*l.HomeLat, *l.HomeLng) {
		return newErr("location.home_lat/home_lng out of range (lat -90..90, lng -180..180)", http.StatusBadRequest)
	}
	if len(l.HomeAirports) > 8 {
		return newErr("location.home_airports cannot exceed 8 entries", http.StatusBadRequest)
	}
	for _, code := range l.HomeAirports {
		if !airportCodeRE.MatchString(code) {
			return newErr(fmt.Sprintf("invalid location.home_airports code %q (expected 3-4 alphanumeric IATA/ICAO chars)", code), http.StatusBadRequest)
		}
	}
	if l.DefaultTimezone != "" && !strings.EqualFold(l.DefaultTimezone, "Local") {
		if _, err := time.LoadLocation(l.DefaultTimezone); err != nil {
			return newErr(fmt.Sprintf("invalid location.default_timezone %q: %v", l.DefaultTimezone, err), http.StatusBadRequest)
		}
	}
	return nil
}

func effectiveWidgetActionTTLMinutes(cfg Config) int {
	if cfg.WidgetActionTTLMinutes == nil {
		return DefaultWidgetActionTTLMinutes
	}
	if *cfg.WidgetActionTTLMinutes <= 0 {
		return 0
	}
	return min(*cfg.WidgetActionTTLMinutes, MaxWidgetActionTTLMinutes)
}
