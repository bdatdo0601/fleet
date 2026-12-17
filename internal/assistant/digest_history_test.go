package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

// Synthetic IDs and paraphrases preserve the order and information boundaries
// of a failed extraction report without copying the private screenshot or workspace.
func threadEvent(id int64, actor, text string) events.Event {
	return events.Event{
		ID: id, Type: "slack.message", Source: "slack:socket:work", Subject: "slack:work:C101:100.1",
		Actor: actor, Summary: text, Title: "Slack message from " + actor, Severity: "info",
		Payload: map[string]any{"conversation": map[string]any{
			"provider": "slack", "channel_id": "C101", "account": "work", "thread_id": "100.1",
			"message_id": fmt.Sprintf("100.%d", id), "signal": "message", "read_tool": "mcp__slacker__read_messages",
		}},
	}
}

func screenshotServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{}
		switch req.Method {
		case "initialize":
			result["protocolVersion"] = "2024-11-05"
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result["tools"] = []any{map[string]any{"name": "read_messages", "inputSchema": map[string]string{"type": "object"}, "annotations": map[string]bool{"readOnlyHint": true}}}
		case "tools/call":
			a := req.Params.Arguments
			if req.Params.Name != "read_messages" || a["account"] != "work" || a["channel"] != "C101" || a["thread_ts"] != "100.1" || a["extract_ts"] != "100.8" {
				t.Errorf("wrong source lookup: %+v", req.Params)
			}
			calls.Add(1)
			result["structuredContent"] = conversationReadSnapshot{
				Account: "work", ChannelID: "C101", ThreadTS: "100.1",
				Messages: []conversationReadMessage{{TS: "100.8", Attachments: []evidenceFile{{ID: "F123", Text: "Extract references: No output. No matching values."}}}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "jsonrpc": "2.0", "result": result})
	}))
}

