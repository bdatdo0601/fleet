package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/system"
)

type setupStatusView struct {
	Core      setupCoreStatus      `json:"core"`
	Assistant setupAssistantStatus `json:"assistant"`
	Plugins   setupPluginsStatus   `json:"plugins"`
	NextSteps []string             `json:"next_steps,omitempty"`
}

type setupCoreStatus struct {
	Initialized         bool   `json:"initialized"`
	TLSDomain           string `json:"tls_domain,omitempty"`
	TLS                 bool   `json:"tls"`
	Auth                bool   `json:"auth"`
	AuthPluginInstalled bool   `json:"auth_plugin_installed"`
	Observability       bool   `json:"observability"`
	ToolPlane           bool   `json:"toolplane"`
	Events              bool   `json:"events"`
	Memory              bool   `json:"memory"`
}

type setupAssistantStatus struct {
	Installed  bool `json:"installed"`
	Running    bool `json:"running"`
	Enabled    bool `json:"enabled"`
	Configured bool `json:"configured"`
}

type setupPluginsStatus struct {
	Installed int      `json:"installed"`
	Names     []string `json:"names"`
}

type setupDeps struct {
	stateDir               func() string
	runDir                 func() string
	requireNotRoot         func(string) error
	fetchOverview          func() (map[string]any, error)
	assistantInstalled     func() bool
	restartServe           func() error
	runInit                func([]string, *IO) error
	runTLSSetup            func([]string, *IO) error
	runAuthSetup           func([]string, *IO) error
	runPluginInstall       func([]string, *IO) error
	runPluginSetup         func([]string, *IO) error
	runPluginDoctor        func([]string, *IO) error
	runAssistantUserCreate func([]string, *IO) error
	runAssistantSetup      func([]string, *IO) error
	runAssistantDoctor     func([]string, *IO) error
}

func defaultSetupDeps() setupDeps {
	return setupDeps{
		stateDir:       paths.StateDir,
		runDir:         paths.AssistantRunDir,
		requireNotRoot: requireNotRoot,
		fetchOverview: func() (map[string]any, error) {
			api, err := client.ResolveAPI("")
			if err != nil {
				return nil, err
			}
			var out map[string]any
			if err := client.Call(api, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &out); err != nil {
				return nil, err
			}
			return out, nil
		},
		assistantInstalled: func() bool {
			return system.DaemonInstalled(paths.AssistantLabel)
		},
		restartServe: func() error {
			if !system.DaemonInstalled(paths.ServeLabel) {
				return nil
			}
			_ = system.StopDaemon(paths.ServeLabel)
			return system.StartDaemon(paths.ServeLabel)
		},
		runInit:                cmdInit,
		runTLSSetup:            cmdTLSSetup,
		runAuthSetup:           cmdAuthSetup,
		runPluginInstall:       cmdPluginInstall,
		runPluginSetup:         cmdPluginSetup,
		runPluginDoctor:        cmdPluginDoctor,
		runAssistantUserCreate: cmdAssistantUserCreate,
		runAssistantSetup:      cmdAssistantSetup,
		runAssistantDoctor:     cmdAssistantDoctor,
	}
}

func setupUsageText() string {
	return `usage: fleet setup [status|core|assistant|plugin] [options]

Modular 3-layer onboarding for Fleet:
  status     show readiness across Core, Assistant, and Plugins (--json)
  core       Layer 1: Nebula mesh, ingress, and optional TLS, Auth, Observability
  assistant  Layer 2: isolated fleet-assistant user, vault, LLM provider, and doctor
  plugin     Layer 3: install, configure secrets, and doctor a Fleet plugin
`
}

func cmdSetup(args []string, cio *IO) error {
	return runSetup(args, cio, defaultSetupDeps())
}

func runSetup(args []string, cio *IO, deps setupDeps) error {
	if len(args) == 0 {
		return runSetupStatus(nil, cio, deps)
	}
	switch args[0] {
	case "-h", "--help", "help":
		cio.printf("%s", setupUsageText())
		return nil
	case "status":
		return runSetupStatus(args[1:], cio, deps)
	case "core":
		return runSetupCore(args[1:], cio, deps)
	case "assistant":
		return runSetupAssistant(args[1:], cio, deps)
	case "plugin":
		return runSetupPlugin(args[1:], cio, deps)
	default:
		return fmt.Errorf("unknown setup subcommand %q\n\n%s", args[0], setupUsageText())
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isCoreBuiltinName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case plugins.PocketIDPluginName, plugins.ObservabilityPluginName:
		return true
	default:
		return false
	}
}

