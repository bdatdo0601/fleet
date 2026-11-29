package styleguide

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeAndHash(t *testing.T) {
	norm, err := Normalize("\r\n\r\n# Title\r\n- Rule one\r\n\r\n")
	if err != nil {
		t.Fatalf("Normalize failed: %v", err)
	}
	if norm != "# Title\n- Rule one\n" {
		t.Fatalf("unexpected normalized output: %q", norm)
	}
	if h := SHA256Hex(norm); len(h) != 64 {
		t.Fatalf("expected 64-char sha256, got %q", h)
	}

	if _, err := Normalize("   \n\t\r\n  "); err == nil {
		t.Fatal("expected empty guide error")
	}
	oversized := strings.Repeat("a", MaxBytes+1)
	if _, err := Normalize(oversized); err == nil {
		t.Fatal("expected MaxBytes error")
	}
	if _, err := Normalize("hello\n" + MarkerStart + "\nworld"); err == nil {
		t.Fatal("expected reserved MarkerStart error")
	}
	if _, err := Normalize("hello\n" + MarkerEnd + "\nworld"); err == nil {
		t.Fatal("expected reserved MarkerEnd error")
	}
}

func TestInspectApplyUninstallFencedFreshAndExisting(t *testing.T) {
	home := t.TempDir()
	// Create realistic existing CLAUDE.md without style rules.
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingClaude := `# Global CLAUDE.md

## Workflow

- Default to a full cutover to the new behavior.
- Before wrapping up any implementation task, always run lint check and tests.

## Subagent models

Subagents default to Sonnet.
`
	claudePath := filepath.Join(claudeDir, "CLAUDE.md")
	if err := os.WriteFile(claudePath, []byte(existingClaude), 0o644); err != nil {
		t.Fatal(err)
	}
	// Chezmoi source present for claude.
	chezmoiClaude := filepath.Join(home, ".local", "share", "chezmoi", "dot_claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(chezmoiClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chezmoiClaude, []byte(existingClaude), 0o644); err != nil {
		t.Fatal(err)
	}

	targets := TargetsForHome(home, []string{"claude", "codex"})
	if len(targets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(targets))
	}
	claudeTarget := targets[0]
	codexTarget := targets[1]
	if claudeTarget.ChezmoiPath != chezmoiClaude {
		t.Fatalf("expected ChezmoiPath %q, got %q", chezmoiClaude, claudeTarget.ChezmoiPath)
	}
	if codexTarget.ChezmoiPath != "" {
		t.Fatalf("expected empty codex ChezmoiPath, got %q", codexTarget.ChezmoiPath)
	}

	// Inspect existing claude file -> missing managed block, zero style conflicts.
	plan, err := Inspect(claudeTarget, DefaultGuide)
	if err != nil {
		t.Fatalf("Inspect claude failed: %v", err)
	}
	if plan.Status != StatusMissing || !plan.NeedsWrite || len(plan.Conflicts) != 0 {
		t.Fatalf("unexpected claude plan: status=%s needsWrite=%v conflicts=%+v", plan.Status, plan.NeedsWrite, plan.Conflicts)
	}
	if !strings.HasPrefix(plan.ProposedContent, existingClaude+"\n"+MarkerStart+"\n") {
		t.Fatalf("expected existing sections preserved verbatim, got:\n%s", plan.ProposedContent)
	}
	if plan.Diff == "" {
		t.Fatal("expected non-empty diff")
	}

	// Apply with backup=true.
	if err := Apply(claudeTarget, plan.ProposedContent, true); err != nil {
		t.Fatalf("Apply claude failed: %v", err)
	}
	bakRaw, err := os.ReadFile(claudePath + ".fleet-style.bak")
	if err != nil || string(bakRaw) != existingClaude {
		t.Fatalf("backup mismatch: err=%v len=%d", err, len(bakRaw))
	}

	// Idempotent re-inspect.
	rePlan, err := Inspect(claudeTarget, DefaultGuide)
	if err != nil {
		t.Fatalf("re-Inspect failed: %v", err)
	}
	if rePlan.Status != StatusUpToDate || rePlan.NeedsWrite || len(rePlan.Conflicts) != 0 {
		t.Fatalf("expected up_to_date with no conflicts, got status=%s needsWrite=%v conflicts=%+v", rePlan.Status, rePlan.NeedsWrite, rePlan.Conflicts)
	}

	// Fresh codex file (does not exist yet).
	codexPlan, err := Inspect(codexTarget, DefaultGuide)
	if err != nil {
		t.Fatalf("Inspect codex failed: %v", err)
	}
	if codexPlan.Status != StatusMissing || !codexPlan.NeedsWrite {
		t.Fatalf("unexpected codex plan: %+v", codexPlan)
	}
	if err := Apply(codexTarget, codexPlan.ProposedContent, false); err != nil {
		t.Fatalf("Apply codex failed: %v", err)
	}

	// Uninstall restores original claude content and removes codex file completely.
	changed, uDiff, err := Uninstall(claudeTarget, false)
	if err != nil || !changed || uDiff == "" {
		t.Fatalf("Uninstall claude failed: changed=%v diffLen=%d err=%v", changed, len(uDiff), err)
	}
	restored, err := os.ReadFile(claudePath)
	if err != nil || string(restored) != existingClaude {
		t.Fatalf("expected exact restore of CLAUDE.md, got:\n%q\nwant:\n%q", string(restored), existingClaude)
	}

	changed, _, err = Uninstall(codexTarget, false)
	if err != nil || !changed {
		t.Fatalf("Uninstall codex failed: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(codexTarget.Path); !os.IsNotExist(err) {
		t.Fatalf("expected codex file removed, stat err=%v", err)
	}
}

