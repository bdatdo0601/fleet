package events

import (
	"path/filepath"
	"testing"
)

func TestNormalizeEventHintsAndItems(t *testing.T) {
	t.Parallel()

	if got := NormalizeArchetype("  ROLLING_DIGEST "); got != ArchetypeRollingDigest {
		t.Fatalf("unexpected archetype normalization: %q", got)
	}
	if got := NormalizeArchetype("unknown_mode"); got != "" {
		t.Fatalf("expected empty archetype for unknown mode, got %q", got)
	}

	hints := NormalizeEventTriageHints(&EventTriageHints{
		Category:     "  RSS ",
		Archetype:    "Rolling_Digest",
		BucketKey:    " Reading ",
		BucketLabel:  "Reading & RSS",
		RollingKey:   "  RSS:2026-12-18 ",
		TrackKind:    " rss ",
		TrackLabel:   "Feeds",
		ContentTrust: "UNTRUSTED",
	})
	if hints == nil || hints.Category != "rss" || hints.Archetype != ArchetypeRollingDigest || hints.RollingKey != "rss:2026-12-18" || hints.ContentTrust != "untrusted" {
		t.Fatalf("unexpected normalized hints: %+v", hints)
	}

	// Legacy payload.items fallback must lift structured items cleanly while dropping invalid URLs.
	lifted := NormalizeEventItems(nil, map[string]any{
		"items": []map[string]any{
			{
				"title":      "Compiler pass deep dive",
				"summary":    "Register allocator notes",
				"url":        "https://example.com/post",
				"sourceName": "Engineering Blog",
			},
			{
				"title": "Bad scheme item",
				"url":   "javascript:alert(1)",
			},
		},
	})
	if len(lifted) != 2 {
		t.Fatalf("expected 2 lifted items, got %d (%+v)", len(lifted), lifted)
	}
	if lifted[0].Source != "Engineering Blog" || lifted[0].URL != "https://example.com/post" {
		t.Fatalf("unexpected first item: %+v", lifted[0])
	}
	if lifted[1].URL != "" {
		t.Fatalf("expected javascript: URL stripped, got %q", lifted[1].URL)
	}

	prof := NormalizeStreamProfile(StreamProfile{
		Category:  "NewsFeed",
		Archetype: "unknown",
	})
	if prof.Category != "newsfeed" || prof.Archetype != ArchetypeEphemeralAlert || prof.GroupKey != "newsfeed" || prof.FYITTLHours != 24 {
		t.Fatalf("unexpected normalized profile: %+v", prof)
	}
}

func TestPublishAndListPersistsItemsAndTriageHints(t *testing.T) {
	t.Parallel()

	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	pub, inserted, err := bus.Publish(Event{
		Type:     "rss.synced",
		Source:   "rss-sync",
		Subject:  "interest:systems",
		Title:    "Systems Reading Sync",
		Summary:  "Two new essays",
		Severity: "info",
		Items: []EventItem{
			{Title: "LSM compaction tuning", URL: "https://example.org/lsm", Source: "DB Notes"},
		},
		TriageHints: &EventTriageHints{
			Category:     "rss",
			Archetype:    ArchetypeRollingDigest,
			RollingKey:   "rss:2026-12-18",
			ContentTrust: "untrusted",
		},
	})
	if err != nil || !inserted || pub.ID == 0 {
		t.Fatalf("unexpected publish result: ev=%+v inserted=%v err=%v", pub, inserted, err)
	}

	rows, err := bus.List(Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	got := rows[0]
	if len(got.Items) != 1 || got.Items[0].Title != "LSM compaction tuning" || got.Items[0].URL != "https://example.org/lsm" {
		t.Fatalf("expected persisted items round-trip, got %+v", got.Items)
	}
	if got.TriageHints == nil || got.TriageHints.Archetype != ArchetypeRollingDigest || got.TriageHints.RollingKey != "rss:2026-12-18" {
		t.Fatalf("expected persisted triage_hints round-trip, got %+v", got.TriageHints)
	}
}
