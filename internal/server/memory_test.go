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

func TestMemoryHTTPEndpointsAndPermissions(t *testing.T) {
	f, srv, tmp := setupTestServer(t)

	// Approve a managed device so we can verify non-admin vs admin permissions.
	offPubFile := filepath.Join(tmp, "off.pub")
	_ = pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")

	// Mock OpenRouter endpoint for curator setup + run.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"action":"keep","target_key":"","scope":"global","kind":"preference","tier":"always","summary":"","body":"","reason":"ok"}`}}},
		})
	}))
	defer llmSrv.Close()

	// Admin configures curator -> key is masked in response.
	var st memory.CuratorStatus
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/curator", map[string]any{
		"enabled":  true,
		"provider": "openrouter",
		"base_url": llmSrv.URL,
		"model":    memory.DefaultOpenRouterModel,
		"api_key":  "sk-or-v1-adminsecret9999",
		"test":     true,
	}, 5*time.Second, nil, &st); err != nil {
		t.Fatalf("admin curator configure failed: %v", err)
	}
	if st.APIKeyHint != "sk-or-v1...9999" || !st.Enabled {
		t.Fatalf("unexpected curator status: %+v", st)
	}

	// Managed device can read/write repo-scoped memories and fetch context.
	f.IdentifyOverride = func(string) *registry.Device { return office }

	var upRes memory.UpsertResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory", map[string]any{
		"scope": "repo:iron-fillet",
		"key":   "prefer-few-prs",
		"kind":  "preference",
		"body":  "Keep PR count minimal and changes focused.",
	}, 5*time.Second, nil, &upRes); err != nil {
		t.Fatalf("managed memory write failed: %v", err)
	}

	var ctxRes memory.ContextResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/context?repo=iron-fillet", nil, 5*time.Second, nil, &ctxRes); err != nil {
		t.Fatalf("GET /v1/memory/context failed: %v", err)
	}
	if !strings.Contains(ctxRes.Rendered, "prefer-few-prs") {
		t.Fatalf("expected memory context, got %q", ctxRes.Rendered)
	}

	// Managed device is forbidden from configuring or triggering curator.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/curator", map[string]any{"disable": true}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/curator, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/curator/run", map[string]any{"limit": 5}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/curator/run, got %v", err)
	}

	// Managed device POST /v1/memory forces req.Device = caller.Name even if spoofing another device.
	var spoofRes memory.UpsertResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory", map[string]any{
		"scope":  "repo:iron-fillet",
		"key":    "spoof-check",
		"kind":   "preference",
		"body":   "Check device attribution.",
		"device": "lighthouse",
	}, 5*time.Second, nil, &spoofRes); err != nil {
		t.Fatalf("managed POST /v1/memory failed: %v", err)
	}
	if spoofRes.Item.Device != "office" {
		t.Fatalf("expected Item.Device forced to office, got %q", spoofRes.Item.Device)
	}

	// Managed device is forbidden from writing global/always/locked/human memories, promoting, reverting, or hard-deleting.
	for _, tc := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "global", "key": "bad-global", "kind": "preference", "body": "no"}},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "repo:iron-fillet", "key": "bad-always", "kind": "preference", "tier": "always", "body": "no"}},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "repo:iron-fillet", "key": "bad-lock", "kind": "preference", "locked": true, "body": "no"}},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "repo:iron-fillet", "key": "bad-human", "kind": "preference", "source": "human", "body": "no"}},
		{http.MethodPost, "/v1/memory/promote", map[string]any{"from_scope": "repo:iron-fillet", "from_key": "prefer-few-prs", "to_scope": "global", "to_key": "promoted", "tier": "always"}},
		{http.MethodPost, "/v1/memory/revert", map[string]any{"scope": "repo:iron-fillet", "key": "prefer-few-prs", "revision": 1}},
		{http.MethodDelete, "/v1/memory/item?scope=repo:iron-fillet&key=prefer-few-prs&hard=true", nil},
	} {
		if err := client.Call(srv.URL, tc.method, tc.path, tc.body, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("expected 403 for managed %s %s (%+v), got %v", tc.method, tc.path, tc.body, err)
		}
	}

	// Managed device is forbidden from resolving or batch-resolving proposals (route(true)).
	prop1, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action:         "promote",
		SourceMemoryID: upRes.Item.ID,
		TargetScope:    "global",
		TargetKey:      "prop-1",
		Kind:           "preference",
		Tier:           "always",
		Summary:        "s1",
		Body:           "b1",
		Reason:         "r1",
		Model:          "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/proposals/resolve", map[string]any{
		"id": prop1.ID, "decision": "approve",
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/proposals/resolve, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/proposals/batch", map[string]any{
		"ids": []int64{prop1.ID}, "decision": "reject",
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/proposals/batch, got %v", err)
	}

	// Admin CAN resolve proposals.
	f.IdentifyOverride = nil
	var resOut map[string]any
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/proposals/resolve", map[string]any{
		"id": prop1.ID, "decision": "reject",
	}, 5*time.Second, nil, &resOut); err != nil {
		t.Fatalf("admin resolve failed: %v", err)
	}
}

