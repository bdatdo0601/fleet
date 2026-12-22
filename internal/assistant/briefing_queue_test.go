package assistant

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func watchCardItem(id, trace string, at time.Time) BriefingItem {
	return BriefingItem{
		ID: id, Category: "github", ChannelID: "general", Subject: "org/repo", TraceKey: trace,
		Headline: "Waiting for review", State: BriefingStateWatching, Urgency: "action",
		NextCheckAt: formatTimerUTC(at), WatchMaxChecks: 6,
		CreatedAt: formatTimerUTC(at), UpdatedAt: formatTimerUTC(at),
	}
}

func TestBriefingQueueDueWatchAndReportTriageEvidence(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	eng.SetNowFunc(func() time.Time { return at.Add(time.Minute) })

	if _, err := eng.store.CreateBriefingItem(watchCardItem("br-1", "gh:pr:org/repo#1", at), "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(watchCardItem("br-2", "gh:pr:org/repo#2", at.Add(2*time.Hour)), "", ""); err != nil {
		t.Fatal(err)
	}

	eng.enqueueDueBriefingRechecks(t.Context(), formatTimerUTC(at.Add(time.Minute)))
	jobs, err := eng.store.ListInbox("", 20)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("want 1 recheck job, got %d err=%v", len(jobs), err)
	}
	var payload struct {
		IDs          []string `json:"target_digest_ids"`
		RequiredTool string   `json:"required_tool"`
	}
	if err := json.Unmarshal([]byte(jobs[0].PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RequiredTool != reportTriageEvidenceToolName || !slices.Equal(payload.IDs, []string{"br-1"}) {
		t.Fatalf("unexpected worker job payload: %+v", payload)
	}

	// Report verified resolution evidence via report_triage_evidence; worker never mutates briefing directly.
	tctx := &toolExecContext{CommittedDigestIDs: map[string]struct{}{}, RequiredTool: reportTriageEvidenceToolName}
	res, err := eng.execReportTriageEvidence(t.Context(), map[string]any{
		"findings": []map[string]any{{
			"briefing_id":         "br-1",
			"trace_key":           "gh:pr:org/repo#1",
			"headline":            "PR #1 merged upstream",
			"facts":               []string{"PR #1 merged at 12:01 UTC"},
			"resolved_evidence":   "github.pr.merged verified",
			"confidence":          "high",
			"recommended_outcome": "resolve_briefing",
		}},
	}, tctx)
	if err != nil {
		t.Fatalf("execReportTriageEvidence failed: %v", err)
	}
	if _, committed := tctx.CommittedDigestIDs["br-1"]; !committed {
		t.Fatalf("expected br-1 recorded in CommittedDigestIDs")
	}
	_ = res

	// Finding packet exists in assistant_digests with type triage.research_finding & same trace_key.
	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("expected triage.research_finding digest packet queued, got %d err=%v", len(page.Items), err)
	}
	found := false
	for _, pkt := range page.Items {
		if pkt.TraceKey == "gh:pr:org/repo#1" && len(pkt.RawEvents) > 0 && pkt.RawEvents[0].EventType == "triage.research_finding" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected triage.research_finding packet with trace_key=gh:pr:org/repo#1, got %+v", page.Items)
	}
}

