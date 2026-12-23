package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/memory"
)

type fakeMemoryV2Deps struct {
	FleetDeps
	policy        memory.Policy
	reconciled    []memory.ReconcileWrite
	observations  []memory.ObservationParams
	wikiSynced    []memory.WikiResourceParams
	usageRecorded []memory.UsageParams
	edgesAdded    int
}

func (f *fakeMemoryV2Deps) MemoryAssistantContext(string) (string, error) {
	if !f.policy.Enabled || !f.policy.AgentReadEnabled {
		return "", nil
	}
	return "[Unified Fleet Memory]\n- [assistant/coffee] Black pour-over", nil
}

func (f *fakeMemoryV2Deps) MemoryTriageContext() (map[string]any, error) {
	return map[string]any{"memories": "- [assistant/coffee] Black pour-over"}, nil
}

func (f *fakeMemoryV2Deps) MemoryReconcile(writes []memory.ReconcileWrite) ([]memory.ReconcileItemResult, error) {
	f.reconciled = append(f.reconciled, writes...)
	out := make([]memory.ReconcileItemResult, 0, len(writes))
	for _, w := range writes {
		out = append(out, memory.ReconcileItemResult{Scope: w.Scope, Key: w.Key, Action: "created", Revision: 1})
	}
	return out, nil
}

func (f *fakeMemoryV2Deps) MemorySuppress(string, string, *int, string) (any, error) {
	return map[string]string{"status": "suppressed"}, nil
}

func (f *fakeMemoryV2Deps) MemoryListEvidence(string, string, int) (any, error) {
	return []any{}, nil
}

func (f *fakeMemoryV2Deps) MemoryAddEvidence(string, string, memory.AddEvidenceParams) (any, error) {
	return map[string]bool{"ok": true}, nil
}
func (f *fakeMemoryV2Deps) MemoryPolicy() (memory.Policy, error) { return f.policy, nil }

func (f *fakeMemoryV2Deps) MemoryAddObservation(p memory.ObservationParams) (memory.Observation, bool, error) {
	f.observations = append(f.observations, p)
	return memory.Observation{ID: int64(len(f.observations)), Scope: p.Scope, Body: p.Body}, true, nil
}

func (f *fakeMemoryV2Deps) MemorySyncWikiResource(p memory.WikiResourceParams) (memory.Item, error) {
	f.wikiSynced = append(f.wikiSynced, p)
	return memory.Item{Scope: "wiki:" + p.WikiID, Key: memory.WikiResourceKey(p.RelPath), Kind: "resource"}, nil
}

func (f *fakeMemoryV2Deps) MemoryArchiveMissingWikiResources(string, map[string]bool) (int, error) {
	return 0, nil
}

func (f *fakeMemoryV2Deps) MemoryRecordUsage(p memory.UsageParams) (memory.Item, error) {
	f.usageRecorded = append(f.usageRecorded, p)
	return memory.Item{Scope: p.Scope, Key: p.Key}, nil
}

func (f *fakeMemoryV2Deps) MemoryAddEdge(srcScope, srcKey, rel, dstScope, dstKey, reason string) (memory.EdgeView, error) {
	f.edgesAdded++
	return memory.EdgeView{Rel: rel, Reason: reason, SrcScope: srcScope, SrcKey: srcKey, DstScope: dstScope, DstKey: dstKey}, nil
}

func (f *fakeMemoryV2Deps) MemoryGetGraph(memory.GraphFilter) (memory.SubgraphResult, error) {
	return memory.SubgraphResult{}, nil
}

