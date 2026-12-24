package memory

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestV3CutoverMigrationFromLegacyV2(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "memory.db")

	// Create a legacy v2 database with memories, proposals, and curation_jobs.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL, key TEXT NOT NULL, kind TEXT NOT NULL, tier TEXT NOT NULL,
			status TEXT NOT NULL, summary TEXT NOT NULL, body TEXT NOT NULL, content_hash TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'fleet', locked INTEGER NOT NULL DEFAULT 0,
			device TEXT NOT NULL DEFAULT '', harness TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '',
			origin_path TEXT NOT NULL DEFAULT '', superseded_by TEXT NOT NULL DEFAULT '',
			revision INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
			source_mtime TEXT NOT NULL DEFAULT '', embedding BLOB, embedding_model TEXT NOT NULL DEFAULT '',
			UNIQUE(scope, key)
		);
		CREATE TABLE memory_proposals (id INTEGER PRIMARY KEY, status TEXT);
		CREATE TABLE curation_jobs (id INTEGER PRIMARY KEY, memory_id INTEGER);
		CREATE TABLE memory_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			memory_id INTEGER NOT NULL,
			scope TEXT NOT NULL,
			key TEXT NOT NULL,
			revision INTEGER NOT NULL,
			kind TEXT NOT NULL,
			tier TEXT NOT NULL,
			status TEXT NOT NULL,
			summary TEXT NOT NULL,
			body TEXT NOT NULL,
			source TEXT NOT NULL,
			device TEXT NOT NULL,
			harness TEXT NOT NULL,
			session_id TEXT NOT NULL,
			reason TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE TABLE memory_evidence (
			id INTEGER PRIMARY KEY, memory_id INTEGER, revision INTEGER, source_kind TEXT,
			channel_id TEXT, topic_id TEXT, session_id TEXT, after_seq INTEGER, through_seq INTEGER,
			excerpt TEXT, excerpt_sha256 TEXT, created_at TEXT
		);
		INSERT INTO memories (scope, key, kind, tier, status, summary, body, source, locked, created_at, updated_at)
		VALUES ('global', 'use-go', 'feedback', 'always', 'active', 'Use Go', 'Always use Go', 'human', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO memory_revisions (memory_id, scope, key, revision, kind, tier, status, summary, body, source, device, harness, session_id, reason, created_at)
		VALUES (1, 'global', 'use-go', 1, 'feedback', 'always', 'active', 'Use Go', 'Always use Go', 'human', 'laptop', 'cli', '', 'created', '2026-01-01T00:00:00Z');
		INSERT INTO memories (scope, key, kind, tier, status, summary, body, source, superseded_by, created_at, updated_at)
		VALUES ('repo:fleet', 'old-db', 'reference', 'searchable', 'superseded', 'Old DB', 'Old approach', 'fleet', 'new-db', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO memories (scope, key, kind, tier, status, summary, body, source, created_at, updated_at)
		VALUES ('repo:fleet', 'new-db', 'project', 'searchable', 'active', 'New DB', 'Use SQLite graph', 'fleet', '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z');
		INSERT INTO memory_proposals VALUES (1, 'pending');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// Open with v3 Store: triggers backup + migration + table drops.
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v3 migration: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Verify timestamped backup exists.
	matches, _ := filepath.Glob(dbPath + ".pre-v3-*.bak")
	if len(matches) != 1 {
		t.Fatalf("expected 1 pre-v3 backup file, got %v", matches)
	}

	// Verify human+always became pinned=true and feedback mapped to constraint.
	det, err := st.Get("global", "use-go", false)
	if err != nil {
		t.Fatalf("get migrated use-go: %v", err)
	}
	if !det.Item.Pinned || det.Item.Kind != "constraint" {
		t.Fatalf("expected pinned constraint, got %+v", det.Item)
	}

	// Verify superseded_by became a supersedes edge (new-db -> supersedes -> old-db).
	newDet, err := st.Get("repo:fleet", "new-db", false)
	if err != nil {
		t.Fatalf("get new-db: %v", err)
	}
	if len(newDet.Edges) != 1 || newDet.Edges[0].Rel != "supersedes" || newDet.Edges[0].DstKey != "old-db" {
		t.Fatalf("expected supersedes edge to old-db, got %+v", newDet.Edges)
	}

	// Verify legacy tables dropped.
	for _, tbl := range []string{"memories", "memory_proposals", "curation_jobs"} {
		exists, err := sqliteTableExists(st.db, tbl)
		if err != nil || exists {
			t.Fatalf("expected legacy table %q dropped, exists=%v err=%v", tbl, exists, err)
		}
	}

	// Verify writes succeed on migrated DB and historical revision backfilled pinned=true.
	upRes, err := st.Upsert(UpsertParams{
		Scope:   "assistant",
		Key:     "post-cutover-note",
		Kind:    "project",
		Summary: "Assistant memory write",
		Body:    "Memory writes must succeed after v3 migration.",
		Source:  "fleet",
		Device:  "lighthouse",
		Harness: "assistant",
	})
	if err != nil {
		t.Fatalf("Upsert after v3 migration: %v", err)
	}
	if upRes.Action != "created" || upRes.Item.Revision != 1 {
		t.Fatalf("unexpected upsert result after migration: %+v", upRes)
	}
	histDet, err := st.Get("global", "use-go", true)
	if err != nil {
		t.Fatalf("Get use-go history: %v", err)
	}
	if len(histDet.History) != 1 || !histDet.History[0].Pinned {
		t.Fatalf("expected legacy revision with pinned=true, got %+v", histDet.History)
	}
}

func TestV3MigrationDropsStaleMemoryRevisionsTierColumn(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "memory.db")

	// Simulate a DB already migrated to schema_version=3 before the tier drop fix:
	// memory_nodes exists and memories was dropped, but memory_revisions still has
	// the legacy NOT NULL tier column alongside pinned.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE memory_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO memory_meta(key, value) VALUES ('schema_version', '3');
		CREATE TABLE memory_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			memory_id INTEGER NOT NULL,
			scope TEXT NOT NULL,
			key TEXT NOT NULL,
			revision INTEGER NOT NULL,
			kind TEXT NOT NULL,
			tier TEXT NOT NULL,
			status TEXT NOT NULL,
			pinned INTEGER NOT NULL DEFAULT 0,
			summary TEXT NOT NULL,
			body TEXT NOT NULL,
			source TEXT NOT NULL,
			device TEXT NOT NULL,
			harness TEXT NOT NULL,
			session_id TEXT NOT NULL,
			reason TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		INSERT INTO memory_revisions (memory_id, scope, key, revision, kind, tier, status, pinned, summary, body, source, device, harness, session_id, reason, created_at)
		VALUES (1, 'global', 'legacy-note', 1, 'project', 'searchable', 'active', 0, 'Legacy', 'Legacy body', 'fleet', 'lighthouse', 'assistant', '', 'created', '2026-01-01T00:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open post-v3 DB with stale tier column: %v", err)
	}
	defer func() { _ = st.Close() }()

	res, err := st.Upsert(UpsertParams{
		Scope:   "assistant",
		Key:     "save-memory-note",
		Kind:    "preference",
		Summary: "Save memory note",
		Body:    "Verify end-to-end save succeeds without memory_revisions.tier NOT NULL error.",
		Source:  "fleet",
		Device:  "lighthouse",
		Harness: "assistant",
	})
	if err != nil {
		t.Fatalf("Upsert failed after reopening post-v3 DB: %v", err)
	}
	if res.Action != "created" {
		t.Fatalf("expected created action, got %+v", res)
	}
	det, err := st.Get("assistant", "save-memory-note", true)
	if err != nil {
		t.Fatalf("Get saved note: %v", err)
	}
	if len(det.History) != 1 || det.History[0].Key != "save-memory-note" {
		t.Fatalf("expected 1 revision in history, got %+v", det.History)
	}

	// Verify update, reopen idempotency, and revert all succeed.
	if _, err := st.Upsert(UpsertParams{
		Scope:   "assistant",
		Key:     "save-memory-note",
		Kind:    "preference",
		Summary: "Save memory note v2",
		Body:    "Updated note body.",
		Source:  "fleet",
		Device:  "lighthouse",
		Harness: "assistant",
	}); err != nil {
		t.Fatalf("second Upsert failed: %v", err)
	}
	if _, err := st.Revert("assistant", "save-memory-note", 1, "lighthouse"); err != nil {
		t.Fatalf("Revert failed: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("idempotent reopen failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	hasTier, err := sqliteColumnExists(reopened.db, "memory_revisions", "tier")
	if err != nil || hasTier {
		t.Fatalf("expected memory_revisions.tier dropped, hasTier=%v err=%v", hasTier, err)
	}
}

func TestGraphTraversalCycleSafetyAndSearchExpansion(t *testing.T) {
	st := openTestStore(t)

	_, err := st.Upsert(UpsertParams{
		Scope: "repo:fleet", Key: "sqlite-decision", Kind: "decision",
		Summary: "Keep single-binary SQLite for memory", Body: "Avoid external sidecar databases to preserve CGO_ENABLED=0.",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Upsert(UpsertParams{
		Scope: "global", Key: "no-cgo", Kind: "constraint",
		Summary: "Static cross-compile invariant", Body: "Release binaries must build with CGO_ENABLED=0.",
		Links: []EdgeInput{{Rel: "requires", TargetScope: "repo:fleet", TargetKey: "sqlite-decision", Reason: "build constraint"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Create a cycle (sqlite-decision -> references -> no-cgo) to prove CTE terminates cleanly.
	if _, err := st.AddEdge("repo:fleet", "sqlite-decision", "references", "global", "no-cgo", 1.0, "cycle test", "fleet", ""); err != nil {
		t.Fatal(err)
	}

	// Search for "sidecar" matches sqlite-decision directly, and graph expansion pulls no-cgo 1 hop away.
	hits, err := st.Search(SearchFilter{Query: "sidecar", IncludeGraphHops: true, MaxHops: 2, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundSeed, foundHop := false, false
	for _, h := range hits {
		if h.Key == "sqlite-decision" && h.Hop == 0 {
			foundSeed = true
		}
		if h.Key == "no-cgo" && h.Hop == 1 {
			foundHop = true
		}
	}
	if !foundSeed || !foundHop {
		t.Fatalf("expected seed + 1-hop neighbor in search results, got %+v", hits)
	}

	sub, err := st.GetSubgraph(GraphFilter{CenterScope: "repo:fleet", CenterKey: "sqlite-decision", MaxHops: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.Nodes) != 2 || len(sub.Edges) != 2 {
		t.Fatalf("expected 2 nodes and 2 edges in subgraph, got %d nodes, %d edges", len(sub.Nodes), len(sub.Edges))
	}
}

func TestDecayReinforcementAndMeaCulpa(t *testing.T) {
	st := openTestStore(t)
	baseTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	st.nowFn = func() time.Time { return baseTime }

	pinTrue := true
	_, _ = st.Upsert(UpsertParams{
		Scope: "global", Key: "pinned-rule", Kind: "constraint", Pinned: &pinTrue,
		Summary: "Pinned invariant", Body: "Never decay pinned rules.",
	})
	_, _ = st.Upsert(UpsertParams{
		Scope: "repo:fleet", Key: "short-project", Kind: "project",
		Summary: "Temporary refactor note", Body: "Tracking a temporary branch refactor.",
	})
	_, _ = st.Upsert(UpsertParams{
		Scope: "assistant", Key: "bad-hint", Kind: "procedure",
		Summary: "Outdated deploy command", Body: "Run old script.",
	})

	// Negative MeaCulpa feedback drops strength and stability immediately.
	penalized, err := st.RecordUsage(UsageParams{
		Scope: "assistant", Key: "bad-hint", Mode: "manual", Outcome: "corrected", Note: "script removed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if penalized.Strength >= 0.5 || penalized.StabilityDays >= 90 {
		t.Fatalf("expected reduced strength/stability after corrected feedback, got %+v", penalized)
	}

	// Helpful feedback reinforces strength and stability.
	boosted, err := st.RecordUsage(UsageParams{
		Scope: "repo:fleet", Key: "short-project", Mode: "search", Outcome: "helpful",
	})
	if err != nil {
		t.Fatal(err)
	}
	if boosted.StabilityDays <= 30 || boosted.AccessCount != 1 {
		t.Fatalf("expected reinforced stability > 30 and access_count=1, got %+v", boosted)
	}

	// Advance clock by 60 days: short-project (stability ~42d) decays to dormant (exp(-60/42) ~= 0.24 < 0.35),
	// while pinned-rule stays active!
	rep, err := st.RunDecaySweep(baseTime.Add(60 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.DemotedDormant < 1 || rep.SkippedPinned != 1 {
		t.Fatalf("unexpected decay report at +60d: %+v", rep)
	}
	det, _ := st.Get("repo:fleet", "short-project", false)
	if det.Item.Status != "dormant" {
		t.Fatalf("expected short-project dormant, got %s", det.Item.Status)
	}

	// Advance clock by 180 days: short-project archives (< 0.10).
	rep2, err := st.RunDecaySweep(baseTime.Add(180 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Archived < 1 {
		t.Fatalf("expected archive at +180d, got %+v", rep2)
	}
	pinnedDet, _ := st.Get("global", "pinned-rule", false)
	if pinnedDet.Item.Status != "active" {
		t.Fatalf("pinned rule must stay active, got %s", pinnedDet.Item.Status)
	}
}

func TestPinnedContradictionAndResolution(t *testing.T) {
	st := openTestStore(t)
	pinTrue := true
	_, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "db-choice", Kind: "decision", Pinned: &pinTrue,
		Summary: "Use SQLite", Body: "Use embedded SQLite.", Source: "human",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reflector tries to overwrite pinned node -> creates challenger + contradicts edge instead of clobbering.
	res, err := st.Reconcile([]ReconcileWrite{{
		Scope: "global", Key: "db-choice", Kind: "decision",
		Summary: "Use SurrealDB", Body: "Switch to SurrealDB sidecar.", Source: "reflector", Reason: "new observation",
	}}, "lighthouse", "reflector")
	if err != nil || len(res) != 1 || res[0].Action != "contradiction" {
		t.Fatalf("expected contradiction action, got %+v err=%v", res, err)
	}

	sub, err := st.GetSubgraph(GraphFilter{Scope: "global"})
	if err != nil || len(sub.Contradictions) != 1 {
		t.Fatalf("expected 1 pinned contradiction, got %+v err=%v", sub.Contradictions, err)
	}

	// Resolve by keeping pinned node.
	if err := st.ResolveContradiction(sub.Contradictions[0].EdgeID, "keep_pinned", "human"); err != nil {
		t.Fatal(err)
	}
	subAfter, _ := st.GetSubgraph(GraphFilter{Scope: "global"})
	if len(subAfter.Contradictions) != 0 {
		t.Fatalf("expected 0 contradictions after resolution, got %+v", subAfter.Contradictions)
	}
}

func TestWikiResourceSyncAndObservations(t *testing.T) {
	st := openTestStore(t)

	// Sync wiki pages with [[wikilinks]].
	if _, err := st.SyncWikiResource(WikiResourceParams{
		WikiID: "agent", RelPath: "wiki/concepts/sqlite-graph.md", Title: "SQLite Graph",
		Summary: "Recursive CTEs over memory_edges", Links: []string{"wiki/comparisons/graph-dbs.md"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncWikiResource(WikiResourceParams{
		WikiID: "agent", RelPath: "wiki/comparisons/graph-dbs.md", Title: "Graph DB Comparison",
		Summary: "SQLite vs SurrealDB vs HelixDB",
	}); err != nil {
		t.Fatal(err)
	}
	det, err := st.Get("wiki:agent", "concepts-sqlite-graph", false)
	if err != nil {
		t.Fatalf("get wiki resource: %v", err)
	}
	if det.Item.Kind != "resource" || len(det.Edges) != 1 || det.Edges[0].Rel != "references" {
		t.Fatalf("expected resource node with references edge, got %+v edges=%+v", det.Item, det.Edges)
	}

	// Archive missing wiki resource.
	archived, err := st.ArchiveMissingWikiResources("agent", map[string]bool{"concepts-sqlite-graph": true})
	if err != nil || archived != 1 {
		t.Fatalf("expected 1 archived missing wiki resource, got %d err=%v", archived, err)
	}

	// Observations idempotency + context rendering.
	o1, ins1, err := st.AddObservation(ObservationParams{
		Scope: "repo:fleet", SourceKind: "agent_session", SourceID: "sess-1",
		Priority: "high", Body: "Implemented SQLite v3 graph schema.", AfterSeq: 0, ThroughSeq: 10,
	})
	if err != nil || !ins1 || o1.ID <= 0 {
		t.Fatalf("AddObservation failed: %+v ins=%v err=%v", o1, ins1, err)
	}
	_, ins2, err := st.AddObservation(ObservationParams{
		Scope: "repo:fleet", SourceKind: "agent_session", SourceID: "sess-1",
		Priority: "high", Body: "Duplicate span", AfterSeq: 0, ThroughSeq: 10,
	})
	if err != nil || ins2 {
		t.Fatalf("expected idempotent ignore on duplicate span, ins2=%v err=%v", ins2, err)
	}
	seq, err := st.LatestSourceSeq("agent_session", "sess-1")
	if err != nil || seq != 10 {
		t.Fatalf("expected LatestSourceSeq=10, got %d err=%v", seq, err)
	}
	ctxRes, err := st.RenderContext("fleet", "laptop")
	if err != nil || !strings.Contains(ctxRes.Rendered, "Implemented SQLite v3 graph schema") {
		t.Fatalf("expected observation in RenderContext, got %+v err=%v", ctxRes, err)
	}
}

func TestObserveTranscriptAndReflectorWikiGraduation(t *testing.T) {
	st := openTestStore(t)
	ref := NewReflector(st, filepath.Join(t.TempDir(), "reflector.json"))
	ref.SetChat(func(_ context.Context, req ReflectorRequest) (ReflectorResponse, error) {
		if req.Action == ReflectorObserve {
			return ReflectorResponse{Content: `{"observations":[{"priority":"high","body":"Adopted Cytoscape.js for graph visualization."}]}`}, nil
		}
		return ReflectorResponse{Content: `{"nodes":[{"scope":"repo:fleet","key":"graph-ui-lib","kind":"decision","summary":"Use Cytoscape.js for Graph tab","body":"Canvas-rendered Cytoscape.js graph view."}],"wiki_candidates":[{"slug":"graph-ui","title":"Graph UI","section":"concepts","summary":"Overview of memory graph UI"}]}`}, nil
	})
	_, err := ref.Configure(t.Context(), ReflectorConfig{Enabled: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	var graduated []WikiGraduationCandidate
	ref.SetOnWikiCompile(func(_ context.Context, c WikiGraduationCandidate) {
		graduated = append(graduated, c)
	})

	obs, err := ref.ObserveTranscript(context.Background(), ObserveInput{
		Scope: "repo:fleet", SourceKind: "agent_session", SourceID: "s-cyto",
		AfterSeq: 0, ThroughSeq: 4, Transcript: "User chose Cytoscape.js for the memory graph.",
	})
	if err != nil || len(obs) != 1 {
		t.Fatalf("ObserveTranscript failed: %+v err=%v", obs, err)
	}

	reps, err := ref.ReflectPending(context.Background(), "repo:fleet", true)
	if err != nil || len(reps) != 1 || reps[0].NodesCreated != 1 {
		t.Fatalf("ReflectPending failed: %+v err=%v", reps, err)
	}
	if len(graduated) != 1 || graduated[0].Slug != "graph-ui" {
		t.Fatalf("expected wiki graduation callback, got %+v", graduated)
	}
	// Verify observation is marked reflected.
	unref := true
	rem, _ := st.ListObservations(ObservationFilter{Scope: "repo:fleet", Unreflected: &unref})
	if len(rem) != 0 {
		t.Fatalf("expected 0 unreflected observations left, got %d", len(rem))
	}
}

func TestRevertAndHarvestHelper(t *testing.T) {
	st := openTestStore(t)
	_, _ = st.Upsert(UpsertParams{Scope: "global", Key: "style", Kind: "preference", Summary: "v1", Body: "Original rule"})
	_, _ = st.Upsert(UpsertParams{Scope: "global", Key: "style", Kind: "preference", Summary: "v2", Body: "Changed rule"})

	reverted, err := st.Revert("global", "style", 1, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if reverted.Body != "Original rule" || reverted.Revision != 3 {
		t.Fatalf("unexpected revert result: %+v", reverted)
	}

	// Ensure legacy curator.json auto-migrates to reflector.json.
	dir := t.TempDir()
	curPath := filepath.Join(dir, "curator.json")
	_ = os.WriteFile(curPath, []byte(`{"enabled":true,"provider":"ollama","base_url":"http://127.0.0.1:11434/v1","model":"qwen3:8b"}`), 0o600)
	ref := NewReflector(st, filepath.Join(dir, "reflector.json"))
	if !ref.Config().Enabled || ref.Config().ReflectTokenThreshold != DefaultReflectTokenThreshold {
		t.Fatalf("expected auto-migration from curator.json, got %+v", ref.Config())
	}
}
