package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/observability"
)

func TestEmbedderRecordsInferenceTelemetry(t *testing.T) {
	st := openTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/embeddings"):
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.6,0.8]}],"usage":{"prompt_tokens":12,"total_tokens":12,"cost":0.00003}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := st.Upsert(UpsertParams{Scope: "repo:fleet", Key: "keep-sqlite", Kind: "decision", Summary: "Use SQLite for memory graph", Body: "Keep single-binary SQLite with memory_edges."}); err != nil {
		t.Fatal(err)
	}
	emb := NewEmbedder(st, filepath.Join(t.TempDir(), "embed.json"))
	emb.httpClient = srv.Client()
	_, err := emb.Configure(context.Background(), EmbedConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  srv.URL + "/v1",
		Model:    "text-embedding-3-small",
		APIKey:   "sk-emb",
	}, true)
	if err != nil {
		t.Fatalf("Embedder.Configure failed: %v", err)
	}
	if _, _, err := emb.QueryEmbedFunc()("sqlite"); err != nil {
		t.Fatalf("QueryEmbedFunc failed: %v", err)
	}
	if n, err := emb.BackfillNow(context.Background(), 5); err != nil || n != 1 {
		t.Fatalf("BackfillNow got n=%d err=%v", n, err)
	}

	stateDir := observability.StateDirFromDBPath(st.Path)
	if err := observability.DefaultHose(stateDir).Flush(t.Context()); err != nil {
		t.Fatalf("flush hose: %v", err)
	}
	spool := observability.InspectSpool(stateDir)
	raw, err := os.ReadFile(spool.Path)
	if err != nil {
		t.Fatalf("read spool %s: %v", spool.Path, err)
	}

	var calls []observability.LogEntry
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var outer struct {
			Kind    string `json:"kind"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &outer); err != nil || outer.Kind != "log" {
			continue
		}
		var entry observability.LogEntry
		if err := json.Unmarshal([]byte(outer.Payload), &entry); err == nil && entry.Source == "inference_call" {
			calls = append(calls, entry)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 memory inference calls in spool, got %d (%+v)", len(calls), calls)
	}
	streams := map[string]bool{}
	var totalCost float64
	for _, c := range calls {
		streams[c.Stream] = true
		totalCost += c.CostUSD
	}
	for _, want := range []string{"memory_embeddings.test", "memory_embeddings.query", "memory_embeddings.backfill"} {
		if !streams[want] {
			t.Fatalf("missing stream %q in %+v", want, streams)
		}
	}
	if totalCost <= 0 {
		t.Fatalf("expected positive total CostUSD across spooled calls, got %v", totalCost)
	}
}