func collectLocalSetupStatus(sd, runDir string, deps setupDeps) setupStatusView {
	view := setupStatusView{
		Plugins: setupPluginsStatus{Names: []string{}},
	}
	if fileExists(filepath.Join(sd, "fleet.db")) {
		view.Core.Initialized = true
		view.Core.ToolPlane = true
		view.Core.Events = fileExists(filepath.Join(sd, "events.db"))
		view.Core.Memory = fileExists(filepath.Join(sd, "memory.db"))
	}
	if dom := detectMeshDomain(sd); dom != "" {
		view.Core.TLSDomain = dom
		view.Core.TLS = true
	}
	if cfg, err := auth.LoadConfig(sd); err == nil && cfg.Enabled {
		view.Core.Auth = true
	}
	if _, err := plugins.LoadOne(sd, plugins.PocketIDPluginName); err == nil {
		view.Core.AuthPluginInstalled = true
	}
	if _, err := plugins.LoadOne(sd, plugins.ObservabilityPluginName); err == nil {
		view.Core.Observability = true
	}
	if installed, err := plugins.LoadAll(sd); err == nil {
		names := make([]string, 0, len(installed))
		for _, p := range installed {
			if isCoreBuiltinName(p.Manifest.Name) {
				continue
			}
			names = append(names, p.Manifest.Name)
		}
		sort.Strings(names)
		view.Plugins.Names = names
		view.Plugins.Installed = len(names)
	}
	view.Assistant.Installed = fileExists(paths.AssistantSocketPath(runDir)) || deps.assistantInstalled()
	return view
}

func mergeOverviewIntoSetupStatus(view *setupStatusView, ov map[string]any) {
	if ov == nil {
		return
	}
	if srv, ok := ov["server"].(map[string]any); ok {
		if dom, _ := srv["tls_domain"].(string); dom != "" && view.Core.TLSDomain == "" {
			view.Core.TLSDomain = dom
			view.Core.TLS = true
		}
	}
	layers, ok := ov["layers"].(map[string]any)
	if !ok {
		return
	}
	if coreMap, ok := layers["core"].(map[string]any); ok {
		if ready, ok := coreMap["ready"].(bool); ok && ready {
			view.Core.Initialized = true
		}
		for _, pair := range []struct {
			key string
			dst *bool
		}{
			{"tls", &view.Core.TLS},
			{"auth", &view.Core.Auth},
			{"auth_plugin_installed", &view.Core.AuthPluginInstalled},
			{"observability", &view.Core.Observability},
			{"toolplane", &view.Core.ToolPlane},
			{"events", &view.Core.Events},
			{"memory", &view.Core.Memory},
		} {
			if v, ok := coreMap[pair.key].(bool); ok {
				*pair.dst = v
			}
		}
	}
	if astMap, ok := layers["assistant"].(map[string]any); ok {
		if v, ok := astMap["installed"].(bool); ok {
			view.Assistant.Installed = view.Assistant.Installed || v
		}
		if v, ok := astMap["running"].(bool); ok {
			view.Assistant.Running = v
		}
		if v, ok := astMap["enabled"].(bool); ok {
			view.Assistant.Enabled = v
		}
		if v, ok := astMap["configured"].(bool); ok {
			view.Assistant.Configured = v
		}
	}
	if plgMap, ok := layers["plugins"].(map[string]any); ok {
		if rawNames, ok := plgMap["names"].([]any); ok {
			names := make([]string, 0, len(rawNames))
			for _, rn := range rawNames {
				if s, ok := rn.(string); ok && s != "" {
					names = append(names, s)
				}
			}
			view.Plugins.Names = names
			view.Plugins.Installed = len(names)
		}
	}
}

