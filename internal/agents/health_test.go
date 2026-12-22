package agents

import (
	"path/filepath"
	"testing"
)

func TestDeviceHealthPersistenceAndCallbacks(t *testing.T) {
	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	if err := hub.UpsertNode(NodeHello{Device: "laptop", Version: "0.1.0", Providers: DefaultProviderProfiles()}, true); err != nil {
		t.Fatal(err)
	}

	var calls []struct {
		prev *DeviceHealthReport
		cur  DeviceHealthReport
	}
	hub.SetOnHealth(func(prev *DeviceHealthReport, cur DeviceHealthReport) {
		calls = append(calls, struct {
			prev *DeviceHealthReport
			cur  DeviceHealthReport
		}{prev: prev, cur: cur})
	})

	// 1. Auto-repaired only -> persisted status="ok" with empty issues, but callback sees full issue list.
	saved, err := hub.UpsertDeviceHealth(DeviceHealthReport{
		Device: "laptop",
		Issues: []HealthIssue{{
			Code:         "node_socket_dead",
			Severity:     "warn",
			Feature:      "hooks",
			Summary:      "restarted fleet-node",
			AutoRepaired: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "ok" || len(saved.Issues) != 0 {
		t.Fatalf("expected persisted auto-repaired report to be ok with 0 issues, got %+v", saved)
	}
	if len(calls) != 1 || len(calls[0].cur.Issues) != 1 || !calls[0].cur.Issues[0].AutoRepaired {
		t.Fatalf("expected callback to receive full issue with AutoRepaired=true, got %+v", calls)
	}

	// 2. Unrepaired issue -> persisted status="degraded", surfaced in ListDeviceHealth and ListNodes.
	saved, err = hub.UpsertDeviceHealth(DeviceHealthReport{
		Device: "laptop",
		Issues: []HealthIssue{{
			Code:     "node_disconnected",
			Severity: "warn",
			Feature:  "node",
			Summary:  "ws offline",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "degraded" || len(saved.Issues) != 1 {
		t.Fatalf("expected degraded report with 1 issue, got %+v", saved)
	}

	list, err := hub.ListDeviceHealth()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Device != "laptop" || list[0].Status != "degraded" {
		t.Fatalf("unexpected ListDeviceHealth result: %+v", list)
	}

	nodes, err := hub.ListNodes(map[string]bool{"laptop": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].HealthStatus != "degraded" || len(nodes[0].HealthIssues) != 1 {
		t.Fatalf("expected ListNodes to include device health, got %+v", nodes)
	}

	// 3. Clearing node_disconnected while another issue remains keeps degraded without that issue.
	if _, err := hub.UpsertDeviceHealth(DeviceHealthReport{
		Device: "laptop",
		Issues: []HealthIssue{
			{Code: "node_disconnected", Severity: "warn", Feature: "node", Summary: "ws offline"},
			{Code: "missing_agentapi", Severity: "warn", Feature: "providers", Summary: "missing agentapi"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	saved, changed, err := hub.ClearDeviceHealthIssues("laptop", "node_disconnected")
	if err != nil || !changed || saved.Status != "degraded" || len(saved.Issues) != 1 || saved.Issues[0].Code != "missing_agentapi" {
		t.Fatalf("expected partial clear to preserve missing_agentapi, got changed=%v saved=%+v err=%v", changed, saved, err)
	}

	// 4. Clearing the remaining issue transitions status to ok and triggers onHealth.
	callsBefore := len(calls)
	saved, changed, err = hub.ClearDeviceHealthIssues("laptop", "missing_agentapi")
	if err != nil || !changed || saved.Status != "ok" || len(saved.Issues) != 0 {
		t.Fatalf("expected full clear to transition to ok, got changed=%v saved=%+v err=%v", changed, saved, err)
	}
	if len(calls) != callsBefore+1 || calls[len(calls)-1].prev == nil || calls[len(calls)-1].prev.Status != "degraded" || calls[len(calls)-1].cur.Status != "ok" {
		t.Fatalf("expected onHealth transition degraded->ok, got %+v", calls[len(calls)-1])
	}
}
