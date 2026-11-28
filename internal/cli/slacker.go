package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/slacker"
	"github.com/bdatdo0601/fleet/internal/system"
	"github.com/bdatdo0601/fleet/internal/worker"
)

func slackerUsageText() string {
	return `usage: fleet slacker <subcommand> [options]

Setup & Config:
  manifest  [--format yaml|json]        print Slack App Manifest
  setup     [--account ID] [options]    guided Slack app, OAuth, and 1Password setup
  config                                show redacted Slacker configuration
  accounts                              list configured Slack accounts
  account   rm NAME                     delete a non-default Slack account and its mappings
  map       channel|emoji|ls ...        manage Slack channel and emoji mappings

Agent Read & Send:
  channels  [--account ID] [--all] [--limit N] [--json]
                                        list configured Slack accounts and mapped (or all) channels
  read      [--account ID] [--channel ID] [--thread TS] [--query Q] [--limit N] [--json]
                                        read Slack messages, threads, or search results
  send      --channel ID [--account ID] [--thread TS] (--text TEXT | -) [--json]
                                        send a Slack message or thread reply

Runtime & Service (lighthouse Socket Mode listener):
  listen                                run the lighthouse Slack Socket Mode listener(s)
  install                               set up and start the lighthouse Socket Mode listener
  start                                 enable and run the lighthouse Socket Mode listener
  stop                                  halt the lighthouse Socket Mode listener
  status                                show listener status and configured accounts
  logs      [--lines N]                 tail lighthouse listener logs
  cleanup   [--uninstall] [--dry-run] [--yes]
                                        clean local listener lock (and optionally uninstall service)

Note: Agent workers, job queues, and machine routing now live under 'fleet agents <worker|jobs|routing>'.
`
}

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func slackClientForCLI(baseURL string) *slacker.SlackClient {
	return &slacker.SlackClient{
		BaseURL: cmp.Or(baseURL, os.Getenv("FLEET_SLACK_API_URL")),
	}
}

func cmdSlackerManifest(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker manifest", flag.ContinueOnError)
	format := fs.String("format", "yaml", "manifest format (yaml|json)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker manifest [--format yaml|json]")
	}
	switch strings.ToLower(*format) {
	case "yaml", "yml":
		_, _ = io.WriteString(cio.Stdout, slacker.ManifestYAML())
	case "json":
		_, _ = io.WriteString(cio.Stdout, slacker.ManifestJSON())
	default:
		return fmt.Errorf("unknown format %q (expected yaml or json)", *format)
	}
	return nil
}

func readTokenPairFromOPItem(cio *IO, opItem string) (string, string, string, string, error) {
	var appRef, userRef string
	if strings.HasPrefix(opItem, "op://") {
		base := strings.TrimRight(opItem, "/")
		appRef = base + "/app_token"
		userRef = base + "/user_token"
	} else {
		appRef = "op://" + opItem + "/app_token"
		userRef = "op://" + opItem + "/user_token"
	}
	appTok, err := cio.readOPRef(appRef)
	if err != nil {
		return "", "", "", "", err
	}
	userTok, err := cio.readOPRef(userRef)
	if err != nil {
		return "", "", "", "", err
	}
	return appTok, userTok, appRef, userRef, nil
}