func computeSetupNextSteps(view setupStatusView) []string {
	var steps []string
	if !view.Core.Initialized {
		steps = append(steps, "fleet setup core --host lighthouse.example.com --ingress lightsail")
		return steps
	}
	var coreFlags []string
	if !view.Core.TLS {
		coreFlags = append(coreFlags, "--tls-domain fleet.example.com")
	}
	if !view.Core.Auth {
		coreFlags = append(coreFlags, "--with-auth")
	}
	if !view.Core.Observability {
		coreFlags = append(coreFlags, "--with-observability")
	}
	if len(coreFlags) > 0 {
		steps = append(steps, "fleet setup core "+strings.Join(coreFlags, " "))
	}
	if !view.Assistant.Installed || (!view.Assistant.Enabled && !view.Assistant.Configured) {
		steps = append(steps, "fleet setup assistant")
	}
	if view.Plugins.Installed == 0 {
		steps = append(steps, "fleet setup plugin slacker")
	}
	return steps
}

func runSetupStatus(args []string, cio *IO, deps setupDeps) error {
	fs := flag.NewFlagSet("setup status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	view := collectLocalSetupStatus(deps.stateDir(), deps.runDir(), deps)
	if ov, ovErr := deps.fetchOverview(); ovErr == nil {
		mergeOverviewIntoSetupStatus(&view, ov)
	}
	view.NextSteps = computeSetupNextSteps(view)
	if *jsonOut {
		return writeJSONOut(cio.Stdout, view)
	}
	mark := func(ok bool) string {
		if ok {
			return "[ok]"
		}
		return "[--]"
	}
	cio.printf("Layer 1 — Fleet Core\n")
	cio.printf("  %s mesh initialized\n", mark(view.Core.Initialized))
	tlsSuffix := ""
	if view.Core.TLSDomain != "" {
		tlsSuffix = " (" + view.Core.TLSDomain + ")"
	}
	cio.printf("  %s HTTPS & split-DNS%s\n", mark(view.Core.TLS), tlsSuffix)
	cio.printf("  %s Passkey SSO auth (pocket-id installed: %v)\n", mark(view.Core.Auth), view.Core.AuthPluginInstalled)
	cio.printf("  %s observability (VictoriaMetrics/VictoriaLogs)\n", mark(view.Core.Observability))
	cio.printf("  %s tool plane / events / memory\n", mark(view.Core.ToolPlane && view.Core.Events && view.Core.Memory))
	cio.printf("\nLayer 2 — Fleet Assistant\n")
	cio.printf("  %s installed\n", mark(view.Assistant.Installed))
	cio.printf("  %s running\n", mark(view.Assistant.Running))
	cio.printf("  %s configured & enabled\n", mark(view.Assistant.Configured || view.Assistant.Enabled))
	cio.printf("\nLayer 3 — Fleet Plugins\n")
	if view.Plugins.Installed == 0 {
		cio.printf("  [--] none installed\n")
	} else {
		cio.printf("  [ok] %d installed: %s\n", view.Plugins.Installed, strings.Join(view.Plugins.Names, ", "))
	}
	if len(view.NextSteps) > 0 {
		cio.printf("\nNext steps:\n")
		for _, step := range view.NextSteps {
			cio.printf("  %s\n", step)
		}
	}
	return nil
}

func promptYesNo(cio *IO, question string, defaultYes bool) bool {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	ans, err := cio.askLine(fmt.Sprintf("%s %s: ", question, hint))
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		return true
	case "n", "no":
		return false
	case "":
		return defaultYes
	default:
		return false
	}
}

