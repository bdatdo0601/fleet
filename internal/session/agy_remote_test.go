package session

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBuildAntigravityRemoteURL(t *testing.T) {
	t.Parallel()
	convID := "74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"

	if got := BuildAntigravityRemoteURL("", "inst-v2", convID, false); got != "https://antigravity.google.com/r/inst-v2?p=c%2F"+convID {
		t.Fatalf("unexpected default URL: %q", got)
	}
	if got := BuildAntigravityRemoteURL("https://antigravity.google", "inst-v2", convID, false); got != "https://antigravity.google.com/r/inst-v2?p=c%2F"+convID {
		t.Fatalf("expected antigravity.google normalized to antigravity.google.com, got %q", got)
	}
	if got := BuildAntigravityRemoteURL("https://antigravity.google.com/extra", "inst-v2", "not-a-uuid", false); got != "https://antigravity.google.com/r/inst-v2" {
		t.Fatalf("expected non-UUID omitted and origin path stripped, got %q", got)
	}
	if got := BuildAntigravityRemoteURL("https://antigravity.google.com", "inst-v2", convID, true); got != "https://antigravity.google.com/r/inst-v2?p=c%2F"+convID+"&enableBusinessSignIn=true" {
		t.Fatalf("unexpected enterprise URL: %q", got)
	}
	if got := BuildAntigravityRemoteURL("https://evil.example", "inst-v2", convID, false); got != "" {
		t.Fatalf("expected invalid origin rejected, got %q", got)
	}
	if got := BuildAntigravityRemoteURL("http://antigravity.google.com", "inst-v2", convID, false); got != "" {
		t.Fatalf("expected non-https origin rejected, got %q", got)
	}
	if got := BuildAntigravityRemoteURL("https://antigravity.google.com", "", convID, false); got != "" {
		t.Fatalf("expected empty instanceID rejected, got %q", got)
	}
}

func TestNormalizeAntigravityRemoteURL(t *testing.T) {
	t.Parallel()
	convID := "74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"
	otherConv := "11111111-2222-3333-4444-555555555555"

	if got := NormalizeAntigravityRemoteURL("https://antigravity.google/r/abc-v2", convID); got != "https://antigravity.google.com/r/abc-v2?p=c%2F"+convID {
		t.Fatalf("expected host normalized and conversation param appended, got %q", got)
	}
	if got := NormalizeAntigravityRemoteURL("https://antigravity.google.com/r/abc-v2?p=c%2F"+otherConv, convID); got != "https://antigravity.google.com/r/abc-v2?p=c%2F"+otherConv {
		t.Fatalf("expected existing p param preserved, got %q", got)
	}
	if got := NormalizeAntigravityRemoteURL("https://antigravity.google/remote/sess-1", convID); got != "https://antigravity.google.com/remote/sess-1" {
		t.Fatalf("expected /remote/ host normalized without adding ?p=, got %q", got)
	}
	for _, bad := range []string{
		"",
		"http://antigravity.google.com/r/abc-v2",
		"https://antigravity.google.com/",
		"https://antigravity.google.com/r/",
		"https://antigravity.google.com/remote/c",
		"https://antigravity.google.com/remote/c/",
		"https://example.com/r/abc-v2",
	} {
		if got := NormalizeAntigravityRemoteURL(bad, convID); got != "" {
			t.Fatalf("expected %q rejected, got %q", bad, got)
		}
	}
}

func TestFetchAgyRemoteControlInfoAndResolve(t *testing.T) {
	if _, err := FetchAgyRemoteControlInfo(t.Context(), "example.com:8080", "tok"); err == nil {
		t.Fatal("expected non-loopback host rejected")
	}

	var gotPath, gotProto, gotCSRF string
	enabled := true
	statusCode := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotProto = r.Header.Get("Connect-Protocol-Version")
		gotCSRF = r.Header.Get("x-antigravity-csrf-token")
		if statusCode != http.StatusOK {
			http.Error(w, "boom", statusCode)
			return
		}
		_ = json.NewEncoder(w).Encode(AgyRemoteControlInfo{
			Enabled:         enabled,
			InstanceID:      "48240b1a-b4c3-41a0-b83f-3c251283c63d-v2",
			CompanionOrigin: "https://antigravity.google",
		})
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	info, err := FetchAgyRemoteControlInfo(t.Context(), u.Host, "csrf-123")
	if err != nil {
		t.Fatalf("FetchAgyRemoteControlInfo failed: %v", err)
	}
	if gotPath != "/exa.language_server_pb.LanguageServerService/GetRemoteControlInfo" || gotProto != "1" || gotCSRF != "csrf-123" {
		t.Fatalf("unexpected RPC request: path=%q proto=%q csrf=%q", gotPath, gotProto, gotCSRF)
	}
	if !info.Enabled || info.InstanceID != "48240b1a-b4c3-41a0-b83f-3c251283c63d-v2" {
		t.Fatalf("unexpected RPC response: %+v", info)
	}

	// Setup fake app data dir with hub json + antigravity_state.pbtxt.
	appDir := t.TempDir()
	daemonDir := filepath.Join(appDir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_AGY_APP_DATA_DIR", appDir)
	stateUUID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if err := os.WriteFile(filepath.Join(appDir, "antigravity_state.pbtxt"), []byte(`installation_uuid: "`+stateUUID+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadAgyAppInstallationUUID(); got != stateUUID {
		t.Fatalf("expected installation_uuid %q, got %q", stateUUID, got)
	}

	portNum := strings.Split(u.Host, ":")[1]
	hubJSON := `{"pid":` + strconv.Itoa(os.Getpid()) + `,"httpPort":` + portNum + `,"csrfToken":"hub-csrf"}`
	if err := os.WriteFile(filepath.Join(daemonDir, "hub_1.json"), []byte(hubJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	convID := "74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"
	if got := ResolveAgyAppRemoteURL(t.Context(), convID); got != "https://antigravity.google.com/r/48240b1a-b4c3-41a0-b83f-3c251283c63d-v2?p=c%2F"+convID {
		t.Fatalf("expected enabled RPC URL, got %q", got)
	}

	// Explicitly disabled must return "" without falling back to antigravity_state.pbtxt.
	enabled = false
	if got := ResolveAgyAppRemoteURL(t.Context(), convID); got != "" {
		t.Fatalf("expected disabled RPC to return empty URL, got %q", got)
	}

	// RPC error falls back to antigravity_state.pbtxt with -v2 suffix.
	statusCode = http.StatusInternalServerError
	if got := ResolveAgyAppRemoteURL(t.Context(), convID); got != "https://antigravity.google.com/r/"+stateUUID+"-v2?p=c%2F"+convID {
		t.Fatalf("expected state fallback URL on RPC failure, got %q", got)
	}
}
