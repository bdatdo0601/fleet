package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/infra"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/ddns"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/proxy"
	"github.com/bdatdo0601/fleet/internal/system"
)

type lightsailDeployOpts struct {
	Host         string
	Port         int
	Region       string
	Profile      string
	StackName    string
	InstanceName string
	StaticIPName string
	BundleID     string
	WGPort       int
	PerIPRate    int
	GlobalRate   int
	MaxMbit      int
	Route53Zone  string
	NoDNS        bool
	SSHCIDR      string
	NoInstall    bool
}

func proxyUsageText() string {
	return `usage: fleet proxy <subcommand> [options]

Subcommands:
  template   print the AWS Lightsail proxy CloudFormation template
  deploy     deploy/update the AWS Lightsail WireGuard+nftables UDP proxy stack
  redeploy   replace the Lightsail instance in place (latest template) while keeping its static IP
  configure  save a custom WireGuard proxy endpoint (Lightsail, Oracle, OVH, Hetzner)
  install    register and start the local outbound proxy LaunchDaemon
  uninstall  stop and remove the local proxy LaunchDaemon [--purge]
  run        start the foreground WireGuard UDP forwarder (used by launchd)
  status     show proxy configuration, daemon state, and DNS alignment [--json]
  destroy    uninstall the local daemon and delete the AWS CloudFormation stack
`
}

func cmdProxy(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", proxyUsageText())
		return nil
	}
	sub := map[string]func([]string, *IO) error{
		"template":  cmdProxyTemplate,
		"deploy":    cmdProxyDeploy,
		"redeploy":  cmdProxyRedeploy,
		"configure": cmdProxyConfigure,
		"install":   cmdProxyInstall,
		"uninstall": cmdProxyUninstall,
		"run":       cmdProxyRun,
		"status":    cmdProxyStatus,
		"destroy":   cmdProxyDestroy,
	}
	fn, ok := sub[args[0]]
	if !ok {
		return fmt.Errorf("unknown proxy subcommand %q\n\n%s", args[0], proxyUsageText())
	}
	return fn(args[1:], cio)
}

func cmdProxyTemplate(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("proxy template", args); err != nil {
		return err
	}
	cio.printf("%s", infra.LightsailProxyCloudFormationYAML)
	return nil
}

func registerLightsailFlags(fs *flag.FlagSet, opts *lightsailDeployOpts, defaultStack string, defaultWGPort int) {
	fs.StringVar(&opts.Host, "host", "", "public lighthouse DNS hostname (defaults to fleet.db setting)")
	fs.IntVar(&opts.Port, "port", 0, "Nebula UDP port to forward (defaults to fleet.db setting or 443)")
	fs.StringVar(&opts.Region, "region", "", "AWS region (defaults to AWS_REGION or AWS CLI config)")
	fs.StringVar(&opts.Profile, "profile", "", "optional AWS CLI profile")
	fs.StringVar(&opts.StackName, "stack", defaultStack, "CloudFormation stack name")
	fs.StringVar(&opts.BundleID, "bundle", proxy.DefaultBundleID, "Lightsail bundle ID (nano_3_0, micro_3_0, small_3_0)")
	fs.IntVar(&opts.WGPort, "wg-port", defaultWGPort, "WireGuard UDP listen port on Lightsail")
	fs.IntVar(&opts.PerIPRate, "per-ip-rate", proxy.DefaultPerIPRateLimit, "max new UDP flows/sec per source IP")
	fs.IntVar(&opts.GlobalRate, "global-rate", proxy.DefaultGlobalRateLimit, "max total new UDP flows/sec forwarded")
	fs.IntVar(&opts.MaxMbit, "max-mbit", proxy.DefaultMaxMbitPerSec, "max sustained forwarded Mbit/s")
	fs.StringVar(&opts.Route53Zone, "route53-zone", "", "Route 53 hosted zone ID (auto-discovered if omitted)")
	fs.BoolVar(&opts.NoDNS, "no-dns", false, "skip Route 53 A-record update")
	fs.StringVar(&opts.SSHCIDR, "ssh-cidr", "", "optional CIDR to open TCP/22 in Lightsail firewall")
	fs.BoolVar(&opts.NoInstall, "no-install", false, "save proxy.json without installing LaunchDaemon")
}

