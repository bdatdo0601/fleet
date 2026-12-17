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

func TestEventsV1PublishFiltersConsumerCursorsAndSSEID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bus, err := events.Open(filepath.Join(dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	fleet := &core.Fleet{Events: bus}
	caller := &registry.Device{Name: "admin-cli", Kind: "mac", Grp: "admin", Profile: "personal"}
	route := func(adminOnly bool, h func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin required"})
				return
			}
			if err := h(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	mux := http.NewServeMux()
	registerEventRoutes(mux, fleet, nil, route)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. POST /v1/events preserves fleet.event.v1 envelope fields.
	st, _, rawPub := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{
		"schema_version":"fleet.event.v1",
		"type":"bigboi.imessage.message",
		"kind":"conversation",
		"visibility":"private",
		"source":"plugin:big-boi:imessage",
		"title":"New text",
		"tags":["messaging","imessage"],
		"entity":{"provider":"imessage","channel_id":"chat-1","thread_id":"t-1"}
	}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawPub), `"kind":"conversation"`) || !strings.Contains(string(rawPub), `"visibility":"private"`) {
		t.Fatalf("POST /v1/events v1 failed: %d %s", st, string(rawPub))
	}

	// Publish a second public event to test kind/visibility/order=asc filtering.
	st, _, _ = doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{
		"type":"bigboi.public.published",
		"visibility":"public",
		"source":"plugin:big-boi",
		"title":"Site deployed"
	}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("second POST /v1/events failed: %d", st)
	}

	st, _, rawFiltered := doRawReq(t, srv.URL+"/v1/events?kind=conversation&visibility=private&order=asc&limit=10", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawFiltered), "New text") || strings.Contains(string(rawFiltered), "Site deployed") {
		t.Fatalf("GET /v1/events filtered failed: %d %s", st, string(rawFiltered))
	}

	// 2. Admin consumer cursor endpoints persist monotonically and block non-admins.
	st, _, rawCur0 := doRawReq(t, srv.URL+"/v1/events/consumers/big-boi:signals", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawCur0), `"found":false`) {
		t.Fatalf("initial GET consumer cursor failed: %d %s", st, string(rawCur0))
	}
	st, _, rawPut1 := doRawReq(t, srv.URL+"/v1/events/consumers/big-boi:signals", http.MethodPut, `{"last_event_id":5}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawPut1), `"last_event_id":5`) {
		t.Fatalf("PUT consumer cursor 5 failed: %d %s", st, string(rawPut1))
	}
	st, _, rawPutRegress := doRawReq(t, srv.URL+"/v1/events/consumers/big-boi:signals", http.MethodPut, `{"last_event_id":2}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawPutRegress), `"last_event_id":5`) {
		t.Fatalf("expected monotonic consumer cursor 5, got: %d %s", st, string(rawPutRegress))
	}
	st, _, rawCur1 := doRawReq(t, srv.URL+"/v1/events/consumers/big-boi:signals", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawCur1), `"found":true`) || !strings.Contains(string(rawCur1), `"last_event_id":5`) {
		t.Fatalf("GET consumer cursor after PUT failed: %d %s", st, string(rawCur1))
	}

	// Non-admin receives 403 on consumer cursor endpoints.
	caller = &registry.Device{Name: "phone", Kind: "ios", Grp: "managed", Profile: "personal"}
	st, _, _ = doRawReq(t, srv.URL+"/v1/events/consumers/big-boi:signals", http.MethodGet, "", nil, "")
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin GET consumer cursor, got %d", st)
	}
}

func TestEventsLiveTrustEvaluationUpdatesAfterPolicyPut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bus, err := events.Open(filepath.Join(dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	if _, _, err := bus.Publish(events.Event{
		Type:   "github.pr_comment",
		Source: "github:webhook",
		Actor:  "octocat",
		Title:  "PR comment",
	}); err != nil {
		t.Fatal(err)
	}

	fleet := &core.Fleet{Root: dir, Events: bus}
	caller := &registry.Device{Name: "admin-cli", Kind: "mac", Grp: "admin", Profile: "personal"}
	route := func(adminOnly bool, h func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin required"})
				return
			}
			if err := h(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	mux := http.NewServeMux()
	registerEventRoutes(mux, fleet, nil, route)
	registerPermissionsRoutes(mux, fleet, nil, route)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Default external event starts untrusted with source=default:external.
	st, _, rawInit := doRawReq(t, srv.URL+"/v1/events?limit=5", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawInit), `"verdict":"untrusted"`) || !strings.Contains(string(rawInit), `"source":"default:external"`) {
		t.Fatalf("expected default:external untrusted verdict, got %d %s", st, string(rawInit))
	}

	// 2. Trusting actor updates GET /v1/events immediately.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/event-trust", http.MethodPut, `{
		"source":"github:webhook",
		"type":"github.pr_comment",
		"actor":"octocat",
		"trust":"trusted",
		"note":"trusted maintainer"
	}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT event-trust trusted failed: %d", st)
	}
	st, _, rawTrusted := doRawReq(t, srv.URL+"/v1/events?limit=5", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawTrusted), `"verdict":"trusted"`) || !strings.Contains(string(rawTrusted), `rule:github:webhook/github.pr_comment/octocat`) {
		t.Fatalf("expected trusted rule verdict, got %d %s", st, string(rawTrusted))
	}

	// 3. Untrusting reverts verdict to untrusted.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/event-trust", http.MethodPut, `{
		"source":"github:webhook",
		"type":"github.pr_comment",
		"actor":"octocat",
		"trust":"untrusted",
		"note":"untrusted in event stream"
	}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT event-trust untrusted failed: %d", st)
	}
	st, _, rawUntrusted := doRawReq(t, srv.URL+"/v1/events?limit=5", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawUntrusted), `"verdict":"untrusted"`) {
		t.Fatalf("expected untrusted verdict after untrust PUT, got %d %s", st, string(rawUntrusted))
	}
}

func TestPublishEventForwardsLinksAndStripsAppURLsForNonAdmin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bus, err := events.Open(filepath.Join(dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	fleet := &core.Fleet{Root: dir, Events: bus}
	caller := &registry.Device{Name: "admin-cli", Kind: "mac", Grp: "admin", Profile: "personal"}
	route := func(_ bool, h func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	mux := http.NewServeMux()
	registerEventRoutes(mux, fleet, nil, route)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	st, _, rawAdmin := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{
		"type":"bigboi.gsuite.email.received",
		"source":"plugin:big-boi",
		"title":"Invoice ready",
		"url":"https://mail.google.com/mail/u/user@example.com/#all/t1",
		"links":[{"rel":"source","provider":"gmail","label":"Gmail","url":"https://mail.google.com/mail/u/user@example.com/#all/t1","app_urls":{"macos":"message://%3Cm1%40example.com%3E"}}]
	}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawAdmin), `"message://%3Cm1%40example.com%3E"`) {
		t.Fatalf("expected admin POST /v1/events to preserve url and app_urls, got %d %s", st, string(rawAdmin))
	}

	caller = &registry.Device{Name: "phone", Kind: "ios", Grp: "managed", Profile: "personal"}
	st, _, rawManaged := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{
		"type":"external.ping",
		"title":"External ping",
		"links":[{"rel":"source","label":"Web","url":"https://example.com/item","app_urls":{"default":"slack://channel?team=T1&id=C1"}}]
	}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawManaged), `"https://example.com/item"`) || strings.Contains(string(rawManaged), `slack://`) {
		t.Fatalf("expected managed device POST /v1/events to keep https url and strip app_urls, got %d %s", st, string(rawManaged))
	}
}
