package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// Config returns a copy of the current assistant Config.
func (e *Engine) Config() Config {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.cfg
}

// ConfigView returns the safe non-secret ConfigView.
func (e *Engine) ConfigView() ConfigView {
	cfg := e.Config()
	return cfg.View(ResolveVaultRoot(cfg.VaultPath, e.vaultDir))
}

// Status returns combined config view and live queue counts.
func (e *Engine) Status() map[string]any {
	e.discordMu.RLock()
	discConnected := e.discordConnected
	e.discordMu.RUnlock()
	return map[string]any{
		"config":            e.ConfigView(),
		"summary":           e.store.Summary(),
		"discord_connected": discConnected,
		"inbox":             e.InboxStatus(),
		"active_runs":       e.ActiveRuns(),
	}
}

func isZeroNotificationsConfig(n NotificationsConfig) bool {
	return n.NotifyApprovals == nil && !n.Enabled && n.DiscordWebhookOPRef == "" &&
		len(n.DiscordChannelOPRefs) == 0 && n.FleetBaseURL == "" && n.MinPriority == ""
}

func isZeroDiscordConfig(d DiscordConfig) bool {
	return d.AllowApprovals == nil && d.MirrorWebTurns == nil && d.SilentWebMirrors == nil &&
		d.AutoSyncChannels == nil && !d.Enabled && !d.AutoApprove &&
		d.BotTokenOPRef == "" && d.AuthorizedUserID == "" && d.GuildID == "" &&
		d.CategoryName == "" && d.AsyncPingMinSeconds == 0 && len(d.Channels) == 0 && d.FleetBaseURL == ""
}

func isZeroSandboxConfig(s SandboxConfig) bool {
	return !s.Enabled && s.CodeMode == "" && s.CodeApprovalTimeoutSec == 0 &&
		s.RetentionDays == nil && s.MaxFileMB == 0 && s.MaxTimeoutSec == 0 &&
		!s.UntrustedAllowNetwork && s.PythonBin == "" && s.BunBin == ""
}

func isZeroHostAccessConfig(h HostAccessConfig) bool {
	return !h.Enabled && !h.AllowExec && !h.AutoAllowReadExec &&
		h.ExecTimeoutSec == 0 && len(h.AllowedReadCommands) == 0 && len(h.Paths) == 0
}

func isZeroLocalLLMConfig(l LocalLLMConfig) bool {
	return !l.Enabled && l.BaseURL == "" && l.Model == "" && l.KeepAlive == "" && l.NumCtx == 0
}

func isZeroEmbedConfig(e memory.EmbedConfig) bool {
	return !e.Enabled && e.Provider == "" && e.BaseURL == "" && e.Model == "" && e.APIKey == "" && e.KeepAlive == ""
}

func isZeroTranscribeConfig(t TranscribeConfig) bool {
	return !t.Enabled && t.Command == "" && t.ModelPath == "" && t.Language == "" && t.AutoTranscribe == nil && len(t.Vocabulary) == 0
}

func isZeroTTSConfig(t TTSConfig) bool {
	return t.Enabled == nil && t.Provider == "" && t.BaseURL == "" &&
		t.APIKey == "" && t.Model == "" && t.Voice == "" &&
		t.Speed == 0 && t.SayVoice == "" && t.MaxChars == 0
}

func isZeroEventProactiveConfig(p EventProactiveConfig) bool {
	return p.AgentNotifyStates == nil
}

func isZeroEventInboxConfig(in EventInboxConfig) bool {
	return !in.Enabled && in.SQSQueueURL == "" && in.AWSRegion == "" &&
		in.AWSAccessKeyOPRef == "" && in.AWSSecretKeyOPRef == "" &&
		in.PollWaitSeconds == 0 && len(in.Sources) == 0 && len(in.PullSources) == 0
}

