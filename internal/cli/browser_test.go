package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/node"
)

func TestBrowserCLIViaMockUDS(t *testing.T) {
	tmp := t.TempDir()
	sockPath := filepath.Join(os.TempDir(), "fleet-cli-browser-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	state := node.BrowserStatus{
		Enabled:    false,
		State:      "stopped",
		Port:       9222,
		ProfileDir: filepath.Join(tmp, "chrome-profile"),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"connected": true, "browser": state})
	})
	mux.HandleFunc("GET /browser/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(state)
	})
	mux.HandleFunc("POST /browser/ensure", func(w http.ResponseWriter, _ *http.Request) {
		state.Enabled = true
		state.State = "running"
		state.Managed = true
		state.CDPURL = "http://127.0.0.1:9222"
		state.PID = 12345
		state.Tabs = 1
		_ = json.NewEncoder(w).Encode(map[string]any{"status": state})
	})
	mux.HandleFunc("POST /browser/open", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		state.Tabs++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":    state,
			"target_id": "target-1",
			"url":       req.URL,
		})
	})
	mux.HandleFunc("POST /browser/restart", func(w http.ResponseWriter, _ *http.Request) {
		state.PID = 12346
		_ = json.NewEncoder(w).Encode(map[string]any{"status": state})
	})
	mux.HandleFunc("POST /browser/stop", func(w http.ResponseWriter, _ *http.Request) {
		state.Enabled = false
		state.State = "stopped"
		state.Managed = false
		state.CDPURL = ""
		state.PID = 0
		state.Tabs = 0
		_ = json.NewEncoder(w).Encode(map[string]any{"status": state})
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	runCLI := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := Run(args, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut})
		return code, out.String(), errOut.String()
	}

	if code, out, errOut := runCLI("browser", "status", "--json"); code != 0 || !strings.Contains(out, `"state": "stopped"`) {
		t.Fatalf("status failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runCLI("browser", "ensure", "--json"); code != 0 || !strings.Contains(out, `"state": "running"`) {
		t.Fatalf("ensure failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if summary, ok := probeNodeBrowserSummary(sockPath); !ok || !strings.Contains(summary, "running (http://127.0.0.1:9222, pid 12345, tabs 1)") {
		t.Fatalf("unexpected probeNodeBrowserSummary: ok=%v summary=%q", ok, summary)
	}
	if code, out, errOut := runCLI("browser", "open", "https://example.com"); code != 0 || !strings.Contains(out, "opened tab target-1 -> https://example.com") {
		t.Fatalf("open failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runCLI("browser", "restart", "--json"); code != 0 || !strings.Contains(out, `"pid": 12346`) {
		t.Fatalf("restart failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runCLI("browser", "stop", "--json"); code != 0 || !strings.Contains(out, `"state": "stopped"`) {
		t.Fatalf("stop failed: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestBrowserSetupNoStartFallback(t *testing.T) {
	home := t.TempDir()
	stateRoot := filepath.Join(home, ".local", "state")
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", stateRoot)
	t.Setenv("FLEET_NODE_SOCK", filepath.Join(home, "missing.sock"))
	t.Setenv("FLEET_BROWSER_PORT", "9228")

	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{}}`), 0o600)

	var out, errOut bytes.Buffer
	code := Run([]string{"browser", "setup", "--no-start", "--json"}, &IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
	})
	if code != 0 {
		t.Fatalf("setup --no-start failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), `"enabled": true`) {
		t.Fatalf("expected enabled:true in setup output, got:\n%s", out.String())
	}
	cfgBytes, err := os.ReadFile(filepath.Join(stateRoot, "fleet-node", "browser.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), `"enabled": true`) || !strings.Contains(string(cfgBytes), `"port": 9228`) {
		t.Fatalf("unexpected persisted browser.json:\n%s", string(cfgBytes))
	}
}
