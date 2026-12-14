package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestAssistantRPCTelemetrySinkAndSpoolReplay(t *testing.T) {
	t.Parallel()
	f, _, _, _, tmp := setupTestAssistantServer(t)
	if _, _, err := auth.EnsureIdentityKey(f.Root); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotLogs []string
	mockOBS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.HeaderIdentity) == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/insert/jsonline" {
			mu.Lock()
			gotLogs = append(gotLogs, string(raw))
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer mockOBS.Close()

	plugDir := filepath.Join(f.Root, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+mockOBS.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "fleet-rpc-tel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "rpc.sock")
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		SocketPath:    sockPath,
		RPCToken:      "telemetry-rpc-token",
		PolicyDir:     f.Root,
		OwnerHome:     tmp,
		AssistantUser: "fleet-assistant",
	})
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{Handler: rpcSrv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	})

	// Seed a split-user assistant spool file and an assistant DB under isolated assistant stateDir.
	asstRoot := filepath.Join(tmp, "assistant-state")
	asstSpoolDir := filepath.Join(asstRoot, "telemetry")
	if err := os.MkdirAll(asstSpoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	spooledLine, err := json.Marshal(map[string]any{
		"ts":      time.Now().UTC().Format(time.RFC3339Nano),
		"kind":    "log",
		"payload": `{"_time":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","service":"assistant","source":"inference_call","lane":"foreground","module":"chat","stream":"chat.web","call_kind":"stream_chat","provider":"openrouter","model":"anthropic/claude-sonnet-4","status":"ok","duration_ms":310,"prompt_tokens":1200,"completion_tokens":180,"cost_usd":0.0321}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	asstSpoolFile := filepath.Join(asstSpoolDir, "hose-2026-12-14.jsonl")
	if err := os.WriteFile(asstSpoolFile, append(spooledLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := assistant.OpenStore(filepath.Join(asstRoot, "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	rpcClient := assistant.NewFleetRPCClient(sockPath, "telemetry-rpc-token")
	sink, stopSink := startAssistantRPCTelemetrySink(t.Context(), asstRoot, rpcClient)
	st.SetInferenceTelemetrySink(sink)

	if err := st.RecordInferenceCall(telemetry.InferenceCall{
		Lane:             "background",
		Module:           "decisions",
		Stream:           "decisions.evaluate",
		CallKind:         "decision",
		Provider:         "openrouter",
		Model:            "typesafe/jev-1.14",
		Status:           "ok",
		DurationMS:       95,
		PromptTokens:     400,
		CompletionTokens: 12,
		CostUSD:          0.0044,
	}); err != nil {
		t.Fatal(err)
	}
	stopSink()

	if err := observability.DefaultHose(f.Root).Flush(t.Context()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	logs := strings.Join(gotLogs, "\n")
	mu.Unlock()
	for _, want := range []string{`"cost_usd":0.0321`, `"cost_usd":0.0044`, `"model":"typesafe/jev-1.14"`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("expected forwarded inference telemetry %s in owner observability logs:\n%s", want, logs)
		}
	}
	if _, statErr := os.Stat(asstSpoolFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected split-user assistant spool file %s to be deleted after RPC replay", asstSpoolFile)
	}
}
