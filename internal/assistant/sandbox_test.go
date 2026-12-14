package assistant

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockSandboxRunner struct {
	mu           sync.Mutex
	availableErr error
	execCalls    []LocalExecOpts
	execFn       func(LocalExecOpts) (SandboxRawResult, error)
}

func newMockSandboxRunner() *mockSandboxRunner {
	return &mockSandboxRunner{}
}

func (m *mockSandboxRunner) Available(_ context.Context) error { return m.availableErr }

func (m *mockSandboxRunner) ExecLocal(_ context.Context, opts LocalExecOpts) (SandboxRawResult, error) {
	m.mu.Lock()
	m.execCalls = append(m.execCalls, opts)
	fn := m.execFn
	m.mu.Unlock()
	if fn != nil {
		return fn(opts)
	}
	return SandboxRawResult{ExitCode: 0, Stdout: "ok\n"}, nil
}

func TestEgressProxySSRFAndAuth(t *testing.T) {
	t.Parallel()
	for _, blocked := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "10.213.0.1", "::1", "fe80::1",
	} {
		addr := netip.MustParseAddr(blocked)
		if !IsBlockedEgressAddr(addr) {
			t.Fatalf("expected %s to be blocked", blocked)
		}
	}
	if IsBlockedEgressAddr(netip.MustParseAddr("93.184.216.34")) {
		t.Fatalf("expected public IP 93.184.216.34 to be allowed")
	}

	if !HostMatchesAllowlist("api.github.com", []string{"*.github.com"}) {
		t.Fatalf("expected wildcard match for api.github.com")
	}
	if HostMatchesAllowlist("evil.com", []string{"*.github.com"}) {
		t.Fatalf("expected evil.com to be rejected by allowlist")
	}

	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "nebula.internal":
			return []netip.Addr{netip.MustParseAddr("10.213.0.1")}, nil
		case "metadata.local":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		default:
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
	}
	px, err := StartEgressProxy("127.0.0.1:0", []string{"api.example.com", "nebula.internal", "metadata.local"}, lookup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = px.Close() }()

	// 1. Unauthenticated proxy request -> 407.
	proxyParsed, _ := url.Parse(px.ProxyURL())
	noAuthProxy, _ := url.Parse("http://" + proxyParsed.Host)
	noAuthClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(noAuthProxy)}}
	if resp, rErr := noAuthClient.Get("http://api.example.com/"); rErr == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("expected 407 without Proxy-Authorization, got %d", resp.StatusCode)
		}
	}

	// 2. Authenticated client: blocked port, non-allowlisted host, Nebula IP, metadata IP all blocked (403).
	authClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyParsed)}}
	for _, target := range []string{
		"http://api.example.com:8443/test",
		"http://not-allowed.com/test",
		"http://nebula.internal/v1/assistant/status",
		"http://metadata.local/latest/meta-data",
	} {
		resp, rErr := authClient.Get(target)
		if rErr != nil {
			t.Fatalf("GET %s transport error: %v", target, rErr)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for %s, got %d", target, resp.StatusCode)
		}
	}

	// Verify CONNECT rejects blocked port/IP too.
	req, _ := http.NewRequest(http.MethodConnect, "http://nebula.internal:443", nil)
	tok := base64.StdEncoding.EncodeToString([]byte("fleet:" + px.token))
	req.Header.Set("Proxy-Authorization", "Basic "+tok)
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected CONNECT to nebula.internal to fail with 403, got %d", rec.Code)
	}
}

