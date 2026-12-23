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
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/server"
	"github.com/bdatdo0601/fleet/internal/system"
)

func assistantUsageText() string {
	return `usage: fleet assistant <subcommand> [options]

Subcommands:
  user            provision, inspect, grant ACLs, or remove the isolated assistant OS user
  serve           (assistant user) run the assistant daemon on assistant.sock
  open            launch (or print) the authenticated local Web Console session URL
  setup           configure OpenRouter, vault path, and models (--check runs doctor)
  doctor          verify OpenRouter, Decisions, Vault, 1Password, MCP, and optional Obsidian Sync on lighthouse
  op-setup        send a 1Password Service Account token to the lighthouse (~/.fleet/op-service-account.token)
  sync-install    (lighthouse, optional) install & start obsidian-headless LaunchAgent for Obsidian Sync
  sync-uninstall  (lighthouse, optional) stop & remove obsidian-headless LaunchAgent ([deprecated] --name for legacy mounts)
  status          show assistant status, models, and pending counts
  ask             send a prompt to an assistant channel
  inbox           inspect wakeup queue items and worker pool state
  approvals       list pending or recent tool approvals
  approve         authorize a pending tool call by ID
  deny            reject a pending tool call by ID
  timers          list scheduled timers
  notify-test     send a test Discord webhook notification via 1Password ref
  discord-sync    auto-create/adopt Discord channels under Fleet Assistant and save mappings
  sandbox-reset   clear a channel's local sandbox workspace (optionally clearing /work/out)
  node-install    (lighthouse) install & start gui/<uid> host fleet-node daemon
  node-uninstall  (lighthouse) stop & remove the lighthouse host fleet-node LaunchAgent
  mcp-auth        authorize or revoke OAuth 2.0/2.1 for an HTTP MCP server (e.g. Google Workspace)
  mcp-restart     restart a configured MCP server and re-discover its tools
  memory          manage assistant memory extraction and legacy cutover
`
}

