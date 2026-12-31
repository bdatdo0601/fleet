// Package assistant implements the lighthouse always-on personal assistant,
// OpenRouter streaming/tool loop, Decisions API routing, Markdown vault skills
// & Observational Memory, stdio MCP client manager, and 1Password credential proxy.
package assistant

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	PrimaryVaultName = "agent"

	DefaultOpenRouterURL    = "https://openrouter.ai/api/v1"
	DefaultChatModel        = "anthropic/claude-haiku-5.5"
	DefaultFastModel        = "anthropic/claude-haiku-5.5"
	DefaultFrontierModel    = "openai/gpt-6.2-sol"
	DefaultDecisionModel    = "typesafe/jev-1.16"
	DefaultExtractionModel  = "cloudflare/clairic"
	DefaultObserverModel    = "meta/muse-ember"
	DefaultReflectorModel   = "deepseek/deepseek-v4.1-flash-1214"
	DefaultObserverIdleMins = 30

	DefaultBackgroundMaxToolRounds = 40
	MinBackgroundMaxToolRounds     = 4
	MaxBackgroundMaxToolRounds     = 200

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

	DefaultTopicAutoArchiveMinutes = 60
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
	ExposureAllDevices      = "all_devices"
	ExposureTagged          = "tagged"

	DefaultEventsWaitingDwellMins    = 2
	DefaultEventsCooldownMins        = 30
	DefaultInboxPollWaitSeconds      = 20
	DefaultPullSourceIntervalMinutes = 15

	HostPathModeReadOnly    = "read_only"
	HostPathModeReadWrite   = "read_write"
	DefaultHostReadMaxBytes = 64 * 1024
	MaxHostReadBytes        = 256 * 1024
	MaxHostWriteBytes       = 512 * 1024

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
	Extraction  string            `json:"extraction,omitempty"`
	Observer    string            `json:"observer"`
	Reflector   string            `json:"reflector"`
	UI          string            `json:"ui,omitempty"`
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

// NotificationsConfig configures outbound Web Push notifications for Fleet PWA clients.
type NotificationsConfig struct {
	Enabled               bool   `json:"enabled"`
	FleetBaseURL          string `json:"fleet_base_url,omitempty"`
	NotifyApprovals       *bool  `json:"notify_approvals,omitempty"`
	MinPriority           string `json:"min_priority,omitempty"`
	AsyncNotifyMinSeconds int    `json:"async_notify_min_seconds,omitempty"`
	OutboxBatchMinutes    *int   `json:"outbox_batch_minutes,omitempty"`
}

const (
	// DefaultDiscordCategoryName is the Discord server category used to group auto-synced Fleet channels.
	DefaultDiscordCategoryName = "Fleet Assistant"
	// DefaultAsyncNotifyMinSec is the elapsed turn duration threshold for Web/chat async done notifications.
	DefaultAsyncNotifyMinSec = 30
	// DefaultOutboxBatchMinutes is how long non-urgent outbox notifications coalesce before pushing a digest.
	DefaultOutboxBatchMinutes = 5
	// MaxOutboxBatchMinutes caps the outbox batch window.
	MaxOutboxBatchMinutes = 60
)

