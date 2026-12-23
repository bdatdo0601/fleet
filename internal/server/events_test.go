package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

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
