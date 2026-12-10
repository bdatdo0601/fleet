package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// DoctorCheck describes one verification step in DoctorReport.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail, skip
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// DoctorReport summarizes lighthouse readiness across OpenRouter, Vault, Obsidian Sync, 1Password, and MCP.
type DoctorReport struct {
	OK        bool          `json:"ok"`
	CheckedAt string        `json:"checked_at"`
	Checks    []DoctorCheck `json:"checks"`
}

// DoctorProbes allows tests to override local OS/binary checks.
type DoctorProbes struct {
	FindOB                func() string
	OBRunning             func() bool
	OBRunningFor          func(name, vaultPath string) bool
	CheckOP               func(context.Context, string) (string, bool, string, error)
	ListVaults            func(context.Context, string) ([]OPVaultMeta, error)
	SandboxProbe          func(context.Context, SandboxConfig) DoctorCheck
	HostAccessProbe       func(context.Context, HostAccessConfig) DoctorCheck
	LocalLLMProbe         func(context.Context, LocalLLMConfig) DoctorCheck
	EmbeddingsProbe       func(context.Context, memory.EmbedConfig) DoctorCheck
	TranscribeProbe       func(TranscribeConfig) DoctorCheck
	LighthouseWorkerProbe func(context.Context) DoctorCheck
	ReverseGeocode        func(context.Context, float64, float64) (string, error)
	SkillRegistry         *SkillRegistry
}

// FindOBBinary locates `ob` (obsidian-headless) across PATH, Homebrew, npm/nvm/fnm/volta/mise/pnpm, and login shell PATH.
func FindOBBinary() string {
	home, _ := os.UserHomeDir()
	return FindOBBinaryCtx(context.Background(), home)
}

// FindOBBinaryCtx locates `ob` (obsidian-headless) checking standard paths and nvm/npm/volta/mise/login-shell dirs under home.
func FindOBBinaryCtx(ctx context.Context, home string) string {
	if p, err := exec.LookPath("ob"); err == nil {
		return p
	}
	cands := []string{"/opt/homebrew/bin/ob", "/usr/local/bin/ob"}
	if home = strings.TrimSpace(home); home != "" {
		cands = append(cands,
			filepath.Join(home, ".volta", "bin", "ob"),
			filepath.Join(home, ".local", "share", "mise", "shims", "ob"),
			filepath.Join(home, ".asdf", "shims", "ob"),
			filepath.Join(home, "Library", "pnpm", "ob"),
			filepath.Join(home, ".npm-global", "bin", "ob"),
			filepath.Join(home, ".local", "bin", "ob"),
		)
		for _, glob := range []string{
			filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "ob"),
			filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin", "ob"),
		} {
			if matches, gErr := filepath.Glob(glob); gErr == nil && len(matches) > 0 {
				sort.Strings(matches)
				cands = append(cands, matches[len(matches)-1])
			}
		}
		if shellPath, pErr := paths.LoginShellPath(ctx, "", home, ""); pErr == nil && shellPath != "" {
			for dir := range strings.SplitSeq(shellPath, string(os.PathListSeparator)) {
				if dir != "" {
					cands = append(cands, filepath.Join(dir, "ob"))
				}
			}
		}
	}
	for _, cand := range cands {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// DefaultOBRunningFor reports whether obsidian-headless sync is running for the named vault.
func DefaultOBRunningFor(name, vaultPath string) bool {
	label := paths.ObsidianSyncLabelFor(name)
	if exec.Command("launchctl", "print", "system/"+label).Run() == nil ||
		exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)).Run() == nil {
		return true
	}
	if name == "" || name == PrimaryVaultName {
		if exec.Command("pgrep", "-f", "ob sync").Run() == nil {
			return true
		}
		return exec.Command("pgrep", "-f", "obsidian-headless").Run() == nil
	}
	return vaultPath != "" && exec.Command("pgrep", "-f", vaultPath).Run() == nil
}

// CheckOP verifies 1Password CLI availability, token presence, and authentication health.
func (e *Engine) CheckOP(ctx context.Context) DoctorCheck {
	return e.checkOPDoctor(ctx, e.Config())
}