func cmdProxyDeploy(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy deploy", flag.ContinueOnError)
	var opts lightsailDeployOpts
	registerLightsailFlags(fs, &opts, proxy.DefaultStackName, proxy.DefaultWireGuardPort)

	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if err := requireNotRoot("proxy deploy"); err != nil {
		return err
	}
	cfg, staticIP, err := deployLightsailProxy(opts, cio)
	if err != nil {
		return err
	}
	printProxyDeploySummary(cio, cfg, staticIP, opts.NoInstall)
	return nil
}

func buildRedeployOpts(existing *proxy.Config, overrides lightsailDeployOpts, now time.Time) (opts lightsailDeployOpts, prevIP string, err error) {
	if existing == nil || !existing.Enabled {
		return lightsailDeployOpts{}, "", errors.New("no Lightsail proxy is configured yet; run `fleet proxy deploy` first")
	}
	if existing.Provider != "" && !strings.EqualFold(strings.TrimSpace(existing.Provider), proxy.DefaultProvider) {
		return lightsailDeployOpts{}, "", fmt.Errorf("proxy provider is %q; `fleet proxy redeploy` only supports AWS Lightsail stacks", existing.Provider)
	}
	opts = overrides
	opts.StackName = cmp.Or(strings.TrimSpace(opts.StackName), strings.TrimSpace(existing.StackName), proxy.DefaultStackName)
	opts.Region = cmp.Or(strings.TrimSpace(opts.Region), strings.TrimSpace(existing.AWSRegion))
	opts.Profile = cmp.Or(strings.TrimSpace(opts.Profile), strings.TrimSpace(existing.AWSProfile))
	opts.Host = cmp.Or(strings.TrimSpace(opts.Host), strings.TrimSpace(existing.PublicHost))
	if opts.Port <= 0 {
		opts.Port = existing.TunnelPort
	}
	opts.Route53Zone = cmp.Or(strings.TrimSpace(opts.Route53Zone), strings.TrimSpace(existing.Route53ZoneID))
	if hostPart, portPart, splitErr := net.SplitHostPort(strings.TrimSpace(existing.Endpoint)); splitErr == nil {
		prevIP = hostPart
		if opts.WGPort <= 0 {
			if p, pErr := strconv.Atoi(portPart); pErr == nil && p > 0 {
				opts.WGPort = p
			}
		}
	}
	if opts.WGPort <= 0 {
		opts.WGPort = proxy.DefaultWireGuardPort
	}
	opts.StaticIPName = opts.StackName + "-ip"
	opts.InstanceName = fmt.Sprintf("%s-%s", opts.StackName, now.UTC().Format("20060102150405"))
	return opts, prevIP, nil
}

func cmdProxyRedeploy(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy redeploy", flag.ContinueOnError)
	var opts lightsailDeployOpts
	registerLightsailFlags(fs, &opts, "", 0)

	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if err := requireNotRoot("proxy redeploy"); err != nil {
		return err
	}
	existing, err := proxy.LoadConfig(paths.ProxyConfigPath(paths.StateDir()))
	if err != nil {
		return err
	}
	opts, prevIP, err := buildRedeployOpts(existing, opts, time.Now())
	if err != nil {
		return err
	}
	cio.printf("Replacing Lightsail instance in stack %s (%s) -> %s while preserving static IP %s...\n",
		opts.StackName, cmp.Or(opts.Region, "default"), opts.InstanceName, opts.StaticIPName)
	cfg, staticIP, err := deployLightsailProxy(opts, cio)
	if err != nil {
		return err
	}
	printProxyDeploySummary(cio, cfg, staticIP, opts.NoInstall)
	if prevIP != "" && staticIP == prevIP {
		cio.info(fmt.Sprintf("Static IP preserved (%s).", staticIP))
	}
	return nil
}

