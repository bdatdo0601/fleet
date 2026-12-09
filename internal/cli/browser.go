package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/mcpinstall"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

const playwrightMCPLabel = "com.datdo.playwright-mcp"

func browserUsageText() string {
	return `usage: fleet browser <subcommand> [options]

Subcommands:
  status                              show shared agent Chrome status, CDP URL, PID, and conflict info
  ensure|start [--port N] [--profile DIR]
                                      enable and start the prompt-free shared agent Chrome
  stop                                shut down the managed Chrome and disable auto-relaunch
  restart                             relaunch the managed Chrome
  open [URL]                          ensure shared Chrome is running and open a new tab
  setup [--port N] [--profile DIR] [--all] [--no-start]
                                      install fleet-browser skill, wire Claude/Codex/Antigravity/Playwright MCP, and start Chrome
`
}

func localBrowserManager(cio *IO) *node.BrowserManager {
	return node.NewBrowserManager(node.BrowserManagerOpts{
		StateDir: paths.NodeLocalStateDir(),
		Stderr:   cio.Stderr,
	})
}

func nodeUDSClient(sockPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func callNodeBrowserUDS(method, path string, reqBody, out any, timeout time.Duration) (dialed bool, err error) {
	sockPath := paths.NodeSocketPath()
	var bodyReader io.Reader
	if reqBody != nil {
		raw, mErr := json.Marshal(reqBody)
		if mErr != nil {
			return false, mErr
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://node"+path, bodyReader)
	if err != nil {
		return false, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := nodeUDSClient(sockPath, timeout).Do(req)
	if err != nil {
		var netErr net.Error
		if errors.Is(err, os.ErrNotExist) || errors.As(err, &netErr) {
			return false, nil
		}
		return false, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return true, err
	}
	if resp.StatusCode >= 400 {
		return true, fmt.Errorf("fleet node %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return true, err
		}
	}
	return true, nil
}

type browserStatusEnvelope struct {
	Status node.BrowserStatus `json:"status"`
	Error  string             `json:"error,omitempty"`
}

func fetchBrowserStatus(cio *IO) (node.BrowserStatus, error) {
	var st node.BrowserStatus
	dialed, err := callNodeBrowserUDS(http.MethodGet, "/browser/status", nil, &st, 5*time.Second)
	if dialed {
		return st, err
	}
	return localBrowserManager(cio).Status(context.Background()), nil
}

func ensureBrowser(cio *IO, req node.BrowserEnsureRequest) (node.BrowserStatus, error) {
	var env browserStatusEnvelope
	dialed, err := callNodeBrowserUDS(http.MethodPost, "/browser/ensure", req, &env, 15*time.Second)
	if dialed {
		if err != nil {
			return env.Status, err
		}
		if env.Error != "" {
			return env.Status, errors.New(env.Error)
		}
		return env.Status, nil
	}
	return localBrowserManager(cio).Ensure(context.Background(), req)
}

func stopBrowser(cio *IO) (node.BrowserStatus, error) {
	var env browserStatusEnvelope
	dialed, err := callNodeBrowserUDS(http.MethodPost, "/browser/stop", map[string]bool{"disable": true}, &env, 10*time.Second)
	if dialed {
		if err != nil {
			return env.Status, err
		}
		if env.Error != "" {
			return env.Status, errors.New(env.Error)
		}
		return env.Status, nil
	}
	return localBrowserManager(cio).Stop(context.Background(), true)
}

func restartBrowser(cio *IO) (node.BrowserStatus, error) {
	var env browserStatusEnvelope
	dialed, err := callNodeBrowserUDS(http.MethodPost, "/browser/restart", nil, &env, 15*time.Second)
	if dialed {
		if err != nil {
			return env.Status, err
		}
		if env.Error != "" {
			return env.Status, errors.New(env.Error)
		}
		return env.Status, nil
	}
	return localBrowserManager(cio).Restart(context.Background())
}

func openBrowserTab(cio *IO, targetURL string) (node.BrowserOpenResult, error) {
	var env struct {
		Status   node.BrowserStatus `json:"status"`
		TargetID string             `json:"target_id,omitempty"`
		URL      string             `json:"url,omitempty"`
		Error    string             `json:"error,omitempty"`
	}
	dialed, err := callNodeBrowserUDS(http.MethodPost, "/browser/open", map[string]string{"url": targetURL}, &env, 15*time.Second)
	if dialed {
		res := node.BrowserOpenResult{Status: env.Status, TargetID: env.TargetID, URL: env.URL}
		if err != nil {
			return res, err
		}
		if env.Error != "" {
			return res, errors.New(env.Error)
		}
		return res, nil
	}
	return localBrowserManager(cio).OpenTab(context.Background(), targetURL)
}

func printBrowserStatus(cio *IO, st node.BrowserStatus) {
	cio.printf("state:       %s (enabled=%v, managed=%v)\n", st.State, st.Enabled, st.Managed)
	cio.printf("port:        %d\n", st.Port)
	if st.CDPURL != "" {
		cio.printf("cdp_url:     %s\n", st.CDPURL)
	}
	if st.WSURL != "" {
		cio.printf("ws_url:      %s\n", st.WSURL)
	}
	if st.PID > 0 {
		cio.printf("pid:         %d\n", st.PID)
	}
	if st.ProfileDir != "" {
		cio.printf("profile_dir: %s\n", st.ProfileDir)
	}
	if st.BrowserVersion != "" {
		cio.printf("version:     %s\n", st.BrowserVersion)
	}
	if st.State == "running" {
		cio.printf("tabs:        %d\n", st.Tabs)
	}
	if st.ConflictReason != "" {
		cio.printf("conflict:    %s\n", st.ConflictReason)
	}
	if st.Error != "" {
		cio.printf("error:       %s\n", st.Error)
	}
}

func cmdBrowser(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, browserUsageText())
		return nil
	}
	switch args[0] {
	case "status":
		return cmdBrowserStatus(args[1:], cio)
	case "ensure", "start":
		return cmdBrowserEnsure(args[1:], cio)
	case "stop":
		return cmdBrowserStop(args[1:], cio)
	case "restart":
		return cmdBrowserRestart(args[1:], cio)
	case "open":
		return cmdBrowserOpen(args[1:], cio)
	case "setup":
		return cmdBrowserSetup(args[1:], cio)
	default:
		return fmt.Errorf("unknown browser subcommand %q\n\n%s", args[0], browserUsageText())
	}
}

func cmdBrowserStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet browser status [--json]")
	}
	st, err := fetchBrowserStatus(cio)
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, st)
	}
	printBrowserStatus(cio, st)
	return nil
}