// Doctor verifies all assistant subsystems on the lighthouse and returns actionable hints.
func (e *Engine) Doctor(ctx context.Context) DoctorReport {
	cfg := e.Config()
	view := e.ConfigView()

	checks := []DoctorCheck{
		checkConfigDoctor(cfg, view),
	}
	opCheck := e.checkOPDoctor(ctx, cfg)
	rtCfg, rtErr := e.resolveRuntimeConfig(ctx)
	checks = append(checks, e.checkOpenRouterDoctor(ctx, cfg, rtCfg, rtErr))
	checks = append(checks, e.checkLocalLLMDoctor(ctx, cfg))
	checks = append(checks, e.checkEmbeddingsDoctor(ctx, cfg))
	checks = append(checks, e.checkDecisionsDoctor(ctx, rtCfg, rtErr))
	checks = append(checks, e.checkVaultDoctor(view.EffectiveVaultPath))
	checks = append(checks, e.checkObsidianSyncForDoctor("", view.EffectiveVaultPath))
	for _, m := range cfg.ExtraVaults {
		resolved := ResolveVaultRoot(m.Path, "")
		checks = append(checks, checkExtraVaultDoctor(m, resolved))
		checks = append(checks, e.checkObsidianSyncForDoctor(m.Name, resolved))
	}
	checks = append(checks, opCheck)
	checks = append(checks, e.checkMCPDoctor(ctx, cfg))
	checks = append(checks, e.checkNotificationsDoctor(ctx, cfg))
	checks = append(checks, e.checkDiscordBotDoctor(ctx, cfg))
	checks = append(checks, e.checkSandboxDoctor(ctx, cfg))
	checks = append(checks, e.checkHostAccessDoctor(ctx, cfg))
	checks = append(checks, e.checkTranscribeDoctor(cfg))
	checks = append(checks, e.checkInboxDoctor(ctx, cfg))
	checks = append(checks, e.checkLighthouseWorkerDoctor(ctx))

	ok := true
	for _, c := range checks {
		if c.Status == "fail" {
			ok = false
			break
		}
	}
	return DoctorReport{
		OK:        ok,
		CheckedAt: time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		Checks:    checks,
	}
}

func checkConfigDoctor(cfg Config, view ConfigView) DoctorCheck {
	if !view.Configured {
		return DoctorCheck{
			Name:   "config",
			Status: "fail",
			Detail: "No OpenRouter API key or api_key_op_ref configured",
			Hint:   "Run `fleet assistant setup --op-ref \"op://Vault/OpenRouter/credential\"` or `--api-key-op-ref ...`",
		}
	}
	authMode := "stored api_key"
	if cfg.APIKey == "" && cfg.APIKeyOPRef != "" {
		authMode = "1Password ref (" + cfg.APIKeyOPRef + ")"
	}
	return DoctorCheck{
		Name:   "config",
		Status: "ok",
		Detail: fmt.Sprintf("enabled=%v, zdr=%v, auto_approve=%v, auth=%s, model=%s", cfg.Enabled, cfg.ZDR, cfg.AutoApprove, authMode, cfg.Models.DefaultChat),
	}
}

func (e *Engine) checkOpenRouterDoctor(ctx context.Context, rawCfg, rtCfg Config, rtErr error) DoctorCheck {
	if rawCfg.APIKey == "" && rawCfg.APIKeyOPRef == "" {
		return DoctorCheck{Name: "openrouter", Status: "skip", Detail: "Skipped (not configured)"}
	}
	if rtErr != nil {
		return DoctorCheck{
			Name:   "openrouter",
			Status: "fail",
			Detail: "Failed to resolve api_key_op_ref: " + rtErr.Error(),
			Hint:   "Check 1Password Service Account token (`fleet assistant op-setup`)",
		}
	}
	probeCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "probe",
		Module: "probes",
		Stream: "probes.doctor_chat",
	})
	if _, err := e.llm.CompleteText(probeCtx, rtCfg, rtCfg.Models.Fast, "Reply with OK.", "ping", 256); err != nil {
		return DoctorCheck{
			Name:   "openrouter",
			Status: "fail",
			Detail: err.Error(),
			Hint:   "Verify OpenRouter key, balance, and ZDR availability for " + rtCfg.Models.Fast,
		}
	}
	return DoctorCheck{
		Name:   "openrouter",
		Status: "ok",
		Detail: fmt.Sprintf("Connected (%s, fast=%s, zdr=%v)", rtCfg.BaseURL, rtCfg.Models.Fast, rtCfg.ZDR),
	}
}

