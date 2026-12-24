package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type synthTestDeps struct {
	fakeDeps
	mu      sync.Mutex
	spawned []SpawnAgentRequest
}

func (d *synthTestDeps) ListProviders() (any, error) {
	return map[string]any{
		"nodes": []map[string]any{
			{"device": "laptop", "online": true},
			{"device": "office", "online": true},
		},
	}, nil
}

func (d *synthTestDeps) ListPaths(_, _ string, _ int) (any, error) {
	return map[string]any{
		"paths": []map[string]any{
			{"repo": "fleet", "path": "~/workspace/fleet", "tilde_path": "~/workspace/fleet"},
		},
	}, nil
}

func (d *synthTestDeps) ListAgents(_, _, _, _ string, _ bool) (any, error) {
	return []map[string]any{
		{"session_id": "laptop:codex:auth-worker", "handle": "auth-worker", "device": "laptop", "repo": "fleet", "harness": "codex", "state": "idle"},
		{"session_id": "office:claude:ui-worker", "handle": "ui-worker", "device": "office", "repo": "fleet", "harness": "claude", "state": "idle"},
	}, nil
}

func (d *synthTestDeps) SpawnAgent(_ context.Context, req SpawnAgentRequest) (SpawnAgentResult, error) {
	d.mu.Lock()
	d.spawned = append(d.spawned, req)
	d.mu.Unlock()
	return SpawnAgentResult{
		SessionID:    req.Device + ":" + req.Harness + ":worker-1",
		TargetDevice: req.Device,
		Harness:      req.Harness,
		SessionName:  "worker-1",
		RepoPath:     req.RepoPath,
		Status:       "running",
		WorkerOnline: true,
	}, nil
}