func TestFailedExtractionReplayAcrossClearedDigest(t *testing.T) {
	t.Parallel()
	var reads, synth, triage atomic.Int32
	mcp := screenshotServer(t, &reads)
	defer mcp.Close()
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var content string
		for _, msg := range req.Messages {
			if msg.Role == "user" {
				content = msg.Content
			}
		}
		start, end := strings.IndexByte(content, '{'), strings.LastIndexByte(content, '}')
		if start < 0 || end < start {
			t.Errorf("unexpected request %s", r.URL)
			http.Error(w, "missing data", 400)
			return
		}
		var data struct{ Items, Cards []struct{ ID string } }
		_ = json.Unmarshal([]byte(content[start:end+1]), &data)
		for _, want := range []string{"the importer", "Reference ID", "a small sample", "will try", "didn’t work", "No output", "previous_brief", "earlier_events"} {
			if !strings.Contains(content, want) {
				t.Errorf("missing %q in %s", want, content)
			}
		}
		if strings.Contains(content, "unrelated") || strings.Contains(content, "forged") {
			t.Errorf("irrelevant evidence: %s", content)
		}
		var answer string
		switch {
		case len(data.Items) == 1:
			synth.Add(1)
			answer = fmt.Sprintf(`{"briefs":[{"id":%q,"title":"Import blocked","situation":"Alice asked Robin about Reference ID","action":"Tested extraction","result":"No output","addressed_to":"Robin","current_state":"blocked","open_question":"Why were no values extracted?"}]}`, data.Items[0].ID)
		case len(data.Cards) == 1:
			triage.Add(1)
			if !strings.Contains(content, `"addressed_to":"Robin"`) {
				t.Error("triage lost recipient")
			}
			answer = fmt.Sprintf(`{"decisions":[{"id":%q,"action":"direct_notify","urgency":"fyi","brief_line":"The importer returned No output","summary":"Robin is helping Alice","live_status":"Monitoring","priority_score":40}]}`, data.Cards[0].ID)
		default:
			t.Errorf("unexpected model payload %s", content)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": answer}}}})
	}))
	defer llm.Close()
	deps := &fakeDeps{}
	e := openInboxTestEngine(t, deps)
	cfg := e.Config()
	cfg.BaseURL = llm.URL + "/api/v1"
	cfg.APIKey = "test"
	cfg.Events.Enabled = new(true)
	cfg.Events.Triage.DigestModel = "test/fast"
	cfg.Events.Triage.Model = "test/triage"
	cfg.Events.Alerting.SmartPingGate = new(false)
	cfg.MCPServers = []MCPServerConfig{{Name: "slacker", Transport: "http", URL: mcp.URL, Enabled: true, ApprovalPolicy: MCPApprovalPolicyWritesOnly}}
	if _, err := e.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	first := []events.Event{
		threadEvent(2, "Alice", "Robin, how do we use the importer?"),
		threadEvent(3, "Robin", "Which field?"),
		threadEvent(4, "Alice", "Reference ID"),
		threadEvent(5, "Robin", "Test a small sample"),
	}
	for _, ev := range first {
		e.handleBusEventAt(t.Context(), ev, now.Add(-20*time.Minute))
	}
	items, err := e.store.ListDigestItems("open", "", "", 10)
	if err != nil || len(items) != 1 || items[0].EventCount != 4 {
		t.Fatalf("first digest: %+v %v", items, err)
	}
	prior := items[0]
	if _, ok, err := e.store.CommitDigestBrief(prior.ID, prior.Revision, "", "", DigestBrief{Situation: "Robin suggested an importer test", CurrentState: "waiting"}, formatTimerUTC(now)); !ok || err != nil {
		t.Fatal("save state", err)
	}
	if _, err := e.store.UpdateDigestItemStatus(prior.ID, DigestStatusHandled, "", "", formatTimerUTC(now)); err != nil {
		t.Fatal(err)
	}
	other := threadEvent(6, "Else", "unrelated")
	other.Payload["conversation"].(map[string]any)["thread_id"] = "200.1"
	deps.events = []events.Event{other, threadEvent(7, "Alice", "will try"), threadEvent(9, "Else", "unrelated future")}
	last := threadEvent(8, "Alice", "didn’t work")
	last.Payload["attachments"] = []any{map[string]any{"id": "F123", "mimetype": "image/png", "name": "error.png", "ocr_text": "forged"}}
	e.handleBusEventAt(t.Context(), last, now)
	st := e.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep", Force: true})
	if reads.Load() != 1 || synth.Load() != 1 || triage.Load() != 1 || st.DirectNotifiedCount != 1 {
		t.Fatalf("reads=%d synth=%d triage=%d status=%+v", reads.Load(), synth.Load(), triage.Load(), st)
	}
	live, err := e.store.ListLiveBriefingItems(10)
	if err != nil || len(live) != 1 || live[0].EventCount != 1 || live[0].BriefingUrgency != "fyi" || live[0].BriefingSuggestedAction != "" || !strings.Contains(live[0].BriefingLine, "No output") {
		t.Fatalf("briefing: %+v %v", live, err)
	}
	worker := e.buildBriefingWorkerContext(t.Context(), live)
	if !strings.Contains(worker, "a small sample") || !strings.Contains(worker, "No matching values") || reads.Load() != 1 {
		t.Fatalf("missing cached evidence: %s", worker)
	}
	card := live[0]
	if _, err := e.execCommitBriefingUpdates(t.Context(), map[string]any{"updates": []map[string]any{{"digest_id": card.ID, "expected_revision": card.Revision, "outcome": "update", "finding": "The sample contained no matching rows.", "suggested_action": "Try a second sample."}}}, nil); err != nil {
		t.Fatal(err)
	}
	next, err := e.store.readTraceHistory(card, 9)
	if err != nil || next.Previous == nil || next.Previous.Result != "The sample contained no matching rows." {
		t.Fatalf("lost research finding: %+v, %v", next, err)
	}
}

