package codemode

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type stubDispatcher struct {
	calls []string
}

func (s *stubDispatcher) Search(_ context.Context, query, _, _ string, _ int) (any, error) {
	return map[string]any{"query": query, "tools": []string{"demo.echo"}}, nil
}

func (s *stubDispatcher) Info(_ context.Context, names []string, _ string) (any, error) {
	return map[string]any{"names": names}, nil
}

func (s *stubDispatcher) Call(_ context.Context, tool string, args map[string]any, pause func() func()) (any, error) {
	unpause := pause()
	defer unpause()
	s.calls = append(s.calls, tool)
	return map[string]any{"tool": tool, "echo": args["msg"]}, nil
}

func (s *stubDispatcher) ReadSkill(_ context.Context, slug, _ string) (any, error) {
	return map[string]any{"slug": slug, "content": "# Demo"}, nil
}

func (s *stubDispatcher) Fetch(_ context.Context, req FetchRequest) (FetchResponse, error) {
	return FetchResponse{Status: 200, Body: "fetched:" + req.URL}, nil
}

func TestIsBlockedEgressAddrAndAllowlist(t *testing.T) {
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "10.213.0.1", "169.254.169.254", "100.64.0.1", "192.168.1.5", "::1"} {
		if !IsBlockedEgressAddr(netip.MustParseAddr(blocked)) {
			t.Fatalf("expected %s to be blocked", blocked)
		}
	}
	if IsBlockedEgressAddr(netip.MustParseAddr("93.184.216.34")) {
		t.Fatal("expected public IP to be allowed")
	}
	if !HostMatchesAllowlist("api.linear.app", []string{"*.linear.app"}) {
		t.Fatal("expected wildcard allowlist match")
	}
	if HostMatchesAllowlist("evil.example.com", []string{"*.linear.app"}) {
		t.Fatal("expected non-matching host rejected")
	}
}

func TestSeatbeltProfileIncludesToolPlaneSecretShield(t *testing.T) {
	prof := BuildSeatbeltProfile(LocalExecOpts{
		WorkDir:    t.TempDir(),
		StateRoot:  "/tmp/fake-fleet",
		Offline:    true,
		Ephemeral:  true,
		BridgePort: 54321,
	})
	for _, want := range []string{"toolplane.db", "toolplane.sock", "localhost:54321", "(deny network-outbound"} {
		if !strings.Contains(prof, want) {
			t.Fatalf("expected %q in profile:\n%s", want, prof)
		}
	}
}

func TestExecutePythonBridgeAndPausableTimer(t *testing.T) {
	if ResolvePythonBinary("", "") == "" {
		t.Skip("python3 unavailable")
	}
	disp := &stubDispatcher{}
	res, err := Execute(context.Background(), nil, ExecRequest{
		Lang:       "python",
		Code:       "a = tools.demo.echo(msg='hi')\nb = skills.read('demo')\nf = fetch('https://example.com')\n{'a': a, 'b': b['slug'], 'f': f['body']}",
		Offline:    true,
		Ephemeral:  true,
		Timeout:    15 * time.Second,
		Dispatcher: disp,
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
	if !res.HasResult || res.Calls != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
}
