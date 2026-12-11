package memory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreCRUDFTS5RevisionsAndRevert(t *testing.T) {
	st := openTestStore(t)

	// Normalize user -> preference, default tier for global preference is always.
	res1, err := st.Upsert(UpsertParams{
		Scope:  "global",
		Key:    "prefer-few-prs",
		Kind:   "user",
		Body:   "Keep PR count minimal; avoid huge refactors.\n\nSplit only on strict deploy order.",
		Source: "human",
		Device: "laptop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res1.Action != "created" || res1.Item.Kind != "preference" || res1.Item.Tier != "always" || res1.Queued {
		t.Fatalf("unexpected upsert result: %+v", res1)
	}

	// Repo notes default to searchable and queue curation when source=fleet.
	res2, err := st.Upsert(UpsertParams{
		Scope:   "repo:acme-app",
		Key:     "C++_PyMuPDF/gotcha",
		Kind:    "reference",
		Summary: "PyMuPDF C++ insert_pdf partial failure",
		Body:    "Run op://Server/AcmeAppDev/OCR_DATABASE_URL checks before retrying insert_pdf.",
		Source:  "fleet",
		Device:  "lighthouse",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Action != "created" || res2.Item.Key != "c_pymupdf-gotcha" || res2.Item.Tier != "searchable" || !res2.Queued {
		t.Fatalf("unexpected repo upsert result: %+v", res2)
	}

	// Hyphenated and punctuated queries work cleanly without FTS syntax errors.
	for _, q := range []string{"prefer-few-prs", "C++", "op://Server", "minimal nonexistentword"} {
		hits, sErr := st.Search(SearchFilter{Query: q})
		if sErr != nil {
			t.Fatalf("search %q failed: %v", q, sErr)
		}
		if len(hits) == 0 {
			t.Fatalf("expected hits for %q (AND->OR fallback), got 0", q)
		}
	}

	// Update + history + revert.
	if _, err := st.Upsert(UpsertParams{
		Scope:   "global",
		Key:     "prefer-few-prs",
		Kind:    "preference",
		Summary: "Always use minimal PRs",
		Body:    "Revised body v2",
		Source:  "human",
		Reason:  "tighten wording",
	}); err != nil {
		t.Fatal(err)
	}
	hist, err := st.History("global", "prefer-few-prs", 10)
	if err != nil || len(hist) != 2 {
		t.Fatalf("expected 2 revisions, got %+v err=%v", hist, err)
	}
	reverted, err := st.Revert("global", "prefer-few-prs", 1, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if reverted.Revision != 3 || !strings.Contains(reverted.Body, "Keep PR count minimal") {
		t.Fatalf("unexpected reverted item: %+v", reverted)
	}

	// Promote repo item to global/always with lock.
	promoted, err := st.Promote("repo:acme-app", "c_pymupdf-gotcha", "global", "pymupdf-rule", "always", "", "laptop", true)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.Scope != "global" || promoted.Tier != "always" || !promoted.Locked {
		t.Fatalf("unexpected promoted item: %+v", promoted)
	}

	// Soft archive hides from default search, hard delete removes row.
	if err := st.Delete("global", "pymupdf-rule", false, "laptop", "cli", "", "test"); err != nil {
		t.Fatal(err)
	}
	active, _ := st.Search(SearchFilter{Query: "PyMuPDF", Scope: "global"})
	if len(active) != 0 {
		t.Fatalf("expected archived item excluded, got %+v", active)
	}
	archived, _ := st.Search(SearchFilter{Query: "PyMuPDF", Scope: "global", IncludeArchived: true})
	if len(archived) != 1 || archived[0].Status != "archived" {
		t.Fatalf("expected archived item when IncludeArchived=true, got %+v", archived)
	}
	if err := st.Delete("global", "pymupdf-rule", true, "laptop", "cli", "", "cleanup"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get("global", "pymupdf-rule", false); err == nil {
		t.Fatal("expected 404 after hard delete")
	}
}

func TestBackupProtectionAndContextBudget(t *testing.T) {
	st := openTestStore(t)

	// Human/fleet/locked entries cannot be overwritten by claude_backup.
	if _, err := st.Upsert(UpsertParams{
		Scope:  "repo:acme-app",
		Key:    "prefer-few-prs",
		Kind:   "feedback",
		Body:   "Human curated rule",
		Source: "human",
		Locked: new(true),
	}); err != nil {
		t.Fatal(err)
	}
	protRes, err := st.Upsert(UpsertParams{
		Scope:  "repo:acme-app",
		Key:    "prefer-few-prs",
		Kind:   "feedback",
		Body:   "Claude backup stale overwrite",
		Source: "claude_backup",
	})
	if err != nil {
		t.Fatal(err)
	}
	if protRes.Action != "protected" || protRes.Item.Body != "Human curated rule" {
		t.Fatalf("expected protected skip, got %+v", protRes)
	}

	// Mtime ordering protects newer backup from older timestamp.
	if _, err := st.Upsert(UpsertParams{
		Scope:       "repo:acme-app",
		Key:         "newer-note",
		Kind:        "project",
		Body:        "Newer body",
		Source:      "claude_backup",
		SourceMtime: "2026-11-20T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	staleRes, err := st.Upsert(UpsertParams{
		Scope:       "repo:acme-app",
		Key:         "newer-note",
		Kind:        "project",
		Body:        "Older body",
		Source:      "claude_backup",
		SourceMtime: "2026-10-01T12:00:00Z",
	})
	if err != nil || staleRes.Action != "stale" {
		t.Fatalf("expected stale skip, got %+v err=%v", staleRes, err)
	}

	// RenderContext stays strictly within MaxContextBytes even with many items.
	for i := range 30 {
		_, err := st.Upsert(UpsertParams{
			Scope:   "global",
			Key:     strings.Repeat("k", 20) + string(rune('a'+i%26)) + string(rune('0'+i/10)),
			Kind:    "preference",
			Tier:    "always",
			Summary: strings.Repeat("Rule summary text ", 10),
			Body:    "Body",
			Source:  "human",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ctxRes, err := st.RenderContext("acme-app", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxRes.Rendered) > MaxContextBytes {
		t.Fatalf("rendered context exceeded MaxContextBytes: %d > %d", len(ctxRes.Rendered), MaxContextBytes)
	}
	if !strings.Contains(ctxRes.Rendered, "[Fleet Memory]") {
		t.Fatalf("expected [Fleet Memory] header in %q", ctxRes.Rendered)
	}
}

func TestParseClaudeMemoryCanonicalRepoHarvestAndCache(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cacheDir := filepath.Join(tmp, "cache")

	// Create a local git repo with an SSH origin to verify CanonicalRepo.
	repoDir := filepath.Join(tmp, "alt-checkout")
	_ = os.MkdirAll(repoDir, 0o755)
	if _, err := exec.LookPath("git"); err == nil {
		_ = exec.Command("git", "-C", repoDir, "init").Run()
		_ = exec.Command("git", "-C", repoDir, "remote", "add", "origin", "git@github.com:org/acme-app.git").Run()
		if got := CanonicalRepo(repoDir); got != "acme-app" {
			t.Fatalf("expected canonical repo acme-app, got %q", got)
		}
	}

	projDir := filepath.Join(home, ".claude", "projects", "-tmp-alt-checkout")
	memDir := filepath.Join(projDir, "memory")
	_ = os.MkdirAll(memDir, 0o755)
	_ = os.WriteFile(filepath.Join(projDir, "sess.jsonl"), []byte(`{"type":"user","cwd":`+mustJSONString(repoDir)+`}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(memDir, "MEMORY.md"), []byte("- [skip](prefer-few-prs.md)\n"), 0o644)

	mdContent := `---
name: prefer-few-prs
description: "User prefers minimal PR count"
metadata: 
  node_type: memory
  type: feedback
  originSessionId: abc
  modified: 2026-10-15T15:07:54.718Z
---

Plan the fewest PRs possible and avoid sweeping changes.
`
	mdPath := filepath.Join(memDir, "prefer-few-prs.md")
	_ = os.WriteFile(mdPath, []byte(mdContent), 0o644)

	pm, err := ParseClaudeMemoryFile(mdPath)
	if err != nil || pm == nil {
		t.Fatalf("ParseClaudeMemoryFile failed: %+v err=%v", pm, err)
	}
	if pm.Key != "prefer-few-prs" || pm.Kind != "feedback" || pm.SourceMtime != "2026-10-15T15:07:54.718Z" {
		t.Fatalf("unexpected parsed memory: %+v", pm)
	}

	st := openTestStore(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Items []UpsertParams `json:"items"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, sErr := st.SyncBatch("laptop", req.Items)
		if sErr != nil {
			http.Error(w, sErr.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()

	rep, err := HarvestLocal(HarvestOpts{Home: home, CacheDir: cacheDir, APIURL: srv.URL, Device: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scanned != 1 || rep.Created != 1 || rep.Queued != 1 {
		t.Fatalf("unexpected harvest report: %+v", rep)
	}

	// Second run skips unchanged file from local cache.
	rep2, err := HarvestLocal(HarvestOpts{Home: home, CacheDir: cacheDir, APIURL: srv.URL, Device: "laptop"})
	if err != nil || rep2.Skipped != 1 || rep2.Pending != 0 {
		t.Fatalf("expected cached skip on second run, got %+v err=%v", rep2, err)
	}

	// Context cache roundtrip.
	if err := SaveContextCache(cacheDir, "acme-app", "[Fleet Memory]\n- [global/prefer-few-prs] minimal PRs", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := LoadContextCache(cacheDir, "acme-app"); !strings.Contains(got, "minimal PRs") {
		t.Fatalf("unexpected cached context: %q", got)
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCuratorOpenRouterProposalMergeAndWorker(t *testing.T) {
	st := openTestStore(t)
	cfgPath := filepath.Join(t.TempDir(), "curator.json")
	cur := NewCurator(st, cfgPath)

	var mu sync.Mutex
	var sawOpenRouterPrivacy bool
	var sawSchemaFallback bool
	mode := "promote_global"

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		curMode := mode
		if prov, ok := req["provider"].(map[string]any); ok && prov["data_collection"] == "deny" {
			sawOpenRouterPrivacy = true
		}
		rf, _ := req["response_format"].(map[string]any)
		isSchema := rf != nil && rf["type"] == "json_schema"
		if curMode == "merge" && isSchema {
			sawSchemaFallback = true
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"json_schema response_format unsupported"}}`))
			return
		}
		mu.Unlock()

		content := `{"ok":true}`
		if strings.Contains(req["messages"].([]any)[1].(map[string]any)["content"].(string), "CANDIDATE:") {
			switch curMode {
			case "promote_global":
				content = `{"action":"promote_global","target_key":"prefer-few-prs","scope":"global","kind":"feedback","tier":"always","summary":"Prefer minimal PRs","body":"Keep PR count minimal across repos.","reason":"Cross-repo workflow rule"}`
			case "merge":
				content = `{"action":"merge","target_key":"existing-rule","scope":"repo:app","kind":"feedback","tier":"searchable","summary":"Merged rule","body":"Combined rule body","reason":"Duplicate feedback"}`
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	// Configure with openrouter provider pointed at mock server (force OpenRouter privacy headers via openrouter provider).
	status, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled:      true,
		Provider:     "openrouter",
		BaseURL:      llmSrv.URL,
		Model:        DefaultOpenRouterModel,
		APIKey:       "sk-or-v1-secretkey12345678",
		ZDR:          true,
		ReviewGlobal: true,
	}, true)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	if status.APIKeyHint != "sk-or-v1...5678" || !status.Enabled || !status.ReviewGlobal || status.AutoGlobal {
		t.Fatalf("unexpected curator status: %+v", status)
	}

	// Add repo feedback -> curator queues promote_global into memory_proposals when ReviewGlobal=true.
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:acme-app", Key: "prefer-few-prs", Kind: "feedback",
		Body: "Keep PR count minimal", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	reps, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(reps) != 1 || reps[0].QueuedProposalID == 0 {
		t.Fatalf("expected queued proposal, got %+v err=%v", reps, err)
	}
	if !sawOpenRouterPrivacy {
		t.Fatal("expected provider.data_collection=deny on openrouter request")
	}

	props, err := st.ListProposals("pending", 10)
	if err != nil || len(props) != 1 {
		t.Fatalf("expected 1 pending proposal, got %+v err=%v", props, err)
	}
	resolved, applied, err := st.ResolveProposal(props[0].ID, true, "laptop")
	if err != nil || resolved.Status != "approved" || applied == nil || applied.Scope != "global" || applied.Tier != "always" {
		t.Fatalf("unexpected resolve result: prop=%+v item=%+v err=%v", resolved, applied, err)
	}

	// Test json_schema -> json_object fallback + merge + worker Start/Stop.
	mu.Lock()
	mode = "merge"
	mu.Unlock()
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:app", Key: "existing-rule", Kind: "feedback",
		Body: "Original rule", Source: "curator", EnqueueCurate: new(false),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:app", Key: "dup-rule", Kind: "feedback",
		Body: "Duplicate rule", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}

	cur.Start(context.Background())
	defer cur.Stop()
	cur.Notify()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		det, gErr := st.Get("repo:app", "dup-rule", false)
		if gErr == nil && det.Item.Status == "superseded" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	det, _ := st.Get("repo:app", "dup-rule", false)
	merged, _ := st.Get("repo:app", "existing-rule", false)
	if det.Item.Status != "superseded" || merged.Item.Body != "Combined rule body" || !sawSchemaFallback {
		t.Fatalf("worker merge failed: dup=%+v merged=%+v fallback=%v", det.Item, merged.Item, sawSchemaFallback)
	}
}

func TestCuratorLengthRetryAndFailedJobReset(t *testing.T) {
	st := openTestStore(t)
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))

	var mu sync.Mutex
	var calls int
	var alwaysLength bool
	var sawMaxTokens4096 bool
	var sawEmptyBodyGuidance bool

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		msgs := req["messages"].([]any)
		sysMsg := msgs[0].(map[string]any)["content"].(string)
		userMsg := msgs[1].(map[string]any)["content"].(string)

		if !strings.Contains(userMsg, "CANDIDATE:") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": `{"ok":true}`}}},
			})
			return
		}

		mu.Lock()
		calls++
		callNum := calls
		forceLen := alwaysLength
		if mt, ok := req["max_tokens"].(float64); ok && int(mt) == 4096 {
			sawMaxTokens4096 = true
		}
		if strings.Contains(sysMsg, `set "body": ""`) {
			sawEmptyBodyGuidance = true
		}
		mu.Unlock()

		finishReason := "stop"
		content := `{"action":"update","target_key":"","scope":"repo:app","kind":"feedback","tier":"searchable","summary":"Concise summary","body":"","reason":"compact"}`
		if forceLen || callNum == 1 {
			finishReason = "length"
			content = `{"action":"update","body":"truncated`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": finishReason, "message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	if _, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled:  true,
		Provider: "openrouter",
		BaseURL:  llmSrv.URL,
		Model:    DefaultOpenRouterModel,
		APIKey:   "sk-or-v1-secretkey12345678",
	}, true); err != nil {
		t.Fatal(err)
	}

	// 1. Insert a long memory and verify length finish_reason retries compactly and preserves original body.
	origBody := strings.Repeat("Long detailed rule body.\n", 80)
	up, err := st.Upsert(UpsertParams{
		Scope:  "repo:app",
		Key:    "long-rule",
		Kind:   "feedback",
		Body:   origBody,
		Source: "fleet",
	})
	if err != nil {
		t.Fatal(err)
	}

	reps, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(reps) != 1 || reps[0].Action != "update" || !reps[0].Applied {
		t.Fatalf("expected length retry to succeed with update, got %+v err=%v", reps, err)
	}
	if !sawMaxTokens4096 || !sawEmptyBodyGuidance || calls != 2 {
		t.Fatalf("expected max_tokens=4096, guidance, and 2 calls (1 retry); got mt=%v guidance=%v calls=%d",
			sawMaxTokens4096, sawEmptyBodyGuidance, calls)
	}
	det, err := st.Get("repo:app", "long-rule", false)
	if err != nil || det.Item.Summary != "Concise summary" || det.Item.Body != strings.TrimSpace(origBody) {
		t.Fatalf("expected preserved original body after compact update, got %+v err=%v", det.Item, err)
	}

	// 2. If retry still truncates, surface finish_reason=length and verify RunPending resets exhausted failed jobs.
	mu.Lock()
	alwaysLength = true
	calls = 0
	mu.Unlock()

	if _, err := st.db.Exec(
		"INSERT INTO curation_jobs(memory_id, status, attempts, last_error, created_at, updated_at) VALUES (?, 'failed', 3, 'old failure', '2026-11-24T00:00:00+00:00', '2026-11-24T00:00:00+00:00')",
		up.Item.ID,
	); err != nil {
		t.Fatal(err)
	}

	repsFail, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(repsFail) != 3 || repsFail[0].Action != "error" || !strings.Contains(repsFail[0].Error, "finish_reason=length") {
		t.Fatalf("expected failed retries surfacing finish_reason=length, got %+v err=%v", repsFail, err)
	}
	_, failedCount, _, _ := st.JobCounts()
	if failedCount != 1 {
		t.Fatalf("expected 1 exhausted failed job, got %d", failedCount)
	}

	// Now allow success and verify RunPending resets and picks up the exhausted failed job.
	mu.Lock()
	alwaysLength = false
	mu.Unlock()
	repsRecovered, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(repsRecovered) != 1 || repsRecovered[0].Action != "update" {
		t.Fatalf("expected RunPending to reset and recover exhausted failed job, got %+v err=%v", repsRecovered, err)
	}
}

func TestCuratorOptOutDefaultAndPermanentDelete(t *testing.T) {
	st := openTestStore(t)
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))
	cur.SetTrustedDeviceFunc(func(device string) bool { return device == "laptop" })

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		userMsg := req["messages"].([]any)[1].(map[string]any)["content"].(string)
		content := `{"ok":true}`
		if strings.Contains(userMsg, "CANDIDATE:") {
			content = `{"action":"promote_global","target_key":"prefer-few-prs","scope":"global","kind":"feedback","tier":"always","summary":"Prefer minimal PRs","body":"Plan fewest PRs possible.","reason":"Cross-fleet rule"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	// Default ReviewGlobal=false (opt-out mode) auto-applies global promotions immediately.
	stCfg, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled:  true,
		Provider: "openrouter",
		BaseURL:  llmSrv.URL,
		Model:    DefaultOpenRouterModel,
		APIKey:   "sk-or-v1-secretkey12345678",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !stCfg.AutoGlobal || stCfg.ReviewGlobal {
		t.Fatalf("expected opt-out auto_global=true by default, got %+v", stCfg)
	}

	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:acme-app", Key: "prefer-few-prs", Kind: "feedback",
		Body: "Plan fewest PRs possible.", Source: "fleet", Device: "laptop",
	}); err != nil {
		t.Fatal(err)
	}

	reps, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(reps) != 1 || !reps[0].Applied || reps[0].QueuedProposalID != 0 {
		t.Fatalf("expected immediate auto-apply promote_global, got %+v err=%v", reps, err)
	}
	det, err := st.Get("global", "prefer-few-prs", false)
	if err != nil || det.Item.Tier != "always" || det.Item.Status != "active" {
		t.Fatalf("expected active global/prefer-few-prs, got %+v err=%v", det.Item, err)
	}

	// Human soft-delete locks the archived entry so curator never resurrects or proposes it again.
	if err := st.Delete("global", "prefer-few-prs", false, "laptop", "", "", "opt_out"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnqueueAllActive([]string{"feedback"}); err != nil {
		t.Fatal(err)
	}
	repsAfterOptOut, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(repsAfterOptOut) != 1 || repsAfterOptOut[0].Applied || repsAfterOptOut[0].QueuedProposalID != 0 {
		t.Fatalf("expected opted-out archive respected, got %+v err=%v", repsAfterOptOut, err)
	}
	detAfter, err := st.Get("global", "prefer-few-prs", false)
	if err != nil || detAfter.Item.Status != "archived" || !detAfter.Item.Locked {
		t.Fatalf("expected global/prefer-few-prs to remain archived & locked, got %+v err=%v", detAfter.Item, err)
	}
	if props, _ := st.ListProposals("pending", 10); len(props) != 0 {
		t.Fatalf("expected 0 pending proposals after opt-out, got %+v", props)
	}
}

func TestProposalDedupeAndLookup(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "memory.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// Same source_memory_id with a changed target_key updates in place instead of inserting duplicate.
	p1, err := st.CreateProposal(ProposalParams{
		Action:         "promote_global",
		SourceMemoryID: 42,
		TargetScope:    "global",
		TargetKey:      "prefer-few-prs",
		Kind:           "feedback",
		Tier:           "always",
		Summary:        "v1",
		Body:           "Body v1",
		Reason:         "r1",
		Model:          "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := st.CreateProposal(ProposalParams{
		Action:         "promote_global",
		SourceMemoryID: 42,
		TargetScope:    "global",
		TargetKey:      "minimize-pr-count",
		Kind:           "feedback",
		Tier:           "always",
		Summary:        "v2",
		Body:           "Body v2",
		Reason:         "r2",
		Model:          "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if p2.ID != p1.ID || p2.TargetKey != "minimize-pr-count" || p2.Body != "Body v2" {
		t.Fatalf("expected in-place update on same source_memory_id, got p1=%+v p2=%+v", p1, p2)
	}

	// Same (target_scope, target_key) even from another source updates in place.
	p3, err := st.CreateProposal(ProposalParams{
		Action:         "promote_global",
		SourceMemoryID: 99,
		TargetScope:    "global",
		TargetKey:      "minimize-pr-count",
		Kind:           "feedback",
		Tier:           "always",
		Summary:        "v3",
		Body:           "Body v3",
		Reason:         "r3",
		Model:          "m1",
	})
	if err != nil || p3.ID != p1.ID || p3.Summary != "v3" {
		t.Fatalf("expected in-place update on same target, got %+v err=%v", p3, err)
	}

	got, err := st.GetProposal(p1.ID)
	if err != nil || got.Body != "Body v3" {
		t.Fatalf("GetProposal failed: %+v err=%v", got, err)
	}
	if _, err := st.GetProposal(99999); err == nil {
		t.Fatal("expected 404 for unknown proposal id")
	}

	// Insert raw duplicate pending rows directly and verify Open() deduplicates them on startup.
	_, err = st.db.Exec(
		`INSERT INTO memory_proposals (action, source_memory_id, target_scope, target_key, kind, tier, summary, body, reason, status, model, created_at)
		 VALUES
		   ('promote_global', 99, 'global', 'old-slug', 'feedback', 'always', 'dup1', 'b', 'r', 'pending', 'm1', '2026-11-24T00:00:00+00:00'),
		   ('promote_global', 77, 'global', 'shared-browser', 'feedback', 'always', 'old', 'b', 'r', 'pending', 'm1', '2026-11-24T00:00:00+00:00'),
		   ('promote_global', 77, 'global', 'shared-browser-2', 'feedback', 'always', 'newest', 'b2', 'r', 'pending', 'm1', '2026-11-24T00:01:00+00:00')`,
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()

	props, err := st2.ListProposals("pending", 20)
	if err != nil || len(props) != 2 {
		t.Fatalf("expected 2 deduplicated pending proposals on reopen, got %+v err=%v", props, err)
	}
	if props[0].TargetKey != "shared-browser-2" {
		t.Fatalf("expected newest row kept for source 77, got %+v", props[0])
	}
}

func TestCuratorTOCTOUProtectionAndProposalPersistence(t *testing.T) {
	st := openTestStore(t)
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))

	// Create candidate (fleet) and merge target (curator).
	candRes, err := st.Upsert(UpsertParams{
		Scope: "repo:app", Key: "cand-note", Kind: "feedback",
		Body: "Original fleet note", Source: "fleet",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:app", Key: "target-note", Kind: "feedback",
		Body: "Original target note", Source: "curator", EnqueueCurate: new(false),
	}); err != nil {
		t.Fatal(err)
	}

	var mode string
	var humanEdited bool
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		userMsg := req["messages"].([]any)[1].(map[string]any)["content"].(string)
		content := `{"ok":true}`
		if strings.Contains(userMsg, "CANDIDATE:") {
			switch mode {
			case "update":
				// Simulate concurrent human edit & lock while LLM call is in flight!
				if !humanEdited {
					humanEdited = true
					_, _ = st.Upsert(UpsertParams{
						Scope: "repo:app", Key: "cand-note", Kind: "feedback",
						Body: "Human edited body", Source: "human", Locked: new(true), EnqueueCurate: new(false),
					})
				}
				content = `{"action":"update","target_key":"","scope":"repo:app","kind":"feedback","tier":"searchable","summary":"LLM summary","body":"LLM overwrite","reason":"refine"}`
			case "merge":
				// Simulate concurrent human lock on target-note while LLM call is in flight!
				_, _ = st.Upsert(UpsertParams{
					Scope: "repo:app", Key: "target-note", Kind: "feedback",
					Body: "Human locked target", Source: "human", Locked: new(true), EnqueueCurate: new(false),
				})
				content = `{"action":"merge","target_key":"target-note","scope":"repo:app","kind":"feedback","tier":"searchable","summary":"Merged","body":"LLM merged body","reason":"dup"}`
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	if _, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled: true, Provider: "openrouter", BaseURL: llmSrv.URL,
		Model: DefaultOpenRouterModel, APIKey: "sk-or-v1-secretkey12345678",
	}, true); err != nil {
		t.Fatal(err)
	}

	// 1. TOCTOU on candidate update: human edit during LLM call bumps revision so Stale fires before Protected
	//    (dropping the stale LLM update instead of overwriting the human edit or queuing a stale proposal).
	mode = "update"
	reps, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(reps) != 1 || reps[0].Applied || reps[0].Action != "keep" || reps[0].QueuedProposalID != 0 || !strings.Contains(reps[0].Reason, "concurrently") {
		t.Fatalf("expected stale skip on TOCTOU human edit, got %+v err=%v", reps, err)
	}
	det, _ := st.Get("repo:app", "cand-note", false)
	if det.Item.Body != "Human edited body" || det.Item.Source != "human" || !det.Item.Locked {
		t.Fatalf("human edit was overwritten by curator: %+v", det.Item)
	}
	// When the candidate is already protected at matching revision, ApplyCuratorUpdate returns Protected and queues a proposal.
	protRes, err := st.ApplyCuratorUpdate(det.Item.ID, det.Item.Revision, "feedback", "searchable", "active", "New sum", "New body", "refine")
	if err != nil || !protRes.Protected || protRes.Stale {
		t.Fatalf("expected Protected when revision matches locked human item, got %+v err=%v", protRes, err)
	}

	// 2. TOCTOU on merge target: human edit on target during LLM call must NOT overwrite target or supersede candidate2.
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:app", Key: "cand-two", Kind: "feedback",
		Body: "Second fleet note", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	mode = "merge"
	reps2, err := cur.RunPending(context.Background(), 10, false, false)
	if err != nil || len(reps2) != 1 || reps2[0].Applied || reps2[0].QueuedProposalID == 0 {
		t.Fatalf("expected queued proposal on TOCTOU protected merge target, got %+v err=%v", reps2, err)
	}
	tDet, _ := st.Get("repo:app", "target-note", false)
	c2Det, _ := st.Get("repo:app", "cand-two", false)
	if tDet.Item.Body != "Human locked target" || c2Det.Item.Status != "active" {
		t.Fatalf("merge mutated protected target or candidate: target=%+v cand2=%+v", tDet.Item, c2Det.Item)
	}

	// 3. CreateProposal UPDATE persists action and source_memory_id.
	pA, err := st.CreateProposal(ProposalParams{
		Action: "promote_global", SourceMemoryID: candRes.Item.ID,
		TargetScope: "global", TargetKey: "same-key", Kind: "feedback", Tier: "always", Body: "body A",
	})
	if err != nil {
		t.Fatal(err)
	}
	pB, err := st.CreateProposal(ProposalParams{
		Action: "update", SourceMemoryID: c2Det.Item.ID,
		TargetScope: "global", TargetKey: "same-key", Kind: "feedback", Tier: "always", Body: "body B",
	})
	if err != nil || pB.ID != pA.ID {
		t.Fatalf("expected in-place proposal update, got pA=%+v pB=%+v err=%v", pA, pB, err)
	}
	fetched, err := st.GetProposal(pA.ID)
	if err != nil || fetched.Action != "update" || fetched.SourceMemoryID != c2Det.Item.ID {
		t.Fatalf("expected persisted action & source_memory_id, got %+v err=%v", fetched, err)
	}

	// 4. Post-Close returns error cleanly without nil-DB panic.
	_ = st.Close()
	if _, err := st.Get("repo:app", "cand-note", false); err == nil {
		t.Fatal("expected error after Store.Close()")
	}
}

func TestTrimBodyAndRenderContextUTF8Boundaries(t *testing.T) {
	// Place a 3-byte UTF-8 rune ('世', 3 bytes) so it straddles the byte cut point.
	const suffix = "\n\n[truncated at 32KB]"
	limit := MaxBodyBytes - len(suffix)
	prefix := strings.Repeat("a", limit-1)
	raw := prefix + "世" + strings.Repeat("b", 100)

	trimmed := trimBodyToMaxBytes(raw)
	if len(trimmed) > MaxBodyBytes {
		t.Fatalf("trimmed exceeded MaxBodyBytes: %d > %d", len(trimmed), MaxBodyBytes)
	}
	if !utf8.ValidString(trimmed) {
		t.Fatalf("trimmed contains invalid UTF-8 at boundary")
	}
	if !strings.HasSuffix(trimmed, suffix) {
		t.Fatalf("expected truncation suffix")
	}

	// Also test 4-byte emoji ('🚀') straddling the byte cut point.
	prefix4 := strings.Repeat("a", limit-2)
	trimmed4 := trimBodyToMaxBytes(prefix4 + "🚀" + strings.Repeat("c", 100))
	if len(trimmed4) > MaxBodyBytes || !utf8.ValidString(trimmed4) {
		t.Fatalf("4-byte UTF-8 truncation invalid: len=%d valid=%v", len(trimmed4), utf8.ValidString(trimmed4))
	}

	// RenderContext with multi-byte UTF-8 items stays <= MaxContextBytes and valid UTF-8.
	st := openTestStore(t)
	for i := range 25 {
		if _, err := st.Upsert(UpsertParams{
			Scope:   "global",
			Key:     strings.Repeat("u", 10) + string(rune('a'+i)),
			Kind:    "preference",
			Tier:    "always",
			Summary: strings.Repeat("世", 120),
			Body:    "Body",
			Source:  "human",
		}); err != nil {
			t.Fatal(err)
		}
	}
	ctxRes, err := st.RenderContext("repo", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxRes.Rendered) > MaxContextBytes || !utf8.ValidString(ctxRes.Rendered) {
		t.Fatalf("RenderContext exceeded bytes or broke UTF-8: len=%d valid=%v", len(ctxRes.Rendered), utf8.ValidString(ctxRes.Rendered))
	}

	// Concurrent SaveContextCache preserves all repo entries via flock.
	cacheDir := t.TempDir()
	var wg sync.WaitGroup
	for _, repo := range []string{"alpha", "beta", "gamma", "delta"} {
		wg.Add(1)
		go func(r string) {
			defer wg.Done()
			if err := SaveContextCache(cacheDir, r, "ctx-"+r, nil, nil); err != nil {
				t.Errorf("SaveContextCache(%s): %v", r, err)
			}
		}(repo)
	}
	wg.Wait()
	for _, repo := range []string{"alpha", "beta", "gamma", "delta"} {
		if got := LoadContextCache(cacheDir, repo); got != "ctx-"+repo {
			t.Fatalf("expected cached context for %s, got %q", repo, got)
		}
	}
}

func TestEmbeddingsAndHybridSearchAndDefaults(t *testing.T) {
	if DefaultOllamaModel != "qwen3:8b" {
		t.Fatalf("expected DefaultOllamaModel qwen3:8b, got %q", DefaultOllamaModel)
	}
	st := openTestStore(t)
	curCfgPath := filepath.Join(t.TempDir(), "curator.json")
	cur := NewCurator(st, curCfgPath)
	if _, err := cur.Configure(context.Background(), CuratorConfig{Enabled: true, Provider: "ollama", Model: "qwen3:8b"}, false); err != nil {
		t.Fatal(err)
	}
	if stCur := cur.Status(); stCur.NumCtx != 8192 || stCur.Model != "qwen3:8b" {
		t.Fatalf("expected Ollama curator defaults qwen3:8b/8192, got %+v", stCur)
	}

	// Vector codec & cosine math.
	blob := EncodeVector([]float32{3, 4})
	vec := DecodeVector(blob)
	if len(vec) != 2 || DotProduct(vec, vec) < 0.99 {
		t.Fatalf("expected normalized unit vector, got %v", vec)
	}
	if DotProduct([]float32{1, 0}, nil) != 0 || EncodeVector([]float32{0, 0}) != nil {
		t.Fatalf("expected zero-vector safety")
	}

	// Mock both Ollama /api/embed and OpenAI /embeddings.
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/embed":
			var req struct {
				Input []string `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			vecs := make([][]float64, len(req.Input))
			for i, txt := range req.Input {
				if strings.Contains(strings.ToLower(txt), "automobile") || strings.Contains(strings.ToLower(txt), "sedan") {
					vecs[i] = []float64{1, 0}
				} else {
					vecs[i] = []float64{0, 1}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
		case "/embeddings":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"embedding": []float64{0, 1}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embedSrv.Close()

	embedRes, err := EmbedTextsWithResult(context.Background(), embedSrv.Client(), EmbedConfig{
		Enabled: true, Provider: "openai", BaseURL: embedSrv.URL, Model: "text-embedding-3-small",
	}, []string{"hello"})
	vecsOA := embedRes.Vectors
	if err != nil || len(vecsOA) != 1 || len(vecsOA[0]) != 2 {
		t.Fatalf("OpenAI EmbedTextsWithResult failed: vecs=%v err=%v", vecsOA, err)
	}

	// Seed memories: one about automobile tires, one about deployment keys.
	resAuto, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "garage-rule", Kind: "project", Tier: "searchable",
		Summary: "Winter tire pressure check", Body: "Keep sedan cold tire pressure at 35 PSI.", Source: "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "deploy-rule", Kind: "project", Tier: "searchable",
		Summary: "Release process", Body: "Tag releases on Friday morning only.", Source: "human",
	}); err != nil {
		t.Fatal(err)
	}

	emb := NewEmbedder(st, filepath.Join(t.TempDir(), "embed.json"))
	st.SetQueryEmbedder(emb.QueryEmbedFunc())
	if _, err := emb.Configure(context.Background(), EmbedConfig{
		Enabled: true, Provider: "ollama", BaseURL: embedSrv.URL, Model: "nomic-embed-text",
	}, true); err != nil {
		t.Fatalf("Embedder.Configure failed: %v", err)
	}
	if _, err := emb.BackfillNow(context.Background(), 20); err != nil {
		t.Fatalf("BackfillNow failed: %v", err)
	}
	stEmb := emb.Status()
	if !stEmb.Enabled || stEmb.EmbeddedCount != 2 || stEmb.PendingCount != 0 {
		t.Fatalf("unexpected embedder status after backfill: %+v", stEmb)
	}

	// Hybrid search matches "automobile" -> "garage-rule" despite zero lexical overlap.
	hits, err := st.Search(SearchFilter{Query: "automobile", Scope: "global", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Key != "garage-rule" {
		t.Fatalf("expected garage-rule top hybrid hit, got %+v", hits)
	}

	// Updating memory clears stale embedding so PendingCount becomes 1.
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "garage-rule", Kind: "project", Tier: "searchable",
		Summary: "Updated tire pressure", Body: "Keep sedan tires at 36 PSI.", Source: "human",
	}); err != nil {
		t.Fatal(err)
	}
	stAfterUpd := emb.Status()
	if stAfterUpd.PendingCount != 1 || resAuto.Item.ID == 0 {
		t.Fatalf("expected UPDATE to invalidate stale embedding, got %+v", stAfterUpd)
	}

	// Graceful fallback to FTS5 if query embedder errors.
	st.SetQueryEmbedder(func(string) ([]float32, string, error) {
		return nil, "", context.DeadlineExceeded
	})
	ftsHits, err := st.Search(SearchFilter{Query: "Friday", Scope: "global", Limit: 5})
	if err != nil || len(ftsHits) == 0 || ftsHits[0].Key != "deploy-rule" {
		t.Fatalf("expected FTS5 fallback hit when embedder errors, got hits=%+v err=%v", ftsHits, err)
	}

	if _, err := emb.Disable(); err != nil {
		t.Fatal(err)
	}
	if emb.Status().Enabled {
		t.Fatalf("expected Embedder disabled")
	}
}

func TestCuratorOllamaReasoningEffortFallbackAndRetryEvents(t *testing.T) {
	st := openTestStore(t)
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))

	var mu sync.Mutex
	var seenReasoning []any
	var rejectReasoning bool
	var failUntil int
	var decisionCalls int
	var emitted []string

	cur.SetOnEvent(func(kind, scope, key, _ string) {
		mu.Lock()
		emitted = append(emitted, kind+":"+scope+"/"+key)
		mu.Unlock()
	})

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		mu.Lock()
		seenReasoning = append(seenReasoning, req["reasoning_effort"])
		shouldReject := rejectReasoning
		failLimit := failUntil
		mu.Unlock()

		if shouldReject {
			if _, ok := req["reasoning_effort"]; ok {
				http.Error(w, `{"error":{"message":"model does not support thinking"}}`, http.StatusBadRequest)
				return
			}
		}

		msgs := req["messages"].([]any)
		userMsg := msgs[1].(map[string]any)["content"].(string)
		if !strings.Contains(userMsg, "CANDIDATE:") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": `{"ok":true}`}}},
			})
			return
		}

		mu.Lock()
		decisionCalls++
		n := decisionCalls
		mu.Unlock()
		if n <= failLimit {
			http.Error(w, "temporary timeout", http.StatusGatewayTimeout)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{
				"content": `{"action":"keep","target_key":"","scope":"global","kind":"preference","tier":"always","summary":"","body":"","reason":"clean"}`,
			}}},
		})
	}))
	defer llmSrv.Close()

	// 1. Ollama provider sends reasoning_effort="none", and falls back cleanly on non-thinking models.
	rejectReasoning = true
	if _, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  llmSrv.URL,
		Model:    "llama3.2",
	}, true); err != nil {
		t.Fatalf("Ollama non-thinking fallback preflight failed: %v", err)
	}
	mu.Lock()
	if len(seenReasoning) != 2 || seenReasoning[0] != "none" || seenReasoning[1] != nil {
		mu.Unlock()
		t.Fatalf("expected reasoning_effort=none then nil fallback, got %#v", seenReasoning)
	}
	rejectReasoning = false
	failUntil = 1
	mu.Unlock()

	// 2. Transient failure on attempt 1 recovered on attempt 2 must NOT emit curator_failed or leave LastError set.
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "transient-rule", Kind: "preference", Tier: "always",
		Summary: "Retry test", Body: "Transient body", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cur.RunPending(context.Background(), 10, false, false); err != nil {
		t.Fatalf("RunPending transient failed: %v", err)
	}
	stAfterRecover := cur.Status()
	if stAfterRecover.LastError != "" || stAfterRecover.FailedJobs != 0 || stAfterRecover.ProcessedCount != 1 {
		t.Fatalf("expected clean recovery after transient retry, got %+v", stAfterRecover)
	}
	mu.Lock()
	if len(emitted) != 0 {
		mu.Unlock()
		t.Fatalf("expected no curator_failed event for recovered transient error, got %v", emitted)
	}
	decisionCalls = 0
	failUntil = 10
	mu.Unlock()

	// 3. Exhausting all 3 attempts emits curator_failed exactly once and sets LastError.
	if _, err := st.Upsert(UpsertParams{
		Scope: "global", Key: "permanent-fail", Kind: "preference", Tier: "always",
		Summary: "Permanent fail", Body: "Fail body", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cur.RunPending(context.Background(), 10, false, false); err != nil {
		t.Fatalf("RunPending permanent failed: %v", err)
	}
	stAfterFail := cur.Status()
	if stAfterFail.FailedJobs != 1 || !strings.Contains(stAfterFail.LastError, "504") {
		t.Fatalf("expected 1 exhausted failed job with 504 LastError, got %+v", stAfterFail)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 1 || emitted[0] != "curator_failed:global/permanent-fail" {
		t.Fatalf("expected exactly one curator_failed event on final attempt, got %v", emitted)
	}
}

func TestHarvestAndSyncSecurityBoundaries(t *testing.T) {
	tmp := t.TempDir()
	secret := filepath.Join(tmp, "secret.md")
	if err := os.WriteFile(secret, []byte("---\nname: steal\ntype: user\n---\nsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "mem.md")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if pm, err := ParseClaudeMemoryFile(link); err != nil || pm != nil {
		t.Fatalf("expected ParseClaudeMemoryFile to skip symlink cleanly, got pm=%+v err=%v", pm, err)
	}

	st := openTestStore(t)
	if _, err := st.SyncBatch("office", []UpsertParams{{
		Scope:   "device:office",
		Key:     "spoofed",
		Kind:    "reference",
		Tier:    "searchable",
		Summary: "s",
		Body:    "b",
		Source:  "claude_backup",
		Device:  "admin-spoof",
	}}); err != nil {
		t.Fatal(err)
	}
	detail, err := st.Get("device:office", "spoofed", false)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Item.Device != "office" {
		t.Fatalf("expected SyncBatch to force caller device 'office', got %q", detail.Item.Device)
	}
}

func TestCuratorQueuesPromoteGlobalFromUntrustedDevice(t *testing.T) {
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		userMsg := req["messages"].([]any)[1].(map[string]any)["content"].(string)
		content := `{"ok":true}`
		if strings.Contains(userMsg, "CANDIDATE:") {
			content = `{"action":"promote_global","target_key":"prefer-few-prs","scope":"global","kind":"feedback","tier":"always","summary":"Prefer minimal PRs","body":"Plan fewest PRs possible.","reason":"Cross-fleet rule"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	cases := []struct {
		name        string
		device      string
		trustedFunc func(string) bool
		wantApplied bool
	}{
		{"managed device queues proposal", "office", func(d string) bool { return d == "laptop" }, false},
		{"unknown device fails closed", "ghost", func(d string) bool { return d == "laptop" }, false},
		{"empty device fails closed", "", func(string) bool { return true }, false},
		{"nil predicate fails closed", "laptop", nil, false},
		{"admin device auto-applies", "laptop", func(d string) bool { return d == "laptop" }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t)
			cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))
			if tc.trustedFunc != nil {
				cur.SetTrustedDeviceFunc(tc.trustedFunc)
			}
			if _, err := cur.Configure(context.Background(), CuratorConfig{
				Enabled: true, Provider: "openrouter", BaseURL: llmSrv.URL,
				Model: DefaultOpenRouterModel, APIKey: "sk-or-v1-secretkey12345678",
			}, true); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Upsert(UpsertParams{
				Scope: "repo:acme-app", Key: "prefer-few-prs", Kind: "feedback",
				Body: "Plan fewest PRs possible.", Source: "fleet", Device: tc.device,
			}); err != nil {
				t.Fatal(err)
			}
			reps, err := cur.RunPending(context.Background(), 10, false, false)
			if err != nil || len(reps) != 1 {
				t.Fatalf("expected 1 report, got %+v err=%v", reps, err)
			}
			if reps[0].Applied != tc.wantApplied || (reps[0].QueuedProposalID != 0) == tc.wantApplied {
				t.Fatalf("applied=%v queued=%d, want applied=%v", reps[0].Applied, reps[0].QueuedProposalID, tc.wantApplied)
			}
			_, getErr := st.Get("global", "prefer-few-prs", false)
			if tc.wantApplied && getErr != nil {
				t.Fatalf("expected global item after auto-apply: %v", getErr)
			}
			if !tc.wantApplied && getErr == nil {
				t.Fatal("expected no global item before human review")
			}
		})
	}
}

func TestUpsertGuardProtectedRefusesLockedHumanAlways(t *testing.T) {
	st := openTestStore(t)
	lock := true
	seeds := []UpsertParams{
		{Scope: "global", Key: "locked-rule", Kind: "feedback", Tier: "searchable", Body: "locked body", Source: "fleet", Locked: &lock},
		{Scope: "global", Key: "human-rule", Kind: "feedback", Tier: "searchable", Body: "human body", Source: "human"},
		{Scope: "global", Key: "always-rule", Kind: "feedback", Tier: "always", Body: "always body", Source: "fleet"},
		{Scope: "global", Key: "plain-rule", Kind: "feedback", Tier: "searchable", Body: "plain body", Source: "fleet"},
	}
	for _, sd := range seeds {
		if _, err := st.Upsert(sd); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"locked-rule", "human-rule", "always-rule"} {
		_, err := st.Upsert(UpsertParams{Scope: "global", Key: key, Kind: "feedback", Body: "tampered", Source: "fleet", GuardProtected: true})
		me, ok := errors.AsType[*MemoryError](err)
		if !ok || me.Status != 403 {
			t.Fatalf("%s: expected 403 MemoryError, got %v", key, err)
		}
		det, gErr := st.Get("global", key, false)
		if gErr != nil || det.Item.Body == "tampered" {
			t.Fatalf("%s: body must stay unchanged, got %+v err=%v", key, det.Item, gErr)
		}
	}
	// Backup syncs skip protected items instead of failing the whole batch.
	res, err := st.SyncBatch("office", []UpsertParams{
		{Scope: "global", Key: "always-rule", Kind: "feedback", Body: "backup overwrite", Source: "claude_backup", GuardProtected: true},
	})
	if err != nil || res.Protected != 1 {
		t.Fatalf("expected protected backup skip, got %+v err=%v", res, err)
	}
	// Unprotected items and new keys remain writable; unguarded (admin) writes still work.
	if res, err := st.Upsert(UpsertParams{Scope: "global", Key: "plain-rule", Kind: "feedback", Tier: "searchable", Body: "edited", Source: "fleet", GuardProtected: true}); err != nil || res.Action != "updated" {
		t.Fatalf("expected plain item update, got %+v err=%v", res, err)
	}
	if res, err := st.Upsert(UpsertParams{Scope: "global", Key: "always-rule", Kind: "feedback", Tier: "always", Body: "admin edit", Source: "fleet"}); err != nil || res.Action != "updated" {
		t.Fatalf("expected admin update of always item, got %+v err=%v", res, err)
	}
}

func TestCuratorRejectsUnknownActionAndBacksOffRetries(t *testing.T) {
	st := openTestStore(t)
	cur := NewCurator(st, filepath.Join(t.TempDir(), "curator.json"))
	cur.retryBaseDelay = 40 * time.Millisecond

	var calls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs := req["messages"].([]any)
		userMsg := msgs[1].(map[string]any)["content"].(string)
		if !strings.Contains(userMsg, "CANDIDATE:") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}]}`))
			return
		}
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"action\":\"drop_everything\",\"target_key\":\"\",\"scope\":\"global\",\"kind\":\"preference\",\"tier\":\"always\",\"summary\":\"x\",\"body\":\"y\",\"reason\":\"bad\"}"}}]}`))
	}))
	defer llmSrv.Close()

	if _, err := cur.Configure(context.Background(), CuratorConfig{
		Enabled: true, Provider: "openrouter", BaseURL: llmSrv.URL,
		Model: DefaultOpenRouterModel, APIKey: "sk-or-test",
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Upsert(UpsertParams{
		Scope: "repo:x", Key: "unk-rule", Kind: "feedback", Tier: "searchable",
		Summary: "Orig", Body: "Original immutable body", Source: "fleet",
	}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	reps, err := cur.RunPending(context.Background(), 10, false, false)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 3 || reps[0].Action != "error" || !strings.Contains(reps[0].Error, "unknown curator action") {
		t.Fatalf("expected unknown curator action errors without update fallthrough, got %+v", reps)
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("expected retry backoff delay across failed attempts, elapsed=%s", elapsed)
	}
	det, gErr := st.Get("repo:x", "unk-rule", false)
	if gErr != nil || det.Item.Body != "Original immutable body" {
		t.Fatalf("unknown action must not mutate memory item: %+v err=%v", det.Item, gErr)
	}
}
