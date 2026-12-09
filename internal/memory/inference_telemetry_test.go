package memory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	calls, truncated, err := st.ListInferenceCallsSince(since, 100)
	if err != nil || truncated {
		t.Fatalf("ListInferenceCallsSince failed: err=%v truncated=%v", err, truncated)
	}
	if len(calls) != 5 {
		t.Fatalf("expected 5 memory inference calls, got %d (%+v)", len(calls), calls)
	}
	streams := map[string]bool{}
	for _, c := range calls {
		streams[c.Stream] = true
		if c.Source != "memory" {
			t.Fatalf("expected Source=memory, got %q", c.Source)
		}
	}
	for _, want := range []string{"memory_curator.test", "memory_curator.curate", "memory_embeddings.test", "memory_embeddings.query", "memory_embeddings.backfill"} {
		if !streams[want] {
			t.Fatalf("missing stream %q in %+v", want, streams)
		}
	}

	sum, err := st.InferenceSummary24h()
	if err != nil {
		t.Fatal(err)
	}
	if sum.Calls != 5 || sum.CostUSD <= 0 {
		t.Fatalf("unexpected memory 24h summary: %+v", sum)
	}
}
