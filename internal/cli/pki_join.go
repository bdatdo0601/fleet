package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/system"
)

func writePendingJoinRequest(name string, cio *IO) (string, string, string, error) {
	pend := paths.PendingDir()
	if err := os.MkdirAll(pend, 0o700); err != nil {
		return "", "", "", err
	}
	keyPath := filepath.Join(pend, name+".key")
	pubPath := filepath.Join(pend, name+".pub")
	if _, err := os.Stat(keyPath); os.IsNotExist(err) {
		if err := pki.Keygen(keyPath, pubPath); err != nil {
			return "", "", "", err
		}
		_ = os.Chmod(keyPath, 0o600)
	}
	pubRaw, err := os.ReadFile(pubPath)
	if err != nil {
		return "", "", "", err
	}
	pubkey, err := pki.NormalizePubkey(string(pubRaw))
	if err != nil {
		return "", "", "", err
	}
	reqBlock, err := codes.Encode(codes.Request, map[string]any{"v": 1, "name": name, "pubkey": pubkey})
	if err != nil {
		return "", "", "", err
	}
	cio.printf("\n%s\n\n", reqBlock)
	cio.info("request id: " + codes.ShortID(pubkey))
	cio.printf("    On an admin device (or the lighthouse) run `fleet approve` and paste the block above.\n")
	cio.printf("    Re-running `fleet join` prints the same request until it's approved.\n\n")
	return keyPath, pubPath, pubkey, nil
}

func finishJoin(cio *IO, keyPath, pubPath, pubkey string, expectedHubKeyID ...string) error {
	hubPin := ""
	if len(expectedHubKeyID) > 0 {
		hubPin = expectedHubKeyID[0]
	}
	pasted, err := cio.paste("Paste the FLEET JOIN RESPONSE block:", "END "+codes.Response)
	if err != nil {
		return err
	}
	var resp struct {
		Name         string `json:"name"`
		IP           string `json:"ip"`
		Kind         string `json:"kind"`
		CA           string `json:"ca"`
		Cert         string `json:"cert"`
		Config       string `json:"config"`
		ConfigSHA256 string `json:"config_sha256"`
		API          string `json:"api"`
		CAID         string `json:"ca_id"`
		DNSDomain    string `json:"dns_domain"`
		HubPub       string `json:"hub_pub"`
		Sig          string `json:"sig"`
	}
	if err := codes.Decode(codes.Response, pasted, &resp); err != nil {
		return err
	}
	if resp.Kind != "mac" {
		return fmt.Errorf("that response is for a mobile device")
	}
	certInfo, err := pki.Info(resp.Cert)
	if err != nil {
		return err
	}
	pubHex, err := pki.PubkeyHex(pubkey)
	if err != nil {
		return err
	}
	if certInfo.PublicKey != pubHex {
		return fmt.Errorf("that response is for a different request (public key mismatch)")
	}
	if err := pki.Verify(resp.CA, resp.Cert); err != nil {
		return err
	}
	// The response is pasted through an untrusted channel. Root `fleet sync` later talks to this URL,
	// so a forged block must not be able to point this Mac at an attacker-controlled API.
	dnsDomain, hubKeyID, err := verifyJoinAPIURL(resp.Name, resp.IP, resp.API, resp.DNSDomain, resp.CAID, resp.Config, resp.ConfigSHA256, resp.HubPub, resp.Sig, hubPin)
	if err != nil {
		return err
	}
	caInfo, err := pki.Info(resp.CA)
	if err != nil {
		return fmt.Errorf("invalid CA certificate in join response: %w", err)
	}
	if !caInfo.IsCA || caInfo.Fingerprint == "" {
		return errors.New("join response CA is not a valid CA certificate")
	}
	caID := codes.ShortID(caInfo.Fingerprint)
	if strings.TrimSpace(resp.CAID) != caID {
		return fmt.Errorf("CA id mismatch in join response (got %q, want %s)", resp.CAID, caID)
	}
	if hubKeyID != "" {
		cio.info(fmt.Sprintf("approved as %s (%s), CA id %s, hub key id %s", resp.Name, resp.IP, caID, hubKeyID))
	} else {
		cio.info(fmt.Sprintf("approved as %s (%s), CA id %s", resp.Name, resp.IP, caID))
	}

	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	keyStr := string(keyBytes)
	if err := validateJoinNebulaConfig(paths.NebulaEtc(), resp.CA, resp.Cert, keyStr, resp.Config); err != nil {
		return fmt.Errorf("invalid nebula config in join response: %w", err)
	}
	if err := installNodeFilesWithPub(&keyStr, pubkey, resp.CA, resp.Cert, resp.Config, client.NodeConfig{
		Name:  resp.Name,
		API:   resp.API,
		Owner: currentUsername(),
	}); err != nil {
		return err
	}
	if dnsDomain != "" {
		if _, _, rErr := system.SyncLocalResolver(dnsDomain, paths.LighthouseIP); rErr != nil {
			cio.printf("warning: configure split-DNS resolver for %s: %v\n", dnsDomain, rErr)
		}
	}
	if _, err := activateNodeRuntime(cio, "", "", "", false); err != nil {
		return err
	}
	_ = os.Remove(keyPath)
	_ = os.Remove(pubPath)
	cio.checkLighthouse()
	cio.printf("\nJoined. Config and revocations now sync automatically (push + periodic fallback).\n")
	return nil
}