func isZeroAlertingConfig(a AlertingConfig) bool {
	return a.SmartPingGate == nil && a.ReadReceiptGraceSeconds == nil && len(a.ChannelPolicies) == 0 &&
		a.DefaultPolicy.DiscordPing == "" && a.DefaultPolicy.ChannelNotify == "" &&
		a.DefaultPolicy.AllowQuietHoursBypass == nil && a.DefaultPolicy.MentionOnUrgent == nil &&
		a.DefaultPolicy.Notes == ""
}

func isZeroTriageSettleAndModelConfig(t EventTriageConfig) bool {
	return t.Enabled == nil && t.IngestAuditEvents == nil && len(t.SettleTiers) == 0 &&
		t.MaxPendingPackets == 0 && t.CompactionMode == "" && t.CompactMinEvents == 0 &&
		t.CompactMaxChars == 0 && t.CompactionModel == "" && t.Model == "" &&
		t.ResearchModel == "" && t.PriorContextDays == 0 && t.MaxDefers == 0
}

func isZeroTriageLifecycleConfig(t EventTriageConfig) bool {
	return t.RespectQuietHours == nil && t.TriageInstructions == "" && t.SuggestRules == nil &&
		len(t.FYIttlHoursByCategory) == 0 && t.BoardMaxItems == 0 && t.OverflowMode == "" &&
		t.ScheduledFlushEnabled == nil && t.ScheduledFlushTimes == nil &&
		len(t.WatchBackoffMinutes) == 0 && t.WatchMaxChecks == 0 &&
		t.DigestRetentionDays == 0 && t.BriefingRetentionDays == 0 && t.Grouping == nil
}

func isZeroEventTriageConfig(t EventTriageConfig) bool {
	return isZeroTriageSettleAndModelConfig(t) && isZeroTriageLifecycleConfig(t)
}

func isZeroEventsConfig(ev EventsConfig) bool {
	return ev.Enabled == nil && ev.QuietHoursStart == "" && ev.QuietHoursEnd == "" &&
		ev.Timezone == "" && ev.WaitingDwellMinutes == 0 && ev.EscalationCooldownMinutes == 0 &&
		len(ev.TrustRules) == 0 && len(ev.ChannelRoutes) == 0 &&
		isZeroEventTriageConfig(ev.Triage) &&
		isZeroEventProactiveConfig(ev.Proactive) && isZeroAlertingConfig(ev.Alerting) && isZeroEventInboxConfig(ev.Inbox)
}

func isZeroTopicsConfig(t TopicsConfig) bool {
	return t.AutoArchiveMinutes == nil && t.AutoArchiveProb == 0 && t.SmartContinueProb == 0
}

func isZeroLocationConfig(l LocationConfig) bool {
	return l.Precision == "" && l.ReverseGeocode == nil && l.TTLMinutes == 0 &&
		l.HomeLabel == "" && l.HomeLat == nil && l.HomeLng == nil &&
		len(l.HomeAirports) == 0 && l.DefaultTimezone == ""
}

func isZeroHITLPolicyConfig(h HITLPolicyConfig) bool {
	return h.DefaultGrantDuration == "" &&
		len(h.DefaultPolicy.Domains) == 0 && len(h.DefaultPolicy.Risks) == 0 && h.DefaultPolicy.Notes == "" &&
		len(h.ChannelPolicies) == 0 &&
		isZeroHITLScorecardConfig(h.Scorecard)
}

