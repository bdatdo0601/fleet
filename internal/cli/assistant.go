package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/system"
)

func assistantUsageText() string {
	return `usage: fleet assistant <subcommand> [options]

Subcommands:
  setup           configure OpenRouter, vault path, and models (--check runs doctor)
  doctor          verify OpenRouter, Decisions, Vault, obsidian-headless, 1Password, and MCP on lighthouse
  op-setup        send a 1Password Service Account token to the lighthouse (~/.fleet/op-service-account.token)
  sync-install    (lighthouse) install & start obsidian-headless LaunchAgent (--name for extra vaults)
  sync-uninstall  (lighthouse) stop & remove obsidian-headless LaunchAgent (--name for extra vaults)
  status          show assistant status, models, and pending counts
  ask             send a prompt to an assistant channel
  approvals       list pending or recent tool approvals
  approve         authorize a pending tool call by ID
  deny            reject a pending tool call by ID
  timers          list scheduled timers
  notify-test     send a test Discord webhook notification via 1Password ref
  discord-sync    auto-create/adopt Discord channels under Fleet Assistant and save mappings
  sandbox-install (lighthouse) install & start gui/<uid> sandbox LaunchAgent bridge (Apple container + host_exec)
  sandbox-uninstall (lighthouse) stop & remove sandbox LaunchAgent bridge
  sandbox-build   build the sandbox OCI image and offline network on lighthouse
  sandbox-reset   stop/remove a channel's sandbox micro-VM (optionally clearing /work/out)
  worker-install  (lighthouse) install & start gui/<uid> host worker for self-configuration
  worker-uninstall (lighthouse) stop & remove the lighthouse host worker LaunchAgent
  mcp-auth        authorize or revoke OAuth 2.0/2.1 for an HTTP MCP server (e.g. Google Workspace)
`
}

func cmdAssistant(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", assistantUsageText())
		return nil
	}
	handlers := map[string]func([]string, *IO) error{
		"setup":             cmdAssistantSetup,
		"doctor":            cmdAssistantDoctor,
		"op-setup":          cmdAssistantOPSetup,
		"sync-install":      cmdAssistantSyncInstall,
		"sync-uninstall":    cmdAssistantSyncUninstall,
		"status":            cmdAssistantStatus,
		"ask":               cmdAssistantAsk,
		"approvals":         cmdAssistantApprovals,
		"approve":           func(a []string, c *IO) error { return cmdAssistantDecide(a, true, c) },
		"deny":              func(a []string, c *IO) error { return cmdAssistantDecide(a, false, c) },
		"timers":            cmdAssistantTimers,
		"notify-test":       cmdAssistantNotifyTest,
		"discord-sync":      cmdAssistantDiscordSync,
		"sandbox-install":   cmdAssistantSandboxInstall,
		"sandbox-uninstall": cmdAssistantSandboxUninstall,
		"sandbox-agent":     cmdAssistantSandboxAgent,
		"sandbox-build":     cmdAssistantSandboxBuild,
		"sandbox-reset":     cmdAssistantSandboxReset,
		"worker-install":    cmdAssistantWorkerInstall,
		"worker-uninstall":  cmdAssistantWorkerUninstall,
		"mcp-auth":          cmdAssistantMCPAuth,
	}
	sub, rest := args[0], args[1:]
	fn, ok := handlers[sub]
	if !ok {
		return fmt.Errorf("unknown assistant subcommand %q\n\n%s", sub, assistantUsageText())
	}
	return fn(rest, cio)
}

type assistantSetupFlags struct {
	opRef                 string
	apiKeyOPRef           string
	apiKey                string
	vaultPath             string
	model                 string
	fastModel             string
	heartbeatModel        string
	frontierModel         string
	routingMode           string
	decisionModel         string
	observerModel         string
	observerThreshold     int
	observerIdle          int
	observerIdleSet       bool
	zdr                   bool
	zdrSet                bool
	enable                bool
	enableSet             bool
	autoApprove           bool
	autoApproveSet        bool
	noAutoApprove         bool
	discordAutoApprove    bool
	discordAutoApproveSet bool
	discordNoAutoApprove  bool
	discordRef            string
	fleetURL              string
	discordBotRef         string
	discordUserID         string
	discordGuildID        string
	discordCategory       string
	discordNoAutoSync     bool
	discordChPairs        []string
	sandboxEnable         bool
	sandboxDisable        bool
	sandboxCPUs           int
	sandboxMemory         int
	sandboxIdle           int
	sandboxMaxActive      int
	sandboxProfiles       string
	sandboxProfilesSet    bool
	localLLMEnable        bool
	localLLMDisable       bool
	localLLMURL           string
	localLLMModel         string
	embedEnable           bool
	embedDisable          bool
	embedURL              string
	embedModel            string
	transcribeEnable      bool
	transcribeDisable     bool
	transcribeModel       string
	transcribeLang        string
	hostAccessEnable      bool
	hostAccessDisable     bool
	hostExecEnable        bool
	hostExecDisable       bool
	hostAutoReadExec      bool
	hostNoAutoReadExec    bool
	hostExecTimeout       int
	hostPathPairs         []string
}

func applyAutoApproveSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if opts.autoApproveSet && opts.noAutoApprove {
		return errors.New("--auto-approve and --no-auto-approve cannot be combined")
	}
	if opts.discordAutoApproveSet && opts.discordNoAutoApprove {
		return errors.New("--discord-auto-approve and --discord-no-auto-approve cannot be combined")
	}
	if opts.noAutoApprove {
		cfg.AutoApprove = false
	} else if opts.autoApproveSet {
		cfg.AutoApprove = opts.autoApprove
	}
	if opts.discordNoAutoApprove {
		cfg.Discord.AutoApprove = false
	} else if opts.discordAutoApproveSet {
		cfg.Discord.AutoApprove = opts.discordAutoApprove
	}
	return nil
}

func applyDiscordSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if opts.discordRef != "" {
		cfg.Notifications.DiscordWebhookOPRef = strings.TrimSpace(opts.discordRef)
		cfg.Notifications.Enabled = true
	}
	if opts.fleetURL != "" {
		cfg.Notifications.FleetBaseURL = strings.TrimSpace(opts.fleetURL)
		cfg.Discord.FleetBaseURL = strings.TrimSpace(opts.fleetURL)
	}
	if opts.discordBotRef != "" {
		cfg.Discord.BotTokenOPRef = strings.TrimSpace(opts.discordBotRef)
		cfg.Discord.Enabled = true
	}
	if opts.discordUserID != "" {
		cfg.Discord.AuthorizedUserID = strings.TrimSpace(opts.discordUserID)
	}
	if opts.discordGuildID != "" {
		cfg.Discord.GuildID = strings.TrimSpace(opts.discordGuildID)
	}
	if opts.discordCategory != "" {
		cfg.Discord.CategoryName = strings.TrimSpace(opts.discordCategory)
	}
	if opts.discordNoAutoSync {
		f := false
		cfg.Discord.AutoSyncChannels = &f
	}
	return applyDiscordChannelPairs(cfg, opts.discordChPairs)
}

func applyAssistantSetupFlags(cfg *assistant.Config, opts assistantSetupFlags, cio *IO) error {
	if opts.enableSet {
		cfg.Enabled = opts.enable
	}
	if opts.zdrSet {
		cfg.ZDR = opts.zdr
	}
	if opts.sandboxEnable && opts.sandboxDisable {
		return errors.New("--sandbox-enable and --sandbox-disable cannot be combined")
	}
	if err := applyAutoApproveSetupFlags(cfg, opts); err != nil {
		return err
	}
	switch {
	case opts.apiKeyOPRef != "":
		cfg.APIKeyOPRef = strings.TrimSpace(opts.apiKeyOPRef)
		cfg.APIKey = ""
	case opts.opRef != "":
		secret, err := cio.readOPRef(opts.opRef)
		if err != nil {
			return err
		}
		cfg.APIKey = secret
		cfg.APIKeyOPRef = ""
	case opts.apiKey != "":
		cfg.APIKey = strings.TrimSpace(opts.apiKey)
		cfg.APIKeyOPRef = ""
	}
	if opts.vaultPath != "" {
		cfg.VaultPath = opts.vaultPath
	}
	if opts.model != "" {
		cfg.Models.DefaultChat = opts.model
	}
	if opts.fastModel != "" {
		cfg.Models.Fast = opts.fastModel
		if opts.heartbeatModel == "" {
			cfg.Models.Heartbeat = opts.fastModel
		}
	}
	if opts.heartbeatModel != "" {
		cfg.Models.Heartbeat = opts.heartbeatModel
	}
	if opts.frontierModel != "" {
		cfg.Models.Frontier = opts.frontierModel
	}
	if opts.routingMode != "" {
		m := strings.ToLower(strings.TrimSpace(opts.routingMode))
		switch m {
		case assistant.RoutingModeHybrid, assistant.RoutingModeGate, assistant.RoutingModeAuto, assistant.RoutingModeOff:
			cfg.Routing.Mode = m
		default:
			return fmt.Errorf("invalid --routing-mode %q (expected hybrid, gate, auto, or off)", opts.routingMode)
		}
	}
	if opts.decisionModel != "" {
		cfg.Models.Decision = opts.decisionModel
	}
	applyObserverSetupFlags(cfg, opts)
	if err := applyDiscordSetupFlags(cfg, opts); err != nil {
		return err
	}
	if err := applySandboxSetupFlags(cfg, opts); err != nil {
		return err
	}
	if err := applyHostAccessSetupFlags(cfg, opts); err != nil {
		return err
	}
	return applyLocalFeatureSetupFlags(cfg, opts)
}

func applyObserverSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) {
	if opts.observerModel != "" {
		cfg.Models.Observer = opts.observerModel
		cfg.Models.Reflector = opts.observerModel
	}
	if opts.observerThreshold > 0 {
		cfg.ObserverThresholdTokens = opts.observerThreshold
	}
	if opts.observerIdleSet {
		cfg.ObserverIdleMinutes = max(0, opts.observerIdle)
	}
}

func applySandboxSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if opts.sandboxEnable {
		cfg.Sandbox.Enabled = true
	} else if opts.sandboxDisable {
		cfg.Sandbox.Enabled = false
	}
	if opts.sandboxCPUs > 0 {
		cfg.Sandbox.CPUs = opts.sandboxCPUs
	}
	if opts.sandboxMemory > 0 {
		cfg.Sandbox.MemoryMB = opts.sandboxMemory
	}
	if opts.sandboxIdle > 0 {
		cfg.Sandbox.IdleMinutes = opts.sandboxIdle
	}
	if opts.sandboxMaxActive > 0 {
		cfg.Sandbox.MaxActive = opts.sandboxMaxActive
	}
	if opts.sandboxProfilesSet {
		raw := strings.TrimSpace(opts.sandboxProfiles)
		if raw == "" || strings.EqualFold(raw, "none") || raw == "-" {
			cfg.Sandbox.Profiles = nil
			return nil
		}
		var profiles []string
		for p := range strings.SplitSeq(raw, ",") {
			if clean := strings.TrimSpace(p); clean != "" {
				profiles = append(profiles, clean)
			}
		}
		if err := assistant.ValidateSandboxProfiles(profiles); err != nil {
			return err
		}
		cfg.Sandbox.Profiles = profiles
	}
	return nil
}

func applyHostAccessSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if opts.hostAccessEnable && opts.hostAccessDisable {
		return errors.New("--host-access and --host-access-disable cannot be combined")
	}
	if opts.hostExecEnable && opts.hostExecDisable {
		return errors.New("--host-exec and --host-exec-disable cannot be combined")
	}
	if opts.hostAutoReadExec && opts.hostNoAutoReadExec {
		return errors.New("--host-auto-read-exec and --no-host-auto-read-exec cannot be combined")
	}
	if opts.hostAccessEnable {
		cfg.HostAccess.Enabled = true
	} else if opts.hostAccessDisable {
		cfg.HostAccess.Enabled = false
	}
	if opts.hostExecEnable {
		cfg.HostAccess.AllowExec = true
		if !opts.hostAccessDisable {
			cfg.HostAccess.Enabled = true
		}
	} else if opts.hostExecDisable {
		cfg.HostAccess.AllowExec = false
	}
	if opts.hostAutoReadExec {
		cfg.HostAccess.AutoAllowReadExec = true
	} else if opts.hostNoAutoReadExec {
		cfg.HostAccess.AutoAllowReadExec = false
	}
	if opts.hostExecTimeout > 0 {
		cfg.HostAccess.ExecTimeoutSec = opts.hostExecTimeout
	}
	return applyHostPathPairs(cfg, opts.hostPathPairs)
}

