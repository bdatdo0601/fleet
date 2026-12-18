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

	ev2 := events.Event{
		ID:        102,
		Type:      "github.pr.opened",
		Source:    "github:webhook",
		Actor:     "external-bot",
		Subject:   "slack:work:C123:1700000001.1",
		Title:     "PR #155 opened",
		Severity:  "warn",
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

	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), ev1, now)
	page1, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page1.Items) != 1 {
		t.Fatalf("expected 1 collecting digest packet, got %d err=%v", len(page1.Items), err)
	}
	d1 := page1.Items[0]
	if !d1.Trusted || len(d1.ExternalLinks) != 1 || d1.ExternalLinks[0].AppURLs["default"] == "" {
		t.Fatalf("expected trusted digest to preserve slack app_urls, got %+v", d1.ExternalLinks)
	}

	// Coalesce an untrusted event onto the same trace_key packet: links merge and app_urls are stripped.
	eng.handleBusEventAt(t.Context(), ev2, now.Add(time.Second))
	page2, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page2.Items) != 1 {
		t.Fatalf("expected 1 coalesced digest packet, got %d err=%v", len(page2.Items), err)
	}
	d2 := page2.Items[0]
	if d2.ID != d1.ID {
		t.Fatalf("expected coalesced digest ID %s, got %s", d1.ID, d2.ID)
	}
	if d2.Trusted {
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
	if len(d2.RawEvents) != 2 ||
		d2.RawEvents[0].URL != "https://acme.slack.com/archives/C123/p1700000001100000" ||
		d2.RawEvents[1].URL != "https://github.com/org/repo/pull/155" {
		t.Fatalf("expected persisted raw event URLs, got %+v", d2.RawEvents)
	}

	st := eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st.ReviewedCount != 1 {
		t.Fatalf("expected 1 reviewed packet, got %+v", st)
	}
	board, err := eng.GetLiveBriefingBoard(now.Add(time.Minute))
	if err != nil || len(board.Items) != 1 {
		t.Fatalf("GetLiveBriefingBoard failed: %v items=%+v", err, board.Items)
	}
	if len(board.Items[0].ExternalLinks) != 2 {
		t.Fatalf("expected 2 external_links on BriefingItem, got %+v", board.Items[0].ExternalLinks)
	}
}
