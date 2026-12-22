package assistant

import (
	"cmp"
	"context"
	"fmt"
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

// DoctorReport summarizes lighthouse readiness across OpenRouter, Vault, optional Obsidian Sync, 1Password, and MCP.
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
	checks = append(checks, opCheck)
	checks = append(checks, e.checkMCPDoctor(ctx, cfg))
	checks = append(checks, e.checkNotificationsDoctor(ctx, cfg))
	checks = append(checks, e.checkDiscordBotDoctor(ctx, cfg))
	checks = append(checks, e.checkSandboxDoctor(ctx, cfg))
	checks = append(checks, e.checkHostAccessDoctor(ctx, cfg))
	checks = append(checks, e.checkTranscribeDoctor(cfg))
	checks = append(checks, e.checkInboxDoctor(ctx, cfg))
	checks = append(checks, e.checkLighthouseWorkerDoctor(ctx))
	checks = append(checks, e.checkCleanupDoctor())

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

func (e *Engine) checkObsidianSyncForDoctor(name, vaultPath string) DoctorCheck {
	cleanName := strings.ToLower(strings.TrimSpace(name))
	checkName := "obsidian_sync"
	installCmd := "fleet assistant sync-install"
	if cleanName != "" && cleanName != PrimaryVaultName {
		checkName = "obsidian_sync:" + cleanName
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
	_, obsErr := os.Stat(filepath.Join(vaultPath, ".obsidian"))
	if obsErr != nil {
		if obBin == "" {
			return DoctorCheck{
				Name:   checkName,
				Status: "skip",
				Detail: "Optional Obsidian Sync not configured (local Markdown vault active)",
				Hint:   "Optional: install `npm install -g obsidian-headless`, run `ob login && ob sync-setup --vault \"<Name>\"`, then `" + installCmd + "`",
			}
		}
		return DoctorCheck{
			Name:   checkName,
			Status: "skip",
			Detail: fmt.Sprintf("Optional Obsidian Sync not configured for %s (local Markdown vault active)", vaultPath),
			Hint:   fmt.Sprintf("Optional: run `cd %s && ob login && ob sync-setup --vault \"<Name>\" && %s`", vaultPath, installCmd),
		}
	}
	if obBin == "" {
		return DoctorCheck{
			Name:   checkName,
			Status: "skip",
			Detail: fmt.Sprintf("Optional Obsidian Sync not installed (%s has .obsidian; local vault works without ob)", vaultPath),
			Hint:   "Optional: `npm install -g obsidian-headless && ob login && ob sync-setup --vault \"<Name>\" && " + installCmd + "`",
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

func (e *Engine) checkCleanupDoctor() DoctorCheck {
	if e == nil || e.store == nil {
		return DoctorCheck{Name: "step_cleanup", Status: "skip", Detail: "Assistant store unavailable"}
	}
	failed := e.store.CountFailedCleanupSteps()
	if failed > 0 {
		return DoctorCheck{
			Name:   "step_cleanup",
			Status: "warn",
			Detail: fmt.Sprintf("%d tool step(s) failed physical cleanup reconciliation", failed),
			Hint:   "Check orphaned sandbox processes or `.ephemeral/` directories; scheduler retries every 2m",
		}
	}
	return DoctorCheck{Name: "step_cleanup", Status: "ok", Detail: "No failed tool step cleanups"}
}