func resolveLighthouseDefaults(host string, port int) (string, int) {
	if host != "" && port > 0 {
		return host, port
	}
	if fleet, err := core.OpenRegistryOnly(""); err == nil {
		defer func() { _ = fleet.Close() }()
		if settings, sErr := fleet.Settings(); sErr == nil {
			if host == "" {
				host = strings.TrimSpace(settings["lighthouse_host"])
			}
			if port <= 0 {
				if p, pErr := strconv.Atoi(strings.TrimSpace(settings["lighthouse_port"])); pErr == nil && p > 0 {
					port = p
				}
			}
		}
	}
	if port <= 0 {
		port = proxy.DefaultTunnelPort
	}
	return host, port
}

func resolveLightsailDeployTargets(opts *lightsailDeployOpts, cio *IO) error {
	opts.Host, opts.Port = resolveLighthouseDefaults(strings.TrimSpace(opts.Host), opts.Port)
	if opts.Host == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, err := cio.askLine("Public lighthouse hostname (e.g. lighthouse.example.com): ")
		if err != nil {
			return err
		}
		opts.Host = strings.TrimSpace(ans)
	}
	opts.Region = resolveAWSRegion(opts.Region, opts.Profile)
	if opts.Region == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, err := cio.askLine("AWS region for Lightsail (e.g. us-east-1): ")
		if err != nil {
			return err
		}
		opts.Region = strings.TrimSpace(ans)
	}
	if opts.Region == "" {
		return fmt.Errorf("--region is required (or configure AWS_REGION / aws configure set region)")
	}
	opts.StackName = cmp.Or(strings.TrimSpace(opts.StackName), proxy.DefaultStackName)
	opts.BundleID = cmp.Or(strings.TrimSpace(opts.BundleID), proxy.DefaultBundleID)
	if opts.WGPort <= 0 {
		opts.WGPort = proxy.DefaultWireGuardPort
	}
	if opts.PerIPRate <= 0 {
		opts.PerIPRate = proxy.DefaultPerIPRateLimit
	}
	if opts.GlobalRate <= 0 {
		opts.GlobalRate = proxy.DefaultGlobalRateLimit
	}
	if opts.MaxMbit <= 0 {
		opts.MaxMbit = proxy.DefaultMaxMbitPerSec
	}
	return nil
}

func resolveOrGenerateClientKeys(cfgPath string) (privKey, pubKey string, err error) {
	if existing, lErr := proxy.LoadConfig(cfgPath); lErr == nil && existing != nil && existing.ClientPrivateKey != "" {
		if pub, pErr := proxy.PublicKeyFromPrivate(existing.ClientPrivateKey); pErr == nil {
			return existing.ClientPrivateKey, pub, nil
		}
	}
	return proxy.GenerateKeypair()
}

const lightsailWaitNonceToken = "__NONCE__"

func renderLightsailTemplate(nonce string) string {
	return strings.ReplaceAll(infra.LightsailProxyCloudFormationYAML, lightsailWaitNonceToken, nonce)
}

func makeLightsailWaitNonce(now time.Time) (string, error) {
	suffix, err := randomHexToken(4)
	if err != nil {
		return "", err
	}
	return now.UTC().Format("20060102150405") + suffix, nil
}

func extractServerPublicKeyOutput(raw, uniqueID string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("ServerPublicKey output is empty")
	}
	if strings.HasPrefix(trimmed, "{") {
		var dataMap map[string]string
		if err := json.Unmarshal([]byte(trimmed), &dataMap); err != nil {
			return "", fmt.Errorf("parse WaitCondition ServerPublicKey JSON: %w", err)
		}
		if uniqueID != "" {
			if val := strings.TrimSpace(dataMap[uniqueID]); val != "" {
				return val, nil
			}
		}
		if len(dataMap) == 1 {
			for _, v := range dataMap {
				if val := strings.TrimSpace(v); val != "" {
					return val, nil
				}
			}
		}
		return "", fmt.Errorf("WaitCondition ServerPublicKey JSON missing key for %q", uniqueID)
	}
	return trimmed, nil
}

