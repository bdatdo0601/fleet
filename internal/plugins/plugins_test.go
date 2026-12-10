package plugins

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSamplePluginDir(t *testing.T, root, name, manifestJSON string, includeSkill bool) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if includeSkill {
		skDir := filepath.Join(dir, "skills", name)
		if err := os.MkdirAll(skDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: test skill\n---\nBody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstallLoadHealthAndRemove(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "description": "Personal studio plugin",
  "service": { "upstream": "` + srv.URL + `", "health": "/healthz" },
  "edge": { "subdomain": "bigboi", "exposure": "mesh_only" },
  "mcp": { "url": "` + srv.URL + `/mcp", "transport": "streamable-http", "tags": ["personal"] },
  "skills": ["./skills/big-boi"]
}`
	srcDir := writeSamplePluginDir(t, srcRoot, "big-boi", manifest, true)

	inst, err := Install(stateDir, srcDir)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if inst.Manifest.Name != "big-boi" || len(inst.SkillDirs) != 1 {
		t.Fatalf("unexpected installed plugin: %+v", inst)
	}

	all, err := LoadAll(stateDir)
	if err != nil || len(all) != 1 {
		t.Fatalf("LoadAll = %+v, err=%v", all, err)
	}
	if all[0].Manifest.Edge == nil || all[0].Manifest.Edge.Subdomain != "bigboi" {
		t.Fatalf("missing edge config: %+v", all[0])
	}

	st := CheckHealth(context.Background(), all[0], srv.Client())
	if !st.Healthy || st.StatusCode != http.StatusOK {
		t.Fatalf("expected healthy plugin, got %+v", st)
	}

	if err := Remove(stateDir, "big-boi"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	allAfter, err := LoadAll(stateDir)
	if err != nil || len(allAfter) != 0 {
		t.Fatalf("expected 0 plugins after Remove, got %+v err=%v", allAfter, err)
	}
}

func TestValidationAndConflicts(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	badUpstream := `{
  "name": "ssrf",
  "version": "1.0.0",
  "service": { "upstream": "http://169.254.169.254" }
}`
	dirBad := writeSamplePluginDir(t, srcRoot, "ssrf", badUpstream, false)
	if _, err := Install(stateDir, dirBad); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected non-loopback upstream rejection, got %v", err)
	}

	reservedSub := `{
  "name": "evil",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:9999" },
  "edge": { "subdomain": "fleet" }
}`
	dirRes := writeSamplePluginDir(t, srcRoot, "evil", reservedSub, false)
	if _, err := Install(stateDir, dirRes); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("expected reserved subdomain rejection, got %v", err)
	}

	validOne := `{
  "name": "alpha",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:7810" },
  "edge": { "subdomain": "app" }
}`
	validTwo := `{
  "name": "beta",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:7811" },
  "edge": { "subdomain": "app" }
}`
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "alpha", validOne, false)); err != nil {
		t.Fatalf("first install failed: %v", err)
	}
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "beta", validTwo, false)); err == nil || !strings.Contains(err.Error(), "already claimed") {
		t.Fatalf("expected duplicate subdomain conflict, got %v", err)
	}

	traversal := `{
  "name": "trav",
  "version": "1.0.0",
  "skills": ["../../outside"]
}`
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "trav", traversal, false)); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected skill path traversal error, got %v", err)
	}

	validFrameAncestors := `{
  "name": "frameok",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:7812" },
  "edge": { "subdomain": "frameok", "frame_ancestors": ["https://datbdo.com", "https://*.datbdo.com"] }
}`
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "frameok", validFrameAncestors, false)); err != nil {
		t.Fatalf("expected valid frame_ancestors to install, got %v", err)
	}

	for _, badFA := range []string{
		"http://datbdo.com",
		"https://datbdo.com/path",
		"https://*",
		"https://datbdo.com; script-src *",
	} {
		badManifest := `{
  "name": "framebad",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:7813" },
  "edge": { "subdomain": "framebad", "frame_ancestors": ["` + badFA + `"] }
}`
		if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "framebad", badManifest, false)); err == nil {
			t.Fatalf("expected error for invalid edge.frame_ancestors %q", badFA)
		}
	}
}