func (e *Engine) checkDecisionsDoctor(ctx context.Context, rtCfg Config, rtErr error) DoctorCheck {
	if rtErr != nil || strings.TrimSpace(rtCfg.APIKey) == "" {
		return DoctorCheck{Name: "decisions", Status: "skip", Detail: "Skipped (OpenRouter not ready)"}
	}
	if strings.TrimSpace(rtCfg.Models.Decision) == "" {
		return DoctorCheck{Name: "decisions", Status: "skip", Detail: "No decision model configured"}
	}
	probeCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "probe",
		Module: "probes",
		Stream: "probes.doctor_decision",
	})
	ans, err := e.llm.Decide(probeCtx, rtCfg, "ping", []DecisionQuestion{{
		ID:           "tier",
		Type:         "choice",
		Instructions: "Choose the model tier needed for this request.",
		Criteria: map[string]string{
			"fast":     "Simple ping, greeting, or quick lookup",
			"balanced": "Standard assistant turn or tool call",
		},
	}})
	if err != nil {
		hint := "Verify OpenRouter Decisions API access or update models.decision in Settings"
		if rtCfg.ZDR && strings.Contains(strings.ToLower(err.Error()), "zero data retention") {
			hint = fmt.Sprintf("Model %s has no ZDR endpoint on OpenRouter; switch to %s via `fleet assistant setup --decision-model %s` or Settings", rtCfg.Models.Decision, DefaultDecisionModel, DefaultDecisionModel)
		}
		return DoctorCheck{
			Name:   "decisions",
			Status: "warn",
			Detail: fmt.Sprintf("%s failed (%v); chat falls back to %s", rtCfg.Models.Decision, err, rtCfg.Models.DefaultChat),
			Hint:   hint,
		}
	}
	return DoctorCheck{
		Name:   "decisions",
		Status: "ok",
		Detail: fmt.Sprintf("%s ready (sample=%s)", rtCfg.Models.Decision, cmp.Or(ans["tier"].Value, "ok")),
	}
}

func (e *Engine) checkVaultDoctor(vaultPath string) DoctorCheck {
	v, err := OpenVault(vaultPath)
	if err != nil {
		return DoctorCheck{Name: "vault", Status: "fail", Detail: err.Error(), Hint: "Check vault_path permissions on lighthouse"}
	}
	skills, _ := v.ListSkills()
	_, gitErr := os.Stat(filepath.Join(v.Root, ".git"))
	gitState := "no git"
	if gitErr == nil {
		gitState = "git-backed"
	}
	return DoctorCheck{
		Name:   "vault",
		Status: "ok",
		Detail: fmt.Sprintf("%s (%d skill(s), %s)", v.Root, len(skills), gitState),
	}
}

func checkExtraVaultDoctor(m VaultMount, resolved string) DoctorCheck {
	name := "vault:" + m.Name
	v, err := OpenVaultNoScaffold(resolved)
	if err != nil {
		return DoctorCheck{
			Name:   name,
			Status: "fail",
			Detail: err.Error(),
			Hint:   fmt.Sprintf("Create/sync %s (e.g. `ob sync-setup` inside it) or update extra_vaults", resolved),
		}
	}
	policy := "approval-gated writes"
	if m.ReadOnly {
		policy = "read-only"
	} else if len(m.AutoWriteDirs) > 0 {
		policy = "auto-write: " + strings.Join(m.AutoWriteDirs, ", ")
	}
	gitState := "no git"
	if _, gitErr := os.Stat(filepath.Join(v.Root, ".git")); gitErr == nil {
		gitState = "git-backed"
	}
	return DoctorCheck{
		Name:   name,
		Status: "ok",
		Detail: fmt.Sprintf("%s (%s, %s)", v.Root, policy, gitState),
	}
}

func (e *Engine) checkObsidianSyncForDoctor(name, vaultPath string) DoctorCheck {
	cleanName := strings.ToLower(strings.TrimSpace(name))
	checkName := "obsidian_sync"
	installCmd := "fleet assistant sync-install"
	if cleanName != "" && cleanName != PrimaryVaultName {
		checkName = "obsidian_sync:" + cleanName
		installCmd = fmt.Sprintf("fleet assistant sync-install --name %s --vault %s", cleanName, vaultPath)
	}
	findOB := e.Probes.FindOB
	if findOB == nil {
		findOB = FindOBBinary
	}
	running := false
	switch {
	case e.Probes.OBRunningFor != nil:
		running = e.Probes.OBRunningFor(cleanName, vaultPath)
	case (cleanName == "" || cleanName == PrimaryVaultName) && e.Probes.OBRunning != nil:
		running = e.Probes.OBRunning()
	default:
		running = DefaultOBRunningFor(cleanName, vaultPath)
	}
	obBin := findOB()
	if running {
		return DoctorCheck{
			Name:   checkName,
			Status: "ok",
			Detail: fmt.Sprintf("ob sync running (%s -> %s)", cmp.Or(obBin, "external"), vaultPath),
		}
	}
	if obBin == "" {
		return DoctorCheck{
			Name:   checkName,
			Status: "warn",
			Detail: "obsidian-headless (`ob`) CLI not found on lighthouse (local vault still works)",
			Hint:   "To sync with Obsidian Sync: `npm install -g obsidian-headless && ob login && ob sync-setup --vault \"<Name>\" && " + installCmd + "`",
		}
	}
	_, obsErr := os.Stat(filepath.Join(vaultPath, ".obsidian"))
	if obsErr != nil {
		return DoctorCheck{
			Name:   checkName,
			Status: "warn",
			Detail: fmt.Sprintf("ob installed (%s), but %s is not linked to an Obsidian vault yet", obBin, vaultPath),
			Hint:   fmt.Sprintf("Run `cd %s && ob login && ob sync-setup --vault \"<Name>\" && %s`", vaultPath, installCmd),
		}
	}
	return DoctorCheck{
		Name:   checkName,
		Status: "warn",
		Detail: fmt.Sprintf("vault linked at %s, but `ob sync --continuous` is not running", vaultPath),
		Hint:   fmt.Sprintf("Run `%s` on the lighthouse to run continuous Obsidian Sync", installCmd),
	}
}

