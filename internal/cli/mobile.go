package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/qr"
	"github.com/bdatdo0601/fleet/internal/render"
)

type approveMobileOpts struct {
	name        string
	group       string
	profile     string
	replace     bool
	generateKey bool
	template    bool
	showQR      bool
	outPath     string
	force       bool
}

func validateApproveMobileOpts(pos []string, opts approveMobileOpts) (approveMobileOpts, error) {
	if !paths.ValidGroup(opts.group) {
		return opts, fmt.Errorf("--group must be admin or managed")
	}
	if !paths.ValidProfile(opts.profile) {
		return opts, fmt.Errorf("--profile must be personal or work")
	}
	if opts.template {
		if len(pos) > 0 {
			return opts, fmt.Errorf("usage: fleet approve-mobile --template [--group admin|managed] [--out FILE|-] [--force]")
		}
		if opts.generateKey || opts.replace || opts.showQR {
			return opts, fmt.Errorf("--template cannot be combined with --generate-key, --replace, or --qr")
		}
		opts.outPath = cmp.Or(strings.TrimSpace(opts.outPath), "fleet-mobile-template.yml")
		return opts, nil
	}
	if len(pos) != 1 {
		return opts, fmt.Errorf("usage: fleet approve-mobile NAME [--group admin|managed] [--profile personal|work] [--replace] [--generate-key] [--qr] [--out FILE] [--force]")
	}
	opts.name = pos[0]
	if !paths.NamePattern.MatchString(opts.name) {
		return opts, fmt.Errorf("invalid device name %q (must match %s)", opts.name, paths.NamePattern.String())
	}
	if opts.generateKey {
		if opts.showQR {
			return opts, fmt.Errorf("--generate-key cannot be combined with --qr")
		}
		opts.outPath = cmp.Or(strings.TrimSpace(opts.outPath), opts.name+".nebula.yml")
		if opts.outPath == "-" {
			return opts, fmt.Errorf("--generate-key cannot write private key to stdout; provide a file path for --out")
		}
		return opts, nil
	}
	if strings.TrimSpace(opts.outPath) != "" || opts.force {
		return opts, fmt.Errorf("--out and --force require --generate-key or --template")
	}
	return opts, nil
}

func cmdApproveMobile(args []string, cio *IO) error {
	fs := flag.NewFlagSet("approve-mobile", flag.ContinueOnError)
	group := fs.String("group", "admin", "device group (admin|managed)")
	profile := fs.String("profile", "personal", "device trust profile (personal|work)")
	replace := fs.Bool("replace", false, "re-key existing mobile device")
	generateKey := fs.Bool("generate-key", false, "generate keypair locally and write single-file Mobile Nebula YAML")
	template := fs.Bool("template", false, "fetch keyless Mobile Nebula YAML template (no CA passphrase needed)")
	showQR := fs.Bool("qr", false, "print terminal QR codes for Certificate and CA")
	outPath := fs.String("out", "", "output YAML path (default: <name>.nebula.yml or fleet-mobile-template.yml; '-' for stdout with --template)")
	force := fs.Bool("force", false, "overwrite --out if it already exists")

	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	opts, err := validateApproveMobileOpts(pos, approveMobileOpts{
		group:       *group,
		profile:     *profile,
		replace:     *replace,
		generateKey: *generateKey,
		template:    *template,
		showQR:      *showQR,
		outPath:     *outPath,
		force:       *force,
	})
	if err != nil {
		return err
	}
	switch {
	case opts.template:
		return approveMobileTemplate(cio, opts.group, opts.outPath, opts.force)
	case opts.generateKey:
		return approveMobileGeneratedKey(cio, opts)
	default:
		return approveMobilePastedKey(cio, opts)
	}
}

func checkOutputPath(path string, force bool) error {
	if !force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", path)
		}
	}
	return nil
}