func TestConflictDetectionDriftMalformedAndAntigravity(t *testing.T) {
	home := t.TempDir()
	targets := TargetsForHome(home, []string{"claude", "antigravity"})
	claudeTarget := targets[0]
	agyTarget := targets[1]

	// 1. Existing style rules outside managed block + drift inside managed block.
	drifted := "# My Rules\n\n## Communication Style\n- Always respond in short sentences and avoid filler.\n\n" +
		MarkerStart + "\n# Old Guide\n" + MarkerEnd + "\n"
	if err := os.MkdirAll(filepath.Dir(claudeTarget.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeTarget.Path, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := Inspect(claudeTarget, DefaultGuide)
	if err != nil {
		t.Fatalf("Inspect drifted failed: %v", err)
	}
	if plan.Status != StatusOutdated || !plan.NeedsWrite || plan.Diff == "" {
		t.Fatalf("expected outdated + diff, got status=%s needsWrite=%v", plan.Status, plan.NeedsWrite)
	}
	var sawStyle, sawDrift bool
	for _, c := range plan.Conflicts {
		if c.Kind == ConflictExistingStyle && c.Line == 3 {
			sawStyle = true
		}
		if c.Kind == ConflictManagedDrift {
			sawDrift = true
		}
	}
	if !sawStyle || !sawDrift {
		t.Fatalf("expected both existing_style_rules(line 3) and managed_drift, got %+v", plan.Conflicts)
	}

	// 2. Malformed markers: missing end, duplicate start, reversed order.
	for _, bad := range []string{
		MarkerStart + "\nfoo\n",
		MarkerStart + "\na\n" + MarkerEnd + "\n" + MarkerStart + "\nb\n" + MarkerEnd + "\n",
		MarkerEnd + "\nfoo\n" + MarkerStart + "\n",
	} {
		if err := os.WriteFile(claudeTarget.Path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := Inspect(claudeTarget, DefaultGuide)
		if err != nil {
			t.Fatalf("Inspect malformed failed: %v", err)
		}
		if p.Status != StatusMalformed || p.NeedsWrite || len(p.Conflicts) != 1 || p.Conflicts[0].Kind != ConflictMalformedMarkers {
			t.Fatalf("expected StatusMalformed for %q, got %+v", bad, p)
		}
		if err := ValidateMergedMarkers(claudeTarget, bad); err == nil {
			t.Fatalf("expected ValidateMergedMarkers error for %q", bad)
		}
	}

	// 3. Antigravity dedicated plugin install + auxiliary ~/.gemini/GEMINI.md conflict + uninstall.
	geminiMD := filepath.Join(home, ".gemini", "GEMINI.md")
	if err := os.MkdirAll(filepath.Dir(geminiMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(geminiMD, []byte("# Global Rules\nUse active voice and avoid filler.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	agyPlan, err := Inspect(agyTarget, DefaultGuide)
	if err != nil {
		t.Fatalf("Inspect antigravity failed: %v", err)
	}
	if agyPlan.Status != StatusMissing || !agyPlan.NeedsWrite || len(agyPlan.Conflicts) == 0 {
		t.Fatalf("unexpected antigravity plan: %+v", agyPlan)
	}
	if agyPlan.Conflicts[0].Kind != ConflictExistingStyle || agyPlan.Conflicts[0].Path != geminiMD || agyPlan.Conflicts[0].Line != 2 {
		t.Fatalf("expected auxiliary conflict on GEMINI.md line 2, got %+v", agyPlan.Conflicts)
	}
	if err := Apply(agyTarget, agyPlan.ProposedContent, false); err != nil {
		t.Fatalf("Apply antigravity failed: %v", err)
	}
	if !fileExists(agyTarget.Path) || !fileExists(agyTarget.PluginManifestPath) {
		t.Fatal("expected antigravity rules/AGENTS.md and plugin.json to exist")
	}

	// Dry-run uninstall leaves files intact, real uninstall cleans plugin dir.
	changed, diff, err := Uninstall(agyTarget, true)
	if err != nil || !changed || diff == "" || !fileExists(agyTarget.Path) {
		t.Fatalf("dry-run uninstall failed: changed=%v diff=%q err=%v", changed, diff, err)
	}
	changed, _, err = Uninstall(agyTarget, false)
	if err != nil || !changed {
		t.Fatalf("uninstall antigravity failed: changed=%v err=%v", changed, err)
	}
	if fileExists(agyTarget.Path) || fileExists(agyTarget.PluginManifestPath) {
		t.Fatal("expected antigravity plugin files removed")
	}
}