func cmdAssistant(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", assistantUsageText())
		return nil
	}
	handlers := map[string]func([]string, *IO) error{
		"user":           cmdAssistantUser,
		"serve":          cmdAssistantServe,
		"open":           cmdAssistantOpen,
		"setup":          cmdAssistantSetup,
		"doctor":         cmdAssistantDoctor,
		"op-setup":       cmdAssistantOPSetup,
		"sync-install":   cmdAssistantSyncInstall,
		"sync-uninstall": cmdAssistantSyncUninstall,
		"status":         cmdAssistantStatus,
		"ask":            cmdAssistantAsk,
		"inbox":          cmdAssistantInbox,
		"approvals":      cmdAssistantApprovals,
		"approve":        func(a []string, c *IO) error { return cmdAssistantDecide(a, true, c) },
		"deny":           func(a []string, c *IO) error { return cmdAssistantDecide(a, false, c) },
		"timers":         cmdAssistantTimers,
		"notify-test":    cmdAssistantNotifyTest,
		"discord-sync":   cmdAssistantDiscordSync,
		"sandbox-reset":  cmdAssistantSandboxReset,
		"node-install":   cmdAssistantNodeInstall,
		"node-uninstall": cmdAssistantNodeUninstall,
		"mcp-auth":       cmdAssistantMCPAuth,
		"mcp-restart":    cmdAssistantMCPRestart,
		"memory":         cmdAssistantMemory,
	}
	sub, rest := args[0], args[1:]
	fn, ok := handlers[sub]
	if !ok {
		return fmt.Errorf("unknown assistant subcommand %q\n\n%s", sub, assistantUsageText())
	}
	return fn(rest, cio)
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
	vaultPath := fs.String("vault", "", "local vault directory (defaults to configured vault path)")
	obBinFlag := fs.String("ob-bin", "", "path to `ob` binary")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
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
		vaultDir = cfgRes.Config.EffectiveVaultPath
	}
	vaultDir = assistant.ResolveVaultRoot(vaultDir, filepath.Join(paths.StateDir(), "assistant-vault"))
	if _, err := os.Stat(filepath.Join(vaultDir, ".obsidian")); err != nil {
		return fmt.Errorf("vault %s is not linked to Obsidian Sync yet (missing .obsidian; run `cd %s && ob login && ob sync-setup --vault \"<Name>\"`)", vaultDir, vaultDir)
	}
	label := paths.ObsidianSyncLabel
	logPath := filepath.Join(paths.StateDir(), "obsidian-sync.log")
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
	mountName := fs.String("name", "", "[deprecated] legacy extra vault name (omit for primary agent vault)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	cleanName := strings.ToLower(strings.TrimSpace(*mountName))
	if cleanName != "" && cleanName != assistant.PrimaryVaultName && !paths.NamePattern.MatchString(cleanName) {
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
	cio.printf("default model:     %s (fast=%s)\n", res.Config.Models.DefaultChat, res.Config.Models.Fast)
	cio.printf("routing/memory:    %s (frontier=%s, decision=%s, observer=%s, reflector=%s, grant=%d turns / $%.2f)\n", res.Config.Routing.Mode, res.Config.Models.Frontier, res.Config.Models.Decision, res.Config.Models.Observer, res.Config.Models.Reflector, res.Config.Routing.GrantMaxTurns, res.Config.Routing.GrantMaxCostUSD)
	cio.printf("sandbox:           enabled=%v untrusted_allow_network=%v max_timeout=%ds max_file=%dMB\n", res.Config.Sandbox.Enabled, res.Config.Sandbox.UntrustedAllowNetwork, res.Config.Sandbox.MaxTimeoutSec, res.Config.Sandbox.MaxFileMB)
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

func detectLocalIANATimezone() string {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" && !strings.EqualFold(tz, "Local") {
		if loc, err := time.LoadLocation(tz); err == nil && loc != nil {
			return loc.String()
		}
	}
	if name := time.Now().Location().String(); name != "" && name != "Local" {
		if loc, err := time.LoadLocation(name); err == nil && loc != nil {
			return loc.String()
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, after, ok := strings.Cut(target, "zoneinfo/"); ok && after != "" {
			if loc, lErr := time.LoadLocation(after); lErr == nil && loc != nil {
				return loc.String()
			}
		}
	}
	return ""
}

func cmdAssistantAsk(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant ask", flag.ContinueOnError)
	ch := fs.String("channel", "general", "target channel")
	model := fs.String("model", "", "optional model override")
	autoApprove := fs.Bool("auto-approve", false, "bypass HITL approvals for this prompt")
	location := fs.String("location", "", "optional opt-in location ('City, ST' or 'lat,lng')")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(pos, " "))
	if prompt == "" {
		return fmt.Errorf("usage: fleet assistant ask [--channel CH] [--model M] [--auto-approve] [--location LOC] PROMPT")
	}
	var clientCtx *assistant.ClientContext
	tz := detectLocalIANATimezone()
	if tz != "" {
		clientCtx = &assistant.ClientContext{Timezone: tz}
	}
	if strings.TrimSpace(*location) != "" {
		loc, lErr := assistant.ParseLocationString(*location)
		if lErr != nil {
			return lErr
		}
		loc.Source = "cli"
		if clientCtx == nil {
			clientCtx = &assistant.ClientContext{}
		}
		clientCtx.Location = &loc
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	reqBody := map[string]any{
		"channel":      *ch,
		"content":      prompt,
		"model":        *model,
		"auto_approve": *autoApprove,
	}
	if clientCtx != nil {
		reqBody["client_context"] = clientCtx
	}
	var out struct {
		Message assistant.Message `json:"message"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/assistant/messages", reqBody, 15*time.Second, nil, &out); err != nil {
		return err
	}
	cio.printf("queued message #%d on #%s\n", out.Message.ID, out.Message.ChannelID)
	return nil
}

func cmdAssistantInbox(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant inbox", flag.ContinueOnError)
	status := fs.String("status", "", "filter by status (queued, running, done, failed, cancelled)")
	limit := fs.Int("limit", 25, "maximum number of items to list")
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
	q := url.Values{}
	if s := strings.TrimSpace(*status); s != "" {
		q.Set("status", s)
	}
	if *limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", *limit))
	}
	path := "/v1/assistant/inbox"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var res struct {
		Items   []assistant.InboxEvent       `json:"items"`
		Counts  map[string]int               `json:"counts"`
		Workers assistant.WorkerPoolSnapshot `json:"workers"`
	}
	if err := client.Call(api, http.MethodGet, path, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("workers: %d/%d active (%d interactive, %d background max=%d)\n",
		res.Workers.ActiveTotal, res.Workers.MaxWorkers, res.Workers.ActiveInteractive, res.Workers.ActiveBackground, res.Workers.MaxBackgroundWorkers)
	cio.printf("counts:  queued=%d running=%d done=%d failed=%d cancelled=%d\n",
		res.Counts["queued"], res.Counts["running"], res.Counts["done"], res.Counts["failed"], res.Counts["cancelled"])
	for _, w := range res.Workers.Workers {
		cio.printf("active:  #%d [%s] #%s topic=%s phase=%s\n", w.EventID, w.Source, w.ChannelID, cmp.Or(w.TopicID, "-"), w.Phase)
	}
	for _, it := range res.Items {
		line := fmt.Sprintf("#%-5d %-9s %-14s #%s topic=%s", it.ID, it.Status, it.Source, it.ChannelID, cmp.Or(it.TopicID, "-"))
		if it.Attempts > 0 {
			line += fmt.Sprintf(" attempts=%d", it.Attempts)
		}
		if it.Error != "" {
			line += " err=" + it.Error
		}
		cio.printf("%s\n", line)
	}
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

func cmdAssistantServe(args []string, _ *IO) error {
	fs := flag.NewFlagSet("assistant serve", flag.ContinueOnError)
	stateDir := fs.String("state-dir", paths.AssistantStateDirForUser(""), "assistant state directory")
	runDir := paths.AssistantRunDir()
	sockPath := fs.String("socket", paths.AssistantSocketPath(runDir), "assistant Unix socket path")
	sockGroup := fs.String("socket-group", paths.DefaultAssistantGroup, "Unix socket group")
	rpcSock := fs.String("rpc-socket", paths.FleetRPCSocketPath(runDir), "owner fleet-rpc.sock path")
	tpSock := fs.String("toolplane-socket", paths.ToolPlaneSocketPath(runDir), "owner toolplane.sock path")
	rpcTokenPath := fs.String("rpc-token-path", "", "path to assistant rpc.token")
	rpcToken := fs.String("rpc-token", "", "inline RPC bearer token")
	quiet := fs.Bool("quiet", false, "suppress startup logs")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.ServeAssistant(ctx, server.AssistantDaemonOpts{
		StateRoot:           *stateDir,
		SocketPath:          *sockPath,
		SocketGroup:         *sockGroup,
		FleetRPCSocket:      *rpcSock,
		ToolPlaneSocketPath: *tpSock,
		RPCTokenPath:        *rpcTokenPath,
		RPCToken:            *rpcToken,
		Quiet:               *quiet,
	})
}

func cmdAssistantOpen(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant open", flag.ContinueOnError)
	port := fs.Int("port", paths.APIPort(), "local fleet serve port")
	printOnly := fs.Bool("print-only", false, "print the URL without launching a browser")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	tokPath := paths.AdminTokenPath(paths.StateDir())
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		return fmt.Errorf("read %s: %w (ensure fleet serve or `fleet assistant user create` has initialized admin.token)", tokPath, err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return fmt.Errorf("empty admin token in %s", tokPath)
	}
	authURL := fmt.Sprintf("http://127.0.0.1:%d/v1/auth/local?token=%s", *port, url.QueryEscape(tok))
	cio.printf("%s\n", authURL)
	if !*printOnly && runtime.GOOS == "darwin" {
		_ = exec.Command("open", authURL).Start()
	}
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

func cmdAssistantNodeInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant node-install", flag.ContinueOnError)
	backendFlag := fs.String("backend", agents.BackendAuto, "default terminal backend (auto|rex|tmux)")
	policyFlag := fs.String("policy", "", "fallback permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet assistant node-install [--backend auto|rex|tmux] [--policy auto|bypass|safe]")
	}
	backendDesc, pathEnv, err := installNodeLaunchAgent(*backendFlag, *policyFlag, "assistant node-install")
	if err != nil {
		return err
	}
	cio.info(fmt.Sprintf("installed and started %s (logged-in user agent)", paths.NodeLabel))

	if api, aErr := client.ResolveAPI(""); aErr == nil {
		lhName := detectLighthouseDeviceName(api)
		connected, inDefault := waitForNodeOnline(api, lhName)
		if connected {
			cio.info(fmt.Sprintf("lighthouse node online (%s)", cmp.Or(lhName, "lighthouse")))
		} else {
			cio.info(fmt.Sprintf("node LaunchAgent loaded; waiting for connection (check %s)", nodeLogPath()))
		}
		if inDefault {
			cio.info(fmt.Sprintf("note: %s is in agent default_devices; remove it if normal coding spawns should stay on laptops", lhName))
		} else {
			cio.info("isolated from agent default_devices (only explicit lighthouse spawns run here)")
		}
	}
	reportNodeReadiness(cio, backendDesc, pathEnv)
	return nil
}

func cmdAssistantNodeUninstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant node-uninstall", flag.ContinueOnError)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet assistant node-uninstall")
	}
	if err := requireNotRoot("assistant node-uninstall"); err != nil {
		return err
	}
	if err := system.UninstallUserAgent(paths.NodeLabel); err != nil {
		return err
	}
	_ = system.UninstallUserAgent(paths.AgentWorkerLabel)
	_ = system.UninstallUserAgent(paths.AgentRelayLabel)
	_ = system.UninstallUserAgent(paths.SlackerWorkerLabel)
	cio.info("uninstalled " + paths.NodeLabel)
	return nil
}
