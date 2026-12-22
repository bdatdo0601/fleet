package cli

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/ddns"
	"github.com/bdatdo0601/fleet/internal/mcpinstall"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/proxy"
	"github.com/bdatdo0601/fleet/internal/system"
)

func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if s := os.Getenv("USER"); s != "" {
		return s
	}
	return "root"
}

func requireNotRoot(cmd string) error {
	if system.IsRoot() {
		return fmt.Errorf("run `fleet %s` as your normal user (it uses sudo where needed)", cmd)
	}
	return nil
}

func pubkeyPEMFromHex(hexKey string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil {
		return "", fmt.Errorf("decode hex public key: %w", err)
	}
	if len(raw) != 32 {
		return "", fmt.Errorf("unexpected X25519 public key length %d", len(raw))
	}
	return "-----BEGIN NEBULA X25519 PUBLIC KEY-----\n" + base64.StdEncoding.EncodeToString(raw) + "\n-----END NEBULA X25519 PUBLIC KEY-----\n", nil
}

func resolveHostPubPEM(cert, pubPEM string) string {
	if trimmed := strings.TrimSpace(pubPEM); trimmed != "" {
		if norm, err := pki.NormalizePubkey(trimmed); err == nil {
			return norm
		}
	}
	if strings.TrimSpace(cert) != "" {
		if info, err := pki.Info(cert); err == nil && strings.TrimSpace(info.PublicKey) != "" {
			if norm, pErr := pubkeyPEMFromHex(info.PublicKey); pErr == nil {
				return norm
			}
		}
	}
	return ""
}

func installNodeFiles(keyPEM *string, ca, cert, config string, node client.NodeConfig) error {
	return installNodeFilesWithPub(keyPEM, "", ca, cert, config, node)
}

func installNodeFilesWithPub(keyPEM *string, pubPEM, ca, cert, config string, node client.NodeConfig) error {
	etc := paths.NebulaEtc()
	if keyPEM != nil {
		if _, err := system.WriteRootFile(filepath.Join(etc, "host.key"), *keyPEM, 0o600); err != nil {
			return err
		}
	}
	if _, err := system.WriteRootFile(filepath.Join(etc, "ca.crt"), ca, 0o644); err != nil {
		return err
	}
	if _, err := system.WriteRootFile(filepath.Join(etc, "host.crt"), cert, 0o644); err != nil {
		return err
	}
	if resolvedPub := resolveHostPubPEM(cert, pubPEM); resolvedPub != "" {
		if _, err := system.WriteRootFile(filepath.Join(etc, "host.pub"), resolvedPub, 0o644); err != nil {
			return err
		}
	}
	if _, err := system.WriteRootFile(filepath.Join(etc, "config.yml"), config, 0o644); err != nil {
		return err
	}
	nodeBytes, err := json.MarshalIndent(node, "", "  ")
	if err != nil {
		return err
	}
	_, err = system.WriteRootFile(paths.NodeFile(), string(nodeBytes)+"\n", 0o644)
	return err
}

func withPassphrase(cio *IO, path string, payload map[string]any, out any) error {
	const attempts = 3
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		pw, err := cio.askPassphrase(false)
		if err != nil {
			return err
		}
		body := make(map[string]any, len(payload)+1)
		maps.Copy(body, payload)
		body["passphrase"] = pw
		err = client.Call(api, "POST", path, body, 30*time.Second, nil, out)
		if err == nil {
			return nil
		}
		if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.StatusCode == 401 && attempt < attempts {
			cio.printf("wrong CA passphrase, try again\n")
			continue
		}
		return err
	}
	return fmt.Errorf("passphrase attempts exhausted")
}

func generateTempHostKeypair() (string, string, error) {
	tmp, err := os.MkdirTemp("", "fleet-init-*")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	keyFile := filepath.Join(tmp, "host.key")
	pubFile := filepath.Join(tmp, "host.pub")
	if err := pki.Keygen(keyFile, pubFile); err != nil {
		return "", "", err
	}
	keyBytes, err := os.ReadFile(keyFile)
	if err != nil {
		return "", "", err
	}
	pubBytes, err := os.ReadFile(pubFile)
	if err != nil {
		return "", "", err
	}
	return string(keyBytes), string(pubBytes), nil
}