func opRequiredByConfig(cfg Config) bool {
	if strings.TrimSpace(cfg.APIKeyOPRef) != "" || len(cfg.Credentials) > 0 {
		return true
	}
	if cfg.Discord.Enabled && strings.TrimSpace(cfg.Discord.BotTokenOPRef) != "" {
		return true
	}
	if cfg.Notifications.Enabled && (strings.TrimSpace(cfg.Notifications.DiscordWebhookOPRef) != "" || len(cfg.Notifications.DiscordChannelOPRefs) > 0) {
		return true
	}
	if cfg.Events.Inbox.Enabled && (cfg.Events.Inbox.AWSAccessKeyOPRef != "" || cfg.Events.Inbox.AWSSecretKeyOPRef != "") {
		return true
	}
	for _, s := range cfg.MCPServers {
		if !s.Enabled {
			continue
		}
		if len(s.EnvRefs) > 0 || len(s.HeaderRefs) > 0 {
			return true
		}
		if s.OAuth != nil && s.OAuth.Enabled && (s.OAuth.ClientIDOPRef != "" || s.OAuth.ClientSecretOPRef != "" || s.OAuth.RefreshTokenOPRef != "") {
			return true
		}
	}
	return false
}

func (e *Engine) checkOPDoctor(ctx context.Context, cfg Config) DoctorCheck {
	needed := opRequiredByConfig(cfg)
	checkFn := e.Probes.CheckOP
	if checkFn == nil {
		checkFn = CheckOPHealth
	}
	binPath, hasToken, identity, err := checkFn(ctx, e.opTokenPath)
	if err == nil {
		return DoctorCheck{
			Name:   "onepassword",
			Status: "ok",
			Detail: fmt.Sprintf("op authenticated (%s, %s)", cmp.Or(binPath, "op"), identity),
		}
	}
	status := "warn"
	if needed {
		status = "fail"
	}
	hint := "Install `brew install 1password-cli` on lighthouse and run `fleet assistant op-setup` from an admin Mac"
	if binPath != "" && !hasToken {
		hint = "Run `fleet assistant op-setup` to install a scoped OP_SERVICE_ACCOUNT_TOKEN on the lighthouse"
	}
	return DoctorCheck{
		Name:   "onepassword",
		Status: status,
		Detail: err.Error(),
		Hint:   hint,
	}
}

func (e *Engine) checkMCPDoctor(ctx context.Context, cfg Config) DoctorCheck {
	servers := e.effectiveMCPServersForConfig(cfg)
	enabled := 0
	byName := make(map[string]MCPServerConfig, len(servers))
	for _, s := range servers {
		norm := NormalizeMCPServerConfig(s)
		byName[norm.Name] = norm
		if norm.Enabled {
			enabled++
		}
	}
	if enabled == 0 {
		return DoctorCheck{Name: "mcp_servers", Status: "ok", Detail: "In-process Fleet/Vault/Skill tools active (0 external servers)"}
	}
	statuses := e.mcp.ListServerStatuses(ctx, servers)
	totalTools := 0
	dormantOnDemand := 0
	defaultEnabled := 0
	var needAuth []string
	var errMsgs []string
	for _, st := range statuses {
		if !st.Enabled {
			continue
		}
		totalTools += st.ToolCount
		srv := byName[st.Name]
		switch {
		case st.OAuthEnabled && !st.OAuthAuthorized && (srv.OAuth == nil || srv.OAuth.RefreshTokenOPRef == ""):
			needAuth = append(needAuth, st.Name)
		case st.Error != "":
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %s", st.Name, st.Error))
		case st.LoadMode == MCPLoadModeOnDemand && !st.Connected:
			dormantOnDemand++
		default:
			defaultEnabled++
		}
	}
	if len(needAuth) > 0 {
		cmds := make([]string, 0, len(needAuth))
		for _, n := range needAuth {
			cmds = append(cmds, "fleet assistant mcp-auth "+n)
		}
		return DoctorCheck{
			Name:   "mcp_servers",
			Status: "warn",
			Detail: fmt.Sprintf("%d enabled MCP server(s) awaiting OAuth sign-in (%s); %d tool(s) ready", len(needAuth), strings.Join(needAuth, ", "), totalTools),
			Hint:   "Authorize via `" + strings.Join(cmds, "` / `") + "` or Fleet Console Settings",
		}
	}
	if len(errMsgs) > 0 || (defaultEnabled > 0 && totalTools == 0) {
		detail := fmt.Sprintf("%d external MCP server(s) enabled, %d tool(s) discovered", enabled, totalTools)
		if len(errMsgs) > 0 {
			detail = strings.Join(errMsgs, "; ")
		}
		return DoctorCheck{
			Name:   "mcp_servers",
			Status: "warn",
			Detail: detail,
			Hint:   "Check URL/command, OAuth credentials, and 1Password env_refs/header_refs for configured MCP servers",
		}
	}
	detail := fmt.Sprintf("%d external MCP server(s) enabled, %d tool(s) ready", enabled, totalTools)
	if dormantOnDemand > 0 {
		detail = fmt.Sprintf("%d enabled MCP server(s): %d tool(s) ready, %d on-demand dormant", enabled, totalTools, dormantOnDemand)
	}
	return DoctorCheck{
		Name:   "mcp_servers",
		Status: "ok",
		Detail: detail,
	}
}