func runSetupCore(args []string, cio *IO, deps setupDeps) error {
	fs := flag.NewFlagSet("setup core", flag.ContinueOnError)
	host := fs.String("host", "", "public DDNS hostname for the lighthouse")
	name := fs.String("name", "", "lighthouse device name (default: lighthouse)")
	port := fs.Int("port", 443, "UDP port for Nebula lighthouse")
	lanIP := fs.String("lan-ip", "", "lighthouse LAN IP")
	ingress := fs.String("ingress", "", "ingress mode: direct or lightsail")
	route53Zone := fs.String("route53-zone", "", "Route 53 hosted zone ID for DDNS")
	awsProfile := fs.String("aws-profile", "", "AWS profile for Route 53 or Lightsail")
	awsRegion := fs.String("aws-region", "", "AWS region for --ingress lightsail")
	proxyStack := fs.String("proxy-stack", "", "CloudFormation stack name for Lightsail proxy")
	proxyBundle := fs.String("proxy-bundle", "", "Lightsail bundle ID")
	tlsDomain := fs.String("tls-domain", "", "enable HTTPS & split-DNS for DOMAIN")
	tlsZoneID := fs.String("tls-zone-id", "", "Route 53 hosted zone ID for TLS")
	tlsAWSProfile := fs.String("tls-aws-profile", "", "AWS profile for TLS DNS-01")
	withAuth := fs.Bool("with-auth", false, "install pocket-id and configure Passkey OIDC SSO")
	authIssuer := fs.String("auth-issuer", "", "OIDC issuer URL override")
	authClientID := fs.String("auth-client-id", "", "OIDC client ID from Pocket ID")
	authClientSecret := fs.String("auth-client-secret", "", "OIDC client secret (optional for PKCE)")
	authCookieDomain := fs.String("auth-cookie-domain", "", "SSO cookie domain override")
	withObs := fs.Bool("with-observability", false, "install built-in observability stack (VictoriaMetrics/VictoriaLogs)")
	yes := fs.Bool("yes", false, "skip interactive prompts and run only requested flags")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if err := deps.requireNotRoot("setup core"); err != nil {
		return err
	}

	sd := deps.stateDir()
	interactive := !*yes && (cio.AskLine != nil || cio.isInteractive())
	if !fileExists(filepath.Join(sd, "fleet.db")) {
		initArgs := buildSetupInitArgs(*host, *name, *port, *lanIP, *ingress, *route53Zone, *awsProfile, *awsRegion, *proxyStack, *proxyBundle)
		if err := deps.runInit(initArgs, cio); err != nil {
			return err
		}
	} else {
		cio.info("core mesh already initialized; skipping fleet init")
	}

	return runSetupCoreModules(coreModuleOpts{
		stateDir:         sd,
		interactive:      interactive,
		tlsDomain:        *tlsDomain,
		tlsZoneID:        cmp.Or(strings.TrimSpace(*tlsZoneID), strings.TrimSpace(*route53Zone)),
		tlsAWSProfile:    cmp.Or(strings.TrimSpace(*tlsAWSProfile), strings.TrimSpace(*awsProfile)),
		withAuth:         *withAuth,
		authIssuer:       *authIssuer,
		authClientID:     *authClientID,
		authClientSecret: *authClientSecret,
		authCookieDomain: *authCookieDomain,
		withObs:          *withObs,
	}, cio, deps)
}

type coreModuleOpts struct {
	stateDir         string
	interactive      bool
	tlsDomain        string
	tlsZoneID        string
	tlsAWSProfile    string
	withAuth         bool
	authIssuer       string
	authClientID     string
	authClientSecret string
	authCookieDomain string
	withObs          bool
}

func runSetupCoreModules(opts coreModuleOpts, cio *IO, deps setupDeps) error {
	domain := strings.TrimSpace(opts.tlsDomain)
	existingDomain := detectMeshDomain(opts.stateDir)
	if domain == "" && existingDomain == "" && opts.interactive {
		if ans, aErr := cio.askLine("Optional HTTPS/split-DNS domain (blank to skip): "); aErr == nil {
			domain = strings.TrimSpace(ans)
		}
	}
	if domain != "" && !strings.EqualFold(domain, existingDomain) {
		tlsArgs := []string{"--domain", domain}
		if opts.tlsZoneID != "" {
			tlsArgs = append(tlsArgs, "--zone-id", opts.tlsZoneID)
		}
		if opts.tlsAWSProfile != "" {
			tlsArgs = append(tlsArgs, "--profile", opts.tlsAWSProfile)
		}
		if err := deps.runTLSSetup(tlsArgs, cio); err != nil {
			return err
		}
		existingDomain = domain
	}

	wantAuth := opts.withAuth
	if !wantAuth && opts.interactive && existingDomain != "" {
		if _, pErr := plugins.LoadOne(opts.stateDir, plugins.PocketIDPluginName); pErr != nil {
			wantAuth = promptYesNo(cio, "Install Passkey SSO (pocket-id) now?", false)
		}
	}
	if wantAuth {
		if err := setupCoreAuthModule(opts.stateDir, existingDomain, opts.authIssuer, opts.authClientID, opts.authClientSecret, opts.authCookieDomain, opts.interactive, cio, deps); err != nil {
			return err
		}
	}

	wantObs := opts.withObs
	if !wantObs && opts.interactive {
		if _, pErr := plugins.LoadOne(opts.stateDir, plugins.ObservabilityPluginName); pErr != nil {
			wantObs = promptYesNo(cio, "Install built-in Observability (VictoriaMetrics/VictoriaLogs) now?", false)
		}
	}
	if wantObs {
		if _, pErr := plugins.LoadOne(opts.stateDir, plugins.ObservabilityPluginName); pErr != nil {
			if err := deps.runPluginInstall([]string{plugins.ObservabilityPluginName}, cio); err != nil {
				return err
			}
		} else {
			cio.info("observability plugin already installed")
		}
	}
	cio.info("Layer 1 (Fleet Core) setup complete. Run 'fleet setup status' to review layers.")
	return nil
}