func mergePreservedConfig(cur, next Config, clearAPIKey bool) Config {
	if !clearAPIKey && strings.TrimSpace(next.APIKey) == "" && strings.TrimSpace(next.APIKeyOPRef) == "" {
		next.APIKey = cur.APIKey
		next.APIKeyOPRef = cur.APIKeyOPRef
	}
	if next.Credentials == nil {
		next.Credentials = append([]CredentialPolicy(nil), cur.Credentials...)
	}
	if next.MCPServers == nil {
		next.MCPServers = append([]MCPServerConfig(nil), cur.MCPServers...)
	} else {
		next.MCPServers = preserveMaskedMCPEnv(cur.MCPServers, next.MCPServers)
	}
	if next.ObserverThresholdTokens <= 0 && cur.ObserverThresholdTokens > 0 {
		next.ObserverThresholdTokens = cur.ObserverThresholdTokens
	}
	if next.ReflectorThresholdBytes <= 0 && cur.ReflectorThresholdBytes > 0 {
		next.ReflectorThresholdBytes = cur.ReflectorThresholdBytes
	}
	mergeOptionalSubconfigs(cur, &next)
	return NormalizeConfig(next)
}

func mergeOptionalSubconfigs(cur Config, next *Config) {
	if isZeroNotificationsConfig(next.Notifications) {
		next.Notifications = cur.Notifications
	}
	if next.Routing == (RoutingConfig{}) {
		next.Routing = cur.Routing
	}
	if isZeroTopicsConfig(next.Topics) {
		next.Topics = cur.Topics
	}
	if isZeroEventsConfig(next.Events) {
		next.Events = cur.Events
	} else {
		if isZeroEventTriageConfig(next.Events.Triage) {
			next.Events.Triage = cur.Events.Triage
		}
		if isZeroEventProactiveConfig(next.Events.Proactive) {
			next.Events.Proactive = cur.Events.Proactive
		}
		if isZeroEventInboxConfig(next.Events.Inbox) {
			next.Events.Inbox = cur.Events.Inbox
		}
	}
	if isZeroLocalLLMConfig(next.LocalLLM) {
		next.LocalLLM = cur.LocalLLM
	}
	if isZeroEmbedConfig(next.Embeddings) {
		next.Embeddings = cur.Embeddings
	} else if cur.Embeddings.APIKey != "" && (next.Embeddings.APIKey == "" || next.Embeddings.APIKey == maskSecret(cur.Embeddings.APIKey)) {
		next.Embeddings.APIKey = cur.Embeddings.APIKey
	}
	mergeAudioSubconfigs(cur, next)
	if isZeroSandboxConfig(next.Sandbox) {
		next.Sandbox = cur.Sandbox
	}
	if isZeroHostAccessConfig(next.HostAccess) {
		next.HostAccess = cur.HostAccess
	}
	if isZeroDiscordConfig(next.Discord) {
		next.Discord = cur.Discord
	}
	if isZeroLocationConfig(next.Location) {
		next.Location = cur.Location
	}
	if isZeroHITLPolicyConfig(next.HITL) {
		next.HITL = cur.HITL
	}
}

func mergeAudioSubconfigs(cur Config, next *Config) {
	if isZeroTranscribeConfig(next.Transcribe) {
		next.Transcribe = cur.Transcribe
	} else if len(next.Transcribe.Vocabulary) == 0 && len(cur.Transcribe.Vocabulary) > 0 {
		next.Transcribe.Vocabulary = append([]string(nil), cur.Transcribe.Vocabulary...)
	}
	if isZeroTTSConfig(next.TTS) {
		next.TTS = cur.TTS
	} else if cur.TTS.APIKey != "" && (next.TTS.APIKey == "" || next.TTS.APIKey == maskSecret(cur.TTS.APIKey)) {
		next.TTS.APIKey = cur.TTS.APIKey
	}
}

