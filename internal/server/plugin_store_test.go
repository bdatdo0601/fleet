package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func installServerStorePlugin(t *testing.T, stateDir string) {
	t.Helper()
	srcDir := filepath.Join(t.TempDir(), "big-boi")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	schemaJSON := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["title", "published"],
  "additionalProperties": false,
  "properties": {
    "title": { "type": "string", "minLength": 1 },
    "summary": { "type": "string" },
    "published": { "type": "boolean" },
    "tags": { "type": "array", "items": { "type": "string" } }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "post.schema.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": { "emits_prefix": "bigboi" },
  "storage": {
    "collections": {
      "posts": {
        "schema": "schemas/post.schema.json",
        "search_fields": ["title", "summary", "tags"],
        "filter_fields": ["published", "tags"],
        "emit_events": true
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
}

func TestPluginStoreHTTPRoutesAndEvents(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)
	installServerStorePlugin(t, f.Root)

	// Missing plugin returns 404.
	st, _, _ := doRawReq(t, srv.URL+"/v1/plugins/nonexistent/store/collections", http.MethodGet, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing plugin, got %d", st)
	}

	// Collections list returns posts with count 0.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/collections", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET collections status = %d: %s", st, body)
	}
	var colsResp struct {
		Plugin      string                   `json:"plugin"`
		Collections []plugins.CollectionInfo `json:"collections"`
	}
	if err := json.Unmarshal(body, &colsResp); err != nil {
		t.Fatal(err)
	}
	if colsResp.Plugin != "big-boi" || len(colsResp.Collections) != 1 || colsResp.Collections[0].Name != "posts" {
		t.Fatalf("unexpected collections response: %+v", colsResp)
	}

	// Schema failure returns 400 Bad Request.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/bad-1", http.MethodPut, `{"title":"No bool"}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid schema payload, got %d (%s)", st, body)
	}

	// PUT valid published and draft records; identical repeat PUT does not emit a second event.
	st, _, body = doRawReq(
		t,
		srv.URL+"/v1/plugins/big-boi/store/posts/typst-resume",
		http.MethodPut,
		`{"title":"Typst Auto Packer","summary":"US Letter packer","published":true,"tags":["go","typst"]}`,
		nil,
		"",
	)
	if st != http.StatusOK {
		t.Fatalf("PUT typst-resume status = %d: %s", st, body)
	}
	st, _, body = doRawReq(
		t,
		srv.URL+"/v1/plugins/big-boi/store/posts/typst-resume",
		http.MethodPut,
		`{"tags":["go","typst"],"published":true,"summary":"US Letter packer","title":"Typst Auto Packer"}`,
		nil,
		"",
	)
	if st != http.StatusOK {
		t.Fatalf("repeat PUT typst-resume status = %d: %s", st, body)
	}
	st, _, body = doRawReq(
		t,
		srv.URL+"/v1/plugins/big-boi/store/posts/draft-post",
		http.MethodPut,
		`{"title":"Hidden Draft","summary":"notes","published":false,"tags":["wip"]}`,
		nil,
		"",
	)
	if st != http.StatusOK {
		t.Fatalf("PUT draft-post status = %d: %s", st, body)
	}

	// GET single record.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/typst-resume", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET single status = %d: %s", st, body)
	}
	var got plugins.StoreRecord
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "typst-resume" || got.Data["title"] != "Typst Auto Packer" {
		t.Fatalf("unexpected GET record: %+v", got)
	}

	// Filtered LIST (?filter.published=true).
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts?filter.published=true", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET filtered list status = %d: %s", st, body)
	}
	var listResp struct {
		Records []plugins.StoreRecord `json:"records"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Records) != 1 || listResp.Records[0].ID != "typst-resume" {
		t.Fatalf("expected 1 filtered record, got %+v", listResp.Records)
	}

	// FTS5 search (?q=Packer).
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/search?q=Packer&collection=posts", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET search status = %d: %s", st, body)
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Records) != 1 || listResp.Records[0].ID != "typst-resume" {
		t.Fatalf("expected 1 search hit, got %+v", listResp.Records)
	}

	// DELETE record (200) and repeat DELETE (404).
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/draft-post", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE status = %d: %s", st, body)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/draft-post", http.MethodDelete, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 on repeat delete, got %d", st)
	}

	// Verify Fleet Event Bus captured upserted & deleted events.
	evList, _, err := f.Events.ListPage(events.Filter{TypePrefix: "bigboi.store.", Limit: 20})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(evList) != 3 {
		t.Fatalf("expected 3 plugin store events (2 upserts + 1 delete), got %d (%+v)", len(evList), evList)
	}
	var sawUpsert, sawDelete bool
	for _, ev := range evList {
		if ev.Type == "bigboi.store.upserted" && ev.Source == "plugin:big-boi" {
			sawUpsert = true
		}
		if ev.Type == "bigboi.store.deleted" && ev.Subject == "posts/draft-post" {
			sawDelete = true
		}
	}
	if !sawUpsert || !sawDelete {
		t.Fatalf("missing expected store events: sawUpsert=%v sawDelete=%v events=%+v", sawUpsert, sawDelete, evList)
	}
}

func TestPluginStoreManagerCloseAllAndServerShutdown(t *testing.T) {
	t.Parallel()
	f, _, _ := setupTestServer(t)
	installServerStorePlugin(t, f.Root)

	mgr := newPluginStoreManager(f)
	st1, _, err := mgr.open("big-boi")
	if err != nil {
		t.Fatalf("open plugin store: %v", err)
	}
	mgr.mu.Lock()
	cachedBefore := len(mgr.stores)
	mgr.mu.Unlock()
	if cachedBefore != 1 {
		t.Fatalf("expected 1 cached store before CloseAll, got %d", cachedBefore)
	}

	mgr.CloseAll()

	mgr.mu.Lock()
	cachedAfter := len(mgr.stores)
	mgr.mu.Unlock()
	if cachedAfter != 0 {
		t.Fatalf("expected 0 cached stores after CloseAll, got %d", cachedAfter)
	}
	if _, err := st1.Collections(); err == nil {
		t.Fatal("expected closed store to fail Collections() after CloseAll")
	}

	st2, _, err := mgr.open("big-boi")
	if err != nil {
		t.Fatalf("reopen plugin store after CloseAll: %v", err)
	}
	if st2 == st1 {
		t.Fatal("expected newly opened store instance after CloseAll")
	}

	// Verify NewServer registers CloseAll on Shutdown (net/http invokes onShutdown callbacks asynchronously).
	srv := NewServer(f, "127.0.0.1:0", true, mgr)
	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatalf("server shutdown: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mgr.mu.Lock()
		cachedPostShutdown := len(mgr.stores)
		mgr.mu.Unlock()
		if cachedPostShutdown == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 0 cached stores after server Shutdown, got %d", cachedPostShutdown)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := st2.Collections(); err == nil {
		t.Fatal("expected store closed by server Shutdown")
	}
}

func TestPluginStoreEmitEventsOptInAndNoOpSkip(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	schemaJSON := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["title"],
  "additionalProperties": false,
  "properties": {
    "title": { "type": "string", "minLength": 1 }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "item.schema.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": { "emits_prefix": "bigboi" },
  "storage": {
    "collections": {
      "default_silent": {
        "schema": "schemas/item.schema.json"
      },
      "feed_items": {
        "schema": "schemas/item.schema.json",
        "emit_events": false
      },
      "posts": {
        "schema": "schemas/item.schema.json",
        "emit_events": true
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}

	// Collection omitting emit_events defaults to silent.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/default_silent/d-1", http.MethodPut, `{"title":"Default silent"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT default_silent status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/default_silent/d-1", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE default_silent status = %d: %s", st, body)
	}

	// Explicit emit_events=false persists and deletes normally without emitting store events.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_items/fi-1", http.MethodPut, `{"title":"Silent RSS item"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT silent feed_items status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_items/fi-1", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET silent feed_items status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_items/fi-1", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE silent feed_items status = %d: %s", st, body)
	}

	// Opted-in collection emits on insert, skips identical no-op PUT, emits on change, and emits on delete.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodPut, `{"title":"Loud post"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT posts status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodPut, `{"title":"Loud post"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("repeat PUT posts status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodPut, `{"title":"Loud post v2"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("modified PUT posts status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE posts status = %d: %s", st, body)
	}

	evList, _, err := f.Events.ListPage(events.Filter{TypePrefix: "bigboi.store.", Limit: 20})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(evList) != 3 {
		t.Fatalf("expected exactly 3 store events (insert + modified update + delete on posts), got %d (%+v)", len(evList), evList)
	}
	var upsertKeys []string
	for _, ev := range evList {
		if ev.Subject != "posts/p-1" {
			t.Fatalf("unexpected store event subject %q (%+v)", ev.Subject, ev)
		}
		switch ev.Type {
		case "bigboi.store.upserted":
			upsertKeys = append(upsertKeys, ev.DedupeKey)
			parts := strings.Split(ev.DedupeKey, ":")
			if len(parts) != 7 || parts[0] != "plugin-store" || parts[1] != "big-boi" || parts[2] != "posts" || parts[3] != "p-1" || parts[4] != "upserted" || len(parts[5]) != 16 {
				t.Fatalf("unexpected deterministic upsert dedupe_key %q", ev.DedupeKey)
			}
		case "bigboi.store.deleted":
			parts := strings.Split(ev.DedupeKey, ":")
			if len(parts) != 6 || parts[0] != "plugin-store" || parts[4] != "deleted" {
				t.Fatalf("unexpected deterministic delete dedupe_key %q", ev.DedupeKey)
			}
		}
	}
	if len(upsertKeys) != 2 || upsertKeys[0] == upsertKeys[1] {
		t.Fatalf("expected 2 distinct content-hashed upsert dedupe keys, got %+v", upsertKeys)
	}
}