func applyHostPathPairs(cfg *assistant.Config, pairs []string) error {
	for _, raw := range pairs {
		name, rest, ok := strings.Cut(raw, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		rest = strings.TrimSpace(rest)
		if !ok || name == "" || rest == "" {
			return fmt.Errorf("invalid --host-path %q (expected name=path or name=path:ro|rw)", raw)
		}
		pathVal := rest
		mode := assistant.HostPathModeReadOnly
		if idx := strings.LastIndex(rest, ":"); idx > 0 {
			suf := strings.ToLower(strings.TrimSpace(rest[idx+1:]))
			switch suf {
			case "ro", "read_only":
				pathVal = strings.TrimSpace(rest[:idx])
				mode = assistant.HostPathModeReadOnly
			case "rw", "read_write":
				pathVal = strings.TrimSpace(rest[:idx])
				mode = assistant.HostPathModeReadWrite
			}
		}
		if pathVal == "" {
			return fmt.Errorf("invalid --host-path %q (empty path)", raw)
		}
		entry := assistant.HostPathMount{Name: name, Path: pathVal, Mode: mode}
		replaced := false
		for i := range cfg.HostAccess.Paths {
			if cfg.HostAccess.Paths[i].Name == name {
				entry.Include = cfg.HostAccess.Paths[i].Include
				cfg.HostAccess.Paths[i] = entry
				replaced = true
				break
			}
		}
		if !replaced {
			cfg.HostAccess.Paths = append(cfg.HostAccess.Paths, entry)
		}
		if !cfg.HostAccess.Enabled {
			cfg.HostAccess.Enabled = true
		}
	}
	return nil
}

func applyLocalFeatureSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if err := applyLocalLLMSetupFlags(cfg, opts); err != nil {
		return err
	}
	if err := applyEmbedSetupFlags(cfg, opts); err != nil {
		return err
	}
	return applyTranscribeSetupFlags(cfg, opts)
}

func applyToggleURLModel(enabled *bool, baseURL, model *string, enableFlag, disableFlag bool, urlVal, modelVal, pairErr string) error {
	if enableFlag && disableFlag {
		return errors.New(pairErr)
	}
	if urlVal != "" {
		*baseURL = strings.TrimSpace(urlVal)
		if !disableFlag {
			*enabled = true
		}
	}
	if modelVal != "" {
		*model = strings.TrimSpace(modelVal)
		if !disableFlag {
			*enabled = true
		}
	}
	if enableFlag {
		*enabled = true
	} else if disableFlag {
		*enabled = false
	}
	return nil
}

func applyLocalLLMSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	return applyToggleURLModel(
		&cfg.LocalLLM.Enabled, &cfg.LocalLLM.BaseURL, &cfg.LocalLLM.Model,
		opts.localLLMEnable, opts.localLLMDisable, opts.localLLMURL, opts.localLLMModel,
		"--local-llm and --local-llm-disable cannot be combined",
	)
}

func applyEmbedSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	return applyToggleURLModel(
		&cfg.Embeddings.Enabled, &cfg.Embeddings.BaseURL, &cfg.Embeddings.Model,
		opts.embedEnable, opts.embedDisable, opts.embedURL, opts.embedModel,
		"--embed and --embed-disable cannot be combined",
	)
}

func applyTranscribeSetupFlags(cfg *assistant.Config, opts assistantSetupFlags) error {
	if opts.transcribeLang != "" {
		cfg.Transcribe.Language = strings.TrimSpace(opts.transcribeLang)
	}
	var unusedURL string
	return applyToggleURLModel(
		&cfg.Transcribe.Enabled, &unusedURL, &cfg.Transcribe.ModelPath,
		opts.transcribeEnable, opts.transcribeDisable, "", opts.transcribeModel,
		"--transcribe and --transcribe-disable cannot be combined",
	)
}

func applyDiscordChannelPairs(cfg *assistant.Config, pairs []string) error {
	if len(pairs) == 0 {
		return nil
	}
	if cfg.Discord.Channels == nil {
		cfg.Discord.Channels = make(map[string]string)
	}
	for _, pair := range pairs {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("invalid --discord-channel %q (expected fleet_ch=discord_id)", pair)
		}
		cfg.Discord.Channels[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(k, "#")))] = strings.TrimSpace(v)
	}
	return nil
}

