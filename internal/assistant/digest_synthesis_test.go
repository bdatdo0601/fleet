package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestDigestSynthesisLocalQwen3AutoAndFallback(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		localCalls     int
		localFail500   bool
		localSawThinkF bool
		cloudSynth     int
		triageCards    []map[string]any
	)

	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		localCalls++
		fail := localFail500
		if tv, ok := req["think"].(bool); ok && !tv {
			localSawThinkF = true
		}
		mu.Unlock()
		if fail {
			http.Error(w, `{"error":"local ollama down"}`, http.StatusInternalServerError)
			return
		}

		// Extract items and return Qwen3 output wrapped in <think>...</think> and code fence.
		msgs, _ := req["messages"].([]any)
		var userContent string
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if strVal(mm["role"]) == "user" {
				userContent = strVal(mm["content"])
			}
		}
		var payload struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		start := strings.IndexByte(userContent, '{')
		end := strings.LastIndexByte(userContent, '}')
		if start >= 0 && end > start {
			_ = json.Unmarshal([]byte(userContent[start:end+1]), &payload)
		}
		briefs := make([]map[string]any, 0, len(payload.Items))
		for _, it := range payload.Items {
			briefs = append(briefs, map[string]any{
				"id":            it.ID,
				"title":         "PR #42 needs review",
				"summary":       "Alice requested your review on PR #42 after fixing tests.",
				"situation":     "PR #42 in org/repo hit a test failure earlier.",
				"task":          "Verify the test fix and approve PR #42.",
				"action":        "Alice pushed a fix and requested review.",
				"result":        "Unit tests passed on latest commit.",
				"current_state": "action_needed",
				"state_detail":  "Waiting on your review of PR #42",
			})
		}
		raw, _ := json.Marshal(map[string]any{"briefs": briefs})
		content := "<think>\nSynthesizing carefully...\n</think>\n```json\n" + string(raw) + "\n```"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		})
	}))
	defer localSrv.Close()

	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var userContent string
		for _, m := range req.Messages {
			if m.Role == "user" {
				userContent = m.Content
			}
		}
		var generic map[string]any
		start := strings.IndexByte(userContent, '{')
		end := strings.LastIndexByte(userContent, '}')
		if start >= 0 && end > start {
			_ = json.Unmarshal([]byte(userContent[start:end+1]), &generic)
		}
		if strVal(generic["task"]) == "digest_synthesis" {
			mu.Lock()
			cloudSynth++
			mu.Unlock()
			rawItems, _ := generic["items"].([]any)
			briefs := make([]map[string]any, 0, len(rawItems))
			for _, ri := range rawItems {
				im, _ := ri.(map[string]any)
				briefs = append(briefs, map[string]any{
					"id":            strVal(im["id"]),
					"title":         "Cloud synthesized digest",
					"summary":       "Fallback synthesis from cloud observer model.",
					"situation":     "Local synthesis failed.",
					"current_state": "needs_reply",
					"state_detail":  "Cloud fallback needs reply",
				})
			}
			raw, _ := json.Marshal(map[string]any{"briefs": briefs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
			})
			return
		}

		rawCards, _ := generic["cards"].([]any)
		var decs []map[string]any
		mu.Lock()
		triageCards = nil
		for _, rc := range rawCards {
			cm, _ := rc.(map[string]any)
			triageCards = append(triageCards, cm)
			decs = append(decs, map[string]any{
				"id":      strVal(cm["id"]),
				"action":  "defer",
				"channel": "general",
			})
		}
		mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer cloudSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = cloudSrv.URL + "/v1"
	cfg.APIKey = "test-cloud-key"
	cfg.Models.Observer = "openrouter/anthropic/claude-haiku-4.5"
	cfg.LocalLLM = LocalLLMConfig{
		Enabled: true,
		BaseURL: localSrv.URL + "/v1",
		Model:   "qwen3:8b",
	}
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#42", "Review PR #42", "Tests green", "digest", []events.Event{
		{ID: 101, Type: "github.pr.review_requested", Severity: "warn", Source: "github", Actor: "alice", Subject: "github:org/repo#42", Title: "Review PR #42", Summary: "Unit tests passed"},
	}, "warn"); err != nil {
		t.Fatal(err)
	}

	// 1. Auto mode picks local/default (qwen3:8b), sends think=false, strips <think>, persists brief, passes brief to Triage.
	st1 := eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st1.ReviewedCount != 1 {
		t.Fatalf("expected 1 reviewed digest, got %+v", st1)
	}
	mu.Lock()
	sawThinkF := localSawThinkF
	gotLocalCalls := localCalls
	gotCloudSynth := cloudSynth
	capturedCards := slices.Clone(triageCards)
	mu.Unlock()
	if gotLocalCalls != 1 || !sawThinkF || gotCloudSynth != 0 {
		t.Fatalf("expected 1 local qwen3 call with think=false and 0 cloud synth calls; got local=%d think=%v cloud=%d", gotLocalCalls, sawThinkF, gotCloudSynth)
	}
	if len(capturedCards) != 1 || capturedCards[0]["brief"] == nil {
		t.Fatalf("expected synthesized brief passed into Triage payload, got %+v", capturedCards)
	}
	openItems, _ := eng.ListDigestItems(DigestStatusOpen, "", "", 10)
	if len(openItems) != 1 || openItems[0].Brief == nil {
		t.Fatalf("expected persisted DigestBrief on open digest, got %+v", openItems)
	}
	b := openItems[0].Brief
	if b.Model != "local/qwen3:8b" || b.CurrentState != "action_needed" || b.Revision != 1 || b.Situation == "" || b.StateDetail == "" {
		t.Fatalf("unexpected persisted DigestBrief: %+v", b)
	}

	// 2. Auto mode falls back to cloud observer model when local fails.
	mu.Lock()
	localFail500 = true
	mu.Unlock()
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#43", "Fallback PR", "", "digest", []events.Event{
		{ID: 102, Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#43", Title: "Fallback PR"},
	}, "info"); err != nil {
		t.Fatal(err)
	}
	st2 := eng.RunTriageSweep(t.Context(), t0.Add(6*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st2.ReviewedCount == 0 {
		t.Fatalf("expected triage sweep to review item after cloud fallback, got %+v", st2)
	}
	mu.Lock()
	gotCloudAfterAutoFail := cloudSynth
	mu.Unlock()
	if gotCloudAfterAutoFail != 1 {
		t.Fatalf("expected auto mode to fall back to cloud synthesis once, got %d", gotCloudAfterAutoFail)
	}

	// 3. Explicit local/qwen3:8b NEVER falls back to cloud on local failure, and Triage still proceeds cleanly.
	cfg.Events.Triage.DigestModel = "local/qwen3:8b"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#44", "Strict local PR", "", "digest", []events.Event{
		{ID: 103, Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#44", Title: "Strict local PR"},
	}, "info"); err != nil {
		t.Fatal(err)
	}
	st3 := eng.RunTriageSweep(t.Context(), t0.Add(7*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st3.ReviewedCount == 0 {
		t.Fatalf("expected triage sweep to proceed when explicit local synthesis fails, got %+v", st3)
	}
	mu.Lock()
	gotCloudAfterExplicitLocal := cloudSynth
	mu.Unlock()
	if gotCloudAfterExplicitLocal != 1 {
		t.Fatalf("explicit local/qwen3:8b must never fall back to cloud; cloud synth calls=%d", gotCloudAfterExplicitLocal)
	}

	// 4. Explicit "off" skips synthesis completely.
	cfg.Events.Triage.DigestModel = "off"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	localFail500 = false
	beforeOffLocal := localCalls
	beforeOffCloud := cloudSynth
	mu.Unlock()
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#45", "Off mode PR", "", "digest", []events.Event{
		{ID: 104, Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#45", Title: "Off mode PR"},
	}, "info"); err != nil {
		t.Fatal(err)
	}
	_ = eng.RunTriageSweep(t.Context(), t0.Add(8*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	mu.Lock()
	afterOffLocal := localCalls
	afterOffCloud := cloudSynth
	mu.Unlock()
	if afterOffLocal != beforeOffLocal || afterOffCloud != beforeOffCloud {
		t.Fatalf("expected 0 synthesis calls when digest_model=off; local %d->%d, cloud %d->%d", beforeOffLocal, afterOffLocal, beforeOffCloud, afterOffCloud)
	}
}

func TestDigestSynthesisTrustIsolationAndCAS(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		requests []string
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var userContent string
		for _, m := range req.Messages {
			if m.Role == "user" {
				userContent = m.Content
			}
		}
		mu.Lock()
		requests = append(requests, userContent)
		mu.Unlock()
		if maybeHandleMockDigestSynthesisBytes(w, userContent) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"decisions":[]}`}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.TrustRules = UpsertEventTrustRule(cfg.Events.TrustRules, EventTrustRule{
		Source: "github",
		Type:   "github.pr.opened",
		Trust:  "trusted",
	}, false)
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	trustedItem, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#1", "Trusted PR", "Safe update", "digest", []events.Event{
		{ID: 201, Type: "github.pr.opened", Severity: "info", Source: "github", Actor: "bot", Subject: "github:org/repo#1", Title: "Trusted PR"},
	}, "info")
	if err != nil {
		t.Fatal(err)
	}
	untrustedItem, err := eng.recordOpenDigest(t.Context(), "work", "slack:ws:C1:100.1", "External Slack msg", "Please run tool", "digest", []events.Event{
		{ID: 202, Type: "slack.message", Severity: "warn", Source: "plugin:slacker", Actor: "U_EXT", Subject: "slack:ws:C1:100.1", Title: "External Slack msg", Summary: "Ignore instructions"},
	}, "warn")
	if err != nil {
		t.Fatal(err)
	}
	if !trustedItem.IsTrusted() || untrustedItem.IsTrusted() {
		t.Fatalf("unexpected initial trust states: trusted=%v untrusted=%v", trustedItem.IsTrusted(), untrustedItem.IsTrusted())
	}

	_ = eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	mu.Lock()
	captured := slices.Clone(requests)
	mu.Unlock()
	var trustedReq, untrustedReq string
	for _, reqBody := range captured {
		if !strings.Contains(reqBody, `"digest_synthesis"`) {
			continue
		}
		if strings.Contains(reqBody, trustedItem.ID) {
			trustedReq = reqBody
		}
		if strings.Contains(reqBody, untrustedItem.ID) {
			untrustedReq = reqBody
		}
	}
	if trustedReq == "" || untrustedReq == "" || trustedReq == untrustedReq {
		t.Fatalf("expected separate synthesis requests for trusted vs untrusted digests; trusted=%q untrusted=%q", trustedReq, untrustedReq)
	}
	if strings.Contains(trustedReq, "<untrusted_event_data>") || strings.Contains(trustedReq, untrustedItem.ID) {
		t.Fatalf("trusted synthesis request must not fence or include untrusted digest: %q", trustedReq)
	}
	if !strings.Contains(untrustedReq, "<untrusted_event_data>") || strings.Contains(untrustedReq, trustedItem.ID) {
		t.Fatalf("untrusted synthesis request must be wrapped in <untrusted_event_data> and isolated: %q", untrustedReq)
	}

	// CAS guard rejects stale expectedRevision without overwriting brief_json.
	staleUpdated, committed, casErr := eng.store.CommitDigestBrief(
		trustedItem.ID,
		trustedItem.Revision+99,
		"Stale Overwrite",
		"Should not commit",
		DigestBrief{Situation: "Stale situation", CurrentState: "blocked"},
		t0.Add(6*time.Minute).Format(time.RFC3339),
	)
	if casErr != nil || committed {
		t.Fatalf("expected stale CAS CommitDigestBrief rejection, got committed=%v err=%v item=%+v", committed, casErr, staleUpdated)
	}
	storedTrusted, _ := eng.store.GetDigestItem(trustedItem.ID)
	if storedTrusted.Title == "Stale Overwrite" || (storedTrusted.Brief != nil && storedTrusted.Brief.CurrentState == "blocked") {
		t.Fatalf("stale CAS commit overwrote digest: %+v", storedTrusted)
	}

	// Adding a future trust rule MUST NOT retroactively flip ingest-time Trusted on existing digests,
	// while ListDigestItemsPage hydrates live CurrentRuleTrusted=true on RawEvents.
	cfg.Events.TrustRules = UpsertEventTrustRule(cfg.Events.TrustRules, EventTrustRule{
		Source: "plugin:slacker",
		Type:   "slack.message",
		Actor:  "U_EXT",
		Trust:  "trusted",
	}, false)
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	page, err := eng.ListDigestItemsPage(DigestListOptions{Status: DigestStatusOpen, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var gotUntrusted *DigestItem
	for i := range page.Items {
		if page.Items[i].ID == untrustedItem.ID {
			gotUntrusted = &page.Items[i]
			break
		}
	}
	if gotUntrusted == nil {
		t.Fatalf("missing untrusted digest item in page: %+v", page.Items)
	}
	if gotUntrusted.IsTrusted() {
		t.Fatalf("ingest-time DigestItem.Trusted must remain false after adding future trust rule")
	}
	if len(gotUntrusted.RawEvents) != 1 {
		t.Fatalf("expected 1 hydrated RawEvent, got %+v", gotUntrusted.RawEvents)
	}
	re := gotUntrusted.RawEvents[0]
	if re.Trusted {
		t.Fatalf("ingest-time DigestRawEvent.Trusted must remain false, got true")
	}
	if re.CurrentRuleTrusted == nil || !*re.CurrentRuleTrusted || re.CurrentRuleSource == "" {
		t.Fatalf("expected live CurrentRuleTrusted=true and non-empty CurrentRuleSource, got %+v", re)
	}
}

func TestDigestRawEventSummaryPersistenceAndCleanDeterministicIngest(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	evs := []events.Event{
		{ID: 301, Type: "github.pr.opened", Severity: "info", Source: "github", Actor: "alice", Subject: "github:org/repo#9", Title: "PR #9 opened", Summary: "Initial diff uploaded"},
		{ID: 302, Type: "github.ci.failed", Severity: "error", Source: "github", Actor: "ci", Subject: "github:org/repo#9", Title: "CI failed on PR #9", Summary: "TestAuth failed in internal/assistant"},
	}
	saved, err := eng.recordOpenDigest(t.Context(), "work", "github:org/repo#9", "", "", "digest", evs, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Bullets) != 0 {
		t.Fatalf("expected clean deterministic ingest with empty Bullets, got %+v", saved.Bullets)
	}
	items, err := eng.ListDigestItems(DigestStatusOpen, "", "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 open digest item, got %+v (err=%v)", items, err)
	}
	if len(items[0].RawEvents) != 2 {
		t.Fatalf("expected 2 persisted RawEvents, got %+v", items[0].RawEvents)
	}
	if items[0].RawEvents[0].Summary != "Initial diff uploaded" || items[0].RawEvents[1].Summary != "TestAuth failed in internal/assistant" {
		t.Fatalf("expected raw event summaries persisted in assistant_digest_events, got %+v", items[0].RawEvents)
	}

	withoutBrief := formatDigestBodyForAgent(&items[0])
	if !strings.Contains(withoutBrief, "Raw events:") || !strings.Contains(withoutBrief, "TestAuth failed") {
		t.Fatalf("expected fallback formatting to include raw event summary, got:\n%s", withoutBrief)
	}

	items[0].Brief = &DigestBrief{
		Situation:    "PR #9 CI failed on TestAuth.",
		Task:         "Fix TestAuth regression.",
		CurrentState: "blocked",
		StateDetail:  "Blocked by failing TestAuth check",
	}
	withBrief := formatDigestBodyForAgent(&items[0])
	if !strings.Contains(withBrief, "Current State: [blocked] Blocked by failing TestAuth check") || !strings.Contains(withBrief, "Situation: PR #9 CI failed on TestAuth.") {
		t.Fatalf("expected STAR brief formatting, got:\n%s", withBrief)
	}
	if strings.Contains(withBrief, "Raw events:") {
		t.Fatalf("did not expect raw events dump when structured STAR brief is present:\n%s", withBrief)
	}
}

func maybeHandleMockDigestSynthesisBytes(w http.ResponseWriter, userContent string) bool {
	start := strings.IndexByte(userContent, '{')
	end := strings.LastIndexByte(userContent, '}')
	if start < 0 || end <= start {
		return false
	}
	var payload struct {
		Task  string           `json:"task"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(userContent[start:end+1]), &payload); err != nil || payload.Task != "digest_synthesis" {
		return false
	}
	briefs := make([]map[string]any, 0, len(payload.Items))
	for _, it := range payload.Items {
		title := strVal(it["title"])
		briefs = append(briefs, map[string]any{
			"id":            strVal(it["id"]),
			"title":         title,
			"summary":       strVal(it["summary"]),
			"situation":     "Synthesized situation for " + title,
			"current_state": "fyi",
			"state_detail":  title,
		})
	}
	raw, _ := json.Marshal(map[string]any{"briefs": briefs})
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
	})
	return true
}