func TestPluginStoreObservabilityTelemetry(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)
	t.Cleanup(func() { observability.DefaultHose(f.Root).Close() })

	var mu sync.Mutex
	var gotMetrics []string
	var gotLogs []string
	obsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			gotMetrics = append(gotMetrics, string(raw))
		case "/insert/jsonline":
			gotLogs = append(gotLogs, string(raw))
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer obsSrv.Close()

	obsDir := filepath.Join(f.Root, "plugins", "observability")
	if err := os.MkdirAll(obsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(obsDir, "manifest.json"),
		[]byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+obsSrv.URL+`"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	schemaJSON := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["title"],
  "additionalProperties": false,
  "properties": {
    "title": { "type": "string", "minLength": 1 }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "source.schema.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": { "emits_prefix": "bigboi" },
  "storage": {
    "collections": {
      "feed_sources": {
        "schema": "schemas/source.schema.json"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}

	// 1. Valid PUT (insert -> changed=true).
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_sources/src-1", http.MethodPut, `{"title":"Go Blog"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT insert status = %d: %s", st, body)
	}
	// 2. Identical repeat PUT (no-op -> changed=false).
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_sources/src-1", http.MethodPut, `{"title":"Go Blog"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT no-op status = %d: %s", st, body)
	}
	// 3. Schema-invalid PUT (400 error -> status="error").
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_sources/bad-1", http.MethodPut, `{}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for schema-invalid PUT, got %d", st)
	}
	// 4. DELETE (200 -> action="deleted", changed=true).
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_sources/src-1", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE status = %d: %s", st, body)
	}

	// Event bus must have 0 bigboi.store.* events for default silent collection.
	evList, _, err := f.Events.ListPage(events.Filter{TypePrefix: "bigboi.store.", Limit: 20})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(evList) != 0 {
		t.Fatalf("expected 0 bus events on silent collection, got %+v", evList)
	}

	if err := observability.DefaultHose(f.Root).Flush(t.Context()); err != nil {
		t.Fatalf("flush observability hose: %v", err)
	}

	mu.Lock()
	metrics := strings.Join(gotMetrics, "\n")
	logs := strings.Join(gotLogs, "\n")
	mu.Unlock()

	for _, want := range []string{
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="true",status="ok"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="false",status="ok"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="false",status="error"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="deleted",changed="true",status="ok"} 1`,
		`fleet_plugin_store_op_duration_seconds_sum{plugin="big-boi",collection="feed_sources",action="upserted",status="ok"}`,
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("expected metric %q in:\n%s", want, metrics)
		}
	}

	logLines := strings.Split(strings.TrimSpace(logs), "\n")
	if len(logLines) != 3 {
		t.Fatalf("expected 3 log entries (insert, error, delete; no-op omitted), got %d:\n%s", len(logLines), logs)
	}
	if !strings.Contains(logs, `"_msg":"plugin store upserted feed_sources/src-1"`) ||
		!strings.Contains(logs, `"_msg":"plugin store upserted feed_sources/bad-1 failed:`) ||
		!strings.Contains(logs, `"_msg":"plugin store deleted feed_sources/src-1"`) {
		t.Fatalf("unexpected store log lines:\n%s", logs)
	}
}
