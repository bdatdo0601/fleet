package events

import (
	"testing"
	"time"
)

func TestCompilePluginStreamExprFilteringMutesAndFormatting(t *testing.T) {
	t.Parallel()

	cfg := PluginStreamConfig{
		Sources: []string{"github.*", "bluesky.*", "bigboi.*"},
		Mutes: []PluginStreamMute{
			{
				ID:   "mute-bots",
				Expr: `actor matches "\\[bot\\]$" || title contains "dependabot"`,
			},
			{
				ID:    "mute-expired",
				Expr:  `type == "github.release.published"`,
				Until: "2020-01-01T00:00:00Z",
			},
		},
		Rules: []PluginStreamRule{
			{
				ID:       "rule-merged-pr",
				Name:     "Shipped PRs",
				Action:   StreamActionAllow,
				Priority: 60,
				Expr:     `type == "github.pr.merged" && !repo_private`,
			},
			{
				ID:       "rule-release",
				Name:     "Releases",
				Action:   StreamActionAllow,
				Priority: 60,
				Expr:     `type == "github.release.published" || (type == "github.release" && payload["action"] == "published")`,
			},
			{
				ID:       "rule-bluesky",
				Name:     "Bluesky",
				Action:   StreamActionAllow,
				Priority: 50,
				Expr:     `type startsWith "bluesky."`,
			},
		},
	}

	compiled, err := CompilePluginStream(cfg)
	if err != nil {
		t.Fatalf("CompilePluginStream failed: %v", err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// 1. Valid merged PR -> formatted clean headline + summary.
	prEv := Event{
		ID:        101,
		Type:      "github.pr.merged",
		Source:    "github:webhook",
		Actor:     "bdatdo0601",
		Subject:   "github:bdatdo0601/big-boi#155",
		Title:     "PR #155 merged (bdatdo0601/big-boi)",
		Summary:   "fix(bluesky): align plugin_pull response contract",
		CreatedAt: "2026-12-10T11:30:00Z",
		Payload: map[string]any{
			"repo":         "bdatdo0601/big-boi",
			"repo_private": false,
			"url":          "https://github.com/bdatdo0601/big-boi/pull/155",
		},
	}
	item, keep, _ := compiled.Evaluate(prEv, now)
	if !keep {
		t.Fatalf("expected merged PR event to pass")
	}
	if item.DisplayLabel != "Shipped" || item.DisplaySource != "big-boi" || item.Title != "Align plugin_pull response contract" || item.Summary != "Merged PR #155 in big-boi" {
		t.Fatalf("unexpected formatted PR item: %+v", item)
	}

	// 2. Private repo PR -> blocked fail-closed.
	privEv := prEv
	privEv.ID = 102
	privEv.Payload = map[string]any{"repo": "bdatdo0601/secret", "repo_private": true}
	if _, keepPriv, _ := compiled.Evaluate(privEv, now); keepPriv {
		t.Fatalf("expected private repo event to be rejected")
	}

	// 3. Bot PR -> suppressed by mute rule.
	botEv := prEv
	botEv.ID = 103
	botEv.Actor = "dependabot[bot]"
	if _, keepBot, _ := compiled.Evaluate(botEv, now); keepBot {
		t.Fatalf("expected bot event to be muted")
	}

	// 4. Expired mute on release does not block release.
	relEv := Event{
		ID:        104,
		Type:      "github.release.published",
		Source:    "github:webhook",
		Subject:   "github:bdatdo0601/fleet",
		Title:     "Release v2.3.0 published (bdatdo0601/fleet)",
		Summary:   "## Highlights\n- Added `expr` filtering",
		CreatedAt: "2026-12-10T11:45:00Z",
		Payload:   map[string]any{"repo": "bdatdo0601/fleet", "repo_private": false},
	}
	relItem, keepRel, _ := compiled.Evaluate(relEv, now)
	if !keepRel || relItem.DisplayLabel != "Release" || relItem.Title != "Released fleet v2.3.0" {
		t.Fatalf("expected release allowed and formatted, got keep=%v item=%+v", keepRel, relItem)
	}
	// Also test bigboi.github.* formatting & public kind mapping.
	bbCfg := PluginStreamConfig{
		Rules: []PluginStreamRule{
			{ID: "bb-pr", Action: StreamActionAllow, Priority: 100, Expr: `type == "bigboi.github.pr.merged" && !repo_private`},
			{ID: "bb-rel", Action: StreamActionAllow, Priority: 95, Expr: `type == "bigboi.github.release" && !repo_private`},
		},
	}
	bbCompiled, err := CompilePluginStream(bbCfg)
	if err != nil {
		t.Fatalf("CompilePluginStream failed: %v", err)
	}
	bbPR, keepBBPR, _ := bbCompiled.Evaluate(Event{
		ID:        106,
		Type:      "bigboi.github.pr.merged",
		Source:    "github",
		Title:     "PR #192 closed (bdatdo0601/big-boi)",
		Summary:   "fix: unify github source",
		CreatedAt: "2026-12-14T11:00:00Z",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	}, now)
	if !keepBBPR || bbPR.Kind != "github.pr.merged" || bbPR.DisplayLabel != "Shipped" || bbPR.Title != "Unify github source" {
		t.Fatalf("unexpected bigboi.github.pr.merged projection: keep=%v item=%+v", keepBBPR, bbPR)
	}
	bbRel, keepBBRel, _ := bbCompiled.Evaluate(Event{
		ID:        107,
		Type:      "bigboi.github.release",
		Source:    "github",
		Title:     "Release v3.0.0 published (bdatdo0601/big-boi)",
		Summary:   "Unified GitHub release",
		CreatedAt: "2026-12-14T11:05:00Z",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	}, now)
	if !keepBBRel || bbRel.Kind != "github.release.published" || bbRel.DisplayLabel != "Release" || bbRel.Title != "Released big-boi v3.0.0" {
		t.Fatalf("unexpected bigboi.github.release projection: keep=%v item=%+v", keepBBRel, bbRel)
	}

	// 5. Unsubscribed / unmatched type (agent.transition) -> dropped fail-closed.
	if _, keepAgent, _ := compiled.Evaluate(Event{ID: 105, Type: "agent.transition", Source: "agents", Title: "Working"}, now); keepAgent {
		t.Fatalf("expected unmatched internal event to be dropped")
	}
}

func TestCompiledPluginStreamBurstAggregationAndTemplates(t *testing.T) {
	t.Parallel()

	cfg := PluginStreamConfig{
		Aggregate: &PluginStreamAggregate{WindowSeconds: 300, MaxBullets: 3},
		Rules: []PluginStreamRule{
			{
				ID:        "rule-pr-digest",
				Name:      "PR Digest",
				Action:    StreamActionAllow,
				Priority:  60,
				Expr:      `type == "github.pr.merged" && !repo_private`,
				Aggregate: true,
				GroupBy:   "repo",
				Label:     "Shipped Batch",
				Title:     `{{.Title}} [{{.RepoShort}}]`,
			},
			{
				ID:       "rule-bluesky",
				Name:     "Bluesky Notes",
				Action:   StreamActionAllow,
				Priority: 50,
				Expr:     `type == "bluesky.post"`,
			},
		},
	}
	compiled, err := CompilePluginStream(cfg)
	if err != nil {
		t.Fatalf("CompilePluginStream failed: %v", err)
	}
	evts := []Event{
		{ID: 1, Type: "github.pr.merged", Source: "github:webhook", Title: "Add S3 live sync", CreatedAt: "2026-12-10T10:00:00Z", Payload: map[string]any{"repo": "bdatdo0601/big-boi"}},
		{ID: 2, Type: "github.pr.merged", Source: "github:webhook", Title: "Add AppSync reconnect", CreatedAt: "2026-12-10T10:02:00Z", Payload: map[string]any{"repo": "bdatdo0601/big-boi"}},
		{ID: 3, Type: "bluesky.post", Source: "bluesky", Title: "Testing real-time stream", Summary: "Testing real-time stream", CreatedAt: "2026-12-10T10:03:00Z"},
	}

	projected := compiled.ProjectBatch(evts, time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC))
	if len(projected) != 2 {
		t.Fatalf("expected 1 bluesky + 1 coalesced PR digest, got %d: %+v", len(projected), projected)
	}
	if projected[0].RawType != "bluesky.post" || projected[0].DisplaySource != "Bluesky" || projected[0].Summary != "" {
		t.Fatalf("unexpected bluesky projection: %+v", projected[0])
	}
	agg := projected[1]
	if agg.Count != 2 || len(agg.Bullets) != 2 || agg.DisplayLabel != "Shipped Batch" {
		t.Fatalf("unexpected aggregated PR digest: %+v", agg)
	}
}

func TestCompilePluginStreamValidationErrors(t *testing.T) {
	t.Parallel()
	if _, err := CompileEventExpr(`type == "unterminated`); err == nil {
		t.Fatal("expected expr compile syntax error")
	}
	if _, err := CompilePluginStream(PluginStreamConfig{
		Rules: []PluginStreamRule{{ID: "r1", Action: "invalid", Expr: "true"}},
	}); err == nil {
		t.Fatal("expected invalid action error")
	}
	if _, err := CompilePluginStream(PluginStreamConfig{
		Mutes: []PluginStreamMute{{ID: "m1", Expr: "true", Until: "not-a-date"}},
	}); err == nil {
		t.Fatal("expected invalid mute until error")
	}
}

func TestCompiledPluginStreamExcludePrivateVisibility(t *testing.T) {
	t.Parallel()

	cfg := PluginStreamConfig{
		Rules: []PluginStreamRule{
			{
				ID:       "rule-portfolio",
				Name:     "Portfolio Updated",
				Action:   StreamActionAllow,
				Priority: 90,
				Expr:     `type == "bigboi.portfolio.updated"`,
			},
			{
				ID:           "rule-ref-private-ok",
				Name:         "All References",
				Action:       StreamActionAllow,
				Priority:     80,
				AllowPrivate: true,
				Expr:         `type == "bigboi.reference.saved"`,
			},
		},
	}
	compiled, err := CompilePluginStream(cfg)
	if err != nil {
		t.Fatalf("CompilePluginStream failed: %v", err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// Private visibility event blocked when rule does not allow_private.
	if _, keep, _ := compiled.Evaluate(Event{
		ID:      1,
		Type:    "bigboi.portfolio.updated",
		Source:  "plugin:big-boi",
		Title:   "Updated master portfolio",
		Payload: map[string]any{"visibility": "private"},
	}, now); keep {
		t.Fatal("expected visibility=private event to be excluded when exclude_private is true")
	}

	// Public visibility event allowed and formatted cleanly.
	item, keep, _ := compiled.Evaluate(Event{
		ID:      2,
		Type:    "bigboi.portfolio.updated",
		Source:  "plugin:big-boi",
		Title:   "Updated master portfolio",
		Payload: map[string]any{"visibility": "public"},
	}, now)
	if !keep || item.DisplayLabel != "Portfolio" || item.DisplaySource != "Big Boi" {
		t.Fatalf("expected public portfolio event allowed, got keep=%v item=%+v", keep, item)
	}

	// Explicit allow_private rule still allows visibility=private.
	if _, keepPrivAllowed, _ := compiled.Evaluate(Event{
		ID:      3,
		Type:    "bigboi.reference.saved",
		Source:  "plugin:big-boi",
		Title:   "Private bookmark",
		Payload: map[string]any{"visibility": "private"},
	}, now); !keepPrivAllowed {
		t.Fatal("expected allow_private=true rule to allow visibility=private event")
	}
}

func TestCanonicalEventTypeAndGenericPluginNamespaces(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"bigboi.github.pr.merged", "github.pr.merged"},
		{"acme.github.release.published", "github.release.published"},
		{"acme.imessage.message", "imessage.message"},
		{"myplugin.signal.received", "signal.received"},
		{"myplugin.vault.wiki.handoff", "vault.wiki.handoff"},
		{"myplugin.interest.article", "interest.article"},
		{"myplugin.gsuite.email.received", "gsuite.email.received"},
		{"myplugin.portfolio.updated", "portfolio.updated"},
		{"myplugin.post.published", "post.published"},
		{"github.pr.merged", "github.pr.merged"},
		{"agent.session.started", "agent.session.started"},
		{"custom.unrecognized.event", "custom.unrecognized.event"},
	}
	for _, tc := range cases {
		if got := CanonicalEventType(tc.in); got != tc.want {
			t.Fatalf("CanonicalEventType(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if kind := NormalizeEventKind("", "acme.imessage.message", nil); kind != EventKindConversation {
		t.Fatalf("NormalizeEventKind(acme.imessage.message) = %q, want %q", kind, EventKindConversation)
	}
	if src := formatStreamEventSource("plugin:my-plugin", ""); src != "My Plugin" {
		t.Fatalf("formatStreamEventSource(plugin:my-plugin) = %q, want %q", src, "My Plugin")
	}
	if src := formatStreamEventSource("plugin:big-boi", ""); src != "Big Boi" {
		t.Fatalf("formatStreamEventSource(plugin:big-boi) = %q, want %q", src, "Big Boi")
	}
	if pub := defaultStreamPublicKind("acme.post.published"); pub != "blog.published" {
		t.Fatalf("defaultStreamPublicKind(acme.post.published) = %q, want blog.published", pub)
	}
	if lbl := streamTypeDisplayLabel("acme.thought.posted"); lbl != "Note" {
		t.Fatalf("streamTypeDisplayLabel(acme.thought.posted) = %q, want Note", lbl)
	}
}
