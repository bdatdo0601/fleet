package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/plugins"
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

func TestActionStoreCRUDAndFTSTriggers(t *testing.T) {
	t.Parallel()

	eng := openActionTestEngine(t, &fakeDeps{})
	ctx := t.Context()

	actions, err := eng.ListComposerActions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) < 12 {
		t.Fatalf("expected at least 12 built-in actions, got %d", len(actions))
	}

	custom := ComposerAction{
		ID:              "weather_lookup",
		Source:          ActionSourceCustom,
		Enabled:         true,
		Label:           "Check weather forecast",
		Description:     "Look up weather conditions by city",
		Trigger:         "User asks for the weather forecast or rain report",
		Examples:        []string{"weather in Seattle", "is it raining tomorrow"},
		TargetKind:      ActionTargetMCP,
		TargetRef:       "mcp.weather.forecast",
		ExecutionPolicy: ActionPolicyAuto,
		TranscriptMode:  ActionTranscriptCompactLog,
	}
	saved, err := eng.store.UpsertAction(custom)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ContentSHA256 == "" {
		t.Fatal("expected computed SHA-256 digest on saved action")
	}

	hits, err := eng.store.SearchActionsFTS("Seattle", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0] != "weather_lookup" {
		t.Fatalf("expected FTS hit weather_lookup, got %v", hits)
	}

	// Update via ON CONFLICT and confirm old FTS tokens are removed by update trigger.
	custom.Label = "Stock ticker quotes"
	custom.Description = "Fetch market portfolio prices"
	custom.Trigger = "User wants equity portfolio quotes"
	custom.Examples = []string{"check AAPL ticker price"}
	if _, err := eng.store.UpsertAction(custom); err != nil {
		t.Fatal(err)
	}

	staleHits, err := eng.store.SearchActionsFTS("Seattle", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(staleHits) != 0 {
		t.Fatalf("expected old FTS token 'Seattle' removed after update, got %v", staleHits)
	}

	newHits, err := eng.store.SearchActionsFTS("portfolio", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(newHits) == 0 || newHits[0] != "weather_lookup" {
		t.Fatalf("expected updated FTS token 'portfolio' to match, got %v", newHits)
	}

	if err := eng.store.DeleteAction("weather_lookup"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.GetAction("weather_lookup"); err == nil {
		t.Fatal("expected error reading deleted action")
	}
	afterDelete, err := eng.store.SearchActionsFTS("portfolio", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterDelete) != 0 {
		t.Fatalf("expected empty FTS hits after delete, got %v", afterDelete)
	}
}

func TestActionHybridNarrowingCapAndRRF(t *testing.T) {
	t.Parallel()

	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Input any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var inputs []string
		switch v := req.Input.(type) {
		case string:
			inputs = []string{v}
		case []any:
			for _, it := range v {
				if s, ok := it.(string); ok {
					inputs = append(inputs, s)
				}
			}
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(inputs))
		for i, text := range inputs {
			low := strings.ToLower(text)
			if strings.Contains(low, "pantry") || strings.Contains(low, "produce") || strings.Contains(low, "grocer") {
				data[i] = item{Index: i, Embedding: []float32{0.98, 0.02, 0.01, 0.01}}
			} else {
				data[i] = item{Index: i, Embedding: []float32{0.01, 0.98, 0.01, 0.01}}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer embedSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	ctx := t.Context()
	eng.ensureActionsSynced(ctx)

	// Seed 15 unrelated actions + 1 semantically matched action (zero lexical overlap with query "pick up produce").
	for i := 1; i <= 15; i++ {
		if _, err := eng.store.UpsertAction(ComposerAction{
			ID:              fmt.Sprintf("noise_action_%02d", i),
			Source:          ActionSourceCustom,
			Enabled:         true,
			Label:           fmt.Sprintf("Telemetry job %d", i),
			Description:     "Inspect background cluster metrics",
			Trigger:         fmt.Sprintf("Inspect cluster metric batch %d", i),
			TargetKind:      ActionTargetClient,
			TargetRef:       "open_schedules",
			ExecutionPolicy: ActionPolicyAuto,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := eng.store.UpsertAction(ComposerAction{
		ID:              "pantry_restock",
		Source:          ActionSourceCustom,
		Enabled:         true,
		Label:           "Restock pantry list",
		Description:     "Add household grocery supplies to pantry list",
		Trigger:         "User wants to add groceries to their pantry restock list",
		Examples:        []string{"add coffee beans to pantry"},
		TargetKind:      ActionTargetClient,
		TargetRef:       "open_schedules",
		ExecutionPolicy: ActionPolicyAuto,
	}); err != nil {
		t.Fatal(err)
	}

	embedCfg := memory.EmbedConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  embedSrv.URL + "/v1",
		Model:    "text-embed-test",
	}
	if err := eng.backfillActionEmbeddings(ctx, embedCfg, 64); err != nil {
		t.Fatal(err)
	}

	cfg := eng.Config()
	cfg.Embeddings = embedCfg
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}

	req := ComposerAssistRequest{Channel: ch.ID, Draft: "pick up fresh produce", FocusedTopicID: ""}
	actx := composerAssistContext{
		Channel:   *ch,
		CleanText: "pick up fresh produce",
	}
	candidates := eng.narrowActionsForDraft(ctx, cfg, req, actx, 12)
	if len(candidates) != 12 {
		t.Fatalf("expected narrowed candidate count capped at 12, got %d", len(candidates))
	}
	foundSemantic := false
	for _, c := range candidates {
		if c.ID == "pantry_restock" {
			foundSemantic = true
			break
		}
	}
	if !foundSemantic {
		t.Fatalf("expected vector RRF narrowing to surface pantry_restock among %d candidates", len(candidates))
	}
}

func TestPluginActionsSyncAndRemoval(t *testing.T) {
	t.Parallel()

	eng := openActionTestEngine(t, &fakeDeps{})
	ctx := t.Context()

	snap := PluginSnapshot{
		Plugins: []plugins.Manifest{{
			Name: "notes",
			Actions: []plugins.ActionManifest{{
				ID:              "quick_note",
				Label:           "Save note",
				Description:     "Append a quick note",
				Trigger:         "User wants to jot down or save a note",
				Examples:        []string{"note that deploy is green"},
				TargetKind:      ActionTargetHTTP,
				TargetRef:       "/actions/note",
				ExecutionPolicy: ActionPolicyAuto,
			}},
		}},
	}
	eng.SetPluginLoader(func(context.Context) (PluginSnapshot, error) {
		return snap, nil
	})
	if err := eng.ReloadPlugins(ctx); err != nil {
		t.Fatal(err)
	}

	actions, err := eng.ListComposerActions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range actions {
		if a.ID == "notes.quick_note" && a.Source == ActionSourcePlugin && a.PluginName == "notes" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected plugin action notes.quick_note after ReloadPlugins, got %+v", actions)
	}

	// Removing plugin from snapshot must prune stale plugin actions from SQLite.
	snap = PluginSnapshot{}
	if err := eng.ReloadPlugins(ctx); err != nil {
		t.Fatal(err)
	}
	actions, err = eng.ListComposerActions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range actions {
		if a.ID == "notes.quick_note" {
			t.Fatalf("expected stale plugin action notes.quick_note to be removed, still present: %+v", a)
		}
	}
}

func TestComposerActionCloseTopicAndReminderClairic(t *testing.T) {
	t.Parallel()

	var llmCalls atomic.Int32
	var extractMode atomic.Value
	extractMode.Store("missing_time")

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		if r.URL.Path != "/api/alpha/extractions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mode, _ := extractMode.Load().(string)
		if mode == "with_delay" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"title":   map[string]any{"value": "buy eggs", "p_null": 0.02},
					"fire_at": map[string]any{"value": nil, "p_null": 0.96},
					"delay":   map[string]any{"value": "30m", "p_null": 0.03},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"title":   map[string]any{"value": "buy eggs", "p_null": 0.02},
				"fire_at": map[string]any{"value": nil, "p_null": 0.95},
				"delay":   map[string]any{"value": nil, "p_null": 0.95},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	eng.nowFn = func() time.Time { return time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC) }
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	top1, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Auth Bugs", Slug: "auth-bugs"})
	if err != nil {
		t.Fatal(err)
	}
	top2, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Billing UI", Slug: "billing-ui"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Focused topic closes immediately with 0 LLM calls and toast-only response.
	closeRes, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:       "slash_done",
		Channel:        "general",
		FocusedTopicID: top1.ID,
		Content:        "close this topic",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !closeRes.Handled || closeRes.Status != "executed" || !closeRes.ToastOnly {
		t.Fatalf("expected direct silent toast execution for focused slash_done, got %+v", closeRes)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls for deterministic focused topic close, got %d", llmCalls.Load())
	}
	updatedTop1, err := eng.store.GetTopic(top1.ID)
	if err != nil || updatedTop1.Status != TopicStatusDone {
		t.Fatalf("expected topic %s marked done, got %+v (err=%v)", top1.ID, updatedTop1, err)
	}

	// Create a third ongoing topic so unfocused slash_done has multiple choices -> needs_input ChoicePicker.
	if _, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Docs Pass", Slug: "docs-pass"}); err != nil {
		t.Fatal(err)
	}
	unfocusedClose, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "slash_done",
		Channel:  "general",
		Content:  "close topic",
	})
	if err != nil {
		t.Fatal(err)
	}
	if unfocusedClose.Status != "needs_input" || len(unfocusedClose.MissingFields) != 1 || unfocusedClose.MissingFields[0] != "topic_id" {
		t.Fatalf("expected needs_input missing topic_id when ambiguous, got %+v", unfocusedClose)
	}
	if unfocusedClose.UISurface == nil {
		t.Fatal("expected A2UI choice picker surface for ambiguous slash_done")
	}
	surfBytes, _ := json.Marshal(unfocusedClose.UISurface.Data)
	if !strings.Contains(string(surfBytes), top2.ID) || !strings.Contains(string(surfBytes), "ChoicePicker") {
		t.Fatalf("expected ChoicePicker containing ongoing topic %s, got %s", top2.ID, string(surfBytes))
	}

	// 2. "remind me to buy eggs" with Clairic p_null=0.95 -> needs_input + hydrated A2UI form.
	remMissing, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "reminder_create",
		Channel:  "general",
		Content:  "remind me to buy eggs",
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if remMissing.Status != "needs_input" || len(remMissing.MissingFields) == 0 || remMissing.MissingFields[0] != "fire_at" {
		t.Fatalf("expected needs_input missing fire_at, got %+v", remMissing)
	}
	if remMissing.Args["title"] != "buy eggs" || remMissing.UISurface == nil {
		t.Fatalf("expected hydrated title 'buy eggs' and UISurface, got %+v", remMissing)
	}
	remSurfJSON, _ := json.Marshal(remMissing.UISurface.Data)
	if !strings.Contains(string(remSurfJSON), "buy eggs") {
		t.Fatalf("expected hydrated dataModel title in UI surface, got %s", string(remSurfJSON))
	}

	// Submitting hydrated form preset skips extraction and creates timer.
	remSubmit, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:    "reminder_create",
		Channel:     "general",
		Content:     "remind me to buy eggs",
		Args:        map[string]any{"title": "buy eggs", "preset": "30m"},
		SkipExtract: true,
		Confirmed:   true,
		Timezone:    "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !remSubmit.Handled || remSubmit.Status != "executed" {
		t.Fatalf("expected executed status after preset submission, got %+v", remSubmit)
	}
	if remSubmit.TopicID != "" || remSubmit.Message == nil || remSubmit.Message.TopicID != "" || remSubmit.AssistantMessage == nil || remSubmit.AssistantMessage.TopicID != "" {
		t.Fatalf("expected unfocused reminder submit to stay topicless, got %+v", remSubmit)
	}

	// 3. "remind me in 30 minutes to buy eggs" completes without popup.
	extractMode.Store("with_delay")
	remDirect, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "reminder_create",
		Channel:  "general",
		Content:  "remind me in 30 minutes to buy eggs",
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !remDirect.Handled || remDirect.Status != "executed" {
		t.Fatalf("expected direct executed status for complete reminder, got %+v", remDirect)
	}
	if remDirect.TopicID != "" || remDirect.Message == nil || remDirect.Message.TopicID != "" || remDirect.AssistantMessage == nil || remDirect.AssistantMessage.TopicID != "" {
		t.Fatalf("expected unfocused reminder direct execution to stay topicless, got %+v", remDirect)
	}
	if topics, tErr := eng.store.ListTopics("general", 1, true); tErr != nil || len(topics) != 3 {
		t.Fatalf("expected only the 3 seeded topics (no topic created by reminders), got %d (err=%v)", len(topics), tErr)
	}

	timers, err := eng.store.ListTimers()
	if err != nil {
		t.Fatal(err)
	}
	if len(timers) < 2 {
		t.Fatalf("expected 2 reminder timers saved in store, got %d", len(timers))
	}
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

func TestComposerActionManagementLifecycle(t *testing.T) {
	t.Parallel()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"fast_path": map[string]any{"type": "choice", "choice": "custom.nav_docs", "confidence": 0.96},
				},
			})
		case "/api/alpha/extractions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"section": map[string]any{"value": "auth", "p_null": 0.01},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()

	// Disabling a built-in action persists across SyncSourceActions.
	toggled, err := eng.SetComposerActionEnabled(ctx, "spawn_session", false)
	if err != nil {
		t.Fatal(err)
	}
	if toggled.Enabled {
		t.Fatal("expected spawn_session to be disabled")
	}
	if err := eng.store.SyncSourceActions(ActionSourceBuiltin, "", builtinComposerActions()); err != nil {
		t.Fatal(err)
	}
	afterSync, err := eng.GetComposerAction(ctx, "spawn_session")
	if err != nil {
		t.Fatal(err)
	}
	if afterSync.Enabled {
		t.Fatal("expected SyncSourceActions to preserve disabled state on spawn_session")
	}

	// Overwriting or deleting a built-in action must fail.
	_, saveBuiltinErr := eng.SaveComposerAction(ctx, "spawn_session", map[string]any{
		"label":       "Overwrite spawn",
		"trigger":     "spawn",
		"target_kind": ActionTargetClient,
		"target_ref":  "navigate",
	})
	var aErr *AssistantError
	if !errors.As(saveBuiltinErr, &aErr) || aErr.Status != http.StatusConflict {
		t.Fatalf("expected 409 conflict saving built-in action, got %v", saveBuiltinErr)
	}
	delBuiltinErr := eng.DeleteComposerAction(ctx, "spawn_session")
	if !errors.As(delBuiltinErr, &aErr) || aErr.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 bad request deleting built-in action, got %v", delBuiltinErr)
	}

	// Custom action save -> read -> toggle -> test -> delete lifecycle.
	saved, err := eng.SaveComposerAction(ctx, "custom.nav_docs", map[string]any{
		"label":            "Open docs section",
		"description":      "Navigate directly to documentation",
		"trigger":          "User asks to open docs or reference section",
		"examples":         []string{"open docs for auth"},
		"target_kind":      ActionTargetClient,
		"target_ref":       "navigate",
		"execution_policy": ActionPolicyAuto,
		"transcript_mode":  ActionTranscriptSilentToast,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"section": map[string]any{"type": "string", "title": "Section"},
			},
			"required": []string{"section"},
		},
		"extract_fields": map[string]any{
			"section": map[string]any{"type": "text", "instructions": "Docs section name"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Source != ActionSourceCustom || saved.ApprovedBy != "ui" {
		t.Fatalf("expected custom ui-approved action, got %+v", saved)
	}

	disabledCustom, err := eng.SetComposerActionEnabled(ctx, "custom.nav_docs", false)
	if err != nil || disabledCustom.Enabled {
		t.Fatalf("expected disabled custom.nav_docs, got %+v (err=%v)", disabledCustom, err)
	}
	reenabledCustom, err := eng.SetComposerActionEnabled(ctx, "custom.nav_docs", true)
	if err != nil || !reenabledCustom.Enabled {
		t.Fatalf("expected re-enabled custom.nav_docs, got %+v (err=%v)", reenabledCustom, err)
	}

	testResp, err := eng.TestComposerAction(ctx, "custom.nav_docs", ActionTestRequest{
		Utterances: []string{"open docs for auth"},
		Channel:    "general",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !testResp.AllPassed || len(testResp.Cases) != 1 || !testResp.Cases[0].Stage1Passed {
		t.Fatalf("expected passing action test result, got %+v", testResp)
	}

	if err := eng.DeleteComposerAction(ctx, "custom.nav_docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GetComposerAction(ctx, "custom.nav_docs"); err == nil {
		t.Fatal("expected custom.nav_docs to be deleted")
	}
}

func TestSanitizeHarnessModelOverridesAndMigration(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultPath := filepath.Join(tmp, "vault")

	eng1, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.Routing.Mode = RoutingModeOff
	ch := Channel{ID: "general", ContextEpoch: 1}

	claudeTop, err := eng1.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Spawn claude", Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	codexTop, err := eng1.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Spawn codex", Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	validTop, err := eng1.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Valid model", Model: "anthropic/claude-sonnet-5.5"})
	if err != nil {
		t.Fatal(err)
	}
	queuedEv, _, err := eng1.store.EnqueueInboxTopic("general", claudeTop.ID, "chat", "", map[string]any{"content": "hello"}, "agy")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		explicit string
		topicID  string
		want     string
	}{
		{name: "topic claude ignored", topicID: claudeTop.ID, want: cfg.Models.DefaultChat},
		{name: "topic codex ignored", topicID: codexTop.ID, want: cfg.Models.DefaultChat},
		{name: "explicit claude ignored", explicit: "claude", topicID: claudeTop.ID, want: cfg.Models.DefaultChat},
		{name: "explicit agy ignored", explicit: "agy", want: cfg.Models.DefaultChat},
		{name: "valid topic model kept", topicID: validTop.ID, want: "anthropic/claude-sonnet-5.5"},
		{name: "alias resolved", explicit: "haiku", want: cfg.Models.Aliases["haiku"]},
	} {
		route := eng1.resolveTurnRoute(t.Context(), cfg, ch, "chat", "hello there", tc.explicit, nil, nil, turnOptions{TopicID: tc.topicID})
		if route.Model != tc.want {
			t.Fatalf("%s: expected routed model %q, got %q", tc.name, tc.want, route.Model)
		}
	}

	// Simulate an existing DB that predates clean_harness_topic_models_v1, reopen, and verify cleanup migration.
	if _, err := eng1.store.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, metaKeyCleanHarnessTopicModels); err != nil {
		t.Fatal(err)
	}
	if err := eng1.Close(); err != nil {
		t.Fatal(err)
	}

	eng2, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()

	for _, tid := range []string{claudeTop.ID, codexTop.ID} {
		got, gErr := eng2.store.GetTopic(tid)
		if gErr != nil {
			t.Fatal(gErr)
		}
		if got.Model != "" {
			t.Fatalf("expected migration to clear harness model on topic %s, got %q", tid, got.Model)
		}
	}
	gotValid, err := eng2.store.GetTopic(validTop.ID)
	if err != nil || gotValid.Model != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected valid topic model preserved after migration, got %+v (err=%v)", gotValid, err)
	}
	var inboxModel string
	if err := eng2.store.db.QueryRow(`SELECT model_override FROM assistant_inbox WHERE id = ?`, queuedEv.ID).Scan(&inboxModel); err != nil {
		t.Fatal(err)
	}
	if inboxModel != "" {
		t.Fatalf("expected migration to clear queued inbox model_override 'agy', got %q", inboxModel)
	}
}