func parseCommaList(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseChannelSpec(raw string) (slacker.ChannelMapping, error) {
	cid, rest, ok := strings.Cut(raw, "=")
	if !ok {
		return slacker.ChannelMapping{}, fmt.Errorf("invalid --channel %q (expected CHANNEL_ID=DEVICE[,DEVICE2...]:[REPO_PATH])", raw)
	}
	devPart, repo, ok := strings.Cut(rest, ":")
	if !ok || strings.TrimSpace(cid) == "" || strings.TrimSpace(devPart) == "" {
		return slacker.ChannelMapping{}, fmt.Errorf("invalid --channel %q (expected CHANNEL_ID=DEVICE[,DEVICE2...]:[REPO_PATH])", raw)
	}
	devs := parseCommaList(devPart)
	if len(devs) == 0 {
		return slacker.ChannelMapping{}, fmt.Errorf("invalid --channel %q (expected at least one device)", raw)
	}
	singleDev := ""
	if len(devs) == 1 {
		singleDev = devs[0]
	}
	return slacker.ChannelMapping{
		ChannelID: strings.TrimSpace(cid),
		Device:    singleDev,
		Devices:   devs,
		RepoPath:  strings.TrimSpace(repo),
	}, nil
}

func parseEmojiSpec(raw string) (string, string, error) {
	em, hRaw, ok := strings.Cut(raw, "=")
	if !ok {
		return "", "", fmt.Errorf("invalid --emoji %q (expected EMOJI=claude|agy|codex)", raw)
	}
	emoji := slacker.NormalizeEmoji(em)
	h, hOK := session.NormalizeHarness(hRaw)
	if emoji == "" || !hOK {
		return "", "", fmt.Errorf("invalid --emoji %q (expected EMOJI=claude|agy|codex)", raw)
	}
	return emoji, h, nil
}

type resolvedTokens struct {
	appTok  string
	userTok string
	botTok  string
	appRef  string
	userRef string
	botRef  string
}

func resolveSetupTokens(cio *IO, curAcct slacker.AccountView, opItem, appOPRef, userOPRef, botOPRef string) (resolvedTokens, error) {
	var out resolvedTokens
	var err error
	if opItem != "" {
		out.appTok, out.userTok, out.appRef, out.userRef, err = readTokenPairFromOPItem(cio, opItem)
		if err != nil {
			return out, err
		}
	}
	if appOPRef != "" && out.appTok == "" {
		out.appRef = appOPRef
		if out.appTok, err = cio.readOPRef(appOPRef); err != nil {
			return out, err
		}
	}
	if userOPRef != "" && out.userTok == "" {
		out.userRef = userOPRef
		if out.userTok, err = cio.readOPRef(userOPRef); err != nil {
			return out, err
		}
	}
	if botOPRef != "" {
		out.botRef = botOPRef
		if out.botTok, err = cio.readOPRef(botOPRef); err != nil {
			return out, err
		}
	}
	if out.appTok == "" {
		prompt := "Slack App-Level Token (xapp-...): "
		if curAcct.HasAppToken {
			prompt = fmt.Sprintf("Slack App-Level Token (Enter to keep %s): ", curAcct.AppTokenHint)
		}
		if out.appTok, err = cio.askSecret(prompt); err != nil {
			return out, err
		}
	}
	if out.userTok == "" {
		prompt := "Slack User OAuth Token (xoxp-...): "
		if curAcct.HasUserToken {
			prompt = fmt.Sprintf("Slack User OAuth Token (Enter to keep %s): ", curAcct.UserTokenHint)
		}
		if out.userTok, err = cio.askSecret(prompt); err != nil {
			return out, err
		}
	}
	return out, nil
}

func mergeSetupMappings(curCfg slacker.ConfigView, acctID string, chanSpecs, emojiSpecs []string) (map[string]slacker.ChannelMapping, map[string]string, error) {
	channels := curCfg.Channels
	if channels == nil {
		channels = map[string]slacker.ChannelMapping{}
	}
	for _, raw := range chanSpecs {
		m, pErr := parseChannelSpec(raw)
		if pErr != nil {
			return nil, nil, pErr
		}
		m.Account = acctID
		channels[slacker.ChannelKey(acctID, m.ChannelID)] = m
	}

	emojis := curCfg.Emojis
	if len(emojis) == 0 && len(emojiSpecs) == 0 {
		emojis = slacker.DefaultEmojis()
	} else if emojis == nil {
		emojis = map[string]string{}
	}
	for _, raw := range emojiSpecs {
		em, h, pErr := parseEmojiSpec(raw)
		if pErr != nil {
			return nil, nil, pErr
		}
		emojis[em] = h
	}
	return channels, emojis, nil
}

func verifySetupTokens(cio *IO, slackAPI, userID string, toks resolvedTokens, prevUserID string) (authUserID, authUserName, teamID, teamName string, err error) {
	authUserID = cmp.Or(userID, prevUserID)
	sc := slackClientForCLI(slackAPI)
	if toks.userTok != "" {
		authRes, aErr := sc.AuthTest(context.Background(), toks.userTok)
		if aErr != nil {
			return "", "", "", "", fmt.Errorf("slack auth.test failed: %w", aErr)
		}
		authUserID = cmp.Or(userID, authRes.UserID, authUserID)
		authUserName, teamID, teamName = authRes.User, authRes.TeamID, authRes.Team
		cio.info(fmt.Sprintf("verified Slack user %s (%s) in workspace %s", authRes.User, authUserID, cmp.Or(teamName, teamID)))
	}
	if toks.botTok != "" {
		if _, bErr := sc.AuthTest(context.Background(), toks.botTok); bErr != nil {
			return "", "", "", "", fmt.Errorf("slack bot auth.test failed: %w", bErr)
		}
		cio.info("verified Slack Bot OAuth token")
	}
	if toks.appTok != "" {
		if _, oErr := sc.OpenSocketURL(context.Background(), toks.appTok); oErr != nil {
			return "", "", "", "", fmt.Errorf("slack apps.connections.open failed: %w", oErr)
		}
		cio.info("verified Slack Socket Mode app-level token")
	}
	return authUserID, authUserName, teamID, teamName, nil
}

func cmdSlackerSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker setup", flag.ContinueOnError)
	accountFlag := fs.String("account", slacker.DefaultAccountID, "Slack account ID (e.g. default, personal, work)")
	appOPRef := fs.String("app-token-op-ref", "", "1Password secret ref for Slack app-level token (xapp-...)")
	userOPRef := fs.String("user-token-op-ref", "", "1Password secret ref for Slack user OAuth token (xoxp-...)")
	botOPRef := fs.String("bot-token-op-ref", "", "1Password secret ref for optional Slack bot OAuth token (xoxb-...)")
	opItem := fs.String("op-item", "", "1Password item (Vault/Item) containing app_token and user_token fields")
	userID := fs.String("user-id", "", "authorized Slack user ID (auto-detected via auth.test if omitted)")
	slackAPI := fs.String("slack-api-url", "", "Slack Web API base URL override")
	noVerify := fs.Bool("no-verify", false, "skip Slack API auth.test / apps.connections.open verification")
	printManifest := fs.Bool("print-manifest", false, "print the Slack App Manifest YAML before setup")
	allowUnmapped := fs.Bool("allow-unmapped-send", false, "allow agents to post to unmapped channels on this account")
	disable := fs.Bool("disable", false, "save account with enabled=false")
	var chanSpecs, emojiSpecs multiStringFlag
	fs.Var(&chanSpecs, "channel", "channel mapping CHANNEL_ID=DEVICE:REPO_PATH (repeatable)")
	fs.Var(&emojiSpecs, "emoji", "emoji mapping EMOJI=claude|agy|codex (repeatable)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	acctID, err := slacker.NormalizeAccountID(*accountFlag)
	if err != nil {
		return err
	}

	if *printManifest {
		cio.printf("Create a Slack app from this manifest at https://api.slack.com/apps (Create New App -> From a manifest):\n\n%s\n", slacker.ManifestYAML())
	} else {
		cio.info("Slack setup: create an app with `fleet slacker manifest`, enable Socket Mode (xapp-...), and install User OAuth (xoxp-...).")
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var curResp struct {
		Config slacker.ConfigView `json:"config"`
	}
	_ = client.Call(api, http.MethodGet, "/v1/slacker/config", nil, 15*time.Second, nil, &curResp)
	curAcct := curResp.Config.Accounts[acctID]

	toks, err := resolveSetupTokens(cio, curAcct, *opItem, *appOPRef, *userOPRef, *botOPRef)
	if err != nil {
		return err
	}

	authUserID := cmp.Or(*userID, curAcct.AuthorizedUserID)
	var authUserName, teamID, teamName string
	if !*noVerify {
		authUserID, authUserName, teamID, teamName, err = verifySetupTokens(cio, *slackAPI, *userID, toks, curAcct.AuthorizedUserID)
		if err != nil {
			return err
		}
	}

	channels, emojis, err := mergeSetupMappings(curResp.Config, acctID, chanSpecs, emojiSpecs)
	if err != nil {
		return err
	}

	payload := map[string]any{
		"account":            acctID,
		"enabled":            !*disable,
		"authorized_user_id": authUserID,
		"channels":           channels,
		"emojis":             emojis,
		"verify":             false,
		"app_token_op_ref":   toks.appRef,
		"user_token_op_ref":  toks.userRef,
		"bot_token_op_ref":   toks.botRef,
		"authorized_user":    authUserName,
		"team_id":            teamID,
		"team_name":          teamName,
	}
	if *allowUnmapped {
		payload["allow_unmapped_send"] = true
	}
	if toks.appTok != "" {
		payload["app_token"] = toks.appTok
	}
	if toks.userTok != "" {
		payload["user_token"] = toks.userTok
	}
	if toks.botTok != "" {
		payload["bot_token"] = toks.botTok
	}

	var saved struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/slacker/config", payload, 30*time.Second, nil, &saved); err != nil {
		return err
	}
	printSlackerConfig(cio, saved.Config)
	cio.info("next: run `fleet slacker install` on the lighthouse and each target Mac")
	return nil
}

func printSlackerConfig(cio *IO, cfg slacker.ConfigView) {
	cio.printf("accounts:        %d\n", len(cfg.Accounts))
	for _, id := range slices.Sorted(maps.Keys(cfg.Accounts)) {
		a := cfg.Accounts[id]
		cio.printf("  [%s] enabled=%v configured=%v user=%s (%s) app=%s user_tok=%s bot=%s unmapped_send=%v\n",
			id, a.Enabled, a.Configured, cmp.Or(a.AuthorizedUserID, "-"), cmp.Or(a.AuthorizedUser, a.TeamName, "-"),
			cmp.Or(a.AppTokenHint, "-"), cmp.Or(a.UserTokenHint, "-"), cmp.Or(a.BotTokenHint, "-"), a.AllowUnmappedSend)
	}
	cio.printf("channels:        %d\n", len(cfg.Channels))
	for _, k := range slices.Sorted(maps.Keys(cfg.Channels)) {
		ch := cfg.Channels[k]
		acct := cmp.Or(ch.Account, slacker.DefaultAccountID)
		devs := ch.Devices
		if len(devs) == 0 && ch.Device != "" {
			devs = []string{ch.Device}
		}
		target := "default"
		if len(devs) > 0 {
			target = strings.Join(devs, ",")
		}
		repo := cmp.Or(ch.RepoPath, "<workspace>")
		extra := ""
		if ch.Strategy != "" {
			extra += " strategy=" + ch.Strategy
		}
		if ch.Policy != "" {
			extra += " policy=" + ch.Policy
		}
		cio.printf("  [%s] %s -> %s:%s (tmux=%v%s)\n", acct, ch.ChannelID, target, repo, ch.UseTmux, extra)
	}
	cio.printf("emojis:          %d\n", len(cfg.Emojis))
	for _, em := range slices.Sorted(maps.Keys(cfg.Emojis)) {
		cio.printf("  :%s: -> %s\n", em, cfg.Emojis[em])
	}
}

func applySlackerMapChannel(args []string, cfg *slacker.ConfigView, payload map[string]any) error {
	fs := flag.NewFlagSet("slacker map channel", flag.ContinueOnError)
	accountFlag := fs.String("account", slacker.DefaultAccountID, "Slack account ID")
	devicesFlag := fs.String("devices", "", "comma-separated target devices (defaults to global agent default_devices when omitted)")
	strategyFlag := fs.String("strategy", "", "routing strategy override (least_agents|round_robin)")
	policyFlag := fs.String("policy", "", "permission policy override (auto|bypass|safe)")
	repoFlag := fs.String("repo", "", "repo path or subpath relative to machine workspace_dir")
	chName := fs.String("name", "", "optional Slack channel name label")
	useTmux := fs.Bool("tmux", false, "force tmux for this channel")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	acctID, err := slacker.NormalizeAccountID(*accountFlag)
	if err != nil {
		return err
	}
	if len(pos) == 2 && pos[0] == "rm" {
		delete(cfg.Channels, pos[1])
		delete(cfg.Channels, slacker.ChannelKey(acctID, pos[1]))
	} else {
		if len(pos) < 1 || len(pos) > 3 {
			return fmt.Errorf("usage: fleet slacker map channel [--account ID] CHANNEL_ID [DEVICE[,DEVICE2...]] [REPO_PATH] [--devices D1,D2] [--strategy least_agents|round_robin] [--policy auto|bypass|safe] [--repo PATH] [--name NAME] [--tmux] | rm [--account ID] CHANNEL_ID")
		}
		var devs []string
		if len(pos) >= 2 {
			devs = parseCommaList(pos[1])
		}
		if *devicesFlag != "" {
			devs = parseCommaList(*devicesFlag)
		}
		repo := strings.TrimSpace(*repoFlag)
		if len(pos) == 3 {
			repo = strings.TrimSpace(pos[2])
		}
		strat, sErr := agents.NormalizeStrategy(*strategyFlag)
		if sErr != nil {
			return sErr
		}
		pol, polErr := agents.NormalizePolicy(*policyFlag)
		if polErr != nil {
			return polErr
		}
		singleDev := ""
		if len(devs) == 1 {
			singleDev = devs[0]
		}
		key := slacker.ChannelKey(acctID, pos[0])
		cfg.Channels[key] = slacker.ChannelMapping{
			Account:     acctID,
			ChannelID:   pos[0],
			ChannelName: *chName,
			Device:      singleDev,
			Devices:     devs,
			Strategy:    strat,
			Policy:      pol,
			RepoPath:    repo,
			UseTmux:     *useTmux,
		}
	}
	payload["channels"] = cfg.Channels
	payload["emojis"] = cfg.Emojis
	return nil
}

func applySlackerMapEmoji(args []string, cfg *slacker.ConfigView, payload map[string]any) error {
	switch {
	case len(args) == 3 && args[1] == "rm":
		delete(cfg.Emojis, slacker.NormalizeEmoji(args[2]))
	case len(args) == 3:
		h, ok := session.NormalizeHarness(args[2])
		if !ok {
			return fmt.Errorf("unknown harness %q (expected claude, agy, or codex)", args[2])
		}
		cfg.Emojis[slacker.NormalizeEmoji(args[1])] = h
	default:
		return fmt.Errorf("usage: fleet slacker map emoji EMOJI claude|agy|codex | rm EMOJI")
	}
	payload["channels"] = cfg.Channels
	payload["emojis"] = cfg.Emojis
	return nil
}

func cmdSlackerMap(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet slacker map <ls|channel|emoji>")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var cur struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/slacker/config", nil, 15*time.Second, nil, &cur); err != nil {
		return err
	}
	cfg := cur.Config
	if cfg.Channels == nil {
		cfg.Channels = map[string]slacker.ChannelMapping{}
	}
	if cfg.Emojis == nil {
		cfg.Emojis = map[string]string{}
	}

	payload := map[string]any{}
	switch args[0] {
	case "ls":
		if err := parseFlagsNoPositional("slacker map ls", args[1:]); err != nil {
			return err
		}
		printSlackerConfig(cio, cfg)
		return nil
	case "channel":
		err = applySlackerMapChannel(args[1:], &cfg, payload)
	case "emoji":
		err = applySlackerMapEmoji(args, &cfg, payload)
	default:
		return fmt.Errorf("usage: fleet slacker map <ls|channel|emoji>")
	}
	if err != nil {
		return err
	}

	var updated struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/slacker/config", payload, 15*time.Second, nil, &updated); err != nil {
		return err
	}
	printSlackerConfig(cio, updated.Config)
	return nil
}

