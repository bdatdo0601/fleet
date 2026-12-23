package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/toolplane"
)

func TestToolPlaneUDSStandaloneWithoutAssistant(t *testing.T) {
	tmp := t.TempDir()
	tp, err := toolplane.Open(toolplane.Opts{
		StateRoot: tmp,
		VaultRoot: filepath.Join(tmp, "vault"),
		BaseURL:   "https://fleet.test",
	})
	if err != nil {
		t.Fatalf("open toolplane: %v", err)
	}
	defer func() { _ = tp.Close() }()

	uds := NewToolPlaneUDSServer(tp, filepath.Join(tmp, "toolplane.sock"), "secret-tok")
	h := uds.Handler()

	// Unauthorized fails closed
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}

	// Directive read/write works standalone
	req := httptest.NewRequest(http.MethodPut, "/v1/directives/style", bytes.NewBufferString(`{"content":"# Custom Style\n- Short sentences.\n"}`))
	req.Header.Set("Authorization", "Bearer secret-tok")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Custom Style") {
		t.Fatalf("PUT directive failed: %d %s", rr.Code, rr.Body.String())
	}

	// Pack listing returns built-in packs
	req = httptest.NewRequest(http.MethodPost, "/v1/tools/packs", bytes.NewBufferString(`{"kind":"assistant","id":"general","trust_tier":"trusted"}`))
	req.Header.Set("Authorization", "Bearer secret-tok")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "fleet-vault") || !strings.Contains(rr.Body.String(), "fleet-policy") {
		t.Fatalf("POST /v1/tools/packs unexpected: %d %s", rr.Code, rr.Body.String())
	}

	// Approval registration & decision works one-way
	req = httptest.NewRequest(http.MethodPost, "/v1/approvals", bytes.NewBufferString(`{"principal_kind":"assistant","principal_id":"general","tool_id":"host.write_file","summary":"write file"}`))
	req.Header.Set("Authorization", "Bearer secret-tok")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /v1/approvals failed: %d %s", rr.Code, rr.Body.String())
	}
	var apr toolplane.Approval
	_ = json.Unmarshal(rr.Body.Bytes(), &apr)
	if apr.ID == "" {
		t.Fatalf("expected approval ID, got %+v", apr)
	}
	if _, err := tp.Approvals().Decide(apr.ID, "approved", "lgtm", "owner", ""); err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
}
