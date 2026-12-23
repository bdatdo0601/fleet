package events

import (
	"path/filepath"
	"testing"
)

func TestSanitizeExternalLinksSecurityAllowlist(t *testing.T) {
	t.Parallel()

	for _, badWeb := range []string{
		"",
		"http://example.com/a",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"https:///missing-host",
		"https://example.com/has space",
		"https://example.com/\nnewline",
	} {
		if got := SanitizeExternalWebURL(badWeb); got != "" {
			t.Fatalf("SanitizeExternalWebURL(%q) = %q, want empty", badWeb, got)
		}
	}
	if got := SanitizeExternalWebURL("https://github.com/org/repo/pull/155"); got != "https://github.com/org/repo/pull/155" {
		t.Fatalf("valid https url rejected: %q", got)
	}

	for _, badApp := range []string{
		"",
		"javascript:alert(1)",
		"http://example.com",
		"https://example.com",
		"slack://evil-action?foo=bar",
		"obsidian://settings",
		"rexpocket://exec?cmd=rm",
		"sms:+15550100100?body=evil",
		"imessage://user@example.com?BODY=evil",
		"sms:",
		"imessage:",
		"sgnl://",
		"googlegmail://",
		"message://",
		"slack://channel?team=T1\n",
		"intent://evil.example.com/mail/#Intent;scheme=https;package=com.google.android.gm;end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.evil.app;end",
		"intent://mail.google.com/mail/#Intent;scheme=javascript;package=com.google.android.gm;end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;action=android.intent.action.VIEW;end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;component=com.google.android.gm/.Main;end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fevil.example.com%2Fphish;end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=javascript%3Aalert(1);end",
		"intent://mail.google.com/mail/#Intent;scheme=https;package=com.google.android.gm",
		"intent://mail.google.com/other/#Intent;scheme=https;package=com.google.android.gm;end",
	} {
		if got := SanitizeExternalAppURL(badApp); got != "" {
			t.Fatalf("SanitizeExternalAppURL(%q) = %q, want empty", badApp, got)
		}
	}

	for _, goodApp := range []string{
		"slack://channel?team=T123&id=C456&message=1700000001.123456",
		"slack://open",
		"slack://user?team=T123&id=U456",
		"message://%3CCABx123%40mail.example.com%3E",
		"imessage://user@example.com",
		"sms:+15550100100",
		"sgnl://signal.me/#p/%2B15550100100",
		"obsidian://open?vault=notes&file=inbox",
		"googlegmail:///",
		"googlegmail:///co?to=user@example.com",
		"intent://mail.google.com/mail/?authuser=user%40example.com#Intent;scheme=https;package=com.google.android.gm;end",
		"intent://mail.google.com/mail/?authuser=user%40example.com#Intent;scheme=https;package=com.google.android.gm;S.browser_fallback_url=https%3A%2F%2Fmail.google.com%2Fmail%2F%3Fauthuser%3Duser%2540example.com%23all%2Fthr-100;end",
		"rex://",
		"rexpocket://open?host=10.0.0.2&session=dev",
	} {
		if got := SanitizeExternalAppURL(goodApp); got == "" {
			t.Fatalf("SanitizeExternalAppURL(%q) = empty, want preserved", goodApp)
		}
	}
}

