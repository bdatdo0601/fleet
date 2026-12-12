package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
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
        "filter_fields": ["published", "tags"]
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

	// PUT valid published and draft records.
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

func TestPluginStoreEmitEventsOptOut(t *testing.T) {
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
      "posts": {
        "schema": "schemas/item.schema.json"
      },
      "feed_items": {
        "schema": "schemas/item.schema.json",
        "emit_events": false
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

	// Silent collection persists and deletes normally without emitting store events.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/feed_items/fi-1", http.MethodPut, `{"title":"Silent RSS item"}`, nil, "")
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

	// Default collection still emits store.upserted and store.deleted.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodPut, `{"title":"Loud post"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT posts status = %d: %s", st, body)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/store/posts/p-1", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE posts status = %d: %s", st, body)
	}

	evList, _, err := f.Events.ListPage(events.Filter{TypePrefix: "bigboi.store.", Limit: 20})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(evList) != 2 {
		t.Fatalf("expected exactly 2 store events (from posts only), got %d (%+v)", len(evList), evList)
	}
	for _, ev := range evList {
		if ev.Subject != "posts/p-1" {
			t.Fatalf("unexpected store event subject %q (%+v)", ev.Subject, ev)
		}
	}
}