func TestSandboxManagerAndAssistantTools(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")
	eng, err := Open(filepath.Join(tmp, "assistant.db"), cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Doctor check passes with ready mock runner.
	rep := eng.Doctor(t.Context())
	var foundSB bool
	for _, c := range rep.Checks {
		if c.Name == "sandbox" {
			foundSB = true
			if ResolveBunBinary(cfg.Sandbox.BunBin) != "" {
				if c.Status != "ok" {
					t.Fatalf("expected sandbox doctor ok, got %+v", c)
				}
			} else if c.Status != "warn" || !strings.Contains(c.Detail, "bun=missing") {
				t.Fatalf("expected sandbox doctor warn with bun=missing, got %+v", c)
			}
		}
	}
	if !foundSB {
		t.Fatalf("expected sandbox doctor check")
	}

	// Upload a file and enqueue a user message with attachment.
	uploaded, err := eng.SaveUploadedFile("general", "../../evil/sales report.csv", "text/csv", strings.NewReader("item,qty\npen,5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.Name != "sales_report.csv" {
		t.Fatalf("expected sanitized filename sales_report.csv, got %q", uploaded.Name)
	}
	msg, _, err := eng.EnqueueUserMessageWithFiles("general", "", "", []string{uploaded.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Widgets) != 1 || msg.Widgets[0].Kind != "files" {
		t.Fatalf("expected files widget on user message, got %+v", msg.Widgets)
	}
	ch, _ := eng.store.GetChannel("general")
	tail, _ := eng.store.ListContextMessages("general", ch.ContextEpoch, 10)
	promptMsgs := eng.buildPromptMessages(t.Context(), *ch, tail, cfg.Models.Aliases)
	if !strings.Contains(promptMsgs[len(promptMsgs)-1].Content.(string), "/work/in/: sales_report.csv") {
		t.Fatalf("expected prompt attachment hint, got %#v", promptMsgs[len(promptMsgs)-1].Content)
	}

	// Execute sandbox_exec in chat -> succeeds, runs in persistent workDir, detects new /work/out/ file.
	workGeneral, _ := eng.sandbox.WorkDir("general")
	runner.execFn = func(_ LocalExecOpts) (SandboxRawResult, error) {
		_ = os.WriteFile(filepath.Join(workGeneral, "out", "report.pdf"), []byte("%PDF-1.4\nmock"), 0o644)
		return SandboxRawResult{ExitCode: 0, Stdout: "generated report.pdf\n"}, nil
	}
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &[]WidgetPayload{}}
	outRaw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc1", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_exec", Arguments: `{"script":"print('hi')","lang":"python"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("offline sandbox_exec failed: %v", err)
	}
	if !strings.Contains(outRaw, "out/report.pdf") {
		t.Fatalf("expected new_files out/report.pdf in result: %s", outRaw)
	}

	// Publish generated file -> attaches files widget.
	pubRaw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc2", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_publish_file", Arguments: `{"path":"/work/out/report.pdf","title":"Sales PDF"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("sandbox_publish_file failed: %v", err)
	}
	if !strings.Contains(pubRaw, `"published":true`) || len(*tctx.Widgets) != 2 || (*tctx.Widgets)[0].Kind != "sandbox_run" || (*tctx.Widgets)[1].Kind != "files" {
		t.Fatalf("expected sandbox_run + published files widgets, got raw=%s widgets=%+v", pubRaw, *tctx.Widgets)
	}

	// Path traversal must be rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc3", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_read_file", Arguments: `{"path":"../../etc/passwd"}`},
	}, tctx); err == nil {
		t.Fatalf("expected path traversal to fail")
	}

	// Vault bridge: import agent:Notes/data.csv -> /work/in/data.csv and export /work/out/summary.md -> agent:Projects/Summary.md.
	if err := os.MkdirAll(filepath.Join(vaultDir, "Notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir, "Notes", "data.csv"), []byte("a,b\n1,2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc4", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_vault_bridge", Arguments: `{"action":"import","vault":"agent","vault_path":"Notes/data.csv"}`},
	}, tctx); err != nil {
		t.Fatalf("vault import failed: %v", err)
	}
	if _, err := eng.sandbox.WriteTextFile("general", "out/summary.md", "# Summary\nDone\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc5", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_vault_bridge", Arguments: `{"action":"export","vault":"agent","vault_path":"Projects/Summary.md","sandbox_path":"out/summary.md"}`},
	}, tctx); err == nil || !strings.Contains(err.Error(), "approval required") {
		t.Fatalf("expected HITL approval for protected vault export, got %v", err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc6", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_vault_bridge", Arguments: `{"action":"import","vault":"personal","vault_path":"Notes/data.csv"}`},
	}, tctx); err == nil || !strings.Contains(err.Error(), `unknown vault "personal"`) {
		t.Fatalf("expected unknown vault error for personal, got %v", err)
	}

	// In trusted direct chat, internet=true with explicit allowed_hosts injects egress proxy env vars without pausing.
	var seenProxyEnv bool
	runner.execFn = func(opts LocalExecOpts) (SandboxRawResult, error) {
		for _, kv := range opts.Env {
			if strings.HasPrefix(kv, "HTTPS_PROXY=http://fleet:") {
				seenProxyEnv = true
			}
		}
		return SandboxRawResult{ExitCode: 0, Stdout: "proxied"}, nil
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc7", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_exec", Arguments: `{"command":"curl https://example.com","internet":true,"allowed_hosts":["example.com"]}`},
	}, tctx); err != nil || !seenProxyEnv {
		t.Fatalf("expected trusted internet exec with allowlist to inject HTTPS_PROXY, err=%v seenProxy=%v", err, seenProxyEnv)
	}

	// Untrusted event turn requires HITL approval and, once approved, runs in ephemeral + offline mode by default.
	runner.execFn = nil
	evCtx := &toolExecContext{ChannelID: "events", Source: "event", UntrustedEvent: true, UntrustedEventSet: true, Config: eng.Config(), Widgets: &[]WidgetPayload{}}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc8", Type: "function",
		Function: ToolCallFunction{Name: "code_exec", Arguments: `{"code":"print(1)","lang":"python"}`},
	}, evCtx); err == nil {
		t.Fatal("expected untrusted code_exec to pause for HITL approval")
	} else if _, ok := errors.AsType[*approvalRequiredError](err); !ok {
		t.Fatalf("expected untrusted code_exec approvalRequiredError, got %v", err)
	}
	aprEvCtx := *evCtx
	aprEvCtx.Source = "approval"
	aprEvCtx.ApprovedReplay = true
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tc8_apr", Type: "function",
		Function: ToolCallFunction{Name: "code_exec", Arguments: `{"code":"print(1)","lang":"python"}`},
	}, &aprEvCtx); err != nil {
		t.Fatalf("expected approved untrusted code_exec to run in ephemeral offline mode, got %v", err)
	}
	lastCall := runner.execCalls[len(runner.execCalls)-1]
	if !lastCall.Offline || !lastCall.Ephemeral {
		t.Fatalf("expected untrusted code_exec Offline=true Ephemeral=true, got %+v", lastCall)
	}
}

