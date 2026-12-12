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

func TestCuratorAndEmbedderRecordInferenceTelemetry(t *testing.T) {
	st := openTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_, _ = w.Write([]byte(`{"provider":"Anthropic","choices":[{"finish_reason":"stop","message":{"content":"{\"action\":\"keep\",\"target_key\":\"\",\"scope\":\"global\",\"kind\":\"preference\",\"tier\":\"always\",\"summary\":\"Keep rule\",\"body\":\"\",\"reason\":\"clean\"}"}}],"usage":{"prompt_tokens":320,"completion_tokens":42,"cost":0.0009,"prompt_tokens_details":{"cached_tokens":160}}}`))
		case strings.HasSuffix(r.URL.Path, "/embeddings"):
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.6,0.8]}],"usage":{"prompt_tokens":12,"total_tokens":12,"cost":0.00003}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Curator TestConnection + callDecisionLLM
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))
	cur.httpClient = srv.Client()
	curCfg := CuratorConfig{
		Enabled:  true,
		Provider: "openrouter",
		BaseURL:  srv.URL + "/api/v1",
		Model:    "anthropic/claude-haiku-4.5",
		APIKey:   "sk-cur",
	}
	if err := cur.TestConnection(context.Background(), curCfg); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	dec, err := cur.callDecisionLLM(context.Background(), curCfg, "evaluate candidate")
	if err != nil || dec.Action != "keep" {
		t.Fatalf("callDecisionLLM failed: %+v err=%v", dec, err)
	}

	// 2. Embedder Configure (preflight) + QueryEmbedFunc + BackfillNow
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "embed-me", Kind: "reference", Body: "Some searchable body", Source: "human",
	}); err != nil {
		t.Fatal(err)
	}
	emb := NewEmbedder(st, filepath.Join(t.TempDir(), "embed.json"))
	emb.httpClient = srv.Client()
	_, err = emb.Configure(context.Background(), EmbedConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  srv.URL + "/v1",
		Model:    "text-embedding-3-small",
		APIKey:   "sk-emb",
	}, true)
	if err != nil {
		t.Fatalf("Embedder.Configure failed: %v", err)
	}
	if _, _, err := emb.QueryEmbedFunc()("searchable"); err != nil {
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
	if len(calls) != 5 {
		t.Fatalf("expected 5 memory inference calls in spool, got %d (%+v)", len(calls), calls)
	}
	streams := map[string]bool{}
	var totalCost float64
	for _, c := range calls {
		streams[c.Stream] = true
		totalCost += c.CostUSD
		if c.Service != "memory" {
			t.Fatalf("expected Service=memory, got %q", c.Service)
		}
	}
	for _, want := range []string{"memory_curator.test", "memory_curator.curate", "memory_embeddings.test", "memory_embeddings.query", "memory_embeddings.backfill"} {
		if !streams[want] {
			t.Fatalf("missing stream %q in %+v", want, streams)
		}
	}
	if totalCost <= 0 {
		t.Fatalf("expected positive total CostUSD across spooled calls, got %v", totalCost)
	}
}
