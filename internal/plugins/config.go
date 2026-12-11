package plugins

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	configFileName      = "config.json"
	configReloadTimeout = 3 * time.Second
)

// ErrConfigNotDeclared is returned when a plugin manifest does not declare a config schema.
var ErrConfigNotDeclared = errors.New("plugin does not declare config")

// PluginConfigState represents a plugin's persisted JSON configuration, declared schema, and reload metadata.
type PluginConfigState struct {
	Plugin    string         `json:"plugin"`
	Schema    map[string]any `json:"schema,omitempty"`
	Config    map[string]any `json:"config"`
	UpdatedAt string         `json:"updated_at,omitempty"`
	ReloadURL string         `json:"reload_url,omitempty"`
}

type persistedPluginConfig struct {
	Config    map[string]any `json:"config"`
	UpdatedAt string         `json:"updated_at,omitempty"`
}

// PluginConfigPath returns the persistent JSON configuration path for an installed plugin.
func PluginConfigPath(stateDir, pluginName string) string {
	base := cmp.Or(strings.TrimSpace(stateDir), paths.NodeLocalStateDir())
	cleanName := strings.ToLower(strings.TrimSpace(pluginName))
	return filepath.Join(base, pluginDataSubdir, cleanName, configFileName)
}

func readPluginConfigSchema(inst InstalledPlugin) (map[string]any, error) {
	if inst.Manifest.Config == nil {
		return nil, ErrConfigNotDeclared
	}
	cleanRoot := filepath.Clean(inst.Dir)
	target := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(inst.Manifest.Config.Schema)))
	rootWithSep := cleanRoot + string(filepath.Separator)
	if target != cleanRoot && !strings.HasPrefix(target, rootWithSep) {
		return nil, fmt.Errorf("config schema %q escapes plugin directory", inst.Manifest.Config.Schema)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return nil, fmt.Errorf("read config schema %q: %w", inst.Manifest.Config.Schema, err)
	}
	if int64(len(raw)) > maxPluginSchemaBytes {
		return nil, fmt.Errorf("config schema %q exceeds size limit", inst.Manifest.Config.Schema)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse config schema %q: %w", inst.Manifest.Config.Schema, err)
	}
	return out, nil
}

// LoadPluginConfig reads an installed plugin's declared schema and persisted configuration.
func LoadPluginConfig(stateDir string, inst InstalledPlugin) (PluginConfigState, error) {
	if inst.Manifest.Config == nil {
		return PluginConfigState{}, fmt.Errorf("%w: %s", ErrConfigNotDeclared, inst.Manifest.Name)
	}
	schemaObj, err := readPluginConfigSchema(inst)
	if err != nil {
		return PluginConfigState{}, err
	}
	state := PluginConfigState{
		Plugin:    inst.Manifest.Name,
		Schema:    schemaObj,
		Config:    map[string]any{},
		ReloadURL: strings.TrimSpace(inst.Manifest.Config.ReloadURL),
	}
	cfgPath := PluginConfigPath(stateDir, inst.Manifest.Name)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return PluginConfigState{}, fmt.Errorf("read plugin config %s: %w", cfgPath, err)
	}
	var envelope persistedPluginConfig
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return PluginConfigState{}, fmt.Errorf("parse plugin config %s: %w", cfgPath, err)
	}
	if envelope.Config != nil {
		state.Config = envelope.Config
	}
	state.UpdatedAt = envelope.UpdatedAt
	return state, nil
}

// SavePluginConfig validates data against the plugin's declared JSON Schema and persists it atomically.
func SavePluginConfig(stateDir string, inst InstalledPlugin, data map[string]any) (PluginConfigState, error) {
	if inst.Manifest.Config == nil {
		return PluginConfigState{}, fmt.Errorf("%w: %s", ErrConfigNotDeclared, inst.Manifest.Name)
	}
	compiled, err := compileSchemaFile(inst.Dir, inst.Manifest.Config.Schema)
	if err != nil {
		return PluginConfigState{}, err
	}
	schemaObj, err := readPluginConfigSchema(inst)
	if err != nil {
		return PluginConfigState{}, err
	}
	if data == nil {
		data = map[string]any{}
	}
	normBytes, err := json.Marshal(data)
	if err != nil {
		return PluginConfigState{}, fmt.Errorf("encode config JSON: %w", err)
	}
	var doc any
	if err := json.Unmarshal(normBytes, &doc); err != nil {
		return PluginConfigState{}, fmt.Errorf("decode config JSON: %w", err)
	}
	if err := compiled.Validate(doc); err != nil {
		return PluginConfigState{}, fmt.Errorf("%w: %w", ErrSchemaValidation, err)
	}
	var cleanCfg map[string]any
	if err := json.Unmarshal(normBytes, &cleanCfg); err != nil {
		return PluginConfigState{}, err
	}
	if cleanCfg == nil {
		cleanCfg = map[string]any{}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	envelope := persistedPluginConfig{
		Config:    cleanCfg,
		UpdatedAt: now,
	}
	outBytes, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return PluginConfigState{}, err
	}
	outBytes = append(outBytes, '\n')

	cfgPath := PluginConfigPath(stateDir, inst.Manifest.Name)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return PluginConfigState{}, err
	}
	if _, err := paths.WriteFileAtomic(cfgPath, outBytes, 0o600, nil, nil); err != nil {
		return PluginConfigState{}, err
	}
	return PluginConfigState{
		Plugin:    inst.Manifest.Name,
		Schema:    schemaObj,
		Config:    cleanCfg,
		UpdatedAt: now,
		ReloadURL: strings.TrimSpace(inst.Manifest.Config.ReloadURL),
	}, nil
}

// NotifyPluginConfigReload notifies the plugin's loopback reload_url of a saved config update.
func NotifyPluginConfigReload(ctx context.Context, inst InstalledPlugin, state PluginConfigState, httpClient *http.Client) (bool, string) {
	if inst.Manifest.Config == nil {
		return false, ""
	}
	reloadURL := strings.TrimSpace(inst.Manifest.Config.ReloadURL)
	if reloadURL == "" {
		return false, ""
	}
	if err := validateLoopbackHTTPURL(reloadURL, "config.reload_url"); err != nil {
		return false, err.Error()
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: configReloadTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("redirects disallowed for plugin config reload")
			},
		}
	}
	payload, err := json.Marshal(map[string]any{
		"plugin":     state.Plugin,
		"config":     state.Config,
		"updated_at": state.UpdatedAt,
	})
	if err != nil {
		return false, err.Error()
	}
	reqCtx, cancel := context.WithTimeout(ctx, configReloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, reloadURL, bytes.NewReader(payload))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return true, ""
}