func preserveMaskedMCPEnv(prev, next []MCPServerConfig) []MCPServerConfig {
	prevByName := make(map[string]MCPServerConfig, len(prev))
	for _, s := range prev {
		prevByName[s.Name] = s
	}
	out := make([]MCPServerConfig, 0, len(next))
	for _, srv := range next {
		ps, ok := prevByName[srv.Name]
		if ok && len(srv.Env) > 0 && len(ps.Env) > 0 {
			restored := make(map[string]string, len(srv.Env))
			for k, v := range srv.Env {
				if oldVal, exists := ps.Env[k]; exists && v == maskSecret(oldVal) {
					restored[k] = oldVal
				} else {
					restored[k] = v
				}
			}
			srv.Env = restored
		}
		if ok && len(srv.Headers) > 0 && len(ps.Headers) > 0 {
			restoredH := make(map[string]string, len(srv.Headers))
			for k, v := range srv.Headers {
				if oldVal, exists := ps.Headers[k]; exists && v == maskSecret(oldVal) {
					restoredH[k] = oldVal
				} else {
					restoredH[k] = v
				}
			}
			srv.Headers = restoredH
		}
		if ok && srv.OAuth != nil && ps.OAuth != nil && srv.OAuth.ClientSecret != "" && srv.OAuth.ClientSecret == maskSecret(ps.OAuth.ClientSecret) {
			cp := copyMCPOAuthConfig(srv.OAuth)
			cp.ClientSecret = ps.OAuth.ClientSecret
			srv.OAuth = cp
		}
		out = append(out, srv)
	}
	return out
}

// UpdateConfig validates, saves, and applies new assistant configuration.
func (e *Engine) UpdateConfig(next Config, clearAPIKey bool) (ConfigView, error) {
	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()
	return e.updateConfigLocked(next, clearAPIKey)
}

func (e *Engine) updateConfigLocked(next Config, clearAPIKey bool) (ConfigView, error) {
	next = mergePreservedConfig(e.Config(), next, clearAPIKey)
	if err := ValidateCodeMode(next.Sandbox.CodeMode); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateHostAccessConfig(next.HostAccess, e.stateRoot); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateLocalLLMConfig(next.LocalLLM); err != nil {
		return ConfigView{}, err
	}
	if next.Embeddings.Enabled {
		if _, err := memory.NormalizeEmbedConfig(next.Embeddings, memory.EmbedConfig{}); err != nil {
			return ConfigView{}, newErr(err.Error(), http.StatusBadRequest)
		}
	}
	if err := ValidateDiscordConfig(next.Discord); err != nil {
		return ConfigView{}, err
	}
	for _, srv := range next.MCPServers {
		if err := ValidateMCPServerConfig(srv, false); err != nil {
			return ConfigView{}, err
		}
	}
	if err := validateVaultMountPath(next.VaultPath, "vault_path"); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateEventsConfig(next.Events); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateLocationConfig(next.Location); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateTTSConfig(next.TTS); err != nil {
		return ConfigView{}, err
	}
	if err := ValidateHITLPolicyConfig(next.HITL); err != nil {
		return ConfigView{}, err
	}
	vaultRoot := ResolveVaultRoot(next.VaultPath, e.vaultDir)
	if _, err := OpenVault(vaultRoot); err != nil {
		return ConfigView{}, err
	}
	if err := SaveConfig(e.configPath, next); err != nil {
		return ConfigView{}, err
	}
	e.cfgMu.Lock()
	e.cfg = next
	e.cachedKey = ""
	e.cachedRef = ""
	e.cfgMu.Unlock()
	if e.mcp != nil {
		e.mcp.Reload(e.effectiveMCPServersForConfig(next))
	}
	e.notifyDiscordReload()
	e.notifyInboxReload()
	e.notify()
	e.NotifyCatalogChanged()
	view := next.View(vaultRoot)
	e.publishEvent(StreamEvent{
		Type: "config_updated",
		Data: map[string]any{
			"auto_approve":         view.AutoApprove,
			"discord_auto_approve": view.Discord.AutoApprove,
		},
	})
	return view, nil
}