func registerAssistantSetupFlags(fs *flag.FlagSet, opts *assistantSetupFlags) {
	fs.StringVar(&opts.opRef, "op-ref", "", "resolve OpenRouter API key once from local 1Password ref")
	fs.StringVar(&opts.apiKeyOPRef, "api-key-op-ref", "", "store 1Password op:// ref on lighthouse (resolved in memory via Service Account)")
	fs.StringVar(&opts.apiKey, "api-key", "", "OpenRouter API key")
	fs.StringVar(&opts.vaultPath, "vault", "", "Obsidian vault path on lighthouse")
	fs.StringVar(&opts.model, "model", "", "default chat model")
	fs.StringVar(&opts.fastModel, "fast-model", "", "fast utility model slug (also sets heartbeat unless --heartbeat-model is given)")
	fs.StringVar(&opts.heartbeatModel, "heartbeat-model", "", "periodic heartbeat model slug")
	fs.StringVar(&opts.frontierModel, "frontier-model", "", "frontier escalation model slug")
	fs.StringVar(&opts.routingMode, "routing-mode", "", "auto frontier routing mode (hybrid|gate|auto|off)")
	fs.StringVar(&opts.decisionModel, "decision-model", "", "decision model slug")
	fs.StringVar(&opts.observerModel, "observer-model", "", "observer/reflector model slug")
	fs.IntVar(&opts.observerThreshold, "observer-threshold-tokens", 0, "unobserved token threshold before auto-observing")
	fs.IntVar(&opts.observerIdle, "observer-idle-minutes", 0, "idle minutes before background Observer flushes unobserved messages (0 disables)")
	fs.BoolVar(&opts.zdr, "zdr", true, "enforce OpenRouter Zero Data Retention")
	fs.BoolVar(&opts.enable, "enable", true, "enable assistant background scheduler")
	fs.BoolVar(&opts.autoApprove, "auto-approve", false, "bypass HITL approvals for all tools and frontier escalations")
	fs.BoolVar(&opts.noAutoApprove, "no-auto-approve", false, "require HITL approvals (disable global auto-approve)")
	fs.BoolVar(&opts.discordAutoApprove, "discord-auto-approve", false, "bypass HITL approvals for Discord turns")
	fs.BoolVar(&opts.discordNoAutoApprove, "discord-no-auto-approve", false, "disable Discord-specific auto-approve")
	fs.StringVar(&opts.discordRef, "discord-webhook-op-ref", "", "1Password op:// ref for outbound Discord webhook notifications")
	fs.StringVar(&opts.fleetURL, "fleet-url", "", "Fleet Console base URL used in Discord deep links")
	fs.StringVar(&opts.discordBotRef, "discord-bot-token-op-ref", "", "1Password op:// ref for two-way Discord Gateway bot token")
	fs.StringVar(&opts.discordUserID, "discord-user-id", "", "authorized Discord user snowflake ID for two-way bot")
	fs.StringVar(&opts.discordGuildID, "discord-guild-id", "", "optional Discord server ID (auto-detected if bot is in one server)")
	fs.StringVar(&opts.discordCategory, "discord-category", "", "Discord category name for auto-synced channels (default: Fleet Assistant)")
	fs.BoolVar(&opts.discordNoAutoSync, "discord-no-auto-sync", false, "disable automatic Discord channel creation/sync")
	fs.Func("discord-channel", "map fleet channel to Discord channel ID (fleet_ch=discord_id, repeatable)", func(v string) error {
		opts.discordChPairs = append(opts.discordChPairs, v)
		return nil
	})
	fs.BoolVar(&opts.sandboxEnable, "sandbox-enable", false, "enable the sandboxed computer runtime")
	fs.BoolVar(&opts.sandboxDisable, "sandbox-disable", false, "disable the sandboxed computer runtime")
	fs.IntVar(&opts.sandboxCPUs, "sandbox-cpus", 0, "sandbox VM CPUs (1-8)")
	fs.IntVar(&opts.sandboxMemory, "sandbox-memory", 0, "sandbox VM memory in MB (256-8192)")
	fs.IntVar(&opts.sandboxIdle, "sandbox-idle", 0, "sandbox idle auto-stop in minutes")
	fs.IntVar(&opts.sandboxMaxActive, "sandbox-max-active", 0, "warm LRU sandbox VM pool capacity (1-3)")
	fs.StringVar(&opts.sandboxProfiles, "sandbox-profiles", "", "comma-separated capability profiles (browser,office,media, or none)")
	fs.BoolVar(&opts.localLLMEnable, "local-llm", false, "enable local OpenAI-compatible/Ollama LLM endpoint for local/<model> routing")
	fs.BoolVar(&opts.localLLMDisable, "local-llm-disable", false, "disable local LLM routing")
	fs.StringVar(&opts.localLLMURL, "local-llm-url", "", "local LLM base URL (e.g. http://127.0.0.1:11434/v1)")
	fs.StringVar(&opts.localLLMModel, "local-llm-model", "", "local LLM default model (e.g. qwen3:8b)")
	fs.BoolVar(&opts.embedEnable, "embed", false, "enable hybrid semantic vector search for Obsidian vaults")
	fs.BoolVar(&opts.embedDisable, "embed-disable", false, "disable hybrid semantic vector search for Obsidian vaults")
	fs.StringVar(&opts.embedURL, "embed-url", "", "embedding endpoint base URL (e.g. http://127.0.0.1:11434)")
	fs.StringVar(&opts.embedModel, "embed-model", "", "embedding model (e.g. nomic-embed-text)")
	fs.BoolVar(&opts.transcribeEnable, "transcribe", false, "enable local whisper-cli + ffmpeg voice transcription")
	fs.BoolVar(&opts.transcribeDisable, "transcribe-disable", false, "disable local voice transcription")
	fs.StringVar(&opts.transcribeModel, "transcribe-model", "", "path to ggml Whisper model file")
	fs.StringVar(&opts.transcribeLang, "transcribe-lang", "", "whisper language code or 'auto'")
	fs.BoolVar(&opts.hostAccessEnable, "host-access", false, "enable scoped host file tools")
	fs.BoolVar(&opts.hostAccessDisable, "host-access-disable", false, "disable scoped host file/exec access")
	fs.BoolVar(&opts.hostExecEnable, "host-exec", false, "enable Seatbelt-sandboxed host_exec (implies --host-access)")
	fs.BoolVar(&opts.hostExecDisable, "host-exec-disable", false, "disable host_exec")
	fs.BoolVar(&opts.hostAutoReadExec, "host-auto-read-exec", false, "auto-allow safe read-only argv commands in host_exec")
	fs.BoolVar(&opts.hostNoAutoReadExec, "no-host-auto-read-exec", false, "require HITL approval for all host_exec commands")
	fs.IntVar(&opts.hostExecTimeout, "host-exec-timeout", 0, "host_exec timeout in seconds (1-120)")
	fs.Func("host-path", "add/update scoped host mount (name=path or name=path:ro|rw, repeatable)", func(v string) error {
		opts.hostPathPairs = append(opts.hostPathPairs, v)
		return nil
	})
}

func cmdAssistantSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant setup", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "run lighthouse doctor check without modifying config")
	noTest := fs.Bool("no-test", false, "skip live connection test")
	var opts assistantSetupFlags
	registerAssistantSetupFlags(fs, &opts)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "enable":
			opts.enableSet = true
		case "zdr":
			opts.zdrSet = true
		case "auto-approve":
			opts.autoApproveSet = true
		case "discord-auto-approve":
			opts.discordAutoApproveSet = true
		case "sandbox-profiles":
			opts.sandboxProfilesSet = true
		case "observer-idle-minutes":
			opts.observerIdleSet = true
		}
	})
	if *checkOnly {
		return cmdAssistantDoctor(nil, cio)
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var curResp struct {
		Config assistant.Config `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/config", nil, 15*time.Second, nil, &curResp); err != nil {
		return err
	}
	cfg := assistant.NormalizeConfig(curResp.Config)
	if err := applyAssistantSetupFlags(&cfg, opts, cio); err != nil {
		return err
	}
	req := map[string]any{
		"enabled":                    cfg.Enabled,
		"base_url":                   cfg.BaseURL,
		"api_key":                    cfg.APIKey,
		"api_key_op_ref":             cfg.APIKeyOPRef,
		"clear_api_key":              cfg.APIKey == "" && cfg.APIKeyOPRef != "",
		"zdr":                        cfg.ZDR,
		"auto_approve":               cfg.AutoApprove,
		"data_collection":            cfg.DataCollection,
		"vault_path":                 cfg.VaultPath,
		"auto_write_dirs":            cfg.AutoWriteDirs,
		"git_auto_commit":            cfg.GitAutoCommit,
		"heartbeat_interval_minutes": cfg.HeartbeatIntervalMinutes,
		"observer_threshold_tokens":  cfg.ObserverThresholdTokens,
		"observer_idle_minutes":      cfg.ObserverIdleMinutes,
		"reflector_threshold_bytes":  cfg.ReflectorThresholdBytes,
		"models":                     cfg.Models,
		"local_llm":                  cfg.LocalLLM,
		"embeddings":                 cfg.Embeddings,
		"transcribe":                 cfg.Transcribe,
		"routing":                    cfg.Routing,
		"notifications":              cfg.Notifications,
		"discord":                    cfg.Discord,
		"sandbox":                    cfg.Sandbox,
		"host_access":                cfg.HostAccess,
		"test":                       !*noTest && (cfg.APIKey != "" || cfg.APIKeyOPRef != ""),
	}
	var out struct {
		Config assistant.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/config", req, 30*time.Second, nil, &out); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("assistant configured (enabled=%v model=%s vault=%s zdr=%v auto_approve=%v)", out.Config.Enabled, out.Config.Models.DefaultChat, out.Config.EffectiveVaultPath, out.Config.ZDR, out.Config.AutoApprove))
	if out.Config.Discord.Enabled && (out.Config.Discord.AutoSyncChannels == nil || *out.Config.Discord.AutoSyncChannels) {
		var syncOut struct {
			OK   bool                        `json:"ok"`
			Sync assistant.DiscordSyncResult `json:"sync"`
		}
		if sErr := client.Call(api, http.MethodPost, "/v1/assistant/discord/sync", map[string]any{}, 20*time.Second, nil, &syncOut); sErr != nil {
			cio.printf("warning: discord channel auto-sync skipped: %v\n", sErr)
		} else {
			cio.info(fmt.Sprintf("discord channels synced (guild=%s category=%q mapped=%d created=%d adopted=%d)", syncOut.Sync.GuildID, syncOut.Sync.CategoryName, len(syncOut.Sync.Channels), len(syncOut.Sync.CreatedInDiscord), len(syncOut.Sync.AdoptedInDiscord)))
		}
	}
	return nil
}

func cmdAssistantDoctor(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant doctor", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var rep assistant.DoctorReport
	if err := client.Call(api, http.MethodGet, "/v1/assistant/doctor", nil, 30*time.Second, nil, &rep); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, rep)
	}
	for _, c := range rep.Checks {
		cio.printf("[%-4s] %-14s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
		if c.Hint != "" && c.Status != "ok" {
			cio.printf("       hint: %s\n", c.Hint)
		}
	}
	if !rep.OK {
		return errors.New("assistant doctor reported one or more failing checks")
	}
	return nil
}

func cmdAssistantOPSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant op-setup", flag.ContinueOnError)
	opRef := fs.String("op-ref", "", "read service account token from a 1Password op:// reference")
	fromStdin := fs.Bool("token-stdin", false, "read service account token from stdin")
	clearTok := fs.Bool("clear", false, "remove stored service account token from lighthouse")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	var token string
	switch {
	case *clearTok:
		token = ""
	case *opRef != "":
		val, err := cio.readOPRef(*opRef)
		if err != nil {
			return err
		}
		token = val
	case *fromStdin:
		b, err := io.ReadAll(cio.Stdin)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	default:
		val, err := cio.askSecret("1Password Service Account token (ops_...): ")
		if err != nil {
			return err
		}
		token = val
	}
	if !*clearTok && token == "" {
		return errors.New("service account token is required")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		OK    bool                  `json:"ok"`
		Check assistant.DoctorCheck `json:"check"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/op-token", map[string]any{
		"token": token,
		"clear": *clearTok,
	}, 15*time.Second, nil, &res); err != nil {
		return err
	}
	cio.printf("[%-4s] %s: %s\n", strings.ToUpper(res.Check.Status), res.Check.Name, res.Check.Detail)
	if !*clearTok && !res.OK {
		if res.Check.Hint != "" {
			cio.printf("hint: %s\n", res.Check.Hint)
		}
		return errors.New("lighthouse 1Password verification failed")
	}
	return nil
}

func resolveOBBinary(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("ob binary %q not found: %w", explicit, err)
		}
		return explicit, nil
	}
	if p := assistant.FindOBBinary(); p != "" {
		return p, nil
	}
	return "", errors.New("`ob` (obsidian-headless) not found; install with `npm install -g obsidian-headless`")
}

func cmdAssistantSyncInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant sync-install", flag.ContinueOnError)
	mountName := fs.String("name", "", "mounted vault name (omit for primary agent vault; e.g. personal)")
	vaultPath := fs.String("vault", "", "local vault directory (defaults to configured vault path)")
	obBinFlag := fs.String("ob-bin", "", "path to `ob` binary")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	cleanName := strings.ToLower(strings.TrimSpace(*mountName))
	if cleanName != "" && cleanName != assistant.PrimaryVaultName && !assistant.IsValidVaultName(cleanName) {
		return fmt.Errorf("invalid vault name %q (must match [a-z0-9][a-z0-9_-]*)", *mountName)
	}
	obBin, err := resolveOBBinary(*obBinFlag)
	if err != nil {
		return err
	}
	vaultDir := strings.TrimSpace(*vaultPath)
	if vaultDir == "" {
		api, rErr := client.ResolveAPI("")
		if rErr != nil {
			return rErr
		}
		var cfgRes struct {
			Config assistant.ConfigView `json:"config"`
		}
		if err := client.Call(api, http.MethodGet, "/v1/assistant/config", nil, 15*time.Second, nil, &cfgRes); err != nil {
			return err
		}
		if cleanName == "" || cleanName == assistant.PrimaryVaultName {
			vaultDir = cfgRes.Config.EffectiveVaultPath
		} else {
			for _, m := range cfgRes.Config.ExtraVaults {
				if m.Name == cleanName {
					vaultDir = m.Path
					break
				}
			}
			if vaultDir == "" {
				return fmt.Errorf("extra vault %q is not configured yet (pass --vault or add it in extra_vaults)", cleanName)
			}
		}
	}
	vaultDir = assistant.ResolveVaultRoot(vaultDir, filepath.Join(paths.StateDir(), "assistant-vault"))
	if _, err := os.Stat(filepath.Join(vaultDir, ".obsidian")); err != nil {
		return fmt.Errorf("vault %s is not linked to Obsidian Sync yet (missing .obsidian; run `cd %s && ob login && ob sync-setup --vault \"<Name>\"`)", vaultDir, vaultDir)
	}
	label := paths.ObsidianSyncLabelFor(cleanName)
	logName := "obsidian-sync.log"
	if cleanName != "" && cleanName != assistant.PrimaryVaultName {
		logName = fmt.Sprintf("obsidian-sync-%s.log", cleanName)
	}
	logPath := filepath.Join(paths.StateDir(), logName)
	if err := system.InstallUserAgent(system.AgentOpts{
		Label:     label,
		Args:      []string{obBin, "sync", "--continuous"},
		KeepAlive: true,
		LogPath:   logPath,
		WorkDir:   vaultDir,
	}); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("installed & started %s (%s sync --continuous in %s)", label, obBin, vaultDir))
	return nil
}

func cmdAssistantSyncUninstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant sync-uninstall", flag.ContinueOnError)
	mountName := fs.String("name", "", "mounted vault name (omit for primary agent vault)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	cleanName := strings.ToLower(strings.TrimSpace(*mountName))
	if cleanName != "" && cleanName != assistant.PrimaryVaultName && !assistant.IsValidVaultName(cleanName) {
		return fmt.Errorf("invalid vault name %q (must match [a-z0-9][a-z0-9_-]*)", *mountName)
	}
	label := paths.ObsidianSyncLabelFor(cleanName)
	if err := system.UninstallUserAgent(label); err != nil {
		return err
	}
	cio.info("uninstalled " + label)
	return nil
}

func cmdAssistantStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		Config  assistant.ConfigView    `json:"config"`
		Summary assistant.SummaryCounts `json:"summary"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/status", nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("enabled:           %v (configured=%v, zdr=%v, auto_approve=%v, discord_auto_approve=%v)\n", res.Config.Enabled, res.Config.Configured, res.Config.ZDR, res.Config.AutoApprove, res.Config.Discord.AutoApprove)
	cio.printf("vault:             %s\n", res.Config.EffectiveVaultPath)
	for _, m := range res.Config.ExtraVaults {
		mode := "approval-writes"
		if m.ReadOnly {
			mode = "read-only"
		} else if len(m.AutoWriteDirs) > 0 {
			mode = "auto-write:" + strings.Join(m.AutoWriteDirs, ",")
		}
		cio.printf("extra vault %-5s  %s (%s)\n", m.Name+":", m.Path, mode)
	}
	cio.printf("default model:     %s (fast=%s, heartbeat=%s)\n", res.Config.Models.DefaultChat, res.Config.Models.Fast, res.Config.Models.Heartbeat)
	cio.printf("routing/memory:    %s (frontier=%s, decision=%s, observer=%s, grant=%d turns / $%.2f)\n", res.Config.Routing.Mode, res.Config.Models.Frontier, res.Config.Models.Decision, res.Config.Models.Observer, res.Config.Routing.GrantMaxTurns, res.Config.Routing.GrantMaxCostUSD)
	profiles := ""
	if len(res.Config.Sandbox.Profiles) > 0 {
		profiles = ", profiles=" + strings.Join(res.Config.Sandbox.Profiles, ",")
	}
	cio.printf("sandbox:           enabled=%v image=%s (%d CPU, %d MB, idle=%dm, max_active=%d%s)\n", res.Config.Sandbox.Enabled, res.Config.Sandbox.Image, res.Config.Sandbox.CPUs, res.Config.Sandbox.MemoryMB, res.Config.Sandbox.IdleMinutes, res.Config.Sandbox.MaxActive, profiles)
	if res.Config.LocalLLM.Enabled {
		cio.printf("local llm:         enabled=true model=%s (%s, num_ctx=%d)\n", res.Config.LocalLLM.Model, res.Config.LocalLLM.BaseURL, res.Config.LocalLLM.NumCtx)
	}
	if res.Config.Embeddings.Enabled {
		cio.printf("vault embeddings:  enabled=true model=%s (%s @ %s)\n", res.Config.Embeddings.Model, res.Config.Embeddings.Provider, res.Config.Embeddings.BaseURL)
	}
	if res.Config.Transcribe.Enabled {
		cio.printf("transcribe:        enabled=true lang=%s model=%s\n", res.Config.Transcribe.Language, cmp.Or(res.Config.Transcribe.ModelPath, "auto"))
	}
	cio.printf("channels/timers:   %d channels, %d timers, %d pending approvals\n", res.Summary.Channels, res.Summary.EnabledTimers, res.Summary.PendingApprovals)
	return nil
}

func cmdAssistantAsk(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant ask", flag.ContinueOnError)
	ch := fs.String("channel", "general", "target channel")
	model := fs.String("model", "", "optional model override")
	autoApprove := fs.Bool("auto-approve", false, "bypass HITL approvals for this prompt")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(pos, " "))
	if prompt == "" {
		return fmt.Errorf("usage: fleet assistant ask [--channel CH] [--model M] [--auto-approve] PROMPT")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out struct {
		Message assistant.Message `json:"message"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/messages", map[string]any{
		"channel":      *ch,
		"content":      prompt,
		"model":        *model,
		"auto_approve": *autoApprove,
	}, 15*time.Second, nil, &out); err != nil {
		return err
	}
	cio.printf("queued message #%d on #%s\n", out.Message.ID, out.Message.ChannelID)
	return nil
}

