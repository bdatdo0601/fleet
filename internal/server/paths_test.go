package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestAgentPathsTrackingAPIAndPermissions(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// 1. Node event records cwd & repo.
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			RawID:   "hb1",
			CWD:     "/Users/alice/workspace/fleet",
			Repo:    "fleet",
			State:   "working",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Agent routing config records workspace_dir and slacker config records channel-mapped repo paths.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"devices": map[string]any{
			"lighthouse": map[string]any{"workspace_dir": "~/workspace"},
			"office":     map[string]any{"workspace_dir": "/Users/alice/src"},
		},
		"default_devices": []string{"lighthouse", "office"},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("POST /v1/agents/config failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"channels": map[string]any{
			"C1": map[string]any{"channel_id": "C1", "device": "office", "repo_path": "alpha"},
		},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("POST /v1/slacker/config failed: %v", err)
	}

	// 3. RecordPath records spawned/tracked repos.
	if err := f.Agents.RecordPath("office", "/Users/alice/src/beta", "beta", "spawn", true); err != nil {
		t.Fatal(err)
	}
	if err := f.Agents.RecordPath("office", "/Users/alice/src/gamma", "gamma", "spawn", true); err != nil {
		t.Fatal(err)
	}

	// Verify GET /v1/agents/paths enriches subpath, tilde_path, repos, and workspaces.
	var cat struct {
		Paths      []agents.TrackedPath `json:"paths"`
		Repos      []string             `json:"repos"`
		Workspaces map[string][]string  `json:"workspaces"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/agents/paths", nil, 5*time.Second, nil, &cat); err != nil {
		t.Fatalf("GET /v1/agents/paths failed: %v", err)
	}

	byKey := map[string]agents.TrackedPath{}
	for _, p := range cat.Paths {
		byKey[p.Device+"|"+p.Path] = p
	}
	lhFleet, ok := byKey["lighthouse|/Users/alice/workspace/fleet"]
	if !ok || lhFleet.Subpath != "fleet" || lhFleet.TildePath != "~/workspace/fleet" || lhFleet.Repo != "fleet" {
		t.Fatalf("unexpected lighthouse fleet tracked path: %+v (all=%+v)", lhFleet, cat.Paths)
	}
	officeBeta, ok := byKey["office|/Users/alice/src/beta"]
	if !ok || officeBeta.Subpath != "beta" || officeBeta.Source != "spawn" {
		t.Fatalf("unexpected office beta tracked path: %+v", officeBeta)
	}
	if _, ok := byKey["office|/Users/alice/src/alpha"]; !ok {
		t.Fatalf("expected channel mapping office|/Users/alice/src/alpha in %+v", cat.Paths)
	}
	if _, ok := byKey["office|/Users/alice/src/gamma"]; !ok {
		t.Fatalf("expected slacker job office|/Users/alice/src/gamma in %+v", cat.Paths)
	}
	for _, wantRepo := range []string{"alpha", "beta", "fleet", "gamma"} {
		if !slices.Contains(cat.Repos, wantRepo) {
			t.Fatalf("expected repo %q in %v", wantRepo, cat.Repos)
		}
	}
	if !slices.Contains(cat.Workspaces["lighthouse"], "~/workspace") || !slices.Contains(cat.Workspaces["office"], "/Users/alice/src") {
		t.Fatalf("unexpected workspace suggestions: %+v", cat.Workspaces)
	}

	// Managed device cannot add or delete paths on another device (403), but CAN on itself (200).
	f.IdentifyOverride = func(string) *registry.Device { return office }
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/paths", map[string]string{
		"device": "lighthouse", "path": "/tmp/hijack",
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for cross-device POST /v1/agents/paths, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodDelete, "/v1/agents/paths?device=lighthouse&path=/Users/alice/workspace/fleet", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for cross-device DELETE /v1/agents/paths, got %v", err)
	}

	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/paths", map[string]string{
		"path": "delta",
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("managed self POST /v1/agents/paths failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodDelete, "/v1/agents/paths?path=/Users/alice/src/delta", nil, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("managed self DELETE /v1/agents/paths failed: %v", err)
	}

	// Re-opening core.Fleet does NOT resurrect deleted paths once backfilled.
	stateRoot := f.Root
	_ = f.Close()
	f2, err := core.Open(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f2.Close() }()
	// Avoid double close in cleanup by leaving f closed; f.Close is idempotent.
	afterReopen, err := f2.Agents.ListPaths("office", "delta")
	if err != nil || len(afterReopen) != 0 {
		t.Fatalf("expected deleted path to stay deleted on reopen, got %+v err=%v", afterReopen, err)
	}
}