func TestMemoryEmbedHTTPEndpointsAndPermissions(t *testing.T) {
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
		Scope: "global", Key: "embed-test-note", Kind: "reference", Body: "Local semantic vector note.", Source: "human",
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

	var gotSt memory.EmbedStatus
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/embed", nil, 5*time.Second, nil, &gotSt); err != nil || !gotSt.Enabled {
		t.Fatalf("GET /v1/memory/embed failed: st=%+v err=%v", gotSt, err)
	}

	// Managed device cannot mutate embedder config or trigger backfill.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed", map[string]any{"enabled": false}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/embed, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed/backfill", map[string]any{}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed POST /v1/memory/embed/backfill, got %v", err)
	}

	f.IdentifyOverride = nil
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/embed", map[string]any{"disable": true}, 5*time.Second, nil, &gotSt); err != nil || gotSt.Enabled {
		t.Fatalf("disable POST /v1/memory/embed failed: st=%+v err=%v", gotSt, err)
	}
}

func TestManagedMemorySyncRemapsGlobalAndEnforcesBoundaries(t *testing.T) {
	f, srv, tmp := setupTestServer(t)

	offPubFile := filepath.Join(tmp, "off.pub")
	if err := pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile); err != nil {
		t.Fatal(err)
	}
	offPub, err := os.ReadFile(offPubFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")
	f.IdentifyOverride = func(string) *registry.Device { return office }

	var syncRes memory.SyncBatchResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/sync", map[string]any{
		"items": []map[string]any{
			{
				"scope":  "repo:iron-fillet",
				"key":    "repo-note",
				"kind":   "preference",
				"body":   "Repo memory from managed harvest.",
				"source": "claude_backup",
			},
			{
				"scope":  "global",
				"key":    "codex-note",
				"kind":   "reference",
				"body":   "Fallback global memory from managed harvest.",
				"source": "codex_backup",
			},
		},
	}, 5*time.Second, nil, &syncRes); err != nil {
		t.Fatalf("managed POST /v1/memory/sync failed: %v", err)
	}
	if syncRes.Created != 2 {
		t.Fatalf("expected 2 created items, got %+v", syncRes)
	}

	repoItem, err := f.Memory.Get("repo:iron-fillet", "repo-note", false)
	if err != nil || repoItem.Item.Device != "office" {
		t.Fatalf("expected repo:iron-fillet item owned by office, got %+v err=%v", repoItem, err)
	}
	devItem, err := f.Memory.Get("device:office", "codex-note", false)
	if err != nil || devItem.Item.Device != "office" || devItem.Item.Source != "codex_backup" {
		t.Fatalf("expected remapped device:office item, got %+v err=%v", devItem, err)
	}
	if _, err := f.Memory.Get("global", "codex-note", false); err == nil {
		t.Fatal("expected global/codex-note not to exist after managed sync remap")
	}

	for _, badItem := range []map[string]any{
		{"scope": "device:other", "key": "k1", "kind": "reference", "body": "b", "source": "claude_backup"},
		{"scope": "repo:iron-fillet", "key": "k2", "kind": "reference", "tier": "always", "body": "b", "source": "claude_backup"},
		{"scope": "repo:iron-fillet", "key": "k3", "kind": "reference", "locked": true, "body": "b", "source": "claude_backup"},
		{"scope": "repo:iron-fillet", "key": "k4", "kind": "reference", "body": "b", "source": "human"},
	} {
		if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/sync", map[string]any{
			"items": []map[string]any{badItem},
		}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("expected 403 for managed sync item %+v, got %v", badItem, err)
		}
	}
}
