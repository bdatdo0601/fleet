package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestMemoryV3HTTPEndpointsFluidAllScopes(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	offPubFile := filepath.Join(tmp, "off.pub")
	_ = pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")

	// Mock Reflector LLM endpoint.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"nodes":[{"scope":"global","key":"use-sqlite","kind":"decision","summary":"Use SQLite graph","body":"Single-binary SQLite with memory_edges."}]}`}}},
		})
	}))
	defer llmSrv.Close()

	// Admin configures Reflector -> key is masked in response.
	var st memory.ReflectorStatus
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/reflector", map[string]any{
		"enabled":  true,
		"provider": "openrouter",
		"base_url": llmSrv.URL,
		"model":    memory.DefaultOpenRouterModel,
		"api_key":  "sk-or-v1-adminsecret9999",
		"test":     true,
	}, 5*time.Second, nil, &st); err != nil {
		t.Fatalf("admin reflector configure failed: %v", err)
	}
	if st.APIKeyHint != "sk-or-v1...9999" || !st.Enabled {
		t.Fatalf("unexpected reflector status: %+v", st)
	}

	// Managed device writes freely across all scopes (including global, pinned, links, feedback, observations).
	f.IdentifyOverride = func(string) *registry.Device { return office }

	var upGlobal memory.UpsertResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory", map[string]any{
		"scope":  "global",
		"key":    "prefer-few-prs",
		"kind":   "preference",
		"pinned": true,
		"body":   "Keep PR count minimal and changes focused.",
	}, 5*time.Second, nil, &upGlobal); err != nil {
		t.Fatalf("managed global memory write failed: %v", err)
	}
	if !upGlobal.Item.Pinned || upGlobal.Item.Scope != "global" {
		t.Fatalf("unexpected global memory item: %+v", upGlobal.Item)
	}

	var upRepo memory.UpsertResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory", map[string]any{
		"scope": "repo:acme-app",
		"key":   "build-invariant",
		"kind":  "constraint",
		"body":  "CGO_ENABLED=0 for static cross-compile.",
		"links": []map[string]any{{"rel": "references", "target_scope": "global", "target_key": "prefer-few-prs", "reason": "workflow"}},
	}, 5*time.Second, nil, &upRepo); err != nil {
		t.Fatalf("managed repo write with link failed: %v", err)
	}

	// Graph endpoint returns both nodes and their typed edge.
	var sub memory.SubgraphResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/graph", nil, 5*time.Second, nil, &sub); err != nil {
		t.Fatalf("GET /v1/memory/graph failed: %v", err)
	}
	if len(sub.Nodes) < 2 || len(sub.Edges) != 1 || sub.Edges[0].Rel != "references" {
		t.Fatalf("unexpected graph result: %+v", sub)
	}

	// Feedback endpoint reinforces/penalizes activation.
	var fbOut struct {
		Memory memory.Item `json:"memory"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/feedback", map[string]any{
		"scope": "repo:acme-app", "key": "build-invariant", "outcome": "helpful", "mode": "manual",
	}, 5*time.Second, nil, &fbOut); err != nil {
		t.Fatalf("POST /v1/memory/feedback failed: %v", err)
	}
	if fbOut.Memory.AccessCount != 1 {
		t.Fatalf("expected access_count=1, got %+v", fbOut.Memory)
	}

	// Observations + Reflect + Decay endpoints work without approvals.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/observations", map[string]any{
		"scope": "repo:acme-app", "source_kind": "agent_session", "source_id": "s-1",
		"priority": "high", "body": "Decided on SQLite graph.", "after_seq": 0, "through_seq": 5,
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("POST /v1/memory/observations failed: %v", err)
	}
	var refOut struct {
		Reports []memory.ReflectReport `json:"reports"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/reflect", map[string]any{"scope": "repo:acme-app"}, 5*time.Second, nil, &refOut); err != nil {
		t.Fatalf("POST /v1/memory/reflect failed: %v", err)
	}
	if len(refOut.Reports) != 1 || refOut.Reports[0].NodesCreated != 1 {
		t.Fatalf("unexpected reflect output: %+v", refOut)
	}

	var decayOut memory.DecayReport
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/decay", nil, 5*time.Second, nil, &decayOut); err != nil {
		t.Fatalf("POST /v1/memory/decay failed: %v", err)
	}

	// Managed device still cannot mutate Reflector config (admin-only credentials) or hard-delete.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/reflector", map[string]any{"disable": true}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/reflector, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodDelete, "/v1/memory/item?scope=global&key=prefer-few-prs&hard=true", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed hard delete, got %v", err)
	}

	// Context renders pinned + active items.
	var ctxRes memory.ContextResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/context?repo=acme-app", nil, 5*time.Second, nil, &ctxRes); err != nil {
		t.Fatalf("GET /v1/memory/context failed: %v", err)
	}
	if !strings.Contains(ctxRes.Rendered, "prefer-few-prs") {
		t.Fatalf("expected memory context, got %q", ctxRes.Rendered)
	}
}

func TestMemoryEmbedHTTPEndpointsAndPermissions(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	offPubFile := filepath.Join(tmp, "off.pub")
	_ = pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")

	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			http.NotFound(w, r)
			return
		}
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

	if _, err := f.Memory.Upsert(memory.UpsertParams{
		Scope: "global", Key: "embed-test-note", Kind: "project", Body: "Local semantic vector note.", Source: "human",
	}); err != nil {
		t.Fatal(err)
	}

	var embSt memory.EmbedStatus
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed", map[string]any{
		"enabled":  true,
		"provider": "ollama",
		"base_url": embedSrv.URL,
		"model":    "nomic-embed-text",
		"test":     true,
	}, 5*time.Second, nil, &embSt); err != nil {
		t.Fatalf("POST /v1/memory/embed failed: %v", err)
	}
	if !embSt.Enabled || embSt.Model != "nomic-embed-text" {
		t.Fatalf("unexpected embed status: %+v", embSt)
	}

	var bfOut struct {
		Embedded int                `json:"embedded"`
		Status   memory.EmbedStatus `json:"status"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed/backfill", map[string]any{"limit": 10}, 5*time.Second, nil, &bfOut); err != nil {
		t.Fatalf("POST /v1/memory/embed/backfill failed: %v", err)
	}
	if bfOut.Status.EmbeddedCount < 1 || bfOut.Status.PendingCount != 0 {
		t.Fatalf("unexpected backfill output: %+v", bfOut)
	}

	f.IdentifyOverride = func(string) *registry.Device { return office }
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed", map[string]any{"enabled": false}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/embed, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed/backfill", map[string]any{}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/embed/backfill, got %v", err)
	}

	f.IdentifyOverride = nil
	var gotSt memory.EmbedStatus
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed", map[string]any{"disable": true}, 5*time.Second, nil, &gotSt); err != nil || gotSt.Enabled {
		t.Fatalf("disable POST /v1/memory/embed failed: st=%+v err=%v", gotSt, err)
	}
}
