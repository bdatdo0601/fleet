package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestEventSchemaDLQAndDecisionEnrichmentHTTPRoutes(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ownerRoot := filepath.Join(tmp, "owner-state")
	if err := os.MkdirAll(ownerRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	bus, err := events.Open(filepath.Join(tmp, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()
	f := &core.Fleet{Root: ownerRoot, Events: bus}
	eng, bridge, _ := startTestAssistant(t, f, tmp)

	caller := &registry.Device{Name: "local", Kind: "lighthouse", Grp: "admin", Profile: "personal"}
	route := func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin required", "status": http.StatusForbidden})
				return
			}
			if err := fn(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	mux := http.NewServeMux()
	registerEventRoutes(mux, f, bridge, route)
	registerAssistantProxyRoutes(mux, bridge, route)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. GET /v1/events/schema serves fleet.event.v1 JSON Schema.
	st, _, rawSchema := doRawReq(t, srv.URL+"/v1/events/schema", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawSchema), "fleet.event.v1") {
		t.Fatalf("GET /v1/events/schema failed: %d %s", st, string(rawSchema))
	}

	// 2. Publish an event, process it in assistant, and verify GET /v1/events enriches it with decision via bridge.
	ev, _, err := bus.Publish(events.Event{
		Type: "github.push", Severity: "info", Source: "github:webhook",
		Subject: "github:org/repo@main", Title: "Pushed main",
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), ev)

	st, _, rawEvents := doRawReq(t, srv.URL+"/v1/events?limit=10", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/events failed: %d %s", st, string(rawEvents))
	}
	var evResp struct {
		Events []EventWithDecision `json:"events"`
	}
	if err := json.Unmarshal(rawEvents, &evResp); err != nil {
		t.Fatal(err)
	}
	if len(evResp.Events) == 0 || evResp.Events[0].Decision == nil || evResp.Events[0].Decision.Outcome != assistant.IngressSinkNoise {
		t.Fatalf("expected GET /v1/events to attach noise decision via bridge, got %+v", evResp.Events)
	}

	// 3. Record two dead events, list via GET /v1/events/dead, replay #1, discard #2.
	dead1, err := bus.RecordDeadEvent(events.DeadEvent{
		Stage:          events.DeadEventStageIngestion,
		Consumer:       "plugin_webhook:github",
		EventType:      "github.pr.opened",
		Source:         "github:webhook",
		RawPayloadJSON: `{"type":"github.pr.opened","source":"github:webhook","title":"Replayed PR #88"}`,
		ErrorCode:      events.DeadEventErrInvalidSignature,
		ErrorMessage:   "bad signature",
	})
	if err != nil {
		t.Fatal(err)
	}
	dead2, err := bus.RecordDeadEvent(events.DeadEvent{
		Stage:        events.DeadEventStageConsumer,
		Consumer:     "filter_stream",
		RawEventID:   ev.ID,
		EventType:    "github.push",
		Source:       "github:webhook",
		ErrorCode:    events.DeadEventErrHandlerError,
		ErrorMessage: "timeout",
	})
	if err != nil {
		t.Fatal(err)
	}

	st, _, rawDead := doRawReq(t, srv.URL+"/v1/events/dead?status=dead", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawDead), `"dead_events"`) || !strings.Contains(string(rawDead), "bad signature") {
		t.Fatalf("GET /v1/events/dead failed: %d %s", st, string(rawDead))
	}

	st, _, rawReplay := doRawReq(t, srv.URL+"/v1/events/dead/"+strconvItoa(dead1.ID)+"/replay", http.MethodPost, `{"note":"secret fixed"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawReplay), `"replayed"`) || !strings.Contains(string(rawReplay), "Replayed PR #88") {
		t.Fatalf("POST /v1/events/dead/{id}/replay failed: %d %s", st, string(rawReplay))
	}

	st, _, rawDiscard := doRawReq(t, srv.URL+"/v1/events/dead/"+strconvItoa(dead2.ID)+"/discard", http.MethodPost, `{"note":"obsolete"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawDiscard), `"discarded"`) {
		t.Fatalf("POST /v1/events/dead/{id}/discard failed: %d %s", st, string(rawDiscard))
	}

	// Non-admin caller gets 403 on DLQ endpoints.
	caller = &registry.Device{Name: "office", Kind: "mac", Grp: "managed", Profile: "personal"}
	st, _, _ = doRawReq(t, srv.URL+"/v1/events/dead", http.MethodGet, "", nil, "")
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin GET /v1/events/dead, got %d", st)
	}
}

func strconvItoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
