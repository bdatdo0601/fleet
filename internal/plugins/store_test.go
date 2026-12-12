package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeSchemaFixturePlugin(t *testing.T, version string) string {
	t.Helper()
	srcDir := t.TempDir()
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	postSchema := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["title", "published"],
  "additionalProperties": false,
  "properties": {
    "title": { "type": "string", "minLength": 1 },
    "summary": { "type": "string" },
    "published": { "type": "boolean" },
    "tags": { "type": "array", "items": { "type": "string" } },
    "meta": {
      "type": "object",
      "properties": {
        "author": { "type": "string" }
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "post.schema.json"), []byte(postSchema), 0o644); err != nil {
		t.Fatal(err)
	}
	noteSchema := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["body"],
  "properties": {
    "body": { "type": "string", "minLength": 1 }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "note.schema.json"), []byte(noteSchema), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "` + version + `",
  "storage": {
    "collections": {
      "posts": {
        "schema": "schemas/post.schema.json",
        "search_fields": ["title", "summary", "tags", "meta.author"],
        "filter_fields": ["published", "tags", "meta.author"]
      },
      "notes": {
        "schema": "schemas/note.schema.json"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return srcDir
}

func TestValidateStorageManifestErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  *StorageConfig
	}{
		{
			name: "bad collection name",
			cfg: &StorageConfig{Collections: map[string]CollectionSpec{
				"BadName": {Schema: "schemas/a.json"},
			}},
		},
		{
			name: "escaping schema path",
			cfg: &StorageConfig{Collections: map[string]CollectionSpec{
				"posts": {Schema: "../outside.json"},
			}},
		},
		{
			name: "non json schema",
			cfg: &StorageConfig{Collections: map[string]CollectionSpec{
				"posts": {Schema: "schemas/post.txt"},
			}},
		},
		{
			name: "bad search field",
			cfg: &StorageConfig{Collections: map[string]CollectionSpec{
				"posts": {Schema: "schemas/post.json", SearchFields: []string{"meta..author"}},
			}},
		},
		{
			name: "bad filter field",
			cfg: &StorageConfig{Collections: map[string]CollectionSpec{
				"posts": {Schema: "schemas/post.json", FilterFields: []string{".leading"}},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := Manifest{Name: "big-boi", Version: "1.0.0", Storage: tc.cfg}
			if err := ValidateManifest(m); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestInstallRejectsMissingOrBadSchema(t *testing.T) {
	stateDir := t.TempDir()
	srcDir := t.TempDir()
	manifest := `{"name":"bad-plug","version":"1.0.0","storage":{"collections":{"posts":{"schema":"schemas/missing.schema.json"}}}}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(stateDir, srcDir); err == nil {
		t.Fatal("expected install to fail when declared schema is missing")
	}
}

func TestPluginStoreCRUDFilterSearchAndUpgradePreservation(t *testing.T) {
	stateDir := t.TempDir()
	srcV1 := writeSchemaFixturePlugin(t, "1.0.0")
	inst, err := Install(stateDir, srcV1)
	if err != nil {
		t.Fatalf("install v1: %v", err)
	}
	store, err := OpenPluginStore(stateDir, inst)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	wantDB := filepath.Join(stateDir, "plugin-data", "big-boi", "store.db")
	if gotPath := PluginStoreDBPath(stateDir, "big-boi"); gotPath != wantDB {
		t.Fatalf("PluginStoreDBPath() = %q, want %q", gotPath, wantDB)
	}
	if _, err := os.Stat(wantDB); err != nil {
		t.Fatalf("expected store db at %q: %v", wantDB, err)
	}

	// Schema validation failure should return ErrSchemaValidation.
	if _, _, err := store.Upsert("posts", "bad-post", map[string]any{"title": "Missing published"}); !errors.Is(err, ErrSchemaValidation) {
		t.Fatalf("expected ErrSchemaValidation, got %v", err)
	}
	if _, _, err := store.Upsert("posts", "extra-prop", map[string]any{"title": "Hi", "published": true, "unknown": 1}); !errors.Is(err, ErrSchemaValidation) {
		t.Fatalf("expected ErrSchemaValidation on additionalProperties, got %v", err)
	}

	created, changed, err := store.Upsert("posts", "go-ssg", map[string]any{
		"title":     "Go Templ SSG",
		"summary":   "Fast incremental static builder with Typst",
		"published": true,
		"tags":      []any{"go", "typst"},
		"meta":      map[string]any{"author": "dat"},
	})
	if err != nil {
		t.Fatalf("upsert go-ssg: %v", err)
	}
	if !changed {
		t.Fatal("expected initial upsert to report changed=true")
	}
	if created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("expected timestamps on upsert, got %+v", created)
	}
	noopRec, changed, err := store.Upsert("posts", "go-ssg", map[string]any{
		"title":     "Go Templ SSG",
		"summary":   "Fast incremental static builder with Typst",
		"published": true,
		"tags":      []any{"go", "typst"},
		"meta":      map[string]any{"author": "dat"},
	})
	if err != nil {
		t.Fatalf("repeat identical upsert go-ssg: %v", err)
	}
	if changed {
		t.Fatal("expected identical re-upsert to report changed=false")
	}
	if noopRec.UpdatedAt != created.UpdatedAt || noopRec.CreatedAt != created.CreatedAt {
		t.Fatalf("expected identical re-upsert to preserve timestamps, got %+v vs %+v", noopRec, created)
	}
	if _, _, err := store.Upsert("posts", "draft-1", map[string]any{
		"title":     "Draft Idea",
		"summary":   "Work in progress",
		"published": false,
		"tags":      []any{"draft"},
		"meta":      map[string]any{"author": "dat"},
	}); err != nil {
		t.Fatalf("upsert draft-1: %v", err)
	}
	if _, _, err := store.Upsert("notes", "note-1", map[string]any{
		"body": "Remember Typst margin check",
	}); err != nil {
		t.Fatalf("upsert note-1: %v", err)
	}

	// Update preserves created_at and reports changed=true.
	updated, changed, err := store.Upsert("posts", "go-ssg", map[string]any{
		"title":     "Go Templ SSG v2",
		"summary":   "Fast incremental static builder with Typst and Swup",
		"published": true,
		"tags":      []any{"go", "typst", "swup"},
		"meta":      map[string]any{"author": "dat"},
	})
	if err != nil {
		t.Fatalf("update go-ssg: %v", err)
	}
	if !changed {
		t.Fatal("expected modified upsert to report changed=true")
	}
	if updated.CreatedAt != created.CreatedAt {
		t.Fatalf("created_at changed across update: %q -> %q", created.CreatedAt, updated.CreatedAt)
	}

	got, err := store.Get("posts", "go-ssg")
	if err != nil || got.Data["title"] != "Go Templ SSG v2" {
		t.Fatalf("get go-ssg: %+v, err=%v", got, err)
	}

	// Filter by boolean, dotted field, and array tag.
	pubList, err := store.List("posts", ListOptions{Filters: map[string]string{"published": "true"}})
	if err != nil || len(pubList) != 1 || pubList[0].ID != "go-ssg" {
		t.Fatalf("filter published=true got %+v, err=%v", pubList, err)
	}
	tagList, err := store.List("posts", ListOptions{Filters: map[string]string{"tags": "swup", "meta.author": "dat"}})
	if err != nil || len(tagList) != 1 || tagList[0].ID != "go-ssg" {
		t.Fatalf("filter tags+meta.author got %+v, err=%v", tagList, err)
	}

	// Reject undeclared filter field when filter_fields is specified.
	if _, err := store.List("posts", ListOptions{Filters: map[string]string{"title": "foo"}}); err == nil {
		t.Fatal("expected error filtering by non-filter_fields key")
	}

	// FTS5 search in collection and across collections (with punctuation safely sanitized).
	postHits, err := store.Search(SearchOptions{Collection: "posts", Query: "Swup-typst"})
	if err != nil || len(postHits) != 1 || postHits[0].ID != "go-ssg" {
		t.Fatalf("search posts got %+v, err=%v", postHits, err)
	}
	globalHits, err := store.Search(SearchOptions{Query: "Typst"})
	if err != nil || len(globalHits) != 2 {
		t.Fatalf("global search Typst expected 2 hits, got %d (%+v), err=%v", len(globalHits), globalHits, err)
	}

	// Collections counts.
	cols, err := store.Collections()
	if err != nil || len(cols) != 2 {
		t.Fatalf("collections = %+v, err=%v", cols, err)
	}

	// Delete removes record and FTS entry.
	if err := store.Delete("notes", "note-1"); err != nil {
		t.Fatalf("delete note-1: %v", err)
	}
	if err := store.Delete("notes", "note-1"); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("expected ErrRecordNotFound on repeat delete, got %v", err)
	}
	afterDeleteHits, err := store.Search(SearchOptions{Query: "Typst"})
	if err != nil || len(afterDeleteHits) != 1 {
		t.Fatalf("expected 1 hit after deleting note-1, got %d, err=%v", len(afterDeleteHits), err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Plugin upgrade replaces ~/.fleet/plugins/big-boi without deleting plugin-data/big-boi/store.db.
	srcV2 := writeSchemaFixturePlugin(t, "2.0.0")
	instV2, err := Install(stateDir, srcV2)
	if err != nil {
		t.Fatalf("install v2: %v", err)
	}
	storeV2, err := OpenPluginStore(stateDir, instV2)
	if err != nil {
		t.Fatalf("reopen store after upgrade: %v", err)
	}
	defer func() { _ = storeV2.Close() }()
	persisted, err := storeV2.Get("posts", "go-ssg")
	if err != nil || persisted.Data["title"] != "Go Templ SSG v2" {
		t.Fatalf("expected data to survive plugin upgrade, got %+v, err=%v", persisted, err)
	}
}

func TestCollectionSpecShouldEmitEventsAndNormalizeStorageConfig(t *testing.T) {
	if (CollectionSpec{Schema: "schemas/a.json"}).ShouldEmitEvents() {
		t.Fatal("expected nil EmitEvents to default to false (opt-in)")
	}
	trueVal := true
	if !(CollectionSpec{Schema: "schemas/a.json", EmitEvents: &trueVal}).ShouldEmitEvents() {
		t.Fatal("expected true EmitEvents to return true")
	}
	falseVal := false
	if (CollectionSpec{Schema: "schemas/a.json", EmitEvents: &falseVal}).ShouldEmitEvents() {
		t.Fatal("expected false EmitEvents to return false")
	}

	orig := &StorageConfig{
		Collections: map[string]CollectionSpec{
			" Feed_Items ": {
				Schema:       "schemas/feed_item.schema.json",
				SearchFields: []string{"title", "title"},
				EmitEvents:   &falseVal,
			},
			" Posts ": {
				Schema:     "schemas/post.schema.json",
				EmitEvents: &trueVal,
			},
		},
	}
	norm := normalizeStorageConfig(orig)
	got, ok := norm.Collections["feed_items"]
	if !ok {
		t.Fatalf("expected normalized feed_items collection, got %+v", norm.Collections)
	}
	if got.ShouldEmitEvents() {
		t.Fatal("expected normalized feed_items to preserve emit_events=false")
	}
	gotPosts, ok := norm.Collections["posts"]
	if !ok || !gotPosts.ShouldEmitEvents() {
		t.Fatalf("expected normalized posts to preserve emit_events=true, got %+v", gotPosts)
	}
	// Mutating original pointers must not affect normalized copies.
	falseVal = true
	trueVal = false
	if got.ShouldEmitEvents() {
		t.Fatal("expected normalized EmitEvents=false to be deep-copied")
	}
	if !gotPosts.ShouldEmitEvents() {
		t.Fatal("expected normalized EmitEvents=true to be deep-copied")
	}
}
