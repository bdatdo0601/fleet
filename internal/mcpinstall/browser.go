package mcpinstall

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const chromeDevToolsMCPPackage = "chrome-devtools-mcp@1.16.0"

// BrowserSetupOpts configures ConfigureSharedBrowser.
type BrowserSetupOpts struct {
	Home           string
	UID            *int
	GID            *int
	Port           int
	PlaywrightPort int
	ForceAll       bool
}

func resolveTargetHome(home string) (string, error) {
	if strings.TrimSpace(home) != "" {
		return strings.TrimSpace(home), nil
	}
	return os.UserHomeDir()
}

func browserConfigPathForHome(targetHome string) string {
	if curHome, err := os.UserHomeDir(); err == nil && curHome == targetHome {
		return paths.BrowserConfigPath("")
	}
	return paths.BrowserConfigPath(filepath.Join(targetHome, ".local", "state", "fleet-node"))
}

func loadEnabledBrowserConfig(targetHome string) (enabled bool, port int) {
	raw, err := os.ReadFile(browserConfigPathForHome(targetHome))
	if err != nil {
		return false, 0
	}
	var cfg struct {
		Enabled bool `json:"enabled"`
		Port    int  `json:"port"`
	}
	if json.Unmarshal(raw, &cfg) != nil || !cfg.Enabled {
		return false, 0
	}
	return true, cfg.Port
}

func extractJSONInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func configurePlaywrightMCPFile(targetHome string, cdpPort, pwPortOverride int, uid, gid *int) (exists bool, pwPort int, changedFile string, err error) {
	pwConfigPath := filepath.Join(targetHome, ".config", "playwright-mcp", "config.json")
	if !pathExists(pwConfigPath) {
		return false, 0, "", nil
	}
	data, err := loadJSON(pwConfigPath)
	if err != nil {
		return true, 0, "", err
	}
	srv := subMap(data, "server", false)
	pwPort = cmp.Or(pwPortOverride, extractJSONInt(srv, "port"), paths.DefaultPlaywrightMCPPort)

	browser := subMap(data, "browser", true)
	if browser == nil {
		return true, pwPort, "", fmt.Errorf("%s: browser must be a JSON object", pwConfigPath)
	}
	browser["cdpEndpoint"] = fmt.Sprintf("http://127.0.0.1:%d", cdpPort)
	delete(browser, "launchOptions")

	txt, err := marshalPrettyJSON(data)
	if err != nil {
		return true, pwPort, "", err
	}
	wrote, err := writeUserFile(pwConfigPath, txt, uid, gid)
	if err != nil {
		return true, pwPort, "", err
	}
	if wrote {
		return true, pwPort, pwConfigPath, nil
	}
	return true, pwPort, "", nil
}

func upsertCodexTOMLSection(lines []string, header string, body []string) []string {
	cleaned := stripTOMLSection(lines, header)
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	if len(cleaned) > 0 {
		cleaned = append(cleaned, "")
	}
	cleaned = append(cleaned, header)
	return append(cleaned, body...)
}

func updateCodexBrowserTOML(raw, cdpURL, pwURL string, includePlaywright bool) string {
	var lines []string
	if raw != "" {
		clean := strings.TrimSuffix(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		if clean != "" || strings.Contains(raw, "\n") {
			lines = strings.Split(clean, "\n")
		}
	}
	lines = upsertCodexTOMLSection(lines, "[mcp_servers.chrome_devtools]", []string{
		`command = "npx"`,
		fmt.Sprintf(`args = ["-y", %s, "--browserUrl", %s]`, strconv.Quote(chromeDevToolsMCPPackage), strconv.Quote(cdpURL)),
	})
	if includePlaywright {
		lines = upsertCodexTOMLSection(lines, "[mcp_servers.playwright]", []string{
			"url = " + strconv.Quote(pwURL),
		})
	}
	return strings.Join(lines, "\n") + "\n"
}

// ConfigureSharedBrowser wires Claude, Codex, Antigravity, and Playwright MCP (when present)
// to share the single Fleet-managed Chrome CDP endpoint.
func ConfigureSharedBrowser(opts BrowserSetupOpts) ([]string, error) {
	targetHome, err := resolveTargetHome(opts.Home)
	if err != nil {
		return nil, err
	}
	cdpPort := cmp.Or(opts.Port, paths.BrowserPort())
	cdpURL := fmt.Sprintf("http://127.0.0.1:%d", cdpPort)

	hasPW, pwPort, pwChanged, err := configurePlaywrightMCPFile(targetHome, cdpPort, opts.PlaywrightPort, opts.UID, opts.GID)
	if err != nil {
		return nil, err
	}
	var changed []string
	if pwChanged != "" {
		changed = append(changed, pwChanged)
	}
	pwURL := ""
	if hasPW {
		pwURL = fmt.Sprintf("http://127.0.0.1:%d/mcp", pwPort)
	}

	harnesses := DetectHarnesses(targetHome, opts.ForceAll)
	var jsonSpecs []jsonEditSpec

	if slices.Contains(harnesses, "claude") {
		jsonSpecs = append(jsonSpecs, jsonEditSpec{".claude.json", func(d map[string]any) bool {
			servers := subMap(d, "mcpServers", true)
			if servers == nil {
				return false
			}
			servers["chrome_devtools"] = map[string]any{
				"type":    "stdio",
				"command": "npx",
				"args":    []any{"-y", chromeDevToolsMCPPackage, "--browserUrl", cdpURL},
				"env":     map[string]any{},
			}
			if hasPW {
				servers["playwright"] = map[string]any{
					"type": "http",
					"url":  pwURL,
				}
			}
			return true
		}})
	}

	if slices.Contains(harnesses, "antigravity") {
		jsonSpecs = append(jsonSpecs, jsonEditSpec{filepath.Join(".gemini", "config", "mcp_config.json"), func(d map[string]any) bool {
			servers := subMap(d, "mcpServers", true)
			if servers == nil {
				return false
			}
			servers["chrome_devtools"] = map[string]any{
				"command": "npx",
				"args":    []any{"-y", chromeDevToolsMCPPackage, "--browserUrl", cdpURL},
			}
			if hasPW {
				servers["playwright"] = map[string]any{
					"url": pwURL,
				}
			}
			return true
		}})
	}

	if slices.Contains(harnesses, "codex") {
		codexTOML := filepath.Join(targetHome, ".codex", "config.toml")
		rawTOML, rErr := os.ReadFile(codexTOML)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return nil, rErr
		}
		wrote, wErr := writeUserFile(codexTOML, updateCodexBrowserTOML(string(rawTOML), cdpURL, pwURL, hasPW), opts.UID, opts.GID)
		if wErr != nil {
			return nil, wErr
		}
		if wrote {
			changed = append(changed, codexTOML)
		}
	}

	edited, err := applyEdits(targetHome, opts.UID, opts.GID, true, jsonSpecs)
	if err != nil {
		return nil, err
	}
	return append(changed, edited...), nil
}