func TestClairicVisibleStreamBriefingRuleAndReplyContext(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var extractStates []string
	var decisionStates []map[string]any
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/extractions":
			var req struct {
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			extractStates = append(extractStates, req.State)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"rule_name":  map[string]any{"value": "Mute Dependabot fleet PR #42", "p_null": 0.01},
					"match_expr": map[string]any{"value": `trace_key == "github:pr:bdatdo0601/fleet#42"`, "p_null": 0.01},
					"reason":     map[string]any{"value": "User muted Dependabot bump alert from briefing thread", "p_null": 0.02},
					"title":      map[string]any{"value": "Follow up on Dependabot PR #42", "p_null": 0.02},
					"fire_at":    map[string]any{"value": nil, "p_null": 0.96},
					"delay":      map[string]any{"value": nil, "p_null": 0.96},
					"prompt":     map[string]any{"value": "Check PR #42 in bdatdo0601/fleet", "p_null": 0.02},
					"name":       map[string]any{"value": "check-pr-42", "p_null": 0.05},
				},
			})
		case "/api/alpha/decisions":
			var req struct {
				State map[string]any `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			decisionStates = append(decisionStates, req.State)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action_type": map[string]any{"type": "choice", "choice": "noise", "confidence": 0.95},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	eng.nowFn = func() time.Time { return time.Date(2026, 12, 18, 8, 10, 0, 0, time.UTC) }
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()

	// 1. Backwards-compatible compact state when channel has no visible messages.
	emptyPrep, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID: "reminder_create",
		Channel:  "general",
		Content:  "remind me to buy milk",
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if emptyPrep.Args["title"] == "" {
		t.Fatalf("expected reminder title extracted in empty channel, got %+v", emptyPrep)
	}
	mu.Lock()
	emptyState := extractStates[len(extractStates)-1]
	mu.Unlock()
	if !strings.HasPrefix(emptyState, "Current time: 2026-12-18T08:10:00Z (UTC)\nUser message: remind me to buy milk") {
		t.Fatalf("expected compact legacy state on empty channel, got %q", emptyState)
	}

	// 2. Seed DigestPacket + DigestRawEvent + untrusted BriefingItem, open_thread, and add conversation turns.
	pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "github:pr:bdatdo0601/fleet#42",
		Category:         "github",
		Subject:          "github:bdatdo0601/fleet#42",
		SuggestedChannel: "general",
		Title:            "Bump zod from 3.23.0 to 3.24.0",
		Summary:          "Dependabot opened PR #42",
		Severity:         "info",
		Repo:             "bdatdo0601/fleet",
		Trusted:          false,
		RawEvent: DigestRawEvent{
			RawEventID: 4201,
			EventType:  "github.pull_request.opened",
			Source:     "github",
			Actor:      "dependabot[bot]",
			Title:      "Bump zod from 3.23.0 to 3.24.0",
			Summary:    "Dependabot opened PR #42",
			Trusted:    false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-dep-1",
		ChannelID: "general",
		TraceKey:  "github:pr:bdatdo0601/fleet#42",
		Category:  "github",
		Subject:   "github:bdatdo0601/fleet#42",
		Headline:  "Dependabot PR #42 in fleet",
		Summary:   "Automated dependency bump for zod",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
	}, pkt.ID, BriefingDigestRoleCreated); err != nil {
		t.Fatal(err)
	}

	openRes, err := eng.ExecuteDigestActionWithOptions(ctx, "br-dep-1", DigestActionOptions{
		Action:    "open_thread",
		ChannelID: "general",
	})
	if err != nil {
		t.Fatal(err)
	}
	openTopicID, _ := openRes["topic_id"].(string)
	if openTopicID == "" {
		t.Fatalf("expected open_thread topic_id, got %+v", openRes)
	}
	if _, err := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, TopicID: openTopicID,
		Role: "user", Content: "Can we auto-mute dependabot bumps for fleet?",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, TopicID: openTopicID,
		Role: "assistant", Content: "Yes, match trace_key or source=github and actor dependabot[bot].",
	}); err != nil {
		t.Fatal(err)
	}

	// Register custom action with optional fields (required: []) + enum slot.
	if _, err := eng.SaveComposerAction(ctx, "custom.add_digest_rule", map[string]any{
		"label":            "Add digest rule",
		"description":      "Create a Stage 0 triage rule from briefing context",
		"trigger":          "User wants to setup a digest/triage rule",
		"examples":         []string{"setup digest rule to mute this"},
		"target_kind":      ActionTargetClient,
		"target_ref":       "navigate",
		"execution_policy": ActionPolicyForm,
		"transcript_mode":  ActionTranscriptSilentToast,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"rule_name":   map[string]any{"type": "string", "title": "Rule name"},
				"match_expr":  map[string]any{"type": "string", "title": "Match expression"},
				"action_type": map[string]any{"type": "string", "title": "Action", "enum": []string{"noise", "surface_briefing", "escalate_topic"}},
				"reason":      map[string]any{"type": "string", "title": "Reason"},
			},
			"required": []string{},
		},
		"extract_fields": map[string]any{
			"rule_name":  map[string]any{"type": "text", "instructions": "Short rule name"},
			"match_expr": map[string]any{"type": "text", "instructions": "Filter expression using briefing metadata"},
			"reason":     map[string]any{"type": "text", "instructions": "Why this rule applies"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	extractBefore := len(extractStates)
	decisionBefore := len(decisionStates)
	mu.Unlock()

	prepRule, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "custom.add_digest_rule",
		Channel:        "general",
		FocusedTopicID: openTopicID,
		Content:        "setup digest rule to mute this",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(extractStates) <= extractBefore {
		mu.Unlock()
		t.Fatal("expected Clairic ExtractFields called for custom.add_digest_rule even with required: []")
	}
	ruleExtractState := extractStates[len(extractStates)-1]
	if len(decisionStates) <= decisionBefore {
		mu.Unlock()
		t.Fatal("expected Jev DecideState called for action_type slot")
	}
	ruleDecisionState := decisionStates[len(decisionStates)-1]
	mu.Unlock()

	seedIdx := strings.Index(ruleExtractState, "Automated dependency bump for zod")
	userFollowIdx := strings.Index(ruleExtractState, "Can we auto-mute dependabot bumps for fleet?")
	asstFollowIdx := strings.Index(ruleExtractState, "Yes, match trace_key or source=github and actor dependabot[bot].")
	if seedIdx < 0 || userFollowIdx < 0 || asstFollowIdx < 0 || seedIdx >= userFollowIdx || userFollowIdx >= asstFollowIdx {
		t.Fatalf("expected chronological briefing_seed -> user -> assistant messages in Clairic state, got:\n%s", ruleExtractState)
	}
	for _, want := range []string{
		"br-dep-1",
		"github:pr:bdatdo0601/fleet#42",
		"github.pull_request.opened",
		"dependabot[bot]",
		"bdatdo0601/fleet",
		"<untrusted_event_data>",
		"</untrusted_event_data>",
		"setup digest rule to mute this",
	} {
		if !strings.Contains(ruleExtractState, want) {
			t.Fatalf("expected Clairic state to contain %q, got:\n%s", want, ruleExtractState)
		}
	}
	if _, ok := ruleDecisionState["recent_messages"]; !ok {
		t.Fatalf("expected Jev state to contain recent_messages, got %#v", ruleDecisionState)
	}
	if _, ok := ruleDecisionState["linked_briefing"]; !ok {
		t.Fatalf("expected Jev state to contain linked_briefing, got %#v", ruleDecisionState)
	}
	if prepRule.Args["rule_name"] != "Mute Dependabot fleet PR #42" ||
		prepRule.Args["match_expr"] != `trace_key == "github:pr:bdatdo0601/fleet#42"` ||
		prepRule.Args["action_type"] != "noise" ||
		prepRule.Args["reason"] != "User muted Dependabot bump alert from briefing thread" {
		t.Fatalf("unexpected hydrated rule args: %+v", prepRule.Args)
	}
	if prepRule.UISurface == nil {
		t.Fatal("expected hydrated UISurface for custom.add_digest_rule")
	}
	surfRaw, _ := json.Marshal(prepRule.UISurface.Data)
	if !strings.Contains(string(surfRaw), "Mute Dependabot fleet PR #42") {
		t.Fatalf("expected hydrated form surface to contain extracted rule_name, got %s", string(surfRaw))
	}

	// 3. Built-in reminder_create and spawn_session also receive visible chat context when messages exist.
	if _, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "reminder_create",
		Channel:        "general",
		FocusedTopicID: openTopicID,
		Content:        "remind me about this",
		Timezone:       "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	remState := extractStates[len(extractStates)-1]
	mu.Unlock()
	if !strings.Contains(remState, "Dependabot PR #42") {
		t.Fatalf("expected reminder_create Clairic state to include visible briefing context, got:\n%s", remState)
	}

	if _, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "spawn_session",
		Channel:        "general",
		FocusedTopicID: openTopicID,
		Content:        "spawn codex to check this PR",
		Timezone:       "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	spawnState := extractStates[len(extractStates)-1]
	mu.Unlock()
	if !strings.Contains(spawnState, "Dependabot PR #42") {
		t.Fatalf("expected spawn_session Clairic state to include visible briefing context, got:\n%s", spawnState)
	}

	// 4. Unfocused visible chat stream parity: excludes done, archived, split, and approval messages, and keeps Stage 3 topicless.
	chGen, _ := eng.store.GetChannel("general")
	doneTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: chGen.ContextEpoch, Title: "Done Topic", Slug: "done-top", Status: TopicStatusDone})
	archTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: chGen.ContextEpoch, Title: "Archived Topic", Slug: "arch-top", Status: TopicStatusArchived})
	ongoingTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: chGen.ContextEpoch, Title: "Ongoing Topic", Slug: "ongoing-top", Status: TopicStatusOngoing})

	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: doneTop.ID, Role: "user", Content: "HIDDEN_DONE_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: archTop.ID, Role: "assistant", Content: "HIDDEN_ARCHIVED_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: ongoingTop.ID, Role: "user", Source: "split", Content: "HIDDEN_SPLIT_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: ongoingTop.ID, Role: "user", Source: "approval", Content: "HIDDEN_APPROVAL_MSG"})
	olderGeneralMsg, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: "", Role: "user", Content: "OLDER_VISIBLE_TARGET_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: ongoingTop.ID, Role: "user", Content: "VISIBLE_ONGOING_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: "", Role: "assistant", Content: "VISIBLE_TOPICLESS_MSG"})

	if _, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID: "custom.add_digest_rule",
		Channel:  "general",
		Content:  "setup digest rule from visible stream",
		Timezone: "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	unfocusedState := extractStates[len(extractStates)-1]
	mu.Unlock()
	for _, hidden := range []string{"HIDDEN_DONE_MSG", "HIDDEN_ARCHIVED_MSG", "HIDDEN_SPLIT_MSG", "HIDDEN_APPROVAL_MSG"} {
		if strings.Contains(unfocusedState, hidden) {
			t.Fatalf("did not expect %q in unfocused visible state, got:\n%s", hidden, unfocusedState)
		}
	}
	for _, visible := range []string{"VISIBLE_ONGOING_MSG", "VISIBLE_TOPICLESS_MSG"} {
		if !strings.Contains(unfocusedState, visible) {
			t.Fatalf("expected %q in unfocused visible state, got:\n%s", visible, unfocusedState)
		}
	}

	// Unfocused Stage 3 execution must stay topicless (#258).
	execTopicless, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:    "custom.add_digest_rule",
		Channel:     "general",
		Content:     "setup digest rule from visible stream",
		Args:        map[string]any{"rule_name": "Test Rule"},
		SkipExtract: true,
		Confirmed:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if execTopicless.TopicID != "" {
		t.Fatalf("expected unfocused ExecuteComposerAction to stay topicless, got topic_id=%q", execTopicless.TopicID)
	}

	// 5. ReplyToID targeting (even older than window) + de-duplication + cross-channel isolation.
	for i := range 9 {
		_, _ = eng.store.AppendMessage(Message{
			ChannelID: "general", ContextEpoch: 1, TopicID: "", Role: "user",
			Content: fmt.Sprintf("FILLER_VISIBLE_%02d", i),
		})
	}
	if _, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:  "custom.add_digest_rule",
		Channel:   "general",
		ReplyToID: olderGeneralMsg.ID,
		Content:   "setup rule for replied message",
		Timezone:  "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	replyState := extractStates[len(extractStates)-1]
	mu.Unlock()
	if !strings.Contains(replyState, "Replied-to message") || strings.Count(replyState, "OLDER_VISIBLE_TARGET_MSG") != 1 {
		t.Fatalf("expected replied-to message once in Replied-to section, got:\n%s", replyState)
	}

	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	workMsg, _ := eng.store.AppendMessage(Message{
		ChannelID: "work", ContextEpoch: 1, Role: "user", Content: "SECRET_WORK_CHANNEL_MSG",
	})
	if _, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:  "custom.add_digest_rule",
		Channel:   "general",
		ReplyToID: workMsg.ID,
		Content:   "setup rule",
		Timezone:  "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	crossChState := extractStates[len(extractStates)-1]
	mu.Unlock()
	if strings.Contains(crossChState, "SECRET_WORK_CHANNEL_MSG") {
		t.Fatalf("expected cross-channel reply_to_id blocked, got:\n%s", crossChState)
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
