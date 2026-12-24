package assistant

import (
	"encoding/json"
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

func TestActionExtractionPromptAssemblyAndBudgets(t *testing.T) {
	t.Parallel()

	eng := openActionTestEngine(t, &fakeDeps{})
	eng.nowFn = func() time.Time { return time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC) }
	cfg := DefaultConfig()
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Empty channel uses compact legacy state.
	emptyCtx := eng.buildActionExtractContext(cfg, *ch, "", 0, "remind me to buy milk", "UTC")
	emptyState := buildActionExtractionState(emptyCtx)
	if emptyState != "Current time: 2026-12-24T09:00:00Z (UTC)\nUser message: remind me to buy milk" {
		t.Fatalf("unexpected compact empty state: %q", emptyState)
	}

	// 2. Active topic + recent channel stream turns are both included, deduplicated, and filtered.
	doneTop, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "Done Topic", Slug: "done-top", Status: TopicStatusDone})
	if err != nil {
		t.Fatal(err)
	}
	activeTop, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "Deploy Prod", Slug: "deploy-prod"})
	if err != nil {
		t.Fatal(err)
	}
	otherTop, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "Billing", Slug: "billing"})
	if err != nil {
		t.Fatal(err)
	}

	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: doneTop.ID, Role: "user", Content: "HIDDEN_DONE_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: activeTop.ID, Role: "user", Source: "approval", Content: "HIDDEN_APPROVAL_MSG"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: otherTop.ID, Role: "user", Source: "split", Content: "HIDDEN_SPLIT_MSG"})

	// Seed 10 messages in activeTop (> maxActionContextTopicMessages=8) to ensure older topic msgs do not leak into channel stream.
	for i := 1; i <= 10; i++ {
		_, _ = eng.store.AppendMessage(Message{
			ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: activeTop.ID,
			Role: "user", Content: fmt.Sprintf("TOPIC_MSG_%02d", i),
		})
	}
	replyTarget, err := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: "",
		Role: "assistant", Content: "CHANNEL_REPLY_TARGET",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: otherTop.ID,
		Role: "user", Content: "CHANNEL_OTHER_TOPIC_MSG",
	})
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: "",
		Role: "assistant", Content: "CHANNEL_TOPICLESS_MSG",
	})

	actx := eng.buildActionExtractContext(cfg, *ch, activeTop.ID, replyTarget.ID, "remind me about that", "UTC")
	state := buildActionExtractionState(actx)

	for _, hidden := range []string{"HIDDEN_DONE_MSG", "HIDDEN_APPROVAL_MSG", "HIDDEN_SPLIT_MSG", "TOPIC_MSG_01", "TOPIC_MSG_02"} {
		if strings.Contains(state, hidden) {
			t.Fatalf("did not expect %q in assembled state, got:\n%s", hidden, state)
		}
	}
	for _, want := range []string{
		"Active topic recent messages",
		"TOPIC_MSG_03",
		"TOPIC_MSG_10",
		"Recent channel chat stream messages",
		"CHANNEL_OTHER_TOPIC_MSG",
		"[user|$billing]",
		"CHANNEL_TOPICLESS_MSG",
		"Replied-to message",
		"remind me about that",
	} {
		if !strings.Contains(state, want) {
			t.Fatalf("expected %q in assembled state, got:\n%s", want, state)
		}
	}
	if strings.Count(state, "CHANNEL_REPLY_TARGET") != 1 {
		t.Fatalf("expected replied-to message exactly once, got:\n%s", state)
	}
	if strings.Index(state, "TOPIC_MSG_03") >= strings.Index(state, "TOPIC_MSG_10") {
		t.Fatalf("expected chronological topic messages, got:\n%s", state)
	}
	if strings.Index(state, "CHANNEL_OTHER_TOPIC_MSG") >= strings.Index(state, "CHANNEL_TOPICLESS_MSG") {
		t.Fatalf("expected chronological channel messages, got:\n%s", state)
	}

	// Cross-channel reply_to_id must be ignored.
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	workMsg, _ := eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, Role: "user", Content: "SECRET_WORK_MSG"})
	crossCtx := eng.buildActionExtractContext(cfg, *ch, activeTop.ID, workMsg.ID, "remind me", "UTC")
	if strings.Contains(buildActionExtractionState(crossCtx), "SECRET_WORK_MSG") {
		t.Fatal("expected cross-channel reply_to_id excluded")
	}

	// 3. Token-budget awareness: oversized topic + channel history stays strictly capped while keeping newest turns from both.
	budgetTopic := make([]Message, 0, 10)
	budgetChannel := make([]Message, 0, 10)
	for i := 1; i <= 10; i++ {
		budgetTopic = append(budgetTopic, Message{
			ID: int64(100 + i), Role: "user", TopicID: activeTop.ID,
			Content: fmt.Sprintf("T%02d_%s", i, strings.Repeat("a", 650)),
		})
		budgetChannel = append(budgetChannel, Message{
			ID: int64(200 + i), Role: "assistant", TopicID: "",
			Content: fmt.Sprintf("C%02d_%s", i, strings.Repeat("b", 650)),
		})
	}
	boundedCtx := actionExtractContext{
		Channel:         *ch,
		FocusedTopicID:  activeTop.ID,
		FocusedTopic:    &activeTop,
		CleanText:       "do it",
		TopicByID:       map[string]Topic{activeTop.ID: activeTop},
		TopicMessages:   budgetTopic,
		ChannelMessages: budgetChannel,
		Location:        time.UTC,
		Now:             time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC),
	}
	topicEntries, topicUsed := selectBoundedActionMessages(boundedCtx.TopicMessages, maxActionContextTopicBudgetChars, false, boundedCtx.TopicByID)
	channelEntries, channelUsed := selectBoundedActionMessages(boundedCtx.ChannelMessages, maxActionContextTotalChars-topicUsed, true, boundedCtx.TopicByID)
	if topicUsed+channelUsed > maxActionContextTotalChars {
		t.Fatalf("expected combined context chars <= %d, got %d", maxActionContextTotalChars, topicUsed+channelUsed)
	}
	if len(topicEntries) == 0 || len(channelEntries) == 0 {
		t.Fatalf("expected both topic and channel entries preserved under budget, got topic=%d channel=%d", len(topicEntries), len(channelEntries))
	}
	boundedState := buildActionExtractionState(boundedCtx)
	if !strings.Contains(boundedState, "T10_") || !strings.Contains(boundedState, "C10_") {
		t.Fatalf("expected newest topic and channel turns preserved under budget, got:\n%s", boundedState)
	}
	if strings.Contains(boundedState, "T01_") || strings.Contains(boundedState, "C01_") {
		t.Fatalf("expected oldest turns dropped under budget, got:\n%s", boundedState)
	}

	// Single oversized message still respects small explicit budget.
	singleEntries, singleUsed := selectBoundedActionMessages([]Message{{Role: "user", Content: strings.Repeat("x", 500)}}, 200, false, nil)
	if len(singleEntries) != 1 || singleUsed > 200 {
		t.Fatalf("expected single oversized message capped to budget 200, got len=%d used=%d", len(singleEntries), singleUsed)
	}

	// Choice decision recent_messages balances topic and channel stream within maxActionChoiceMessages / maxActionChoiceTotalChars.
	choiceRows := buildChoiceRecentMessages(boundedCtx)
	if len(choiceRows) == 0 || len(choiceRows) > maxActionChoiceMessages {
		t.Fatalf("expected 1..%d choice rows, got %d", maxActionChoiceMessages, len(choiceRows))
	}
	sawTopicScope, sawChanScope := false, false
	totalChoiceChars := 0
	for _, r := range choiceRows {
		totalChoiceChars += len(r["content"])
		if r["scope"] == "active_topic" {
			sawTopicScope = true
		}
		if r["scope"] == "channel_stream" {
			sawChanScope = true
		}
	}
	if !sawTopicScope || !sawChanScope || totalChoiceChars > maxActionChoiceTotalChars {
		t.Fatalf("expected balanced choice rows within %d chars (topic=%v, chan=%v, chars=%d)", maxActionChoiceTotalChars, sawTopicScope, sawChanScope, totalChoiceChars)
	}
}

