// Package plugins manages first-class Fleet plugin manifests, skills, and health checks.
package plugins

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	manifestFileName     = "manifest.json"
	skillsSubdir         = "skills"
	defaultHealthPath    = "/healthz"
	defaultMCPTransport  = "streamable-http"
	defaultEdgeExposure  = "mesh_only"
	maxPluginSkillBytes  = 512 * 1024
	maxPluginSkillFiles  = 64
	defaultHealthTimeout = 3 * time.Second
)

var reservedSubdomains = map[string]bool{
	"fleet":     true,
	"ns1":       true,
	"www":       true,
	"localhost": true,
}

// ServiceConfig defines the plugin's loopback HTTP backend and health endpoint.
type ServiceConfig struct {
	Upstream string `json:"upstream"`
	Health   string `json:"health,omitempty"`
}

// EdgeConfig defines how `fleet edge` and mesh DNS expose a plugin subdomain.
type EdgeConfig struct {
	Subdomain string `json:"subdomain"`
	Exposure  string `json:"exposure,omitempty"`
}

// MCPConfig defines a plugin-hosted MCP server endpoint and target device tags.
type MCPConfig struct {
	URL       string   `json:"url"`
	Transport string   `json:"transport,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}

// EventsConfig declares plugin event prefixes, subscriptions, and webhook target.
type EventsConfig struct {
	EmitsPrefix string   `json:"emits_prefix,omitempty"`
	Subscribes  []string `json:"subscribes,omitempty"`
	Webhook     string   `json:"webhook,omitempty"`
}

// Manifest describes a Fleet plugin loaded from manifest.json.
type Manifest struct {
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Description string         `json:"description,omitempty"`
	Service     *ServiceConfig `json:"service,omitempty"`
	Edge        *EdgeConfig    `json:"edge,omitempty"`
	MCP         *MCPConfig     `json:"mcp,omitempty"`
	Events      *EventsConfig  `json:"events,omitempty"`
	Skills      []string       `json:"skills,omitempty"`
}

// InstalledPlugin represents a validated plugin installed under stateDir/plugins/<name>.
type InstalledPlugin struct {
	Manifest  Manifest `json:"manifest"`
	Dir       string   `json:"dir"`
	SkillDirs []string `json:"skill_dirs,omitempty"`
}

// HealthStatus summarizes live manifest and HTTP upstream health for one installed plugin.
type HealthStatus struct {
	Name       string `json:"name"`
	Healthy    bool   `json:"healthy"`
	StatusCode int    `json:"status_code,omitempty"`
	HealthURL  string `json:"health_url,omitempty"`
	Subdomain  string `json:"subdomain,omitempty"`
	Error      string `json:"error,omitempty"`
}

func validateLoopbackHTTPURL(raw, field string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s is required", field)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%s is invalid: %w", field, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s must use http or https scheme", field)
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "" {
		return fmt.Errorf("%s must include a host", field)
	}
	if host == "localhost" {
		return nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Unmap().IsLoopback() {
		return fmt.Errorf("%s must target loopback (localhost, 127.0.0.1, or ::1), got %q", field, u.Hostname())
	}
	return nil
}

// ValidateManifest validates plugin identity, loopback service endpoints, and edge exposure settings.
func ValidateManifest(m Manifest) error {
	name := strings.ToLower(strings.TrimSpace(m.Name))
	if !paths.NamePattern.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q (must match %s)", m.Name, paths.NamePattern.String())
	}
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("plugin version is required")
	}
	if m.Service != nil {
		if err := validateLoopbackHTTPURL(m.Service.Upstream, "service.upstream"); err != nil {
			return err
		}
	}
	if err := validateEdgeConfig(m.Edge, m.Service); err != nil {
		return err
	}
	if err := validateMCPConfig(m.MCP); err != nil {
		return err
	}
	if m.Events != nil && strings.TrimSpace(m.Events.Webhook) != "" {
		if err := validateLoopbackHTTPURL(m.Events.Webhook, "events.webhook"); err != nil {
			return err
		}
	}
	return nil
}

func validateEdgeConfig(edge *EdgeConfig, svc *ServiceConfig) error {
	if edge == nil {
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(edge.Subdomain))
	if sub != "" {
		if !paths.NamePattern.MatchString(sub) {
			return fmt.Errorf("invalid edge.subdomain %q", edge.Subdomain)
		}
		if reservedSubdomains[sub] {
			return fmt.Errorf("edge.subdomain %q is reserved", sub)
		}
		if svc == nil || strings.TrimSpace(svc.Upstream) == "" {
			return errors.New("edge.subdomain requires service.upstream to be set")
		}
	}
	exp := strings.ToLower(strings.TrimSpace(edge.Exposure))
	if exp != "" && exp != defaultEdgeExposure {
		return fmt.Errorf("unsupported edge.exposure %q (only %q is allowed)", edge.Exposure, defaultEdgeExposure)
	}
	return nil
}

func validateMCPConfig(mcpCfg *MCPConfig) error {
	if mcpCfg == nil {
		return nil
	}
	if err := validateLoopbackHTTPURL(mcpCfg.URL, "mcp.url"); err != nil {
		return err
	}
	tr := strings.ToLower(strings.TrimSpace(mcpCfg.Transport))
	switch tr {
	case "", defaultMCPTransport, "streamable_http", "http", "sse":
		return nil
	default:
		return fmt.Errorf("unsupported mcp.transport %q (expected streamable-http, http, or sse)", mcpCfg.Transport)
	}
}

func normalizeManifest(m Manifest) Manifest {
	m.Name = strings.ToLower(strings.TrimSpace(m.Name))
	m.Version = strings.TrimSpace(m.Version)
	m.Description = strings.TrimSpace(m.Description)
	if m.Service != nil {
		svc := *m.Service
		svc.Upstream = strings.TrimRight(strings.TrimSpace(svc.Upstream), "/")
		svc.Health = cmp.Or(strings.TrimSpace(svc.Health), defaultHealthPath)
		if !strings.HasPrefix(svc.Health, "/") {
			svc.Health = "/" + svc.Health
		}
		m.Service = &svc
	}
	if m.Edge != nil {
		edge := *m.Edge
		edge.Subdomain = strings.ToLower(strings.TrimSpace(edge.Subdomain))
		edge.Exposure = cmp.Or(strings.ToLower(strings.TrimSpace(edge.Exposure)), defaultEdgeExposure)
		m.Edge = &edge
	}
	if m.MCP != nil {
		mc := *m.MCP
		mc.URL = strings.TrimSpace(mc.URL)
		mc.Transport = cmp.Or(strings.ToLower(strings.TrimSpace(mc.Transport)), defaultMCPTransport)
		m.MCP = &mc
	}
	if m.Events != nil {
		ev := *m.Events
		ev.EmitsPrefix = strings.TrimSpace(ev.EmitsPrefix)
		ev.Webhook = strings.TrimSpace(ev.Webhook)
		m.Events = &ev
	}
	return m
}

func resolveManifestSource(manifestOrDirPath string) (string, string, error) {
	clean := filepath.Clean(strings.TrimSpace(manifestOrDirPath))
	if clean == "" || clean == "." && manifestOrDirPath == "" {
		return "", "", errors.New("manifest path is required")
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() {
		manifestPath := filepath.Join(abs, manifestFileName)
		if _, err := os.Stat(manifestPath); err != nil {
			return "", "", fmt.Errorf("plugin manifest not found in %s: %w", abs, err)
		}
		return abs, manifestPath, nil
	}
	return filepath.Dir(abs), abs, nil
}

func resolveSkillSourceDir(sourceRoot, rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", errors.New("empty skill path in manifest")
	}
	if filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("skill path %q must be relative to plugin directory", rel)
	}
	target := filepath.Clean(filepath.Join(sourceRoot, trimmed))
	rootWithSep := filepath.Clean(sourceRoot) + string(filepath.Separator)
	if target != filepath.Clean(sourceRoot) && !strings.HasPrefix(target, rootWithSep) {
		return "", fmt.Errorf("skill path %q escapes plugin directory", rel)
	}
	info, err := os.Stat(filepath.Join(target, "SKILL.md"))
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("skill directory %q is missing SKILL.md", rel)
	}
	return target, nil
}

func copySkillDir(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	count := 0
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin skills (%s)", path)
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		count++
		if count > maxPluginSkillFiles {
			return fmt.Errorf("plugin skill %s exceeds %d file limit", filepath.Base(srcDir), maxPluginSkillFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxPluginSkillBytes {
			return fmt.Errorf("skill file %s exceeds %d byte limit", rel, maxPluginSkillBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.WriteFile(dst, data, mode)
	})
}

func installedSkillDirs(pluginDir string) []string {
	skillsRoot := filepath.Join(pluginDir, skillsSubdir)
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		cand := filepath.Join(skillsRoot, ent.Name())
		if info, sErr := os.Stat(filepath.Join(cand, "SKILL.md")); sErr == nil && !info.IsDir() {
			dirs = append(dirs, cand)
		}
	}
	slices.Sort(dirs)
	return dirs
}

// LoadAll reads and returns all valid installed plugins from stateDir/plugins.
func LoadAll(stateDir string) ([]InstalledPlugin, error) {
	pluginsRoot := paths.PluginsDir(stateDir)
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []InstalledPlugin
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		pDir := filepath.Join(pluginsRoot, ent.Name())
		raw, err := os.ReadFile(filepath.Join(pDir, manifestFileName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read plugin %q manifest: %w", ent.Name(), err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse plugin %q manifest: %w", ent.Name(), err)
		}
		m = normalizeManifest(m)
		if err := ValidateManifest(m); err != nil {
			return nil, fmt.Errorf("invalid installed plugin %q: %w", ent.Name(), err)
		}
		out = append(out, InstalledPlugin{
			Manifest:  m,
			Dir:       pDir,
			SkillDirs: installedSkillDirs(pDir),
		})
	}
	slices.SortFunc(out, func(a, b InstalledPlugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return out, nil
}

func readAndValidateManifest(manifestOrDirPath string) (string, Manifest, error) {
	srcRoot, manifestPath, err := resolveManifestSource(manifestOrDirPath)
	if err != nil {
		return "", Manifest{}, err
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", Manifest{}, fmt.Errorf("parse plugin manifest: %w", err)
	}
	m = normalizeManifest(m)
	if err := ValidateManifest(m); err != nil {
		return "", Manifest{}, err
	}
	return srcRoot, m, nil
}

func checkEdgeSubdomainAvailable(stateDir string, m Manifest) error {
	if m.Edge == nil || m.Edge.Subdomain == "" {
		return nil
	}
	existing, err := LoadAll(stateDir)
	if err != nil {
		return err
	}
	for _, ex := range existing {
		if ex.Manifest.Name != m.Name && ex.Manifest.Edge != nil && ex.Manifest.Edge.Subdomain == m.Edge.Subdomain {
			return fmt.Errorf("edge subdomain %q is already claimed by plugin %q", m.Edge.Subdomain, ex.Manifest.Name)
		}
	}
	return nil
}

func resolveSkillDirs(srcRoot string, relSkills []string) ([]string, error) {
	out := make([]string, 0, len(relSkills))
	for _, relSkill := range relSkills {
		sd, err := resolveSkillSourceDir(srcRoot, relSkill)
		if err != nil {
			return nil, err
		}
		out = append(out, sd)
	}
	return out, nil
}

// Install validates a manifest and installs the plugin and its skill bundles under stateDir/plugins/<name>.
func Install(stateDir, manifestOrDirPath string) (InstalledPlugin, error) {
	srcRoot, m, err := readAndValidateManifest(manifestOrDirPath)
	if err != nil {
		return InstalledPlugin{}, err
	}
	if err := checkEdgeSubdomainAvailable(stateDir, m); err != nil {
		return InstalledPlugin{}, err
	}
	resolvedSkills, err := resolveSkillDirs(srcRoot, m.Skills)
	if err != nil {
		return InstalledPlugin{}, err
	}

	pluginsRoot := paths.PluginsDir(stateDir)
	if err := os.MkdirAll(pluginsRoot, 0o755); err != nil {
		return InstalledPlugin{}, err
	}
	tmpDir, err := os.MkdirTemp(pluginsRoot, ".install-"+m.Name+"-*")
	if err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	installedRelSkills := make([]string, 0, len(resolvedSkills))
	for _, srcSkillDir := range resolvedSkills {
		slug := filepath.Base(srcSkillDir)
		if err := copySkillDir(srcSkillDir, filepath.Join(tmpDir, skillsSubdir, slug)); err != nil {
			return InstalledPlugin{}, err
		}
		installedRelSkills = append(installedRelSkills, "./"+skillsSubdir+"/"+slug)
	}
	m.Skills = installedRelSkills

	outBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return InstalledPlugin{}, err
	}
	outBytes = append(outBytes, '\n')
	if err := os.WriteFile(filepath.Join(tmpDir, manifestFileName), outBytes, 0o600); err != nil {
		return InstalledPlugin{}, err
	}

	destDir := filepath.Join(pluginsRoot, m.Name)
	if err := os.RemoveAll(destDir); err != nil {
		return InstalledPlugin{}, err
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp = false

	return InstalledPlugin{
		Manifest:  m,
		Dir:       destDir,
		SkillDirs: installedSkillDirs(destDir),
	}, nil
}

// Remove deletes an installed plugin directory from stateDir/plugins/<name>.
func Remove(stateDir, name string) error {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !paths.NamePattern.MatchString(clean) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	destDir := filepath.Join(paths.PluginsDir(stateDir), clean)
	if _, err := os.Stat(destDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("plugin %q is not installed", clean)
		}
		return err
	}
	return os.RemoveAll(destDir)
}

// CheckHealth queries the plugin's declared loopback health endpoint and returns its status.
func CheckHealth(ctx context.Context, p InstalledPlugin, client *http.Client) HealthStatus {
	st := HealthStatus{
		Name: p.Manifest.Name,
	}
	if p.Manifest.Edge != nil {
		st.Subdomain = p.Manifest.Edge.Subdomain
	}
	if p.Manifest.Service == nil || p.Manifest.Service.Upstream == "" {
		st.Healthy = true
		return st
	}
	if client == nil {
		client = &http.Client{Timeout: defaultHealthTimeout}
	}
	healthPath := cmp.Or(p.Manifest.Service.Health, defaultHealthPath)
	st.HealthURL = strings.TrimRight(p.Manifest.Service.Upstream, "/") + healthPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.HealthURL, nil)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	resp, err := client.Do(req)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	st.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		st.Healthy = true
		return st
	}
	st.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	return st
}
