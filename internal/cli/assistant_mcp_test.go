package cli

import (
	"flag"
	"fmt"
	"net"
	"strings"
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