// SetAutoApprove updates global and/or Discord HITL bypass flags without reloading the Discord Gateway socket.
func (e *Engine) SetAutoApprove(global, discord *bool) (ConfigView, error) {
	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()

	e.cfgMu.RLock()
	next := e.cfg
	e.cfgMu.RUnlock()
	if global != nil {
		next.AutoApprove = *global
	}
	if discord != nil {
		next.Discord.AutoApprove = *discord
	}
	next = NormalizeConfig(next)
	if err := SaveConfig(e.configPath, next); err != nil {
		return ConfigView{}, err
	}
	e.cfgMu.Lock()
	e.cfg = next
	e.cfgMu.Unlock()

	view := next.View(ResolveVaultRoot(next.VaultPath, e.vaultDir))
	e.publishEvent(StreamEvent{
		Type: "config_updated",
		Data: map[string]any{
			"auto_approve":         view.AutoApprove,
			"discord_auto_approve": view.Discord.AutoApprove,
		},
	})
	return view, nil
}

func (e *Engine) persistDiscordMapping(guildID string, channels map[string]string) error {
	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()

	e.cfgMu.RLock()
	next := e.cfg
	e.cfgMu.RUnlock()
	if guildID != "" {
		next.Discord.GuildID = guildID
	}
	next.Discord.Channels = maps.Clone(channels)
	next = NormalizeConfig(next)
	if err := SaveConfig(e.configPath, next); err != nil {
		return err
	}
	e.cfgMu.Lock()
	e.cfg = next
	e.cfgMu.Unlock()
	return nil
}

func (e *Engine) removeDeletedChannelConfig(id string) bool {
	cleanID := normalizeChannelIDValue(id)
	if cleanID == "" {
		return false
	}
	e.configWriteMu.Lock()
	defer e.configWriteMu.Unlock()

	e.cfgMu.RLock()
	if e.cfg.Discord.Channels == nil || e.cfg.Discord.Channels[cleanID] == "" {
		e.cfgMu.RUnlock()
		return false
	}
	next := e.cfg
	next.Discord.Channels = maps.Clone(e.cfg.Discord.Channels)
	e.cfgMu.RUnlock()
	delete(next.Discord.Channels, cleanID)
	next = NormalizeConfig(next)
	if err := SaveConfig(e.configPath, next); err != nil {
		return false
	}
	e.cfgMu.Lock()
	e.cfg = next
	e.cfgMu.Unlock()
	return true
}

// SaveOPServiceAccountToken persists or clears the 1Password service account token on disk (0600).
func (e *Engine) SaveOPServiceAccountToken(token string) error {
	if err := SaveOPToken(e.opTokenPath, token); err != nil {
		return err
	}
	e.cfgMu.Lock()
	e.cachedKey = ""
	e.cachedRef = ""
	e.opVaults = nil
	e.opVaultsAt = time.Time{}
	e.cfgMu.Unlock()
	return nil
}

func (e *Engine) listOPVaultsCached(ctx context.Context) ([]OPVaultMeta, error) {
	e.cfgMu.RLock()
	cached := e.opVaults
	at := e.opVaultsAt
	e.cfgMu.RUnlock()
	if len(cached) > 0 && time.Since(at) < 5*time.Minute {
		return cached, nil
	}
	lister := e.Probes.ListVaults
	if lister == nil {
		lister = ListOPVaults
	}
	vaults, err := lister(ctx, e.opTokenPath)
	if err != nil {
		return nil, err
	}
	e.cfgMu.Lock()
	e.opVaults = vaults
	e.opVaultsAt = time.Now()
	e.cfgMu.Unlock()
	return vaults, nil
}

