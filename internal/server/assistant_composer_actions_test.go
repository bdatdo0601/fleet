package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestAssistantComposerActionsRoutesAndSecurity(t *testing.T) {
	t.Parallel()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"fast_path": map[string]any{"type": "choice", "choice": "custom.nav_logs", "confidence": 0.95},
				},
			})
		case "/api/alpha/extractions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"service": map[string]any{"value": "api", "p_null": 0.01},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = assistant.DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// List composer actions returns built-in actions plus Stage 1/2 models.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/composer/actions", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET composer actions expected 200, got %d (%s)", st, string(body))
	}
	var listResp struct {
		Actions         []assistant.ComposerAction `json:"actions"`
		DecisionModel   string                     `json:"decision_model"`
		ExtractionModel string                     `json:"extraction_model"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Actions) < 12 || listResp.DecisionModel == "" || listResp.ExtractionModel == "" {
		t.Fatalf("unexpected composer actions list response: len=%d decision=%q extract=%q",
			len(listResp.Actions), listResp.DecisionModel, listResp.ExtractionModel)
	}

	// Built-in actions cannot be overwritten or deleted, and PATCH validates enabled boolean.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodPut,
		`{"label":"Overwrite","trigger":"spawn","target_kind":"client","target_ref":"navigate"}`, nil, ""); st != http.StatusConflict {
		t.Fatalf("PUT builtin expected 409, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodDelete, "", nil, ""); st != http.StatusBadRequest {
		t.Fatalf("DELETE builtin expected 400, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodPatch, `{}`, nil, ""); st != http.StatusBadRequest {
		t.Fatalf("PATCH without enabled expected 400, got %d (%s)", st, string(b))
	}

	// Toggle built-in action enabled flag via PATCH and verify via GET detail.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodPatch, `{"enabled":false}`, nil, ""); st != http.StatusOK {
		t.Fatalf("PATCH disable expected 200, got %d (%s)", st, string(b))
	}
	st, _, detailBody := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET detail expected 200, got %d (%s)", st, string(detailBody))
	}
	var detailResp struct {
		Action assistant.ComposerAction `json:"action"`
	}
	if err := json.Unmarshal(detailBody, &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Action.Enabled {
		t.Fatal("expected spawn_session enabled=false after PATCH")
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/spawn_session", http.MethodPatch, `{"enabled":true}`, nil, ""); st != http.StatusOK {
		t.Fatalf("PATCH re-enable expected 200, got %d (%s)", st, string(b))
	}

	// Create custom action via PUT, dry-run via POST .../test, and delete via DELETE.
	putPayload := `{
		"label": "Open service logs",
		"description": "Navigate directly to service logs",
		"trigger": "User asks to inspect or open service logs",
		"examples": ["open fleet logs for api"],
		"target_kind": "client",
		"target_ref": "navigate",
		"execution_policy": "auto",
		"transcript_mode": "silent_toast",
		"input_schema": {
			"type": "object",
			"properties": {"service": {"type": "string", "title": "Service"}},
			"required": ["service"]
		},
		"extract_fields": {
			"service": {"type": "text", "instructions": "Target service name"}
		}
	}`
	st, _, putBody := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/custom.nav_logs", http.MethodPut, putPayload, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT custom action expected 200, got %d (%s)", st, string(putBody))
	}
	var putResp struct {
		Action assistant.ComposerAction `json:"action"`
	}
	if err := json.Unmarshal(putBody, &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Action.ID != "custom.nav_logs" || putResp.Action.Source != assistant.ActionSourceCustom || putResp.Action.ApprovedBy != "ui" {
		t.Fatalf("unexpected custom PUT response: %+v", putResp.Action)
	}

	st, _, testBody := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/custom.nav_logs/test", http.MethodPost,
		`{"utterances":["open fleet logs for api"],"channel":"general"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST test expected 200, got %d (%s)", st, string(testBody))
	}
	var testResp assistant.ActionTestResponse
	if err := json.Unmarshal(testBody, &testResp); err != nil {
		t.Fatal(err)
	}
	if !testResp.AllPassed || len(testResp.Cases) != 1 || !testResp.Cases[0].RetrievedTop || !testResp.Cases[0].Stage1Passed || !testResp.Cases[0].UICompiled {
		t.Fatalf("expected all_passed test response, got %+v", testResp)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/custom.nav_logs", http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE custom action expected 200, got %d (%s)", st, string(b))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/composer/actions/custom.nav_logs", http.MethodGet, "", nil, ""); st != http.StatusNotFound {
		t.Fatalf("GET deleted action expected 404, got %d", st)
	}

	// Non-admin managed peer device must receive 403 on all composer action management routes.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/assistant/composer/actions", ""},
		{http.MethodGet, "/v1/assistant/composer/actions/spawn_session", ""},
		{http.MethodPut, "/v1/assistant/composer/actions/custom.denied", putPayload},
		{http.MethodPatch, "/v1/assistant/composer/actions/spawn_session", `{"enabled":false}`},
		{http.MethodPost, "/v1/assistant/composer/actions/spawn_session/test", `{"utterances":["spawn codex"]}`},
		{http.MethodDelete, "/v1/assistant/composer/actions/spawn_session", ""},
	} {
		st, _, _ := doRawReq(t, srv.URL+tc.path, tc.method, tc.body, nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("managed %s %s expected 403, got %d", tc.method, tc.path, st)
		}
	}
}