func cmdAssistantApprovals(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant approvals", flag.ContinueOnError)
	status := fs.String("status", "pending", "filter status")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out struct {
		Approvals []assistant.Approval `json:"approvals"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/approvals?status="+url.QueryEscape(*status), nil, 15*time.Second, nil, &out); err != nil {
		return err
	}
	if len(out.Approvals) == 0 {
		cio.printf("no approvals (%s)\n", *status)
		return nil
	}
	for _, a := range out.Approvals {
		cio.printf("%s  %-8s  %-14s  #%s  %s\n", a.ID, a.Status, a.ToolName, a.ChannelID, a.Summary)
	}
	return nil
}

func cmdAssistantDecide(args []string, approve bool, cio *IO) error {
	fs := flag.NewFlagSet("assistant decide", flag.ContinueOnError)
	note := fs.String("note", "", "optional decision note")
	scope := fs.String("scope", "", "approval scope for frontier escalations (once|topic)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet assistant approve|deny [--note NOTE] [--scope once|topic] ID")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	dec := "deny"
	if approve {
		dec = "approve"
	}
	var out struct {
		Approval assistant.Approval `json:"approval"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/approvals/"+url.PathEscape(pos[0])+"/decide", map[string]string{
		"decision": dec,
		"scope":    *scope,
		"note":     *note,
	}, 15*time.Second, nil, &out); err != nil {
		return err
	}
	cio.printf("%s -> %s\n", out.Approval.ID, out.Approval.Status)
	return nil
}

func cmdAssistantTimers(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("assistant timers", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out struct {
		Timers []assistant.Timer `json:"timers"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/assistant/timers", nil, 15*time.Second, nil, &out); err != nil {
		return err
	}
	if len(out.Timers) == 0 {
		cio.printf("no timers scheduled\n")
		return nil
	}
	for _, t := range out.Timers {
		cio.printf("%s  enabled=%v  #%s  next=%s  %s\n", t.ID, t.Enabled, t.ChannelID, t.NextRunAt, t.Name)
	}
	return nil
}

func cmdAssistantNotifyTest(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("assistant notify-test", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/notifications/test", map[string]any{}, 15*time.Second, nil, nil); err != nil {
		return err
	}
	cio.info("sent test Discord webhook notification")
	return nil
}

func cmdAssistantDiscordSync(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("assistant discord-sync", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out struct {
		OK   bool                        `json:"ok"`
		Sync assistant.DiscordSyncResult `json:"sync"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/discord/sync", map[string]any{}, 30*time.Second, nil, &out); err != nil {
		return err
	}
	s := out.Sync
	cio.info(fmt.Sprintf("synced Discord server %s (category=%q mapped=%d created_discord=%v adopted=%v created_fleet=%v)", s.GuildID, s.CategoryName, len(s.Channels), s.CreatedInDiscord, s.AdoptedInDiscord, s.CreatedInFleet))
	return nil
}

func cmdAssistantSandboxBuild(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant sandbox-build", flag.ContinueOnError)
	rebuildBase := fs.Bool("rebuild-base", false, "rebuild the base image from scratch")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var out assistant.SandboxBuildResult
	if err := client.Call(api, http.MethodPost, "/v1/assistant/sandbox/build", map[string]bool{
		"rebuild_base": *rebuildBase,
	}, 10*time.Minute, nil, &out); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("sandbox image ready: %s (base=%s rebuilt=%v net=%s)", out.Image, out.BaseImage, out.BaseRebuilt, out.Network))
	return nil
}

func cmdAssistantSandboxReset(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant sandbox-reset", flag.ContinueOnError)
	ch := fs.String("channel", "general", "target channel")
	clearOut := fs.Bool("clear-output", false, "also clear /work/out")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/sandbox/reset", map[string]any{
		"channel":      *ch,
		"clear_output": *clearOut,
	}, 30*time.Second, nil, nil); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("reset sandbox for #%s (clear_output=%v)", *ch, *clearOut))
	return nil
}

func cmdAssistantSandboxInstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("assistant sandbox-install", args); err != nil {
		return err
	}
	fleetBin := paths.InstalledBinaryPath()
	if _, err := os.Stat(fleetBin); err != nil {
		if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
			fleetBin = exe
		}
	}
	stateDir := paths.StateDir()
	sockPath := paths.SandboxSocketPath(stateDir)
	logPath := filepath.Join(stateDir, "sandbox-agent.log")
	if err := system.InstallUserAgent(system.AgentOpts{
		Label:     paths.SandboxAgentLabel,
		Args:      []string{fleetBin, "assistant", "sandbox-agent", "--socket", sockPath},
		KeepAlive: true,
		LogPath:   logPath,
		WorkDir:   stateDir,
	}); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := assistant.PingSandboxAgent(ctx, sockPath)
		cancel()
		if err == nil {
			cio.info(fmt.Sprintf("installed & started %s (socket=%s)", paths.SandboxAgentLabel, sockPath))
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("installed %s, but %s did not become ready (check %s)", paths.SandboxAgentLabel, sockPath, logPath)
}

func cmdAssistantSandboxUninstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("assistant sandbox-uninstall", args); err != nil {
		return err
	}
	if err := system.UninstallUserAgent(paths.SandboxAgentLabel); err != nil {
		return err
	}
	_ = os.Remove(paths.SandboxSocketPath(paths.StateDir()))
	cio.info("uninstalled " + paths.SandboxAgentLabel)
	return nil
}

func cmdAssistantSandboxAgent(args []string, _ *IO) error {
	fs := flag.NewFlagSet("assistant sandbox-agent", flag.ContinueOnError)
	sock := fs.String("socket", paths.SandboxSocketPath(paths.StateDir()), "Unix socket path")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return assistant.RunSandboxAgent(ctx, *sock, nil)
}

func binExistsInPathEnv(name, pathEnv string) bool {
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

func detectLighthouseDeviceName(api string) string {
	var devs struct {
		Devices []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"devices"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/devices", nil, 5*time.Second, nil, &devs); err == nil {
		for _, d := range devs.Devices {
			if d.Kind == "lighthouse" && d.Name != "" {
				return d.Name
			}
		}
	}
	return ""
}

func waitForWorkerOnline(api, lhName string) (connected, inDefault bool) {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var stRes struct {
			Config  agents.RoutingConfig  `json:"config"`
			Workers []agents.WorkerStatus `json:"workers"`
		}
		if callErr := client.Call(api, http.MethodGet, "/v1/agents/workers", nil, 3*time.Second, nil, &stRes); callErr == nil {
			if lhName != "" {
				inDefault = slices.Contains(stRes.Config.DefaultDevices, lhName)
			}
			for _, w := range stRes.Workers {
				if ((lhName != "" && w.Device == lhName) || (lhName == "" && w.Device != "")) && (w.Online || w.Connected) {
					return true, inDefault
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false, inDefault
}

func reportWorkerReadiness(cio *IO, backend, pathEnv string) {
	var harnesses []string
	for _, h := range []string{"agy", "claude", "codex"} {
		if binExistsInPathEnv(h, pathEnv) {
			harnesses = append(harnesses, h)
		}
	}
	harnessSummary := "none found in PATH"
	if len(harnesses) > 0 {
		harnessSummary = strings.Join(harnesses, ", ")
	}
	cio.info(fmt.Sprintf("readiness: backend=%s · harnesses=%s", backend, harnessSummary))
}

func buildWorkerInstallArgs(instBin, pathEnv string, useRex, useTmux bool, pol session.Policy) ([]string, string) {
	workerArgs := []string{instBin, "agents", "worker"}
	if useTmux {
		workerArgs = append(workerArgs, "--use-tmux")
	} else if useRex {
		workerArgs = append(workerArgs, "--use-rex")
	}
	var backend string
	switch {
	case useTmux:
		backend = "tmux (forced)"
	case useRex:
		backend = "rex (forced)"
	case binExistsInPathEnv("rex", pathEnv):
		backend = "auto (agy=app, claude/codex=rex)"
	case binExistsInPathEnv("tmux", pathEnv):
		backend = "auto (agy=app, claude/codex=tmux)"
	default:
		backend = "auto (agy=app; install rex or tmux for claude/codex)"
	}
	if pol != "" {
		workerArgs = append(workerArgs, "--policy", string(pol))
	}
	return workerArgs, backend
}

func cmdAssistantWorkerInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant worker-install", flag.ContinueOnError)
	useRex := fs.Bool("use-rex", false, "force Rex for spawned sessions (runs agy CLI in Rex instead of Antigravity app)")
	useTmux := fs.Bool("use-tmux", false, "force tmux instead of Rex for spawned sessions")
	policyFlag := fs.String("policy", "", "fallback permission policy when job policy is unset (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet assistant worker-install [--use-rex | --use-tmux] [--policy auto|bypass|safe]")
	}
	if *useRex && *useTmux {
		return errors.New("--use-rex and --use-tmux cannot be combined")
	}
	var pol session.Policy
	if strings.TrimSpace(*policyFlag) != "" {
		pol, err = session.ParsePolicy(*policyFlag, "")
		if err != nil {
			return err
		}
	}
	if err := requireNotRoot("assistant worker-install"); err != nil {
		return err
	}
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return err
	}
	// Uninstall legacy slacker-worker LaunchAgent if present so only one worker polls on this Mac.
	_ = system.UninstallUserAgent(paths.SlackerWorkerLabel)

	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	workerArgs, backend := buildWorkerInstallArgs(instBin, pathEnv, *useRex, *useTmux, pol)
	if err := system.InstallUserAgent(system.AgentOpts{
		Label:     paths.AgentWorkerLabel,
		Args:      workerArgs,
		LogPath:   agentWorkerLogPath(),
		WorkDir:   home,
		KeepAlive: true,
	}); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("installed and started %s (logged-in user agent)", paths.AgentWorkerLabel))

	if api, aErr := client.ResolveAPI(""); aErr == nil {
		lhName := detectLighthouseDeviceName(api)
		connected, inDefault := waitForWorkerOnline(api, lhName)
		if connected {
			cio.info(fmt.Sprintf("lighthouse worker online (%s)", cmp.Or(lhName, "lighthouse")))
		} else {
			cio.info(fmt.Sprintf("worker LaunchAgent loaded; not polling yet (check %s)", agentWorkerLogPath()))
		}
		if inDefault {
			cio.info(fmt.Sprintf("note: %s is in agent default_devices; remove it if normal coding spawns should stay on laptops", lhName))
		} else {
			cio.info("isolated from agent default_devices (only explicit lighthouse spawns run here)")
		}
	}
	reportWorkerReadiness(cio, backend, pathEnv)
	return nil
}

func cmdAssistantWorkerUninstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant worker-uninstall", flag.ContinueOnError)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet assistant worker-uninstall")
	}
	if err := requireNotRoot("assistant worker-uninstall"); err != nil {
		return err
	}
	if err := system.UninstallUserAgent(paths.AgentWorkerLabel); err != nil {
		return err
	}
	_ = system.UninstallUserAgent(paths.SlackerWorkerLabel)
	cio.info("uninstalled " + paths.AgentWorkerLabel)
	return nil
}