func newMemoryV2TestEngine(t *testing.T, reply string) (*Engine, *fakeMemoryV2Deps) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": reply}},
			},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 40},
		})
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	deps := &fakeMemoryV2Deps{policy: memory.Policy{Enabled: true, AgentReadEnabled: true}}
	eng, err := Open(filepath.Join(dir, "assistant.db"), filepath.Join(dir, "assistant.json"), filepath.Join(dir, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = srv.URL
	cfg.APIKey = "sk-test"
	cfg.Compaction.MinVerbatimTailMsgs = 2
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng, deps
}

func TestMemoryV2CompactionRecallIncognitoAndCutover(t *testing.T) {
	compJSON := `{"summary_markdown":"Discussed solar quote and inverter model.","open_loops":["Call vendor Friday"],"key_artifacts":["fleet://topic/t1/msg/1"]}`
	eng, deps := newMemoryV2TestEngine(t, compJSON)

	// 1. Regular topic compaction -> adopts candidate and atomically enqueues extraction.
	top, err := eng.CreateChannelTopicWithOptions("general", "Solar Plan", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		_, _ = eng.store.AppendMessage(Message{
			ChannelID: "general", ContextEpoch: 1, TopicID: top.ID,
			Role: role, Content: "Solar inverter quote discussion message " + strings.Repeat("x", 20),
		})
	}
	comp, err := eng.CompactTopicNow(context.Background(), top.ID, CompactionOriginManual)
	if err != nil || comp == nil || comp.Status != CompactionStatusAdopted {
		t.Fatalf("expected adopted compaction, got %+v err=%v", comp, err)
	}
	jobs, err := eng.store.ListMemoryExtractions(ExtractionStatusQueued, 10)
	if err != nil || len(jobs) != 1 || jobs[0].TopicID != top.ID {
		t.Fatalf("expected 1 queued extraction job, got %+v err=%v", jobs, err)
	}
	// Context loader ignores observed flag and returns only verbatim messages after ThroughMsgID.
	ctxMsgs, err := eng.store.ListTopicContextMessages("general", 1, top.ID, 50)
	if err != nil || len(ctxMsgs) != 2 {
		t.Fatalf("expected 2 verbatim tail messages after compaction, got %d err=%v", len(ctxMsgs), err)
	}

	// 2. Incognito topic: immutable, blocks extraction, blocks cross-topic recall, blocks merge into normal topic.
	incog, err := eng.CreateChannelTopicWithOptions("general", "Private", "", true)
	if err != nil || !incog.Incognito {
		t.Fatalf("expected incognito topic, got %+v err=%v", incog, err)
	}
	f := false
	if _, err := eng.store.UpdateTopic(incog.ID, TopicPatch{Incognito: &f}); err == nil {
		t.Fatalf("expected disabling incognito to fail")
	}
	if _, err := eng.store.MergeTopics(incog.ID, top.ID); err == nil {
		t.Fatalf("expected merging incognito into non-incognito topic to fail")
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, TopicID: incog.ID,
		Role: "user", Content: "supersecretphrase98765 solar",
	})
	if _, err := eng.store.EnqueueMemoryExtraction("general", incog.ID, 0, 999, ExtractionTriggerExplicit, "remember", "save"); err != nil {
		t.Fatalf("unexpected error skipping incognito extraction: %v", err)
	}
	if pending := eng.store.CountPendingMemoryExtractions(); pending != 1 {
		t.Fatalf("expected incognito extraction skipped (pending still 1), got %d", pending)
	}
	recallOther, err := eng.store.RecallSearch("supersecretphrase98765", "", "", top.ID, true, 0, 10)
	if err != nil || len(recallOther.Hits) != 0 {
		t.Fatalf("expected incognito hidden from cross-topic recall, got %+v err=%v", recallOther, err)
	}
	recallSelf, err := eng.store.RecallSearch("supersecretphrase98765", "", "", incog.ID, true, 0, 10)
	if err != nil || len(recallSelf.Hits) != 1 {
		t.Fatalf("expected incognito visible inside same topic, got %+v err=%v", recallSelf, err)
	}

	// 3. Model calibration + handoff block.
	if err := eng.store.RecordModelCalibration("anthropic/claude-haiku-5.5", "openrouter", top.ID, 1000, 800); err != nil {
		t.Fatal(err)
	}
	if got := eng.store.CalibratedPromptTokens("anthropic/claude-haiku-5.5", "openrouter", 1200); got != 1400 {
		t.Fatalf("expected calibrated 1400, got %d", got)
	}
	if hb := buildModelHandoffBlock("haiku", "opus", comp); !strings.Contains(hb, "Model Handoff") || !strings.Contains(hb, "Call vendor Friday") {
		t.Fatalf("unexpected handoff block: %s", hb)
	}

	// 4. Unified extractor drains jobs, appends Mastra observation, and attaches evidence.
	extEng, extDeps := newMemoryV2TestEngine(t, `[{"scope":"assistant","key":"solar-quote","kind":"project","summary":"Solar quote open","body":"Waiting on vendor Friday.","evidence_msg_ids":[1]}]`)
	extTop, _ := extEng.CreateChannelTopicWithOptions("general", "Solar", "", false)
	m1, _ := extEng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: extTop.ID, Role: "user", Content: "Getting solar quote today"})
	m2, _ := extEng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: extTop.ID, Role: "assistant", Content: "Great, track vendor Friday."})
	if _, err := extEng.store.EnqueueMemoryExtraction("general", extTop.ID, 0, m2.ID, ExtractionTriggerExplicit, "remember", "save solar quote"); err != nil {
		t.Fatal(err)
	}
	_ = m1
	if n, err := extEng.RunMemoryExtractor(context.Background(), 5); err != nil || n != 1 {
		t.Fatalf("expected 1 extracted job, got %d err=%v", n, err)
	}
	if len(extDeps.reconciled) != 1 || extDeps.reconciled[0].Key != "solar-quote" {
		t.Fatalf("expected solar-quote reconciled, got %+v", extDeps.reconciled)
	}
	if len(extDeps.observations) != 1 {
		t.Fatalf("expected 1 Mastra observation appended, got %+v", extDeps.observations)
	}

	// 5. Wiki markdown parser extracts title, summary, [[wikilinks]], and frontmatter sources.
	meta := parseWikiPageMetadata("wiki/concepts/memory.md", "---\ntitle: Fluid Memory\nsources: [raw/neptune.md]\n---\n# Fluid Memory\nCombines [[wiki/comparisons/graph-dbs]] and [[mastra-om|Mastra]].\n")
	if meta.Title != "Fluid Memory" || len(meta.Links) != 2 || len(meta.Sources) != 1 || meta.Sources[0] != "raw/neptune.md" {
		t.Fatalf("unexpected parsed wiki metadata: %+v", meta)
	}
	_ = deps
}
