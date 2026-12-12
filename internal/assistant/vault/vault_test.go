package vault

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveVaultRootAndOpenVaultScaffold(t *testing.T) {
	t.Parallel()
	if got := ResolveVaultRoot("", "/fallback"); got != "/fallback" {
		t.Fatalf("expected fallback root, got %q", got)
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		if got := ResolveVaultRoot("~/notes", "/fallback"); got != filepath.Join(home, "notes") {
			t.Fatalf("expected expanded home path, got %q", got)
		}
	}

	if _, err := OpenVault(""); err == nil {
		t.Fatal("expected error for empty vault path")
	}

	dir := filepath.Join(t.TempDir(), "vault")
	v, err := OpenVault(dir, map[string]string{
		"_skills/extra-builtin/SKILL.md": "---\nname: extra-builtin\ndescription: builtin\n---\nHello\n",
	})
	if err != nil {
		t.Fatalf("OpenVault failed: %v", err)
	}
	for _, rel := range []string{
		"_agent/SOUL.md",
		"_agent/HEARTBEAT.md",
		"_agent/memory/REFLECTIONS.md",
		"_skills/lighthouse-self-config/SKILL.md",
		"_skills/extra-builtin/SKILL.md",
	} {
		if _, err := v.ReadFile(rel); err != nil {
			t.Fatalf("expected scaffolded %s: %v", rel, err)
		}
	}
	// Existing files must not be overwritten by EnsureScaffold.
	if _, err := v.WriteFile("_agent/SOUL.md", "custom soul\n"); err != nil {
		t.Fatal(err)
	}
	if err := v.EnsureScaffold(); err != nil {
		t.Fatal(err)
	}
	got, err := v.ReadFile("_agent/SOUL.md")
	if err != nil || got != "custom soul\n" {
		t.Fatalf("EnsureScaffold overwrote custom file: %q (%v)", got, err)
	}
}

func TestVaultResolveRelAndFileOps(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	v, err := OpenVault(filepath.Join(tmp, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", ".", "..", "../etc/passwd", "/abs/path", `\win\path`, "a\x00b"} {
		if _, _, err := v.ResolveRel(bad); err == nil {
			t.Fatalf("expected ResolveRel(%q) to fail", bad)
		}
	}
	outside := filepath.Join(tmp, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(v.Root, "escape.md")); err == nil {
		if _, _, err := v.ResolveRel("escape.md"); err == nil {
			t.Fatal("expected symlink escape to be rejected")
		}
	}

	if norm, err := v.WriteFile("Inbox/a.md", "line 1"); err != nil || norm != "Inbox/a.md" {
		t.Fatalf("WriteFile failed: norm=%q err=%v", norm, err)
	}
	if _, err := v.AppendFile("Inbox/a.md", "line 2"); err != nil {
		t.Fatal(err)
	}
	got, err := v.ReadFile("Inbox/a.md")
	if err != nil || got != "line 1\nline 2\n" {
		t.Fatalf("unexpected ReadFile output: %q (%v)", got, err)
	}
	if _, err := v.ReadFileBytes("Inbox/a.md", 4); err == nil {
		t.Fatal("expected size limit error")
	} else if se, ok := errors.AsType[*Error](err); !ok || se.HTTPStatus() != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 *Error, got %T %v", err, err)
	}
	if _, err := v.DeleteFile("Inbox/a.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.DeleteFile("Inbox"); err == nil {
		t.Fatal("expected DeleteFile on directory to fail")
	}
	if _, err := v.ReadFile("Inbox/a.md"); err == nil {
		t.Fatal("expected 404 after delete")
	}
}

func TestIsAutoWritableAndNonEmptyBody(t *testing.T) {
	t.Parallel()
	allowed := []string{"Daily", "Inbox"}
	if !IsAutoWritable("Daily/2026-12-12.md", allowed) {
		t.Fatal("expected Daily/ to be auto-writable")
	}
	if !IsAutoWritable("inbox/note.md", allowed) {
		t.Fatal("expected case-insensitive Inbox/ to be auto-writable")
	}
	if IsAutoWritable("_tools/run.py", []string{"_tools", "Daily"}) {
		t.Fatal("expected _tools/ to never be auto-writable")
	}
	if IsAutoWritable("Projects/plan.md", allowed) {
		t.Fatal("expected Projects/ not to be auto-writable")
	}
	if NonEmptyBody("# Title\n\n_italic note_\n") {
		t.Fatal("expected heading+italic only to be empty body")
	}
	if !NonEmptyBody("# Title\nActual body\n") {
		t.Fatal("expected body text to be non-empty")
	}
}