func cmdBrowserEnsure(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser ensure", flag.ContinueOnError)
	port := fs.Int("port", 0, "CDP port (default 9222)")
	profile := fs.String("profile", "", "non-default Chrome user-data-dir")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet browser ensure [--port N] [--profile DIR] [--json]")
	}
	st, ensureErr := ensureBrowser(cio, node.BrowserEnsureRequest{Port: *port, ProfileDir: *profile})
	if *jsonOut {
		_ = writeJSONOut(cio.Stdout, browserStatusEnvelope{Status: st, Error: errString(ensureErr)})
		return ensureErr
	}
	printBrowserStatus(cio, st)
	return ensureErr
}

func cmdBrowserStop(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser stop", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet browser stop [--json]")
	}
	st, stopErr := stopBrowser(cio)
	if *jsonOut {
		_ = writeJSONOut(cio.Stdout, browserStatusEnvelope{Status: st, Error: errString(stopErr)})
		return stopErr
	}
	printBrowserStatus(cio, st)
	return stopErr
}

func cmdBrowserRestart(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser restart", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet browser restart [--json]")
	}
	st, restartErr := restartBrowser(cio)
	if *jsonOut {
		_ = writeJSONOut(cio.Stdout, browserStatusEnvelope{Status: st, Error: errString(restartErr)})
		return restartErr
	}
	printBrowserStatus(cio, st)
	return restartErr
}