func cmdSlackerListen(args []string, cio *IO) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: fleet slacker listen")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return slacker.RunListener(ctx, slacker.ListenerOpts{
		Stderr: cio.Stderr,
	})
}

func cmdSlackerWorker(args []string, cio *IO) error {
	_, _ = fmt.Fprintln(cio.Stderr, "warning: 'fleet slacker worker' is deprecated; run 'fleet agents worker install' to migrate to fleet-worker")
	fs := flag.NewFlagSet("slacker worker", flag.ContinueOnError)
	once := fs.Bool("once", false, "poll once and exit")
	pollTimeout := fs.Float64("poll-timeout", 30.0, "long-poll seconds per request")
	useRex := fs.Bool("use-rex", false, "force Rex for launched sessions (runs agy CLI in Rex instead of Antigravity app)")
	useTmux := fs.Bool("use-tmux", false, "force tmux for launched sessions")
	policyFlag := fs.String("policy", "", "fallback permission policy when job policy is unset (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker worker [--once] [--poll-timeout S] [--use-rex | --use-tmux] [--policy auto|bypass|safe]")
	}
	if *useRex && *useTmux {
		return fmt.Errorf("--use-rex and --use-tmux cannot be combined")
	}
	pol, err := session.ParsePolicy(*policyFlag, session.PolicyAuto)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return worker.RunWorker(ctx, worker.Opts{
		Once:             *once,
		PollTimeout:      *pollTimeout,
		UseRex:           *useRex,
		UseTmux:          *useTmux,
		Policy:           pol,
		RefreshShellPath: true,
		Stdout:           cio.Stdout,
		Stderr:           cio.Stderr,
	})
}