func TestSanitizeSpawnPromptDeterministic(t *testing.T) {
	t.Parallel()

	fleet := composerFleetSnapshot{
		KnownDevices:  []string{"laptop", "office"},
		OnlineDevices: []string{"laptop", "office"},
		Repos:         []composerRepoInfo{{Repo: "fleet", Path: "~/workspace/fleet"}},
	}

	cases := []struct {
		in   string
		want string
	}{
		{"spawn a session to do X", "do X"},
		{"can you please spawn a fleet session to fix auth tests", "fix auth tests"},
		{"spawn codex on laptop for fleet to fix token refresh", "fix token refresh"},
		{"start a claude coding session on office in ~/workspace/fleet: run make check", "run make check"},
		{"spawn a session to write a script that spawns worker sessions", "write a script that spawns worker sessions"},
		{"create a migration script for postgres", "create a migration script for postgres"},
		{"spawn a session", ""},
		{"spawn codex on laptop", ""},
	}
	for _, tc := range cases {
		if got := sanitizeSpawnPrompt(tc.in, fleet); got != tc.want {
			t.Fatalf("sanitizeSpawnPrompt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSpawnSessionComplementaryClairicAndFastLLM(t *testing.T) {
	t.Parallel()

	var clairicCalls, fastCalls atomic.Int32
	var fastErrMode atomic.Bool
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/alpha/extractions":
			clairicCalls.Add(1)
			// Simulate Clairic leaving "spawn a session" inside the extracted span.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"prompt": map[string]any{"value": "spawn a session to inspect flaky CI on laptop", "p_null": 0.02},
					"name":   map[string]any{"value": "ci-flake-check", "p_null": 0.04},
				},
			})
		case "/api/v1/chat/completions":
			if fastErrMode.Load() {
				http.Error(w, "fast unavailable", http.StatusServiceUnavailable)
				return
			}
			fastCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role":    "assistant",
						"content": `{"device":"laptop","harness":"codex","repo_path":"~/workspace/fleet","name":"","prompt":"Inspect and fix the flaky CI test in fleet"}`,
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	deps := &synthTestDeps{}
	eng := openActionTestEngine(t, deps)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	cfg.Models.Fast = DefaultFastModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()

	// 1. Both Clairic and Fast run; Fast rewrites away "spawn a session" while Clairic name is preserved.
	res, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "spawn_session",
		Channel:  "general",
		Content:  "spawn a session to inspect flaky CI on laptop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Handled || res.Status != "executed" || res.Spawn == nil {
		t.Fatalf("expected executed spawn_session, got %+v", res)
	}
	if clairicCalls.Load() != 1 || fastCalls.Load() != 1 {
		t.Fatalf("expected both Clairic (1) and Fast (1) called, got clairic=%d fast=%d", clairicCalls.Load(), fastCalls.Load())
	}
	deps.mu.Lock()
	gotReq := deps.spawned[len(deps.spawned)-1]
	deps.mu.Unlock()
	if gotReq.Prompt != "Inspect and fix the flaky CI test in fleet" {
		t.Fatalf("expected synthesized prompt without spawn wrapper, got %q", gotReq.Prompt)
	}
	if gotReq.Name != "ci-flake-check" || gotReq.Device != "laptop" || gotReq.Harness != "codex" {
		t.Fatalf("unexpected merged spawn metadata: %+v", gotReq)
	}

	// 2. When Fast fails, Clairic's raw "spawn a session to ..." is still sanitized deterministically.
	fastErrMode.Store(true)
	resFallback, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "spawn_session",
		Channel:  "general",
		Content:  "spawn a session to inspect flaky CI on laptop",
	})
	if err != nil || !resFallback.Handled {
		t.Fatalf("expected fallback sanitized execution, got %+v (err=%v)", resFallback, err)
	}
	deps.mu.Lock()
	gotFallback := deps.spawned[len(deps.spawned)-1]
	deps.mu.Unlock()
	if strings.Contains(strings.ToLower(gotFallback.Prompt), "spawn") {
		t.Fatalf("expected spawn command stripped on Fast fallback, got %q", gotFallback.Prompt)
	}
	if gotFallback.Prompt != "inspect flaky CI on laptop" {
		t.Fatalf("unexpected sanitized Clairic prompt: %q", gotFallback.Prompt)
	}

	// 3. Command-only utterance without task returns needs_input instead of spawning with "spawn a session".
	engCfg := eng.Config()
	engCfg.Models.Extraction = "off"
	engCfg.Models.Fast = ""
	if _, err := eng.UpdateConfig(engCfg, false); err != nil {
		t.Fatal(err)
	}
	missingRes, err := eng.ExecuteComposerAction(ctx, ActionExecuteRequest{
		ActionID: "spawn_session",
		Channel:  "general",
		Content:  "spawn a session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if missingRes.Status != "needs_input" || len(missingRes.MissingFields) != 1 || missingRes.MissingFields[0] != "prompt" {
		t.Fatalf("expected needs_input missing prompt for command-only input, got %+v", missingRes)
	}

	// Legacy fast-path endpoint also refuses to spawn on command-only input.
	fpMissing, err := eng.ExecuteComposerFastPath(ctx, ComposerFastPathRequest{
		Channel: "general",
		Content: "spawn codex on laptop",
		Kind:    "spawn_session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if fpMissing.Handled || fpMissing.Fallback != "modal" || fpMissing.ModalPrefill == nil || fpMissing.ModalPrefill.Prompt != "" {
		t.Fatalf("expected modal fallback with empty prompt for command-only fastpath, got %+v", fpMissing)
	}
}

func TestFollowUpAndGenericActionModeComplementaryExtraction(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var clairicFieldKeys []string
	var clairicBodyRaw map[string]any
	var fastCalls atomic.Int32

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/alpha/decisions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"peer_session_id": map[string]any{"type": "choice", "choice": "laptop:codex:auth-worker", "confidence": 0.94},
				},
			})
		case "/api/alpha/extractions":
			var req struct {
				Fields map[string]map[string]any `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			clairicBodyRaw = make(map[string]any, len(req.Fields))
			clairicFieldKeys = nil
			for k, v := range req.Fields {
				clairicFieldKeys = append(clairicFieldKeys, k)
				clairicBodyRaw[k] = v
			}
			mu.Unlock()

			answers := map[string]any{}
			if _, ok := req.Fields["due_date"]; ok {
				answers["due_date"] = map[string]any{"value": "2026-12-25", "p_null": 0.02}
			}
			if _, ok := req.Fields["required_note"]; ok {
				// Simulate Clairic returning null for required_note so Fast complements it.
				answers["required_note"] = map[string]any{"value": nil, "p_null": 0.92}
			}
			if _, ok := req.Fields["message"]; ok {
				answers["message"] = map[string]any{"value": "tell auth-worker to check PR", "p_null": 0.03}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case "/api/v1/chat/completions":
			fastCalls.Add(1)
			var req struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			userMsg := ""
			if len(req.Messages) > 1 {
				userMsg = req.Messages[1].Content
			}
			content := `{"task_summary":"Deploy staging and verify smoke tests","required_note":"Captured from staging deploy thread"}`
			if strings.Contains(userMsg, "Target peer:") || strings.Contains(userMsg, "auth-worker") {
				content = `{"message":"Check the failing auth smoke test in staging for PR #42"}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role":    "assistant",
						"content": content,
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	deps := &synthTestDeps{}
	eng := openActionTestEngine(t, deps)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Models.Extraction = DefaultExtractionModel
	cfg.Models.Fast = DefaultFastModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	ch, _ := eng.store.GetChannel("general")
	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "PR #42 Auth", Slug: "pr-42"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: top.ID,
		Role: "user", Content: "Auth smoke test is failing on staging for PR #42.",
	})

	// 1. follow_up_peer resolves ambiguous peer via Jev and synthesizes clean message via Fast.
	fuPrep, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "follow_up_peer",
		Channel:        "general",
		FocusedTopicID: top.ID,
		Content:        "tell the worker to check this",
	})
	if err != nil {
		t.Fatal(err)
	}
	if fuPrep.Args["peer_session_id"] != "laptop:codex:auth-worker" {
		t.Fatalf("expected Jev to resolve peer_session_id, got %+v", fuPrep.Args)
	}
	if fuPrep.Args["message"] != "Check the failing auth smoke test in staging for PR #42" {
		t.Fatalf("expected Fast-synthesized peer message, got %+v", fuPrep.Args)
	}

	// 2. Generic custom action combines Clairic (extract), Fast (synthesize), and Fast complement for Clairic null required fields.
	if _, err := eng.SaveComposerAction(ctx, "custom.release_task", map[string]any{
		"label":            "Log release task",
		"description":      "Create a release checklist entry",
		"trigger":          "User wants to log a release task",
		"target_kind":      ActionTargetClient,
		"target_ref":       "navigate",
		"execution_policy": ActionPolicyForm,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"due_date":      map[string]any{"type": "string", "title": "Due date", "format": "date"},
				"task_summary":  map[string]any{"type": "string", "title": "Summary"},
				"required_note": map[string]any{"type": "string", "title": "Note"},
			},
			"required": []string{"due_date", "task_summary", "required_note"},
		},
		"extract_fields": map[string]any{
			"due_date":      map[string]any{"type": "date", "mode": "extract", "instructions": "Target date"},
			"task_summary":  map[string]any{"type": "text", "mode": "synthesize", "instructions": "Concise task summary from context"},
			"required_note": map[string]any{"type": "text", "mode": "extract", "instructions": "Context note"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	prep, err := eng.PrepareComposerAction(ctx, ActionPrepareRequest{
		ActionID:       "custom.release_task",
		Channel:        "general",
		FocusedTopicID: top.ID,
		Content:        "log release task for tomorrow",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !prep.Ready || len(prep.MissingFields) != 0 {
		t.Fatalf("expected all fields resolved by Clairic + Fast complement, got %+v", prep)
	}
	if prep.Args["due_date"] != "2026-12-25" ||
		prep.Args["task_summary"] != "Deploy staging and verify smoke tests" ||
		prep.Args["required_note"] != "Captured from staging deploy thread" {
		t.Fatalf("unexpected combined Clairic+Fast args: %+v", prep.Args)
	}

	mu.Lock()
	defer mu.Unlock()
	if _, hasMode := clairicBodyRaw["due_date"].(map[string]any)["mode"]; hasMode {
		t.Fatalf("expected Fleet-only 'mode' stripped from Clairic wire payload, got %#v", clairicBodyRaw["due_date"])
	}
	for _, k := range clairicFieldKeys {
		if k == "task_summary" {
			t.Fatalf("did not expect mode=synthesize field 'task_summary' sent to Clairic: %v", clairicFieldKeys)
		}
	}
	if fastCalls.Load() < 2 {
		t.Fatalf("expected Fast LLM called for synthesize + Clairic-null complement, got %d", fastCalls.Load())
	}
}
