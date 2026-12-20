package memory

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopesKindsCASAndSuppression(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = s.Close() }()

	// New scopes and kinds.
	ur, err := s.Upsert(UpsertParams{
		Scope:   "assistant",
		Key:     "dentist-followup",
		Kind:    "commitment",
		Tier:    "always",
		Summary: "Schedule dentist cleaning in January",
		Body:    "Call dental office in January for a routine cleaning.",
		Source:  "human",
	})
	if err != nil {
		t.Fatalf("upsert assistant: %v", err)
	}
	if ur.Item.Revision != 1 {
		t.Fatalf("expected rev 1, got %d", ur.Item.Revision)
	}

	if _, err := s.Upsert(UpsertParams{
		Scope:   "channel:general",
		Key:     "owner-contact",
		Kind:    "person",
		Tier:    "always",
		Summary: "Alice handles infra deploys",
		Body:    "Ping Alice for production deploy windows.",
	}); err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if _, err := s.Upsert(UpsertParams{
		Scope:   "project:home-solar",
		Key:     "inverter-vendor",
		Kind:    "reference",
		Tier:    "searchable",
		Summary: "Sunrun quote received",
		Body:    "Quote valid through February.",
	}); err != nil {
		t.Fatalf("upsert project: %v", err)
	}

	// CAS conflict.
	staleRev := 99
	_, err = s.Upsert(UpsertParams{
		Scope:            "assistant",
		Key:              "dentist-followup",
		Kind:             "commitment",
		Tier:             "always",
		Summary:          "Stale update",
		Body:             "Should fail CAS check.",
		ExpectedRevision: &staleRev,
	})
	if ce, ok := errors.AsType[*ConflictError](err); !ok || ce.HTTPStatus() != 409 || ce.CurrentRevision != 1 {
		t.Fatalf("expected 409 ConflictError(current=1), got %v", err)
	}

	// Evidence attachment + count.
	ev, err := s.AddEvidence("assistant", "dentist-followup", AddEvidenceParams{
		SourceKind: "assistant_topic",
		ChannelID:  "general",
		TopicID:    "top-1",
		AfterSeq:   10,
		ThroughSeq: 12,
		Excerpt:    "Remind me to book dentist cleaning next month.",
	})
	if err != nil {
		t.Fatalf("add evidence: %v", err)
	}
	if ev.ExcerptSHA256 == "" {
		t.Fatalf("expected excerpt sha256")
	}
	evs, err := s.ListEvidence("assistant", "dentist-followup", 0, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("expected 1 evidence row, got %v (err=%v)", evs, err)
	}
	detail, err := s.Get("assistant", "dentist-followup", false)
	if err != nil || detail.Item.EvidenceCount != 1 {
		t.Fatalf("expected evidence_count=1, got %+v (err=%v)", detail.Item, err)
	}

	// Assistant context deterministic rendering.
	ctxRes, err := s.RenderAssistantContext("general")
	if err != nil {
		t.Fatalf("render assistant ctx: %v", err)
	}
	if !strings.Contains(ctxRes.Rendered, "dentist-followup") || !strings.Contains(ctxRes.Rendered, "owner-contact") {
		t.Fatalf("expected assistant + channel items in context, got: %s", ctxRes.Rendered)
	}
	if strings.Contains(ctxRes.Rendered, "inverter-vendor") {
		t.Fatalf("did not expect project scope in assistant always context: %s", ctxRes.Rendered)
	}

	// Suppress hides item from Search and context, while remaining queryable with IncludeSuppressed.
	rev1 := 1
	sup, err := s.Suppress("assistant", "dentist-followup", &rev1, "outdated", "human")
	if err != nil || sup.Status != "suppressed" {
		t.Fatalf("suppress failed: %+v err=%v", sup, err)
	}
	hits, err := s.Search(SearchFilter{Query: "dentist", Limit: 10})
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected suppressed item hidden from search, got %v err=%v", hits, err)
	}
	allHits, err := s.Search(SearchFilter{Query: "dentist", IncludeSuppressed: true, Limit: 10})
	if err != nil || len(allHits) != 1 {
		t.Fatalf("expected suppressed item visible with IncludeSuppressed, got %v err=%v", allHits, err)
	}
	ctxAfter, _ := s.RenderAssistantContext("general")
	if strings.Contains(ctxAfter.Rendered, "dentist-followup") {
		t.Fatalf("expected suppressed item hidden from assistant context: %s", ctxAfter.Rendered)
	}

	// Policy gate disables agent reads without breaking admin Get.
	if _, err := s.SetPolicy(true, false); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	ctxDisabled, err := s.RenderAssistantContext("general")
	if err != nil || !ctxDisabled.ReadDisabled || ctxDisabled.Rendered != "" {
		t.Fatalf("expected read disabled empty context, got %+v err=%v", ctxDisabled, err)
	}
	if _, err := s.SetPolicy(true, true); err != nil {
		t.Fatalf("restore policy: %v", err)
	}

	// Reconcile batch with evidence.
	reconciled, _, err := s.Reconcile([]ReconcileWrite{{
		Scope:   "assistant",
		Key:     "coffee-pref",
		Kind:    "preference",
		Tier:    "always",
		Summary: "Prefers black pour-over coffee",
		Body:    "User drinks black pour-over coffee in the morning.",
		Evidence: []AddEvidenceParams{{
			SourceKind: "assistant_topic",
			ChannelID:  "general",
			TopicID:    "top-2",
			AfterSeq:   1,
			ThroughSeq: 2,
			Excerpt:    "I always take my pour-over black.",
		}},
	}}, "lighthouse", "assistant")
	if err != nil || len(reconciled) != 1 || reconciled[0].Action != "created" {
		t.Fatalf("reconcile failed: %+v err=%v", reconciled, err)
	}
	bulkRes, err := s.BulkAction([]ScopeKey{{Scope: "assistant", Key: "coffee-pref"}}, "suppress", "", "test", "admin")
	if err != nil || bulkRes.Succeeded != 1 {
		t.Fatalf("bulk suppress failed: %+v err=%v", bulkRes, err)
	}
	st, err := s.Stats()
	if err != nil || st.Suppressed < 2 || st.EvidenceCount < 2 {
		t.Fatalf("unexpected stats: %+v err=%v", st, err)
	}
}