func (e *Engine) resolveRuntimeConfig(ctx context.Context) (Config, error) {
	e.cfgMu.RLock()
	cfg := e.cfg
	cachedKey := e.cachedKey
	cachedRef := e.cachedRef
	cachedAt := e.cachedAt
	e.cfgMu.RUnlock()

	if strings.TrimSpace(cfg.APIKey) != "" || strings.TrimSpace(cfg.APIKeyOPRef) == "" {
		return cfg, nil
	}
	if cachedKey != "" && cachedRef == cfg.APIKeyOPRef && time.Since(cachedAt) < 5*time.Minute {
		cfg.APIKey = cachedKey
		return cfg, nil
	}
	reader := e.getOPReader()
	if reader == nil {
		reader = defaultOPReader
	}
	secret, err := reader(ctx, cfg.APIKeyOPRef)
	if err != nil {
		return cfg, err
	}
	e.cfgMu.Lock()
	e.cachedKey = secret
	e.cachedRef = cfg.APIKeyOPRef
	e.cachedAt = time.Now()
	e.cfgMu.Unlock()
	cfg.APIKey = secret
	return cfg, nil
}

func (e *Engine) getOPReader() OPReaderFunc {
	e.opMu.RLock()
	fn := e.opReader
	e.opMu.RUnlock()
	return fn
}

func (e *Engine) listOPItems(ctx context.Context, vault string) ([]OPItemMeta, error) {
	e.opMu.RLock()
	fn := e.opClient.ListItems
	e.opMu.RUnlock()
	if fn != nil {
		return fn(ctx, vault)
	}
	return ListOPItems(ctx, e.opTokenPath, vault)
}

func (e *Engine) getOPItemMeta(ctx context.Context, item, vault string) (OPItemDetailMeta, error) {
	e.opMu.RLock()
	fn := e.opClient.GetItemMeta
	e.opMu.RUnlock()
	if fn != nil {
		return fn(ctx, item, vault)
	}
	return GetOPItemMeta(ctx, e.opTokenPath, item, vault)
}

func (e *Engine) storeOPItem(ctx context.Context, vault, title, category, itemURL string, fields map[string]string) (OPItemDetailMeta, error) {
	e.opMu.RLock()
	fn := e.opClient.StoreItem
	e.opMu.RUnlock()
	if fn != nil {
		return fn(ctx, vault, title, category, itemURL, fields)
	}
	return StoreOPItem(ctx, e.opTokenPath, vault, title, category, itemURL, fields)
}

func (e *Engine) findMCPServer(name string) (MCPServerConfig, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" {
		return MCPServerConfig{}, newErr("MCP server name is required", http.StatusBadRequest)
	}
	for _, srv := range e.EffectiveMCPServers() {
		if strings.EqualFold(srv.Name, clean) {
			return NormalizeMCPServerConfig(srv), nil
		}
	}
	return MCPServerConfig{}, newErr(fmt.Sprintf("MCP server %q not found", clean), http.StatusNotFound)
}

// ListMCPStatuses returns redacted MCP server configs alongside live connection/OAuth status.
func (e *Engine) ListMCPStatuses(ctx context.Context) ([]MCPServerConfig, []MCPServerStatus) {
	servers := e.EffectiveMCPServers()
	var statuses []MCPServerStatus
	if e.mcp != nil {
		statuses = e.mcp.ListServerStatuses(ctx, servers)
	}
	return redactMCPServers(servers), statuses
}

// StartMCPOAuth initiates an OAuth 2.0/2.1 PKCE authorization flow for a configured HTTP MCP server.
func (e *Engine) StartMCPOAuth(ctx context.Context, serverName, redirectURI string) (MCPOAuthStartResult, error) {
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return MCPOAuthStartResult{}, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	srv, err := e.findMCPServer(serverName)
	if err != nil {
		return MCPOAuthStartResult{}, err
	}
	return e.mcp.OAuth().StartAuth(ctx, srv, e.getOPReader(), redirectURI)
}

