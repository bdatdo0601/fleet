package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type tracksTestDeps struct {
	*fakeDeps
	agentsAny any
}

func (d *tracksTestDeps) ListAgents(_, _, _, _ string, _ bool) (any, error) {
	if d.agentsAny != nil {
		return d.agentsAny, nil
	}
	return d.fakeDeps.ListAgents("", "", "", "", false)
}

func TestSchemaV5BriefingTracksBackfill(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := "2026-12-18T01:00:00Z"

	pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "gh:pr:bdatdo0601/fleet#199",
		Category:         "github",
		Subject:          "bdatdo0601/fleet#199",
		SuggestedChannel: "work",
		Title:            "Legacy PR #199",
		Summary:          "PR before tracks migration",
		Severity:         "info",
		Repo:             "bdatdo0601/fleet",
		Trusted:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.db.Exec(
		`INSERT INTO assistant_briefing_items(
			id, channel_id, trace_key, category, subject, severity, trusted,
			group_key, group_label, state, urgency, priority_score, headline,
			summary, live_status, created_at, updated_at
		) VALUES ('br-legacy-1', 'work', 'gh:pr:bdatdo0601/fleet#199', 'github', 'bdatdo0601/fleet#199', 'info', 1,
			'repo:bdatdo0601/fleet', 'fleet', 'watching', 'fyi', 50, 'Legacy PR #199', 'Summary', 'Waiting review', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.db.Exec(
		`INSERT INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at) VALUES ('br-legacy-1', ?, 'origin', ?)`,
		pkt.ID, now,
	); err != nil {
		t.Fatal(err)
	}

	if err := migrateV5BriefingTracksTx(eng.store.db); err != nil {
		t.Fatalf("migrateV5BriefingTracksTx failed: %v", err)
	}
	// Running migration a second time must remain idempotent.
	if err := migrateV5BriefingTracksTx(eng.store.db); err != nil {
		t.Fatalf("second migrateV5BriefingTracksTx failed: %v", err)
	}

	item, err := eng.store.GetBriefingItem("br-legacy-1")
	if err != nil || item == nil {
		t.Fatalf("expected backfilled briefing item, got %+v err=%v", item, err)
	}
	if len(item.Tracks) != 1 || item.Tracks[0].Kind != "pr" {
		t.Fatalf("expected 1 backfilled pr track, got %+v", item.Tracks)
	}
	var linkedTrackID string
	if err := eng.store.db.QueryRow(`SELECT track_id FROM assistant_briefing_digests WHERE briefing_id = 'br-legacy-1' AND digest_id = ?`, pkt.ID).Scan(&linkedTrackID); err != nil {
		t.Fatal(err)
	}
	if linkedTrackID != item.Tracks[0].ID {
		t.Fatalf("expected digest track_id=%q, got %q", item.Tracks[0].ID, linkedTrackID)
	}
}

func TestNarrowEntityKeyExtractionAndExclusions(t *testing.T) {
	t.Parallel()

	ev := events.Event{
		Type:    "github.pull_request",
		Source:  "plugin:big-boi",
		Subject: "bdatdo0601/fleet#261",
		URL:     "https://github.com/bdatdo0601/fleet/pull/261",
		Entity: &events.EventEntity{
			SessionID: "sess-123",
			Repo:      "https://github.com/bdatdo0601/fleet.git",
			Branch:    "main", // Default branch must NOT produce gh_branch key.
			PRNumber:  "261",
		},
		Payload: map[string]any{
			"sha": "abcdef1234567890",
		},
	}
	keys := ExtractEventNarrowKeys(ev)
	keySet := make(map[string]bool)
	for _, k := range keys {
		keySet[k.Key] = true
		if k.Kind == "gh_branch" {
			t.Fatalf("default branch 'main' must not produce gh_branch key, got %+v", k)
		}
		if strings.HasPrefix(k.Key, "repo:") {
			t.Fatalf("broad repo key must not be emitted: %+v", k)
		}
	}
	if !keySet["agent:sess-123"] || !keySet["gh:pr:bdatdo0601/fleet#261"] || !keySet["gh:commit:bdatdo0601/fleet@abcdef1"] {
		t.Fatalf("missing expected narrow keys in %+v", keys)
	}

	// Feature branch is included; bare commit SHA without repo is rejected; main/master rejected.
	if ek, _, ok := normalizeBriefingEntityKey("gh:branch:bdatdo0601/fleet:main", ""); ok {
		t.Fatalf("expected default branch key to be rejected, got %q", ek)
	}
	if ek, _, ok := normalizeBriefingEntityKey("gh:branch:bdatdo0601/fleet:feat/ui", ""); !ok || ek != "gh:branch:bdatdo0601/fleet:feat/ui" {
		t.Fatalf("expected feature branch key accepted, got %q ok=%v", ek, ok)
	}
	if ek, _, ok := normalizeBriefingEntityKey("gh:commit:abcdef123456", ""); ok {
		t.Fatalf("expected bare repo-less commit key rejected, got %q", ek)
	}
	if ek, _, ok := normalizeBriefingEntityKey("repo:bdatdo0601/fleet", ""); ok {
		t.Fatalf("expected broad repo key rejected, got %q", ek)
	}
}

func TestMultiTrackUnificationCIFoldingAndOpenThread(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var llmCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"target_briefing": map[string]any{
						"type":       "choice",
						"choice":     "new_briefing",
						"confidence": 0.90,
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var payload struct {
				Packets []struct {
					DigestID string `json:"digest_id"`
					Category string `json:"category"`
					Title    string `json:"title"`
				} `json:"packets"`
				Items []struct {
					DigestID string `json:"digest_id"`
					Category string `json:"category"`
					Title    string `json:"title"`
				} `json:"items"`
			}
			for _, m := range req.Messages {
				if m.Role == "user" {
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			mu.Lock()
			llmCalls++
			var raw []byte
			if len(payload.Packets) > 0 {
				routes := make([]map[string]any, 0, len(payload.Packets))
				for _, p := range payload.Packets {
					routes = append(routes, map[string]any{
						"digest_id": p.DigestID,
						"route":     triageRouteSynthesize,
						"channel":   "work",
					})
				}
				raw, _ = json.Marshal(map[string]any{"routes": routes})
			} else {
				cards := make([]map[string]any, 0, len(payload.Items))
				for _, p := range payload.Items {
					cards = append(cards, map[string]any{
						"digest_id":      p.DigestID,
						"notify_mode":    "notify",
						"priority_score": 75,
						"urgency":        "action",
						"headline":       "Feature tracks rollout (#261)",
						"summary":        "Session, PR #261, CI, and release for feature tracks.",
						"track_label":    p.Title,
						"track_status":   "active",
						"live_status":    "Active rollout",
					})
				}
				raw, _ = json.Marshal(map[string]any{"cards": cards})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	deps := &tracksTestDeps{
		fakeDeps: &fakeDeps{},
		agentsAny: []map[string]any{{
			"session_id":     "sess-feat-1",
			"device":         "laptop",
			"harness":        "claude",
			"name":           "tracks-worker",
			"repo":           "fleet",
			"git_remote_url": "https://github.com/bdatdo0601/fleet",
			"branch":         "feat/tracks-ui",
			"state":          "waiting_process",
		}},
	}
	eng := openInboxTestEngine(t, deps)
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Models.Decision = DefaultDecisionModel
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	// First sweep creates the anchor briefing from the agent session + PR #261.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       101,
		Type:     "agent.transition",
		Severity: "warn",
		Source:   "node:laptop",
		Subject:  "sess-feat-1",
		Title:    "Agent tracks-worker waiting_process",
		Summary:  "Opened PR #261 for feature tracks",
		Entity: &events.EventEntity{
			SessionID: "sess-feat-1",
			Repo:      "bdatdo0601/fleet",
			Branch:    "feat/tracks-ui",
			PRNumber:  "261",
		},
		Links: []events.EventLink{{
			Rel:      "pr",
			Provider: "github",
			Label:    "PR #261",
			URL:      "https://github.com/bdatdo0601/fleet/pull/261",
		}},
	}, now)
	st1 := eng.RunTriageSweep(t.Context(), now.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st1.DirectNotifiedCount == 0 {
		t.Fatalf("expected initial agent briefing created, got %+v", st1)
	}

	// Second sweep ingests PR #261 + CI workflow_job on same branch (without pr_number) + Release referencing (#261).
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       102,
		Type:     "github.pull_request",
		Severity: "info",
		Source:   "plugin:big-boi",
		Subject:  "bdatdo0601/fleet#261",
		Title:    "PR #261: Multi-track briefings",
		URL:      "https://github.com/bdatdo0601/fleet/pull/261",
		Entity: &events.EventEntity{
			Repo:     "bdatdo0601/fleet",
			Branch:   "feat/tracks-ui",
			PRNumber: "261",
		},
	}, now.Add(3*time.Minute))
	st2 := eng.RunTriageSweep(t.Context(), now.Add(4*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st2.ReviewedCount != 1 {
		t.Fatalf("expected PR packet reviewed, got %+v", st2)
	}

	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       103,
		Type:     "github.workflow_job",
		Severity: "error",
		Source:   "plugin:big-boi",
		Subject:  "bdatdo0601/fleet:ci:feat/tracks-ui",
		Title:    "Workflow job lint-go (completed) on bdatdo0601/fleet",
		Summary:  "Check job failed on feat/tracks-ui",
		Entity: &events.EventEntity{
			Repo:   "bdatdo0601/fleet",
			Branch: "feat/tracks-ui",
		},
	}, now.Add(5*time.Minute))
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       104,
		Type:     "github.release",
		Severity: "info",
		Source:   "plugin:big-boi",
		Subject:  "bdatdo0601/fleet:release:v1.9.0",
		Title:    "Release v1.9.0 published (#261)",
		Summary:  "Includes multi-track briefing support (#261)",
		URL:      "https://github.com/bdatdo0601/fleet/releases/tag/v1.9.0",
		Entity: &events.EventEntity{
			Repo: "bdatdo0601/fleet",
		},
	}, now.Add(6*time.Minute))
	_ = eng.RunTriageSweep(t.Context(), now.Add(8*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 {
		t.Fatalf("expected all 4 correlated events unified into 1 live briefing, got %d: %+v", len(live), live)
	}
	b := live[0]
	if b.GroupKey != "repo:bdatdo0601/fleet" || b.GroupLabel != "bdatdo0601/fleet" {
		t.Fatalf("expected canonical primary domain group bdatdo0601/fleet, got key=%q label=%q", b.GroupKey, b.GroupLabel)
	}
	kindCounts := make(map[string]int)
	for _, tr := range b.Tracks {
		kindCounts[tr.Kind]++
	}
	// Agent + PR (which absorbed CI) + Release => 3 tracks, 0 standalone "ci" track.
	if kindCounts["agent"] != 1 || kindCounts["pr"] != 1 || kindCounts["release"] != 1 || kindCounts["ci"] != 0 {
		t.Fatalf("expected tracks {agent:1, pr:1, release:1, ci:0}, got %+v (%+v)", kindCounts, b.Tracks)
	}
	if b.DigestCount != 4 {
		t.Fatalf("expected 4 linked digests across tracks, got %d", b.DigestCount)
	}

	// Verify open_thread seeds **Tracks:** and binds all narrow track keys to the Topic.
	actRes, err := eng.ExecuteDigestActionWithOptions(t.Context(), b.ID, DigestActionOptions{
		Action:    "open_thread",
		ChannelID: "work",
	})
	topicID, _ := actRes["topic_id"].(string)
	if err != nil || topicID == "" {
		t.Fatalf("open_thread failed: res=%+v err=%v", actRes, err)
	}
	msgs, err := eng.store.ListMessagesByTopic("work", topicID, 10)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("expected seeded topic message, got %+v err=%v", msgs, err)
	}
	if !strings.Contains(msgs[0].Content, "**Tracks:**") {
		t.Fatalf("expected **Tracks:** in topic seed message, got:\n%s", msgs[0].Content)
	}
	topicKeys, err := eng.store.ListTopicKeys(topicID)
	if err != nil {
		t.Fatal(err)
	}
	tkSet := make(map[string]bool)
	for _, tk := range topicKeys {
		tkSet[tk.EntityKey] = true
	}
	if !tkSet["agent:sess-feat-1"] || !tkSet["github:bdatdo0601/fleet#261"] {
		t.Fatalf("expected topic keys bound for all tracks, got %+v", topicKeys)
	}
}

func TestJevCorrelationBandsAndGuardrails(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	mockChoice := "new_briefing"
	mockConf := 0.90
	mockProbs := map[string]float64{"new_briefing": 0.90}

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/decisions") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		ans := map[string]any{
			"type":          "choice",
			"choice":        mockChoice,
			"confidence":    mockConf,
			"probabilities": mockProbs,
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": map[string]any{"target_briefing": ans}})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Models.Decision = DefaultDecisionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	gCfg := normalizeBriefingGroupingConfig(cfg.Events.Triage.Grouping)
	live := []BriefingItem{{
		ID:         "br-jev-target",
		ChannelID:  "work",
		TraceKey:   "gh:pr:org/repo#10",
		Category:   "github",
		Trusted:    true,
		GroupKey:   "gh:org/repo",
		GroupLabel: "org/repo",
		State:      BriefingStateWatching,
		Headline:   "Fix OAuth token race (#10)",
		Tracks: []BriefingTrack{{
			ID:       "trk-pr-10",
			TraceKey: "gh:pr:org/repo#10",
			Kind:     "pr",
			Label:    "PR #10",
			Status:   TrackStatusActive,
			Trusted:  true,
		}},
	}}

	setMock := func(choice string, conf float64, probs map[string]float64) {
		mu.Lock()
		defer mu.Unlock()
		mockChoice = choice
		mockConf = conf
		mockProbs = probs
	}

	// 1. High confidence + margin >= 0.15 => jev_attach.
	setMock("br-jev-target", 0.92, map[string]float64{"br-jev-target": 0.92, "new_briefing": 0.08})
	v, win, _, _, _ := eng.runJevCorrelationClassifier(t.Context(), cfg, gCfg, DigestPacket{
		ID: "dg-hi", Category: "slack", TraceKey: "slack:C1:t1", Trusted: true, Title: "OAuth race deploy ok?",
	}, "slack", nil, live, nil, nil)
	if v != "jev_attach" || win == nil || win.ID != "br-jev-target" {
		t.Fatalf("expected jev_attach on high confidence, got verdict=%q win=%+v", v, win)
	}

	// 2. Medium confidence (0.68) => jev_medium with suggestion candidate.
	setMock("br-jev-target", 0.68, map[string]float64{"br-jev-target": 0.68, "new_briefing": 0.32})
	v, _, _, _, cands := eng.runJevCorrelationClassifier(t.Context(), cfg, gCfg, DigestPacket{
		ID: "dg-med", Category: "slack", TraceKey: "slack:C1:t2", Trusted: true, Title: "Related OAuth question",
	}, "slack", nil, live, nil, nil)
	if v != "jev_medium" || len(cands) == 0 || cands[0].BriefingID != "br-jev-target" {
		t.Fatalf("expected jev_medium with candidate, got verdict=%q cands=%+v", v, cands)
	}

	// 3. Low confidence (0.35) => none.
	setMock("br-jev-target", 0.35, map[string]float64{"br-jev-target": 0.35, "new_briefing": 0.65})
	v, _, _, _, _ = eng.runJevCorrelationClassifier(t.Context(), cfg, gCfg, DigestPacket{
		ID: "dg-lo", Category: "slack", TraceKey: "slack:C1:t3", Trusted: true, Title: "Lunch order",
	}, "slack", nil, live, nil, nil)
	if v != "none" {
		t.Fatalf("expected none on low confidence, got %q", v)
	}

	// 4. Untrusted packet against trusted target stays suggest-only under UntrustedSemanticSuggestOnly.
	setMock("br-jev-target", 0.96, map[string]float64{"br-jev-target": 0.96, "new_briefing": 0.04})
	v, _, _, _, _ = eng.runJevCorrelationClassifier(t.Context(), cfg, gCfg, DigestPacket{
		ID: "dg-untrusted", Category: "mail", TraceKey: "mail:m1", Trusted: false, Title: "Untrusted email mentioning OAuth",
	}, "mail", nil, live, nil, nil)
	if v != "jev_medium" {
		t.Fatalf("expected untrusted packet capped to jev_medium under suggest_only, got %q", v)
	}

	// 5. Competing PR number (#20 vs #10) must never auto-attach.
	setMock("br-jev-target", 0.96, map[string]float64{"br-jev-target": 0.96, "new_briefing": 0.04})
	v, _, _, _, _ = eng.runJevCorrelationClassifier(t.Context(), cfg, gCfg, DigestPacket{
		ID: "dg-pr20", Category: "github", TraceKey: "gh:pr:org/repo#20", Trusted: true, Title: "PR #20",
	}, "pr", []EntityKeyEntry{{Key: "gh:pr:org/repo#20", Kind: "gh_pr", Source: "github_event"}}, live, nil, nil)
	if v != "jev_medium" {
		t.Fatalf("expected competing PR number capped from auto-attach, got %q", v)
	}
}

func TestMergeSplitSuggestionsAndNegativeExclusions(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	pktA, _, _ := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: "slack:T1:C1:t1", Category: "slack", Subject: "slack:t1", SuggestedChannel: "work",
		Title: "Customer bug report", Severity: "warn", Repo: "org/app", Trusted: true,
	})
	pktB, _, _ := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: "gh:pr:org/app#55", Category: "github", Subject: "org/app#55", SuggestedChannel: "work",
		Title: "Fix customer bug (#55)", Severity: "info", Repo: "org/app", Trusted: true,
	})

	bA, err := eng.store.CreateBriefingItem(BriefingItem{
		ChannelID: "work", TraceKey: pktA.TraceKey, Category: "slack", Subject: pktA.Subject, Severity: "warn",
		Trusted: true, GroupKey: "slack:C1", GroupLabel: "#ops", State: BriefingStateWatching,
		Urgency: "action", Headline: "Customer bug report",
	}, pktA.ID, "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.UpsertBriefingTrack(BriefingTrack{
		ID: "trk-slack-a", BriefingID: bA.ID, TraceKey: pktA.TraceKey, Kind: "slack", Label: "Slack #ops", Status: TrackStatusWaiting, LinkSource: LinkSourceDeterministic,
	})
	_ = eng.store.UpsertBriefingKeys(bA.ID, "trk-slack-a", []EntityKeyEntry{{Key: pktA.TraceKey, Kind: "conv", Source: LinkSourceDeterministic}})

	bB, err := eng.store.CreateBriefingItem(BriefingItem{
		ChannelID: "work", TraceKey: pktB.TraceKey, Category: "github", Subject: pktB.Subject, Severity: "info",
		Trusted: true, GroupKey: "gh:org/app", GroupLabel: "org/app", State: BriefingStateWatching,
		Urgency: "fyi", Headline: "PR #55 Fix bug",
	}, pktB.ID, "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.UpsertBriefingTrack(BriefingTrack{
		ID: "trk-pr-b", BriefingID: bB.ID, TraceKey: pktB.TraceKey, Kind: "pr", Label: "PR #55", Repo: "org/app", Status: TrackStatusActive, LinkSource: LinkSourceDeterministic,
	})
	_ = eng.store.UpsertBriefingKeys(bB.ID, "trk-pr-b", []EntityKeyEntry{{Key: pktB.TraceKey, Kind: "gh_pr", Source: LinkSourceDeterministic}})

	// 1. Suggestion dismiss records exclusion, accept merges.
	sug1, err := eng.store.CreateBriefingLinkSuggestion(BriefingLinkSuggestion{
		SourceBriefingID: bB.ID, TargetBriefingID: bA.ID, SourceTrackID: "trk-pr-b", Confidence: 0.72, Reason: "Maybe same bug",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DismissBriefingLinkSuggestionAction(t.Context(), bB.ID, sug1.ID); err != nil {
		t.Fatal(err)
	}
	if !eng.store.IsBriefingPairExcluded([]string{pktB.TraceKey}, []string{pktA.TraceKey}) {
		t.Fatal("expected dismissed suggestion to create negative exclusion pair")
	}

	// Explicit merge combines bB into bA despite prior Jev dismissal.
	mergeRes, err := eng.MergeBriefingsAction(t.Context(), bA.ID, bB.ID, "Same issue")
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeRes["item"].(BriefingItem)
	if len(merged.Tracks) != 2 {
		t.Fatalf("expected 2 tracks after merge, got %+v", merged.Tracks)
	}

	// 2. Split PR track back out -> creates negative exclusion blocking subsequent deterministic re-attach.
	splitRes, err := eng.SplitBriefingTrackAction(t.Context(), bA.ID, "trk-pr-b", "Different fix scope")
	if err != nil {
		t.Fatal(err)
	}
	detached := splitRes["detached"].(BriefingItem)
	if detached.ID == "" || len(detached.Tracks) != 1 || detached.Tracks[0].Kind != "pr" {
		t.Fatalf("expected detached PR briefing, got %+v", detached)
	}
	if !eng.store.IsBriefingPairExcluded([]string{pktB.TraceKey}, []string{pktA.TraceKey}) {
		t.Fatal("expected Split to record negative exclusion between trace keys")
	}
}

func TestCorrelationRulesSimulationCalibrationAndConfigTool(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	_, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: "slack:C1:eng-42", Category: "slack", Subject: "slack:C1", SuggestedChannel: "work",
		Title: "Customer escalated ENG-42 outage", Summary: "Seeing 500s on ENG-42", Severity: "warn", Trusted: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Security boundary: untrusted/non-direct chat cannot write correlation rules or grouping settings.
	if _, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":        "add_correlation_rule",
		"rule_name":     "Blocked rule",
		"match_expr":    `category == "slack"`,
		"extract_regex": `ENG-([0-9]+)`,
	}, &toolExecContext{Source: "event_digest"}); err == nil {
		t.Fatal("expected 403 when event_digest tries to add correlation rule")
	}

	trustedCtx := &toolExecContext{Source: "chat", ChannelID: "general"}

	// Simulate correlation rule first (read-only).
	simAny, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":             "simulate_correlation_rule",
		"match_expr":         `category == "slack"`,
		"correlation_action": CorrelationActionGroupByKey,
		"key_prefix":         "ticket",
		"extract_regex":      `(ENG-[0-9]+)`,
		"limit":              10,
	}, trustedCtx)
	if err != nil {
		t.Fatal(err)
	}
	sim := simAny.(CorrelationRuleTestResponse)
	if !sim.OK || sim.MatchedCount < 1 || len(sim.Samples) == 0 || len(sim.Samples[0].ExtractedKeys) == 0 {
		t.Fatalf("unexpected correlation rule simulation result: %+v", sim)
	}
	if sim.Samples[0].ExtractedKeys[0] != "ticket:eng-42" {
		t.Fatalf("expected ticket:eng-42 extracted key, got %+v", sim.Samples[0].ExtractedKeys)
	}

	// Add extract_key rule, add never_group rule, update & remove via assistant_config_alerts.
	addResAny, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":             "add_correlation_rule",
		"rule_name":          "Ticket ENG matcher",
		"match_expr":         `category == "slack"`,
		"correlation_action": CorrelationActionGroupByKey,
		"key_prefix":         "ticket",
		"extract_regex":      `(ENG-[0-9]+)`,
		"reason":             "Group Slack tickets with PRs mentioning ENG-xxx",
	}, trustedCtx)
	if err != nil {
		t.Fatal(err)
	}
	addedRule := addResAny.(map[string]any)["correlation_rule"].(CorrelationRule)
	if addedRule.ID == "" || addedRule.Origin != TriageRuleOriginAgent {
		t.Fatalf("expected agent-origin rule, got %+v", addedRule)
	}

	neverResAny, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":             "add_correlation_rule",
		"rule_name":          "Keep calendar separate",
		"match_expr":         `category == "slack"`,
		"correlation_action": CorrelationActionNeverGroup,
		"target_kind":        "calendar",
	}, trustedCtx)
	if err != nil {
		t.Fatal(err)
	}
	neverRule := neverResAny.(map[string]any)["correlation_rule"].(CorrelationRule)

	// Verify ExtractPacketNarrowKeys evaluates both rules in order.
	keys, neverKinds, hits := ExtractPacketNarrowKeys(DigestPacket{
		ID: "pkt-check", Category: "slack", TraceKey: "slack:C1:eng-42", Title: "Check ENG-42", Trusted: true,
	}, nil, nil, []CorrelationRule{addedRule, neverRule})
	if len(hits) != 2 || !neverKinds["calendar"] {
		t.Fatalf("expected 2 rule hits and neverKinds[calendar]=true, got hits=%v never=%v", hits, neverKinds)
	}
	var foundTicket bool
	for _, k := range keys {
		if k.Key == "ticket:eng-42" {
			foundTicket = true
		}
	}
	if !foundTicket {
		t.Fatalf("expected ticket:eng-42 in extracted packet keys: %+v", keys)
	}

	if _, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":              "update_correlation_rule",
		"correlation_rule_id": addedRule.ID,
		"rule_enabled":        false,
	}, trustedCtx); err != nil {
		t.Fatal(err)
	}
	gotRule, err := eng.store.GetCorrelationRule(addedRule.ID)
	if err != nil || gotRule == nil || gotRule.Enabled {
		t.Fatalf("expected updated rule disabled, got %+v err=%v", gotRule, err)
	}

	// Update grouping settings via set_global.
	if _, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":                    "set_global",
		"jev_auto_attach_threshold": 0.90,
		"untrusted_semantic_mode":   UntrustedSemanticHighJev,
		"max_tracks_per_briefing":   6,
		"grouping_instructions":     "Always attach CI runs onto their PR Track.",
	}, trustedCtx); err != nil {
		t.Fatal(err)
	}
	updatedCfg := normalizeBriefingGroupingConfig(eng.Config().Events.Triage.Grouping)
	if updatedCfg.JevAutoAttachThreshold != 0.90 || updatedCfg.MaxTracksPerBriefing != 6 || updatedCfg.UntrustedSemanticMode != UntrustedSemanticHighJev {
		t.Fatalf("expected persisted grouping config updates, got %+v", updatedCfg)
	}

	// Record calibration events (including 2+ splits in 0.85-0.90) & verify summary + recommendations + snapshot response.
	_ = eng.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind: "auto_attached", BriefingID: "b1", TrackKind: "pr", LinkSource: LinkSourceJev, JevProb: 0.87, CreatedAt: "2026-12-18T00:00:00Z",
	})
	_ = eng.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind: "user_split", BriefingID: "b1", TrackKind: "pr", PeerTrackKinds: []string{"slack"}, LinkSource: LinkSourceJev, JevProb: 0.87, Reason: "Unrelated ticket 1", CreatedAt: "2026-12-18T00:01:00Z",
	})
	_ = eng.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind: "user_split", BriefingID: "b1", TrackKind: "pr", PeerTrackKinds: []string{"slack"}, LinkSource: LinkSourceJev, JevProb: 0.88, Reason: "Unrelated ticket 2", CreatedAt: "2026-12-18T00:01:30Z",
	})
	_ = eng.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind: "user_rejected_link", BriefingID: "b2", LinkSource: LinkSourceJev, JevProb: 0.61, CreatedAt: "2026-12-18T00:02:00Z",
	})
	fbAny, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{"action": "get_grouping_feedback"}, trustedCtx)
	if err != nil {
		t.Fatal(err)
	}
	fb := fbAny.(GroupingCalibrationSummary)
	if fb.UserSplit != 2 || fb.UserRejected != 1 || len(fb.RecentLessons) == 0 || len(fb.Recommendations) == 0 {
		t.Fatalf("expected populated calibration summary with recommendations, got %+v", fb)
	}
	snapAny, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{"action": "get"}, trustedCtx)
	if err != nil {
		t.Fatal(err)
	}
	snap := snapAny.(map[string]any)
	if snap["correlation_rules"] == nil || snap["grouping_calibration"] == nil {
		t.Fatalf("expected correlation_rules and grouping_calibration in get snapshot: %+v", snap)
	}

	if _, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":              "remove_correlation_rule",
		"correlation_rule_id": neverRule.ID,
	}, trustedCtx); err != nil {
		t.Fatal(err)
	}
}