func activateNodeRuntime(cio *IO, owner, root, syncWorkDir string, serve bool) (string, error) {
	if serve {
		cio.info("installing binary & launchd services (fleet serve, fleet sync) ...")
	}
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return "", err
	}
	if serve {
		if err := system.InstallServeDaemon(instBin, owner, root, syncWorkDir); err != nil {
			return "", err
		}
	}
	syncWatch := syncWatchPaths(owner, root)
	if !serve {
		syncWatch = syncWatchPaths(owner, "")
	}
	if err := system.InstallSyncDaemon(instBin, syncWorkDir, serve, false, syncWatch...); err != nil {
		return "", err
	}
	if serve {
		cio.info("starting nebula ...")
	}
	if err := system.StartNebula(); err != nil {
		return "", err
	}
	if mcpUpdated, err := mcpinstall.Install(mcpinstall.InstallOpts{}); err == nil && len(mcpUpdated) > 0 {
		cio.info(fmt.Sprintf("configured agent skills & hooks (%d file(s))", len(mcpUpdated)))
	}
	if os.Geteuid() != 0 {
		if _, _, nErr := installNodeLaunchAgent("auto", "", "setup"); nErr != nil {
			cio.printf("warning: fleet node LaunchAgent: %v\n", nErr)
		}
	} else {
		cio.info("tip: run 'fleet node install' as your logged-in Mac user to start the session daemon")
	}
	return instBin, nil
}

const (
	ingressDirect    = "direct"
	ingressLightsail = "lightsail"
)

func resolveInitIngress(flagVal, zoneID string, cio *IO) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(flagVal))
	switch mode {
	case ingressDirect, ingressLightsail:
		return mode, nil
	case "":
	default:
		return "", fmt.Errorf("invalid --ingress %q (expected direct or lightsail)", flagVal)
	}
	if strings.TrimSpace(zoneID) != "" {
		return ingressDirect, nil
	}
	if cio == nil || (cio.AskLine == nil && !cio.isInteractive()) {
		return ingressDirect, nil
	}
	cio.printf("Ingress mode:\n")
	cio.printf("  1) direct    - forward UDP port on your home router (free, optional Route 53 DDNS)\n")
	cio.printf("  2) lightsail - AWS Lightsail DDoS-protected UDP proxy (~$5/mo, zero router port-forwarding)\n")
	ans, err := cio.askLine("Choose ingress [1]: ")
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "", "1", ingressDirect:
		return ingressDirect, nil
	case "2", ingressLightsail:
		return ingressLightsail, nil
	default:
		return "", fmt.Errorf("invalid ingress choice %q (expected 1/direct or 2/lightsail)", ans)
	}
}

func finishInit(cio *IO, fleet *core.Fleet, keyStr, root, host string, port int, dnsCfg *ddns.Route53, lsOpts *lightsailDeployOpts) error {
	lh, err := fleet.Registry.Lighthouse()
	if err != nil || lh == nil {
		return fmt.Errorf("lighthouse missing from registry after init")
	}
	cfgPtr, err := fleet.ConfigFor(lh)
	if err != nil {
		return err
	}
	if cfgPtr == nil {
		return fmt.Errorf("missing Nebula config for lighthouse %q", lh.Name)
	}
	caPEM, err := fleet.CAPem()
	if err != nil {
		return err
	}
	owner := currentUsername()
	if err := installNodeFiles(&keyStr, caPEM, lh.Cert, *cfgPtr, client.NodeConfig{
		Name:     lh.Name,
		API:      fmt.Sprintf("http://127.0.0.1:%d", paths.APIPort()),
		Owner:    owner,
		StateDir: root,
	}); err != nil {
		return err
	}
	workDir := root
	instBin, err := activateNodeRuntime(cio, owner, root, workDir, true)
	if err != nil {
		return err
	}
	entryNote := "-> forward this UDP port on the router to this Mac"
	if lsOpts != nil {
		if _, staticIP, pErr := deployLightsailProxy(*lsOpts, cio); pErr != nil {
			cio.printf("warning: Lightsail proxy not deployed: %v\n         fix it, then run: fleet proxy deploy --host %s --port %d\n", pErr, host, port)
			entryNote = "-> Lightsail proxy pending (`fleet proxy deploy`)"
		} else {
			entryNote = fmt.Sprintf("-> proxied via AWS Lightsail (%s); no router port-forward needed", staticIP)
		}
	} else if dnsCfg != nil {
		if err := ddnsActivate(cio, fleet, *dnsCfg, instBin, root, workDir); err != nil {
			cio.printf("warning: DNS not set up: %v\n         fix it, then run: fleet ddns setup --zone-id %s\n", err, dnsCfg.ZoneID)
		}
	}
	caID, _ := fleet.CAID()
	cio.printf(`
Lighthouse ready.
  CA id:        %s   (join codes show this id; check that it matches)
  Public entry: %s:%d/udp  %s
  Back up:      %s/ca.key and the passphrase (e.g. 1Password)

Next, register your laptop. On the laptop:   fleet join laptop
                       Then on this Mac:     fleet approve --group admin
`, caID, host, port, entryNote, root)
	return nil
}