func runLightsailStackDeploy(opts lightsailDeployOpts, cliPub string, cio *IO) (map[string]string, error) {
	nonce, err := makeLightsailWaitNonce(time.Now())
	if err != nil {
		return nil, err
	}
	rendered := renderLightsailTemplate(nonce)
	tmpPath, cleanupTmpl, err := writeTempFile0600("fleet-lightsail-proxy-*.yaml", rendered)
	if err != nil {
		return nil, err
	}
	defer cleanupTmpl()

	instName := cmp.Or(strings.TrimSpace(opts.InstanceName), opts.StackName)
	staticIPName := cmp.Or(strings.TrimSpace(opts.StaticIPName), opts.StackName+"-ip")

	paramsPath, cleanupParams, err := writeCFNParamsTempFile("fleet-lightsail-params-*.json", []cfnParam{
		{ParameterKey: "InstanceName", ParameterValue: instName},
		{ParameterKey: "StaticIpName", ParameterValue: staticIPName},
		{ParameterKey: "BundleId", ParameterValue: opts.BundleID},
		{ParameterKey: "NebulaPort", ParameterValue: strconv.Itoa(opts.Port)},
		{ParameterKey: "WireGuardPort", ParameterValue: strconv.Itoa(opts.WGPort)},
		{ParameterKey: "ClientPublicKey", ParameterValue: cliPub},
		{ParameterKey: "PerIPRateLimit", ParameterValue: strconv.Itoa(opts.PerIPRate)},
		{ParameterKey: "GlobalRateLimit", ParameterValue: strconv.Itoa(opts.GlobalRate)},
		{ParameterKey: "MaxMbitPerSec", ParameterValue: strconv.Itoa(opts.MaxMbit)},
		{ParameterKey: "SSHAllowedCidr", ParameterValue: strings.TrimSpace(opts.SSHCIDR)},
	})
	if err != nil {
		return nil, err
	}
	defer cleanupParams()

	cmdArgs := appendAWSProfile([]string{
		"cloudformation", "deploy",
		"--region", opts.Region,
		"--stack-name", opts.StackName,
		"--template-file", tmpPath,
		"--no-fail-on-empty-changeset",
		"--parameter-overrides", "file://" + paramsPath,
	}, opts.Profile)

	cio.printf("Deploying Lightsail proxy stack %s in %s (%s)...\n", opts.StackName, opts.Region, opts.BundleID)
	cmd := exec.Command("aws", cmdArgs...)
	cmd.Stdout = cio.Stdout
	cmd.Stderr = cio.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("aws cloudformation deploy failed: %w", err)
	}
	return fetchStackOutputs(opts.StackName, opts.Region, opts.Profile)
}

