package cli

import (
	"errors"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func baseHealthyDeps() deviceHealthDeps {
	return deviceHealthDeps{
		PlistExists:        func(string) bool { return true },
		UserAgentLoaded:    func(string) bool { return true },
		StartUserAgent:     func(string) error { return nil },
		ProbeSocket:        func(string) (bool, error) { return true, nil },
		ProbeProviders:     agents.DefaultProviderProfiles,
		FindAgentAPIBinary: func() string { return "/usr/local/bin/agentapi" },
		Sleep:              func(time.Duration) {},
	}
}

func TestCheckLocalDeviceHealthAutoRepairsDeadSocket(t *testing.T) {
	deps := baseHealthyDeps()
	probeCalls := 0
	restarted := false
	deps.ProbeSocket = func(string) (bool, error) {
		probeCalls++
		if !restarted {
			return false, errors.New("no such file or directory")
		}
		return true, nil
	}
	deps.StartUserAgent = func(string) error {
		restarted = true
		return nil
	}

	rep := checkLocalDeviceHealth(deviceHealthOpts{Device: "laptop", AutoRepair: true}, deps)
	if !restarted || probeCalls < 2 {
		t.Fatalf("expected StartUserAgent auto-repair and re-probe, restarted=%v probeCalls=%d", restarted, probeCalls)
	}
	if rep.Status != "ok" {
		t.Fatalf("expected status=ok after auto-repair, got %+v", rep)
	}
	if len(rep.Issues) != 1 || rep.Issues[0].Code != "node_socket_dead" || !rep.Issues[0].AutoRepaired {
		t.Fatalf("expected auto-repaired node_socket_dead issue, got %+v", rep.Issues)
	}
}

func TestCheckLocalDeviceHealthDeadSocketRepairFails(t *testing.T) {
	deps := baseHealthyDeps()
	deps.ProbeSocket = func(string) (bool, error) {
		return false, errors.New("connection refused")
	}

	rep := checkLocalDeviceHealth(deviceHealthOpts{Device: "laptop", AutoRepair: true}, deps)
	if rep.Status != "degraded" || len(rep.Issues) != 1 {
		t.Fatalf("expected degraded report with 1 issue, got %+v", rep)
	}
	if rep.Issues[0].Code != "node_socket_dead" || rep.Issues[0].Severity != "error" || rep.Issues[0].AutoRepaired {
		t.Fatalf("expected unrepaired error node_socket_dead, got %+v", rep.Issues[0])
	}
}

func TestCheckLocalDeviceHealthWaitsAfterJustRestarted(t *testing.T) {
	deps := baseHealthyDeps()
	attempts := 0
	started := false
	deps.ProbeSocket = func(string) (bool, error) {
		attempts++
		if attempts < 3 {
			return false, errors.New("starting up")
		}
		return true, nil
	}
	deps.StartUserAgent = func(string) error {
		started = true
		return nil
	}

	rep := checkLocalDeviceHealth(deviceHealthOpts{
		Device:            "laptop",
		AutoRepair:        true,
		NodeJustRestarted: true,
	}, deps)
	if started {
		t.Fatal("expected NodeJustRestarted to wait for socket startup without redundant StartUserAgent")
	}
	if rep.Status != "ok" || len(rep.Issues) != 0 {
		t.Fatalf("expected healthy report after startup wait, got %+v", rep)
	}
}

func TestCheckLocalDeviceHealthDisconnected(t *testing.T) {
	deps := baseHealthyDeps()
	deps.ProbeSocket = func(string) (bool, error) { return false, nil }

	rep := checkLocalDeviceHealth(deviceHealthOpts{Device: "laptop", AutoRepair: true}, deps)
	if rep.Status != "degraded" || len(rep.Issues) != 1 {
		t.Fatalf("expected degraded with 1 issue, got %+v", rep)
	}
	if rep.Issues[0].Code != "node_disconnected" {
		t.Fatalf("unexpected issue codes: %+v", rep.Issues)
	}
}

func TestCheckLocalDeviceHealthRetriesTransientDisconnect(t *testing.T) {
	deps := baseHealthyDeps()
	attempts := 0
	deps.ProbeSocket = func(string) (bool, error) {
		attempts++
		return attempts >= 3, nil
	}

	rep := checkLocalDeviceHealth(deviceHealthOpts{
		Device:            "mbp",
		AutoRepair:        true,
		NodeJustRestarted: false,
	}, deps)
	if rep.Status != "ok" || len(rep.Issues) != 0 {
		t.Fatalf("expected transient disconnect to recover within retries, got %+v", rep)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 probe attempts, got %d", attempts)
	}
}
