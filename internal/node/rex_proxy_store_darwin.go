//go:build darwin

package node

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const macOSSecurityBin = "/usr/bin/security"

type darwinKeychainRexProxyStore struct {
	service string
	account string
}

func defaultRexProxyStore(_ string) rexProxyStore {
	return &darwinKeychainRexProxyStore{
		service: rexProxyStoreService,
		account: rexProxyStoreAccount,
	}
}

func (s *darwinKeychainRexProxyStore) Load() ([]persistedRexProxy, error) {
	cmd := exec.Command(macOSSecurityBin, "find-generic-password", "-s", s.service, "-a", s.account, "-w")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "could not be found") || strings.Contains(msg, "item not found") {
			return nil, nil
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 44 {
			return nil, nil
		}
		return nil, fmt.Errorf("keychain load failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	encoded := strings.TrimSpace(stdout.String())
	if encoded == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode keychain payload: %w", err)
	}
	var out []persistedRexProxy
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse keychain payload: %w", err)
	}
	return out, nil
}

func (s *darwinKeychainRexProxyStore) Save(entries []persistedRexProxy) error {
	if len(entries) == 0 {
		return s.Clear()
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	// Feed add-generic-password over stdin via `security -i` so tokens never appear in process argv.
	script := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", s.service, s.account, encoded)
	cmd := exec.Command(macOSSecurityBin, "-i")
	cmd.Stdin = strings.NewReader(script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("keychain save failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (s *darwinKeychainRexProxyStore) Clear() error {
	cmd := exec.Command(macOSSecurityBin, "delete-generic-password", "-s", s.service, "-a", s.account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "could not be found") || strings.Contains(msg, "item not found") {
			return nil
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 44 {
			return nil
		}
		return fmt.Errorf("keychain clear failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