func TestReportTriageEvidenceSchemaAndTolerantParsing(t *testing.T) {
	t.Parallel()

	// 1. Validate tightened tool schema.
	spec := reportTriageEvidenceToolSpec()
	rootProps, _ := spec.Function.Parameters["properties"].(map[string]any)
	findingsSchema, _ := rootProps["findings"].(map[string]any)
	itemSchema, _ := findingsSchema["items"].(map[string]any)
	itemProps, _ := itemSchema["properties"].(map[string]any)
	if _, hasTraceKey := itemProps["trace_key"]; hasTraceKey {
		t.Fatalf("expected trace_key removed from report_triage_evidence schema, got %+v", itemProps)
	}
	openLoopsSchema, _ := itemProps["open_loops"].(map[string]any)
	loopItems, _ := openLoopsSchema["items"].(map[string]any)
	loopProps, _ := loopItems["properties"].(map[string]any)
	for _, field := range []string{"ask", "owner", "by"} {
		if _, ok := loopProps[field]; !ok {
			t.Fatalf("expected open_loops item property %q in schema, got %+v", field, loopProps)
		}
	}
	ownerProp, _ := loopProps["owner"].(map[string]any)
	if enum, _ := ownerProp["enum"].([]string); !slices.Equal(enum, []string{"user", "other", "unclear"}) {
		t.Fatalf("unexpected open_loops.owner enum: %+v", ownerProp)
	}
	confProp, _ := itemProps["confidence"].(map[string]any)
	if enum, _ := confProp["enum"].([]string); !slices.Equal(enum, []string{"high", "medium", "low"}) {
		t.Fatalf("unexpected confidence enum: %+v", confProp)
	}
	outcomeProp, _ := itemProps["recommended_outcome"].(map[string]any)
	if enum, _ := outcomeProp["enum"].([]string); !slices.Equal(enum, []string{"update_briefing", "resolve_briefing", "needs_input", "escalate_topic"}) {
		t.Fatalf("unexpected recommended_outcome enum: %+v", outcomeProp)
	}

	// 2. Validate canonical trace_key precedence and tolerant finding parsing.
	eng := openInboxTestEngine(t, &fakeDeps{})
	at := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	eng.SetNowFunc(func() time.Time { return at })
	const canonicalTrace = "agent:laptop:antigravity:e60e88c1-d3b"
	if _, err := eng.store.CreateBriefingItem(watchCardItem("br-canon", canonicalTrace, at), "", ""); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args map[string]any
	}{
		{
			name: "corrupted trace_key ignored and resolved_briefing normalized",
			args: map[string]any{
				"findings": []any{
					map[string]any{
						"briefing_id":         "br-canon",
						"trace_key":           canonicalTrace + ":deadbeefdeadbeefdeadbeef",
						"headline":            "PR #292 merged",
						"facts":               "Merged cleanly at 19:56Z",
						"open_loops":          []string{"verify release tag"},
						"recommended_outcome": "resolved_briefing",
						"confidence":          "high",
					},
				},
			},
		},
		{
			name: "single object findings",
			args: map[string]any{
				"findings": map[string]any{
					"briefing_id":         "br-canon",
					"headline":            "Single finding object",
					"facts":               []string{"CI green"},
					"recommended_outcome": "updated_briefing",
				},
			},
		},
		{
			name: "json string encoded findings",
			args: map[string]any{
				"findings": `[{"briefing_id":"br-canon","headline":"Stringified findings","facts":"Checked","open_loops":"confirm deploy","recommended_outcome":"escalated"}]`,
			},
		},
		{
			name: "top-level briefing_id fallback",
			args: map[string]any{
				"briefing_id":         "br-canon",
				"headline":            "Top-level finding",
				"facts":               []string{"Waiting on reviewer"},
				"recommended_outcome": "needs_input",
			},
		},
	}

	wantOutcomes := []string{"resolve_briefing", "update_briefing", "escalate_topic", "needs_input"}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parseTriageEvidenceFindings(tc.args)
			if err != nil || len(parsed) != 1 {
				t.Fatalf("parseTriageEvidenceFindings failed: parsed=%+v err=%v", parsed, err)
			}
			if parsed[0].RecommendedOutcome != wantOutcomes[i] {
				t.Fatalf("want recommended_outcome=%q, got %q", wantOutcomes[i], parsed[0].RecommendedOutcome)
			}
			if _, err := eng.execReportTriageEvidence(t.Context(), tc.args, &toolExecContext{CommittedDigestIDs: map[string]struct{}{}}); err != nil {
				t.Fatalf("execReportTriageEvidence failed: %v", err)
			}
		})
	}

	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("expected digest packets emitted, got %d err=%v", len(page.Items), err)
	}
	for _, pkt := range page.Items {
		if pkt.TraceKey != canonicalTrace {
			t.Fatalf("expected canonical trace_key %q, got %q", canonicalTrace, pkt.TraceKey)
		}
	}
	rawJSON := page.Items[0].RawEvents[0].PayloadExcerpt
	if !json.Valid([]byte(rawJSON)) {
		t.Fatalf("expected valid payload excerpt JSON, got %q", rawJSON)
	}
	if !slices.ContainsFunc(page.Items[0].RawEvents, func(ev DigestRawEvent) bool {
		return ev.EventType == "triage.research_finding"
	}) {
		t.Fatalf("expected triage.research_finding raw event, got %+v", page.Items[0].RawEvents)
	}
}