func TestNormalizeAndMergeEventLinksAndSQLiteRoundTrip(t *testing.T) {
	t.Parallel()
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	ev, created, err := bus.Publish(Event{
		Type:   "github.ci.failed",
		Source: "github:webhook",
		Actor:  "ci-bot",
		Title:  "CI failed on PR #155",
		URL:    "https://github.com/org/repo/actions/runs/999",
		Links: []EventLink{
			{
				Rel:      "source",
				Provider: "github",
				Label:    "CI Run",
				URL:      "https://github.com/org/repo/actions/runs/999",
			},
			{
				Rel:      "related",
				Provider: "slack",
				Label:    "Slack #eng",
				URL:      "https://acme.slack.com/archives/C123/p1700000001000100",
				AppURLs: map[string]string{
					"default": "slack://channel?team=T123&id=C123&message=1700000001.000100",
					"macos":   "slack://badhost",
					"bogus":   "slack://channel?team=T123&id=C123",
				},
			},
			{
				Rel:   "related",
				Label: "Bad JS",
				URL:   "javascript:alert(1)",
			},
		},
		Entity: &EventEntity{
			Provider: "github",
			Repo:     "org/repo",
			PRNumber: "155",
		},
	})
	if err != nil || !created {
		t.Fatalf("Publish failed: created=%v err=%v", created, err)
	}
	if len(ev.Links) != 3 {
		t.Fatalf("expected 3 normalized links (CI, Slack, synthesized PR), got %+v", ev.Links)
	}
	if ev.Links[0].URL != "https://github.com/org/repo/actions/runs/999" || ev.Links[0].Label != "CI Run" {
		t.Fatalf("unexpected primary link: %+v", ev.Links[0])
	}
	if ev.Links[1].AppURLs["default"] == "" || ev.Links[1].AppURLs["macos"] != "" || ev.Links[1].AppURLs["bogus"] != "" {
		t.Fatalf("unexpected sanitized app_urls: %+v", ev.Links[1].AppURLs)
	}
	if ev.Links[2].URL != "https://github.com/org/repo/pull/155" || ev.Links[2].Label != "PR #155" {
		t.Fatalf("unexpected synthesized PR link: %+v", ev.Links[2])
	}

	listed, err := bus.List(Filter{ID: ev.ID, Limit: 1})
	if err != nil || len(listed) != 1 {
		t.Fatalf("List failed: %v", err)
	}
	if len(listed[0].Links) != 3 || listed[0].Links[1].AppURLs["default"] != ev.Links[1].AppURLs["default"] {
		t.Fatalf("SQLite round-trip mismatch: %+v", listed[0].Links)
	}

	stripped := StripAppURLs(listed[0].Links)
	for _, l := range stripped {
		if len(l.AppURLs) > 0 {
			t.Fatalf("expected StripAppURLs to clear app_urls, got %+v", l)
		}
	}

	// Native-only link (e.g. iMessage) should survive without https url, and be dropped by StripAppURLs.
	nativeOnly := MergeLinks(5, []EventLink{{
		Rel:      "source",
		Provider: "imessage",
		Label:    "iMessage",
		AppURLs:  map[string]string{"macos": "imessage://user@example.com"},
	}})
	if len(nativeOnly) != 1 || nativeOnly[0].AppURLs["macos"] != "imessage://user@example.com" {
		t.Fatalf("expected native-only link preserved, got %+v", nativeOnly)
	}
	if got := StripAppURLs(nativeOnly); len(got) != 0 {
		t.Fatalf("expected native-only link dropped by StripAppURLs, got %+v", got)
	}

	// Apple Mail app-only link should infer provider "mail".
	mailOnly := MergeLinks(5, []EventLink{{
		AppURLs: map[string]string{"macos": "message://%3CCABx123%40mail.example.com%3E"},
	}})
	if len(mailOnly) != 1 || mailOnly[0].Provider != "mail" || mailOnly[0].Label != "Mail" {
		t.Fatalf("expected inferred mail provider/label, got %+v", mailOnly)
	}

	// Android Gmail intent link should infer provider "gmail".
	androidGmailOnly := MergeLinks(5, []EventLink{{
		AppURLs: map[string]string{"android": "intent://mail.google.com/mail/u/0/#Intent;scheme=https;package=com.google.android.gm;end"},
	}})
	if len(androidGmailOnly) != 1 || androidGmailOnly[0].Provider != "gmail" || androidGmailOnly[0].Label != "Gmail" {
		t.Fatalf("expected inferred gmail provider/label for Android intent link, got %+v", androidGmailOnly)
	}

	// Backfill top-level URL when event sets links[] without url.
	evLinkOnly, _, err := bus.Publish(Event{
		Type:   "custom.mail",
		Source: "plugin:big-boi",
		Title:  "Email received",
		Links: []EventLink{{
			Rel:      "source",
			Provider: "gmail",
			Label:    "Gmail",
			URL:      "https://mail.google.com/mail/u/user@example.com/#all/18f3a9c",
		}},
	})
	if err != nil {
		t.Fatalf("Publish link-only failed: %v", err)
	}
	if evLinkOnly.URL != "https://mail.google.com/mail/u/user@example.com/#all/18f3a9c" {
		t.Fatalf("expected top-level URL backfilled from links[0], got %q", evLinkOnly.URL)
	}

	slackWithPermalink := NormalizeEventLinks(&Event{
		Type:   "slack.message",
		Source: "slack:socket:work",
		URL:    "https://acme.slack.com/archives/C123/p1700000001000100",
		Links: []EventLink{{
			Rel:      "source",
			Provider: "slack",
			Label:    "Slack #eng",
			URL:      "https://acme.slack.com/archives/C123/p1700000001000100",
			AppURLs:  map[string]string{"default": "slack://channel?team=T123&id=C123&message=1700000001.000100"},
		}},
		Payload: map[string]any{
			"permalink": "https://acme.slack.com/archives/C123/p1700000001000100",
			"conversation": map[string]any{
				"permalink":   "https://acme.slack.com/archives/C123/p1700000001000100",
				"channel_url": "https://acme.slack.com/archives/C123",
			},
		},
	})
	if len(slackWithPermalink) != 1 || slackWithPermalink[0].AppURLs["default"] == "" {
		t.Fatalf("expected single Slack link preserving app_urls without bare channel duplicate, got %+v", slackWithPermalink)
	}

	slackChannelOnly := NormalizeEventLinks(&Event{
		Type:   "slack.message",
		Source: "slack:socket:work",
		Payload: map[string]any{
			"conversation": map[string]any{
				"channel_url": "https://acme.slack.com/archives/C123",
			},
		},
	})
	if len(slackChannelOnly) != 1 || slackChannelOnly[0].URL != "https://acme.slack.com/archives/C123" {
		t.Fatalf("expected channel_url fallback when no url or permalink exists, got %+v", slackChannelOnly)
	}
}

