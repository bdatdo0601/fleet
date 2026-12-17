package assistant

import (
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestDeriveEventTraceKeyCorrelation(t *testing.T) {
	t.Parallel()

	// 1. Emails share threadId within account while distinct threads get distinct keys.
	mail1 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.gsuite.email.received",
		Subject: "generic:gsuite",
		Entity:  &events.EventEntity{Account: "Work@Example.com", ThreadID: "thr-abc"},
	})
	mail2 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.gsuite.email.received",
		Subject: "generic:gsuite",
		Payload: map[string]any{"account": "work@example.com", "threadId": "thr-abc"},
	})
	mailOther := deriveEventTraceKey(events.Event{
		Type:    "bigboi.gsuite.email.received",
		Subject: "generic:gsuite",
		Payload: map[string]any{"account": "work@example.com", "threadId": "thr-xyz"},
	})
	if mail1 != "email:work@example.com:thr-abc" || mail1 != mail2 || mail1 == mailOther {
		t.Fatalf("unexpected email trace keys: mail1=%q mail2=%q other=%q", mail1, mail2, mailOther)
	}

	// 2. GitHub PRs correlate by PR number rather than repo subject.
	pr217 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.github.pr.opened",
		Subject: "bdatdo0601/fleet",
		Title:   "PR #217 opened",
		URL:     "https://github.com/bdatdo0601/fleet/pull/217",
	})
	pr217Review := deriveEventTraceKey(events.Event{
		Type:    "bigboi.github.pr.review",
		Subject: "bdatdo0601/fleet",
		Payload: map[string]any{"repo": "bdatdo0601/fleet", "pr_number": 217},
	})
	pr218 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.github.pr.opened",
		Subject: "bdatdo0601/fleet",
		Title:   "PR #218 opened",
		URL:     "https://github.com/bdatdo0601/fleet/pull/218",
	})
	if pr217 != "gh:pr:bdatdo0601/fleet#217" || pr217 != pr217Review || pr217 == pr218 {
		t.Fatalf("unexpected PR trace keys: pr217=%q review=%q pr218=%q", pr217, pr217Review, pr218)
	}

	// 3. Cross-repo release tags sharing commit SHA share one trace key.
	relA := deriveEventTraceKey(events.Event{
		Type:    "bigboi.github.release",
		Subject: "bdatdo0601/fleet",
		Title:   "Release release-20261215201432-cb28cc5",
	})
	relB := deriveEventTraceKey(events.Event{
		Type:    "bigboi.github.release",
		Subject: "bdatdo0601/fleet-releases",
		Title:   "Mirror release main-20261215201432-cb28cc5",
	})
	if relA != "gh:commit:cb28cc5" || relA != relB {
		t.Fatalf("expected matching commit trace key across repos, got relA=%q relB=%q", relA, relB)
	}

	// 4. Vault wiki handoffs strip unique trailing numeric suffix.
	vault1 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.vault.wiki.handoff",
		Subject: "github|per-05f95291d0b91f31|5991217",
	})
	vault2 := deriveEventTraceKey(events.Event{
		Type:    "bigboi.vault.wiki.handoff",
		Subject: "github|per-05f95291d0b91f31|6001122",
	})
	if vault1 != "vault:wiki_handoff:github|per-05f95291d0b91f31" || vault1 != vault2 {
		t.Fatalf("expected identical vault handoff trace keys, got %q vs %q", vault1, vault2)
	}
}

func TestTraceKeyCoalesceAndMergeDigestItems(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	nowISO := formatTimerUTC(now)

	// 1. Coalescing into active topicless notified briefing card by trace_key bumps briefing_next_check_at.
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-rel-1",
		Category:         "github",
		SuggestedChannel: "general",
		Subject:          "bdatdo0601/fleet",
		TraceKey:         "gh:commit:cb28cc5",
		Title:            "Release cb28cc5 started",
		Summary:          "Tag release-20261215201432-cb28cc5 published.",
		Severity:         "info",
		Status:           DigestStatusNotified,
		CreatedAt:        nowISO,
		UpdatedAt:        nowISO,
	}); err != nil {
		t.Fatal(err)
	}

	followupEv := events.Event{
		ID:        901,
		Type:      "bigboi.github.release",
		Severity:  "info",
		Source:    "github",
		Subject:   "bdatdo0601/fleet-releases",
		Title:     "Mirror release main-20261215201432-cb28cc5 complete",
		Summary:   "Binary checksums published.",
		CreatedAt: nowISO,
	}
	base := eng.buildDigestItemBase("general", followupEv.Subject, followupEv.Title, followupEv.Summary, "digest", []events.Event{followupEv}, followupEv.Severity)
	saved, err := eng.store.UpsertDigestItemWithEvents(base, eng.buildDigestRawEvents([]events.Event{followupEv}))
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID != "dg-rel-1" {
		t.Fatalf("expected follow-up to coalesce into dg-rel-1, got %q", saved.ID)
	}
	if saved.BriefingNextCheckAt == "" {
		t.Fatal("expected briefing_next_check_at bumped on live notified coalesce")
	}

	// 2. Urgent error event on the same trace_key must NOT be swallowed silently (opens a new card for triage).
	errEv := events.Event{
		ID:        902,
		Type:      "bigboi.github.release",
		Severity:  "error",
		Source:    "github",
		Subject:   "bdatdo0601/fleet",
		Title:     "Release main-20261215201432-cb28cc5 checksum failed",
		CreatedAt: nowISO,
	}
	errBase := eng.buildDigestItemBase("general", errEv.Subject, errEv.Title, errEv.Summary, "digest", []events.Event{errEv}, errEv.Severity)
	errSaved, err := eng.store.UpsertDigestItemWithEvents(errBase, eng.buildDigestRawEvents([]events.Event{errEv}))
	if err != nil {
		t.Fatal(err)
	}
	if errSaved.ID == "dg-rel-1" {
		t.Fatal("expected error severity follow-up not to bypass RunTriageSweep")
	}

	// 3. Explicit MergeDigestItems consolidates errSaved into dg-rel-1 (e.g. from triage merge_into_digest_id).
	merged, err := eng.store.MergeDigestItems(errSaved.ID, "dg-rel-1", nowISO)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Severity != "error" || merged.EventCount < 2 {
		t.Fatalf("expected merged severity=error and event_count>=2, got %+v", merged)
	}
	srcAfter, err := eng.store.GetDigestItem(errSaved.ID)
	if err != nil || srcAfter.Status != DigestStatusHandled {
		t.Fatalf("expected merged source marked handled, got %+v err=%v", srcAfter, err)
	}
}