// CompleteMCPOAuth exchanges an authorization code for OAuth tokens and tests the MCP server handshake.
func (e *Engine) CompleteMCPOAuth(ctx context.Context, serverName, state, code string) (MCPOAuthCompleteResult, error) {
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return MCPOAuthCompleteResult{}, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	srv, err := e.findMCPServer(serverName)
	if err != nil {
		return MCPOAuthCompleteResult{}, err
	}
	tok, err := e.mcp.OAuth().ExchangeCode(ctx, srv, e.getOPReader(), state, code)
	if err != nil {
		return MCPOAuthCompleteResult{}, err
	}
	e.mcp.ResetServer(srv.Name)
	res := MCPOAuthCompleteResult{
		ServerName: srv.Name,
		Authorized: true,
		Scope:      tok.Scope,
		ExpiresAt:  tok.ExpiresAt,
	}
	if e.deps != nil {
		_, _, _ = e.deps.PublishEvent(events.Event{
			Type:      "mcp.oauth",
			Severity:  "info",
			Source:    "assistant",
			Subject:   srv.Name,
			DedupeKey: fmt.Sprintf("mcp-oauth:%s:%d", srv.Name, time.Now().UTC().Unix()),
			Title:     fmt.Sprintf("MCP OAuth connected: %s", srv.Name),
			Summary:   fmt.Sprintf("Authorized OAuth tokens for MCP server %q (scope: %s).", srv.Name, cmp.Or(tok.Scope, "default")),
			Payload: map[string]any{
				"server":     srv.Name,
				"scope":      tok.Scope,
				"expires_at": tok.ExpiresAt,
			},
		})
	}
	if srv.Enabled {
		tCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		tools, tErr := e.mcp.TestServer(tCtx, srv)
		if tErr != nil {
			res.TestError = tErr.Error()
		} else {
			res.ToolCount = len(tools)
			res.Tools = make([]string, 0, len(tools))
			for _, t := range tools {
				res.Tools = append(res.Tools, t.RemoteName)
			}
		}
	}
	return res, nil
}

// CompleteMCPOAuthByState completes an OAuth callback using only state and code.
func (e *Engine) CompleteMCPOAuthByState(ctx context.Context, state, code string) (MCPOAuthCompleteResult, error) {
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return MCPOAuthCompleteResult{}, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	srvName, err := e.mcp.OAuth().LookupPendingServer(state)
	if err != nil {
		return MCPOAuthCompleteResult{}, err
	}
	return e.CompleteMCPOAuth(ctx, srvName, state, code)
}

// RevokeMCPOAuth clears stored OAuth tokens and closes any cached connection for serverName.
func (e *Engine) RevokeMCPOAuth(serverName string) error {
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return nil
	}
	clean := strings.ToLower(strings.TrimSpace(serverName))
	if err := e.mcp.OAuth().Revoke(clean); err != nil {
		return err
	}
	e.mcp.ResetServer(clean)
	return nil
}

