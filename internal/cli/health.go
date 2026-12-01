package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/mcpinstall"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
)

type deviceHealthOpts struct {
	Device            string
	SocketPath        string
	BinPath           string
	AutoRepair        bool
	NodeJustRestarted bool
	MCPConfigErr      error
}

type deviceHealthDeps struct {
	PlistExists         func(string) bool
	UserAgentLoaded     func(string) bool
	StartUserAgent      func(string) error
	ProbeSocket         func(string) (bool, error)
	FindStaleMCPServers func(string) []mcpinstall.StaleMCPServer
	ProbeProviders      func() []agents.ProviderProfile
	FindAgentAPIBinary  func() string
	Sleep               func(time.Duration)
}

func defaultDeviceHealthDeps() deviceHealthDeps {
	return deviceHealthDeps{
		PlistExists: func(label string) bool {
			_, err := os.Stat(system.LaunchAgentPath(label))
			return err == nil
		},
		UserAgentLoaded:     system.UserAgentLoaded,
		StartUserAgent:      system.StartUserAgent,
		ProbeSocket:         probeNodeSocketStatus,
		FindStaleMCPServers: mcpinstall.FindStaleMCPServers,
		ProbeProviders:      node.ProbeLocalProviders,
		FindAgentAPIBinary:  node.FindAgentAPIBinary,
		Sleep:               time.Sleep,
	}
}

