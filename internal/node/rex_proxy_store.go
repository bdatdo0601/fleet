package node

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	rexProxyStoreService = "io.github.bdatdo0601.fleet.rex-proxy"
	rexProxyStoreAccount = "active-proxies"
)

type persistedRexProxy struct {
	TargetDevice string `json:"target_device"`
	LeaseID      string `json:"lease_id"`
	RexURL       string `json:"rex_url"`
	Token        string `json:"token"`
	ExpiresAt    string `json:"expires_at"`
}

type rexProxyStore interface {
	Load() ([]persistedRexProxy, error)
	Save(entries []persistedRexProxy) error
	Clear() error
}

type fileRexProxyStore struct {
	path string
}

func (s *fileRexProxyStore) Load() ([]persistedRexProxy, error) {
	if s == nil || strings.TrimSpace(s.path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	var out []persistedRexProxy
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *fileRexProxyStore) Save(entries []persistedRexProxy) error {
	if s == nil || strings.TrimSpace(s.path) == "" {
		return nil
	}
	if len(entries) == 0 {
		return s.Clear()
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".proxies-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *fileRexProxyStore) Clear() error {
	if s == nil || strings.TrimSpace(s.path) == "" {
		return nil
	}
	err := os.Remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
