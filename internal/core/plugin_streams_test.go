package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func installTestPluginForStream(t *testing.T, stateDir, name string, manifestJSON string) plugins.InstalledPlugin {
	t.Helper()
	srcDir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := plugins.Install(stateDir, srcDir)
	if err != nil {
		t.Fatalf("install plugin %s: %v", name, err)
	}
	return inst
}

func TestPluginStreamIngesterReplayPrefixAndCapabilities(t *testing.T) {
	f, tmp, _ := newTestFleet(t)
	_, lapPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	if err := agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
		Devices:        map[string]agents.DeviceWorkspace{"laptop": {WorkspaceDir: "~/workspace"}},
		DefaultDevices: []string{"laptop"},
		DefaultPolicy:  "safe",
	}); err != nil {
		t.Fatal(err)
	}

	var spawnMu sync.Mutex
	var spawnedParams []agents.NodeSpawnParams
	f.Broker.Register("laptop", &fakeCoreNodeConn{
		broker: f.Broker,
		handler: func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			_ = json.Unmarshal(req.Params, &p)
			spawnMu.Lock()
			spawnedParams = append(spawnedParams, p)
			spawnMu.Unlock()
			res, _ := json.Marshal(agents.NodeSpawnResult{
				Backend: p.Backend,
				RawID:   "raw-" + p.Name,
				Name:    p.Name,
			})
			return agents.RPCResponse{Result: res}
		},
	}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

	var (
		connCounts  = map[string]int{}
		seenCursors = map[string][]string{}
		streamMu    sync.Mutex
	)
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pluginHdr := r.Header.Get("X-Fleet-Plugin")
		streamMu.Lock()
		connCounts[pluginHdr]++
		n := connCounts[pluginHdr]
		seenCursors[pluginHdr] = append(seenCursors[pluginHdr], r.URL.Query().Get("cursor"))
		streamMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)

		if n == 1 {
			// Batch 1: valid prefixed event, unpermitted prefix event, tracked_paths action.
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			_, _ = fmt.Fprintf(w, "id: 1\ndata: %s\n\n", `{"type":"demo.hello","severity":"info","dedupe_key":"demo:1","title":"Hello from plugin","payload":{"msg":"hi"}}`)
			_, _ = fmt.Fprintf(w, "id: 2\ndata: %s\n\n", `{"type":"other.spoof","severity":"critical","dedupe_key":"other:2","title":"Blocked prefix"}`)
			_, _ = fmt.Fprintf(w, "id: 3\ndata: %s\n\n", `{"type":"plugin.action.tracked_paths","payload":{"entries":[{"device":"laptop","path":"~/workspace/tracked-only-repo","repo_name":"tracked-only-repo"}]}}`)
			if fl != nil {
				fl.Flush()
			}
			// Drop connection to force reconnect with ?cursor=3.
			return
		}

		if r.URL.Query().Get("cursor") == "3" {
			_, _ = fmt.Fprintf(w, "id: 4\ndata: %s\n\n", `{"type":"plugin.action.spawn","dedupe_key":"demo:spawn:4","payload":{"scope":"demo:room1","harness":"codex","name":"demo-task-1","devices":["laptop"],"repo_path":"~/workspace/demo-repo","prompt":"do task"}}`)
			if fl != nil {
				fl.Flush()
			}
		}
		<-r.Context().Done()
	}))
	defer streamSrv.Close()

	// 1. Install plugin WITHOUT spawn/tracked_paths capabilities first to verify capability denial.
	unprivJSON := fmt.Sprintf(`{
  "name": "unpriv",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "unpriv.",
    "stream_sources": [{"name": "main", "url": %q}]
  }
}`, streamSrv.URL)
	installTestPluginForStream(t, f.Root, "unpriv", unprivJSON)

	// Install privileged plugin WITH capabilities.
	privJSON := fmt.Sprintf(`{
  "name": "demo",
  "version": "1.0.0",
  "capabilities": ["spawn", "tracked_paths"],
  "events": {
    "emits_prefix": "demo.",
    "stream_sources": [{"name": "main", "url": %q}]
  }
}`, streamSrv.URL)
	installTestPluginForStream(t, f.Root, "demo", privJSON)

	ctx := t.Context()
	f.PluginStreams.Start(ctx)
	defer f.PluginStreams.Stop()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		spawnMu.Lock()
		nSpawn := len(spawnedParams)
		spawnMu.Unlock()
		cur, ok, _ := f.Events.GetPluginStreamCursor("demo", "main")
		if nSpawn >= 1 && ok && cur == "4" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	spawnMu.Lock()
	if len(spawnedParams) != 1 {
		spawnMu.Unlock()
		t.Fatalf("expected exactly 1 spawn (from demo, none from unpriv), got %d: %+v", len(spawnedParams), spawnedParams)
	}
	sp := spawnedParams[0]
	spawnMu.Unlock()
	if sp.Name != "demo-task-1" || sp.Policy != "auto" {
		t.Fatalf("unexpected spawned session params: %+v", sp)
	}

	// Verify tracked path was recorded only from demo (plugin:demo), not unpriv.
	paths, err := f.Agents.ListPaths("laptop", "")
	if err != nil {
		t.Fatal(err)
	}
	var sawDemoPath, sawUnprivPath bool
	for _, p := range paths {
		if p.Source == "plugin:demo" && strings.HasSuffix(p.Path, "tracked-only-repo") {
			sawDemoPath = true
		}
		if p.Source == "plugin:unpriv" {
			sawUnprivPath = true
		}
	}
	if !sawDemoPath || sawUnprivPath {
		t.Fatalf("unexpected tracked paths: sawDemo=%v sawUnpriv=%v paths=%+v", sawDemoPath, sawUnprivPath, paths)
	}

	// Verify event bus received demo.hello with origin_plugin=demo and rejected other.spoof.
	evs, err := f.Events.List(events.Filter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var sawDemoHello, sawOtherSpoof bool
	for _, ev := range evs {
		if ev.Type == "demo.hello" {
			sawDemoHello = true
			if !IsSelfEchoForPlugin("demo", ev) {
				t.Fatalf("expected IsSelfEchoForPlugin=true for demo.hello, got %+v", ev)
			}
		}
		if ev.Type == "other.spoof" {
			sawOtherSpoof = true
		}
	}
	if !sawDemoHello || sawOtherSpoof {
		t.Fatalf("unexpected events: sawDemoHello=%v sawOtherSpoof=%v", sawDemoHello, sawOtherSpoof)
	}

	streamMu.Lock()
	defer streamMu.Unlock()
	if !strings.Contains(strings.Join(seenCursors["demo"], ","), "3") {
		t.Fatalf("expected reconnect with cursor=3 for demo, saw %+v", seenCursors)
	}
}