func TestComposerActionJevStage1AndClairicContextFill(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var decisionStates []map[string]any
	var extractStates []string
	var extractCalls atomic.Int32

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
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
					"fast_path":      map[string]any{"type": "choice", "choice": "reminder_create", "confidence": 0.93},
					"needs_frontier": map[string]any{"type": "noul", "noul": 0.12},
					"target_env":     map[string]any{"type": "choice", "choice": "staging", "confidence": 0.91},
				},
			})
		case "/api/alpha/extractions":
			extractCalls.Add(1)
			var req struct {
				State  string                    `json:"state"`
				Fields map[string]map[string]any `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			extractStates = append(extractStates, req.State)
			mu.Unlock()

			answers := map[string]any{}
			if _, ok := req.Fields["title"]; ok {
				answers["title"] = map[string]any{"value": "Verify staging deploy for PR #42", "p_null": 0.02}
				answers["fire_at"] = map[string]any{"value": nil, "p_null": 0.96}
				answers["delay"] = map[string]any{"value": "30m", "p_null": 0.03}
			}
			if _, ok := req.Fields["prompt"]; ok {
				answers["prompt"] = map[string]any{"value": "Check failing smoke test in staging for PR #42", "p_null": 0.02}
				answers["name"] = map[string]any{"value": "check-pr-42", "p_null": 0.05}
			}
			if _, ok := req.Fields["summary"]; ok {
				answers["summary"] = map[string]any{"value": "Staging deploy check for PR #42", "p_null": 0.02}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openActionTestEngine(t, &fakeDeps{})
	eng.nowFn = func() time.Time { return time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC) }
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	activeTop, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "PR #42 Deploy", Slug: "pr-42"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: "",
		Role: "user", Content: "Reminder from ops: release window targets staging first",
	})
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: activeTop.ID,
		Role: "user", Content: "PR #42 smoke test is still failing",
	})
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: activeTop.ID,
		Role: "assistant", Content: "We should verify staging deploy for PR #42 after the build finishes.",
	})

	// 1. Stage 1 Jev ComposerAssist while focused on activeTop sees active_topic_messages AND recent_channel_messages.
	assistRes, err := eng.ComposerAssist(ctx, ComposerAssistRequest{
		Channel:        "general",
		FocusedTopicID: activeTop.ID,
		Draft:          "remind me in 30m",
	})
	if err != nil {
		t.Fatal(err)
	}
	if assistRes.FastPath == nil || assistRes.FastPath.Kind != "reminder_create" {
		t.Fatalf("expected fast_path reminder_create from Stage 1 Jev, got %+v", assistRes.FastPath)
	}
	mu.Lock()
	stage1State := decisionStates[len(decisionStates)-1]
	mu.Unlock()
	if _, ok := stage1State["focused_topic"]; !ok {
		t.Fatalf("expected focused_topic in Stage 1 state, got %#v", stage1State)
	}
	if _, ok := stage1State["active_topic_messages"]; !ok {
		t.Fatalf("expected active_topic_messages in Stage 1 state, got %#v", stage1State)
	}
	if _, ok := stage1State["recent_channel_messages"]; !ok {
		t.Fatalf("expected recent_channel_messages in Stage 1 state, got %#v", stage1State)
	}

	// 2. Builtin reminder_create executes abbreviated follow-up using Clairic context fill.
	remRes, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:       "reminder_create",
		Channel:        "general",
		FocusedTopicID: activeTop.ID,
		Content:        "remind me in 30m",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !remRes.Handled || remRes.Status != "executed" || !strings.Contains(remRes.Summary, "Verify staging deploy for PR #42") {
		t.Fatalf("expected executed reminder with context-extracted title, got %+v", remRes)
	}
	mu.Lock()
	remState := extractStates[len(extractStates)-1]
	mu.Unlock()
	for _, want := range []string{"PR #42 smoke test is still failing", "release window targets staging first", "remind me in 30m"} {
		if !strings.Contains(remState, want) {
			t.Fatalf("expected Clairic reminder state to contain %q, got:\n%s", want, remState)
		}
	}

	// 3. Builtin spawn_session receives both active topic and channel stream context.
	spawnPrep, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "spawn_session",
		Channel:        "general",
		FocusedTopicID: activeTop.ID,
		Content:        "spawn codex for that",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if spawnPrep.Args["prompt"] != "Check failing smoke test in staging for PR #42" {
		t.Fatalf("expected context-extracted spawn prompt, got %+v", spawnPrep.Args)
	}

	// 4. Custom action with extract_fields + enum slot passes context to both Clairic and Jev Stage 2.
	if _, err := eng.SaveComposerAction(ctx, "custom.deploy_note", map[string]any{
		"label":            "Log deploy note",
		"description":      "Record a deploy note",
		"trigger":          "User wants to log a deploy note",
		"target_kind":      ActionTargetClient,
		"target_ref":       "navigate",
		"execution_policy": ActionPolicyForm,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary":    map[string]any{"type": "string", "title": "Summary"},
				"target_env": map[string]any{"type": "string", "title": "Env", "enum": []string{"staging", "prod"}},
			},
			"required": []string{"summary"},
		},
		"extract_fields": map[string]any{
			"summary": map[string]any{"type": "text", "instructions": "Deploy summary"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	prepCustom, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "custom.deploy_note",
		Channel:        "general",
		FocusedTopicID: activeTop.ID,
		Content:        "log deploy note for this",
		Timezone:       "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepCustom.Args["summary"] != "Staging deploy check for PR #42" || prepCustom.Args["target_env"] != "staging" {
		t.Fatalf("unexpected custom action args: %+v", prepCustom.Args)
	}

	// 5. Builtin slash_done remains deterministic with 0 extra extraction calls.
	beforeCalls := extractCalls.Load()
	closeRes, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID:       "slash_done",
		Channel:        "general",
		FocusedTopicID: activeTop.ID,
		Content:        "close this topic",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !closeRes.Handled || closeRes.Status != "executed" || extractCalls.Load() != beforeCalls {
		t.Fatalf("expected deterministic slash_done with 0 Clairic calls, got %+v", closeRes)
	}
}