func buildSetupInitArgs(host, name string, port int, lanIP, ingress, zone, awsProf, awsRegion, proxyStack, proxyBundle string) []string {
	var initArgs []string
	if strings.TrimSpace(host) != "" {
		initArgs = append(initArgs, "--host", strings.TrimSpace(host))
	}
	if strings.TrimSpace(name) != "" {
		initArgs = append(initArgs, "--name", strings.TrimSpace(name))
	}
	if port != 0 && port != 443 {
		initArgs = append(initArgs, "--port", fmt.Sprintf("%d", port))
	}
	for _, kv := range [][2]string{
		{"--lan-ip", lanIP},
		{"--ingress", ingress},
		{"--route53-zone", zone},
		{"--aws-profile", awsProf},
		{"--aws-region", awsRegion},
		{"--proxy-stack", proxyStack},
		{"--proxy-bundle", proxyBundle},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			initArgs = append(initArgs, kv[0], v)
		}
	}
	return initArgs
}

func setupCoreAuthModule(sd, domain, issuer, clientID, clientSecret, cookieDomain string, interactive bool, cio *IO, deps setupDeps) error {
	if _, pErr := plugins.LoadOne(sd, plugins.PocketIDPluginName); pErr != nil {
		if domain == "" && strings.TrimSpace(issuer) == "" {
			return errors.New("--with-auth requires a TLS mesh domain (--tls-domain) or --auth-issuer")
		}
		installArgs := []string{plugins.PocketIDPluginName}
		if domain != "" {
			installArgs = append(installArgs, "--domain", domain)
		}
		if strings.TrimSpace(issuer) != "" {
			installArgs = append(installArgs, "--app-url", strings.TrimSpace(issuer))
		}
		if err := deps.runPluginInstall(installArgs, cio); err != nil {
			return err
		}
	} else {
		cio.info("pocket-id plugin already installed")
	}
	if strings.TrimSpace(clientID) == "" && !interactive {
		authURL := cmp.Or(strings.TrimSpace(issuer), "https://auth."+domain)
		cio.info(fmt.Sprintf("pocket-id ready at %s", authURL))
		if domain != "" {
			cio.info(fmt.Sprintf("create an OIDC client with callback URL https://%s/_fleet/auth/callback", domain))
		}
		cio.info("then run: fleet auth setup --client-id <CLIENT_ID>")
		return nil
	}
	var authArgs []string
	for _, kv := range [][2]string{
		{"--issuer", issuer},
		{"--client-id", clientID},
		{"--client-secret", clientSecret},
		{"--cookie-domain", cookieDomain},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			authArgs = append(authArgs, kv[0], v)
		}
	}
	return deps.runAuthSetup(authArgs, cio)
}