func cmdBrowserOpen(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser open", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: fleet browser open [URL] [--json]")
	}
	targetURL := "about:blank"
	if len(pos) == 1 {
		targetURL = pos[0]
	}
	res, openErr := openBrowserTab(cio, targetURL)
	if *jsonOut {
		_ = writeJSONOut(cio.Stdout, map[string]any{
			"status":    res.Status,
			"target_id": res.TargetID,
			"url":       res.URL,
			"error":     errString(openErr),
		})
		return openErr
	}
	if openErr != nil {
		printBrowserStatus(cio, res.Status)
		return openErr
	}
	cio.printf("opened tab %s -> %s (%s)\n", cmp.Or(res.TargetID, "-"), res.URL, res.Status.CDPURL)
	return nil
}

func cmdBrowserSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("browser setup", flag.ContinueOnError)
	port := fs.Int("port", 0, "CDP port (default 9222)")
	profile := fs.String("profile", "", "non-default Chrome user-data-dir")
	all := fs.Bool("all", false, "write configs for all harnesses")
	noStart := fs.Bool("no-start", false, "persist configuration without launching Chrome now")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet browser setup [--port N] [--profile DIR] [--all] [--no-start] [--json]")
	}

	req := node.BrowserEnsureRequest{Port: *port, ProfileDir: *profile}
	if _, err := localBrowserManager(cio).Configure(req, true); err != nil {
		return err
	}

	skillUpdated, err := mcpinstall.Install(mcpinstall.InstallOpts{ForceAll: *all})
	if err != nil {
		return err
	}
	browserUpdated, err := mcpinstall.ConfigureSharedBrowser(mcpinstall.BrowserSetupOpts{Port: *port, ForceAll: *all})
	if err != nil {
		return err
	}
	updated := append(slices.Clone(skillUpdated), browserUpdated...)

	pwRestarted := false
	pwWarning := ""
	home, _ := os.UserHomeDir()
	pwCfgPath := filepath.Join(home, ".config", "playwright-mcp", "config.json")
	if slices.Contains(updated, pwCfgPath) && system.UserAgentLoaded(playwrightMCPLabel) {
		if rErr := system.StartUserAgent(playwrightMCPLabel); rErr != nil {
			pwWarning = rErr.Error()
		} else {
			pwRestarted = true
		}
	}

	var st node.BrowserStatus
	var startErr error
	if *noStart {
		st, startErr = fetchBrowserStatus(cio)
	} else {
		st, startErr = ensureBrowser(cio, req)
	}

	if *jsonOut {
		_ = writeJSONOut(cio.Stdout, map[string]any{
			"updated_files":      updated,
			"playwright_restart": pwRestarted,
			"playwright_warning": pwWarning,
			"status":             st,
			"error":              errString(startErr),
		})
		return startErr
	}

	for _, p := range updated {
		cio.printf("updated %s\n", p)
	}
	if pwRestarted {
		cio.info("restarted " + playwrightMCPLabel)
	} else if pwWarning != "" {
		cio.printf("warning: restart %s failed: %v\n", playwrightMCPLabel, pwWarning)
	}
	printBrowserStatus(cio, st)
	return startErr
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func probeNodeBrowserSummary(sockPath string) (string, bool) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://node/status", nil)
	if err != nil {
		return "", false
	}
	resp, err := nodeUDSClient(cmp.Or(strings.TrimSpace(sockPath), paths.NodeSocketPath()), 1500*time.Millisecond).Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var payload struct {
		Browser *node.BrowserStatus `json:"browser"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload) != nil || payload.Browser == nil {
		return "", false
	}
	b := payload.Browser
	switch b.State {
	case "running":
		return fmt.Sprintf("running (%s, pid %d, tabs %d)", b.CDPURL, b.PID, b.Tabs), true
	case "port_conflict":
		return fmt.Sprintf("port_conflict (%s)", b.ConflictReason), true
	default:
		if b.Enabled {
			return fmt.Sprintf("%s (enabled, port %d)", b.State, b.Port), true
		}
		return "stopped (disabled)", true
	}
}
