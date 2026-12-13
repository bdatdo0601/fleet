package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
)

func resolveSSHPublicKeyPath(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("cannot resolve home directory for ~/.ssh key")
	}
	for _, name := range []string{"id_ed25519.pub", "id_ecdsa.pub", "id_rsa.pub"} {
		cand := filepath.Join(home, ".ssh", name)
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	return "", errors.New("no SSH public key found in ~/.ssh (pass --key PATH or generate one with: ssh-keygen -t ed25519)")
}

func cmdSSHLogin(args []string, cio *IO) error {
	fs := flag.NewFlagSet("ssh-login", flag.ContinueOnError)
	keyPath := fs.String("key", "", "SSH public key path (default: ~/.ssh/id_ed25519.pub)")
	hours := fs.Int("hours", auth.DefaultSSHCertHours, "SSH user certificate validity in hours (max 12)")
	principal := fs.String("principal", "", "SSH username principal (default: current local username)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	pubPath, err := resolveSSHPublicKeyPath(*keyPath)
	if err != nil {
		return err
	}
	rawPub, err := os.ReadFile(pubPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", pubPath, err)
	}
	prin := strings.TrimSpace(*principal)
	if prin == "" {
		if u, uErr := user.Current(); uErr == nil {
			prin = u.Username
		}
	}
	var principals []string
	if prin != "" {
		for p := range strings.SplitSeq(prin, ",") {
			if clean := strings.TrimSpace(p); clean != "" {
				principals = append(principals, clean)
			}
		}
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp auth.SignedSSHUserCert
	if err := client.Call(api, http.MethodPost, "/v1/auth/ssh-cert", map[string]any{
		"public_key": strings.TrimSpace(string(rawPub)),
		"principals": principals,
		"hours":      *hours,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}

	certPath := strings.TrimSuffix(pubPath, ".pub") + "-cert.pub"
	if err := os.WriteFile(certPath, []byte(resp.Certificate+"\n"), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", certPath, err)
	}
	cio.info(fmt.Sprintf("wrote %s (principals: %s, valid until %s)", certPath, cmp.Or(strings.Join(resp.Principals, ","), "-"), resp.ValidBefore))
	return nil
}
