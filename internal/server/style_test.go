package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/styleguide"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestStyleGuideRoutesAuthAndValidation(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.EdgeToken = "test-edge-token"
	nonAdminHdrs := map[string]string{
		tlsdns.HeaderEdgeToken: "test-edge-token",
		tlsdns.HeaderClientIP:  office.IP,
	}

	// 1. Enrolled non-admin device can GET /v1/style-guide and receives seeded DefaultGuide.
	st, _, body := doRawReq(t, srv.URL+"/v1/style-guide", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK {
		t.Fatalf("non-admin GET /v1/style-guide expected 200, got %d body=%s", st, string(body))
	}
	var got struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		SHA256  string `json:"sha256"`
		Bytes   int    `json:"bytes"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal style guide: %v", err)
	}
	if got.Path != styleguide.VaultRelPath || got.Content != styleguide.DefaultGuide || got.SHA256 != styleguide.SHA256Hex(styleguide.DefaultGuide) || got.Bytes != len(styleguide.DefaultGuide) {
		t.Fatalf("unexpected initial style guide response: %+v", got)
	}

	// 2. Non-admin device is forbidden (403) from PUT /v1/style-guide.
	st, _, _ = doRawReq(t, srv.URL+"/v1/style-guide", http.MethodPut, `{"content":"# Custom\n- Short lines.\n"}`, nonAdminHdrs, "")
	if st != http.StatusForbidden {
		t.Fatalf("non-admin PUT /v1/style-guide expected 403, got %d", st)
	}

	// 3. Admin device validation errors return 400.
	for _, badBody := range []string{
		`{"content":"   \n\n"}`,
		`{"content":` + mustJSONString(strings.Repeat("x", styleguide.MaxBytes+1)) + `}`,
		`{"content":` + mustJSONString("# Bad\n"+styleguide.MarkerStart+"\n") + `}`,
	} {
		st, _, _ = doRawReq(t, srv.URL+"/v1/style-guide", http.MethodPut, badBody, nil, "")
		if st != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid body %q, got %d", badBody, st)
		}
	}

	// 4. Admin PUT updates _agent/STYLE.md and subsequent GET reflects it.
	updated := "# Team Style\r\n- Use active voice.\r\n\r\n"
	st, _, putBody := doRawReq(t, srv.URL+"/v1/style-guide", http.MethodPut, `{"content":`+mustJSONString(updated)+`}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("admin PUT /v1/style-guide expected 200, got %d body=%s", st, string(putBody))
	}
	st, _, getBody := doRawReq(t, srv.URL+"/v1/style-guide", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK {
		t.Fatalf("GET after PUT expected 200, got %d", st)
	}
	var after struct {
		Content string `json:"content"`
		SHA256  string `json:"sha256"`
	}
	if err := json.Unmarshal(getBody, &after); err != nil {
		t.Fatal(err)
	}
	want := "# Team Style\n- Use active voice.\n"
	if after.Content != want || after.SHA256 != styleguide.SHA256Hex(want) {
		t.Fatalf("unexpected updated style guide: %+v", after)
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
