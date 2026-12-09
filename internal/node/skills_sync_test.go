package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

func TestApplyWelcomeAndSkillsDeltaMaterializesAndPrunes(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	stateDir := filepath.Join(tmp, "state")
	skillsDir := filepath.Join(tmp, "synced-skills")
	// Pre-create one non-synced custom skill in Claude skills dir to ensure pruning never deletes user skills,
	// plus .codex and .gemini/config so all 3 harnesses are detected deterministically on clean CI runners.
	customSkillDir := filepath.Join(homeDir, ".claude", "skills", "user-custom")
	for _, dir := range []string{
		customSkillDir,
		filepath.Join(homeDir, ".codex"),
		filepath.Join(homeDir, ".gemini", "config"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(customSkillDir, "SKILL.md"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	newDaemon := func() *Daemon {
		d, err := New(Opts{
			Device:           "laptop",
			APIURL:           "http://127.0.0.1:1",
			StateDir:         stateDir,
			HomeDir:          homeDir,
			SkillsDir:        skillsDir,
			EnableSkillSync:  true,
			DefaultBackend:   agents.BackendRex,
			ProbeProvidersFn: func() []agents.ProviderProfile { return nil },
			ProbeSocketFn:    func(string) bool { return false },
			ListAgyAppFn:     func() []session.AgyAppSessionInfo { return nil },
			PIDAliveFn:       func(int) bool { return false },
			CheckBgProcsFn:   func(string, int) []string { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	d := newDaemon()
	d.applyWelcome(&agents.NodeWelcome{
		Device:            "laptop",
		Profile:           "personal",
		EffectiveTags:     []string{"laptop"},
		SkillManifestHash: "hash-v1",
		SkillsChanged:     true,
		Skills: []agents.SkillBundle{
			{
				Name:        "daily-brief",
				Description: "Daily brief",
				Delivery:    "disk",
				Content:     "---\nname: daily-brief\n---\nRun daily brief.\n",
				Files: []agents.SkillBundleFile{
					{Path: "scripts/run.sh", Content: "#!/bin/sh\necho ok\n", Executable: true},
					{Path: "REFERENCE.md", Content: "# Ref\n"},
					{Path: "../escape.txt", Content: "must-not-write"},
				},
			},
			{
				Name:        "repo-deploy",
				Description: "Deploy helper",
				Delivery:    "mcp",
				Repos:       []string{"fleet"},
				MCPServers:  []string{"datadog"},
				Content:     "---\nname: repo-deploy\n---\nUse deploy.py.\n",
				Files: []agents.SkillBundleFile{
					{Path: "scripts/deploy.py", Content: "print('hi')\n"},
				},
			},
		},
		CatalogHash:    "cat-v1",
		CatalogChanged: true,
		Tools: []agents.ToolCatalogEntry{
			{FullName: "mcp__datadog__query", ServerName: "datadog", Category: "mcp", Description: "Query metrics"},
		},
	})

	// 1. Canonical skill files materialized with +x on scripts/ and *.py/*.sh.
	runSh := filepath.Join(skillsDir, "daily-brief", "scripts", "run.sh")
	info, err := os.Stat(runSh)
	if err != nil {
		t.Fatalf("missing materialized script %s: %v", runSh, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permissions on %s, got %v", runSh, info.Mode())
	}
	deployPy := filepath.Join(skillsDir, "repo-deploy", "scripts", "deploy.py")
	pyInfo, err := os.Stat(deployPy)
	if err != nil {
		t.Fatalf("missing materialized deploy script %s: %v", deployPy, err)
	}
	if pyInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permissions on %s, got %v", deployPy, pyInfo.Mode())
	}
	if _, err := os.Stat(filepath.Join(skillsDir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("path traversal file must not be written, err=%v", err)
	}

	// 2. Disk-delivery skills are symlinked into all 3 harness dirs; mcp-delivery skills are NOT.
	for _, h := range []string{"claude", "codex", "antigravity"} {
		hDir := paths.HarnessSkillDir(homeDir, h)
		diskLink := filepath.Join(hDir, "daily-brief")
		li, lErr := os.Lstat(diskLink)
		if lErr != nil || li.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s for harness %s, got mode=%v err=%v", diskLink, h, li, lErr)
		}
		target, rErr := os.Readlink(diskLink)
		if rErr != nil || target != filepath.Join(skillsDir, "daily-brief") {
			t.Fatalf("unexpected symlink target for %s: %q err=%v", diskLink, target, rErr)
		}
		mcpLink := filepath.Join(hDir, "repo-deploy")
		if _, mErr := os.Lstat(mcpLink); !os.IsNotExist(mErr) {
			t.Fatalf("mcp-delivery skill must not be symlinked at %s, err=%v", mcpLink, mErr)
		}
	}

	// 3. Persistence across restart: new Daemon restores cache without network.
	d2 := newDaemon()
	d2.loadGatewayCache()
	d2.mu.Lock()
	gotSkillHash := d2.skillManifestHash
	gotCatHash := d2.catalogHash
	gotSkills := len(d2.skills)
	gotTools := len(d2.tools)
	d2.mu.Unlock()
	if gotSkillHash != "hash-v1" || gotCatHash != "cat-v1" || gotSkills < 2 || gotTools != 1 || d2.skills["daily-brief"].Name != "daily-brief" || d2.skills["repo-deploy"].Name != "repo-deploy" {
		t.Fatalf("cache restore mismatch: skillHash=%q catHash=%q skills=%d tools=%d", gotSkillHash, gotCatHash, gotSkills, gotTools)
	}

	// 4. skills_delta prunes removed skill from canonical dir & harness symlinks, keeping user-custom intact.
	d.applySkillsDelta(&agents.NodeSkillsDelta{
		SkillManifestHash: "hash-v2",
		Skills: []agents.SkillBundle{
			{
				Name:        "repo-deploy",
				Description: "Deploy helper",
				Delivery:    "mcp",
				Content:     "---\nname: repo-deploy\n---\nUse deploy.py.\n",
			},
		},
	})
	if _, err := os.Stat(filepath.Join(skillsDir, "daily-brief")); !os.IsNotExist(err) {
		t.Fatalf("expected daily-brief canonical dir pruned, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(homeDir, ".claude", "skills", "daily-brief")); !os.IsNotExist(err) {
		t.Fatalf("expected daily-brief claude symlink pruned, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(customSkillDir, "SKILL.md")); err != nil {
		t.Fatalf("user-custom skill must remain intact: %v", err)
	}
}