func TestEgressProxyCloseTerminatesActiveTunnels(t *testing.T) {
	t.Parallel()
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upstreamLn.Close() }()

	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		conn, aErr := upstreamLn.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("hello"))
		_, _ = io.Copy(io.Discard, conn)
	}()

	px, err := StartEgressProxy("127.0.0.1:0", []string{"api.example.com"}, func(_ context.Context, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	px.dialTCP = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, upstreamLn.Addr().String())
	}

	proxyParsed, _ := url.Parse(px.ProxyURL())
	clientConn, err := net.DialTimeout("tcp", proxyParsed.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientConn.Close() }()

	tok := base64.StdEncoding.EncodeToString([]byte("fleet:" + px.token))
	reqStr := "CONNECT api.example.com:443 HTTP/1.1\r\nHost: api.example.com:443\r\nProxy-Authorization: Basic " + tok + "\r\n\r\n"
	if _, err := io.WriteString(clientConn, reqStr); err != nil {
		t.Fatal(err)
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(clientConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200 Connection Established") {
		t.Fatalf("expected 200 Connection Established, got %q (err=%v)", statusLine, err)
	}
	for {
		hdrLine, hErr := br.ReadString('\n')
		if hErr != nil {
			t.Fatalf("reading CONNECT headers: %v", hErr)
		}
		if hdrLine == "\r\n" || hdrLine == "\n" {
			break
		}
	}

	// Wait for initial greeting bytes from upstream before closing proxy.
	helloBuf := make([]byte, 5)
	if _, err := io.ReadFull(br, helloBuf); err != nil || string(helloBuf) != "hello" {
		t.Fatalf("expected upstream hello over tunnel, got %q (err=%v)", string(helloBuf), err)
	}

	if err := px.Close(); err != nil {
		t.Fatalf("px.Close() failed: %v", err)
	}

	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	if _, err := br.Read(buf); err == nil {
		t.Fatalf("expected client tunnel connection to close on px.Close()")
	}
	select {
	case <-upstreamDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected upstream tunnel connection to close on px.Close()")
	}
}

func TestLocalSeatbeltRunnerSecretShieldAndEphemeral(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("sandbox-exec unavailable on non-macOS host")
	}
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "state")
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	rpcTok := filepath.Join(stateRoot, "rpc.token")
	if err := os.WriteFile(rpcTok, []byte("secret-rpc-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	outsideDir := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := NewLocalSeatbeltRunner()
	mgr := NewSandboxManager(filepath.Join(stateRoot, "sandbox"), runner)
	sockPath := filepath.Join(tmp, "run", "fleet-rpc.sock")
	mgr.SetPaths(stateRoot, sockPath)

	cfg := DefaultConfig().Sandbox
	cfg.Enabled = true

	// 1. Secret shield blocks reading rpc.token and core auth/PKI keys even in trusted mode.
	for _, secretName := range []string{"rpc.token", "identity.key", "edge-session.key", "ssh-user-ca", "auth.json", "proxy.json", "ca.key", "fleet.db"} {
		secretPath := filepath.Join(stateRoot, secretName)
		if err := os.WriteFile(secretPath, []byte("secret-"+secretName+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		resSec, err := mgr.Exec(t.Context(), cfg, "ch1", SandboxExecRequest{
			Command: "cat " + secretPath,
		})
		if err != nil {
			t.Fatalf("Exec returned error for %s: %v", secretName, err)
		}
		if resSec.ExitCode == 0 || strings.Contains(resSec.Stdout, "secret-"+secretName) {
			t.Fatalf("expected Seatbelt secret shield to block reading %s, got exit=%d stdout=%q stderr=%q", secretPath, resSec.ExitCode, resSec.Stdout, resSec.Stderr)
		}
	}

	// 2. Ephemeral offline run writes inside its temp workdir, blocks writing to outsideDir, and cleans up after exit.
	resEph, err := mgr.Exec(t.Context(), cfg, "ch1", SandboxExecRequest{
		Command:   "echo ok > ./local.txt && cat ./local.txt && touch " + filepath.Join(outsideDir, "escaped") + " 2>/dev/null; echo escaped=$?",
		Offline:   true,
		Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("Ephemeral Exec failed: %v", err)
	}
	if !strings.Contains(resEph.Stdout, "ok") || !strings.Contains(resEph.Stdout, "escaped=1") {
		t.Fatalf("expected ephemeral write allowed and outside write blocked, got stdout=%q stderr=%q", resEph.Stdout, resEph.Stderr)
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("expected outside write blocked by ephemeral Seatbelt jail")
	}
	ephemLeft, _ := filepath.Glob(filepath.Join(stateRoot, "sandbox", ".ephemeral", "*"))
	if len(ephemLeft) != 0 {
		t.Fatalf("expected ephemeral dir removed on exit, got %v", ephemLeft)
	}

	// 3. Startup sweep cleans stale .ephemeral dirs.
	stale := filepath.Join(stateRoot, "sandbox", ".ephemeral", "run-stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr.CleanupStaleEphemeralWorkDirs()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected CleanupStaleEphemeralWorkDirs to remove stale dir")
	}
}

func TestSandboxAutoPublishRunWidgetAndMode(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := makeTestPNGBytes(t, 20, 20)
	runner.execFn = func(_ LocalExecOpts) (SandboxRawResult, error) {
		_ = os.WriteFile(filepath.Join(workDir, "out", "plot.png"), pngBytes, 0o644)
		return SandboxRawResult{ExitCode: 0, Stdout: "plotted\n"}, nil
	}

	var widgets []WidgetPayload
	tctx := &toolExecContext{
		ChannelID: "general",
		Source:    "chat",
		Config:    eng.Config(),
		Widgets:   &widgets,
		Published: &publishedPathTracker{},
	}
	raw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "s1", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_exec", Arguments: `{"script":"print('plotted')","lang":"python"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("sandbox_exec failed: %v", err)
	}
	if !strings.Contains(raw, `"auto_published_files":["out/plot.png"]`) {
		t.Fatalf("expected auto_published_files out/plot.png, got %s", raw)
	}
	if len(widgets) != 2 || widgets[0].Kind != "sandbox_run" || widgets[1].Kind != "files" {
		t.Fatalf("expected sandbox_run + files widgets, got %+v", widgets)
	}
	// Duplicate explicit sandbox_publish_file on out/plot.png should not add another files widget.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "s2", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_publish_file", Arguments: `{"path":"out/plot.png"}`},
	}, tctx); err != nil {
		t.Fatal(err)
	}
	if len(widgets) != 2 {
		t.Fatalf("expected deduped widgets len=2, got %d (%+v)", len(widgets), widgets)
	}

	// Discord embed skips sandbox_run internal widget.
	if emb, isHTML := widgetToDiscordEmbed(widgets[0], false); emb != nil || isHTML {
		t.Fatalf("expected sandbox_run to produce no Discord embed, got %+v isHTML=%v", emb, isHTML)
	}

	// sandbox_mode="off" omits sandbox tools; invalid sandbox_mode fails with 400.
	offTools := eng.buildToolSpecsForMode(t.Context(), "general", "", "off")
	for _, ts := range offTools {
		if strings.HasPrefix(ts.Function.Name, "sandbox_") {
			t.Fatalf("expected no sandbox_* tools when mode=off, found %s", ts.Function.Name)
		}
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "hello", UserMessageOptions{SandboxMode: "bogus"}); err == nil {
		t.Fatal("expected invalid sandbox_mode to be rejected")
	}
}

