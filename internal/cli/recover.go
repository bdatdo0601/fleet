package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
)

func cmdRecover(args []string, cio *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet recover request|approve|apply [options]")
	}
	switch args[0] {
	case "request":
		return cmdRecoverRequest(args[1:], cio)
	case "approve":
		return cmdRecoverApprove(args[1:], cio)
	case "apply":
		return cmdRecoverApply(args[1:], cio)
	default:
		return fmt.Errorf("unknown recover subcommand %q (expected request|approve|apply)", args[0])
	}
}

func readRecoverInputBlock(flagVal, label string, cio *IO) (string, error) {
	trimmed := strings.TrimSpace(flagVal)
	if trimmed != "" && trimmed != "-" {
		raw, err := os.ReadFile(trimmed)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", trimmed, err)
		}
		return string(raw), nil
	}
	if trimmed == "-" || !cio.isInteractive() {
		raw, err := io.ReadAll(io.LimitReader(cio.Stdin, 2<<20))
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	cio.printf("Paste the %s block, then press Enter:\n", label)
	return codes.ReadBlock("-----END "+label+"-----", cio.Stdin)
}

func cmdRecoverRequest(args []string, cio *IO) error {
	fs := flag.NewFlagSet("recover request", flag.ContinueOnError)
	name := fs.String("name", "", "device name (default: from fleet.json)")
	pubPath := fs.String("pub", "", "path to host.pub (default: <nebula-etc>/host.pub)")
	crtPath := fs.String("cert", "", "path to host.crt (default: <nebula-etc>/host.crt)")
	reason := fs.String("reason", "cert-expired-or-unreachable", "short recovery reason")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	etc := paths.NebulaEtc()
	devName := strings.TrimSpace(*name)
	if devName == "" {
		if nc, nErr := client.LoadNode(); nErr == nil {
			devName = strings.TrimSpace(nc.Name)
		}
	}
	if devName == "" {
		return errors.New("device name unknown (pass --name or ensure fleet.json exists)")
	}
	cPath := cmp.Or(strings.TrimSpace(*crtPath), filepath.Join(etc, "host.crt"))
	var crtMeta pki.CertInfo
	hasCrtMeta := false
	certNotAfter := ""
	if crtRaw, cErr := os.ReadFile(cPath); cErr == nil {
		if meta, mErr := pki.Info(string(crtRaw)); mErr == nil {
			crtMeta = meta
			hasCrtMeta = true
			certNotAfter = meta.NotAfter
		}
	}
	pPath := cmp.Or(strings.TrimSpace(*pubPath), filepath.Join(etc, "host.pub"))
	var normPub string
	if pubRaw, err := os.ReadFile(pPath); err == nil {
		normPub, err = pki.NormalizePubkey(string(pubRaw))
		if err != nil {
			return err
		}
	} else if errors.Is(err, os.ErrNotExist) && hasCrtMeta && strings.TrimSpace(crtMeta.PublicKey) != "" {
		extracted, eErr := pubkeyPEMFromHex(crtMeta.PublicKey)
		if eErr != nil {
			return fmt.Errorf("extract pubkey from %s: %w", cPath, eErr)
		}
		normPub, eErr = pki.NormalizePubkey(extracted)
		if eErr != nil {
			return eErr
		}
	} else {
		return fmt.Errorf("read %s: %w", pPath, err)
	}
	block, err := codes.Encode(codes.RecoverRequest, core.RecoverRequestPayload{
		Name:         devName,
		Pubkey:       normPub,
		Reason:       strings.TrimSpace(*reason),
		CertNotAfter: certNotAfter,
		RequestedAt:  registry.NowISO(),
	})
	if err != nil {
		return err
	}
	cio.printf("%s\n", block)
	return nil
}

func cmdRecoverApprove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("recover approve", flag.ContinueOnError)
	blockFlag := fs.String("block", "", "path to FLEET RECOVER REQUEST file, or '-' for stdin")
	passStdin := fs.Bool("passphrase-stdin", false, "read CA passphrase from first line of stdin (when --block points to a file)")
	allowNewKey := fs.Bool("allow-new-key", false, "allow re-signing even if host.pub differs from registry")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	reqBlock, err := readRecoverInputBlock(*blockFlag, codes.RecoverRequest, cio)
	if err != nil {
		return err
	}
	var resp core.ApproveResult
	if *passStdin {
		if strings.TrimSpace(*blockFlag) == "" || strings.TrimSpace(*blockFlag) == "-" {
			return errors.New("--passphrase-stdin requires --block PATH")
		}
		rawPass, rErr := io.ReadAll(io.LimitReader(cio.Stdin, 4096))
		if rErr != nil {
			return rErr
		}
		pass := strings.TrimRight(string(rawPass), "\r\n")
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		if err := client.Call(api, http.MethodPost, "/v1/recover/approve", core.RecoverOpts{
			Block:       reqBlock,
			Passphrase:  pass,
			AllowNewKey: *allowNewKey,
		}, 30*time.Second, nil, &resp); err != nil {
			return err
		}
	} else {
		if err := withPassphrase(cio, "/v1/recover/approve", map[string]any{
			"block":         reqBlock,
			"allow_new_key": *allowNewKey,
		}, &resp); err != nil {
			return err
		}
	}
	cio.printf("%s\n", resp.ResponseBlock)
	return nil
}

func cmdRecoverApply(args []string, cio *IO) error {
	fs := flag.NewFlagSet("recover apply", flag.ContinueOnError)
	blockFlag := fs.String("block", "", "path to FLEET RECOVER RESPONSE file, or '-' for stdin")
	noProbe := fs.Bool("no-probe", false, "skip post-apply lighthouse reachability check")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	blockText, err := readRecoverInputBlock(*blockFlag, codes.RecoverResponse, cio)
	if err != nil {
		return err
	}
	return applyRecoveryResponse(cio, blockText, *noProbe, syncRollbackOpts{})
}

func applyRecoveryResponse(cio *IO, blockText string, noProbe bool, opts syncRollbackOpts) error {
	var resp struct {
		Name   string  `json:"name"`
		IP     string  `json:"ip"`
		CA     string  `json:"ca"`
		Cert   string  `json:"cert"`
		Config *string `json:"config"`
		API    string  `json:"api"`
	}
	if err := codes.Decode(codes.RecoverResponse, blockText, &resp); err != nil {
		return err
	}
	if !system.IsRoot() && opts.writeFileFn == nil {
		return errors.New("fleet recover apply must run as root (sudo fleet recover apply --block ...)")
	}
	stamp := time.Now().Format("2006-01-02T15:04:05")
	apiURL := ""
	if !noProbe {
		apiURL = cmp.Or(strings.TrimSpace(resp.API), paths.MeshAPIURL())
		if nc, err := client.LoadNode(); err == nil && strings.TrimSpace(nc.API) != "" {
			apiURL = nc.API
		}
	}
	opts.apiURL = apiURL
	if err := applySyncedFilesWithOpts(cio, stamp, core.SyncResult{
		Name:   resp.Name,
		IP:     resp.IP,
		CA:     resp.CA,
		Cert:   resp.Cert,
		Config: resp.Config,
	}, opts); err != nil {
		return err
	}
	if !noProbe && apiURL != "" && opts.probeFn == nil {
		if err := defaultLighthouseProbe(apiURL); err != nil {
			return fmt.Errorf("recovered files written, but lighthouse probe %s failed: %w", apiURL, err)
		}
	}
	cio.info(fmt.Sprintf("recovered %s (%s)", resp.Name, resp.IP))
	return nil
}
