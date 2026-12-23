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

	pinTrue := true
	ur, err := s.Upsert(UpsertParams{
		Scope:   "assistant",
		Key:     "dentist-followup",
		Kind:    "commitment",
		Pinned:  &pinTrue,
		Summary: "Schedule dentist cleaning in January",
		Body:    "Call dental office in January for a routine cleaning.",
		Source:  "human",
	})
	if err != nil {
		t.Fatalf("upsert assistant: %v", err)
	}
	if ur.Item.Revision != 1 || !ur.Item.Pinned {
		t.Fatalf("expected rev 1 pinned, got %+v", ur.Item)
	}

	if _, err := s.Upsert(UpsertParams{
		Scope:   "channel:general",
		Key:     "owner-contact",
		Kind:    "person",
		Pinned:  &pinTrue,
		Summary: "Alice handles infra deploys",
		Body:    "Ping Alice for production deploy windows.",
	}); err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if _, err := s.Upsert(UpsertParams{
		Scope:   "project:home-solar",
		Key:     "inverter-vendor",
		Kind:    "decision",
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
		t.Fatalf("did not expect project scope in assistant context: %s", ctxRes.Rendered)
	}

	// Suppress hides item from Search and context, blocks reflector re-extraction, and remains queryable with IncludeSuppressed.
	rev1 := 1
	sup, err := s.Suppress("assistant", "dentist-followup", &rev1, "outdated", "human")
	if err != nil || sup.Status != "suppressed" {
		t.Fatalf("suppress failed: %+v err=%v", sup, err)
	}
	hits, err := s.Search(SearchFilter{Query: "dentist", Limit: 10})
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected suppressed item hidden from search, got %v err=%v", hits, err)
	}
	allHits, err := s.Search(SearchFilter{Query: "dentist", IncludeArchived: true, IncludeSuppressed: true, Limit: 10})
	if err != nil || len(allHits) != 1 {
		t.Fatalf("expected suppressed item visible with IncludeSuppressed, got %v err=%v", allHits, err)
	}
	reRes, err := s.Reconcile([]ReconcileWrite{{
		Scope: "assistant", Key: "dentist-followup", Kind: "commitment", Summary: "Re-extracted", Body: "Should be skipped", Source: "reflector",
	}}, "lighthouse", "reflector")
	if err != nil || len(reRes) != 1 || reRes[0].Action != "suppressed_skip" {
		t.Fatalf("expected suppressed_skip from reflector, got %+v err=%v", reRes, err)
	}

	// Policy gate disables agent reads without breaking Get.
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

	// Reconcile batch with evidence + bulk actions.
	reconciled, err := s.Reconcile([]ReconcileWrite{{
		Scope:   "assistant",
		Key:     "coffee-pref",
		Kind:    "preference",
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
	bulkPin, err := s.BulkAction([]ScopeKey{{Scope: "assistant", Key: "coffee-pref"}}, "pin", "", "test", "human")
	if err != nil || bulkPin.Succeeded != 1 {
		t.Fatalf("bulk pin failed: %+v err=%v", bulkPin, err)
	}
	bulkSup, err := s.BulkAction([]ScopeKey{{Scope: "assistant", Key: "coffee-pref"}}, "suppress", "", "test", "human")
	if err != nil || bulkSup.Succeeded != 1 {
		t.Fatalf("bulk suppress failed: %+v err=%v", bulkSup, err)
	}
}
