package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunBridgeForwardsAndReconnects(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fmcp-bridge-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	var calls atomic.Int32
	startMockUDS := func() *http.Server {
		_ = os.Remove(sockPath)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /mcp/rpc", func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Header.Get("X-Fleet-Harness") != "claude" {
				http.Error(w, "missing harness header", http.StatusBadRequest)
				return
			}
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"method":  req["method"],
					"harness": r.Header.Get("X-Fleet-Harness"),
					"cwd":     r.Header.Get("X-Fleet-CWD"),
				},
			})
		})
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		return srv
	}

	srv1 := startMockUDS()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		_, err := RunBridge(BridgeOpts{
			Harness:      "claude",
			SocketPath:   sockPath,
			Stdin:        inR,
			Stdout:       outW,
			CWD:          "/tmp/repo",
			PPID:         4242,
			RetryTimeout: 2 * time.Second,
		})
		errCh <- err
	}()

	reader := bufio.NewReader(outR)

	// 1. Send initial RPC request over stdio pipe.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n")
	line1, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read response 1: %v", err)
	}
	if !strings.Contains(line1, `"id":1`) || !strings.Contains(line1, `"harness":"claude"`) || !strings.Contains(line1, `"/tmp/repo"`) {
		t.Fatalf("unexpected response 1: %s", line1)
	}

	// 2. Restart mock node.sock while RunBridge stays alive on the same stdio pipe.
	_ = srv1.Close()
	srv2 := startMockUDS()
	defer func() { _ = srv2.Close() }()

	// 3. Send another request — bridge must reconnect automatically.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`+"\n")
	line2, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read response 2 after reconnect: %v", err)
	}
	if !strings.Contains(line2, `"id":2`) || !strings.Contains(line2, `"tools/list"`) {
		t.Fatalf("unexpected response 2 after reconnect: %s", line2)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("RunBridge returned error on EOF: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 forwarded RPC calls, got %d", calls.Load())
	}

	// Notification (no id) does not produce stdout output.
	var noIDOut bytes.Buffer
	_ = srv2.Close()
	srv3 := startMockUDS()
	defer func() { _ = srv3.Close() }()
	_, err = RunBridge(BridgeOpts{
		Harness:    "codex",
		SocketPath: sockPath,
		Stdin:      strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"),
		Stdout:     &noIDOut,
		CWD:        "/tmp",
	})
	if err != nil {
		t.Fatalf("RunBridge notification failed: %v", err)
	}
	if noIDOut.Len() != 0 {
		t.Fatalf("expected empty stdout for notification, got %q", noIDOut.String())
	}
}