func TestPluginStreamIngesterConcurrentReloadAndStop(t *testing.T) {
	f, _, _ := newTestFleet(t)

	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer streamSrv.Close()

	manifestJSON := fmt.Sprintf(`{
  "name": "race-demo",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "racedemo.",
    "stream_sources": [{"name": "main", "url": %q}]
  }
}`, streamSrv.URL)
	installTestPluginForStream(t, f.Root, "race-demo", manifestJSON)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.PluginStreams.Start(ctx)

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 10 {
				f.PluginStreams.Reload()
			}
		})
	}
	wg.Go(func() {
		time.Sleep(5 * time.Millisecond)
		f.PluginStreams.Stop()
	})
	wg.Wait()

	// Subsequent Reload and Stop after Stop must be safe no-ops.
	f.PluginStreams.Reload()
	f.PluginStreams.Stop()
}

func TestPluginStreamIngesterSkipsMismatchedOS(t *testing.T) {
	f, _, _ := newTestFleet(t)
	otherOS := "linux"
	if runtime.GOOS == "linux" {
		otherOS = "darwin"
	}

	var mu sync.Mutex
	var hitStreams []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hitStreams = append(hitStreams, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	manifestJSON := fmt.Sprintf(`{
  "name": "os-stream",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "osstream.",
    "stream_sources": [
      {"name": "match", "url": %q, "os": [%q]},
      {"name": "skip", "url": %q, "os": [%q]}
    ]
  }
}`, srv.URL+"/match", runtime.GOOS, srv.URL+"/skip", otherOS)
	installTestPluginForStream(t, f.Root, "os-stream", manifestJSON)

	f.PluginStreams.Start(t.Context())
	defer f.PluginStreams.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hits := len(hitStreams)
		mu.Unlock()
		if hits > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(hitStreams, ","), "/match") {
		t.Fatalf("expected matching OS stream to connect, got %+v", hitStreams)
	}
	if strings.Contains(strings.Join(hitStreams, ","), "/skip") {
		t.Fatalf("expected mismatched OS stream to be skipped, got %+v", hitStreams)
	}
}

func TestPluginStreamIngesterRecordsMalformedPayloadToDLQ(t *testing.T) {
	f, _, _ := newTestFleet(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "id: 1\nevent: bad.event\ndata: {not-valid-json\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	manifestJSON := fmt.Sprintf(`{
  "name": "bad-payload-plugin",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "bad.",
    "stream_sources": [{"name": "main", "url": %q}]
  }
}`, srv.URL)
	installTestPluginForStream(t, f.Root, "bad-payload-plugin", manifestJSON)

	f.PluginStreams.Start(t.Context())
	defer f.PluginStreams.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dead, err := f.Events.ListDeadEvents(events.DeadEventFilter{
			Consumer: "plugin_stream:bad-payload-plugin:main",
			Status:   events.DeadEventStatusDead,
		})
		if err == nil && len(dead) == 1 {
			if dead[0].ErrorCode != events.DeadEventErrNormalizer || dead[0].EventType != "bad.event" {
				t.Fatalf("unexpected dead event record: %+v", dead[0])
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for malformed plugin stream payload in DLQ")
}