func probeNodeSocketStatus(sockPath string) (bool, error) {
	sp := cmp.Or(strings.TrimSpace(sockPath), paths.NodeSocketPath())
	hc := &http.Client{
		Timeout: 1500 * time.Millisecond,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sp)
			},
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://node/status", nil)
	if err != nil {
		return false, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var st struct {
		Connected bool `json:"connected"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return false, err
	}
	return st.Connected, nil
}

func pollNodeSocketStatus(sockPath string, attempts int, interval time.Duration, deps deviceHealthDeps) (bool, error) {
	var connected bool
	var err error
	for i := range max(attempts, 1) {
		if i > 0 {
			deps.Sleep(interval)
		}
		connected, err = deps.ProbeSocket(sockPath)
		if err == nil {
			return connected, nil
		}
	}
	return false, err
}

func pollNodeConnected(sockPath string, attempts int, interval time.Duration, deps deviceHealthDeps) (bool, error) {
	var connected bool
	var err error
	for i := range max(attempts, 1) {
		if i > 0 {
			deps.Sleep(interval)
		}
		connected, err = deps.ProbeSocket(sockPath)
		if err == nil && connected {
			return true, nil
		}
	}
	return connected, err
}

func checkNodeHealth(opts deviceHealthOpts, deps deviceHealthDeps) []agents.HealthIssue {
	sockPath := cmp.Or(strings.TrimSpace(opts.SocketPath), paths.NodeSocketPath())
	loaded := deps.UserAgentLoaded(paths.NodeLabel)
	plistExists := deps.PlistExists(paths.NodeLabel)
	var issues []agents.HealthIssue

	if !loaded {
		if !plistExists {
			return nil
		}
		if opts.AutoRepair {
			if err := deps.StartUserAgent(paths.NodeLabel); err == nil {
				if connected, pErr := pollNodeSocketStatus(sockPath, 10, 300*time.Millisecond, deps); pErr == nil {
					issues = append(issues, agents.HealthIssue{
						Code:         "node_not_loaded",
						Severity:     "warn",
						Feature:      "node",
						Summary:      "fleet-node LaunchAgent was not loaded; restarted and restored node.sock",
						AutoRepaired: true,
					})
					if !connected {
						connected, _ = pollNodeConnected(sockPath, 7, 300*time.Millisecond, deps)
					}
					if !connected {
						issues = append(issues, agents.HealthIssue{
							Code:     "node_disconnected",
							Severity: "warn",
							Feature:  "node",
							Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
						})
					}
					return issues
				}
			}
		}
		issues = append(issues, agents.HealthIssue{
			Code:     "node_not_loaded",
			Severity: "error",
			Feature:  "node",
			Summary:  fmt.Sprintf("fleet-node LaunchAgent (%s) is not loaded; run 'fleet node install' or 'fleet node start'", paths.NodeLabel),
		})
		return issues
	}

	var connected bool
	var probeErr error
	if opts.NodeJustRestarted {
		connected, probeErr = pollNodeSocketStatus(sockPath, 10, 300*time.Millisecond, deps)
	} else {
		connected, probeErr = deps.ProbeSocket(sockPath)
	}
	if probeErr != nil {
		if opts.AutoRepair {
			if startErr := deps.StartUserAgent(paths.NodeLabel); startErr == nil {
				c2, pErr2 := pollNodeSocketStatus(sockPath, 10, 300*time.Millisecond, deps)
				if pErr2 == nil {
					issues = append(issues, agents.HealthIssue{
						Code:         "node_socket_dead",
						Severity:     "warn",
						Feature:      "hooks",
						Summary:      "node.sock was missing or unresponsive; restarted fleet-node and restored hook delivery",
						AutoRepaired: true,
					})
					if !c2 {
						c2, _ = pollNodeConnected(sockPath, 7, 300*time.Millisecond, deps)
					}
					if !c2 {
						issues = append(issues, agents.HealthIssue{
							Code:     "node_disconnected",
							Severity: "warn",
							Feature:  "node",
							Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
						})
					}
					return issues
				}
				probeErr = pErr2
			} else {
				probeErr = startErr
			}
			issues = append(issues, agents.HealthIssue{
				Code:     "node_socket_dead",
				Severity: "error",
				Feature:  "hooks",
				Summary:  fmt.Sprintf("node.sock is missing or unresponsive after restarting fleet-node: %v", probeErr),
			})
			return issues
		}
		issues = append(issues, agents.HealthIssue{
			Code:     "node_socket_dead",
			Severity: "error",
			Feature:  "hooks",
			Summary:  fmt.Sprintf("node.sock is missing or unresponsive: %v", probeErr),
		})
		return issues
	}

	if !connected && opts.NodeJustRestarted {
		connected, _ = pollNodeConnected(sockPath, 7, 300*time.Millisecond, deps)
	}
	if !connected {
		issues = append(issues, agents.HealthIssue{
			Code:     "node_disconnected",
			Severity: "warn",
			Feature:  "node",
			Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
		})
	}
	return issues
}

func checkProviderIssues(deps deviceHealthDeps) []agents.HealthIssue {
	profiles := deps.ProbeProviders()
	type provState struct {
		anyAvailable bool
		missingTerm  bool
		agyAppAvail  bool
	}
	byProv := map[string]*provState{}
	for _, p := range profiles {
		st := byProv[p.Provider]
		if st == nil {
			st = &provState{}
			byProv[p.Provider] = st
		}
		if p.Available {
			st.anyAvailable = true
			if p.Provider == "antigravity" && p.Backend == agents.BackendApp {
				st.agyAppAvail = true
			}
		} else if p.UnavailableWhy == "rex not installed" || p.UnavailableWhy == "tmux not installed" {
			st.missingTerm = true
		}
	}

	var issues []agents.HealthIssue
	var missingProvs []string
	for _, prov := range []string{"claude", "codex"} {
		if st := byProv[prov]; st != nil && !st.anyAvailable && st.missingTerm {
			missingProvs = append(missingProvs, prov)
		}
	}
	if len(missingProvs) > 0 {
		issues = append(issues, agents.HealthIssue{
			Code:     "missing_terminal_backend",
			Severity: "warn",
			Feature:  "providers",
			Summary:  fmt.Sprintf("%s CLI installed but neither rex nor tmux found on PATH", strings.Join(missingProvs, "/")),
		})
	}
	if st := byProv["antigravity"]; st != nil && st.agyAppAvail && deps.FindAgentAPIBinary() == "" {
		issues = append(issues, agents.HealthIssue{
			Code:     "missing_agentapi",
			Severity: "warn",
			Feature:  "providers",
			Summary:  "agentapi binary not found; Antigravity follow-up is degraded",
		})
	}
	return issues
}

func checkLocalDeviceHealth(opts deviceHealthOpts, deps deviceHealthDeps) agents.DeviceHealthReport {
	issues := checkNodeHealth(opts, deps)
	if opts.MCPConfigErr != nil {
		issues = append(issues, agents.HealthIssue{
			Code:     "mcp_config_sync_failed",
			Severity: "error",
			Feature:  "hooks",
			Summary:  fmt.Sprintf("failed to sync MCP/hook configs: %v", opts.MCPConfigErr),
		})
	}
	if stale := deps.FindStaleMCPServers(opts.BinPath); len(stale) > 0 {
		parts := make([]string, 0, len(stale))
		for _, s := range stale {
			parts = append(parts, fmt.Sprintf("%s (pid %d)", s.Harness, s.PID))
		}
		issues = append(issues, agents.HealthIssue{
			Code:     "stale_mcp_server",
			Severity: "warn",
			Feature:  "mcp",
			Summary:  fmt.Sprintf("stale MCP server(s) running older binary: %s", strings.Join(parts, ", ")),
		})
	}
	issues = append(issues, checkProviderIssues(deps)...)
	if issues == nil {
		issues = []agents.HealthIssue{}
	}
	status := "ok"
	for _, it := range issues {
		if !it.AutoRepaired {
			status = "degraded"
			break
		}
	}
	return agents.DeviceHealthReport{
		Device:    opts.Device,
		Status:    status,
		Issues:    issues,
		CheckedAt: registry.NowISO(),
	}
}

func reportDeviceHealth(apiURL string, report agents.DeviceHealthReport) error {
	return client.Call(apiURL, http.MethodPost, "/v1/device/health", report, 5*time.Second, nil, nil)
}