func (e *Engine) checkNotificationsDoctor(ctx context.Context, cfg Config) DoctorCheck {
	n := normalizeNotificationsConfig(cfg.Notifications)
	if !n.Enabled {
		d := normalizeDiscordConfig(cfg.Discord)
		if d.Enabled && ValidateDiscordConfig(d) == nil {
			return DoctorCheck{Name: "notifications", Status: "ok", Detail: "Delivered via two-way Discord bot (optional outbound webhook disabled)"}
		}
		return DoctorCheck{Name: "notifications", Status: "skip", Detail: "Outbound Discord webhook notifications disabled"}
	}
	if n.DiscordWebhookOPRef == "" && len(n.DiscordChannelOPRefs) == 0 {
		return DoctorCheck{
			Name:   "notifications",
			Status: "fail",
			Detail: "notifications.enabled=true but no discord_webhook_op_ref configured",
			Hint:   "Set discord_webhook_op_ref (e.g. op://Fleet-Agent/Discord/webhook) in Settings or `fleet assistant setup`",
		}
	}
	reader := e.getOPReader()
	if reader == nil {
		reader = defaultOPReader
	}
	refs := make([]string, 0, 1+len(n.DiscordChannelOPRefs))
	if n.DiscordWebhookOPRef != "" {
		refs = append(refs, n.DiscordWebhookOPRef)
	}
	for _, r := range n.DiscordChannelOPRefs {
		refs = append(refs, r)
	}
	for _, ref := range refs {
		val, err := reader(ctx, ref)
		if err != nil {
			return DoctorCheck{
				Name:   "notifications",
				Status: "fail",
				Detail: fmt.Sprintf("Failed to resolve %s: %v", ref, err),
				Hint:   "Verify 1Password Service Account access to the Discord webhook item",
			}
		}
		if err := validateDiscordWebhookURL(val, false); err != nil {
			return DoctorCheck{
				Name:   "notifications",
				Status: "fail",
				Detail: fmt.Sprintf("%s: %s", ref, scrubSecret(err.Error(), val)),
			}
		}
	}
	return DoctorCheck{
		Name:   "notifications",
		Status: "ok",
		Detail: fmt.Sprintf("Discord webhook ready (%d ref(s), min_priority=%s)", len(refs), n.MinPriority),
	}
}

func (e *Engine) checkDiscordBotDoctor(ctx context.Context, cfg Config) DoctorCheck {
	d := normalizeDiscordConfig(cfg.Discord)
	if !d.Enabled {
		return DoctorCheck{Name: "discord_bot", Status: "skip", Detail: "Two-way Discord Gateway bot disabled"}
	}
	if err := ValidateDiscordConfig(d); err != nil {
		return DoctorCheck{Name: "discord_bot", Status: "fail", Detail: err.Error()}
	}
	tok, err := e.resolveDiscordBotToken(ctx, d)
	if err != nil {
		return DoctorCheck{
			Name:   "discord_bot",
			Status: "fail",
			Detail: "Failed to resolve bot_token_op_ref: " + err.Error(),
			Hint:   "Verify 1Password Service Account access to the Discord bot token item",
		}
	}
	api := e.discordClient()
	user, err := api.GetMe(ctx, tok)
	if err != nil {
		return DoctorCheck{
			Name:   "discord_bot",
			Status: "fail",
			Detail: err.Error(),
			Hint:   "Verify the Discord bot token and Gateway Message Content Intent",
		}
	}
	autoSync := d.AutoSyncChannels == nil || *d.AutoSyncChannels
	guildID := d.GuildID
	if autoSync && guildID == "" {
		guilds, gErr := api.GetCurrentUserGuilds(ctx, tok)
		if gErr == nil {
			switch len(guilds) {
			case 0:
				return DoctorCheck{
					Name:   "discord_bot",
					Status: "warn",
					Detail: fmt.Sprintf("@%s verified, but bot is in 0 Discord servers yet", cmp.Or(user.Username, user.ID)),
					Hint:   "Invite the bot to your Discord server with Manage Channels permission, then run `fleet assistant discord-sync`",
				}
			case 1:
				guildID = guilds[0].ID
			default:
				return DoctorCheck{
					Name:   "discord_bot",
					Status: "warn",
					Detail: fmt.Sprintf("@%s is in %d servers; set discord.guild_id for auto-sync", cmp.Or(user.Username, user.ID), len(guilds)),
					Hint:   "Pass `--discord-guild-id <ID>` to `fleet assistant setup` or set Server ID in Settings",
				}
			}
		}
	}
	e.discordMu.RLock()
	connected := e.discordConnected
	e.discordMu.RUnlock()
	return DoctorCheck{
		Name:   "discord_bot",
		Status: "ok",
		Detail: fmt.Sprintf("@%s (user=%s, guild=%s, %d channel(s), auto_sync=%v, gateway_connected=%v)", cmp.Or(user.Username, user.ID), d.AuthorizedUserID, cmp.Or(guildID, "auto"), len(d.Channels), autoSync, connected),
	}
}

