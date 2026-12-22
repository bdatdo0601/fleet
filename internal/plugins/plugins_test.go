package plugins

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

func TestPackAndInstallFromBundle(t *testing.T) {
	t.Parallel()
	srcRoot := t.TempDir()
	manifest := `{
  "name": "bundle-app",
  "version": "1.2.3",
  "service": { "upstream": "http://127.0.0.1:7899", "command": ["./runtime/run.sh"] },
  "edge": { "subdomain": "bundleapp" },
  "storage": { "collections": { "notes": { "schema": "./schemas/notes.schema.json" } } },
  "skills": ["./skills/bundle-app"]
}`
	srcDir := writeSamplePluginDir(t, srcRoot, "bundle-app", manifest, true)
	rtDir := filepath.Join(srcDir, "runtime")
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	schemaDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(schemaDir, "notes.schema.json"), []byte(`{"type":"object","properties":{"title":{"type":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	bundle, packedManifest, err := PackLocalBundle(srcDir)
	if err != nil {
		t.Fatalf("PackLocalBundle failed: %v", err)
	}
	if packedManifest.Name != "bundle-app" || len(bundle) == 0 {
		t.Fatalf("unexpected packed manifest/bundle: %+v len=%d", packedManifest, len(bundle))
	}

	stateDir := t.TempDir()
	inst, err := InstallFromBundle(stateDir, bytes.NewReader(bundle))
	if err != nil {
		t.Fatalf("InstallFromBundle failed: %v", err)
	}
	if inst.Manifest.Name != "bundle-app" || len(inst.SkillDirs) != 1 {
		t.Fatalf("unexpected installed plugin: %+v", inst)
	}
	rtInfo, err := os.Stat(filepath.Join(inst.Dir, "runtime", "run.sh"))
	if err != nil {
		t.Fatalf("missing runtime executable: %v", err)
	}
	if rtInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permission preserved, got %v", rtInfo.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(inst.Dir, "schemas", "notes.schema.json")); err != nil {
		t.Fatalf("missing copied schema: %v", err)
	}

	if _, err := InstallFromBundle(stateDir, strings.NewReader("not-gzip")); err == nil {
		t.Fatal("expected invalid gzip bundle to fail")
	}

	// Reject tar path traversal and symlinks in InstallFromBundle.
	for _, tc := range []struct {
		name string
		hdr  *tar.Header
	}{
		{
			name: "traversal",
			hdr:  &tar.Header{Name: "../escape.txt", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg},
		},
		{
			name: "symlink",
			hdr:  &tar.Header{Name: "link", Mode: 0o777, Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink},
		},
	} {
		var badBuf bytes.Buffer
		gz := gzip.NewWriter(&badBuf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(tc.hdr); err != nil {
			t.Fatal(err)
		}
		if tc.hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte("hi")); err != nil {
				t.Fatal(err)
			}
		}
		_ = tw.Close()
		_ = gz.Close()
		if _, err := InstallFromBundle(stateDir, &badBuf); err == nil {
			t.Fatalf("expected %s bundle to be rejected", tc.name)
		}
	}
}

func TestManifestPushAndPullSourcesValidation(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "ev-plugin",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "ev.",
    "subscribes": ["github.*"],
    "webhook": "http://127.0.0.1:7810/internal/fleet-events",
    "push_sources": [
      {
        "name": "stripe-hook",
        "kind": "plugin_webhook",
        "webhook_secret_op_ref": "op://FleetAgent/Stripe/webhook_secret",
        "forward_url": "http://127.0.0.1:7810/internal/push/stripe",
        "default_channel": "work"
      }
    ],
    "pull_sources": [
      {
        "name": "bluesky",
        "kind": "plugin_pull",
        "interval_minutes": 15,
        "url": "http://127.0.0.1:7810/internal/pull/bluesky"
      },
      {
        "name": "go-blog",
        "kind": "rss",
        "interval_minutes": 60,
        "url": "https://go.dev/blog/feed.atom"
      },
      {
        "name": "digest-check",
        "kind": "assistant",
        "interval_minutes": 120,
        "default_channel": "general",
        "prompt": "Summarize new plugin activity."
      }
    ]
  }
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "ev-plugin", valid, false))
	if err != nil {
		t.Fatalf("expected valid push/pull manifest to install, got %v", err)
	}
	if len(inst.Manifest.Events.PushSources) != 1 || len(inst.Manifest.Events.PullSources) != 3 {
		t.Fatalf("unexpected events config: %+v", inst.Manifest.Events)
	}

	invalidManifests := []string{
		`{"name":"bad-pull","version":"1.0.0","events":{"pull_sources":[{"name":"bsky","kind":"plugin_pull","url":"https://evil.example.com/pull"}]}}`,
		`{"name":"bad-fwd","version":"1.0.0","events":{"push_sources":[{"name":"hook","forward_url":"http://169.254.169.254/hook"}]}}`,
		`{"name":"bad-kind","version":"1.0.0","events":{"pull_sources":[{"name":"x","kind":"unknown","url":"https://example.com"}]}}`,
		`{"name":"bad-asst","version":"1.0.0","events":{"pull_sources":[{"name":"x","kind":"assistant"}]}}`,
	}
	for i, raw := range invalidManifests {
		dir := writeSamplePluginDir(t, srcRoot, "bad-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid manifest #%d to be rejected: %s", i, raw)
		}
	}
}

func TestManifestCapabilitiesProfilesStreamAndExposure(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "msg-plugin",
  "version": "1.0.0",
  "capabilities": ["spawn", "tracked_paths", "conversation", "spawn"],
  "secrets": {
    "profiles": ["Work", "personal", "work"],
    "fields": [{"env": "TOKEN", "field": "token", "required": true}]
  },
  "mcp": {
    "url": "http://127.0.0.1:7890/mcp",
    "exposure": "all_devices"
  },
  "events": {
    "emits_prefix": "msg.",
    "stream_sources": [
      {"name": "socket", "url": "http://127.0.0.1:7890/events/stream"}
    ]
  },
  "conversation": {
    "provider": "slack",
    "read_tool": "mcp__msg-plugin__read_messages"
  }
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "msg-plugin", valid, false))
	if err != nil {
		t.Fatalf("expected valid manifest to install, got %v", err)
	}
	if !inst.Manifest.HasCapability(CapabilitySpawn) || !inst.Manifest.HasCapability(CapabilityTrackedPaths) || !inst.Manifest.HasCapability(CapabilityConversation) {
		t.Fatalf("expected capabilities parsed, got %+v", inst.Manifest.Capabilities)
	}
	if len(inst.Manifest.Capabilities) != 3 {
		t.Fatalf("expected deduped capabilities, got %+v", inst.Manifest.Capabilities)
	}
	if len(inst.Manifest.Secrets.Profiles) != 2 || inst.Manifest.Secrets.Profiles[0] != "work" || inst.Manifest.Secrets.Profiles[1] != "personal" {
		t.Fatalf("unexpected normalized profiles: %+v", inst.Manifest.Secrets.Profiles)
	}
	if inst.Manifest.MCP.Exposure != "all_devices" {
		t.Fatalf("expected all_devices exposure, got %q", inst.Manifest.MCP.Exposure)
	}
	if len(inst.Manifest.Events.StreamSources) != 1 || inst.Manifest.Events.StreamSources[0].Name != "socket" {
		t.Fatalf("unexpected stream_sources: %+v", inst.Manifest.Events.StreamSources)
	}
	if inst.Manifest.Conversation == nil || inst.Manifest.Conversation.Provider != "slack" {
		t.Fatalf("unexpected conversation config: %+v", inst.Manifest.Conversation)
	}

	if err := AddManifestSecretsProfiles(stateDir, "msg-plugin", "staging"); err != nil {
		t.Fatalf("AddManifestSecretsProfiles failed: %v", err)
	}
	reloaded, err := LoadOne(stateDir, "msg-plugin")
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Manifest.Secrets.Profiles) != 3 || reloaded.Manifest.Secrets.Profiles[2] != "staging" {
		t.Fatalf("expected staging profile persisted, got %+v", reloaded.Manifest.Secrets.Profiles)
	}

	invalid := []string{
		`{"name":"bad-cap","version":"1.0.0","capabilities":["root"]}`,
		`{"name":"bad-exp","version":"1.0.0","mcp":{"url":"http://127.0.0.1:8080/mcp","exposure":"public"}}`,
		`{"name":"bad-tag","version":"1.0.0","mcp":{"url":"http://127.0.0.1:8080/mcp","exposure":"tagged"}}`,
		`{"name":"bad-sse","version":"1.0.0","events":{"stream_sources":[{"name":"s","url":"https://evil.com/stream"}]}}`,
		`{"name":"bad-prof","version":"1.0.0","secrets":{"profiles":["Bad Profile!"]}}`,
		`{"name":"bad-conv","version":"1.0.0","conversation":{"provider":"Bad Provider"}}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid manifest #%d to fail: %s", i, raw)
		}
	}
}

