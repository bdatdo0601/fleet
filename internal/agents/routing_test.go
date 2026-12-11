package agents

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRoutingPathNormalizationAndTraversalGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{raw: "", want: ""},
		{raw: " ~ ", want: "~"},
		{raw: "~/", want: "~"},
		{raw: "~/.", want: "~"},
		{raw: "~/workspace/", want: "~/workspace"},
		{raw: "~/workspace/app/../repo/", want: "~/workspace/repo"},
		{raw: "~/../etc", wantErr: true},
		{raw: "~/workspace/../../etc", wantErr: true},
		{raw: "relative/dir", wantErr: true},
		{raw: "/Users/alice/work/", want: "/Users/alice/work"},
		{raw: "/Users/alice/../bob", want: "/Users/bob"},
	} {
		got, err := NormalizeWorkspaceDir(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeWorkspaceDir(%q) = %q, expected error", tc.raw, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeWorkspaceDir(%q) = (%q, %v), want %q", tc.raw, got, err, tc.want)
		}
	}

	cfg := RoutingConfig{
		Devices: map[string]DeviceWorkspace{
			"macbook": {WorkspaceDir: "~/workspace"},
		},
	}
	for _, tc := range []struct {
		repo    string
		want    string
		wantErr bool
	}{
		{repo: "", want: "~/workspace"},
		{repo: ".", want: "~/workspace"},
		{repo: "acme", want: "~/workspace/acme"},
		{repo: "apps/web/../api", want: "~/workspace/apps/api"},
		{repo: "../escape", wantErr: true},
		{repo: "~/workspace/foo/../bar", want: "~/workspace/bar"},
		{repo: "~/../secret", wantErr: true},
		{repo: "~/workspace/../../secret", wantErr: true},
		{repo: "~otheruser/repo", wantErr: true},
		{repo: "/opt/repos/app/", want: "/opt/repos/app"},
	} {
		got, err := cfg.ResolveRepoPath("macbook", tc.repo)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ResolveRepoPath(%q) = %q, expected error", tc.repo, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ResolveRepoPath(%q) = (%q, %v), want %q", tc.repo, got, err, tc.want)
		}
	}
}

func TestRoutingConfigAndDeviceSelection(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "agents.json")

	defCfg, err := LoadRoutingConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadRoutingConfig missing file: %v", err)
	}
	if defCfg.DefaultStrategy != StrategyLeastAgents || defCfg.DefaultPolicy != "auto" {
		t.Fatalf("unexpected default routing config: %+v", defCfg)
	}

	updated, err := ApplyRoutingUpdate(defCfg, RoutingConfigUpdate{
		Devices: map[string]DeviceWorkspace{
			"mac-a": {WorkspaceDir: "~/ws-a/"},
			"mac-b": {WorkspaceDir: "~/ws-b/"},
		},
		DefaultDevices:  &[]string{"mac-a", "mac-b", "mac-a"},
		DefaultStrategy: new("rr"),
		DefaultPolicy:   new("safe"),
	}, map[string]bool{"mac-a": true, "mac-b": true})
	if err != nil {
		t.Fatalf("ApplyRoutingUpdate failed: %v", err)
	}
	if !slices.Equal(updated.DefaultDevices, []string{"mac-a", "mac-b"}) || updated.DefaultStrategy != StrategyRoundRobin || updated.DefaultPolicy != "safe" {
		t.Fatalf("unexpected updated config: %+v", updated)
	}
	if err := SaveRoutingConfig(cfgPath, updated); err != nil {
		t.Fatalf("SaveRoutingConfig failed: %v", err)
	}
	reloaded, err := LoadRoutingConfig(cfgPath)
	if err != nil || reloaded.Devices["mac-a"].WorkspaceDir != "~/ws-a" {
		t.Fatalf("LoadRoutingConfig reload failed: cfg=%+v err=%v", reloaded, err)
	}

	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	// Seed one live session on mac-a so least_agents picks mac-b.
	if _, err := hub.ApplyNodeEvent("mac-a", NodeEventPush{
		Session: SessionSnapshot{Harness: "claude", Backend: BackendRex, RawID: "raw-a1", State: "working"},
	}); err != nil {
		t.Fatal(err)
	}
	dev, repo, scope, err := SelectTargetDevice(reloaded, "channel-1", nil, StrategyLeastAgents, "proj", hub, map[string]bool{"mac-a": true, "mac-b": true})
	if err != nil || dev != "mac-b" || repo != "~/ws-b/proj" || scope != "channel-1" {
		t.Fatalf("SelectTargetDevice least_agents = (%q, %q, %q, %v)", dev, repo, scope, err)
	}

	// Tracked path affinity overrides least_agents when only mac-a has the repo tracked.
	if _, err := hub.ApplyNodeEvent("mac-a", NodeEventPush{
		Session: SessionSnapshot{Harness: "claude", Backend: BackendRex, RawID: "raw-a2", CWD: "~/ws-a/special", Repo: "special", State: "idle"},
	}); err != nil {
		t.Fatal(err)
	}
	devAff, repoAff, _, err := SelectTargetDevice(reloaded, "channel-1", nil, StrategyLeastAgents, "special", hub, map[string]bool{"mac-a": true, "mac-b": true})
	if err != nil || devAff != "mac-a" || !strings.HasSuffix(repoAff, "/special") {
		t.Fatalf("expected tracked-path affinity to pick mac-a, got dev=%q repo=%q err=%v", devAff, repoAff, err)
	}
}