func (e *Engine) checkSandboxDoctor(ctx context.Context, cfg Config) DoctorCheck {
	sb := normalizeSandboxConfig(cfg.Sandbox)
	if !sb.Enabled {
		return DoctorCheck{Name: "sandbox", Status: "skip", Detail: "Code workspace disabled"}
	}
	if e.Probes.SandboxProbe != nil {
		return e.Probes.SandboxProbe(ctx, sb)
	}
	var runner SandboxRunner
	if e.sandbox != nil && e.sandbox.runner != nil {
		runner = e.sandbox.runner
	} else {
		runner = NewLocalSeatbeltRunner()
	}
	if err := runner.Available(ctx); err != nil {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "fail",
			Detail: err.Error(),
			Hint:   "macOS Seatbelt (/usr/bin/sandbox-exec) is required for native Code Mode",
		}
	}
	py := ResolvePythonBinary(e.stateRoot, sb.PythonBin)
	if py == "" {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "warn",
			Detail: "Seatbelt ready, but python3 not found",
			Hint:   "Run `fleet assistant user update` to install the Python environment",
		}
	}
	bun := ResolveBunBinary(sb.BunBin)
	detail := fmt.Sprintf("Native Seatbelt ready (python=%s, bun=%s, untrusted_network=%v)", py, cmp.Or(bun, "missing"), e.effectiveUntrustedAllowNetwork(cfg))
	if bun == "" {
		return DoctorCheck{
			Name:   "sandbox",
			Status: "warn",
			Detail: detail,
			Hint:   "Install bun to enable TypeScript Code Mode",
		}
	}
	return DoctorCheck{
		Name:   "sandbox",
		Status: "ok",
		Detail: detail,
	}
}

func (e *Engine) checkHostAccessDoctor(ctx context.Context, cfg Config) DoctorCheck {
	ha := normalizeHostAccessConfig(cfg.HostAccess)
	if !ha.Enabled {
		return DoctorCheck{Name: "host_access", Status: "skip", Detail: "Scoped host file/exec access disabled"}
	}
	if e.Probes.HostAccessProbe != nil {
		return e.Probes.HostAccessProbe(ctx, ha)
	}
	var missing []string
	for _, m := range ha.Paths {
		resolved := ResolveVaultRoot(m.Path, "")
		if fi, err := os.Stat(resolved); err != nil || !fi.IsDir() {
			missing = append(missing, fmt.Sprintf("%s (%s)", m.Name, resolved))
		}
	}
	if ha.AllowExec {
		if err := e.getHostExecRunner().Available(ctx); err != nil {
			return DoctorCheck{
				Name:   "host_access",
				Status: "fail",
				Detail: err.Error(),
				Hint:   "Host exec uses Seatbelt confinement on the owner daemon",
			}
		}
	}
	if len(missing) > 0 {
		return DoctorCheck{
			Name:   "host_access",
			Status: "warn",
			Detail: fmt.Sprintf("%d mount(s), missing directory: %s (allow_exec=%v)", len(ha.Paths), strings.Join(missing, ", "), ha.AllowExec),
			Hint:   "Create the missing host directory or update host_access.paths",
		}
	}
	return DoctorCheck{
		Name:   "host_access",
		Status: "ok",
		Detail: fmt.Sprintf("%d mount(s), allow_exec=%v, auto_allow_read_exec=%v, timeout=%ds", len(ha.Paths), ha.AllowExec, ha.AutoAllowReadExec, ha.ExecTimeoutSec),
	}
}

