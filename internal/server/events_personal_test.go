package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestEventsAndAgentWatchRoutes(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, laptop := approveTestDevice(t, f, tmp, "laptop", "mac", "managed")

	// Emit external event as managed device -> stored in EventBus and queryable via GET /v1/events.
	f.IdentifyOverride = func(string) *registry.Device { return laptop }
	var emitRes struct {
		OK    bool `json:"ok"`
		Event struct {
			ID     int64  `json:"id"`
			Type   string `json:"type"`
			Source string `json:"source"`
			Actor  string `json:"actor"`
		} `json:"event"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/events", map[string]any{
		"type":     "external.event",
		"severity": "warn",
		"title":    "CI build slow",
		"summary":  "Took 12m",
	}, 3*time.Second, nil, &emitRes); err != nil || !emitRes.OK || emitRes.Event.Actor != "laptop" {
		t.Fatalf("POST /v1/events failed: err=%v res=%+v", err, emitRes)
	}

	// Register a pending watch, list it, and delete it.
	if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			RawID:   "s-watcher",
			State:   "working",
			CWD:     "/tmp/w",
		},
	}); err != nil {
		t.Fatal(err)
	}
	var createRes struct {
		Watch agents.Watch `json:"watch"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/watches", map[string]any{
		"session_id":    "laptop:claude:s-watcher",
		"target":        "laptop/worker-2",
		"allow_pending": true,
	}, 3*time.Second, nil, &createRes); err != nil || createRes.Watch.ID == "" {
		t.Fatalf("POST /v1/sessions/watches failed: err=%v res=%+v", err, createRes)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/sessions/watches", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), createRes.Watch.ID) {
		t.Fatalf("GET /v1/sessions/watches expected watch %s, got %d (%s)", createRes.Watch.ID, st, string(b))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/sessions/watches/"+createRes.Watch.ID, http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE /v1/sessions/watches/{id} expected 200, got %d", st)
	}
	f.IdentifyOverride = nil

	if st, _, b := doRawReq(t, srv.URL+"/v1/events?type=external", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "CI build slow") {
		t.Fatalf("GET /v1/events expected event, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/inbox", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"items"`) {
		t.Fatalf("GET /v1/assistant/inbox expected 200, got %d (%s)", st, string(b))
	}
}

func TestPersonalProfileGatesAndEndpoints(t *testing.T) {
	t.Parallel()
	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, workDev := approveTestDevice(t, f, tmp, "workbox", "mac", "managed")
	_, personalDev := approveTestDevice(t, f, tmp, "homebox", "mac", "managed")
	_ = workDev

	// Set workbox profile = work, homebox profile = personal via POST /v1/set-profile.
	if st, _, b := doRawReq(t, srv.URL+"/v1/set-profile", http.MethodPost, `{"name":"workbox","profile":"work"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"work"`) {
		t.Fatalf("POST /v1/set-profile work failed: %d (%s)", st, string(b))
	}
	workDev, _ = f.Registry.Get("workbox")
	if workDev.Profile != "work" {
		t.Fatalf("expected workbox profile=work, got %q", workDev.Profile)
	}

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.VaultExposure = assistant.ExposurePersonalDevices
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v.Root, "Inbox", "todo.md"), []byte("# Home Todo\nBuy coffee"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Non-admin work device MUST receive 403 on all /v1/personal/* routes.
	f.IdentifyOverride = func(string) *registry.Device { return workDev }
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/personal/vault/search?q=coffee", ""},
		{http.MethodGet, "/v1/personal/vault/read?path=Inbox/todo.md", ""},
		{http.MethodPost, "/v1/personal/vault/capture", `{"path":"Inbox/new.md","content":"hi"}`},
		{http.MethodGet, "/v1/personal/location", ""},
		{http.MethodPost, "/v1/personal/location", `{"lat":42.36,"lng":-71.05}`},
		{http.MethodDelete, "/v1/personal/location", ""},
	} {
		st, _, b := doRawReq(t, srv.URL+tc.path, tc.method, tc.body, nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("%s %s as work device expected 403, got %d (%s)", tc.method, tc.path, st, string(b))
		}
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/fleet/mcp/call", http.MethodPost, `{"tool":"mcp__x__y"}`, nil, ""); st != http.StatusNotFound {
		t.Fatalf("POST /v1/fleet/mcp/call for unknown tool expected 404, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/fleet/mcp/tools", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"tools"`) {
		t.Fatalf("GET /v1/fleet/mcp/tools as work device expected 200 with tools, got %d (%s)", st, string(b))
	}

	// Personal device succeeds for personal-exposed vault search/read/capture and rejects writes outside auto_write_dirs.
	f.IdentifyOverride = func(string) *registry.Device { return personalDev }
	if st, _, b := doRawReq(t, srv.URL+"/v1/fleet/mcp/tools", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"tools"`) {
		t.Fatalf("GET /v1/fleet/mcp/tools as personal failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/vault/search?q=coffee", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "Inbox/todo.md") {
		t.Fatalf("GET /v1/personal/vault/search as personal failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/vault/read?path=Inbox/todo.md", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "Buy coffee") {
		t.Fatalf("GET /v1/personal/vault/read as personal failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/vault/capture", http.MethodPost, `{"path":"Inbox/cap.md","content":"captured item"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"saved"`) {
		t.Fatalf("POST /v1/personal/vault/capture failed: %d (%s)", st, string(b))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/personal/vault/capture", http.MethodPost, `{"path":"Outside/bad.md","content":"no"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("POST /v1/personal/vault/capture outside auto_write_dirs expected 403, got %d", st)
	}

	// Personal device can read/set/clear coarse location via /v1/personal/location and /v1/assistant/location.
	eng.Probes.ReverseGeocode = func(_ context.Context, _, _ float64) (string, error) {
		return "Boston, MA, US", nil
	}
	cfg.Location = assistant.LocationConfig{
		Precision:    assistant.LocationPrecisionCoarse,
		HomeAirports: []string{"BOS"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/location", http.MethodPost, `{"lat":42.3649,"lng":-71.0549,"accuracy_m":15}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"Boston, MA, US"`) || !strings.Contains(string(b), `"lat":42.36`) {
		t.Fatalf("POST /v1/personal/location failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/location", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"BOS"`) || !strings.Contains(string(b), `"Boston, MA, US"`) {
		t.Fatalf("GET /v1/personal/location failed: %d (%s)", st, string(b))
	}
	f.IdentifyOverride = nil
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/location", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"Boston, MA, US"`) {
		t.Fatalf("GET /v1/assistant/location failed: %d (%s)", st, string(b))
	}
	f.IdentifyOverride = func(string) *registry.Device { return personalDev }
	if st, _, _ := doRawReq(t, srv.URL+"/v1/personal/location", http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE /v1/personal/location failed: %d", st)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/personal/location", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"unset"`) {
		t.Fatalf("expected unset after DELETE /v1/personal/location, got %d (%s)", st, string(b))
	}
	f.IdentifyOverride = nil
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"nearby food","client_context":{"timezone":"America/New_York","location":{"lat":42.3649,"lng":-71.0549,"source":"web_gps"}}}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST /v1/assistant/messages with client_context failed: %d", st)
	}
}

func TestSessionHandoffRoutesAndAuth(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, workDev := approveTestDevice(t, f, tmp, "workbox", "mac", "managed")
	_, homeDev := approveTestDevice(t, f, tmp, "homebox", "mac", "managed")

	sess, err := f.Agents.ApplyNodeEvent("workbox", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "srv-ho-1",
			CWD:          "/tmp/repo-ho",
			Name:         "srv-worker",
			ExplicitName: true,
			State:        "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        "topic-srv-1",
		Target:         sess.SessionID,
	}); err != nil {
		t.Fatal(err)
	}

	// Cross-device handoff by non-admin device fails closed with 403.
	f.IdentifyOverride = func(string) *registry.Device { return homeDev }
	if st, _, b := doRawReq(t, srv.URL+"/v1/sessions/"+sess.SessionID+"/handoff", http.MethodPost, `{"message":"hi"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("cross-device handoff expected 403, got %d (%s)", st, string(b))
	}

	// Owning non-admin device succeeds via both /v1/sessions/{id}/handoff and /v1/sessions/handoff.
	f.IdentifyOverride = func(string) *registry.Device { return workDev }
	if st, _, b := doRawReq(t, srv.URL+"/v1/sessions/"+sess.SessionID+"/handoff", http.MethodPost, `{"message":"Step 1 done","next_step":"Run step 2","status":"ready"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"channel_id":"general"`) || !strings.Contains(string(b), `"topic_id":"topic-srv-1"`) {
		t.Fatalf("POST /v1/sessions/{id}/handoff failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/sessions/handoff", http.MethodPost, `{"harness":"claude","cwd":"/tmp/repo-ho","message":"Inferred session handoff"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), sess.SessionID) {
		t.Fatalf("POST /v1/sessions/handoff failed: %d (%s)", st, string(b))
	}
}

func TestManagedEventWatchAndNotesBoundaries(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	approveTestDevice(t, f, tmp, "laptop", "mac", "managed")
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// Admin publishes an infra event and devices publish sessions.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{
		"type":"infra.alert","severity":"critical","source":"core","actor":"lighthouse","title":"admin-only secret event"
	}`, nil, ""); st != http.StatusAccepted && st != http.StatusOK {
		t.Fatalf("admin POST /v1/events failed: %d", st)
	}
	if _, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{Harness: "claude", RawID: "off-1", State: "working", CWD: "/tmp/o"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{Harness: "claude", RawID: "lap-1", State: "working", CWD: "/tmp/l"},
	}); err != nil {
		t.Fatal(err)
	}

	f.IdentifyOverride = func(string) *registry.Device { return office }

	// 1. Managed device cannot emit non-external.* or severity=critical events.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{"type":"infra.alert","title":"spoof"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-external event from managed device, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/events", http.MethodPost, `{"type":"external.alert","severity":"critical","title":"page"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for critical severity from managed device, got %d", st)
	}

	// 2. Managed device GET /v1/events does not see admin/core or other-device events.
	if st, _, b := doRawReq(t, srv.URL+"/v1/events", http.MethodGet, "", nil, ""); st != http.StatusOK || strings.Contains(string(b), "admin-only secret event") {
		t.Fatalf("expected managed GET /v1/events scoped away from admin events, got %d (%s)", st, string(b))
	}

	// 3. Managed device cannot create assistant:* watches or cross-device watches.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/sessions/watches", http.MethodPost, `{
		"watcher_device":"assistant","session_id":"assistant:general","target":"office:claude:off-1"
	}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 creating assistant watch from managed device, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/sessions/watches", http.MethodPost, `{
		"watcher_device":"laptop","session_id":"laptop:claude:lap-1","target":"office:claude:off-1"
	}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 creating cross-device watch from managed device, got %d", st)
	}

	// 4. Managed device cannot post notes onto another device's session.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/sessions/laptop:claude:lap-1/notes", http.MethodPost, `{"note":"tamper"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 posting note on cross-device session, got %d", st)
	}
}

func TestEventsHTTPCursorPagination(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	for i := 1; i <= 5; i++ {
		if _, _, err := f.Events.Publish(events.Event{
			Type:      "infra.metric",
			Severity:  "info",
			Source:    "core",
			DedupeKey: fmt.Sprintf("http-page-%d", i),
			Title:     fmt.Sprintf("ev-%d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	type eventsPageResp struct {
		Events       []events.Event `json:"events"`
		HasMore      bool           `json:"has_more"`
		NextBeforeID int64          `json:"next_before_id"`
	}

	var p1 eventsPageResp
	if err := client.Call(srv.URL, http.MethodGet, "/v1/events?limit=2", nil, 3*time.Second, nil, &p1); err != nil {
		t.Fatalf("GET /v1/events page 1 failed: %v", err)
	}
	if !p1.HasMore || len(p1.Events) != 2 || p1.NextBeforeID != p1.Events[1].ID || p1.Events[0].Title != "ev-5" || p1.Events[1].Title != "ev-4" {
		t.Fatalf("unexpected page 1: %+v", p1)
	}

	var p2 eventsPageResp
	if err := client.Call(srv.URL, http.MethodGet, fmt.Sprintf("/v1/events?limit=2&before_id=%d", p1.NextBeforeID), nil, 3*time.Second, nil, &p2); err != nil {
		t.Fatalf("GET /v1/events page 2 failed: %v", err)
	}
	if !p2.HasMore || len(p2.Events) != 2 || p2.NextBeforeID != p2.Events[1].ID || p2.Events[0].Title != "ev-3" || p2.Events[1].Title != "ev-2" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	var p3 eventsPageResp
	if err := client.Call(srv.URL, http.MethodGet, fmt.Sprintf("/v1/events?limit=2&before_id=%d", p2.NextBeforeID), nil, 3*time.Second, nil, &p3); err != nil {
		t.Fatalf("GET /v1/events page 3 failed: %v", err)
	}
	if p3.HasMore || p3.NextBeforeID != 0 || len(p3.Events) != 1 || p3.Events[0].Title != "ev-1" {
		t.Fatalf("unexpected page 3: %+v", p3)
	}
}
