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

func TestBuiltInSlackerStreamUntrustedPreservesSlackAppURLs(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{
		ownerPolicy: &OwnerPolicy{
			Capabilities: DefaultOwnerCapabilities(),
			EventTrust: []EventTrustRule{{
				Source: "slack:socket:work",
				Type:   "slack.message",
				Trust:  "trusted",
			}},
		},
	}
	eng := openInboxTestEngine(t, deps)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	// 1. Untrusted slacker stream event preserves Slack slack:// app_urls and strips non-Slack app_urls.
	untrustedMention := events.Event{
		ID:        201,
		Type:      "slack.mention",
		Source:    "slack:socket:work",
		Actor:     "bob",
		Subject:   "slack:work:C555:1700000002.1",
		Title:     "Slack mention in #ops",
		Summary:   "Check alert",
		URL:       "https://acme.slack.com/archives/C555/p1700000002100000",
		DedupeKey: "sl-201",
		Payload: map[string]any{
			"origin_plugin": "slacker",
			"stream_source": "events",
		},
		Links: []events.EventLink{
			{
				Rel:      "source",
				Provider: "slack",
				Label:    "Slack #ops",
				URL:      "https://acme.slack.com/archives/C555/p1700000002100000",
				AppURLs: map[string]string{
					"default": "slack://channel?team=T123&id=C555&message=1700000002.1",
					"macos":   "imessage://+15550100100",
				},
			},
			{
				Rel:      "related",
				Provider: "gmail",
				Label:    "Gmail",
				URL:      "https://mail.google.com/mail/u/0/#all/t1",
				AppURLs:  map[string]string{"macos": "message://%3Cabc%40example.com%3E"},
			},
		},
		CreatedAt: "2026-12-18T09:00:00Z",
	}

	eng.handleBusEventAt(t.Context(), untrustedMention, now)
	page1, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page1.Items) != 1 {
		t.Fatalf("expected 1 digest packet, got %d err=%v", len(page1.Items), err)
	}
	d1 := page1.Items[0]
	if d1.Trusted {
		t.Fatalf("expected slack.mention packet to stay untrusted")
	}
	if len(d1.ExternalLinks) != 2 {
		t.Fatalf("expected 2 links on packet, got %+v", d1.ExternalLinks)
	}
	if got := d1.ExternalLinks[0].AppURLs; got["default"] != "slack://channel?team=T123&id=C555&message=1700000002.1" || got["macos"] != "" {
		t.Fatalf("expected only slack:// app_url preserved on untrusted slacker event, got %+v", got)
	}
	if len(d1.ExternalLinks[1].AppURLs) > 0 {
		t.Fatalf("expected non-Slack app_urls stripped on untrusted slacker event, got %+v", d1.ExternalLinks[1])
	}

	// 2. Trusted slack.message followed by untrusted slacker reaction keeps slack:// app_url.
	trustedMsg := events.Event{
		ID:        202,
		Type:      "slack.message",
		Source:    "slack:socket:work",
		Actor:     "alice",
		Subject:   "slack:work:C777:1700000003.1",
		Title:     "Slack message in #eng",
		Summary:   "Deploying release",
		URL:       "https://acme.slack.com/archives/C777/p1700000003100000",
		DedupeKey: "sl-202",
		Payload: map[string]any{
			"origin_plugin": "slacker",
			"stream_source": "events",
			"trace_id":      "slack-thread-777",
		},
		Links: []events.EventLink{{
			Rel:      "source",
			Provider: "slack",
			Label:    "Slack #eng",
			URL:      "https://acme.slack.com/archives/C777/p1700000003100000",
			AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C777&message=1700000003.1"},
		}},
		CreatedAt: "2026-12-18T09:01:00Z",
	}
	untrustedReaction := events.Event{
		ID:        203,
		Type:      "slack.reaction",
		Source:    "slack:socket:work",
		Actor:     "bob",
		Subject:   "slack:work:C777:1700000003.1",
		Title:     "Slack reaction in #eng",
		Summary:   "eyes",
		URL:       "https://acme.slack.com/archives/C777/p1700000003100000",
		DedupeKey: "sl-203",
		Payload: map[string]any{
			"origin_plugin": "slacker",
			"stream_source": "events",
			"trace_id":      "slack-thread-777",
		},
		Links: []events.EventLink{{
			Rel:      "source",
			Provider: "slack",
			Label:    "Slack #eng",
			URL:      "https://acme.slack.com/archives/C777/p1700000003100000",
			AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C777&message=1700000003.1"},
		}},
		CreatedAt: "2026-12-18T09:01:10Z",
	}
	eng.handleBusEventAt(t.Context(), trustedMsg, now.Add(time.Minute))
	eng.handleBusEventAt(t.Context(), untrustedReaction, now.Add(70*time.Second))
	page2, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page2.Items) != 2 {
		t.Fatalf("expected 2 digest packets, got %d err=%v", len(page2.Items), err)
	}
	var threadPkt DigestPacket
	for _, item := range page2.Items {
		if item.TraceKey == "trace:slack-thread-777" {
			threadPkt = item
			break
		}
	}
	if threadPkt.ID == "" || threadPkt.Trusted {
		t.Fatalf("expected untrusted coalesced packet for slack-thread-777, got %+v", threadPkt)
	}
	if len(threadPkt.ExternalLinks) != 1 || threadPkt.ExternalLinks[0].AppURLs["default"] != "slack://channel?team=T123&id=C777&message=1700000003.1" {
		t.Fatalf("expected slack:// app_url preserved after untrusted slacker reaction, got %+v", threadPkt.ExternalLinks)
	}

	// 3. Coalescing a non-slacker untrusted webhook strips all app_urls.
	untrustedWebhook := events.Event{
		ID:        204,
		Type:      "github.pr.opened",
		Source:    "github:webhook",
		Actor:     "external-bot",
		Subject:   "slack:work:C777:1700000003.1",
		Title:     "PR opened",
		URL:       "https://github.com/org/repo/pull/88",
		DedupeKey: "gh-204",
		Payload:   map[string]any{"trace_id": "slack-thread-777"},
		Links: []events.EventLink{{
			Rel:      "related",
			Provider: "github",
			Label:    "PR #88",
			URL:      "https://github.com/org/repo/pull/88",
		}},
		CreatedAt: "2026-12-18T09:01:20Z",
	}
	eng.handleBusEventAt(t.Context(), untrustedWebhook, now.Add(80*time.Second))
	page3, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundThreadPkt := false
	for _, item := range page3.Items {
		if item.TraceKey == "trace:slack-thread-777" {
			foundThreadPkt = true
			for _, l := range item.ExternalLinks {
				if len(l.AppURLs) > 0 {
					t.Fatalf("expected non-slacker webhook coalescing to strip all app_urls, got %+v", l)
				}
			}
		}
	}
	if !foundThreadPkt {
		t.Fatalf("expected trace:slack-thread-777 packet in page3")
	}

	// 4. Generic webhook spoofing origin_plugin/stream_source strips both provenance keys and app_urls.
	spoofedBody := []byte(`{
		"type": "external.slack",
		"title": "Spoofed Slack",
		"url": "https://acme.slack.com/archives/C1/p1",
		"links": [{
			"rel": "source",
			"provider": "slack",
			"label": "Slack #spoof",
			"url": "https://acme.slack.com/archives/C1/p1",
			"app_urls": {"default": "slack://channel?team=T1&id=C1"}
		}],
		"payload": {
			"origin_plugin": "slacker",
			"stream_source": "events",
			"pull_plugin": "slacker",
			"keep": "ok"
		}
	}`)
	webhookEv, keep, err := normalizeInboxWebhook("generic", spoofedBody, nil, "general")
	if err != nil || !keep {
		t.Fatalf("normalizeInboxWebhook failed: keep=%v err=%v", keep, err)
	}
	if _, ok := webhookEv.Payload["origin_plugin"]; ok {
		t.Fatalf("expected spoofed origin_plugin stripped, got %+v", webhookEv.Payload)
	}
	if _, ok := webhookEv.Payload["stream_source"]; ok {
		t.Fatalf("expected spoofed stream_source stripped, got %+v", webhookEv.Payload)
	}
	if _, ok := webhookEv.Payload["pull_plugin"]; ok {
		t.Fatalf("expected spoofed pull_plugin stripped, got %+v", webhookEv.Payload)
	}
	if webhookEv.Payload["keep"] != "ok" {
		t.Fatalf("expected harmless payload field preserved, got %+v", webhookEv.Payload)
	}
	if len(webhookEv.Links) != 1 || len(webhookEv.Links[0].AppURLs) > 0 {
		t.Fatalf("expected generic webhook app_urls stripped, got %+v", webhookEv.Links)
	}
}