// DiscordConfig configures the outbound Discord Gateway bot for direct Discord chat, slash commands, channel sync, and approvals.
type DiscordConfig struct {
	Enabled          bool              `json:"enabled"`
	BotTokenOPRef    string            `json:"bot_token_op_ref,omitempty"`
	AuthorizedUserID string            `json:"authorized_user_id,omitempty"`
	GuildID          string            `json:"guild_id,omitempty"`
	CategoryName     string            `json:"category_name,omitempty"`
	AutoSyncChannels *bool             `json:"auto_sync_channels,omitempty"`
	Channels         map[string]string `json:"channels,omitempty"`
	AllowApprovals   *bool             `json:"allow_approvals,omitempty"`
	AutoApprove      bool              `json:"auto_approve,omitempty"`
	FleetBaseURL     string            `json:"fleet_base_url,omitempty"`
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

// HostAccessConfig configures scoped host file tools inside approved mounts.
type HostAccessConfig struct {
	Enabled bool            `json:"enabled"`
	Paths   []HostPathMount `json:"paths,omitempty"`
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

// CompactionConfig configures route-calibrated short-term context compaction.
type CompactionConfig struct {
	SoftCompactRatio    float64        `json:"soft_compact_ratio,omitempty"`
	HardCompactRatio    float64        `json:"hard_compact_ratio,omitempty"`
	MinVerbatimTailMsgs int            `json:"min_verbatim_tail_msgs,omitempty"`
	ProactiveTailMsgs   int            `json:"proactive_tail_msgs,omitempty"`
	ModelContextWindows map[string]int `json:"model_context_windows,omitempty"`
}

// Config holds persistent configuration for the lighthouse assistant.
type Config struct {
	Enabled                bool     `json:"enabled"`
	BaseURL                string   `json:"base_url"`
	APIKey                 string   `json:"api_key,omitempty"`
	APIKeyOPRef            string   `json:"api_key_op_ref,omitempty"`
	ZDR                    bool     `json:"zdr"`
	AutoApprove            bool     `json:"auto_approve"`
	DataCollection         string   `json:"data_collection,omitempty"`
	VaultPath              string   `json:"vault_path,omitempty"`
	AutoWriteDirs          []string `json:"auto_write_dirs,omitempty"`
	GitAutoCommit          bool     `json:"git_auto_commit"`
	ObserverIdleMinutes    int      `json:"observer_idle_minutes"`
	WidgetActionTTLMinutes *int     `json:"widget_action_ttl_minutes,omitempty"`
	// BackgroundMaxToolRounds caps tool rounds for timer and other background turns without a dedicated limit (0 = default).
	BackgroundMaxToolRounds int                 `json:"background_max_tool_rounds,omitempty"`
	Compaction              CompactionConfig    `json:"compaction,omitzero"`
	Models                  ModelConfig         `json:"models"`
	LocalLLM                LocalLLMConfig      `json:"local_llm"`
	Embeddings              memory.EmbedConfig  `json:"embeddings"`
	Transcribe              TranscribeConfig    `json:"transcribe"`
	TTS                     TTSConfig           `json:"tts,omitzero"`
	Routing                 RoutingConfig       `json:"routing"`
	Topics                  TopicsConfig        `json:"topics"`
	Events                  EventsConfig        `json:"events"`
	MCPServers              []MCPServerConfig   `json:"mcp_servers,omitempty"`
	Credentials             []CredentialPolicy  `json:"credentials,omitempty"`
	Notifications           NotificationsConfig `json:"notifications"`
	Discord                 DiscordConfig       `json:"discord"`
	Sandbox                 SandboxConfig       `json:"sandbox"`
	HostAccess              HostAccessConfig    `json:"host_access"`
	Location                LocationConfig      `json:"location"`
	HITL                    HITLPolicyConfig    `json:"hitl,omitzero"`
	UpdatedAt               string              `json:"updated_at,omitempty"`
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
	Enabled                 bool                `json:"enabled"`
	Configured              bool                `json:"configured"`
	BaseURL                 string              `json:"base_url"`
	APIKeyHint              string              `json:"api_key_hint"`
	APIKeyOPRef             string              `json:"api_key_op_ref,omitempty"`
	ZDR                     bool                `json:"zdr"`
	AutoApprove             bool                `json:"auto_approve"`
	DataCollection          string              `json:"data_collection"`
	VaultPath               string              `json:"vault_path"`
	EffectiveVaultPath      string              `json:"effective_vault_path"`
	AutoWriteDirs           []string            `json:"auto_write_dirs"`
	GitAutoCommit           bool                `json:"git_auto_commit"`
	ObserverIdleMinutes     int                 `json:"observer_idle_minutes"`
	WidgetActionTTLMinutes  int                 `json:"widget_action_ttl_minutes"`
	BackgroundMaxToolRounds int                 `json:"background_max_tool_rounds"`
	Compaction              CompactionConfig    `json:"compaction"`
	Models                  ModelConfig         `json:"models"`
	LocalLLM                LocalLLMConfig      `json:"local_llm"`
	Embeddings              memory.EmbedConfig  `json:"embeddings"`
	Transcribe              TranscribeConfig    `json:"transcribe"`
	TTS                     TTSConfigView       `json:"tts"`
	Routing                 RoutingConfig       `json:"routing"`
	Topics                  TopicsConfig        `json:"topics"`
	Events                  EventsConfig        `json:"events"`
	MCPServers              []MCPServerConfig   `json:"mcp_servers"`
	Credentials             []CredentialView    `json:"credentials"`
	Notifications           NotificationsConfig `json:"notifications"`
	Discord                 DiscordConfig       `json:"discord"`
	Sandbox                 SandboxConfig       `json:"sandbox"`
	HostAccess              HostAccessConfig    `json:"host_access"`
	Location                LocationConfig      `json:"location"`
	HITL                    HITLPolicyConfig    `json:"hitl"`
	UpdatedAt               string              `json:"updated_at,omitempty"`
}

// builtInModel names the models shipped with Fleet. Configured aliases can also use custom model IDs.
type builtInModel string

const (
	modelAuto        builtInModel = "auto"
	modelLocal       builtInModel = "local/default"
	modelInklingMini builtInModel = "thinkingmachines/inkling-2-mini"
	modelInkling     builtInModel = "thinkingmachines/inkling-2-small"
	modelMuse        builtInModel = "meta/muse-spark-open"
	modelLuna        builtInModel = "openai/gpt-6-luna"
	modelDeepSeek    builtInModel = "deepseek/deepseek-v4.1-flash-1017"
	modelTerra       builtInModel = "openai/gpt-6.1-terra"
	modelSonnet      builtInModel = "anthropic/claude-sonnet-5.5"
	modelOpus        builtInModel = "anthropic/claude-opus-5.5"
	modelAstra       builtInModel = "openai/gpt-6.3-astra"
	modelGemini      builtInModel = "google/gemini-4-hydrogen"
	modelNeon        builtInModel = "google/gemini-4-neon"
)

var builtInAliases = map[string]builtInModel{
	"auto":         modelAuto,
	"local":        modelLocal,
	"mini":         modelInklingMini,
	"inkling-mini": modelInklingMini,
	"nano":         DefaultFastModel,
	"inkling":      modelInkling,
	"ember":        DefaultObserverModel,
	"muse":         modelMuse,
	"luna":         modelLuna,
	"deepseek":     modelDeepSeek,
	"terra":        modelTerra,
	"haiku":        DefaultChatModel,
	"sonnet":       modelSonnet,
	"sol":          DefaultFrontierModel,
	"opus":         modelOpus,
	"astra":        modelAstra,
	"gemini":       modelGemini,
	"neon":         modelNeon,
}

// DefaultAliases returns built-in model shortcuts selectable in chat or via /alias.
func DefaultAliases() map[string]string {
	aliases := make(map[string]string, len(builtInAliases))
	for alias, model := range builtInAliases {
		aliases[alias] = string(model)
	}
	return aliases
}

var legacyAliasUpgrades = map[string]string{
	"openai/gpt-6-astra":          string(modelAstra),
	"anthropic/claude-sonnet-4.6": string(modelSonnet),
	"anthropic/claude-opus-4.5":   string(modelOpus),
	"anthropic/claude-haiku-4.5":  "anthropic/claude-haiku-5.5",
	"deepseek/deepseek-chat":      string(modelDeepSeek),
	"openai/gpt-5-nano":           DefaultFastModel,
	"typesafe/jev-1.14":           DefaultDecisionModel,
}

// NormalizeExposure normalizes an assistant capability exposure scope ("assistant_only", "personal_devices", "all_devices", or "tagged").
func NormalizeExposure(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ExposurePersonalDevices:
		return ExposurePersonalDevices
	case ExposureAllDevices:
		return ExposureAllDevices
	case ExposureTagged:
		return ExposureTagged
	default:
		return ExposureAssistantOnly
	}
}

// ValidateExposure validates an optional exposure setting.
func ValidateExposure(raw, label string) error {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" || clean == ExposureAssistantOnly || clean == ExposurePersonalDevices || clean == ExposureAllDevices || clean == ExposureTagged {
		return nil
	}
	return newErr(fmt.Sprintf("%s invalid exposure %q (expected %s, %s, %s, or %s)", label, raw, ExposureAssistantOnly, ExposurePersonalDevices, ExposureAllDevices, ExposureTagged), http.StatusBadRequest)
}

