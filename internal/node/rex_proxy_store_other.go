//go:build !darwin

package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const secretToolLabel = "Fleet Rex Proxy Leases"

type secretToolRexProxyStore struct {
	bin     string
	service string
	account string
}

func defaultRexProxyStore(baseDir string) rexProxyStore {
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		if bin, err := exec.LookPath("secret-tool"); err == nil {
			return &secretToolRexProxyStore{
				bin:     bin,
				service: rexProxyStoreService,
				account: rexProxyStoreAccount,
			}
		}
	}
	// Universal headless Linux fallback: prefer RAM-only tmpfs under XDG_RUNTIME_DIR
	// (survives fleet node restarts, wiped automatically on reboot).
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return &fileRexProxyStore{path: filepath.Join(xdg, "fleet-rex", "proxies.json")}
	}
	return &fileRexProxyStore{path: filepath.Join(baseDir, "proxies.json")}
}

func (s *secretToolRexProxyStore) Load() ([]persistedRexProxy, error) {
	cmd := exec.Command(s.bin, "lookup", "service", s.service, "account", s.account)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 && strings.TrimSpace(stderr.String()) == "" {
			return nil, nil
		}
		return nil, fmt.Errorf("secret-tool lookup failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		return nil, nil
	}
	var out []persistedRexProxy
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("parse secret-tool payload: %w", err)
	}
	return out, nil
}

func (s *secretToolRexProxyStore) Save(entries []persistedRexProxy) error {
	if len(entries) == 0 {
		return s.Clear()
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	cmd := exec.Command(s.bin, "store", "--label="+secretToolLabel, "service", s.service, "account", s.account)
	cmd.Stdin = bytes.NewReader(raw)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("secret-tool store failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (s *secretToolRexProxyStore) Clear() error {
	cmd := exec.Command(s.bin, "clear", "service", s.service, "account", s.account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 && strings.TrimSpace(stderr.String()) == "" {
			return nil
		}
		return fmt.Errorf("secret-tool clear failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