func (e *Engine) checkLocalLLMDoctor(ctx context.Context, cfg Config) DoctorCheck {
	l := normalizeLocalLLMConfig(cfg.LocalLLM)
	if !l.Enabled {
		return DoctorCheck{Name: "local_llm", Status: "skip", Detail: "Local LLM routing disabled"}
	}
	if e.Probes.LocalLLMProbe != nil {
		return e.Probes.LocalLLMProbe(ctx, l)
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, strings.TrimRight(l.BaseURL, "/")+"/models", nil)
	if err != nil {
		return DoctorCheck{Name: "local_llm", Status: "fail", Detail: err.Error()}
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return DoctorCheck{
			Name:   "local_llm",
			Status: "warn",
			Detail: fmt.Sprintf("Local LLM unreachable at %s (%v)", l.BaseURL, err),
			Hint:   fmt.Sprintf("Start Ollama (`ollama serve`) and pull %s (`ollama pull %s`)", l.Model, l.Model),
		}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode >= 400 {
		return DoctorCheck{
			Name:   "local_llm",
			Status: "warn",
			Detail: fmt.Sprintf("Local LLM HTTP %d at %s", resp.StatusCode, l.BaseURL),
		}
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil && len(parsed.Data) > 0 {
		found := false
		for _, m := range parsed.Data {
			if m.ID == l.Model || strings.HasPrefix(m.ID, l.Model+":") {
				found = true
				break
			}
		}
		if !found {
			return DoctorCheck{
				Name:   "local_llm",
				Status: "warn",
				Detail: fmt.Sprintf("Connected to %s (%d models), but %q is not pulled yet", l.BaseURL, len(parsed.Data), l.Model),
				Hint:   fmt.Sprintf("Run `ollama pull %s` on the lighthouse", l.Model),
			}
		}
	}
	return DoctorCheck{
		Name:   "local_llm",
		Status: "ok",
		Detail: fmt.Sprintf("Connected (%s, model=%s, keep_alive=%s, num_ctx=%d)", l.BaseURL, l.Model, l.KeepAlive, l.NumCtx),
	}
}

func (e *Engine) checkEmbeddingsDoctor(ctx context.Context, cfg Config) DoctorCheck {
	emb := normalizeAssistantEmbedConfig(cfg.Embeddings)
	if !emb.Enabled {
		return DoctorCheck{Name: "embeddings", Status: "skip", Detail: "Vault semantic embeddings disabled"}
	}
	if e.Probes.EmbeddingsProbe != nil {
		return e.Probes.EmbeddingsProbe(ctx, emb)
	}
	chunks, embedded, cErr := e.store.VaultChunkCounts(emb.Model)
	if cErr != nil {
		return DoctorCheck{Name: "embeddings", Status: "warn", Detail: fmt.Sprintf("Vault index query failed: %v", cErr)}
	}
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := memory.EmbedTextsWithResult(pCtx, &http.Client{Timeout: 5 * time.Second}, emb, []string{"vault embedding health check"})
	e.recordVaultEmbedCall(pCtx, emb, "probe", "probes.vault_embeddings", res, err)
	if err != nil {
		return DoctorCheck{
			Name:   "embeddings",
			Status: "warn",
			Detail: fmt.Sprintf("Embedder unreachable (%s, model=%s): %v", emb.BaseURL, emb.Model, err),
			Hint:   fmt.Sprintf("Run `ollama pull %s` on the lighthouse and ensure Ollama is running", emb.Model),
		}
	}
	return DoctorCheck{
		Name:   "embeddings",
		Status: "ok",
		Detail: fmt.Sprintf("Ready (%s, model=%s, chunks=%d/%d embedded)", emb.Provider, emb.Model, embedded, chunks),
	}
}

func (e *Engine) checkTranscribeDoctor(cfg Config) DoctorCheck {
	tcfg := normalizeTranscribeConfig(cfg.Transcribe)
	if !tcfg.Enabled {
		return DoctorCheck{Name: "transcribe", Status: "skip", Detail: "Local audio transcription disabled"}
	}
	if e.Probes.TranscribeProbe != nil {
		return e.Probes.TranscribeProbe(tcfg)
	}
	tr := e.getTranscriber()
	bin := tr.FindBinary(tcfg.Command)
	if bin == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "fail",
			Detail: "whisper-cli not found on lighthouse",
			Hint:   "Install with `brew install whisper-cpp ffmpeg` on the lighthouse",
		}
	}
	ffmpegBin := tr.FindFFmpeg()
	if ffmpegBin == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "fail",
			Detail: "ffmpeg not found on lighthouse",
			Hint:   "Install with `brew install ffmpeg` on the lighthouse",
		}
	}
	modelPath := tr.ResolveModelPath(tcfg.ModelPath)
	if modelPath == "" {
		return DoctorCheck{
			Name:   "transcribe",
			Status: "warn",
			Detail: fmt.Sprintf("whisper-cli (%s) and ffmpeg ready, but no GGML model file found", bin),
			Hint:   "Download ggml-large-v3-turbo-q5_0.bin into <stateRoot>/models/ or ~/.fleet/models/ or set transcribe.model_path",
		}
	}
	return DoctorCheck{
		Name:   "transcribe",
		Status: "ok",
		Detail: fmt.Sprintf("Ready (%s, model=%s, auto=%v)", bin, filepath.Base(modelPath), tcfg.AutoTranscribe == nil || *tcfg.AutoTranscribe),
	}
}

