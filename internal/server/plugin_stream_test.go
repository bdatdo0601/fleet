package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestPluginEventStreamRoutesAndManualPullTrigger(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	pullSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad handle configured", http.StatusBadRequest)
	}))
	defer pullSrv.Close()

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": {
    "emits_prefix": "bigboi.",
    "subscribes": ["*"],
    "pull_sources": [
      {
        "name": "bluesky",
        "kind": "plugin_pull",
        "interval_minutes": 5,
        "url": "` + pullSrv.URL + `/internal/pull/bluesky"
      }
    ],
    "stream": {
      "rules": [
        {
          "id": "rule-pr",
          "name": "Merged PRs",
          "action": "allow",
          "priority": 60,
          "expr": "type == \"github.pr.merged\" && !repo_private"
        }
      ]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}

	_, _, _ = f.Events.Publish(events.Event{
		Type:      "github.pr.merged",
		Source:    "github:webhook",
		DedupeKey: "stream-pr-1",
		Title:     "PR #9 merged (bdatdo0601/big-boi)",
		Summary:   "feat: add expr filter stream",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	})

	// 1. GET /v1/plugins/big-boi/event-stream returns manifest default.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/event-stream", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET event-stream failed: %d %s", st, string(body))
	}
	var getOut struct {
		Plugin      string                     `json:"plugin"`
		HasOverride bool                       `json:"has_override"`
		Config      *events.PluginStreamConfig `json:"config"`
	}
	if err := json.Unmarshal(body, &getOut); err != nil || getOut.HasOverride || getOut.Config == nil || len(getOut.Config.Rules) != 1 {
		t.Fatalf("unexpected GET event-stream payload: %s err=%v", string(body), err)
	}

	// 2. POST preview evaluates candidate config over events.db.
	st, _, body = doRawReq(
		t,
		srv.URL+"/v1/plugins/big-boi/event-stream/preview",
		http.MethodPost,
		`{"rules":[{"id":"r-pr","name":"PRs","action":"allow","expr":"type == \"github.pr.merged\" && !repo_private"}]}`,
		nil,
		"",
	)
	if st != http.StatusOK {
		t.Fatalf("POST preview failed: %d %s", st, string(body))
	}
	var prevOut struct {
		Projected int `json:"projected"`
	}
	if err := json.Unmarshal(body, &prevOut); err != nil || prevOut.Projected != 1 {
		t.Fatalf("expected 1 projected preview item, got %s err=%v", string(body), err)
	}

	// 3. PUT override + replay saves override and projects items.
	st, _, body = doRawReq(
		t,
		srv.URL+"/v1/plugins/big-boi/event-stream?replay=true",
		http.MethodPut,
		`{"rules":[{"id":"r-pr","name":"PRs Only","action":"allow","expr":"type == \"github.pr.merged\""}]}`,
		nil,
		"",
	)
	if st != http.StatusOK {
		t.Fatalf("PUT event-stream failed: %d %s", st, string(body))
	}

	// 4. DELETE override reverts to manifest default.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/event-stream?replay=true", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE event-stream failed: %d %s", st, string(body))
	}

	// 5. POST /v1/assistant/inbox/pull/bluesky runs immediate pull and reports failing status when upstream errors.
	eng, err := assistant.Open(
		filepath.Join(f.Root, "assistant-pull-test.db"),
		filepath.Join(f.Root, "assistant-pull-test.json"),
		filepath.Join(f.Root, "vault"),
		core.NewAssistantDeps(f),
	)
	if err != nil {
		t.Fatalf("open assistant engine: %v", err)
	}
	defer func() { _ = eng.Close() }()

	asstMux := http.NewServeMux()
	routeFn := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r, nil); err != nil {
				status := http.StatusInternalServerError
				var se interface{ HTTPStatus() int }
				if errors.As(err, &se) {
					status = se.HTTPStatus()
				}
				writeJSON(w, status, map[string]string{"error": err.Error()})
			}
		}
	}
	registerAssistantRoutes(asstMux, eng, routeFn)
	asstSrv := httptest.NewServer(asstMux)
	defer asstSrv.Close()

	st, _, body = doRawReq(t, asstSrv.URL+"/v1/assistant/pull-sources/bluesky/trigger", http.MethodPost, `{}`, nil, "")
	if st == http.StatusOK && !strings.Contains(string(body), "error") {
		t.Fatalf("expected failing pull endpoint to surface error, got %d %s", st, string(body))
	}
}