func TestSandboxWorkRootRejectsSymlinkEscapes(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(tmp, "outside-secret.txt")
	if err := os.WriteFile(outside, []byte("SECRET_DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	linkIn := filepath.Join(workDir, "in", "leak.txt")
	if err := os.Symlink(outside, linkIn); err != nil {
		t.Fatal(err)
	}
	linkOut := filepath.Join(workDir, "out", "leak.txt")
	if err := os.Symlink(outside, linkOut); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := eng.sandbox.ReadTextFile("general", "in/leak.txt", 4096); err == nil {
		t.Fatalf("expected ReadTextFile to reject symlink escaping /work")
	}
	if _, err := eng.sandbox.WriteTextFile("general", "in/leak.txt", "overwrite"); err == nil {
		t.Fatalf("expected WriteTextFile to reject symlink escaping /work")
	}
	if _, _, err := eng.PublishSandboxFile("general", "out/leak.txt", "leak"); err == nil {
		t.Fatalf("expected PublishSandboxFile to reject symlink escaping /work")
	}

	srcOutside := filepath.Join(tmp, "vault-src.txt")
	if err := os.WriteFile(srcOutside, []byte("vault"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.stageFileToSandboxIn("general", srcOutside, "leak.txt"); err == nil {
		t.Fatalf("expected stageFileToSandboxIn to reject symlink escaping /work/in")
	}
}

func TestSandboxRetentionConfigNormalization(t *testing.T) {
	t.Parallel()
	normDefault := normalizeSandboxConfig(SandboxConfig{})
	if normDefault.RetentionDays == nil || *normDefault.RetentionDays != DefaultSandboxRetentionDays {
		t.Fatalf("expected default RetentionDays=%d, got %v", DefaultSandboxRetentionDays, normDefault.RetentionDays)
	}

	zero := 0
	normZero := normalizeSandboxConfig(SandboxConfig{RetentionDays: &zero})
	if normZero.RetentionDays == nil || *normZero.RetentionDays != 0 {
		t.Fatalf("expected explicit RetentionDays=0 preserved, got %v", normZero.RetentionDays)
	}

	neg := -5
	normNeg := normalizeSandboxConfig(SandboxConfig{RetentionDays: &neg})
	if normNeg.RetentionDays == nil || *normNeg.RetentionDays != 0 {
		t.Fatalf("expected negative RetentionDays clamped to 0, got %v", normNeg.RetentionDays)
	}

	tooBig := 999
	normBig := normalizeSandboxConfig(SandboxConfig{RetentionDays: &tooBig})
	if normBig.RetentionDays == nil || *normBig.RetentionDays != MaxSandboxRetentionDays {
		t.Fatalf("expected RetentionDays clamped to %d, got %v", MaxSandboxRetentionDays, normBig.RetentionDays)
	}

	cp := copySandboxConfig(normBig)
	*cp.RetentionDays = 14
	if *normBig.RetentionDays != MaxSandboxRetentionDays {
		t.Fatalf("expected copySandboxConfig to deep-copy RetentionDays pointer")
	}
}

func TestSandboxPruneOldFilesAndEmptyDirs(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	freshTime := time.Now().Add(-2 * time.Hour)

	oldIn := filepath.Join(workDir, "in", "stale-input.csv")
	freshIn := filepath.Join(workDir, "in", "fresh-input.csv")
	oldOutNested := filepath.Join(workDir, "out", "nested", "old", "stale.pdf")
	freshOut := filepath.Join(workDir, "out", "fresh.txt")
	rootFile := filepath.Join(workDir, "keep-root.txt")
	scriptFile := filepath.Join(workDir, "in", ".fleet_run_keep.py")

	for _, p := range []string{oldIn, freshIn, oldOutNested, freshOut, rootFile, scriptFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{oldIn, oldOutNested, rootFile, scriptFile} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{freshIn, freshOut} {
		if err := os.Chtimes(p, freshTime, freshTime); err != nil {
			t.Fatal(err)
		}
	}

	_ = eng.store.UpsertSandboxFileMeta("general", "in/stale-input.csv", "", "upload", "", "")
	_ = eng.store.UpsertSandboxFileMeta("general", "in/fresh-input.csv", "", "upload", "", "")
	_ = eng.store.UpsertSandboxFileMeta("general", "out/nested/old/stale.pdf", "", "sandbox", "", "")

	stats := eng.PruneSandboxWorkspaces(time.Now())
	if stats.RemovedFiles != 2 {
		t.Fatalf("expected 2 expired files removed, got %+v", stats)
	}
	if stats.RemovedDirs != 2 {
		t.Fatalf("expected 2 empty nested dirs removed, got %+v", stats)
	}

	for _, gone := range []string{oldIn, oldOutNested, filepath.Join(workDir, "out", "nested")} {
		if _, statErr := os.Stat(gone); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s to be removed", gone)
		}
	}
	for _, kept := range []string{freshIn, freshOut, rootFile, scriptFile, filepath.Join(workDir, "in"), filepath.Join(workDir, "out")} {
		if _, statErr := os.Stat(kept); statErr != nil {
			t.Fatalf("expected %s to remain: %v", kept, statErr)
		}
	}

	metaMap, err := eng.store.ListSandboxFileMeta("general")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := metaMap["in/stale-input.csv"]; ok {
		t.Fatalf("expected stale metadata pruned")
	}
	if _, ok := metaMap["in/fresh-input.csv"]; !ok {
		t.Fatalf("expected fresh metadata preserved")
	}
}

func TestSandboxTopicLinkageAndLifecycle(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	topicA, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Q1 Taxes", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	topicB, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Budget Review", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	topicC, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Old Expenses", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}

	// Upload without topic, attach to message, then assign topic via SetMessageTopic and MoveMessageToTopic.
	recA, err := eng.SaveUploadedFileWithTopic("general", "", "tax_2025.csv", "text/csv", strings.NewReader("a,b\n1,2\n"))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, Role: "user", Content: "check tax csv"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.AttachFilesToMessage("general", msg.ID, []string{recA.ID}); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.SetMessageTopic(msg.ID, topicA.ID); err != nil {
		t.Fatal(err)
	}

	listA, err := eng.ListSandboxWorkspace("general", topicA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(listA.In) != 1 || listA.In[0].Path != "in/tax_2025.csv" || listA.In[0].TopicSlug != topicA.Slug {
		t.Fatalf("expected tax_2025.csv tied to topicA, got %+v", listA.In)
	}

	if err := eng.store.MoveMessageToTopic(msg.ID, topicB.ID); err != nil {
		t.Fatal(err)
	}
	listA, err = eng.ListSandboxWorkspace("general", topicA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(listA.In) != 0 {
		t.Fatalf("expected topicA empty after MoveMessageToTopic, got %+v", listA.In)
	}

	// Upload directly with topicC, then merge topicC into topicB.
	if _, err := eng.SaveUploadedFileWithTopic("general", topicC.ID, "receipts.csv", "text/csv", strings.NewReader("x\n1\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.MergeTopics(topicC.ID, topicB.ID); err != nil {
		t.Fatal(err)
	}

	// Nested output file created during sandbox_exec for topicB + tool output spill + unassigned file.
	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := makeTestPNGBytes(t, 12, 12)
	runner.execFn = func(_ LocalExecOpts) (SandboxRawResult, error) {
		subDir := filepath.Join(workDir, "out", "charts")
		if mkErr := os.MkdirAll(subDir, 0o755); mkErr != nil {
			return SandboxRawResult{}, mkErr
		}
		if wErr := os.WriteFile(filepath.Join(subDir, "summary.png"), pngBytes, 0o644); wErr != nil {
			return SandboxRawResult{}, wErr
		}
		return SandboxRawResult{ExitCode: 0, Stdout: "ok"}, nil
	}
	var widgets []WidgetPayload
	tctx := &toolExecContext{
		ChannelID: "general",
		TopicID:   topicB.ID,
		Source:    "chat",
		Config:    eng.Config(),
		Widgets:   &widgets,
		Published: &publishedPathTracker{},
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "s-topic", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_exec", Arguments: `{"script":"print('ok')","lang":"python"}`},
	}, tctx); err != nil {
		t.Fatal(err)
	}

	if _, _, err := eng.spillToolOutput("general", topicB.ID, "mcp__gmail__search", strings.Repeat("row\n", 100)); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SaveUploadedFileWithTopic("general", "", "unassigned.txt", "text/plain", strings.NewReader("orphan")); err != nil {
		t.Fatal(err)
	}

	listB, err := eng.ListSandboxWorkspace("general", topicB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(listB.Out) != 1 || listB.Out[0].Path != "out/charts/summary.png" || listB.Out[0].TopicID != topicB.ID {
		t.Fatalf("expected nested out/charts/summary.png tied to topicB, got %+v", listB.Out)
	}
	if len(listB.In) != 3 {
		t.Fatalf("expected 3 topicB inputs (moved, merged, spill), got %d (%+v)", len(listB.In), listB.In)
	}
	foundSpill := false
	for _, it := range listB.In {
		if it.Source == "tool_output" && it.Label == "mcp__gmail__search" {
			foundSpill = true
		}
	}
	if !foundSpill {
		t.Fatalf("expected tool_output spill with tool label in %+v", listB.In)
	}

	unassignedList, err := eng.ListSandboxWorkspace("general", "__unassigned__")
	if err != nil {
		t.Fatal(err)
	}
	if len(unassignedList.In) != 1 || unassignedList.In[0].Path != "in/unassigned.txt" {
		t.Fatalf("expected 1 unassigned input, got %+v", unassignedList.In)
	}

	// Cleanup by topic removes topicB files + empty out/charts dir, leaving unassigned.txt.
	topicStats, err := eng.CleanupSandboxWorkspace("general", "topic", topicB.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if topicStats.RemovedFiles != 4 {
		t.Fatalf("expected 4 topicB files removed, got %+v", topicStats)
	}
	if _, statErr := os.Stat(filepath.Join(workDir, "out", "charts")); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty out/charts dir pruned")
	}
	allAfter, err := eng.ListSandboxWorkspace("general", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(allAfter.In) != 1 || allAfter.In[0].Path != "in/unassigned.txt" || len(allAfter.Out) != 0 {
		t.Fatalf("expected only unassigned.txt remaining after topic cleanup, got %+v", allAfter)
	}

	// Cleanup scope=in clears remaining inputs.
	inStats, err := eng.CleanupSandboxWorkspace("general", "in", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if inStats.RemovedFiles != 1 {
		t.Fatalf("expected 1 input file removed by scope=in, got %+v", inStats)
	}
}

func TestSandboxSymlinkHardeningAndEgressProxySecurity(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// 1. ClearWorkSubdirs unlinks symlinks at /work/in and nested paths without traversing outside /work.
	outsideDir := filepath.Join(tmp, "outside-victim")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(outsideDir, "keep.txt")
	if err := os.WriteFile(keepFile, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(workDir, "in")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(workDir, "in")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(workDir, "out", "nested-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "ok.txt"), []byte("hello-sandbox"), 0o644); err != nil {
		t.Fatal(err)
	}

	// OpenSandboxFile rejects symlink escapes and opens regular files from offset 0.
	if _, _, _, oErr := eng.OpenSandboxFile("general", "out/nested-link/keep.txt"); oErr == nil {
		t.Fatalf("expected OpenSandboxFile to reject symlink escaping /work")
	}
	name, _, fh, oErr := eng.OpenSandboxFile("general", "out/ok.txt")
	if oErr != nil {
		t.Fatalf("expected OpenSandboxFile regular file to succeed: %v", oErr)
	}
	rawOK, _ := io.ReadAll(fh)
	_ = fh.Close()
	if name != "ok.txt" || string(rawOK) != "hello-sandbox" {
		t.Fatalf("unexpected OpenSandboxFile output: name=%q body=%q", name, string(rawOK))
	}

	if _, cErr := eng.sandbox.ClearWorkSubdirs("general", true, true); cErr != nil {
		t.Fatalf("ClearWorkSubdirs failed: %v", cErr)
	}
	if data, rErr := os.ReadFile(keepFile); rErr != nil || string(data) != "precious" {
		t.Fatalf("ClearWorkSubdirs traversed outside symlink target! data=%q err=%v", string(data), rErr)
	}
	if fi, lErr := os.Lstat(filepath.Join(workDir, "in")); lErr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		t.Fatalf("expected /work/in recreated as real directory, got fi=%v err=%v", fi, lErr)
	}

	// 2. readCodeResultFile rejects symlinks and oversized files.
	outsideRes := filepath.Join(tmp, "outside-res.json")
	if err := os.WriteFile(outsideRes, []byte(`{"has_result":true,"result":"leaked"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideRes, filepath.Join(workDir, ".fleet_res_sym.json")); err != nil {
		t.Fatal(err)
	}
	if has, _ := readCodeResultFile(workDir, []string{"FLEET_CODE_RESULT_PATH=/work/.fleet_res_sym.json"}); has {
		t.Fatalf("expected readCodeResultFile to reject symlink")
	}
	oversized := `{"has_result":true,"result":"` + strings.Repeat("a", maxBridgeRequestBytes+64) + `"}`
	if err := os.WriteFile(filepath.Join(workDir, ".fleet_res_big.json"), []byte(oversized), 0o644); err != nil {
		t.Fatal(err)
	}
	if has, _ := readCodeResultFile(workDir, []string{"FLEET_CODE_RESULT_PATH=/work/.fleet_res_big.json"}); has {
		t.Fatalf("expected readCodeResultFile to reject oversized file")
	}
	if err := os.WriteFile(filepath.Join(workDir, ".fleet_res_ok.json"), []byte(`{"has_result":true,"result":"ok"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if has, val := readCodeResultFile(workDir, []string{"FLEET_CODE_RESULT_PATH=/work/.fleet_res_ok.json"}); !has || val != "ok" {
		t.Fatalf("expected valid result, got has=%v val=%#v", has, val)
	}

	// 3. EgressProxy forces outReq.Host = outReq.URL.Host and sanitizes blocked private/mesh IPs.
	var seenHostMu sync.Mutex
	var seenHost string
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHostMu.Lock()
		seenHost = r.Host
		seenHostMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstreamSrv.Close()
	upURL, _ := url.Parse(upstreamSrv.URL)

	px, err := StartEgressProxy("127.0.0.1:0", []string{"api.example.com", "nebula.internal"}, func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "nebula.internal" {
			return []netip.Addr{netip.MustParseAddr("10.213.42.9")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = px.Close() }()
	px.dialTCP = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, upURL.Host)
	}

	proxyParsed, _ := url.Parse(px.ProxyURL())
	// Send a raw HTTP proxy request with mismatched Host header (like curl -H "Host: evil.cdn.internal").
	rawConn, err := net.DialTimeout("tcp", proxyParsed.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tok := base64.StdEncoding.EncodeToString([]byte("fleet:" + px.token))
	rawReq := "GET http://api.example.com/hello HTTP/1.1\r\nHost: evil.cdn.internal\r\nProxy-Authorization: Basic " + tok + "\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(rawConn, rawReq); err != nil {
		_ = rawConn.Close()
		t.Fatal(err)
	}
	rawResp, err := io.ReadAll(rawConn)
	_ = rawConn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(rawResp), "HTTP/1.1 200 OK") {
		t.Fatalf("expected 200 OK from proxy, got:\n%s", string(rawResp))
	}
	seenHostMu.Lock()
	gotHost := seenHost
	seenHostMu.Unlock()
	if gotHost != "api.example.com" {
		t.Fatalf("expected proxy to override Host header to URL.Host (api.example.com), got %q", gotHost)
	}

	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyParsed)}}

	blockedResp, err := client.Get("http://nebula.internal/secret")
	if err != nil {
		t.Fatal(err)
	}
	blockedBody, _ := io.ReadAll(blockedResp.Body)
	_ = blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden || strings.Contains(string(blockedBody), "10.213.42.9") {
		t.Fatalf("expected 403 without leaked resolved IP, got %d body=%q", blockedResp.StatusCode, string(blockedBody))
	}
}

func TestBuildLocalCodeSeatbeltProfileSecurityHardening(t *testing.T) {
	t.Parallel()
	stateRoot := filepath.Join(t.TempDir(), "state")
	rpcSock := filepath.Join(t.TempDir(), "run", "fleet-rpc.sock")
	workDir := t.TempDir()

	offlineNoBridge := BuildLocalCodeSeatbeltProfile(LocalExecOpts{
		WorkDir:      workDir,
		Offline:      true,
		Ephemeral:    true,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
	})
	if strings.Contains(offlineNoBridge, `localhost:*`) {
		t.Fatalf("expected offline Seatbelt profile NOT to allow wildcard localhost:*, got:\n%s", offlineNoBridge)
	}
	if strings.Contains(offlineNoBridge, `(allow network-outbound (remote tcp`) {
		t.Fatalf("expected offline Seatbelt without bridge port not to allow localhost TCP, got:\n%s", offlineNoBridge)
	}
	for _, want := range []string{
		`(deny network-outbound (with no-report) (remote unix-socket (regex #"/assistant\.sock$")))`,
		`(deny network-outbound (with no-report) (remote unix-socket (regex #"/fleet-rpc\.sock$")))`,
		"assistant.db-journal",
		"slacker.json",
		"ca.key",
		"fleet.db",
		"fleet.db-wal",
		"fleet.db-shm",
		".ssh",
		"assistant.sock",
		"fleet-rpc.sock",
	} {
		if !strings.Contains(offlineNoBridge, want) {
			t.Fatalf("expected Seatbelt profile to contain %q, got:\n%s", want, offlineNoBridge)
		}
	}

	offlineWithBridge := BuildLocalCodeSeatbeltProfile(LocalExecOpts{
		WorkDir:      workDir,
		Offline:      true,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
		BridgePort:   45123,
	})
	if !strings.Contains(offlineWithBridge, `(allow network-outbound (remote tcp "localhost:45123"))`) {
		t.Fatalf("expected offline Seatbelt to pin bridge port 45123, got:\n%s", offlineWithBridge)
	}

	onlinePinned := BuildLocalCodeSeatbeltProfile(LocalExecOpts{
		WorkDir:      workDir,
		Offline:      false,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
		BridgePort:   45123,
		ProxyPort:    45234,
	})
	for _, want := range []string{
		`(deny network-outbound (with no-report))`,
		`(allow network-outbound (remote tcp "localhost:45234"))`,
		`(allow network-outbound (remote tcp "localhost:45123"))`,
	} {
		if !strings.Contains(onlinePinned, want) {
			t.Fatalf("expected online pinned Seatbelt to contain %q, got:\n%s", want, onlinePinned)
		}
	}

	onlineNoProxy := BuildLocalCodeSeatbeltProfile(LocalExecOpts{
		WorkDir:      workDir,
		Offline:      false,
		StateRoot:    stateRoot,
		FleetRPCSock: rpcSock,
		BridgePort:   45123,
		ProxyPort:    0,
	})
	for _, want := range []string{
		`(deny network-outbound (with no-report) (remote tcp "localhost:*"))`,
		`(allow network-outbound (remote tcp "localhost:45123"))`,
	} {
		if !strings.Contains(onlineNoProxy, want) {
			t.Fatalf("expected online no-proxy Seatbelt to contain %q, got:\n%s", want, onlineNoProxy)
		}
	}
	if strings.Contains(onlineNoProxy, "(deny network-outbound (with no-report))\n") {
		t.Fatalf("expected online no-proxy Seatbelt not to deny all outbound internet, got:\n%s", onlineNoProxy)
	}

	// Real macOS sandbox-exec integration test: Offline=false, ProxyPort=0 blocks loopback TCP except BridgePort.
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err == nil {
		bridgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("bridge-ok"))
		}))
		defer bridgeSrv.Close()
		blockedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("blocked-should-not-reach"))
		}))
		defer blockedSrv.Close()

		bridgePort := bridgeSrv.Listener.Addr().(*net.TCPAddr).Port
		runner := NewLocalSeatbeltRunner()

		resAllowed, execErr := runner.ExecLocal(t.Context(), LocalExecOpts{
			WorkDir:      workDir,
			Command:      []string{"/usr/bin/curl", "-fsS", bridgeSrv.URL},
			Offline:      false,
			ProxyPort:    0,
			BridgePort:   bridgePort,
			StateRoot:    stateRoot,
			FleetRPCSock: rpcSock,
		})
		if execErr != nil || resAllowed.ExitCode != 0 || resAllowed.Stdout != "bridge-ok" {
			t.Fatalf("expected bridge port %d allowed when Offline=false ProxyPort=0, got err=%v exit=%d out=%q errOut=%q", bridgePort, execErr, resAllowed.ExitCode, resAllowed.Stdout, resAllowed.Stderr)
		}

		resBlocked, execErr := runner.ExecLocal(t.Context(), LocalExecOpts{
			WorkDir:      workDir,
			Command:      []string{"/usr/bin/curl", "-fsS", "--connect-timeout", "2", blockedSrv.URL},
			Offline:      false,
			ProxyPort:    0,
			BridgePort:   bridgePort,
			StateRoot:    stateRoot,
			FleetRPCSock: rpcSock,
		})
		if execErr != nil || resBlocked.ExitCode == 0 || strings.Contains(resBlocked.Stdout, "blocked-should-not-reach") {
			t.Fatalf("expected non-bridge loopback port %d blocked when Offline=false ProxyPort=0, got err=%v exit=%d out=%q", blockedSrv.Listener.Addr().(*net.TCPAddr).Port, execErr, resBlocked.ExitCode, resBlocked.Stdout)
		}

		if v6Ln, v6Err := net.Listen("tcp6", "[::1]:0"); v6Err == nil {
			defer func() { _ = v6Ln.Close() }()
			v6Srv := &httptest.Server{
				Listener: v6Ln,
				Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte("v6-blocked"))
				})},
			}
			v6Srv.Start()
			defer v6Srv.Close()
			v6Port := v6Ln.Addr().(*net.TCPAddr).Port
			resV6, v6ExecErr := runner.ExecLocal(t.Context(), LocalExecOpts{
				WorkDir:      workDir,
				Command:      []string{"/usr/bin/curl", "-fsS", "--connect-timeout", "2", "http://[::1]:" + strconv.Itoa(v6Port)},
				Offline:      false,
				ProxyPort:    0,
				BridgePort:   bridgePort,
				StateRoot:    stateRoot,
				FleetRPCSock: rpcSock,
			})
			if v6ExecErr != nil || resV6.ExitCode == 0 || strings.Contains(resV6.Stdout, "v6-blocked") {
				t.Fatalf("expected IPv6 loopback [::1]:%d blocked when Offline=false ProxyPort=0, got err=%v exit=%d out=%q", v6Port, v6ExecErr, resV6.ExitCode, resV6.Stdout)
			}
		}
	}

	// Online execution always starts EgressProxy even when AllowedHosts is empty.
	envVars, proxy, cleanup, err := prepareLocalExecEnv(t.Context(), workDir, SandboxExecRequest{
		Offline:      false,
		AllowedHosts: nil,
	}, nil)
	if err != nil {
		t.Fatalf("prepareLocalExecEnv online failed: %v", err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	if proxy != nil {
		defer func() { _ = proxy.Close() }()
	}
	if proxy == nil || proxy.ProxyURL() == "" {
		t.Fatalf("expected non-nil EgressProxy for online run even with empty AllowedHosts")
	}
	var sawHTTPProxy bool
	for _, kv := range envVars {
		if strings.HasPrefix(kv, "HTTP_PROXY="+proxy.ProxyURL()) {
			sawHTTPProxy = true
		}
	}
	if !sawHTTPProxy {
		t.Fatalf("expected HTTP_PROXY env var for online egress proxy, got %v", envVars)
	}
}

func TestSandboxViewMediaUntrustedForcesOfflineAndEphemeral(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := makeTestPNGBytes(t, 24, 24)
	if err := os.WriteFile(filepath.Join(workDir, "in", "invoice.pdf"), []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "in", "clip.mp4"), []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, 0o644); err != nil {
		t.Fatal(err)
	}

	var seenOffline, seenEphemeral bool
	runner.execFn = func(opts LocalExecOpts) (SandboxRawResult, error) {
		seenOffline = opts.Offline
		seenEphemeral = opts.Ephemeral
		if len(opts.Command) >= 2 && strings.HasSuffix(opts.Command[1], ".py") {
			scriptBytes, _ := os.ReadFile(opts.Command[1])
			script := string(scriptBytes)
			if _, after, ok := strings.Cut(script, `\"prefix\":\"`); ok {
				if prefix, _, okEnd := strings.Cut(after, `\"`); okEnd {
					_ = os.WriteFile(prefix+"_p1.png", pngBytes, 0o644)
					_ = os.WriteFile(prefix+"_f0.png", pngBytes, 0o644)
				}
			}
		}
		return SandboxRawResult{ExitCode: 0}, nil
	}

	var media []ContentPart
	untrustedCtx := &toolExecContext{
		ChannelID:         "general",
		Source:            "event",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            eng.Config(),
		PendingMedia:      &media,
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v_pdf", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"in/invoice.pdf","pages":"1"}`},
	}, untrustedCtx); err != nil {
		t.Fatalf("untrusted PDF view failed: %v", err)
	}
	if !seenOffline || !seenEphemeral {
		t.Fatalf("expected untrusted PDF view Offline=true Ephemeral=true, got offline=%v ephemeral=%v", seenOffline, seenEphemeral)
	}

	media = nil
	seenOffline, seenEphemeral = false, false
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "v_vid", Type: "function",
		Function: ToolCallFunction{Name: "sandbox_view_media", Arguments: `{"path":"in/clip.mp4","timestamps":["00:00:01"]}`},
	}, untrustedCtx); err != nil {
		t.Fatalf("untrusted video view failed: %v", err)
	}
	if !seenOffline || !seenEphemeral {
		t.Fatalf("expected untrusted video view Offline=true Ephemeral=true, got offline=%v ephemeral=%v", seenOffline, seenEphemeral)
	}
}
