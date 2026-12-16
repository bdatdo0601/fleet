package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/server"
)

const testPass = "correct horse battery staple"

func setupCLIServer(t *testing.T) (*core.Fleet, *httptest.Server, string) {
	t.Helper()
	if _, err := exec.LookPath("nebula-cert"); err != nil {
		t.Skip("nebula-cert not installed")
	}
	tmp := t.TempDir()
	pkiDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(pkiDir, 0o755)
	t.Setenv("FLEET_NEBULA_ETC", pkiDir)
	t.Setenv("FLEET_STATE_DIR", filepath.Join(tmp, "state"))

	pubFile := filepath.Join(tmp, "lighthouse.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lighthouse.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	lhPub, _ := os.ReadFile(pubFile)
	f, err := core.Initialize(core.InitOpts{
		Root: filepath.Join(tmp, "state"), Host: "home.example.com", Port: 443,
		LanIP: "192.168.1.50", Passphrase: testPass, LighthousePubkey: string(lhPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	srv := httptest.NewServer(server.NewHandler(f, true))
	t.Cleanup(srv.Close)

	nodeBytes, _ := json.Marshal(client.NodeConfig{Name: "lighthouse", API: srv.URL})
	_ = os.WriteFile(filepath.Join(pkiDir, "fleet.json"), nodeBytes, 0o644)
	return f, srv, tmp
}

func setupCLIAssistantServer(t *testing.T) (*core.Fleet, *assistant.Engine, *httptest.Server, string) {
	t.Helper()
	if _, err := exec.LookPath("nebula-cert"); err != nil {
		t.Skip("nebula-cert not installed")
	}
	tmp := t.TempDir()
	pkiDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(pkiDir, 0o755)
	t.Setenv("FLEET_NEBULA_ETC", pkiDir)
	t.Setenv("FLEET_STATE_DIR", filepath.Join(tmp, "state"))

	sockDir, err := os.MkdirTemp("", "fltclisock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("FLEET_ASSISTANT_RUN_DIR", sockDir)

	pubFile := filepath.Join(tmp, "lighthouse.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lighthouse.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	lhPub, _ := os.ReadFile(pubFile)
	f, err := core.Initialize(core.InitOpts{
		Root: filepath.Join(tmp, "state"), Host: "home.example.com", Port: 443,
		LanIP: "192.168.1.50", Passphrase: testPass, LighthousePubkey: string(lhPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	signer := assistant.NewApprovalTicketSigner([]byte("0123456789abcdef0123456789abcdef"))
	rpcSock := filepath.Join(sockDir, "fleet-rpc.sock")
	asstSock := filepath.Join(sockDir, "assistant.sock")
	rpcSrv := server.NewAssistantRPCServer(server.AssistantRPCOpts{
		Fleet:      f,
		SocketPath: rpcSock,
		RPCToken:   "cli-test-rpc-token",
		PolicyDir:  f.Root,
		Signer:     signer,
		OwnerHome:  tmp,
	})
	rpcLn, err := net.Listen("unix", rpcSock)
	if err != nil {
		t.Fatal(err)
	}
	rpcHTTP := &http.Server{Handler: rpcSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rpcHTTP.Serve(rpcLn) }()
	t.Cleanup(func() { _ = rpcHTTP.Close() })

	rpcClient := assistant.NewFleetRPCClient(rpcSock, "cli-test-rpc-token")
	remoteDeps := assistant.NewRemoteFleetDeps(rpcClient)
	asstRoot := filepath.Join(tmp, "assistant-state")
	eng, err := assistant.Open(
		filepath.Join(asstRoot, "assistant.db"),
		filepath.Join(asstRoot, "assistant.json"),
		filepath.Join(asstRoot, "assistant-vault"),
		remoteDeps,
	)
	if err != nil {
		t.Fatal(err)
	}
	eng.SetUserSpaceMode(true)
	asstLn, err := net.Listen("unix", asstSock)
	if err != nil {
		t.Fatal(err)
	}
	asstHTTP := &http.Server{Handler: server.NewAssistantDaemonHandler(eng, true), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = asstHTTP.Serve(asstLn) }()
	t.Cleanup(func() {
		eng.Stop()
		_ = eng.Close()
		remoteDeps.Close()
		_ = asstHTTP.Close()
	})

	bridge := server.NewAssistantBridge(server.AssistantBridgeOpts{
		SocketPath: asstSock,
		Fleet:      f,
		Signer:     signer,
		PolicyDir:  f.Root,
		OwnerHome:  tmp,
	})
	srv := httptest.NewServer(server.NewHandler(f, true, bridge))
	t.Cleanup(srv.Close)

	nodeBytes, _ := json.Marshal(client.NodeConfig{Name: "lighthouse", API: srv.URL})
	_ = os.WriteFile(filepath.Join(pkiDir, "fleet.json"), nodeBytes, 0o644)
	return f, eng, srv, tmp
}

func TestParseFlagsInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	force := fs.Bool("force", false, "")
	group := fs.String("group", "managed", "")
	pos, err := parseFlagsInterspersed(fs, []string{"laptop", "--force", "--group", "admin"})
	if err != nil || len(pos) != 1 || pos[0] != "laptop" || !*force || *group != "admin" {
		t.Fatalf("unexpected interspersed parse: pos=%v force=%v group=%s err=%v", pos, *force, *group, err)
	}
}

func TestCLIApproveReasksPassphraseAndLSAndAgents(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	lapPubFile := filepath.Join(tmp, "lap.pub")
	_ = pki.Keygen(filepath.Join(tmp, "lap.key"), lapPubFile)
	lapPub, _ := os.ReadFile(lapPubFile)

	reqBlock, err := codes.Encode(codes.Request, map[string]any{"v": 1, "name": "laptop", "pubkey": string(lapPub)})
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	var out, errBuf bytes.Buffer
	rc := Run([]string{"approve", "--group", "admin"}, &IO{
		Stdin:  strings.NewReader(reqBlock + "\n"),
		Stdout: &out,
		Stderr: &errBuf,
		ConfirmFn: func(string) error {
			return nil
		},
		AskPassphrase: func(bool) (string, error) {
			calls++
			if calls == 1 {
				return "typo", nil
			}
			return testPass, nil
		},
	})
	if rc != 0 || calls != 2 || !strings.Contains(out.String(), "wrong CA passphrase, try again") {
		t.Fatalf("approve failed: rc=%d calls=%d out=%q err=%q", rc, calls, out.String(), errBuf.String())
	}

	var resp map[string]any
	if err := codes.Decode(codes.Response, out.String(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["name"] != "laptop" || resp["ip"] != "10.213.0.2" {
		t.Fatalf("unexpected decoded approve response: %+v", resp)
	}

	// `fleet ls` includes CLIENT column
	var lsOut, lsErr bytes.Buffer
	rc = Run([]string{"ls"}, &IO{Stdin: strings.NewReader(""), Stdout: &lsOut, Stderr: &lsErr})
	if rc != 0 || !strings.Contains(lsOut.String(), "CLIENT") || !strings.Contains(lsOut.String(), "laptop") {
		t.Fatalf("ls failed: rc=%d out=%q err=%q", rc, lsOut.String(), lsErr.String())
	}

	// `fleet agents` & `fleet agents rename`
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:       "antigravity",
			Backend:       agents.BackendApp,
			RawID:         "agy-ss1",
			CWD:           tmp,
			State:         "waiting_permission",
			PendingAction: map[string]string{"kind": "permission", "tool": "ask_permission", "detail": "Write /etc/hosts", "event": "PreToolUse"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var rnOut bytes.Buffer
	rc = Run([]string{"agents", "rename", "agy-ss1", "ui-lead"}, &IO{Stdin: strings.NewReader(""), Stdout: &rnOut, Stderr: &lsErr})
	if rc != 0 || !strings.Contains(rnOut.String(), "lighthouse:antigravity:agy-ss1 -> ui-lead") {
		t.Fatalf("rename failed: rc=%d out=%q", rc, rnOut.String())
	}
	var agOut bytes.Buffer
	rc = Run([]string{"agents", "--waiting"}, &IO{Stdin: strings.NewReader(""), Stdout: &agOut, Stderr: &lsErr})
	if rc != 0 || !strings.Contains(agOut.String(), "ui-lead") || !strings.Contains(agOut.String(), "waiting_permission") {
		t.Fatalf("agents --waiting failed: rc=%d out=%q", rc, agOut.String())
	}
}

func TestCLIReportsErrorsWithoutStacktrace(t *testing.T) {
	t.Setenv("FLEET_NEBULA_ETC", t.TempDir())
	var out, errBuf bytes.Buffer
	rc := Run([]string{"ls"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 1 || !strings.Contains(errBuf.String(), "hasn't joined a fleet") {
		t.Fatalf("unexpected error output: rc=%d err=%q", rc, errBuf.String())
	}
}

func TestParseSessionActionArgs(t *testing.T) {
	parsed, err := parseSessionActionArgs([]string{"start", "--rex", "--model", "pro", "my-task", "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !parsed.useRex || parsed.useTmux || parsed.model != "pro" || len(parsed.positional) != 3 {
		t.Fatalf("unexpected parsed args: %+v", parsed)
	}

	parsedEq, err := parseSessionActionArgs([]string{"start", "--tmux", "--model=flash", "my-task", "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if parsedEq.useRex || !parsedEq.useTmux || parsedEq.model != "flash" {
		t.Fatalf("unexpected parsed = args: %+v", parsedEq)
	}

	if _, err := parseSessionActionArgs([]string{"start", "--rex", "--tmux", "my-task", "/tmp"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected --rex/--tmux conflict error, got %v", err)
	}
}

func TestCLIUsageAndStatusLine(t *testing.T) {
	f, srv, _ := setupCLIServer(t)
	_ = srv
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Use shell builtins so macOS executable scanning and extra forks cannot stall under suite load.
	wrapCmd := `IFS= read -r line || [ -n "$line" ]; case "$line" in *Claude*) printf 'ok-status\n' ;; esac`
	payload := `{"model":{"display_name":"Claude Opus"},"rate_limits":{"five_hour":{"used_percentage":18.0,"resets_at":1796000000}}}`
	var out, errBuf bytes.Buffer
	rc := Run([]string{"statusline", "claude", "--wrap", wrapCmd}, &IO{
		Stdin: strings.NewReader(payload), Stdout: &out, Stderr: &errBuf,
	})
	if rc != 0 || strings.TrimSpace(out.String()) != "ok-status" {
		t.Fatalf("statusline claude failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"usage", "--cached", "--json"}, &IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf,
	})
	if rc != 0 || !strings.Contains(out.String(), `"harness": "claude"`) || !strings.Contains(out.String(), `"used_percent": 18`) {
		t.Fatalf("usage --cached --json failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	// Verify compact usage footer appears in `fleet agents` output too.
	out.Reset()
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "s1",
			CWD:     home,
			State:   "working",
		},
	}); err != nil {
		t.Fatal(err)
	}
	rc = Run([]string{"agents"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "Usage: claude 5h 18%") {
		t.Fatalf("expected compact usage footer in fleet agents, got rc=%d out=%q", rc, out.String())
	}
}

func TestCLIAssistantAutoApproveFlags(t *testing.T) {
	_, eng, _, _ := setupCLIAssistantServer(t)

	var out, errBuf bytes.Buffer
	// Enable global auto-approve via CLI.
	rc := Run([]string{"assistant", "setup", "--auto-approve", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "auto_approve=true") {
		t.Fatalf("assistant setup --auto-approve failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if !eng.Config().AutoApprove {
		t.Fatalf("expected Config.AutoApprove=true after CLI setup")
	}

	// Verify status reports both flags.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "status"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "auto_approve=true") || !strings.Contains(out.String(), "discord_auto_approve=false") {
		t.Fatalf("assistant status unexpected: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	// Enable Discord auto-approve without clobbering global auto-approve, then disable both explicitly.
	out.Reset()
	rc = Run([]string{"assistant", "setup", "--discord-auto-approve", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !eng.Config().AutoApprove || !eng.Config().Discord.AutoApprove {
		t.Fatalf("assistant setup --discord-auto-approve failed: rc=%d cfg=%+v err=%q", rc, eng.Config(), errBuf.String())
	}

	out.Reset()
	rc = Run([]string{"assistant", "setup", "--no-auto-approve", "--discord-no-auto-approve", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || eng.Config().AutoApprove || eng.Config().Discord.AutoApprove {
		t.Fatalf("assistant setup --no-auto-approve/--discord-no-auto-approve failed: rc=%d cfg=%+v err=%q", rc, eng.Config(), errBuf.String())
	}

	// Conflicting flags must fail cleanly.
	errBuf.Reset()
	if rc := Run([]string{"assistant", "setup", "--auto-approve", "--no-auto-approve", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc == 0 {
		t.Fatalf("expected conflicting --auto-approve/--no-auto-approve to fail")
	}
	errBuf.Reset()
	if rc := Run([]string{"assistant", "setup", "--discord-auto-approve", "--discord-no-auto-approve", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc == 0 {
		t.Fatalf("expected conflicting --discord-auto-approve/--discord-no-auto-approve to fail")
	}

	// `fleet assistant ask --auto-approve` enqueues inbox event with auto_approve=true.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "ask", "--auto-approve", "write", "report"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "queued message") {
		t.Fatalf("assistant ask --auto-approve failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	ev, err := eng.Store().ClaimNextInbox()
	if err != nil || ev == nil || !strings.Contains(ev.PayloadJSON, `"auto_approve":true`) {
		t.Fatalf("expected queued inbox payload with auto_approve=true, got %+v (err=%v)", ev, err)
	}
}

func TestCLIAssistantNodeCommands(t *testing.T) {
	var out, errBuf bytes.Buffer
	rc := Run([]string{"assistant", "--help"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "node-install") || !strings.Contains(out.String(), "node-uninstall") {
		t.Fatalf("expected node-install and node-uninstall in assistant help, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "node-install", "--policy", "bogus"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc == 0 || !strings.Contains(errBuf.String(), "invalid policy") {
		t.Fatalf("expected invalid policy error on node-install, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "node-install", "--backend", "bogus"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc == 0 || !strings.Contains(errBuf.String(), "invalid --backend") {
		t.Fatalf("expected invalid --backend error on node-install, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
}

func TestCLIJoinRejectsTraversalAndHelpPrintsDefaults(t *testing.T) {
	pendDir := t.TempDir()
	t.Setenv("FLEET_PENDING_DIR", pendDir)
	t.Setenv("FLEET_NEBULA_ETC", t.TempDir())

	for _, bad := range []string{"../evil", "bad/name", ".hidden", "UPPER"} {
		var out, errBuf bytes.Buffer
		rc := Run([]string{"join", bad}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		if rc == 0 || !strings.Contains(errBuf.String(), "invalid device name") {
			t.Fatalf("expected invalid device name error for %q, got rc=%d err=%q", bad, rc, errBuf.String())
		}
	}
	entries, err := os.ReadDir(pendDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected empty pending dir after rejected join, got entries=%v err=%v", entries, err)
	}

	// Subcommand --help prints subcommand flag defaults instead of generic top-level usage.
	var helpOut, helpErr bytes.Buffer
	rc := Run([]string{"join", "--help"}, &IO{Stdin: strings.NewReader(""), Stdout: &helpOut, Stderr: &helpErr})
	if rc != 0 || !strings.Contains(helpOut.String(), "-force") || strings.Contains(helpOut.String(), "approve-mobile") {
		t.Fatalf("expected subcommand help defaults for join --help, got rc=%d out=%q err=%q", rc, helpOut.String(), helpErr.String())
	}

	// Zero-positional subcommand rejects unexpected positional args.
	var posOut, posErr bytes.Buffer
	rc = Run([]string{"ls", "unexpected"}, &IO{Stdin: strings.NewReader(""), Stdout: &posOut, Stderr: &posErr})
	if rc == 0 || !strings.Contains(posErr.String(), "unexpected arguments") {
		t.Fatalf("expected unexpected arguments error on ls, got rc=%d err=%q", rc, posErr.String())
	}
}

func TestCLIAssistantSetupPreservesEnableZDRAndRejectsSandboxConflict(t *testing.T) {
	f, eng, _, _ := setupCLIAssistantServer(t)

	var out, errBuf bytes.Buffer
	rc := Run([]string{"assistant", "setup", "--enable=false", "--zdr=false", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("initial setup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if eng.Config().Enabled || eng.Config().ZDR {
		t.Fatalf("expected Enabled=false and ZDR=false, got %+v", eng.Config())
	}

	// Partial update must not clobber enable or zdr back to true.
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "setup", "--model", "openai/gpt-4o-mini", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("partial setup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	cfg := eng.Config()
	if cfg.Enabled || cfg.ZDR || cfg.Models.DefaultChat != "openai/gpt-4o-mini" {
		t.Fatalf("partial setup clobbered enable/zdr or missed model: %+v", cfg)
	}

	// --owner-host-exec toggles the owner policy capability through the Permissions API.
	for _, tc := range []struct {
		arg  string
		want string
	}{{"--owner-host-exec=false", "false"}, {"--owner-host-exec", "true"}} {
		out.Reset()
		errBuf.Reset()
		rc = Run([]string{"assistant", "setup", tc.arg, "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		if rc != 0 || !strings.Contains(out.String(), "owner-host-exec="+tc.want) {
			t.Fatalf("setup %s failed: rc=%d out=%q err=%q", tc.arg, rc, out.String(), errBuf.String())
		}
		pol, err := assistant.LoadOwnerPolicy(f.Root)
		if err != nil || pol.Capabilities.OwnerHostExec != (tc.want == "true") {
			t.Fatalf("setup %s: expected owner_host_exec=%v, got %+v err=%v", tc.arg, tc.want, pol.Capabilities, err)
		}
	}

	// Conflicting sandbox flags must fail.
	errBuf.Reset()
	rc = Run([]string{"assistant", "setup", "--sandbox-enable", "--sandbox-disable", "--no-test"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc == 0 || !strings.Contains(errBuf.String(), "cannot be combined") {
		t.Fatalf("expected sandbox flag conflict error, got rc=%d err=%q", rc, errBuf.String())
	}
}

func TestCLIAssistant16GBAndMemoryEmbedCommands(t *testing.T) {
	_, eng, _, _ := setupCLIAssistantServer(t)

	var out, errBuf bytes.Buffer
	rc := Run([]string{
		"assistant", "setup",
		"--untrusted-network",
		"--local-llm", "--local-llm-url", "http://127.0.0.1:11434/v1", "--local-llm-model", "qwen3:8b",
		"--embed", "--embed-url", "http://127.0.0.1:11434", "--embed-model", "nomic-embed-text",
		"--transcribe", "--transcribe-lang", "en",
		"--no-test",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("assistant setup 16GB flags failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	cfg := eng.Config()
	if !cfg.Sandbox.UntrustedAllowNetwork || !cfg.LocalLLM.Enabled || !cfg.Embeddings.Enabled || !cfg.Transcribe.Enabled || cfg.Transcribe.Language != "en" {
		t.Fatalf("unexpected 16GB config after CLI setup: %+v", cfg)
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "status"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "untrusted_allow_network=true") || !strings.Contains(out.String(), "local llm:") || !strings.Contains(out.String(), "vault embeddings:") || !strings.Contains(out.String(), "transcribe:") {
		t.Fatalf("unexpected assistant status output: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	// `fleet memory embed` CLI subcommands against httptest embed server.
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		vecs := make([][]float64, len(req.Input))
		for i := range req.Input {
			vecs[i] = []float64{1, 0}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer embedSrv.Close()

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"memory", "embed", "setup", "--provider", "ollama", "--url", embedSrv.URL, "--model", "nomic-embed-text"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "enabled") || !strings.Contains(out.String(), "nomic-embed-text") {
		t.Fatalf("memory embed setup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"memory", "embed", "status"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "nomic-embed-text") {
		t.Fatalf("memory embed status failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"memory", "embed", "backfill"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "embedded") {
		t.Fatalf("memory embed backfill failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"memory", "embed", "disable"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "disabled") {
		t.Fatalf("memory embed disable failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
}

func TestFinishJoinRejectsNonMeshAPI(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	keyPath := filepath.Join(tmp, "join.key")
	pubPath := filepath.Join(tmp, "join.pub")
	if err := pki.Keygen(keyPath, pubPath); err != nil {
		t.Fatal(err)
	}
	pubRaw, _ := os.ReadFile(pubPath)
	pubkey, err := pki.NormalizePubkey(string(pubRaw))
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.Approve(core.ApproveOpts{Name: "joiner", Pubkey: pubkey, Kind: "mac", Group: "managed", Passphrase: testPass})
	if err != nil {
		t.Fatal(err)
	}
	cfg := ""
	if res.Config != nil {
		cfg = *res.Config
	}
	block, err := codes.Encode(codes.Response, map[string]any{
		"name": res.Name, "ip": res.IP, "kind": "mac", "ca": res.CA, "cert": res.Cert,
		"config": cfg, "api": "http://203.0.113.9:7443", "ca_id": "0000-0000-0000",
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(block + "\n"), Stdout: &out, Stderr: &out}
	err = finishJoin(cio, keyPath, pubPath, pubkey)
	if err == nil || !strings.Contains(err.Error(), paths.MeshAPIURL()) {
		t.Fatalf("expected non-mesh API to be rejected, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(paths.NebulaEtc(), "host.key")); !os.IsNotExist(statErr) {
		t.Fatal("rejected join must not install node files")
	}
}

func TestValidateNebulaConfigContentRejectsBrokenConfig(t *testing.T) {
	neb, err := exec.LookPath("nebula")
	if err != nil {
		t.Skip("nebula not installed")
	}
	libexec := t.TempDir()
	t.Setenv("FLEET_INSTALL_BIN", filepath.Join(libexec, "fleet"))
	if err := os.Symlink(neb, filepath.Join(libexec, "nebula")); err != nil {
		t.Fatal(err)
	}
	etc := t.TempDir()
	if err := validateNebulaConfigContent(etc, "listen:\n  port: [oops\n"); err == nil {
		t.Fatal("expected malformed nebula config to fail validation")
	}
	if err := validateNebulaConfigContent(etc, "pki:\n  ca: /nonexistent/ca.crt\n  cert: /nonexistent/host.crt\n  key: /nonexistent/host.key\n"); err == nil {
		t.Fatal("expected config with missing PKI files to fail validation")
	}
	entries, _ := os.ReadDir(etc)
	if len(entries) != 0 {
		t.Fatalf("validation left temp files behind: %v", entries)
	}
}

func TestApplySyncedFilesSkipsEmptyCerts(t *testing.T) {
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	if err := os.WriteFile(filepath.Join(etc, "ca.crt"), []byte("existing-ca"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "host.crt"), []byte("existing-cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cio := &IO{Stdout: &out, Stderr: &out}
	if err := applySyncedFilesWithOpts(cio, "2026-12-11T00:00:00", core.SyncResult{Name: "laptop"}, syncRollbackOpts{}); err != nil {
		t.Fatalf("applySyncedFilesWithOpts: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(etc, "ca.crt")); string(b) != "existing-ca" {
		t.Fatalf("ca.crt overwritten on empty sync payload: %q", string(b))
	}
	if b, _ := os.ReadFile(filepath.Join(etc, "host.crt")); string(b) != "existing-cert" {
		t.Fatalf("host.crt overwritten on empty sync payload: %q", string(b))
	}
	if !strings.Contains(out.String(), "skipping") && !strings.Contains(out.String(), "empty") {
		t.Fatalf("expected warning for empty certs, got %q", out.String())
	}
}

func TestFinishJoinVerifiesCAIDAndConfig(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	keyPath := filepath.Join(tmp, "join.key")
	pubPath := filepath.Join(tmp, "join.pub")
	if err := pki.Keygen(keyPath, pubPath); err != nil {
		t.Fatal(err)
	}
	pubRaw, _ := os.ReadFile(pubPath)
	pubkey, err := pki.NormalizePubkey(string(pubRaw))
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.Approve(core.ApproveOpts{Name: "joiner2", Pubkey: pubkey, Kind: "mac", Group: "managed", Passphrase: testPass})
	if err != nil {
		t.Fatal(err)
	}
	cfg := ""
	if res.Config != nil {
		cfg = *res.Config
	}

	// 1. Mismatched ca_id is rejected even when API matches MeshAPIURL.
	badCAIDBlock, err := codes.Encode(codes.Response, map[string]any{
		"name": res.Name, "ip": res.IP, "kind": "mac", "ca": res.CA, "cert": res.Cert,
		"config": cfg, "api": paths.MeshAPIURL(), "ca_id": "0000-0000-0000",
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = finishJoin(&IO{Stdin: strings.NewReader(badCAIDBlock + "\n"), Stdout: &out, Stderr: &out}, keyPath, pubPath, pubkey)
	if err == nil || !strings.Contains(err.Error(), "CA id mismatch") {
		t.Fatalf("expected CA id mismatch error, got %v", err)
	}

	// 2. Empty config is rejected before installing node files.
	emptyCfgBlock, err := codes.Encode(codes.Response, map[string]any{
		"name": res.Name, "ip": res.IP, "kind": "mac", "ca": res.CA, "cert": res.Cert,
		"config": "", "api": paths.MeshAPIURL(), "ca_id": res.CAID,
	})
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = finishJoin(&IO{Stdin: strings.NewReader(emptyCfgBlock + "\n"), Stdout: &out, Stderr: &out}, keyPath, pubPath, pubkey)
	if err == nil || !strings.Contains(err.Error(), "missing nebula config") {
		t.Fatalf("expected missing nebula config error, got %v", err)
	}

	// 3. Malformed nebula config fails validateNebulaConfigContent when nebula binary is available.
	if neb, lErr := exec.LookPath("nebula"); lErr == nil {
		libexec := t.TempDir()
		t.Setenv("FLEET_INSTALL_BIN", filepath.Join(libexec, "fleet"))
		if err := os.Symlink(neb, filepath.Join(libexec, "nebula")); err != nil {
			t.Fatal(err)
		}
		badCfgBlock, err := codes.Encode(codes.Response, map[string]any{
			"name": res.Name, "ip": res.IP, "kind": "mac", "ca": res.CA, "cert": res.Cert,
			"config": "listen:\n  port: [broken\n", "api": paths.MeshAPIURL(), "ca_id": res.CAID,
		})
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		err = finishJoin(&IO{Stdin: strings.NewReader(badCfgBlock + "\n"), Stdout: &out, Stderr: &out}, keyPath, pubPath, pubkey)
		if err == nil || !strings.Contains(err.Error(), "invalid nebula config") {
			t.Fatalf("expected invalid nebula config error, got %v", err)
		}
	}

	if _, statErr := os.Stat(filepath.Join(paths.NebulaEtc(), "host.key")); !os.IsNotExist(statErr) {
		t.Fatal("rejected join must not install node files")
	}
}

func TestCLIAssistantApprovalsAndTrustEvent(t *testing.T) {
	f, eng, _, _ := setupCLIAssistantServer(t)

	apr, err := eng.Store().CreateApproval(assistant.Approval{
		ID:              "apr-cli-untrusted",
		ChannelID:       "general",
		ToolName:        "mcp__github__list_issues",
		RiskLevel:       "external",
		Summary:         "List GitHub issues",
		UntrustedTurn:   true,
		UntrustedEvents: []assistant.UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U_CLI"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	rc := Run([]string{"assistant", "approvals"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "[untrusted: plugin:slacker · slack.message (actor: U_CLI)]") {
		t.Fatalf("expected untrusted metadata in approvals list, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "deny", "--trust-event", apr.ID}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc == 0 || !strings.Contains(errBuf.String(), "--trust-event cannot be combined with deny") {
		t.Fatalf("expected deny --trust-event rejection, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "approve", "--trust-event", "--trust-event-scope", "actor", apr.ID}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "apr-cli-untrusted -> approved") || !strings.Contains(out.String(), "trusted event: plugin:slacker · slack.message (actor: U_CLI)") {
		t.Fatalf("expected approve --trust-event success, got rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	pol, err := assistant.LoadOwnerPolicy(f.Root)
	if err != nil || len(pol.EventTrust) != 1 || pol.EventTrust[0].Actor != "U_CLI" || pol.EventTrust[0].Trust != "trusted" {
		t.Fatalf("expected CLI trust-event to update assistant-policy.json, got %+v err=%v", pol.EventTrust, err)
	}
}
