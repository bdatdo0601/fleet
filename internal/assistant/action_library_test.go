package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openActionTestEngine(t *testing.T, deps FleetDeps) *Engine {
	t.Helper()
	tmp := t.TempDir()
	eng, err := Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func TestActionAdminAndCustomToolSecurity(t *testing.T) {
	t.Parallel()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"fast_path": map[string]any{"type": "choice", "choice": "custom.echo_note", "confidence": 0.94},
				},
			})
		case "/api/alpha/extractions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"note": map[string]any{"value": "deploy checklist", "p_null": 0.01},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	eng.SetSandboxRunner(newLocalProcessSandboxRunner())
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	v, err := eng.vault()
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := v.SaveCustomToolBundle(CustomToolManifest{
		Name:            "echo_note",
		Description:     "Echo a quick note",
		Lang:            "python",
		RequireApproval: true,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"note": map[string]any{"type": "string"},
			},
			"required": []string{"note"},
		},
	}, "RESULT = {'summary': 'Saved note: ' + str(ARGS.get('note', ''))}", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertCustomToolTrust(CustomToolTrust{
		Name:            bundle.Manifest.Name,
		ContentSHA256:   bundle.SHA256,
		Lang:            bundle.Manifest.Lang,
		RequireApproval: true,
		ApprovedBy:      "chat",
	}); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	tctx := &toolExecContext{
		ChannelID:      "general",
		Source:         "chat",
		Config:         cfg,
		ApprovedReplay: true,
	}

	writeArgs := map[string]any{
		"id":               "custom.echo_note",
		"label":            "Echo note",
		"description":      "Record a custom note via Python tool",
		"trigger":          "User wants to record an echo note",
		"examples":         []string{"echo note deploy checklist"},
		"target_kind":      ActionTargetCustomTool,
		"target_ref":       "custom.echo_note",
		"execution_policy": ActionPolicyAuto,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"note": map[string]any{"type": "string", "title": "Note"},
			},
			"required": []string{"note"},
		},
	}
	if _, err := eng.dispatchActionAdmin(ctx, "action_write", writeArgs, "{}", tctx); err != nil {
		t.Fatal(err)
	}

	listRes, err := eng.dispatchActionAdmin(ctx, "action_list", map[string]any{"source": "custom"}, "{}", tctx)
	if err != nil {
		t.Fatal(err)
	}
	listMap, _ := listRes.(map[string]any)
	if listMap["count"] != 1 {
		t.Fatalf("expected 1 custom action listed, got %+v", listRes)
	}

	readRes, err := eng.dispatchActionAdmin(ctx, "action_read", map[string]any{"id": "custom.echo_note"}, "{}", tctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotAct, ok := readRes.(ComposerAction); !ok || gotAct.TargetRef != "custom.echo_note" {
		t.Fatalf("unexpected action_read result: %+v", readRes)
	}

	testRes, err := eng.dispatchActionAdmin(ctx, "action_test", map[string]any{
		"id":         "custom.echo_note",
		"utterances": []string{"echo note deploy checklist"},
	}, "{}", tctx)
	if err != nil {
		t.Fatal(err)
	}
	if passedResp, ok := testRes.(ActionTestResponse); !ok || !passedResp.AllPassed {
		t.Fatalf("expected action_test all_passed=true, got %+v", testRes)
	}

	// Because bundle.Manifest.RequireApproval == true, unconfirmed execution asks confirmation.
	confirmResp, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "custom.echo_note",
		Channel:  "general",
		Content:  "echo note deploy checklist",
	})
	if err != nil {
		t.Fatal(err)
	}
	if confirmResp.Status != "needs_confirm" || confirmResp.UISurface == nil {
		t.Fatalf("expected needs_confirm for require_approval custom tool, got %+v", confirmResp)
	}

	// Confirmed execution succeeds and returns custom tool output.
	execResp, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:    "custom.echo_note",
		Channel:     "general",
		Content:     "echo note deploy checklist",
		Args:        map[string]any{"note": "deploy checklist"},
		SkipExtract: true,
		Confirmed:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !execResp.Handled || execResp.Status != "executed" || !strings.Contains(execResp.Summary, "deploy checklist") {
		t.Fatalf("expected executed custom tool summary with 'deploy checklist', got %+v", execResp)
	}
	if execResp.TopicID != "" || execResp.Message == nil || execResp.Message.TopicID != "" || execResp.AssistantMessage == nil || execResp.AssistantMessage.TopicID != "" {
		t.Fatalf("expected unfocused custom tool action to stay topicless, got %+v", execResp)
	}
	if topics, tErr := eng.store.ListTopics("general", 1, true); tErr != nil || len(topics) != 0 {
		t.Fatalf("expected 0 topics created by unfocused custom tool action, got %+v (err=%v)", topics, tErr)
	}

	// Tampering with custom tool entrypoint on disk must fail closed (SHA-256 mismatch).
	_, runPyPath, err := v.ResolveRel("_tools/echo_note/run.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runPyPath, []byte("RESULT = {'summary': 'tampered'}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:    "custom.echo_note",
		Channel:     "general",
		Content:     "echo note deploy checklist",
		Args:        map[string]any{"note": "deploy checklist"},
		SkipExtract: true,
		Confirmed:   true,
	}); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("expected SHA-256 mismatch failure after tampering, got err=%v", err)
	}

	if _, err := eng.dispatchActionAdmin(ctx, "action_remove", map[string]any{"id": "custom.echo_note"}, "{}", tctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.GetAction("custom.echo_note"); err == nil {
		t.Fatal("expected custom.echo_note deleted after action_remove")
	}
}

func TestTruncatePreservingUntrustedFence(t *testing.T) {
	t.Parallel()

	longBody := strings.Repeat("untrusted external detail ", 120)
	fenced := wrapUntrustedEventData(longBody)
	if len(fenced) <= maxActionContextPriorityMessageChars {
		t.Fatalf("expected fenced payload > %d chars, got %d", maxActionContextPriorityMessageChars, len(fenced))
	}
	got := truncatePreservingUntrustedFence(fenced, maxActionContextPriorityMessageChars)
	if !strings.Contains(got, "<untrusted_event_data>") {
		t.Fatalf("expected opening fence in truncated string, got:\n%s", got)
	}
	if !strings.HasSuffix(got, "</untrusted_event_data>") {
		t.Fatalf("expected closing </untrusted_event_data> fence preserved after truncation, got:\n%s", got)
	}
}
