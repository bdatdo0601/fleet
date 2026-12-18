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