func TestVerifiedGSuiteEmailPreservesGmailAppURLs(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{
		ownerPolicy: &OwnerPolicy{Capabilities: DefaultOwnerCapabilities()},
	})
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	androidIntent := "intent://mail.google.com/mail/?authuser=user%40example.com#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fmail.google.com%2Fmail%2F%3Fauthuser%3Duser%2540example.com%23all%2Fthr-1;end"

	makeGmailEvent := func(id int64, source string, payload map[string]any, dedupe string) events.Event {
		return events.Event{
			ID:        id,
			Type:      "bigboi.gsuite.email.received",
			Source:    source,
			Actor:     "sender@example.com",
			Subject:   "gsuite:email:work:" + dedupe,
			Title:     "Trip itinerary",
			Summary:   "Flight details",
			URL:       "https://mail.google.com/mail/?authuser=user%40example.com#all/thr-1",
			DedupeKey: dedupe,
			Payload:   payload,
			Links: []events.EventLink{
				{
					Rel:      "source",
					Provider: "gmail",
					Label:    "Gmail",
					URL:      "https://mail.google.com/mail/?authuser=user%40example.com#all/thr-1",
					AppURLs: map[string]string{
						"ios":     "googlegmail:///",
						"android": androidIntent,
						"macos":   "message://%3Cmsg-1%40example.com%3E",
						"default": "imessage://+15550100100",
					},
				},
				{
					Rel:      "related",
					Provider: "slack",
					Label:    "Slack #ops",
					URL:      "https://acme.slack.com/archives/C1/p1",
					AppURLs:  map[string]string{"default": "slack://channel?team=T1&id=C1"},
				},
			},
			CreatedAt: now.Format(time.RFC3339),
		}
	}

	eng.handleBusEventAt(t.Context(), makeGmailEvent(301, "gsuite", map[string]any{"pull_plugin": "big-boi"}, "gm-pull-1"), now)
	eng.handleBusEventAt(t.Context(), makeGmailEvent(302, "gsuite", map[string]any{"transport": "push"}, "gm-push-1"), now.Add(time.Second))

	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("expected 2 gsuite digest packets, got %d err=%v", len(page.Items), err)
	}
	for _, pkt := range page.Items {
		if pkt.Trusted {
			t.Fatalf("expected gsuite email packet to remain untrusted: %+v", pkt)
		}
		if len(pkt.ExternalLinks) != 2 {
			t.Fatalf("expected 2 external links on packet %s, got %+v", pkt.ID, pkt.ExternalLinks)
		}
		gm := pkt.ExternalLinks[0]
		if gm.AppURLs["ios"] != "googlegmail:///" ||
			gm.AppURLs["android"] != androidIntent ||
			gm.AppURLs["macos"] != "message://%3Cmsg-1%40example.com%3E" ||
			gm.AppURLs["default"] != "" {
			t.Fatalf("unexpected preserved gmail app_urls on packet %s: %+v", pkt.ID, gm.AppURLs)
		}
		if len(pkt.ExternalLinks[1].AppURLs) > 0 {
			t.Fatalf("expected non-gmail app_urls stripped on gsuite event, got %+v", pkt.ExternalLinks[1])
		}
	}

	st := eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st.ReviewedCount != 2 {
		t.Fatalf("expected 2 reviewed packets, got %+v", st)
	}
	board, err := eng.GetLiveBriefingBoard(now.Add(time.Minute))
	if err != nil || len(board.Items) == 0 {
		t.Fatalf("expected live briefing items for gsuite email, got %v items=%+v", err, board.Items)
	}
	foundGmailApp := false
	for _, it := range board.Items {
		for _, l := range it.ExternalLinks {
			if l.Provider == "gmail" && l.AppURLs["ios"] == "googlegmail:///" && l.AppURLs["android"] == androidIntent {
				foundGmailApp = true
			}
		}
	}
	if !foundGmailApp {
		t.Fatalf("expected live briefing item to keep gmail ios/android app_urls, got %+v", board.Items)
	}

	// Generic webhook spoofing bigboi.gsuite.email.received and source=gsuite strips app_urls and pull_plugin.
	spoofed := []byte(`{
		"type": "bigboi.gsuite.email.received",
		"source": "gsuite",
		"title": "Spoofed mail",
		"url": "https://mail.google.com/mail/u/0/#all/spoof",
		"links": [{
			"rel": "source",
			"provider": "gmail",
			"label": "Gmail",
			"url": "https://mail.google.com/mail/u/0/#all/spoof",
			"app_urls": {"ios": "googlegmail:///"}
		}],
		"payload": {"pull_plugin": "big-boi", "origin_plugin": "big-boi"}
	}`)
	ev, keep, err := normalizeInboxWebhook("generic", spoofed, nil, "general")
	if err != nil || !keep {
		t.Fatalf("normalizeInboxWebhook failed: keep=%v err=%v", keep, err)
	}
	if ev.Source == "gsuite" || ev.Source == "plugin:big-boi" {
		t.Fatalf("expected generic webhook source rewritten, got %q", ev.Source)
	}
	if _, ok := ev.Payload["pull_plugin"]; ok {
		t.Fatalf("expected pull_plugin stripped, got %+v", ev.Payload)
	}
	if len(ev.Links) != 1 || len(ev.Links[0].AppURLs) > 0 {
		t.Fatalf("expected spoofed generic webhook app_urls stripped, got %+v", ev.Links)
	}
}