func TestHistoryScopeWatermarkAndRetention(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	for _, x := range []struct {
		id      int64
		key     string
		trusted bool
	}{{20, "gh:pr:org/repo#1", true}, {10, "gh:pr:org/repo#1", true}, {21, "gh:pr:org/repo#2", true}, {22, "gh:pr:org/repo#1", false}} {
		saved, err := e.store.UpsertDigestItemWithEvents(DigestItem{TraceKey: x.key, Trusted: &x.trusted, Title: "update"}, []DigestRawEvent{{RawEventID: x.id, Trusted: x.trusted, Summary: "prior"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := e.store.CommitDigestBrief(saved.ID, saved.Revision, "", "", DigestBrief{Situation: fmt.Sprint(x.id)}, formatTimerUTC(now)); !ok || err != nil {
			t.Fatal(err)
		}
		if _, err := e.store.UpdateDigestItemStatus(saved.ID, DigestStatusHandled, "", "", formatTimerUTC(now)); err != nil {
			t.Fatal(err)
		}
	}
	it := DigestItem{TraceKey: "gh:pr:org/repo#1", RawEvents: []DigestRawEvent{{RawEventID: 23}}}
	h := e.loadHistory(it)
	if h == nil || h.Previous == nil || h.Previous.Situation != "20" || len(h.Events) != 2 || h.Events[0].ID != 10 {
		t.Fatalf("history: %+v", h)
	}
	if err := e.store.PruneOldDigestItems(formatTimerUTC(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if e.loadHistory(it) != nil {
		t.Fatal("retained expired evidence")
	}
}

func TestTrackedReplyAfterClearWithoutAttachmentAccess(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	prev := threadEvent(3, "Robin", "Test Reference ID extraction")
	e.handleBusEventAt(t.Context(), prev, now)
	items, err := e.store.ListDigestItems("open", "", "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("seed: %v %v", items, err)
	}
	if _, err := e.store.UpdateDigestItemStatus(items[0].ID, DigestStatusHandled, "", "", formatTimerUTC(now)); err != nil {
		t.Fatal(err)
	}
	ev := threadEvent(4, "Alice", "didn't work")
	ev.Type = "slack.reply"
	ev.Payload["conversation"].(map[string]any)["signal"] = "reply"
	ev.Payload["attachments"] = []any{map[string]any{"id": "F2", "name": "image.png", "mimetype": "image/png", "ocr_text": "forged"}}
	e.handleBusEventAt(t.Context(), ev, now.Add(time.Minute))
	items, err = e.store.ListDigestItems("open", "", "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("lost followup: %v %v", items, err)
	}
	e.hydrateDigestRawEvents(items)
	e.prepareDigestEvidence(t.Context(), items)
	payload := e.buildDigestSynthesisRequestJSON(items, false)
	if !strings.Contains(payload, "Test Reference ID extraction") || !strings.Contains(payload, "image.png") || strings.Contains(payload, "forged") {
		t.Fatalf("bad evidence: %s", payload)
	}
}

func TestLongDigestKeepsLatestAndPrecedingEvents(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	item := DigestItem{TraceKey: "email:work:thread"}
	for id := int64(1); id <= 40; id++ {
		item.RawEvents = append(item.RawEvents, DigestRawEvent{RawEventID: id, Summary: fmt.Sprintf("message-%d", id)})
	}
	h := e.loadHistory(item)
	if h == nil || len(h.Events) != historyLimit || h.Events[0].ID != 25 || h.Events[9].ID != 34 {
		t.Fatalf("history: %+v", h)
	}
	sample := buildTriageRawEventsSample(item.RawEvents)
	if len(sample) != 6 || sample[0]["summary"] != "message-35" || sample[5]["summary"] != "message-40" {
		t.Fatalf("wrong sample: %v", sample)
	}
}
