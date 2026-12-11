package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/styleguide"
)

func runCLIWithIO(stdin io.Reader, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	rc := Run(args, &IO{
		Stdin:  stdin,
		Stdout: &out,
		Stderr: &errBuf,
	})
	return rc, out.String(), errBuf.String()
}

func TestCLIStyleFlowAndConflictResolution(t *testing.T) {
	_, _, _, _ = setupCLIAssistantServer(t)
	home := t.TempDir()

	// Seed detected harnesses (.claude, .codex, .gemini) inside isolated temp home.
	claudePath := filepath.Join(home, ".claude", "CLAUDE.md")
	codexDir := filepath.Join(home, ".codex")
	geminiDir := filepath.Join(home, ".gemini")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(geminiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingClaude := "# Global CLAUDE.md\n\n## Workflow\n- Run tests.\n"
	if err := os.WriteFile(claudePath, []byte(existingClaude), 0o644); err != nil {
		t.Fatal(err)
	}
	// Chezmoi marker for claude.
	chezmoiClaude := filepath.Join(home, ".local", "share", "chezmoi", "dot_claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(chezmoiClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chezmoiClaude, []byte(existingClaude), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. `fleet style show` returns seeded DefaultGuide.
	rc, out, errOut := runCLIWithIO(strings.NewReader(""), "style", "show")
	if rc != 0 || out != styleguide.DefaultGuide {
		t.Fatalf("style show failed: rc=%d err=%q out=%q", rc, errOut, out)
	}

	// 2. `fleet style set` updates canonical guide; `--reset-default` restores it.
	rc, out, errOut = runCLIWithIO(strings.NewReader("# Custom Style\n- Use active voice.\n"), "style", "set", "--stdin", "--json")
	if rc != 0 {
		t.Fatalf("style set --stdin failed: rc=%d err=%q", rc, errOut)
	}
	var setResp styleGuideResponse
	if err := json.Unmarshal([]byte(out), &setResp); err != nil {
		t.Fatalf("unmarshal set response: %v", err)
	}
	if setResp.Content != "# Custom Style\n- Use active voice.\n" {
		t.Fatalf("unexpected set content: %q", setResp.Content)
	}
	rc, _, errOut = runCLIWithIO(strings.NewReader(""), "style", "set", "--reset-default")
	if rc != 0 {
		t.Fatalf("style set --reset-default failed: rc=%d err=%q", rc, errOut)
	}

	// 3. `fleet style check` reports missing targets (exit 1) and `diff` shows unified diffs.
	rc, out, _ = runCLIWithIO(strings.NewReader(""), "style", "check", "--home", home)
	if rc == 0 || !strings.Contains(out, "missing") {
		t.Fatalf("expected check to fail with missing targets, rc=%d out=%q", rc, out)
	}
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "diff", "--home", home)
	if rc != 0 || !strings.Contains(out, "--- a/") || !strings.Contains(out, styleguide.MarkerStart) {
		t.Fatalf("style diff unexpected: rc=%d err=%q out=%q", rc, errOut, out)
	}

	// 4. `fleet style install --dry-run` does not write files.
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "install", "--home", home, "--dry-run")
	if rc != 0 || !strings.Contains(out, "would update") {
		t.Fatalf("style install --dry-run failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	if b, _ := os.ReadFile(claudePath); string(b) != existingClaude {
		t.Fatalf("dry-run modified CLAUDE.md: %q", string(b))
	}

	// 5. Clean `fleet style install` writes all 3 harnesses and prints chezmoi reminder.
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "install", "--home", home, "--backup")
	if rc != 0 {
		t.Fatalf("style install failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	if !strings.Contains(out, "chezmoi re-add") {
		t.Fatalf("expected chezmoi reminder, got %q", out)
	}
	if b, _ := os.ReadFile(claudePath); !strings.Contains(string(b), styleguide.MarkerStart) || !strings.Contains(string(b), existingClaude) {
		t.Fatalf("CLAUDE.md missing original or managed content: %q", string(b))
	}
	codexPath := filepath.Join(home, ".codex", "AGENTS.md")
	if b, err := os.ReadFile(codexPath); err != nil || !strings.Contains(string(b), styleguide.MarkerStart) {
		t.Fatalf("AGENTS.md missing managed content: err=%v body=%q", err, string(b))
	}
	agyRulePath := filepath.Join(home, ".gemini", "config", "plugins", styleguide.PluginName, "rules", "AGENTS.md")
	if b, err := os.ReadFile(agyRulePath); err != nil || string(b) != styleguide.DefaultGuide {
		t.Fatalf("Antigravity rules/AGENTS.md mismatch: err=%v body=%q", err, string(b))
	}

	// 6. Idempotent re-run & `check` passes with exit 0.
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "check", "--home", home)
	if rc != 0 || !strings.Contains(out, "up_to_date") {
		t.Fatalf("style check after install failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "install", "--home", home)
	if rc != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("idempotent install failed: rc=%d err=%q out=%q", rc, errOut, out)
	}

	// 7. Conflict handling: add existing style rule + update lighthouse canonical guide.
	conflicting := existingClaude + "\n## Tone\n- Be concise and avoid filler.\n\n" + styleguide.MarkerStart + "\n# Old\n" + styleguide.MarkerEnd + "\n"
	if err := os.WriteFile(claudePath, []byte(conflicting), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, errOut = runCLIWithIO(strings.NewReader(""), "style", "install", "--home", home, "--harness", "claude")
	if rc == 0 || !strings.Contains(errOut, "conflicts") {
		t.Fatalf("expected non-interactive conflict refusal, rc=%d err=%q", rc, errOut)
	}
	// Verify file was not overwritten.
	if b, _ := os.ReadFile(claudePath); string(b) != conflicting {
		t.Fatalf("non-interactive conflict refusal still modified file")
	}

	// Interactive `[s]` skips without modifying.
	origTTY := styleStdinIsTTY
	styleStdinIsTTY = func(io.Reader) bool { return true }
	t.Cleanup(func() { styleStdinIsTTY = origTTY })

	rc, out, errOut = runCLIWithIO(strings.NewReader("s\n"), "style", "install", "--home", home, "--harness", "claude")
	if rc != 0 || !strings.Contains(out, "skipped") {
		t.Fatalf("interactive skip failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	if b, _ := os.ReadFile(claudePath); string(b) != conflicting {
		t.Fatalf("interactive skip modified file")
	}

	// Interactive `[a]` applies the update while preserving unmanaged sections.
	rc, out, errOut = runCLIWithIO(strings.NewReader("a\n"), "style", "install", "--home", home, "--harness", "claude")
	if rc != 0 || !strings.Contains(out, "installed") {
		t.Fatalf("interactive apply failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	if b, _ := os.ReadFile(claudePath); !strings.Contains(string(b), styleguide.DefaultGuide) || !strings.Contains(string(b), "## Tone") {
		t.Fatalf("interactive apply did not merge properly: %q", string(b))
	}

	// `--force` applies without prompt even when conflict exists.
	if err := os.WriteFile(claudePath, []byte(conflicting), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "install", "--home", home, "--harness", "claude", "--force")
	if rc != 0 || !strings.Contains(out, "installed") {
		t.Fatalf("force install failed: rc=%d err=%q out=%q", rc, errOut, out)
	}

	// 8. `fleet style uninstall` removes managed blocks and Antigravity plugin cleanly.
	rc, out, errOut = runCLIWithIO(strings.NewReader(""), "style", "uninstall", "--home", home)
	if rc != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("style uninstall failed: rc=%d err=%q out=%q", rc, errOut, out)
	}
	if _, err := os.Stat(codexPath); !os.IsNotExist(err) {
		t.Fatalf("expected codex AGENTS.md removed, stat err=%v", err)
	}
	if _, err := os.Stat(agyRulePath); !os.IsNotExist(err) {
		t.Fatalf("expected antigravity rules/AGENTS.md removed, stat err=%v", err)
	}
	if b, _ := os.ReadFile(claudePath); strings.Contains(string(b), styleguide.MarkerStart) || !strings.Contains(string(b), "## Workflow") {
		t.Fatalf("expected claude managed block removed while keeping Workflow: %q", string(b))
	}
}

func TestShortSHA256AndStyleSetShortHash(t *testing.T) {
	if got := shortSHA256(""); got != "" {
		t.Fatalf("shortSHA256 empty = %q, want empty", got)
	}
	if got := shortSHA256("abc"); got != "abc" {
		t.Fatalf("shortSHA256 short = %q, want abc", got)
	}
	if got := shortSHA256("0123456789abcdef"); got != "0123456789ab" {
		t.Fatalf("shortSHA256 long = %q, want 0123456789ab", got)
	}

	etcDir := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etcDir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/style-guide" && r.Method == http.MethodPut {
			_ = json.NewEncoder(w).Encode(styleGuideResponse{
				Path:    "/style-guide",
				Content: "# Custom\n",
				SHA256:  "abc",
				Bytes:   9,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	nodeBytes, _ := json.Marshal(client.NodeConfig{Name: "mac", API: srv.URL})
	if err := os.WriteFile(filepath.Join(etcDir, "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	rc, out, errOut := runCLIWithIO(strings.NewReader("# Custom\n"), "style", "set", "--stdin")
	if rc != 0 || !strings.Contains(out, "sha256:abc)") {
		t.Fatalf("style set with short sha256 failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
}