func updateProxyRoute53DNS(cfg *proxy.Config, staticIP string, cio *IO) {
	host := strings.TrimSpace(cfg.PublicHost)
	if host == "" {
		return
	}
	zid := strings.TrimSpace(cfg.Route53ZoneID)
	if zid == "" {
		found, err := discoverRoute53Zone(host, cfg.AWSProfile)
		if err != nil {
			cio.printf("note: Route 53 zone not auto-discovered for %s (%v).\n      Point %s A -> %s manually (or re-run with --route53-zone).\n", host, err, host, staticIP)
			return
		}
		zid = found
		cfg.Route53ZoneID = zid
	} else if normZID, err := ddns.NormalizeZoneID(zid); err == nil {
		zid = normZID
		cfg.Route53ZoneID = zid
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := ddns.RunRoute53ChangeContext(ctx, cfg.AWSProfile, zid, ddns.ChangeBatch(host, staticIP), "", nil); err != nil {
		cio.printf("warning: Route 53 A record update failed: %v\n         Point %s A -> %s manually.\n", err, host, staticIP)
		return
	}
	cio.info(fmt.Sprintf("Route 53 %s -> %s updated", host, staticIP))
}

func disableConflictingDDNS(cio *IO) {
	if !system.LaunchdLoaded(paths.DDNSLabel) && !system.DaemonInstalled(paths.DDNSLabel) {
		return
	}
	if err := system.UninstallDaemon(paths.DDNSLabel); err != nil {
		cio.printf("warning: failed to disable %s (%v); stop it so home DDNS does not overwrite the proxy IP\n", paths.DDNSLabel, err)
		return
	}
	cio.info("disabled " + paths.DDNSLabel + " so home DDNS will not overwrite the proxy static IP")
}

func deployLightsailProxy(opts lightsailDeployOpts, cio *IO) (proxy.Config, string, error) {
	if _, err := exec.LookPath("aws"); err != nil {
		return proxy.Config{}, "", fmt.Errorf("aws CLI not found: brew install awscli")
	}
	if err := resolveLightsailDeployTargets(&opts, cio); err != nil {
		return proxy.Config{}, "", err
	}

	stateDir := paths.StateDir()
	cfgPath := paths.ProxyConfigPath(stateDir)
	cliPriv, cliPub, err := resolveOrGenerateClientKeys(cfgPath)
	if err != nil {
		return proxy.Config{}, "", err
	}

	outputs, err := runLightsailStackDeploy(opts, cliPub, cio)
	if err != nil {
		return proxy.Config{}, "", err
	}
	instName := cmp.Or(strings.TrimSpace(opts.InstanceName), opts.StackName)
	srvPub, err := extractServerPublicKeyOutput(outputs["ServerPublicKey"], instName)
	if err != nil {
		return proxy.Config{}, "", fmt.Errorf("stack %q did not output valid ServerPublicKey: %w", opts.StackName, err)
	}
	staticIP := strings.TrimSpace(outputs["StaticIp"])
	endpoint := strings.TrimSpace(outputs["WireGuardEndpoint"])
	if endpoint == "" && staticIP != "" {
		endpoint = net.JoinHostPort(staticIP, strconv.Itoa(opts.WGPort))
	}
	if endpoint == "" {
		return proxy.Config{}, "", fmt.Errorf("stack %q did not output WireGuardEndpoint or StaticIp", opts.StackName)
	}

	cfg := proxy.NormalizeConfig(proxy.Config{
		Enabled:          true,
		Provider:         proxy.DefaultProvider,
		StackName:        opts.StackName,
		AWSRegion:        opts.Region,
		AWSProfile:       opts.Profile,
		PublicHost:       opts.Host,
		Route53ZoneID:    opts.Route53Zone,
		Endpoint:         endpoint,
		ServerPublicKey:  srvPub,
		ClientPrivateKey: cliPriv,
		ClientPublicKey:  cliPub,
		TunnelPort:       opts.Port,
		LocalTarget:      net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)),
	})
	if !opts.NoDNS {
		updateProxyRoute53DNS(&cfg, staticIP, cio)
	}
	if err := proxy.SaveConfig(cfgPath, cfg); err != nil {
		return proxy.Config{}, "", err
	}

	disableConflictingDDNS(cio)
	if !opts.NoInstall {
		instBin, err := ensureInstalledSelf()
		if err != nil {
			return proxy.Config{}, "", err
		}
		if err := system.InstallProxyDaemon(instBin, currentUsername(), stateDir, stateDir); err != nil {
			return proxy.Config{}, "", err
		}
	}
	return cfg, staticIP, nil
}