func (e *Engine) checkLighthouseWorkerDoctor(ctx context.Context) DoctorCheck {
	if e.Probes.LighthouseWorkerProbe != nil {
		return e.Probes.LighthouseWorkerProbe(ctx)
	}
	if e.deps == nil {
		return DoctorCheck{Name: "lighthouse_worker", Status: "skip", Detail: "Fleet dependencies unavailable"}
	}
	st := e.deps.LighthouseWorkerStatus()
	if st.Device == "" {
		return DoctorCheck{Name: "lighthouse_worker", Status: "skip", Detail: "Lighthouse device not configured"}
	}
	if st.WorkerOnline {
		if st.InDefaultDevices {
			return DoctorCheck{
				Name:   "lighthouse_worker",
				Status: "warn",
				Detail: fmt.Sprintf("%s worker online, but listed in agent default_devices", st.Device),
				Hint:   fmt.Sprintf("Remove %q from agent default_devices unless normal coding spawns should route to the lighthouse", st.Device),
			}
		}
		return DoctorCheck{
			Name:   "lighthouse_worker",
			Status: "ok",
			Detail: fmt.Sprintf("%s worker online (last_poll=%s, isolated from default_devices)", st.Device, cmp.Or(st.LastPollAt, "just now")),
		}
	}
	if st.LastPollAt != "" {
		return DoctorCheck{
			Name:   "lighthouse_worker",
			Status: "warn",
			Detail: fmt.Sprintf("%s node offline (last_seen=%s)", st.Device, st.LastPollAt),
			Hint:   "Check ~/.local/state/fleet-node/node.log or run `fleet node install` on the lighthouse",
		}
	}
	return DoctorCheck{
		Name:   "lighthouse_worker",
		Status: "skip",
		Detail: fmt.Sprintf("%s node not enabled", st.Device),
		Hint:   "Run `fleet node install` on the lighthouse to enable approval-gated host self-configuration",
	}
}

func (e *Engine) checkInboxDoctor(ctx context.Context, _ Config) DoctorCheck {
	in := e.EffectiveInboxConfig()
	if !in.Enabled {
		return DoctorCheck{Name: "event_inbox", Status: "skip", Detail: "SQS event inbox disabled"}
	}
	if err := validateEventInboxConfig(in); err != nil {
		return DoctorCheck{Name: "event_inbox", Status: "fail", Detail: err.Error()}
	}
	ak, err1 := e.readOPSecretCached(ctx, in.AWSAccessKeyOPRef)
	sk, err2 := e.readOPSecretCached(ctx, in.AWSSecretKeyOPRef)
	if err1 != nil || err2 != nil || ak == "" || sk == "" {
		return DoctorCheck{
			Name:   "event_inbox",
			Status: "fail",
			Detail: fmt.Sprintf("Failed to resolve AWS SQS credentials from 1Password (%v / %v)", err1, err2),
			Hint:   "Verify AWS access_key and secret_key items exist in your 1Password Fleet-Agent vault",
		}
	}
	for name, src := range in.Sources {
		if src.Enabled != nil && !*src.Enabled {
			continue
		}
		if src.WebhookSecretOPRef != "" {
			if val, err := e.readOPSecretCached(ctx, src.WebhookSecretOPRef); err != nil || val == "" {
				return DoctorCheck{
					Name:   "event_inbox",
					Status: "warn",
					Detail: fmt.Sprintf("Webhook source %q secret %s unresolved: %v", name, src.WebhookSecretOPRef, err),
				}
			}
		}
	}
	st := e.InboxStatus()
	if st.LastError != "" && !st.Connected {
		return DoctorCheck{
			Name:   "event_inbox",
			Status: "warn",
			Detail: fmt.Sprintf("SQS inbox (%s) last error: %s", in.AWSRegion, st.LastError),
		}
	}
	return DoctorCheck{
		Name:   "event_inbox",
		Status: "ok",
		Detail: fmt.Sprintf("SQS inbox active (%s, sources=%d, pull=%d, received=%d)", in.AWSRegion, len(st.Sources), len(st.PullSources), st.ReceivedCount),
	}
}
