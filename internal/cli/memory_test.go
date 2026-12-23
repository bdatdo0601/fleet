package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func TestCLIMemoryV3WorkflowReflectorGraphAndImport(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	home := filepath.Join(tmp, "home")
	cacheDir := filepath.Join(tmp, "cache")
	t.Setenv("HOME", home)
	t.Setenv("FLEET_CACHE_DIR", cacheDir)

	runCLI := func(opRef string, args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		rc := Run(args, &IO{
			Stdin:  strings.NewReader(""),
			Stdout: &out,
			Stderr: &errBuf,
			ReadOPRef: func(ref string) (string, error) {
				if ref != "op://Private/OpenRouter/api_key" {
					t.Fatalf("unexpected op ref %q", ref)
				}
				return opRef, nil
			},
		})
		return rc, out.String(), errBuf.String()
	}

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		content := `{"ok":true}`
		userMsg := req["messages"].([]any)[1].(map[string]any)["content"].(string)
		if strings.Contains(userMsg, "Unreflected observations:") {
			content = `{"nodes":[{"scope":"global","key":"prefer-few-prs","kind":"preference","summary":"Prefer minimal PRs","body":"Plan fewest PRs possible.","reason":"Cross-fleet workflow preference"}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		})
	}))
	defer llmSrv.Close()

	// 1. Setup reflector via 1Password op-ref + openrouter.
	rc, out, errOut := runCLI("sk-or-v1-testsecret4321",
		"memory", "reflector", "setup",
		"--provider", "openrouter",
		"--url", llmSrv.URL,
		"--model", "openai/gpt-6-luna",
		"--op-ref", "op://Private/OpenRouter/api_key",
		"--zdr",
	)
	if rc != 0 || !strings.Contains(out, "sk-or-v1...4321") || strings.Contains(out, "testsecret") {
		t.Fatalf("reflector setup failed: rc=%d out=%q err=%q", rc, out, errOut)
	}

	// 2. Import local Claude memory file.
	projDir := filepath.Join(home, ".claude", "projects", "-Users-alice-workspace-demo-app")
	memDir := filepath.Join(projDir, "memory")
	_ = os.MkdirAll(memDir, 0o755)
	_ = os.WriteFile(filepath.Join(memDir, "prefer-few-prs.md"), []byte(`---
name: prefer-few-prs
description: "Minimal PRs"
metadata:
  type: feedback
---
Plan fewest PRs possible.
`), 0o644)

	rc, out, errOut = runCLI("", "memory", "import")
	if rc != 0 || !strings.Contains(out, "+1 created") {
		t.Fatalf("memory import failed: rc=%d out=%q err=%q", rc, out, errOut)
	}

	// 3. Seed observation and run `fleet memory reflect` -> direct write (zero approval).
	if _, _, err := f.Memory.AddObservation(memory.ObservationParams{
		Scope: "repo:demo-app", SourceKind: "agent_session", SourceID: "s-1",
		Priority: "high", Body: "User prefers minimal PRs.", AfterSeq: 0, ThroughSeq: 3,
	}); err != nil {
		t.Fatal(err)
	}
	rc, out, errOut = runCLI("", "memory", "reflect")
	if rc != 0 || !strings.Contains(out, "repo:demo-app") {
		t.Fatalf("memory reflect failed: rc=%d out=%q err=%q", rc, out, errOut)
	}

	// 4. Set, update, revert, link, feedback, graph, search, decay, context, rm.
	rc, out, errOut = runCLI("", "memory", "set", "global/small-changes", "Keep edits small and focused.", "--kind", "preference", "--pinned")
	if rc != 0 || !strings.Contains(out, "created global/small-changes") {
		t.Fatalf("memory set failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "set", "global/small-changes", "Updated body v2.", "--kind", "preference")
	if rc != 0 || !strings.Contains(out, "updated global/small-changes") {
		t.Fatalf("memory set v2 failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "revert", "global/small-changes", "--rev", "1")
	if rc != 0 || !strings.Contains(out, "rev 3") {
		t.Fatalf("memory revert failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "link", "global/small-changes", "supports", "global/prefer-few-prs", "--reason", "pr hygiene")
	if rc != 0 || !strings.Contains(out, "-[supports]->") {
		t.Fatalf("memory link failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "feedback", "global/small-changes", "helpful")
	if rc != 0 || !strings.Contains(out, "activation=") {
		t.Fatalf("memory feedback failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "graph", "--scope", "global")
	if rc != 0 || !strings.Contains(out, "edges: 1") {
		t.Fatalf("memory graph failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "decay")
	if rc != 0 || !strings.Contains(out, "decay sweep:") {
		t.Fatalf("memory decay failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "search", "focused")
	if rc != 0 || !strings.Contains(out, "small-changes") {
		t.Fatalf("memory search failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "context", "--repo", "demo-app")
	if rc != 0 || !strings.Contains(out, "[global/small-changes]") {
		t.Fatalf("memory context failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("", "memory", "rm", "global/small-changes")
	if rc != 0 || !strings.Contains(out, "removed global/small-changes") {
		t.Fatalf("memory rm failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
}

func TestCLIMemoryJSONScopeCurrentAndFleetSource(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	repoDir := filepath.Join(tmp, "fleet-app")
	_ = os.MkdirAll(repoDir, 0o755)
	_, _ = f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "mem-cli-1",
			CWD:     repoDir,
			State:   "working",
		},
	})

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		rc := Run(args, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		return rc, out.String(), errBuf.String()
	}

	rc, out, errOut := runCLI("memory", "set", "lint-cmd", "Run make check.", "--source", "fleet", "--session", "lighthouse:claude:mem-cli-1", "--json")
	if rc != 0 || !strings.Contains(out, `"scope": "repo:fleet-app"`) {
		t.Fatalf("memory set --json failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("memory", "search", "make check", "--scope", "current", "--session", "lighthouse:claude:mem-cli-1", "--json")
	if rc != 0 || !strings.Contains(out, `"key": "lint-cmd"`) {
		t.Fatalf("memory search --scope current --json failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("memory", "ls", "--scope", "current", "--session", "lighthouse:claude:mem-cli-1", "--json")
	if rc != 0 || !strings.Contains(out, `"key": "lint-cmd"`) {
		t.Fatalf("memory ls --scope current --json failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
	rc, out, errOut = runCLI("memory", "get", "repo:fleet-app/lint-cmd", "--json")
	if rc != 0 || !strings.Contains(out, `"body": "Run make check."`) {
		t.Fatalf("memory get --json failed: rc=%d out=%q err=%q", rc, out, errOut)
	}
}