func cmdInit(args []string, cio *IO) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	host := fs.String("host", "", "public DDNS name of the home connection")
	name := fs.String("name", "", "lighthouse device name (default: lighthouse)")
	port := fs.Int("port", 443, "UDP port forwarded to this Mac (default 443)")
	lanIP := fs.String("lan-ip", "", "this Mac's reserved LAN IP")
	zoneID := fs.String("route53-zone", "", "keep --host pointed at this network via Route 53")
	awsProf := fs.String("aws-profile", "fleet-ddns", "AWS profile for DNS updates (or Lightsail deploy)")
	ingress := fs.String("ingress", "", "ingress mode: direct (router port-forward) or lightsail (AWS DDoS proxy)")
	awsRegion := fs.String("aws-region", "", "AWS region for --ingress lightsail")
	proxyStack := fs.String("proxy-stack", proxy.DefaultStackName, "CloudFormation stack name for --ingress lightsail")
	proxyBundle := fs.String("proxy-bundle", proxy.DefaultBundleID, "Lightsail bundle ID for --ingress lightsail")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || *host == "" {
		return fmt.Errorf("usage: fleet init --host HOST [--name NAME] [--port 443] [--lan-ip IP] [--ingress direct|lightsail] [--route53-zone ZONE_ID]")
	}
	if err := requireNotRoot("init"); err != nil {
		return err
	}
	awsProfExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "aws-profile" {
			awsProfExplicit = true
		}
	})
	mode, err := resolveInitIngress(*ingress, *zoneID, cio)
	if err != nil {
		return err
	}
	lhName := strings.TrimSpace(*name)
	if lhName == "" && (cio.AskLine != nil || cio.isInteractive()) {
		ans, err := cio.askLine("Lighthouse device name [lighthouse]: ")
		if err != nil {
			return err
		}
		lhName = strings.TrimSpace(ans)
	}
	lhName = cmp.Or(lhName, "lighthouse")
	if !paths.NamePattern.MatchString(lhName) {
		return fmt.Errorf("invalid device name %q (must match %s)", lhName, paths.NamePattern.String())
	}
	root := paths.StateDir()
	if _, err := os.Stat(filepath.Join(root, "fleet.db")); err == nil {
		return fmt.Errorf("%s/fleet.db exists: this machine is already the lighthouse", root)
	}
	if _, err := system.EnsureNebula(); err != nil {
		return err
	}
	var dnsCfg *ddns.Route53
	var lsOpts *lightsailDeployOpts
	if mode == ingressLightsail {
		if _, err := exec.LookPath("aws"); err != nil {
			return fmt.Errorf("aws CLI not found (required for --ingress lightsail): brew install awscli")
		}
		lsProfile := ""
		if awsProfExplicit {
			lsProfile = strings.TrimSpace(*awsProf)
		}
		lsOpts = &lightsailDeployOpts{
			Host:        *host,
			Port:        *port,
			Region:      *awsRegion,
			Profile:     lsProfile,
			StackName:   *proxyStack,
			BundleID:    *proxyBundle,
			Route53Zone: *zoneID,
		}
	} else if *zoneID != "" {
		cfg, err := ddnsPreflight(*host, *zoneID, *awsProf)
		if err != nil {
			return err
		}
		dnsCfg = &cfg
	}

	cio.info("choose the CA passphrase. You'll type it whenever you approve a device. Store it in your password manager.")
	passphrase, err := cio.askPassphrase(true)
	if err != nil {
		return err
	}
	keyStr, pubStr, err := generateTempHostKeypair()
	if err != nil {
		return err
	}
	fleet, err := core.Initialize(core.InitOpts{
		Root:             root,
		Name:             lhName,
		Host:             *host,
		Port:             *port,
		LanIP:            *lanIP,
		Passphrase:       passphrase,
		LighthousePubkey: pubStr,
	})
	if err != nil {
		return err
	}
	defer func() { _ = fleet.Close() }()

	cio.info("CA, registry and lighthouse certificate created in " + root)
	return finishInit(cio, fleet, keyStr, root, *host, *port, dnsCfg, lsOpts)
}