func verifyJoinAPIURL(name, ip, api, rawDomain, caID, cfg, cfgSHA256, hubPubB64, sig, expectedHubKeyID string) (string, string, error) {
	dnsDomain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawDomain), "."))
	if api == paths.MeshAPIURL() {
		if strings.TrimSpace(cfgSHA256) != "" && !strings.EqualFold(strings.TrimSpace(cfgSHA256), auth.ConfigSHA256(cfg)) {
			return "", "", errors.New("join response nebula config digest mismatch")
		}
		return dnsDomain, "", nil
	}
	if dnsDomain != "" && strings.TrimSpace(hubPubB64) != "" && strings.TrimSpace(sig) != "" && api == "https://"+dnsDomain {
		hubPub, err := auth.DecodePublicKeyBase64(hubPubB64)
		if err != nil {
			return "", "", fmt.Errorf("invalid hub_pub in join response: %w", err)
		}
		hubKeyID := codes.ShortID(strings.TrimSpace(hubPubB64))
		if want := strings.TrimSpace(expectedHubKeyID); want != "" && !strings.EqualFold(hubKeyID, want) {
			return "", "", fmt.Errorf("hub key id mismatch in join response (got %s, want %s)", hubKeyID, want)
		}
		wantCfgHash := strings.ToLower(strings.TrimSpace(cfgSHA256))
		if wantCfgHash != "" && wantCfgHash != auth.ConfigSHA256(cfg) {
			return "", "", errors.New("join response nebula config digest mismatch")
		}
		if err := auth.VerifyJoinEnvelope(hubPub, auth.JoinEnvelope{
			Name:         name,
			IP:           ip,
			API:          api,
			DNSDomain:    rawDomain,
			CAID:         caID,
			ConfigSHA256: wantCfgHash,
		}, sig); err != nil {
			return "", "", fmt.Errorf("join response signature verification failed: %w", err)
		}
		return dnsDomain, hubKeyID, nil
	}
	return "", "", fmt.Errorf("that response names API %q; a fleet join response must use %s or a signed https://<dns_domain> (the block may have been tampered with)", api, paths.MeshAPIURL())
}

func cmdJoin(args []string, cio *IO) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	force := fs.Bool("force", false, "re-join even if already joined")
	hubKeyID := fs.String("hub-key-id", "", "expected short hub key id from `fleet approve` to pin signed HTTPS join responses")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet join NAME [--force] [--hub-key-id ID]")
	}
	name := pos[0]
	if !paths.NamePattern.MatchString(name) {
		return fmt.Errorf("invalid device name %q (must match %s)", name, paths.NamePattern.String())
	}
	if err := requireNotRoot("join"); err != nil {
		return err
	}
	if _, err := os.Stat(paths.NodeFile()); err == nil && !*force {
		if n, err := client.LoadNode(); err == nil {
			return fmt.Errorf("already joined as %s (use --force to re-join)", n.Name)
		}
		return fmt.Errorf("already joined (use --force to re-join)")
	}
	if _, err := system.EnsureNebula(); err != nil {
		return err
	}
	keyPath, pubPath, pubkey, err := writePendingJoinRequest(name, cio)
	if err != nil {
		return err
	}
	return finishJoin(cio, keyPath, pubPath, pubkey, *hubKeyID)
}