func runSetupAssistant(args []string, cio *IO, deps setupDeps) error {
	fs := flag.NewFlagSet("setup assistant", flag.ContinueOnError)
	userName := fs.String("user", "", "assistant OS username (default: fleet-assistant)")
	groupName := fs.String("group", "", "shared socket group name")
	runDir := fs.String("run-dir", "", "shared Unix socket directory")
	vaultPath := fs.String("vault", "", "primary Markdown vault directory")
	vaultMode := fs.String("vault-mode", "", "vault ACL mode (read_only|read_write)")
	skipVenv := fs.Bool("skip-venv", false, "skip Python venv provisioning")
	skipDaemons := fs.Bool("skip-daemons", false, "skip LaunchDaemon installation")
	untrustedNet := fs.Bool("untrusted-network", false, "allow outbound network in untrusted turns")
	untrustedNetSet := false
	reprovision := fs.Bool("reprovision", false, "re-run OS user provisioning even if already installed")
	apiKey := fs.String("api-key", "", "OpenRouter API key")
	apiKeyOPRef := fs.String("api-key-op-ref", "", "1Password op:// reference for OpenRouter API key")
	opRef := fs.String("op-ref", "", "1Password op:// reference to resolve once into config")
	model := fs.String("model", "", "default chat model")
	fastModel := fs.String("fast-model", "", "fast routing model")
	frontierModel := fs.String("frontier-model", "", "frontier model")
	routingMode := fs.String("routing-mode", "", "routing mode (hybrid|gate|auto|off)")
	zdr := fs.Bool("zdr", false, "enable zero data retention")
	zdrSet := false
	enable := fs.Bool("enable", false, "enable assistant after configuration")
	enableSet := false
	yes := fs.Bool("yes", false, "skip interactive prompts")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "untrusted-network":
			untrustedNetSet = true
		case "zdr":
			zdrSet = true
		case "enable":
			enableSet = true
		}
	})
	if err := deps.requireNotRoot("setup assistant"); err != nil {
		return err
	}
	sd := deps.stateDir()
	if !fileExists(filepath.Join(sd, "fleet.db")) {
		return errors.New("core mesh is not initialized; run 'fleet setup core' first")
	}

	effectiveRunDir := cmp.Or(strings.TrimSpace(*runDir), deps.runDir())
	provisioned := false
	if *reprovision || !deps.assistantInstalled() || !dirExists(effectiveRunDir) {
		userArgs := buildAssistantUserCreateArgs(*userName, *groupName, *runDir, *vaultPath, *vaultMode, *skipVenv, *skipDaemons, untrustedNetSet, *untrustedNet)
		if err := deps.runAssistantUserCreate(userArgs, cio); err != nil {
			return err
		}
		provisioned = true
	} else {
		cio.info("fleet-assistant daemon already installed; skipping user create (pass --reprovision to rebuild)")
	}

	if provisioned || !fileExists(paths.ToolPlaneSocketPath(effectiveRunDir)) || !fileExists(paths.FleetRPCSocketPath(effectiveRunDir)) {
		if err := deps.restartServe(); err != nil {
			cio.printf("warning: restart fleet serve failed: %v\n", err)
		}
	}

	setupArgs, hasCfg := buildAssistantSetupArgs(*apiKey, *apiKeyOPRef, *opRef, *vaultPath, *model, *fastModel, *frontierModel, *routingMode, zdrSet, *zdr, enableSet, *enable)
	interactive := !*yes && (cio.AskLine != nil || cio.isInteractive())
	if hasCfg || interactive {
		if err := deps.runAssistantSetup(setupArgs, cio); err != nil {
			return err
		}
	}
	if err := deps.runAssistantDoctor(nil, cio); err != nil {
		cio.printf("warning: assistant doctor reported issues: %v\n", err)
	}
	return nil
}

func buildAssistantUserCreateArgs(userName, groupName, runDir, vaultPath, vaultMode string, skipVenv, skipDaemons, untrustedNetSet, untrustedNet bool) []string {
	var args []string
	for _, kv := range [][2]string{
		{"--user", userName},
		{"--group", groupName},
		{"--run-dir", runDir},
		{"--vault", vaultPath},
		{"--vault-mode", vaultMode},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			args = append(args, kv[0], v)
		}
	}
	if skipVenv {
		args = append(args, "--skip-venv")
	}
	if skipDaemons {
		args = append(args, "--skip-daemons")
	}
	if untrustedNetSet {
		args = append(args, fmt.Sprintf("--untrusted-network=%v", untrustedNet))
	}
	return args
}

