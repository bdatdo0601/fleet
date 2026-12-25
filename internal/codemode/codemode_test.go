package codemode

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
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
	for _, want := range []string{"toolplane.db", "toolplane.sock", "localhost:54321", "(deny network-outbound", ".aws", ".kube", ".netrc"} {
		if !strings.Contains(prof, want) {
			t.Fatalf("expected %q in profile:\n%s", want, prof)
		}
	}
}

func TestBuildBwrapArgsMasksStateRootAndSensitiveHomePaths(t *testing.T) {
	home := t.TempDir()
	stateRoot := filepath.Join(home, ".fleet")
	workDir := filepath.Join(t.TempDir(), "work")
	for _, d := range []string{stateRoot, workDir, filepath.Join(home, ".ssh"), filepath.Join(home, ".aws")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	netrc := filepath.Join(home, ".netrc")
	if err := os.WriteFile(netrc, []byte("machine example password secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := buildBwrapArgs(LocalExecOpts{
		WorkDir:      workDir,
		StateRoot:    stateRoot,
		BridgeSocket: "/tmp/bridge.sock",
		Offline:      true,
		Command:      []string{"python3", "main.py"},
	}, os.Stat)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--unshare-net",
		"--tmpfs " + stateRoot,
		"--tmpfs " + filepath.Join(home, ".ssh"),
		"--tmpfs " + filepath.Join(home, ".aws"),
		"--ro-bind /dev/null " + netrc,
		"--bind " + workDir + " " + workDir,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in bwrap args:\n%s", want, joined)
		}
	}
	if strings.Index(joined, "--tmpfs "+stateRoot) > strings.Index(joined, "--bind "+workDir) {
		t.Fatalf("expected StateRoot tmpfs mask before WorkDir bind:\n%s", joined)
	}
}

func TestBuildExecEnvUsesStrictAllowlist(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("GITHUB_TOKEN", "ghp-secret")
	t.Setenv("CUSTOM_UNLISTED_TOKEN", "custom-secret")
	t.Setenv("FLEET_ADMIN_TOKEN", "fleet-secret")
	workDir := t.TempDir()
	env := buildExecEnv(LocalExecOpts{
		WorkDir:   workDir,
		Ephemeral: true,
		StateRoot: "/tmp/fake-fleet",
	})
	joined := strings.Join(env, "\n")
	for _, leaked := range []string{"aws-secret", "ghp-secret", "custom-secret", "fleet-secret"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("secret leaked into sandbox env: %q", leaked)
		}
	}
	if !strings.Contains(joined, "HOME="+workDir) {
		t.Fatalf("expected ephemeral HOME=%s in env", workDir)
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

func TestBridgeUnixSocketPythonShim(t *testing.T) {
	pyBin := ResolvePythonBinary("", "")
	if pyBin == "" {
		t.Skip("python3 unavailable")
	}
	sockPath := filepath.Join(os.TempDir(), "flt-cm-test-"+randomTag()+".sock")
	ctx, ptimer := NewPausableTimer(context.Background(), 15*time.Second)
	defer ptimer.Close()
	disp := &stubDispatcher{}
	br, err := StartBridgeOnSocket(ctx, sockPath, disp, ptimer, 10)
	if err != nil {
		t.Fatalf("StartBridgeOnSocket failed: %v", err)
	}
	defer br.Close()

	workDir := t.TempDir()
	shimPath := filepath.Join(workDir, "shim.py")
	userPath := filepath.Join(workDir, "user.py")
	resPath := filepath.Join(workDir, "res.json")
	if err := os.WriteFile(shimPath, []byte(pythonShimSource), 0o644); err != nil {
		t.Fatal(err)
	}
	code := "a = tools.demo.echo(msg='uds')\nb = skills.read('demo')\nf = fetch('https://example.com')\n{'a': a, 'b': b['slug'], 'f': f['body']}"
	if err := os.WriteFile(userPath, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, pyBin, shimPath)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"FLEET_TOOL_BRIDGE_URL=" + br.URL(),
		"FLEET_TOOL_BRIDGE_SOCKET=" + br.SocketPath(),
		"FLEET_TOOL_BRIDGE_TOKEN=" + br.Token(),
		"FLEET_USER_SCRIPT_PATH=" + userPath,
		"FLEET_CODE_RESULT_PATH=" + resPath,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python shim over UDS failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(resPath)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal result: %v (%s)", err, raw)
	}
	if parsed["b"] != "demo" {
		t.Fatalf("unexpected UDS result: %+v", parsed)
	}
	if _, calls := br.Snapshot(); calls != 2 {
		t.Fatalf("expected 2 bridged calls, got %d", calls)
	}
}