func isSlackerLighthouse() bool {
	if node, nErr := client.LoadNode(); nErr == nil {
		return strings.HasPrefix(node.API, "http://127.0.0.1")
	}
	_, sErr := os.Stat(filepath.Join(paths.StateDir(), "fleet.db"))
	return sErr == nil
}

func slackerWorkerLogPath() string {
	return filepath.Join(paths.SlackerLocalStateDir(), "worker.log")
}

func cmdSlackerServiceInstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("slacker install", args); err != nil {
		return err
	}
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return err
	}
	if err := requireNotRoot("slacker install"); err != nil {
		return err
	}
	stateDir := paths.StateDir()
	owner := currentUsername()
	if err := system.InstallSlackerDaemon(instBin, owner, stateDir, stateDir); err != nil {
		return err
	}
	cio.info("installed and started " + paths.SlackerLabel)
	return nil
}

func cmdSlackerServiceControl(args []string, start bool, cio *IO) error {
	return controlLaunchdService("slacker", paths.SlackerLabel, false, start, args, cio)
}

func cmdSlackerStatus(args []string, cio *IO) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: fleet slacker status")
	}
	if isSlackerLighthouse() {
		st := "NOT loaded"
		if system.LaunchdLoaded(paths.SlackerLabel) {
			st = "loaded"
		}
		cio.printf("%-44s %s\n", paths.SlackerLabel+":", st)
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var stRes struct {
		Config   slacker.ConfigView      `json:"config"`
		Runtimes []slacker.RuntimeStatus `json:"runtimes"`
		Counts   map[string]int          `json:"counts"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/slacker/status", nil, 15*time.Second, nil, &stRes); err != nil {
		cio.printf("lighthouse slacker API: %v\n", err)
		return nil
	}
	cio.printf("enabled: %v · configured: %v · slack_jobs(queued=%d launched=%d failed=%d)\n",
		stRes.Config.Enabled, stRes.Config.Configured,
		stRes.Counts["queued"], stRes.Counts["launched"], stRes.Counts["failed"])
	for _, rt := range stRes.Runtimes {
		cio.printf("  %-18s connected=%v updated=%s err=%s\n", rt.Role, rt.Connected, ago(&rt.UpdatedAt), cmp.Or(rt.LastError, "-"))
	}
	return nil
}

func tailLocalFile(path string, lines int, w io.Writer) error {
	if lines <= 0 {
		return fmt.Errorf("lines must be positive")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()
	if size == 0 {
		return nil
	}
	var lastByte [1]byte
	if _, err := f.ReadAt(lastByte[:], size-1); err != nil {
		return err
	}
	hasTrailingNL := lastByte[0] == '\n'
	pos := size
	if hasTrailingNL {
		pos--
	}
	var start int64
	if pos > 0 {
		const chunkSize = int64(4096)
		buf := make([]byte, chunkSize)
		seen := 0
		for pos > 0 {
			readSize := min(chunkSize, pos)
			pos -= readSize
			if _, err := f.ReadAt(buf[:readSize], pos); err != nil {
				return err
			}
			for i := int(readSize) - 1; i >= 0; i-- {
				if buf[i] == '\n' {
					seen++
					if seen == lines {
						start = pos + int64(i) + 1
						pos = 0
						break
					}
				}
			}
		}
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(w, f); err != nil {
		return err
	}
	if !hasTrailingNL {
		_, err = io.WriteString(w, "\n")
		return err
	}
	return nil
}

func cmdSlackerLogs(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker logs", flag.ContinueOnError)
	lines := fs.Int("lines", 100, "number of lines")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker logs [--lines N]")
	}
	if *lines <= 0 {
		return fmt.Errorf("--lines must be positive")
	}
	localLog := filepath.Join(paths.StateDir(), "slacker.log")
	if _, err := os.Stat(localLog); err == nil {
		return tailLocalFile(localLog, *lines, cio.Stdout)
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		Lines []string `json:"lines"`
	}
	if err := client.Call(api, http.MethodGet, fmt.Sprintf("/v1/logs?name=slacker&lines=%d", *lines), nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	for _, ln := range res.Lines {
		_, _ = fmt.Fprintln(cio.Stdout, ln)
	}
	return nil
}

func cmdSlackerCleanup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker cleanup", flag.ContinueOnError)
	uninstall := fs.Bool("uninstall", false, "stop and remove slacker listener service")
	dryRun := fs.Bool("dry-run", false, "preview cleanup without modifying files or services")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker cleanup [--uninstall] [--dry-run] [--yes]")
	}

	listenerLock := filepath.Join(paths.StateDir(), "slacker-listener.lock")
	isLighthouse := isSlackerLighthouse()

	if !*dryRun && !*yes {
		if err := cio.confirm("Clean up slacker listener lock/service (active sessions and repos will be preserved)?"); err != nil {
			return err
		}
	}

	if *dryRun {
		cio.printf("dry-run: would preserve all active tmux/Rex sessions and repositories\n")
		if isLighthouse {
			cio.printf("dry-run: would remove %s\n", listenerLock)
		}
		if *uninstall && isLighthouse {
			cio.printf("dry-run: would stop and uninstall %s\n", paths.SlackerLabel)
		}
		return nil
	}

	if *uninstall && isLighthouse {
		if err := system.UninstallDaemon(paths.SlackerLabel); err != nil {
			return err
		}
		cio.info("uninstalled " + paths.SlackerLabel)
	}

	if isLighthouse {
		_ = os.Remove(listenerLock)
	}
	cio.info("cleaned local slacker listener state (active sessions and repos preserved)")
	return nil
}

func cmdSlackerService(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet slacker service <install|start|stop|status|logs> [options]")
	}
	switch args[0] {
	case "install":
		return cmdSlackerServiceInstall(args[1:], cio)
	case "start":
		return cmdSlackerServiceControl(args[1:], true, cio)
	case "stop":
		return cmdSlackerServiceControl(args[1:], false, cio)
	case "status":
		return cmdSlackerStatus(args[1:], cio)
	case "logs":
		return cmdSlackerLogs(args[1:], cio)
	default:
		return fmt.Errorf("unknown slacker service subcommand %q", args[0])
	}
}

func cmdSlackerConfig(rest []string, cio *IO) error {
	if len(rest) > 0 {
		return fmt.Errorf("usage: fleet slacker config")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/slacker/config", nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	printSlackerConfig(cio, resp.Config)
	return nil
}

func cmdSlackerAccounts(args []string, cio *IO) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: fleet slacker accounts")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/slacker/config", nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	rows := [][]string{{"ACCOUNT", "ENABLED", "CONFIGURED", "USER", "TEAM", "BOT", "UNMAPPED SEND"}}
	for _, id := range slices.Sorted(maps.Keys(resp.Config.Accounts)) {
		a := resp.Config.Accounts[id]
		rows = append(rows, []string{
			id,
			strconv.FormatBool(a.Enabled),
			strconv.FormatBool(a.Configured),
			cmp.Or(a.AuthorizedUser, a.AuthorizedUserID, "-"),
			cmp.Or(a.TeamName, a.TeamID, "-"),
			cmp.Or(a.BotTokenHint, "-"),
			strconv.FormatBool(a.AllowUnmappedSend),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdSlackerAccount(args []string, cio *IO) error {
	if len(args) != 2 || args[0] != "rm" {
		return fmt.Errorf("usage: fleet slacker account rm NAME")
	}
	acctID, err := slacker.NormalizeAccountID(args[1])
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var saved struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/slacker/config", map[string]any{
		"delete_account": acctID,
	}, 15*time.Second, nil, &saved); err != nil {
		return err
	}
	printSlackerConfig(cio, saved.Config)
	return nil
}

func cmdSlackerChannels(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker channels", flag.ContinueOnError)
	acctFlag := fs.String("account", "", "Slack account ID (optional)")
	includeAll := fs.Bool("all", false, "also query Slack users.conversations")
	limit := fs.Int("limit", 100, "max channels when --all is set")
	jsonOut := fs.Bool("json", false, "output raw JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker channels [--account ID] [--all] [--limit N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *acctFlag != "" {
		q.Set("account", *acctFlag)
	}
	if *includeAll {
		q.Set("include_all", "true")
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var res struct {
		Accounts       []slacker.AccountView      `json:"accounts"`
		MappedChannels []slacker.ChannelMapping   `json:"mapped_channels"`
		Account        string                     `json:"account,omitempty"`
		Channels       []slacker.SlackChannelInfo `json:"channels,omitempty"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/slacker/channels"+qs, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("accounts: %d · mapped_channels: %d\n", len(res.Accounts), len(res.MappedChannels))
	for _, ch := range res.MappedChannels {
		cio.printf("  [%s] %s (%s) -> %s:%s\n", cmp.Or(ch.Account, slacker.DefaultAccountID), ch.ChannelID, cmp.Or(ch.ChannelName, "-"), cmp.Or(strings.Join(ch.Devices, ","), ch.Device, "default"), cmp.Or(ch.RepoPath, "<workspace>"))
	}
	if len(res.Channels) > 0 {
		cio.printf("slack_channels (%s): %d\n", res.Account, len(res.Channels))
		for _, ch := range res.Channels {
			cio.printf("  %s  #%s  private=%v\n", ch.ID, ch.Name, ch.IsPrivate)
		}
	}
	return nil
}

func cmdSlackerRead(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker read", flag.ContinueOnError)
	acctFlag := fs.String("account", "", "Slack account ID (optional; inferred from mapped channel if omitted)")
	channel := fs.String("channel", "", "Slack channel ID (for history or thread)")
	threadTS := fs.String("thread", "", "parent message timestamp (ts) to read replies")
	query := fs.String("query", "", "Slack search query")
	oldest := fs.String("oldest", "", "oldest Slack timestamp bound")
	latest := fs.String("latest", "", "latest Slack timestamp bound")
	limit := fs.Int("limit", 25, "maximum number of messages")
	jsonOut := fs.Bool("json", false, "output raw JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || (strings.TrimSpace(*channel) == "" && strings.TrimSpace(*query) == "") {
		return fmt.Errorf("usage: fleet slacker read [--account ID] [--channel ID] [--thread TS] [--query Q] [--limit N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *acctFlag != "" {
		q.Set("account", *acctFlag)
	}
	if *channel != "" {
		q.Set("channel", *channel)
	}
	if *threadTS != "" {
		q.Set("thread_ts", *threadTS)
	}
	if *query != "" {
		q.Set("query", *query)
	}
	if *oldest != "" {
		q.Set("oldest", *oldest)
	}
	if *latest != "" {
		q.Set("latest", *latest)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var res slacker.ReadMessagesResult
	if err := client.Call(api, http.MethodGet, "/v1/slacker/messages?"+q.Encode(), nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("account=%s mode=%s channel=%s count=%d\n", res.Account, res.Mode, cmp.Or(res.ChannelName, res.ChannelID, "-"), len(res.Messages))
	for _, m := range res.Messages {
		who := cmp.Or(m.AuthorName, m.User, "unknown")
		ch := cmp.Or(m.ChannelName, m.ChannelID, res.ChannelID)
		cio.printf("[%s] (%s %s) %s\n", m.TS, who, ch, strings.TrimSpace(m.Text))
	}
	return nil
}

func cmdSlackerSend(args []string, cio *IO) error {
	fs := flag.NewFlagSet("slacker send", flag.ContinueOnError)
	acctFlag := fs.String("account", "", "Slack account ID (optional; inferred from mapped channel if omitted)")
	channel := fs.String("channel", "", "target Slack channel ID")
	threadTS := fs.String("thread", "", "optional parent message timestamp (ts) for thread replies")
	textFlag := fs.String("text", "", "message text (pass '-' positionally to read from stdin)")
	jsonOut := fs.Bool("json", false, "output raw JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	text := *textFlag
	if len(pos) == 1 && pos[0] == "-" && text == "" {
		raw, rErr := io.ReadAll(cio.Stdin)
		if rErr != nil {
			return rErr
		}
		text = strings.TrimRight(string(raw), "\r\n")
	} else if len(pos) > 0 {
		return fmt.Errorf("usage: fleet slacker send --channel ID [--account ID] [--thread TS] (--text TEXT | -) [--json]")
	}
	if strings.TrimSpace(*channel) == "" || strings.TrimSpace(text) == "" {
		return fmt.Errorf("usage: fleet slacker send --channel ID [--account ID] [--thread TS] (--text TEXT | -) [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	body := map[string]any{
		"channel": *channel,
		"text":    text,
	}
	if *acctFlag != "" {
		body["account"] = *acctFlag
	}
	if *threadTS != "" {
		body["thread_ts"] = *threadTS
	}
	var posted slacker.PostedMessage
	if err := client.Call(api, http.MethodPost, "/v1/slacker/send", body, 15*time.Second, nil, &posted); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, posted)
	}
	cio.printf("sent account=%s channel=%s ts=%s\n", posted.Account, posted.Channel, posted.TS)
	return nil
}

func cmdSlacker(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, slackerUsageText())
		return nil
	}
	sub, rest := args[0], args[1:]
	handlers := map[string]func([]string, *IO) error{
		"manifest": cmdSlackerManifest,
		"setup":    cmdSlackerSetup,
		"config":   cmdSlackerConfig,
		"accounts": cmdSlackerAccounts,
		"account":  cmdSlackerAccount,
		"map":      cmdSlackerMap,
		"channels": cmdSlackerChannels,
		"read":     cmdSlackerRead,
		"send":     cmdSlackerSend,
		"listen":   cmdSlackerListen,
		"worker":   cmdSlackerWorker,
		"service":  cmdSlackerService,
		"cleanup":  cmdSlackerCleanup,
	}
	if fn, ok := handlers[sub]; ok {
		return fn(rest, cio)
	}
	switch sub {
	case "install", "start", "stop", "status", "logs":
		return cmdSlackerService(append([]string{sub}, rest...), cio)
	default:
		return fmt.Errorf("unknown slacker subcommand %q\n\n%s", sub, slackerUsageText())
	}
}