// RestartMCPServer closes any active connection/process for serverName, reconnects, and re-discovers its tools.
func (e *Engine) RestartMCPServer(ctx context.Context, serverName string) (MCPRestartResult, error) {
	if e.mcp == nil {
		return MCPRestartResult{}, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	srv, err := e.findMCPServer(serverName)
	if err != nil {
		return MCPRestartResult{}, err
	}
	if !srv.Enabled {
		return MCPRestartResult{}, newErr(fmt.Sprintf("MCP server %q is disabled", srv.Name), http.StatusBadRequest)
	}
	if srv.OAuth != nil && srv.OAuth.Enabled && e.mcp.OAuth() != nil && !e.mcp.OAuth().TokenStatus(srv.Name).Authorized && srv.OAuth.RefreshTokenOPRef == "" {
		e.mcp.ResetServer(srv.Name)
		return MCPRestartResult{
			Name:      srv.Name,
			Transport: srv.Transport,
			LoadMode:  NormalizeMCPLoadMode(srv.LoadMode),
			Status:    "oauth_required",
			NextStep:  fmt.Sprintf("Use the in-chat Connect OAuth card, click Connect OAuth in Settings, or run 'fleet assistant mcp-auth %s' on your Mac.", srv.Name),
		}, nil
	}
	rCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		rCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	res, err := e.mcp.RestartServer(rCtx, srv.Name)
	if err != nil {
		return res, newErr(err.Error(), http.StatusBadGateway)
	}
	if e.deps != nil {
		_, _, _ = e.deps.PublishEvent(events.Event{
			Type:      "mcp.restarted",
			Severity:  "info",
			Source:    "assistant",
			Subject:   srv.Name,
			DedupeKey: fmt.Sprintf("mcp-restart:%s:%d", srv.Name, time.Now().UTC().UnixNano()),
			Title:     fmt.Sprintf("MCP restarted: %s", srv.Name),
			Summary:   fmt.Sprintf("Restarted MCP server %q (%d tool(s) ready, +%d/-%d).", srv.Name, res.ToolCount, len(res.AddedTools), len(res.RemovedTools)),
			Payload: map[string]any{
				"server":              srv.Name,
				"tool_count":          res.ToolCount,
				"previous_tool_count": res.PreviousToolCount,
				"added_tools":         res.AddedTools,
				"removed_tools":       res.RemovedTools,
			},
		})
	}
	return res, nil
}

// TestConnection verifies OpenRouter connectivity and model response.
func (e *Engine) TestConnection(ctx context.Context) error {
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return err
	}
	tCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "probe",
		Module: "probes",
		Stream: "probes.test_connection",
	})
	_, err = e.llm.CompleteText(tCtx, cfg, cfg.Models.Fast, "Reply with OK.", "ping", 256)
	return err
}

func (e *Engine) skillRegistry() *SkillRegistry {
	if e != nil && e.Probes.SkillRegistry != nil {
		return e.Probes.SkillRegistry
	}
	return NewSkillRegistry()
}

// SearchSkills searches the configured skills registry (skills.sh) for matching playbooks.
func (e *Engine) SearchSkills(ctx context.Context, query string, limit int) ([]SkillSearchResult, error) {
	return e.skillRegistry().Search(ctx, query, limit)
}

// FetchSkill fetches and validates a remote skill bundle without writing it to the vault.
func (e *Engine) FetchSkill(ctx context.Context, source, skill, ref, slug string) (*FetchedSkillBundle, error) {
	return e.skillRegistry().Fetch(ctx, source, skill, ref, slug)
}

// InstallSkill fetches a remote skill bundle and saves it into _skills/<slug>/ in the primary vault.
func (e *Engine) InstallSkill(ctx context.Context, source, skill, ref, slug string, overwrite bool) (Skill, *FetchedSkillBundle, error) {
	bundle, err := e.FetchSkill(ctx, source, skill, ref, slug)
	if err != nil {
		return Skill{}, nil, err
	}
	v, err := e.vault()
	if err != nil {
		return Skill{}, nil, err
	}
	if !overwrite {
		if _, gErr := v.GetSkill(bundle.Slug); gErr == nil {
			return Skill{}, nil, newErr(fmt.Sprintf("skill %q already exists; set overwrite=true to update", bundle.Slug), http.StatusConflict)
		}
	}
	sk, err := v.SaveSkillBundle(bundle.Slug, bundle.Content, bundle.ExtraFiles, &bundle.Provenance)
	if err != nil {
		return Skill{}, nil, err
	}
	v.MaybeGitCommitContext(ctx, e.Config().GitAutoCommit, "assistant: install skill "+sk.Name)
	return sk, bundle, nil
}

// ResetSandbox clears the channel workspace directory and optionally clears /work/out.
func (e *Engine) ResetSandbox(ctx context.Context, channelID string, clearOutput bool) error {
	if e.sandbox == nil {
		return newErr("sandbox unavailable", http.StatusServiceUnavailable)
	}
	if err := e.sandbox.Reset(ctx, channelID, clearOutput); err != nil {
		return err
	}
	if clearOutput {
		_ = e.store.DeleteSandboxFileMetaByPrefix(channelID, "out/")
	}
	return nil
}