func TestMergeLinksCollapsesGenericGitHubActionsJobLinks(t *testing.T) {
	t.Parallel()

	links := MergeLinks(8, []EventLink{
		{Rel: "source", Provider: "github", Label: "CI", URL: "https://github.com/org/repo/actions/runs/50635657983/job/1"},
		{Rel: "source", Provider: "github", Label: "CI", URL: "https://github.com/org/repo/actions/runs/50635657983/job/2"},
		{Rel: "source", Provider: "github", Label: "CI", URL: "https://github.com/org/repo/actions/runs/50635657983/job/3"},
		{Rel: "source", Provider: "github", Label: "CI", URL: "https://github.com/org/repo/actions/runs/50635657983/job/4"},
		{Rel: "source", Provider: "github", Label: "CI Run", URL: "https://github.com/org/repo/actions/runs/50635657983/job/5"},
		{Rel: "source", Provider: "github", Label: "lint-go", URL: "https://github.com/org/repo/actions/runs/50635657983/job/6"},
	})

	if len(links) != 2 {
		t.Fatalf("expected 2 links (collapsed CI Run + lint-go), got %+v", links)
	}
	if links[0].URL != "https://github.com/org/repo/actions/runs/50635657983" || links[0].Label != "CI Run" {
		t.Fatalf("unexpected collapsed run link: %+v", links[0])
	}
	if links[1].URL != "https://github.com/org/repo/actions/runs/50635657983/job/6" || links[1].Label != "lint-go" {
		t.Fatalf("expected distinct labeled job link preserved, got %+v", links[1])
	}
}
