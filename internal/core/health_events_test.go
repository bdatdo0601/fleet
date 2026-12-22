package core

import (
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
)

func TestPublishDeviceHealthDedupeAndRecovery(t *testing.T) {
	f, _, _ := newTestFleet(t)

	// 1. Degraded report emits infra.device_degraded once.
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "lighthouse",
		Issues: []agents.HealthIssue{{
			Code:     "node_socket_dead",
			Severity: "error",
			Feature:  "hooks",
			Summary:  "node.sock unreachable",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Identical persistent issue on next sync must not emit a duplicate event.
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "lighthouse",
		Issues: []agents.HealthIssue{{
			Code:     "node_socket_dead",
			Severity: "error",
			Feature:  "hooks",
			Summary:  "node.sock unreachable",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	degradedEvs, err := f.Events.List(events.Filter{TypePrefix: "infra.device_degraded", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(degradedEvs) != 1 {
		t.Fatalf("expected 1 infra.device_degraded event after repeat report, got %d (%+v)", len(degradedEvs), degradedEvs)
	}
	if degradedEvs[0].Severity != "error" {
		t.Fatalf("expected trusted admin error severity, got %q", degradedEvs[0].Severity)
	}

	// 3. Recovery emits infra.device_recovered.
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "lighthouse",
		Issues: []agents.HealthIssue{},
	}); err != nil {
		t.Fatal(err)
	}
	recEvs, err := f.Events.List(events.Filter{TypePrefix: "infra.device_recovered", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(recEvs) != 1 || recEvs[0].Severity != "info" {
		t.Fatalf("expected 1 info infra.device_recovered event, got %+v", recEvs)
	}

	// 4. Auto-repaired incident still emits infra.device_degraded warning even though persisted status stays ok.
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "lighthouse",
		Issues: []agents.HealthIssue{{
			Code:         "node_not_loaded",
			Severity:     "warn",
			Feature:      "node",
			Summary:      "restarted fleet-node",
			AutoRepaired: true,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	degradedEvs, err = f.Events.List(events.Filter{TypePrefix: "infra.device_degraded", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(degradedEvs) != 2 {
		t.Fatalf("expected 2 infra.device_degraded events after auto-repair incident, got %d", len(degradedEvs))
	}

	// 5. Rapid disconnect -> reconnect within the same 5-minute window must still emit infra.device_recovered.
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "mbp",
		Issues: []agents.HealthIssue{{
			Code:     "node_disconnected",
			Severity: "warn",
			Feature:  "node",
			Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.Agents.ClearDeviceHealthIssues("mbp", "node_disconnected"); err != nil || !changed {
		t.Fatalf("expected ClearDeviceHealthIssues to clear node_disconnected, changed=%v err=%v", changed, err)
	}
	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "mbp",
		Issues: []agents.HealthIssue{{
			Code:     "node_disconnected",
			Severity: "warn",
			Feature:  "node",
			Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.Agents.ClearDeviceHealthIssues("mbp", "node_disconnected"); err != nil || !changed {
		t.Fatalf("expected second ClearDeviceHealthIssues to clear node_disconnected, changed=%v err=%v", changed, err)
	}
	mbpRecs, err := f.Events.List(events.Filter{TypePrefix: "infra.device_recovered", Subject: "device:mbp", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(mbpRecs) != 2 {
		t.Fatalf("expected 2 infra.device_recovered events for mbp across rapid reconnects, got %d (%+v)", len(mbpRecs), mbpRecs)
	}
}
