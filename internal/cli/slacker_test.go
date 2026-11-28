package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/slacker"
)

func TestCLISlackerManifestSetupAndSafeCleanup(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	slackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth.test":
			_, _ = w.Write([]byte(`{"ok":true,"user_id":"U123","user":"datdo","team_id":"T1","team":"Home"}`))
		case "/apps.connections.open":
			_, _ = w.Write([]byte(`{"ok":true,"url":"wss://slack.example/ws"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(slackMock.Close)

	var out, errBuf bytes.Buffer
	if rc := Run([]string{"slacker", "manifest"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || !strings.Contains(out.String(), "socket_mode_enabled: true") || !strings.Contains(out.String(), "reaction_added") {
		t.Fatalf("slacker manifest failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc := Run([]string{
		"slacker", "setup",
		"--op-item", "Local/Fleet Slacker",
		"--slack-api-url", slackMock.URL,
		"--channel", "C111=mini:" + tmp,
		"--emoji", "claude=claude",
		"--emoji", "agy=agy",
	}, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
		ReadOPRef: func(ref string) (string, error) {
			if strings.HasSuffix(ref, "/app_token") {
				return "xapp-1-op-secret-1234", nil
			}
			return "xoxp-op-secret-5678", nil
		},
	})
	if rc != 0 {
		t.Fatalf("slacker setup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "enabled=true") || !strings.Contains(out.String(), "U123") {
		t.Fatalf("unexpected slacker setup output:\n%s", out.String())
	}

	// Verify agents jobs cleanup prunes terminal jobs & slacker cleanup runs safely while preserving repo files.
	repoFile := filepath.Join(tmp, "keep.txt")
	_ = os.WriteFile(repoFile, []byte("keep"), 0o644)

	_, j, _ := f.Agents.EnqueueJobContext(t.Context(), agents.Job{
		Source: "slack", DedupeKey: "EvCLI1", TargetDevice: "mini",
		RepoPath: tmp, Harness: "claude", SessionName: "slack-c111-1-1", Prompt: "hi",
		Meta: map[string]string{"channel_id": "C111", "message_ts": "1.1"},
	})
	_, _ = f.Agents.RecordJobReceipt("mini", agents.JobReceipt{
		JobID: j.ID, ReceiptID: "r1", SessionName: j.SessionName, Backend: "tmux", Status: "launched",
	})

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"agents", "jobs", "cleanup", "--yes"}, &IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf,
	})
	if rc != 0 {
		t.Fatalf("agents jobs cleanup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if _, err := os.Stat(repoFile); err != nil {
		t.Fatalf("cleanup must preserve repo files: %v", err)
	}
	if jobs, _ := f.Agents.ListJobs("", "", "", 10); len(jobs) != 0 {
		t.Fatalf("expected terminal job pruned, got %+v", jobs)
	}
	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "cleanup", "--dry-run"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc != 0 {
		t.Fatalf("slacker cleanup --dry-run failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
}

func TestCLISlackerMultiAccountReadSend(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	slackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth.test":
			if strings.Contains(r.Header.Get("Authorization"), "xoxb-") {
				_, _ = w.Write([]byte(`{"ok":true,"user_id":"BWORK","user":"bot","team_id":"TWORK","team":"Work"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"user_id":"UWORK","user":"datwork","team_id":"TWORK","team":"Work"}`))
		case "/apps.connections.open":
			_, _ = w.Write([]byte(`{"ok":true,"url":"wss://slack.example/ws"}`))
		case "/conversations.history":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"11.1","user":"U1","text":"investigate queue"}]}`))
		case "/chat.postMessage":
			_, _ = w.Write([]byte(`{"ok":true,"channel":"CWORK","ts":"11.2"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(slackMock.Close)
	f.SlackClient = &slacker.SlackClient{BaseURL: slackMock.URL}

	var out, errBuf bytes.Buffer
	ioCfg := &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
		ReadOPRef: func(ref string) (string, error) {
			switch {
			case strings.HasSuffix(ref, "/app_token"):
				return "xapp-work-111", nil
			case strings.HasSuffix(ref, "/bot_token"):
				return "xoxb-work-333", nil
			default:
				return "xoxp-work-222", nil
			}
		},
	}

	if rc := Run([]string{
		"slacker", "setup",
		"--account", "work",
		"--op-item", "Work/Slack",
		"--bot-token-op-ref", "op://Work/Slack/bot_token",
		"--slack-api-url", slackMock.URL,
		"--channel", "CWORK=mini:" + tmp,
	}, ioCfg); rc != 0 {
		t.Fatalf("multi-account setup failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "[work]") || !strings.Contains(out.String(), "CWORK") {
		t.Fatalf("unexpected setup output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "accounts"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || !strings.Contains(out.String(), "work") {
		t.Fatalf("slacker accounts failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "channels", "--account", "work", "--json"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || !strings.Contains(out.String(), `"channel_id": "CWORK"`) {
		t.Fatalf("slacker channels --json failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "read", "--account", "work", "--channel", "CWORK"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || !strings.Contains(out.String(), "investigate queue") {
		t.Fatalf("slacker read failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "send", "--account", "work", "--channel", "CWORK", "--text", "all clear", "--json"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || !strings.Contains(out.String(), `"ts": "11.2"`) {
		t.Fatalf("slacker send failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{"slacker", "account", "rm", "work"}, &IO{Stdout: &out, Stderr: &errBuf}); rc != 0 || strings.Contains(out.String(), "[work]") {
		t.Fatalf("slacker account rm failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
}

func TestCLISlackerMapWorkspaceDefaultAndMultiDeviceChannel(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	lapPubFile := filepath.Join(tmp, "lap.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lap.key"), lapPubFile); err != nil {
		t.Fatal(err)
	}
	lapPub, _ := os.ReadFile(lapPubFile)
	if _, err := f.Approve(core.ApproveOpts{
		Name: "laptop", Pubkey: string(lapPub), Kind: "mac", Group: "managed", Passphrase: testPass,
	}); err != nil {
		t.Fatal(err)
	}

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		rc := Run(args, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		return rc, out.String(), errBuf.String()
	}

	if rc, out, errStr := runCLI("agents", "routing", "workspace", "mini", "~/workspace"); rc != 0 || !strings.Contains(out, "mini -> ~/workspace") {
		t.Fatalf("routing workspace mini failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	if rc, out, errStr := runCLI("agents", "routing", "workspace", "laptop", "/Users/dat/src"); rc != 0 || !strings.Contains(out, "laptop -> /Users/dat/src") {
		t.Fatalf("routing workspace laptop failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	if rc, out, errStr := runCLI("agents", "routing", "default", "--devices", "mini,laptop", "--strategy", "round_robin", "--policy", "auto"); rc != 0 ||
		!strings.Contains(out, "strategy=round_robin policy=auto devices=mini,laptop") {
		t.Fatalf("routing default failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	if rc, out, errStr := runCLI("slacker", "map", "channel", "CPOOL", "--repo", "fleet", "--strategy", "least_agents", "--policy", "safe"); rc != 0 ||
		!strings.Contains(out, "CPOOL -> default:fleet") || !strings.Contains(out, "strategy=least_agents") || !strings.Contains(out, "policy=safe") {
		t.Fatalf("map channel inheriting defaults failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	if rc, out, errStr := runCLI("slacker", "map", "channel", "CEXPLICIT", "mini,laptop", "api", "--tmux"); rc != 0 ||
		!strings.Contains(out, "CEXPLICIT -> mini,laptop:api (tmux=true)") {
		t.Fatalf("map channel explicit multi-device failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	if rc, out, errStr := runCLI("agents", "routing", "ls"); rc != 0 || !strings.Contains(out, "workspaces:      2") {
		t.Fatalf("agents routing ls failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	// Removing laptop workspace while default pool/channels still rely on laptop works independently of slacker map, then verify workspace removal cleanly.
	if rc, _, errStr := runCLI("slacker", "map", "channel", "rm", "CEXPLICIT"); rc != 0 {
		t.Fatalf("channel rm CEXPLICIT failed: %s", errStr)
	}
	if rc, _, errStr := runCLI("agents", "routing", "default", "--devices", "mini"); rc != 0 {
		t.Fatalf("routing default update failed: %s", errStr)
	}
	if rc, out, errStr := runCLI("agents", "routing", "workspace", "rm", "laptop"); rc != 0 || strings.Contains(out, "laptop ->") {
		t.Fatalf("workspace rm laptop failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
}

func TestCLISlackerLogsValidationAndChunkedTail(t *testing.T) {
	for _, arg := range []string{"-1", "0"} {
		var out, errBuf bytes.Buffer
		rc := Run([]string{"slacker", "logs", "--lines", arg}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		if rc == 0 || !strings.Contains(errBuf.String(), "--lines must be positive") {
			t.Fatalf("expected --lines validation error for %s, got rc=%d err=%q", arg, rc, errBuf.String())
		}
	}

	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "worker.log")
	var sb strings.Builder
	for i := 1; i <= 300; i++ {
		sb.WriteString(strings.Repeat("x", 40))
		sb.WriteString(" line-")
		sb.WriteByte(byte('0' + (i/100)%10))
		sb.WriteByte(byte('0' + (i/10)%10))
		sb.WriteByte(byte('0' + i%10))
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tailLocalFile(logPath, 3, &out); err != nil {
		t.Fatal(err)
	}
	gotLines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(gotLines) != 3 || !strings.HasSuffix(gotLines[0], "line-298") || !strings.HasSuffix(gotLines[2], "line-300") {
		t.Fatalf("unexpected chunked tail output: %q", out.String())
	}
}
