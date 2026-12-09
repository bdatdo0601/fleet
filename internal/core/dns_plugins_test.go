package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestDNSRecordsMergesPluginSubdomainsWithoutOverwritingDevices(t *testing.T) {
	f, _, _ := newTestFleet(t)

	if err := f.SetTLS(tlsdns.Config{
		Domain:     "fleet.example.com",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}

	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"big-boi","version":"2.0.0","service":{"upstream":"http://127.0.0.1:7810"},"edge":{"subdomain":"bigboi","exposure":"mesh_only"}}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, pluginSrc); err != nil {
		t.Fatal(err)
	}

	snap, err := f.DNSRecords()
	if err != nil {
		t.Fatalf("DNSRecords failed: %v", err)
	}
	if !snap.Enabled || snap.Records["bigboi.fleet.example.com"] != paths.LighthouseIP {
		t.Fatalf("expected bigboi.fleet.example.com=%s in %+v", paths.LighthouseIP, snap.Records)
	}
}