func writeMobileYAMLFile(path, content string, mode os.FileMode, force bool) error {
	if err := checkOutputPath(path, force); err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	flags := os.O_CREATE | os.O_WRONLY
	if force {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, mode)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func approveMobileTemplate(cio *IO, group, outPath string, force bool) error {
	if outPath != "-" {
		if err := checkOutputPath(outPath, force); err != nil {
			return err
		}
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var tpl core.MobileTemplateResult
	err = client.Call(api, http.MethodGet, "/v1/mobile-template?group="+url.QueryEscape(group), nil, 30*time.Second, nil, &tpl)
	if err != nil {
		if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.StatusCode == http.StatusNotFound {
			return fmt.Errorf("lighthouse does not support /v1/mobile-template yet; run `fleet sync` on the lighthouse or upgrade it")
		}
		return err
	}
	if outPath == "-" {
		cio.printf("%s", tpl.Config)
		return nil
	}
	if err := writeMobileYAMLFile(outPath, tpl.Config, 0o644, force); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("wrote keyless Mobile Nebula template (%s, CA id %s) to %s", tpl.Group, tpl.CAID, outPath))
	cio.printf("\nNext (keeps private key on your phone):\n")
	cio.printf("  1. Send %s to your phone (AirDrop) and import via Mobile Nebula -> Add Site -> From file.\n", outPath)
	cio.printf("  2. Open Certificate in the app to copy its public key, then run: fleet approve-mobile <name> --qr\n")
	cio.printf("  3. Scan the Certificate QR code in Mobile Nebula and tap Save.\n")
	return nil
}

func approveMobileGeneratedKey(cio *IO, opts approveMobileOpts) error {
	if err := checkOutputPath(opts.outPath, opts.force); err != nil {
		return err
	}
	keyPEM, pubPEM, err := generateTempHostKeypair()
	if err != nil {
		return err
	}
	pubkey, err := pki.NormalizePubkey(pubPEM)
	if err != nil {
		return err
	}
	cio.printf("\n  device:  %s (mobile, generated key)\n  group:   %s\n  profile: %s\n  key id:  %s\n  output:  %s\n",
		opts.name, opts.group, opts.profile, codes.ShortID(pubkey), opts.outPath)
	if err := cio.confirm("Approve?"); err != nil {
		return err
	}
	var resp core.ApproveResult
	if err := withPassphrase(cio, "/v1/approve", map[string]any{
		"name":    opts.name,
		"pubkey":  pubkey,
		"kind":    "mobile",
		"group":   opts.group,
		"profile": opts.profile,
		"replace": opts.replace,
	}, &resp); err != nil {
		return err
	}
	if resp.Lighthouse == nil {
		return fmt.Errorf("lighthouse metadata missing from approve response")
	}
	cfg, err := render.RenderMobileConfig(render.MobileConfigInput{
		Name:  resp.Name,
		IP:    resp.IP,
		Group: resp.Group,
		CA:    resp.CA,
		Cert:  resp.Cert,
		Key:   keyPEM,
		Lighthouse: render.MobileLighthouse{
			IP:         resp.Lighthouse.IP,
			Address:    resp.Lighthouse.Address,
			LANAddress: resp.Lighthouse.LANAddress,
			DNSDomain:  resp.Lighthouse.DNSDomain,
		},
		Blocklist: resp.Lighthouse.Blocklist,
		APIPort:   paths.APIPort(),
	})
	if err != nil {
		return err
	}
	if err := writeMobileYAMLFile(opts.outPath, cfg, 0o600, opts.force); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("%s -> %s, cert expires %s", resp.Name, resp.IP, resp.NotAfter))
	cio.info(fmt.Sprintf("wrote %s (mode 0600, contains private key)", opts.outPath))
	cio.printf("\nNext:\n")
	cio.printf("  1. AirDrop %s to your phone and open in Mobile Nebula (Add Site -> From file).\n", opts.outPath)
	cio.printf("  2. Enter a site name and tap Save.\n")
	cio.printf("  3. Delete %s from this Mac once imported.\n", opts.outPath)
	return nil
}

func approveMobilePastedKey(cio *IO, opts approveMobileOpts) error {
	pem, err := cio.paste("Paste the public key from the Mobile Nebula app:", "END NEBULA X25519 PUBLIC KEY")
	if err != nil {
		return err
	}
	pubkey, err := pki.NormalizePubkey(pem)
	if err != nil {
		return err
	}
	cio.printf("\n  device:  %s (mobile)\n  group:   %s\n  profile: %s\n  key id:  %s\n", opts.name, opts.group, opts.profile, codes.ShortID(pubkey))
	if err := cio.confirm("Approve?"); err != nil {
		return err
	}
	var resp core.ApproveResult
	if err := withPassphrase(cio, "/v1/approve", map[string]any{
		"name":    opts.name,
		"pubkey":  pubkey,
		"kind":    "mobile",
		"group":   opts.group,
		"profile": opts.profile,
		"replace": opts.replace,
	}, &resp); err != nil {
		return err
	}
	printMobile(cio, resp, opts.showQR)
	return nil
}

func printMobile(cio *IO, resp core.ApproveResult, showQR bool) {
	cert := strings.TrimSpace(resp.Cert)
	ca := strings.TrimSpace(resp.CA)
	if showQR {
		useANSI := cio.isInteractive()
		if qrText, err := qr.RenderTerminal(cert, useANSI); err == nil {
			cio.printf("\n--- Certificate QR (scan in Mobile Nebula -> Add Certificate -> QR Code) ---\n%s", qrText)
		} else {
			cio.printf("\n(warning: could not render Certificate QR: %v)\n", err)
		}
		if qrCA, err := qr.RenderTerminal(ca, useANSI); err == nil {
			cio.printf("\n--- CA QR (scan in Mobile Nebula -> CA -> QR Code) ---\n%s", qrCA)
		} else {
			cio.printf("\n(warning: could not render CA QR: %v)\n", err)
		}
	}
	cio.printf("\n--- Certificate (paste into the app) ---\n%s\n", cert)
	cio.printf("\n--- CA (paste into the app) ---\n%s\n", ca)
	if resp.Lighthouse != nil {
		if resp.Lighthouse.LANAddress != "" {
			cio.printf("\n--- Hosts ---\n  %s  lighthouse: yes  addresses: %s (home Wi-Fi), %s (public)\n",
				resp.Lighthouse.IP, resp.Lighthouse.LANAddress, resp.Lighthouse.Address)
		} else {
			cio.printf("\n--- Hosts ---\n  %s  lighthouse: yes  address: %s\n", resp.Lighthouse.IP, resp.Lighthouse.Address)
		}
		cio.printf("\n--- Relays ---\n  %s  (add under Relays in Mobile Nebula for bidirectional relay)\n\n", resp.Lighthouse.IP)
	}
	cio.info(fmt.Sprintf("%s -> %s, cert expires %s", resp.Name, resp.IP, resp.NotAfter))
}