func printProxyDeploySummary(cio *IO, cfg proxy.Config, staticIP string, noInstall bool) {
	cio.printf("\nLightsail proxy ready.\n")
	cio.printf("  Static IP:          %s\n", staticIP)
	cio.printf("  WireGuard endpoint: %s\n", cfg.Endpoint)
	if cfg.PublicHost != "" {
		cio.printf("  Public entry:       %s:%d/udp\n", cfg.PublicHost, cfg.TunnelPort)
	}
	cio.printf("  Config:             %s\n", paths.ProxyConfigPath(paths.StateDir()))
	if noInstall {
		cio.printf("  Daemon:             not installed (--no-install; run `fleet proxy install`)\n")
	} else {
		cio.printf("  Daemon:             %s (installed & running)\n", paths.ProxyLabel)
	}
	cio.printf("\nNext:\n")
	cio.printf("  1. Remove any UDP %d port-forward on your home router.\n", cfg.TunnelPort)
	cio.printf("  2. Set an AWS Budgets alert (e.g. $8/mo) on your AWS account.\n")
}

func cmdProxyConfigure(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy configure", flag.ContinueOnError)
	endpoint := fs.String("endpoint", "", "WireGuard UDP endpoint host:port (e.g. 203.0.113.10:51820)")
	srvPub := fs.String("server-pubkey", "", "WireGuard server public key (base64)")
	cliPriv := fs.String("client-privkey", "", "optional WireGuard client private key (auto-generated if omitted)")
	host := fs.String("host", "", "public lighthouse hostname (optional)")
	port := fs.Int("port", proxy.DefaultTunnelPort, "tunneled Nebula UDP port")
	localTarget := fs.String("local-target", "", "local Nebula UDP target (default 127.0.0.1:<port>)")
	cliIP := fs.String("tunnel-client-ip", proxy.DefaultTunnelClientIP, "WireGuard tunnel IP for this Mac")
	srvIP := fs.String("tunnel-server-ip", proxy.DefaultTunnelServerIP, "WireGuard tunnel IP for the proxy server")
	install := fs.Bool("install", false, "install and start the LaunchDaemon after saving")

	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || strings.TrimSpace(*endpoint) == "" || strings.TrimSpace(*srvPub) == "" {
		return fmt.Errorf("usage: fleet proxy configure --endpoint HOST:PORT --server-pubkey KEY [--host HOST] [--port 443] [--install]")
	}
	if *install {
		if err := requireNotRoot("proxy configure --install"); err != nil {
			return err
		}
	}

	stateDir := paths.StateDir()
	cfgPath := paths.ProxyConfigPath(stateDir)
	privKey := strings.TrimSpace(*cliPriv)
	var pubKey string
	if privKey != "" {
		pubKey, err = proxy.PublicKeyFromPrivate(privKey)
		if err != nil {
			return err
		}
	} else {
		privKey, pubKey, err = resolveOrGenerateClientKeys(cfgPath)
		if err != nil {
			return err
		}
	}

	cfg := proxy.NormalizeConfig(proxy.Config{
		Enabled:          true,
		Provider:         "custom",
		PublicHost:       *host,
		Endpoint:         *endpoint,
		ServerPublicKey:  *srvPub,
		ClientPrivateKey: privKey,
		ClientPublicKey:  pubKey,
		TunnelClientIP:   *cliIP,
		TunnelServerIP:   *srvIP,
		TunnelPort:       *port,
		LocalTarget:      *localTarget,
	})
	if err := proxy.ValidateConfig(cfg); err != nil {
		return err
	}
	if err := proxy.SaveConfig(cfgPath, cfg); err != nil {
		return err
	}

	cio.printf("Saved proxy config to %s\n", cfgPath)
	cio.printf("Client public key (add as WireGuard peer on proxy): %s\n", cfg.ClientPublicKey)
	if *install {
		disableConflictingDDNS(cio)
		instBin, err := ensureInstalledSelf()
		if err != nil {
			return err
		}
		if err := system.InstallProxyDaemon(instBin, currentUsername(), stateDir, stateDir); err != nil {
			return err
		}
		cio.info("installed & started " + paths.ProxyLabel)
	}
	return nil
}

func cmdProxyInstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("proxy install", args); err != nil {
		return err
	}
	if err := requireNotRoot("proxy install"); err != nil {
		return err
	}
	stateDir := paths.StateDir()
	cfg, err := proxy.LoadConfig(paths.ProxyConfigPath(stateDir))
	if err != nil {
		return err
	}
	if cfg == nil {
		return fmt.Errorf("proxy is not configured (run `fleet proxy deploy` or `fleet proxy configure`)")
	}
	if err := proxy.ValidateConfig(*cfg); err != nil {
		return err
	}
	disableConflictingDDNS(cio)
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return err
	}
	if err := system.InstallProxyDaemon(instBin, currentUsername(), stateDir, stateDir); err != nil {
		return err
	}
	cio.info("installed & started " + paths.ProxyLabel)
	return nil
}

func cmdProxyUninstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy uninstall", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "also remove ~/.fleet/proxy.json")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if err := requireNotRoot("proxy uninstall"); err != nil {
		return err
	}
	if err := system.UninstallDaemon(paths.ProxyLabel); err != nil {
		return err
	}
	cio.info("uninstalled " + paths.ProxyLabel)
	if *purge {
		cfgPath := paths.ProxyConfigPath(paths.StateDir())
		if err := os.Remove(cfgPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		cio.info("removed " + cfgPath)
	}
	return nil
}

func cmdProxyRun(args []string, _ *IO) error {
	fs := flag.NewFlagSet("proxy run", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (defaults to ~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	root := cmp.Or(strings.TrimSpace(*stateDir), paths.StateDir())
	cfg, err := proxy.LoadConfig(paths.ProxyConfigPath(root))
	if err != nil {
		return err
	}
	if cfg == nil {
		return fmt.Errorf("proxy config missing at %s", paths.ProxyConfigPath(root))
	}
	if !cfg.Enabled {
		return fmt.Errorf("proxy is disabled in %s", paths.ProxyConfigPath(root))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := log.New(os.Stderr, "", log.LstdFlags)
	return proxy.Run(ctx, *cfg, logger.Printf)
}

func resolveHostIPs(host string) []string {
	if strings.TrimSpace(host) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP.String())
	}
	return out
}

func cmdProxyStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	cfgPath := paths.ProxyConfigPath(paths.StateDir())
	cfg, err := proxy.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	daemonLoaded := system.LaunchdLoaded(paths.ProxyLabel)
	ddnsLoaded := system.LaunchdLoaded(paths.DDNSLabel)

	if cfg == nil {
		if *jsonOut {
			return writeJSONOut(cio.Stdout, map[string]any{
				"configured":    false,
				"daemon_loaded": daemonLoaded,
				"ddns_loaded":   ddnsLoaded,
			})
		}
		cio.printf("configured:    false (%s not found)\n", cfgPath)
		cio.printf("daemon:        %s (%v)\n", paths.ProxyLabel, daemonLoaded)
		return nil
	}

	epHost, _, _ := net.SplitHostPort(cfg.Endpoint)
	dnsIPs := resolveHostIPs(cfg.PublicHost)
	dnsMatches := epHost != "" && slices.Contains(dnsIPs, epHost)

	if *jsonOut {
		return writeJSONOut(cio.Stdout, map[string]any{
			"configured":        true,
			"config":            cfg.Redact(),
			"daemon_loaded":     daemonLoaded,
			"ddns_loaded":       ddnsLoaded,
			"dns_ips":           dnsIPs,
			"dns_matches_proxy": dnsMatches,
		})
	}

	cio.printf("provider:      %s\n", cfg.Provider)
	if cfg.StackName != "" {
		cio.printf("stack:         %s (%s)\n", cfg.StackName, cfg.AWSRegion)
	}
	cio.printf("endpoint:      %s\n", cfg.Endpoint)
	cio.printf("forwarding:    %s:%d -> %s\n", cfg.TunnelClientIP, cfg.TunnelPort, cfg.LocalTarget)
	cio.printf("client pubkey: %s\n", cfg.ClientPublicKey)
	cio.printf("daemon:        %s (loaded=%v)\n", paths.ProxyLabel, daemonLoaded)
	if cfg.PublicHost != "" {
		cio.printf("public DNS:    %s -> %v (matches_proxy=%v)\n", cfg.PublicHost, dnsIPs, dnsMatches)
	}
	if ddnsLoaded {
		cio.printf("warning:       %s is still loaded and may overwrite DNS with your home IP\n", paths.DDNSLabel)
	}
	return nil
}

