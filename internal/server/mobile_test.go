package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestMobileTemplateEndpoint(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	if err := f.SetTLS(tlsdns.Config{
		Domain:     "fleet.example.com",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}

	var res core.MobileTemplateResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/mobile-template", nil, 5*time.Second, nil, &res); err != nil {
		t.Fatalf("GET /v1/mobile-template failed: %v", err)
	}
	if res.Group != "admin" || res.CA == "" || res.CAID == "" || res.Lighthouse == nil {
		t.Fatalf("unexpected response: %+v", res)
	}
	if res.Lighthouse.DNSDomain != "fleet.example.com" {
		t.Fatalf("expected DNSDomain=fleet.example.com, got %q", res.Lighthouse.DNSDomain)
	}
	if strings.Contains(res.Config, "  key: |") || strings.Contains(res.Config, "  cert: |") {
		t.Fatalf("expected keyless config, got:\n%s", res.Config)
	}
	if !strings.Contains(res.Config, "mobile_nebula:") || !strings.Contains(res.Config, "fleet.example.com") {
		t.Fatalf("expected mobile_nebula DNS section in config:\n%s", res.Config)
	}

	// Invalid group returns 400.
	err := client.Call(srv.URL, http.MethodGet, "/v1/mobile-template?group=invalid", nil, 5*time.Second, nil, &res)
	apiErr, ok := errors.AsType[*client.APIError](err)
	if !ok || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid group, got err=%v", err)
	}

	// Managed device receives 403.
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return office }
	t.Cleanup(func() { f.IdentifyOverride = nil })
	err = client.Call(srv.URL, http.MethodGet, "/v1/mobile-template", nil, 5*time.Second, nil, &res)
	apiErr, ok = errors.AsType[*client.APIError](err)
	if !ok || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for managed device, got err=%v", err)
	}
}