func TestManifestMultiMCPAndPolicyFields(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "big-boi",
  "version": "2.1.0",
  "mcp": {
    "url": "http://127.0.0.1:9100/mcp",
    "exposure": "personal_devices",
    "load_mode": "DEFAULT",
    "approval_policy": "WRITES_ONLY",
    "require_personal": true,
    "repos": ["Big-Boi", "big-boi"],
    "require_approval_tools": ["Vault_Delete"]
  },
  "mcp_servers": [
    {
      "name": "big-boi-gsuite",
      "url": "http://127.0.0.1:9100/mcp/gsuite",
      "transport": "HTTP",
      "exposure": "personal_devices",
      "load_mode": "on_demand",
      "approval_policy": "writes_only"
    },
    {
      "name": "big-boi-doordash",
      "url": "http://127.0.0.1:9100/mcp/doordash",
      "exposure": "tagged",
      "tags": ["Personal", "Laptop"],
      "load_mode": "on_demand",
      "approval_policy": "all"
    }
  ]
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "big-boi", valid, false))
	if err != nil {
		t.Fatalf("expected valid multi-MCP manifest to install, got %v", err)
	}
	if !inst.Manifest.HasMCP() {
		t.Fatal("expected HasMCP() to be true")
	}
	all := inst.Manifest.AllMCPServers()
	if len(all) != 3 {
		t.Fatalf("expected 3 MCP servers, got %+v", all)
	}
	if all[0].Name != "big-boi" || all[0].LoadMode != "default" || all[0].ApprovalPolicy != "writes_only" {
		t.Fatalf("unexpected normalized primary MCP: %+v", all[0])
	}
	if all[0].RequirePersonal == nil || !*all[0].RequirePersonal {
		t.Fatalf("expected require_personal=true, got %+v", all[0].RequirePersonal)
	}
	if len(all[0].Repos) != 1 || all[0].Repos[0] != "big-boi" {
		t.Fatalf("expected normalized repos, got %+v", all[0].Repos)
	}
	if len(all[0].RequireApprovalTools) != 1 || all[0].RequireApprovalTools[0] != "vault_delete" {
		t.Fatalf("expected normalized require_approval_tools, got %+v", all[0].RequireApprovalTools)
	}
	if all[1].Name != "big-boi-gsuite" || all[1].Transport != "http" || all[1].LoadMode != "on_demand" {
		t.Fatalf("unexpected gsuite MCP: %+v", all[1])
	}
	if all[2].Name != "big-boi-doordash" || all[2].ApprovalPolicy != "all" || len(all[2].Tags) != 2 {
		t.Fatalf("unexpected doordash MCP: %+v", all[2])
	}

	invalid := []string{
		`{"name":"bad-lm","version":"1.0.0","mcp":{"url":"http://127.0.0.1:9100/mcp","load_mode":"eager"}}`,
		`{"name":"bad-ap","version":"1.0.0","mcp":{"url":"http://127.0.0.1:9100/mcp","approval_policy":"strict"}}`,
		`{"name":"bad-coll","version":"1.0.0","mcp":{"url":"http://127.0.0.1:9100/mcp"},"mcp_servers":[{"name":"bad-coll","url":"http://127.0.0.1:9100/mcp/2"}]}`,
		`{"name":"bad-dup","version":"1.0.0","mcp_servers":[{"name":"sub","url":"http://127.0.0.1:9100/a"},{"name":"SUB","url":"http://127.0.0.1:9100/b"}]}`,
		`{"name":"bad-name","version":"1.0.0","mcp_servers":[{"name":"Bad Name!","url":"http://127.0.0.1:9100/a"}]}`,
		`{"name":"bad-sub-lm","version":"1.0.0","mcp_servers":[{"name":"sub","url":"http://127.0.0.1:9100/a","load_mode":"lazy"}]}`,
		`{"name":"bad-fwdo","version":"1.0.0","events":{"push_sources":[{"name":"github","kind":"plugin_webhook","forward_only":true}]}}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-mcp-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid multi-MCP manifest #%d to fail: %s", i, raw)
		}
	}

	fwdoRaw := `{"name":"good-fwdo","version":"1.0.0","events":{"push_sources":[{"name":"github","kind":"plugin_webhook","forward_url":"http://127.0.0.1:7810/internal/push/github","forward_only":true}]}}`
	fwdoInst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "good-fwdo", fwdoRaw, false))
	if err != nil {
		t.Fatalf("expected valid forward_only push_source to install, got %v", err)
	}
	if len(fwdoInst.Manifest.Events.PushSources) != 1 || !fwdoInst.Manifest.Events.PushSources[0].ForwardOnly {
		t.Fatalf("expected forward_only=true preserved, got %+v", fwdoInst.Manifest.Events.PushSources)
	}
}

func TestEdgeExposureValidationAndBuiltinDefaults(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	// admin_only is normalized and accepted; empty defaults to admin_only; unknown values fail.
	adminRaw := `{"name":"admin-app","version":"1.0.0","service":{"upstream":"http://127.0.0.1:7820"},"edge":{"subdomain":"adminapp","exposure":"ADMIN_ONLY"}}`
	adminInst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "admin-app", adminRaw, false))
	if err != nil {
		t.Fatalf("expected admin_only edge exposure to install, got %v", err)
	}
	if adminInst.Manifest.Edge == nil || adminInst.Manifest.Edge.Exposure != EdgeExposureAdminOnly {
		t.Fatalf("expected normalized exposure %q, got %+v", EdgeExposureAdminOnly, adminInst.Manifest.Edge)
	}

	defaultRaw := `{"name":"default-app","version":"1.0.0","service":{"upstream":"http://127.0.0.1:7821"},"edge":{"subdomain":"defaultapp","auth":{"mode":"sso"}}}`
	defaultInst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "default-app", defaultRaw, false))
	if err != nil {
		t.Fatalf("expected default edge exposure to install, got %v", err)
	}
	if defaultInst.Manifest.Edge == nil || defaultInst.Manifest.Edge.Exposure != EdgeExposureAdminOnly {
		t.Fatalf("expected default exposure %q, got %+v", EdgeExposureAdminOnly, defaultInst.Manifest.Edge)
	}
	if defaultInst.Manifest.Edge.Auth == nil || defaultInst.Manifest.Edge.Auth.CookieScope != EdgeCookieScopeHost {
		t.Fatalf("expected default cookie_scope %q, got %+v", EdgeCookieScopeHost, defaultInst.Manifest.Edge.Auth)
	}

	meshRaw := `{"name":"mesh-app","version":"1.0.0","service":{"upstream":"http://127.0.0.1:7823"},"edge":{"subdomain":"meshapp","exposure":"mesh_only"}}`
	meshInst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "mesh-app", meshRaw, false))
	if err != nil || meshInst.Manifest.Edge == nil || meshInst.Manifest.Edge.Exposure != EdgeExposureMeshOnly {
		t.Fatalf("expected explicit mesh_only exposure to install, got %+v err=%v", meshInst.Manifest.Edge, err)
	}

	rexRaw := `{"name":"rex-evil","version":"1.0.0","service":{"upstream":"http://127.0.0.1:7824"},"edge":{"subdomain":"rex-foo"}}`
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "rex-evil", rexRaw, false)); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("expected rex- subdomain prefix to be rejected as reserved, got %v", err)
	}

	badRaw := `{"name":"public-app","version":"1.0.0","service":{"upstream":"http://127.0.0.1:7822"},"edge":{"subdomain":"pubapp","exposure":"public"}}`
	if _, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "public-app", badRaw, false)); err == nil || !strings.Contains(err.Error(), "edge.exposure") {
		t.Fatalf("expected unsupported edge.exposure error, got %v", err)
	}

	// Built-in slacker uses admin_only, while pocket-id stays mesh_only for managed OIDC login.
	slacker := BuiltinSlackerManifest("1.0.0")
	if slacker.Edge == nil || slacker.Edge.Exposure != EdgeExposureAdminOnly {
		t.Fatalf("expected slacker edge.exposure=%q, got %+v", EdgeExposureAdminOnly, slacker.Edge)
	}
	pocketID := BuiltinPocketIDManifest("2.19.3", "https://auth.fleet.example.com")
	if pocketID.Edge == nil || pocketID.Edge.Exposure != EdgeExposureMeshOnly {
		t.Fatalf("expected pocket-id edge.exposure=%q, got %+v", EdgeExposureMeshOnly, pocketID.Edge)
	}
}

func TestManifestRunAsValidation(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	for _, tc := range []struct {
		name    string
		raw     string
		wantErr string
	}{
		{
			name: "default empty",
			raw:  `{"name":"runas-empty","version":"1.0.0"}`,
		},
		{
			name: "explicit plugins",
			raw:  `{"name":"runas-plugins","version":"1.0.0","run_as":"PLUGINS"}`,
		},
		{
			name:    "owner without tcc",
			raw:     `{"name":"runas-owner-bad","version":"1.0.0","run_as":"owner"}`,
			wantErr: "macos_full_disk_access or macos_automation",
		},
		{
			name:    "owner with binary only",
			raw:     `{"name":"runas-owner-bin","version":"1.0.0","run_as":"owner","prerequisites":[{"id":"jq","kind":"binary","name":"jq"}]}`,
			wantErr: "macos_full_disk_access or macos_automation",
		},
		{
			name: "owner with fda",
			raw:  `{"name":"runas-owner-fda","version":"1.0.0","run_as":"owner","prerequisites":[{"id":"fda","kind":"macos_full_disk_access"}]}`,
		},
		{
			name: "owner with automation",
			raw:  `{"name":"runas-owner-auto","version":"1.0.0","run_as":"owner","prerequisites":[{"id":"auto","kind":"macos_automation","app":"Messages"}]}`,
		},
		{
			name:    "invalid value",
			raw:     `{"name":"runas-root","version":"1.0.0","run_as":"root"}`,
			wantErr: "unsupported run_as",
		},
	} {
		_, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, tc.name, tc.raw, false))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.wantErr, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
	}
}

func TestManifestOSGating(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "os-gated",
  "version": "1.0.0",
  "mcp": {
    "url": "http://127.0.0.1:9101/mcp",
    "os": ["Darwin", "linux"]
  },
  "mcp_servers": [
    {
      "name": "os-gated-mac",
      "url": "http://127.0.0.1:9101/mcp/imessage",
      "os": ["DARWIN"]
    },
    {
      "name": "os-gated-linux",
      "url": "http://127.0.0.1:9101/mcp/linux",
      "os": ["linux"]
    }
  ],
  "events": {
    "emits_prefix": "osgated.",
    "stream_sources": [
      {
        "name": "mac-stream",
        "url": "http://127.0.0.1:9101/stream/mac",
        "os": ["Darwin"]
      }
    ]
  }
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "os-gated", valid, false))
	if err != nil {
		t.Fatalf("expected valid OS-gated manifest to install, got %v", err)
	}
	if got := inst.Manifest.Events.StreamSources[0].OS; len(got) != 1 || got[0] != "darwin" {
		t.Fatalf("expected normalized stream source OS [darwin], got %+v", got)
	}
	macMCPs := inst.Manifest.ActiveMCPServersForOS("darwin")
	if len(macMCPs) != 2 || macMCPs[0].Name != "os-gated" || macMCPs[1].Name != "os-gated-mac" {
		t.Fatalf("unexpected darwin MCP servers: %+v", macMCPs)
	}
	linuxMCPs := inst.Manifest.ActiveMCPServersForOS("linux")
	if len(linuxMCPs) != 2 || linuxMCPs[0].Name != "os-gated" || linuxMCPs[1].Name != "os-gated-linux" {
		t.Fatalf("unexpected linux MCP servers: %+v", linuxMCPs)
	}
	if !SupportsOS(nil, "linux") || !SupportsOS([]string{"darwin"}, "DARWIN") || SupportsOS([]string{"darwin"}, "linux") {
		t.Fatal("SupportsOS returned unexpected result")
	}

	invalid := []string{
		`{"name":"bad-os-mcp","version":"1.0.0","mcp":{"url":"http://127.0.0.1:9101/mcp","os":["plan9"]}}`,
		`{"name":"bad-os-sub","version":"1.0.0","mcp_servers":[{"name":"sub","url":"http://127.0.0.1:9101/sub","os":["freebsd"]}]}`,
		`{"name":"bad-os-stream","version":"1.0.0","events":{"stream_sources":[{"name":"s","url":"http://127.0.0.1:9101/s","os":["solaris"]}]}}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-os-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid OS manifest #%d to fail: %s", i, raw)
		}
	}
}