func cmdProxyDestroy(args []string, cio *IO) error {
	fs := flag.NewFlagSet("proxy destroy", flag.ContinueOnError)
	stackName := fs.String("stack", "", "CloudFormation stack name")
	region := fs.String("region", "", "AWS region")
	profile := fs.String("profile", "", "optional AWS CLI profile")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if err := requireNotRoot("proxy destroy"); err != nil {
		return err
	}
	if _, err := exec.LookPath("aws"); err != nil {
		return fmt.Errorf("aws CLI not found: brew install awscli")
	}

	cfgPath := paths.ProxyConfigPath(paths.StateDir())
	existing, _ := proxy.LoadConfig(cfgPath)
	stack := strings.TrimSpace(*stackName)
	reg := strings.TrimSpace(*region)
	prof := strings.TrimSpace(*profile)
	if existing != nil {
		stack = cmp.Or(stack, existing.StackName)
		reg = cmp.Or(reg, existing.AWSRegion)
		prof = cmp.Or(prof, existing.AWSProfile)
	}
	stack = cmp.Or(stack, proxy.DefaultStackName)
	reg = resolveAWSRegion(reg, prof)
	if reg == "" {
		return fmt.Errorf("--region is required to delete stack %q", stack)
	}

	if !*yes {
		if cio.AskLine == nil && !cio.isInteractive() {
			return fmt.Errorf("pass --yes to confirm deleting Lightsail stack %q in non-interactive mode", stack)
		}
		ans, err := cio.askLine(fmt.Sprintf("Delete Lightsail stack %q in %s and stop local proxy? [y/N]: ", stack, reg))
		if err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(ans), "y") && !strings.EqualFold(strings.TrimSpace(ans), "yes") {
			return fmt.Errorf("aborted")
		}
	}

	if err := system.UninstallDaemon(paths.ProxyLabel); err != nil {
		cio.printf("warning: uninstall %s: %v\n", paths.ProxyLabel, err)
	}

	delArgs := appendAWSProfile([]string{"cloudformation", "delete-stack", "--region", reg, "--stack-name", stack}, prof)
	cio.printf("Deleting CloudFormation stack %s in %s...\n", stack, reg)
	delCmd := exec.Command("aws", delArgs...)
	delCmd.Stdout = cio.Stdout
	delCmd.Stderr = cio.Stderr
	if err := delCmd.Run(); err != nil {
		return fmt.Errorf("aws cloudformation delete-stack failed: %w", err)
	}

	waitArgs := appendAWSProfile([]string{"cloudformation", "wait", "stack-delete-complete", "--region", reg, "--stack-name", stack}, prof)
	waitCmd := exec.Command("aws", waitArgs...)
	waitCmd.Stdout = cio.Stdout
	waitCmd.Stderr = cio.Stderr
	if err := waitCmd.Run(); err != nil {
		return fmt.Errorf("aws cloudformation wait failed: %w", err)
	}

	if err := os.Remove(cfgPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cio.info(fmt.Sprintf("deleted stack %s and removed %s", stack, cfgPath))
	cio.printf("Remember to update your public DNS record if moving back to direct router port-forwarding.\n")
	return nil
}
