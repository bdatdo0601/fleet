package assistant

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
)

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

func normalizeCompactionConfig(c CompactionConfig) CompactionConfig {
	if c.SoftCompactRatio <= 0 || c.SoftCompactRatio >= 1 {
		c.SoftCompactRatio = DefaultSoftCompactRatio
	}
	if c.HardCompactRatio <= 0 || c.HardCompactRatio >= 1 {
		c.HardCompactRatio = DefaultHardCompactRatio
	}
	if c.SoftCompactRatio >= c.HardCompactRatio {
		c.SoftCompactRatio = max(0.30, c.HardCompactRatio-0.15)
	}
	if c.MinVerbatimTailMsgs <= 0 {
		c.MinVerbatimTailMsgs = DefaultMinVerbatimTailMsgs
	} else {
		c.MinVerbatimTailMsgs = min(max(c.MinVerbatimTailMsgs, 2), 40)
	}
	if c.ProactiveTailMsgs <= 0 {
		c.ProactiveTailMsgs = DefaultProactiveTailMsgs
	} else {
		c.ProactiveTailMsgs = max(c.ProactiveTailMsgs, c.MinVerbatimTailMsgs+2)
	}
	return c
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

// normalizeBackgroundMaxToolRounds maps unset or non-positive values to the default and clamps the rest.
func normalizeBackgroundMaxToolRounds(rounds int) int {
	if rounds <= 0 {
		return DefaultBackgroundMaxToolRounds
	}
	return min(max(rounds, MinBackgroundMaxToolRounds), MaxBackgroundMaxToolRounds)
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
	if len(cfg.AutoWriteDirs) == 0 {
		cfg.AutoWriteDirs = append([]string(nil), def.AutoWriteDirs...)
	}
	if cfg.ObserverIdleMinutes < 0 {
		cfg.ObserverIdleMinutes = 0
	}
	cfg.BackgroundMaxToolRounds = normalizeBackgroundMaxToolRounds(cfg.BackgroundMaxToolRounds)
	if cfg.WidgetActionTTLMinutes != nil {
		clamped := min(max(*cfg.WidgetActionTTLMinutes, 0), MaxWidgetActionTTLMinutes)
		cfg.WidgetActionTTLMinutes = &clamped
	}
	cfg.Models.DefaultChat = upgradeLegacyModel(cfg.Models.DefaultChat, def.Models.DefaultChat)
	cfg.Models.Fast = upgradeLegacyModel(cfg.Models.Fast, def.Models.Fast)
	cfg.Models.Frontier = upgradeLegacyModel(cfg.Models.Frontier, def.Models.Frontier)
	cfg.Models.Decision = upgradeLegacyModel(cfg.Models.Decision, def.Models.Decision)
	if cfg.ZDR && strings.Contains(strings.ToLower(cfg.BaseURL), "openrouter.ai") && cfg.Models.Decision == "google/gemini-decision-1" {
		cfg.Models.Decision = DefaultDecisionModel
	}
	cfg.Models.Extraction = upgradeLegacyModel(cfg.Models.Extraction, def.Models.Extraction)
	cfg.Models.Observer = upgradeLegacyModel(cfg.Models.Observer, def.Models.Observer)
	cfg.Models.Reflector = upgradeLegacyModel(cfg.Models.Reflector, def.Models.Reflector)
	if strings.TrimSpace(cfg.Models.UI) != "" {
		cfg.Models.UI = upgradeLegacyModel(cfg.Models.UI, "")
	} else {
		cfg.Models.UI = ""
	}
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
	cfg.Compaction = normalizeCompactionConfig(cfg.Compaction)
	cfg.Topics = normalizeTopicsConfig(cfg.Topics)
	cfg.Events = normalizeEventsConfig(cfg.Events)
	cfg.MCPServers = normalizeMCPServers(cfg.MCPServers)
	cfg.Notifications = normalizeNotificationsConfig(cfg.Notifications)
	cfg.Discord = normalizeDiscordConfig(cfg.Discord)
	cfg.Sandbox = normalizeSandboxConfig(cfg.Sandbox)
	cfg.HostAccess = normalizeHostAccessConfig(cfg.HostAccess)
	cfg.Location = normalizeLocationConfig(cfg.Location)
	cfg.HITL = normalizeHITLPolicyConfig(cfg.HITL)
	return cfg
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
