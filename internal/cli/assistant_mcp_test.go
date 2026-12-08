package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
)

func TestResolveLoopbackBindAndFinalizeRedirectURI(t *testing.T) {
	// Port-less --redirect-uri binds an ephemeral port and rewrites u.Host with the bound port.
	bindAddr, cbPath, err := resolveLoopbackBind(0, "http://127.0.0.1/oauth2callback")
	if err != nil {
		t.Fatalf("resolveLoopbackBind port-less failed: %v", err)
	}
	if bindAddr != "127.0.0.1:0" || cbPath != "/oauth2callback" {
		t.Fatalf("unexpected bindAddr=%q cbPath=%q", bindAddr, cbPath)
	}
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		t.Fatal(err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()

	got, err := finalizeLoopbackRedirectURL("http://127.0.0.1/oauth2callback", tcpAddr, cbPath)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/oauth2callback", tcpAddr.Port)
	if got != want {
		t.Fatalf("finalizeLoopbackRedirectURL port-less = %q, want %q", got, want)
	}

	// Port 0 in --redirect-uri is also rewritten to the actual bound port.
	gotZero, err := finalizeLoopbackRedirectURL("http://localhost:0/cb", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 43210}, "/cb")
	if err != nil {
		t.Fatal(err)
	}
	if gotZero != "http://localhost:43210/cb" {
		t.Fatalf("finalizeLoopbackRedirectURL port 0 = %q, want http://localhost:43210/cb", gotZero)
	}

	// Explicit non-zero port is preserved.
	gotExplicit, err := finalizeLoopbackRedirectURL("http://127.0.0.1:9876/cb", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9876}, "/cb")
	if err != nil {
		t.Fatal(err)
	}
	if gotExplicit != "http://127.0.0.1:9876/cb" {
		t.Fatalf("finalizeLoopbackRedirectURL explicit = %q", gotExplicit)
	}

	// Reject non-http or non-loopback redirect URIs.
	for _, bad := range []string{
		"https://127.0.0.1:8080/cb",
		"http://example.com:8080/cb",
		"javascript:alert(1)",
	} {
		if _, _, err := resolveLoopbackBind(0, bad); err == nil {
			t.Fatalf("expected error for invalid redirect URI %q", bad)
		}
	}
}

func TestValidateBrowserURL(t *testing.T) {
	for _, good := range []string{
		"http://127.0.0.1:8080/auth",
		"https://accounts.google.com/o/oauth2/v2/auth?client_id=abc",
	} {
		if _, err := validateBrowserURL(good); err != nil {
			t.Fatalf("expected %q to be valid, got err=%v", good, err)
		}
	}
	for _, bad := range []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.com/resource",
		"/relative/path",
		"https:///missing-host",
	} {
		if _, err := validateBrowserURL(bad); err == nil || !strings.Contains(err.Error(), "http or https") {
			t.Fatalf("expected http/https scheme error for %q, got %v", bad, err)
		}
	}
}

func TestAssistantSetupHostAccessFlags(t *testing.T) {
	fs := flag.NewFlagSet("assistant setup", flag.ContinueOnError)
	var opts assistantSetupFlags
	registerAssistantSetupFlags(fs, &opts)
	_, err := parseFlagsInterspersed(fs, []string{
		"--host-access",
		"--host-exec",
		"--host-auto-read-exec",
		"--host-exec-timeout", "45",
		"--host-path", "dots=~/.config:rw",
		"--host-path", "logs=~/.fleet:ro",
	})
	if err != nil {
		t.Fatalf("parseFlagsInterspersed failed: %v", err)
	}
	cfg := assistant.DefaultConfig()
	if err := applyAssistantSetupFlags(&cfg, opts, &IO{}); err != nil {
		t.Fatalf("applyAssistantSetupFlags failed: %v", err)
	}
	if !cfg.HostAccess.Enabled || !cfg.HostAccess.AllowExec || !cfg.HostAccess.AutoAllowReadExec || cfg.HostAccess.ExecTimeoutSec != 45 {
		t.Fatalf("unexpected HostAccess flags applied: %+v", cfg.HostAccess)
	}
	if len(cfg.HostAccess.Paths) != 2 ||
		cfg.HostAccess.Paths[0].Name != "dots" || cfg.HostAccess.Paths[0].Mode != assistant.HostPathModeReadWrite ||
		cfg.HostAccess.Paths[1].Name != "logs" || cfg.HostAccess.Paths[1].Mode != assistant.HostPathModeReadOnly {
		t.Fatalf("unexpected HostAccess.Paths: %+v", cfg.HostAccess.Paths)
	}
}

func TestAssistantMCPRestartCommand(t *testing.T) {
	var callNum atomic.Int32
	var gotPath, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		w.Header().Set("Content-Type", "application/json")
		if callNum.Add(1) == 1 {
			_ = json.NewEncoder(w).Encode(assistant.MCPRestartResult{
				Name:         "dyn",
				Status:       "restarted",
				ToolCount:    2,
				Tools:        []string{"ping", "new_tool"},
				AddedTools:   []string{"new_tool"},
				RemovedTools: []string{"old_tool"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(assistant.MCPRestartResult{
			Name:     "gcal",
			Status:   "oauth_required",
			NextStep: "Run 'fleet assistant mcp-auth gcal'",
		})
	}))
	defer srv.Close()

	etcDir := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etcDir)
	nodeCfg, _ := json.Marshal(map[string]string{"name": "laptop", "api": srv.URL})
	if err := os.WriteFile(filepath.Join(etcDir, "fleet.json"), nodeCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cio := &IO{Stdout: &out, Stderr: &out}
	if err := cmdAssistant([]string{"mcp-restart", "Dyn"}, cio); err != nil {
		t.Fatalf("cmdAssistant mcp-restart failed: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/assistant/mcp/dyn/restart" {
		t.Fatalf("unexpected HTTP call: %s %s", gotMethod, gotPath)
	}
	text := out.String()
	if !strings.Contains(text, `restarted MCP server "dyn" (2 tool(s))`) ||
		!strings.Contains(text, "added: new_tool") ||
		!strings.Contains(text, "removed: old_tool") {
		t.Fatalf("unexpected CLI output: %s", text)
	}

	out.Reset()
	if err := cmdAssistant([]string{"mcp-restart", "gcal"}, cio); err != nil {
		t.Fatalf("cmdAssistant mcp-restart oauth failed: %v", err)
	}
	if !strings.Contains(out.String(), "requires OAuth authorization") {
		t.Fatalf("expected oauth_required warning, got: %s", out.String())
	}
}
