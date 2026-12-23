package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
)

func TestAssistantTriageCutoverTracePromoteAndRecheckRoutes(t *testing.T) {
	t.Parallel()
	eng, srv := openTestTriageIntelligenceServer(t)
	now := time.Now().UTC()

	pkt, _, err := eng.Store().AppendEventToDigestPacket(assistant.AppendDigestEventInput{
		TraceKey:         "slack:ops:cutover-1",
		Category:         "slack",
		Subject:          "slack:ops",
		SuggestedChannel: "general",
		Title:            "Deferred deploy ping",
		Summary:          "Waiting for CI",
		Severity:         "info",
		Trusted:          true,
		RawEvent: assistant.DigestRawEvent{
			RawEventID: 4001,
			EventType:  "slack.mention",
			Source:     "slack",
			Title:      "Deferred deploy ping",
			CreatedAt:  now.Format(time.RFC3339),
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Store().MarkDigestDeferred(pkt.ID, now.Add(30*time.Minute).Format(time.RFC3339), "ci", "surface", "router", "waiting", now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	br, err := eng.Store().CreateBriefingItem(assistant.BriefingItem{
		ID:        "br-trace-http",
		ChannelID: "general",
		TraceKey:  "gh:org/repo#90",
		Category:  "github",
		Subject:   "org/repo#90",
		Headline:  "PR #90 awaiting checks",
		State:     assistant.BriefingStateActive,
		Urgency:   "action",
		Trusted:   true,
		CreatedAt: now.Format(time.RFC3339),
		UpdatedAt: now.Format(time.RFC3339),
	}, pkt.ID, assistant.BriefingDigestRoleCreated)
	if err != nil {
		t.Fatal(err)
	}

	// 1. GET /v1/assistant/triage/digests/{id}/trace
	resp, err := http.Get(srv.URL + "/v1/assistant/triage/digests/" + pkt.ID + "/trace")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("digest trace status=%d", resp.StatusCode)
	}
	var dgTrace map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&dgTrace); err != nil {
		t.Fatal(err)
	}
	if dgTrace["digest"] == nil {
		t.Fatalf("expected digest in trace response, got %+v", dgTrace)
	}

	// 2. GET /v1/assistant/briefing/{id}/trace
	bResp, err := http.Get(srv.URL + "/v1/assistant/briefing/" + br.ID + "/trace")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bResp.Body.Close() }()
	if bResp.StatusCode != http.StatusOK {
		t.Fatalf("briefing trace status=%d", bResp.StatusCode)
	}
	var brTrace map[string]any
	if err := json.NewDecoder(bResp.Body).Decode(&brTrace); err != nil {
		t.Fatal(err)
	}
	if brTrace["briefing"] == nil {
		t.Fatalf("expected briefing in trace response, got %+v", brTrace)
	}

	// 3. POST /v1/assistant/triage/digests/{id}/promote
	pReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/assistant/triage/digests/"+pkt.ID+"/promote", nil)
	pResp, err := http.DefaultClient.Do(pReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pResp.Body.Close() }()
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("promote status=%d", pResp.StatusCode)
	}
	afterPkt, _ := eng.Store().GetDigestPacket(pkt.ID)
	if afterPkt == nil || afterPkt.PacketState != assistant.PacketStateTriaged {
		t.Fatalf("expected promoted digest triaged onto board, got %+v", afterPkt)
	}

	// 4. POST /v1/assistant/briefing/{id}/recheck
	rReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/assistant/briefing/"+br.ID+"/recheck", nil)
	rResp, err := http.DefaultClient.Do(rReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rResp.Body.Close() }()
	if rResp.StatusCode != http.StatusOK {
		t.Fatalf("recheck status=%d", rResp.StatusCode)
	}
	_ = httptest.NewRecorder()
}