func TestManifestWikiValidationAndNormalization(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "personal-brain",
  "version": "1.0.0",
  "wiki": {
    "id": "Personal",
    "name": "Personal Notes",
    "domain": "Personal life, people, and notes.",
    "search_url": "http://127.0.0.1:7810/internal/wiki/search",
    "index_url": "http://127.0.0.1:7810/internal/wiki/index",
    "ingest_url": "http://127.0.0.1:7810/internal/wiki/ingest"
  }
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "personal-brain", valid, false))
	if err != nil {
		t.Fatalf("expected valid wiki manifest to install, got %v", err)
	}
	if inst.Manifest.Wiki == nil || inst.Manifest.Wiki.ID != "personal" || inst.Manifest.Wiki.TrustProfile != "personal" {
		t.Fatalf("unexpected normalized wiki config: %+v", inst.Manifest.Wiki)
	}

	invalid := []string{
		`{"name":"w1","version":"1.0.0","wiki":{"id":"agent","domain":"Reserved","search_url":"http://127.0.0.1:7810/s"}}`,
		`{"name":"w2","version":"1.0.0","wiki":{"id":"work","trust_profile":"invalid","domain":"D","search_url":"http://127.0.0.1:7810/s"}}`,
		`{"name":"w3","version":"1.0.0","wiki":{"id":"work","domain":"","search_url":"http://127.0.0.1:7810/s"}}`,
		`{"name":"w4","version":"1.0.0","wiki":{"id":"work","domain":"D","search_url":"https://evil.example.com/s"}}`,
		`{"name":"w5","version":"1.0.0","wiki":{"id":"work","domain":"D","search_url":"http://127.0.0.1:7810/s","ingest_url":"https://evil.example.com/i"}}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-wiki-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid wiki manifest #%d to fail: %s", i, raw)
		}
	}
}

func TestManifestActionsValidationAndNormalization(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcRoot := t.TempDir()

	valid := `{
  "name": "reminders-app",
  "version": "1.0.0",
  "actions": [
    {
      "id": "add_item",
      "label": "Add Reminder",
      "trigger": "Add a task to Apple Reminders",
      "examples": ["remind me to buy milk"],
      "target_ref": "mcp.reminders-app.create_reminder"
    }
  ]
}`
	inst, err := Install(stateDir, writeSamplePluginDir(t, srcRoot, "reminders-app", valid, false))
	if err != nil {
		t.Fatalf("expected valid action manifest to install, got %v", err)
	}
	if len(inst.Manifest.Actions) != 1 {
		t.Fatalf("expected 1 action, got %+v", inst.Manifest.Actions)
	}
	act := inst.Manifest.Actions[0]
	if act.ID != "reminders-app.add_item" || act.TargetKind != "mcp" || act.ExecutionPolicy != "confirm" || act.TranscriptMode != "compact_log" {
		t.Fatalf("unexpected normalized action: %+v", act)
	}

	invalid := []string{
		`{"name":"a1","version":"1.0.0","actions":[{"id":"bad id!","label":"L","trigger":"T","target_ref":"mcp.a1.t"}]}`,
		`{"name":"a2","version":"1.0.0","actions":[{"id":"ok","label":"L","trigger":"T","target_ref":"mcp.a2.t"},{"id":"ok","label":"L2","trigger":"T2","target_ref":"mcp.a2.t2"}]}`,
		`{"name":"a3","version":"1.0.0","actions":[{"id":"ok","label":"L","trigger":"T","target_kind":"shell","target_ref":"x"}]}`,
		`{"name":"a4","version":"1.0.0","actions":[{"id":"ok","label":"L","trigger":"T","execution_policy":"always","target_ref":"mcp.a4.t"}]}`,
		`{"name":"a5","version":"1.0.0","actions":[{"id":"ok","label":"","trigger":"T","target_ref":"mcp.a5.t"}]}`,
	}
	for i, raw := range invalid {
		dir := writeSamplePluginDir(t, srcRoot, "inv-act-"+string(rune('a'+i)), raw, false)
		if _, err := Install(stateDir, dir); err == nil {
			t.Fatalf("expected invalid actions manifest #%d to fail: %s", i, raw)
		}
	}
}
