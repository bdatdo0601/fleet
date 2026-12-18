package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func openTestBriefingTrackRoutesServer(t *testing.T) (*assistant.Engine, *httptest.Server) {
	t.Helper()
	tmp := t.TempDir()
	eng, err := assistant.Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	mux := http.NewServeMux()
	route := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r, &registry.Device{Name: "admin-mac", Grp: "admin"}); err != nil {
				handleError(w, r, err, false)
			}
		}
	}
	registerAssistantBriefingTrackRoutes(mux, eng, route)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return eng, srv
}

func TestAssistantBriefingTrackAndCorrelationRoutes(t *testing.T) {
	t.Parallel()

	eng, srv := openTestBriefingTrackRoutesServer(t)
	now := time.Now().UTC().Format(time.RFC3339)

	pkt1, _, err := eng.Store().AppendEventToDigestPacket(assistant.AppendDigestEventInput{
		TraceKey:         "agent:sess-http-1",
		Category:         "agent",
		Subject:          "agent:sess-http-1",
		SessionID:        "sess-http-1",
		SuggestedChannel: "general",
		Title:            "Agent sess-http-1 waiting",
		Summary:          "Opened PR #261 on bdatdo0601/fleet",
		Severity:         "warn",
		Repo:             "bdatdo0601/fleet",
		Trusted:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pkt2, _, err := eng.Store().AppendEventToDigestPacket(assistant.AppendDigestEventInput{
		TraceKey:         "gh:pr:bdatdo0601/fleet#261",
		Category:         "github",
		Subject:          "bdatdo0601/fleet#261",
		SuggestedChannel: "general",
		Title:            "PR #261 ready for review",
		Summary:          "GitHub pull request #261 opened",
		Severity:         "info",
		Repo:             "bdatdo0601/fleet",
		Trusted:          true,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1, err := eng.Store().CreateBriefingItem(assistant.BriefingItem{
		ChannelID:  "general",
		TraceKey:   "agent:sess-http-1",
		Category:   "agent",
		Subject:    "agent:sess-http-1",
		Severity:   "warn",
		Trusted:    true,
		GroupKey:   "gh:bdatdo0601/fleet",
		GroupLabel: "bdatdo0601/fleet",
		State:      assistant.BriefingStateWatching,
		Urgency:    "action",
		Headline:   "Implement feature X",
		Summary:    "Coding session working on feature X",
	}, pkt1.ID, "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().UpsertBriefingTrack(assistant.BriefingTrack{
		ID:         "trk-agent-http",
		BriefingID: b1.ID,
		TraceKey:   "agent:sess-http-1",
		Kind:       "agent",
		Label:      "Session feature-x",
		Status:     assistant.TrackStatusActive,
		SessionID:  "sess-http-1",
		Repo:       "bdatdo0601/fleet",
		Trusted:    true,
		LinkSource: assistant.LinkSourceDeterministic,
	})
	if err != nil {
		t.Fatal(err)
	}

	b2, err := eng.Store().CreateBriefingItem(assistant.BriefingItem{
		ChannelID:  "general",
		TraceKey:   "gh:pr:bdatdo0601/fleet#261",
		Category:   "github",
		Subject:    "bdatdo0601/fleet#261",
		Severity:   "info",
		Trusted:    true,
		GroupKey:   "gh:bdatdo0601/fleet",
		GroupLabel: "bdatdo0601/fleet",
		State:      assistant.BriefingStateWatching,
		Urgency:    "fyi",
		Headline:   "PR #261 opened",
		Summary:    "Feature X pull request",
	}, pkt2.ID, "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().UpsertBriefingTrack(assistant.BriefingTrack{
		ID:         "trk-pr-http",
		BriefingID: b2.ID,
		TraceKey:   "gh:pr:bdatdo0601/fleet#261",
		Kind:       "pr",
		Label:      "PR #261",
		Status:     assistant.TrackStatusActive,
		Repo:       "bdatdo0601/fleet",
		Trusted:    true,
		LinkSource: assistant.LinkSourceDeterministic,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Suggestion dismiss & accept lifecycle.
	sugDismiss, err := eng.Store().CreateBriefingLinkSuggestion(assistant.BriefingLinkSuggestion{
		SourceBriefingID: b2.ID,
		TargetBriefingID: b1.ID,
		SourceTrackID:    "trk-pr-http",
		Confidence:       0.71,
		Reason:           "Similar feature X title",
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+b2.ID+"/suggestions/"+sugDismiss.ID+"/dismiss", http.MethodPost, `{}`, nil, ""); st != http.StatusOK {
		t.Fatalf("dismiss suggestion expected 200, got %d (%s)", st, string(b))
	}

	sugAccept, err := eng.Store().CreateBriefingLinkSuggestion(assistant.BriefingLinkSuggestion{
		SourceBriefingID: b2.ID,
		TargetBriefingID: b1.ID,
		SourceTrackID:    "trk-pr-http",
		Confidence:       0.79,
		Reason:           "Confirmed related PR #261",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+b2.ID+"/suggestions/"+sugAccept.ID+"/accept", http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("accept suggestion expected 200, got %d (%s)", st, string(body))
	}
	var acceptResp struct {
		OK   bool                   `json:"ok"`
		Item assistant.BriefingItem `json:"item"`
	}
	if err := json.Unmarshal(body, &acceptResp); err != nil {
		t.Fatal(err)
	}
	if !acceptResp.OK || len(acceptResp.Item.Tracks) != 2 {
		t.Fatalf("expected merged item with 2 tracks, got %+v", acceptResp.Item)
	}

	// 2. Split PR track back out into its own Briefing.
	st, _, splitBody := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+b1.ID+"/tracks/trk-pr-http/split", http.MethodPost, `{"reason":"separate PR triage"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("split track expected 200, got %d (%s)", st, string(splitBody))
	}
	var splitResp struct {
		OK       bool                   `json:"ok"`
		Original assistant.BriefingItem `json:"original"`
		Detached assistant.BriefingItem `json:"detached"`
	}
	if err := json.Unmarshal(splitBody, &splitResp); err != nil {
		t.Fatal(err)
	}
	if !splitResp.OK || len(splitResp.Original.Tracks) != 1 || splitResp.Detached.ID == "" {
		t.Fatalf("unexpected split response: %+v", splitResp)
	}

	// 3. Explicit merge endpoint re-combines detached into b1.
	st, _, mergeBody := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+b1.ID+"/merge", http.MethodPost,
		`{"source_id":"`+splitResp.Detached.ID+`","reason":"merge back together"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("merge briefing expected 200, got %d (%s)", st, string(mergeBody))
	}

	// 4. Correlation rules CRUD + Simulate + Grouping Feedback.
	st, _, createRuleBody := doRawReq(t, srv.URL+"/v1/assistant/triage/correlation-rules", http.MethodPost,
		`{"name":"Group feature X","match_expr":"category == \"agent\"","action":"group_by_key","key_prefix":"pr","extract_regex":"PR #([0-9]+)","reason":"tie session to PR"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("create correlation rule expected 200, got %d (%s)", st, string(createRuleBody))
	}
	var ruleResp struct {
		OK   bool                      `json:"ok"`
		Rule assistant.CorrelationRule `json:"rule"`
	}
	if err := json.Unmarshal(createRuleBody, &ruleResp); err != nil {
		t.Fatal(err)
	}
	ruleID := ruleResp.Rule.ID
	if ruleID == "" || !ruleResp.Rule.Enabled {
		t.Fatalf("unexpected created correlation rule: %+v", ruleResp.Rule)
	}

	if st, _, listBody := doRawReq(t, srv.URL+"/v1/assistant/triage/correlation-rules", http.MethodGet, "", nil, ""); st != http.StatusOK {
		t.Fatalf("GET correlation rules expected 200, got %d (%s)", st, string(listBody))
	}
	if st, _, putBody := doRawReq(t, srv.URL+"/v1/assistant/triage/correlation-rules/"+ruleID, http.MethodPut,
		`{"name":"Group PR regex","match_expr":"category == \"agent\"","action":"group_by_key","key_prefix":"pr","extract_regex":"PR #([0-9]+)","enabled":false}`, nil, ""); st != http.StatusOK {
		t.Fatalf("PUT correlation rule expected 200, got %d (%s)", st, string(putBody))
	}
	st, _, simBody := doRawReq(t, srv.URL+"/v1/assistant/triage/correlation-rules/simulate", http.MethodPost,
		`{"name":"sim","match_expr":"category == \"agent\"","action":"group_by_key","key_prefix":"pr","extract_regex":"PR #([0-9]+)","limit":20}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST simulate correlation rule expected 200, got %d (%s)", st, string(simBody))
	}
	var simResp assistant.CorrelationRuleTestResponse
	if err := json.Unmarshal(simBody, &simResp); err != nil {
		t.Fatal(err)
	}
	if !simResp.OK || simResp.MatchedCount < 1 {
		t.Fatalf("expected >=1 simulated match, got %+v", simResp)
	}
	if st, _, delBody := doRawReq(t, srv.URL+"/v1/assistant/triage/correlation-rules/"+ruleID, http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE correlation rule expected 200, got %d (%s)", st, string(delBody))
	}

	st, _, fbBody := doRawReq(t, srv.URL+"/v1/assistant/triage/grouping/feedback?limit=50", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET grouping feedback expected 200, got %d (%s)", st, string(fbBody))
	}
	var fb assistant.GroupingCalibrationSummary
	if err := json.Unmarshal(fbBody, &fb); err != nil {
		t.Fatal(err)
	}
	if fb.UserAccepted < 1 || fb.UserSplit < 1 || fb.UserMerged < 1 || fb.UserRejected < 1 || fb.ExclusionsCount < 1 {
		t.Fatalf("expected recorded grouping feedback metrics (accepted=%d split=%d merged=%d rejected=%d excl=%d) at %s",
			fb.UserAccepted, fb.UserSplit, fb.UserMerged, fb.UserRejected, fb.ExclusionsCount, now)
	}
}