func buildAssistantSetupArgs(apiKey, apiKeyOPRef, opRef, vaultPath, model, fastModel, frontierModel, routingMode string, zdrSet, zdr, enableSet, enable bool) ([]string, bool) {
	var args []string
	for _, kv := range [][2]string{
		{"--api-key", apiKey},
		{"--api-key-op-ref", apiKeyOPRef},
		{"--op-ref", opRef},
		{"--vault", vaultPath},
		{"--model", model},
		{"--fast-model", fastModel},
		{"--frontier-model", frontierModel},
		{"--routing-mode", routingMode},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			args = append(args, kv[0], v)
		}
	}
	if zdrSet {
		args = append(args, fmt.Sprintf("--zdr=%v", zdr))
	}
	hasKey := strings.TrimSpace(apiKey) != "" || strings.TrimSpace(apiKeyOPRef) != "" || strings.TrimSpace(opRef) != ""
	if enableSet {
		args = append(args, fmt.Sprintf("--enable=%v", enable))
	} else if hasKey {
		args = append(args, "--enable")
	}
	return args, len(args) > 0
}

func resolveSetupPluginName(ref string) string {
	trimmed := strings.TrimSpace(ref)
	if name, _, ok := plugins.ParseBuiltinRef(trimmed); ok {
		return name
	}
	if gh, ok := strings.CutPrefix(trimmed, "github:"); ok {
		gh, _, _ = strings.Cut(gh, "@")
		if _, repo, hasSlash := strings.Cut(gh, "/"); hasSlash && repo != "" {
			return strings.ToLower(strings.TrimSpace(repo))
		}
	}
	manifestPath := trimmed
	if info, err := os.Stat(trimmed); err == nil && info.IsDir() {
		manifestPath = filepath.Join(trimmed, "manifest.json")
	}
	if raw, err := os.ReadFile(manifestPath); err == nil {
		var mf struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &mf) == nil && strings.TrimSpace(mf.Name) != "" {
			return strings.ToLower(strings.TrimSpace(mf.Name))
		}
	}
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func runSetupPlugin(args []string, cio *IO, deps setupDeps) error {
	fs := flag.NewFlagSet("setup plugin", flag.ContinueOnError)
	profile := fs.String("profile", "", "optional secrets profile prefix")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS credentials into 1Password")
	skipSetup := fs.Bool("skip-setup", false, "skip secret onboarding step")
	skipDoctor := fs.Bool("skip-doctor", false, "skip plugin doctor check")
	reinstall := fs.Bool("reinstall", false, "reinstall plugin even if already present")
	nonInteractive := fs.Bool("non-interactive", false, "do not prompt for missing secrets")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet setup plugin [options] <name|manifest-or-dir|github:owner/repo[@tag]>")
	}
	ref := strings.TrimSpace(pos[0])
	name := resolveSetupPluginName(ref)
	sd := deps.stateDir()

	if _, err := plugins.LoadOne(sd, name); err != nil || *reinstall {
		installArgs := []string{ref}
		if *nonInteractive {
			installArgs = append(installArgs, "--non-interactive")
		}
		if err := deps.runPluginInstall(installArgs, cio); err != nil {
			return err
		}
	} else {
		cio.info(fmt.Sprintf("plugin %s already installed; skipping install (pass --reinstall to update)", name))
	}

	if !*skipSetup {
		shouldSetup := true
		if inst, err := plugins.LoadOne(sd, name); err == nil && inst.Manifest.Secrets == nil && !*setupAWS {
			shouldSetup = false
		}
		if shouldSetup {
			setupArgs := []string{name}
			for _, kv := range [][2]string{
				{"--profile", *profile},
				{"--vault", *vault},
				{"--item", *item},
			} {
				if v := strings.TrimSpace(kv[1]); v != "" {
					setupArgs = append(setupArgs, kv[0], v)
				}
			}
			if *setupAWS {
				setupArgs = append(setupArgs, "--setup-aws")
			}
			if *nonInteractive {
				setupArgs = append(setupArgs, "--non-interactive")
			}
			if err := deps.runPluginSetup(setupArgs, cio); err != nil {
				return err
			}
		}
	}
	if !*skipDoctor {
		if err := deps.runPluginDoctor([]string{name}, cio); err != nil {
			cio.printf("warning: plugin doctor reported issues: %v\n", err)
		}
	}
	return nil
}