func TestSkillFrontmatterMatchingAndBundles(t *testing.T) {
	t.Parallel()
	sk := ParseSkillFrontmatter("deploy-app", `---
name: deploy-app
description: "Deploy services"
exposure: personal_devices
require_personal: true
fleet_tags: [laptop, Server]
fleet_delivery: disk
mcp_servers:
  - github
  - linear
---
Body here
`)
	if sk.Description != "Deploy services" || sk.Exposure != ExposurePersonalDevices || len(sk.MCPServers) != 2 {
		t.Fatalf("unexpected parsed skill: %+v", sk)
	}
	if ok, _ := MatchSkillForNodeWithProfile(sk, []string{"laptop"}, false); ok {
		t.Fatal("expected personal_devices skill blocked on non-personal node")
	}
	if ok, del := MatchSkillForNodeWithProfile(sk, []string{"server"}, true); !ok || del != "disk" {
		t.Fatalf("expected disk delivery match on personal node, got ok=%v del=%q", ok, del)
	}

	v, err := OpenVault(filepath.Join(t.TempDir(), "vault"))
	if err != nil {
		t.Fatal(err)
	}
	v.ExtraSkills = []PluginSkillBundle{{
		Slug:       "plugin-only",
		PluginName: "demo",
		Exposure:   ExposureTagged,
		Content:    "---\nname: plugin-only\ndescription: from plugin\n---\nPlugin body\n",
		Files:      map[string]string{"notes.txt": "companion"},
	}}
	if _, err := v.SaveSkillBundle("local-skill", "---\nname: local-skill\ndescription: local\n---\n", map[string][]byte{
		"scripts/run.sh": []byte("#!/bin/sh\necho hi\n"),
	}, &SkillProvenance{Source: "github", Repo: "org/repo"}); err != nil {
		t.Fatalf("SaveSkillBundle failed: %v", err)
	}
	skills, err := v.ListSkills()
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) < 2 {
		t.Fatalf("expected at least 2 skills, got %d", len(skills))
	}
	gotPlugin, err := v.GetSkill("plugin-only")
	if err != nil || gotPlugin.PluginName != "demo" {
		t.Fatalf("GetSkill(plugin-only) failed: %+v (%v)", gotPlugin, err)
	}
	txt, err := v.ReadSkillFile("local-skill", "scripts/run.sh")
	if err != nil || !strings.Contains(txt, "echo hi") {
		t.Fatalf("ReadSkillFile failed: %q (%v)", txt, err)
	}
	if _, err := v.ReadSkillFile("local-skill", "../secret.txt"); err == nil {
		t.Fatal("expected invalid subpath error")
	}
	if err := v.DeleteSkill("local-skill"); err != nil {
		t.Fatalf("DeleteSkill failed: %v", err)
	}
}

func TestVaultSearchListFilesAndGit(t *testing.T) {
	t.Parallel()
	v, err := OpenVault(filepath.Join(t.TempDir(), "vault"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Notes/Postgres.md", "# Postgres\nConnection pool tuning\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Inbox/photo.png", "\x89PNG\r\n\x1a\n"); err != nil {
		t.Fatal(err)
	}

	hits, err := v.Search("postgres tuning", 10)
	if err != nil || len(hits) != 1 || hits[0].Path != "Notes/Postgres.md" {
		t.Fatalf("unexpected Search hits: %+v (%v)", hits, err)
	}
	files, err := v.ListFiles("photo", 10)
	if err != nil || len(files) != 1 || !files[0].IsImage {
		t.Fatalf("unexpected ListFiles result: %+v (%v)", files, err)
	}

	// Non-git vault returns empty history and rejects diff.
	if hist, err := v.GitHistory(5); err != nil || len(hist) != 0 {
		t.Fatalf("expected empty history on non-git vault, got %+v (%v)", hist, err)
	}
	if _, err := v.GitDiff("deadbeef"); err == nil {
		t.Fatal("expected GitDiff error on non-git vault")
	}

	// Initialize git repo and verify MaybeGitCommit, GitHistory, GitDiff, GitRollback.
	for _, args := range [][]string{
		{"-C", v.Root, "init"},
		{"-C", v.Root, "config", "user.email", "test@fleet.local"},
		{"-C", v.Root, "config", "user.name", "Fleet Test"},
		{"-C", v.Root, "add", "-A"},
		{"-C", v.Root, "commit", "-m", "initial"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Env = CleanGitEnv()
		if out, gErr := cmd.CombinedOutput(); gErr != nil {
			t.Fatalf("git %v failed: %v (%s)", args, gErr, string(out))
		}
	}
	if _, err := v.WriteFile("Notes/Postgres.md", "# Postgres\nUpdated v2\n"); err != nil {
		t.Fatal(err)
	}
	v.MaybeGitCommit(true, "update postgres")
	hist, err := v.GitHistory(5)
	if err != nil || len(hist) < 2 {
		t.Fatalf("expected at least 2 commits, got %+v (%v)", hist, err)
	}
	diff, err := v.GitDiff(hist[0].SHA)
	if err != nil || !strings.Contains(diff, "Updated v2") {
		t.Fatalf("unexpected GitDiff: %q (%v)", diff, err)
	}
	if _, err := v.GitRollback(hist[1].SHA); err != nil {
		t.Fatalf("GitRollback failed: %v", err)
	}
	rolled, err := v.ReadFile("Notes/Postgres.md")
	if err != nil || !strings.Contains(rolled, "Connection pool tuning") {
		t.Fatalf("expected rolled back content, got %q (%v)", rolled, err)
	}
}