// DefaultConfig returns a baseline assistant configuration with safe defaults.
func DefaultConfig() Config {
	return Config{
		BaseURL:                 DefaultOpenRouterURL,
		ZDR:                     true,
		DataCollection:          "deny",
		AutoWriteDirs:           []string{"_agent", "_skills", "Daily", "Inbox", "wiki"},
		GitAutoCommit:           true,
		ObserverIdleMinutes:     DefaultObserverIdleMins,
		BackgroundMaxToolRounds: DefaultBackgroundMaxToolRounds,
		Compaction:              normalizeCompactionConfig(CompactionConfig{}),
		Models: ModelConfig{
			DefaultChat: DefaultChatModel,
			Fast:        DefaultFastModel,
			Frontier:    DefaultFrontierModel,
			Decision:    DefaultDecisionModel,
			Extraction:  DefaultExtractionModel,
			Observer:    DefaultObserverModel,
			Reflector:   DefaultReflectorModel,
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
		Enabled:                 c.Enabled,
		Configured:              strings.TrimSpace(c.APIKey) != "" || strings.TrimSpace(c.APIKeyOPRef) != "" || c.LocalLLM.Enabled,
		BaseURL:                 c.BaseURL,
		APIKeyHint:              maskSecret(c.APIKey),
		APIKeyOPRef:             c.APIKeyOPRef,
		ZDR:                     c.ZDR,
		AutoApprove:             c.AutoApprove,
		DataCollection:          c.DataCollection,
		VaultPath:               c.VaultPath,
		EffectiveVaultPath:      effectiveVault,
		AutoWriteDirs:           append([]string(nil), c.AutoWriteDirs...),
		GitAutoCommit:           c.GitAutoCommit,
		ObserverIdleMinutes:     c.ObserverIdleMinutes,
		WidgetActionTTLMinutes:  effectiveWidgetActionTTLMinutes(c),
		BackgroundMaxToolRounds: normalizeBackgroundMaxToolRounds(c.BackgroundMaxToolRounds),
		Models:                  c.Models,
		LocalLLM:                normalizeLocalLLMConfig(c.LocalLLM),
		Embeddings:              embView,
		Transcribe:              normalizeTranscribeConfig(c.Transcribe),
		TTS:                     c.TTS.view(),
		Routing:                 normalizeRoutingConfig(c.Routing),
		Topics:                  copyTopicsConfig(c.Topics),
		Events:                  copyEventsConfig(c.Events),
		MCPServers:              redactMCPServers(c.MCPServers),
		Credentials:             creds,
		Notifications:           normalizeNotificationsConfig(c.Notifications),
		Discord:                 normalizeDiscordConfig(c.Discord),
		Sandbox:                 copySandboxConfig(c.Sandbox),
		HostAccess:              copyHostAccessConfig(c.HostAccess),
		Location:                copyLocationConfig(c.Location),
		HITL:                    copyHITLPolicyConfig(c.HITL),
		UpdatedAt:               c.UpdatedAt,
	}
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