func validateJoinNebulaConfig(etc, ca, cert, key, config string) error {
	if strings.TrimSpace(config) == "" {
		return errors.New("missing nebula config")
	}
	tmpDir, err := os.MkdirTemp("", "fleet-join-validate-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	for _, item := range []struct {
		name    string
		content string
	}{
		{"ca.crt", ca},
		{"host.crt", cert},
		{"host.key", key},
	} {
		if err := os.WriteFile(filepath.Join(tmpDir, item.name), []byte(item.content), 0o600); err != nil {
			return err
		}
	}
	rewritten := strings.NewReplacer(
		filepath.Join(etc, "ca.crt"), filepath.Join(tmpDir, "ca.crt"),
		filepath.Join(etc, "host.crt"), filepath.Join(tmpDir, "host.crt"),
		filepath.Join(etc, "host.key"), filepath.Join(tmpDir, "host.key"),
	).Replace(config)
	return validateNebulaConfigContent(tmpDir, rewritten)
}

func cmdApprove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	group := fs.String("group", "managed", "device group (admin|managed)")
	profile := fs.String("profile", "personal", "device trust profile (personal|work)")
	nameOverride := fs.String("name", "", "override the requested name")
	replace := fs.Bool("replace", false, "re-key an existing device, keeping its IP")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !paths.ValidGroup(*group) {
		return fmt.Errorf("--group must be admin or managed")
	}
	if !paths.ValidProfile(*profile) {
		return fmt.Errorf("--profile must be personal or work")
	}
	pasted, err := cio.paste("Paste the FLEET JOIN REQUEST block:", "END "+codes.Request)
	if err != nil {
		return err
	}
	var req struct {
		Name   string `json:"name"`
		Pubkey string `json:"pubkey"`
	}
	if err := codes.Decode(codes.Request, pasted, &req); err != nil {
		return err
	}
	name := req.Name
	if *nameOverride != "" {
		name = *nameOverride
	}
	repNote := ""
	if *replace {
		repNote = "  (replacing existing cert)"
	}
	cio.printf("\n  device:     %s\n  request id: %s  (must match the joining machine)\n", name, codes.ShortID(req.Pubkey))
	cio.printf("  group:      %s%s\n  profile:    %s\n", *group, repNote, *profile)
	if err := cio.confirm("Approve?"); err != nil {
		return err
	}
	var resp core.ApproveResult
	if err := withPassphrase(cio, "/v1/approve", map[string]any{
		"name":    name,
		"pubkey":  req.Pubkey,
		"kind":    "mac",
		"group":   *group,
		"profile": *profile,
		"replace": *replace,
	}, &resp); err != nil {
		return err
	}
	block := strings.TrimSpace(resp.ResponseBlock)
	if block == "" {
		cfgStr := ""
		if resp.Config != nil {
			cfgStr = *resp.Config
		}
		var encErr error
		block, encErr = codes.Encode(codes.Response, map[string]any{
			"name":          resp.Name,
			"ip":            resp.IP,
			"kind":          resp.Kind,
			"ca":            resp.CA,
			"cert":          resp.Cert,
			"config":        resp.Config,
			"config_sha256": auth.ConfigSHA256(cfgStr),
			"api":           resp.API,
			"ca_id":         resp.CAID,
		})
		if encErr != nil {
			return encErr
		}
	}
	var decodedMeta struct {
		HubPub string `json:"hub_pub"`
	}
	_ = codes.Decode(codes.Response, block, &decodedMeta)
	cio.printf("\n%s\n\n", block)
	if hubPub := strings.TrimSpace(decodedMeta.HubPub); hubPub != "" {
		hubID := codes.ShortID(hubPub)
		cio.info(fmt.Sprintf("%s -> %s (CA id %s, hub key id %s). Paste the block above into `fleet join --hub-key-id %s`.", name, resp.IP, resp.CAID, hubID, hubID))
	} else {
		cio.info(fmt.Sprintf("%s -> %s. Paste the block above into the waiting `fleet join`.", name, resp.IP))
	}
	return nil
}
