package assistant

import (
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestDigestAndLiveBriefingExternalLinksPropagation(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{
		ownerPolicy: &OwnerPolicy{
			Capabilities: DefaultOwnerCapabilities(),
			EventTrust: []EventTrustRule{{
				Source: "slack:socket:work",
				Type:   "slack.mention",
				Trust:  "trusted",
			}},
		},
	}
	eng := openInboxTestEngine(t, deps)

	ev1 := events.Event{
		ID:        101,
		Type:      "slack.mention",
		Source:    "slack:socket:work",
		Actor:     "alice",
		Subject:   "slack:work:C123:1700000001.1",
		Title:     "Slack mention in #eng",
		Summary:   "Please check PR #155",
		URL:       "https://acme.slack.com/archives/C123/p1700000001100000",
		DedupeKey: "sl-101",
		Payload:   map[string]any{"trace_id": "thread-155"},
		Links: []events.EventLink{{
			Rel:      "source",
			Provider: "slack",
			Label:    "Slack #eng",
			URL:      "https://acme.slack.com/archives/C123/p1700000001100000",
			AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C123&message=1700000001.1"},
		}},
		CreatedAt: "2026-12-17T10:00:00Z",
	}

	// Untrusted PR event should strip app_urls while preserving https url.
	ev2 := events.Event{
		ID:        102,
		Type:      "github.pr.opened",
		Source:    "github:webhook",
		Actor:     "external-bot",
		Subject:   "slack:work:C123:1700000001.1",
		Title:     "PR #155 opened",
		URL:       "https://github.com/org/repo/pull/155",
		DedupeKey: "gh-102",
		Payload:   map[string]any{"trace_id": "thread-155"},
		Links: []events.EventLink{{
			Rel:      "related",
			Provider: "github",
			Label:    "PR #155",
			URL:      "https://github.com/org/repo/pull/155",
			AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C999"},
		}},
		CreatedAt: "2026-12-17T10:01:00Z",
	}

	d1, err := eng.recordOpenDigestWithPriorityAt(t.Context(), "work", ev1.Subject, "", "", "slack_mention", "fast", []events.Event{ev1}, "warn", time.Now().UTC())
	if err != nil {
		t.Fatalf("recordOpenDigest #1 failed: %v", err)
	}
	if len(d1.ExternalLinks) != 1 || d1.ExternalLinks[0].AppURLs["default"] == "" {
		t.Fatalf("expected trusted digest to preserve slack app_urls, got %+v", d1.ExternalLinks)
	}

	// Coalesce an untrusted event onto the same digest: links merge and app_urls are stripped.
	d2, err := eng.recordOpenDigestWithPriorityAt(t.Context(), "work", ev2.Subject, "", "", "pr_ref", "fast", []events.Event{ev2}, "warn", time.Now().UTC().Add(time.Second))
	if err != nil {
		t.Fatalf("recordOpenDigest #2 failed: %v", err)
	}
	if d2.ID != d1.ID {
		t.Fatalf("expected coalesced digest ID %s, got %s", d1.ID, d2.ID)
	}
	if d2.IsTrusted() {
		t.Fatalf("expected coalesced digest to become untrusted")
	}
	if len(d2.ExternalLinks) != 2 {
		t.Fatalf("expected 2 merged external links, got %+v", d2.ExternalLinks)
	}
	for _, l := range d2.ExternalLinks {
		if len(l.AppURLs) > 0 {
			t.Fatalf("expected untrusted coalesced digest to strip app_urls, got %+v", l)
		}
	}

	// Verify DigestRawEvents carry persisted URLs.
	page, err := eng.ListDigestItemsPage(DigestListOptions{Status: "all", Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("ListDigestItemsPage failed: %v items=%d", err, len(page.Items))
	}
	if len(page.Items[0].RawEvents) != 2 ||
		page.Items[0].RawEvents[0].URL != "https://acme.slack.com/archives/C123/p1700000001100000" ||
		page.Items[0].RawEvents[1].URL != "https://github.com/org/repo/pull/155" {
		t.Fatalf("expected persisted raw event URLs, got %+v", page.Items[0].RawEvents)
	}

	// Promote to notified and verify LiveBriefingBoard surfaces external_links.
	if _, _, err := eng.store.CommitDigestTriageDecision(d2.ID, d2.Revision, TriageDigestUpdate{
		Status:             DigestStatusNotified,
		BriefingLine:       "Slack mention and PR #155",
		BriefingUrgency:    "action",
		ReviewedEventCount: d2.EventCount,
		ReadSource:         "triage",
	}); err != nil {
		t.Fatalf("CommitDigestTriageDecision failed: %v", err)
	}

	board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
	if err != nil || len(board.Items) != 1 {
		t.Fatalf("GetLiveBriefingBoard failed: %v items=%+v", err, board.Items)
	}
	if len(board.Items[0].ExternalLinks) != 2 {
		t.Fatalf("expected 2 external_links on LiveBriefingItem, got %+v", board.Items[0].ExternalLinks)
	}
}
