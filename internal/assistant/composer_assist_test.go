package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type composerTestDeps struct {
	*fakeDeps
	mu          sync.Mutex
	providers   any
	agents      any
	paths       any
	inspectResp any
	followUps   []map[string]any
	spawnHook   func(SpawnAgentRequest) (SpawnAgentResult, error)
}

func (d *composerTestDeps) ListProviders() (any, error) {
	if d.providers != nil {
		return d.providers, nil
	}
	return d.fakeDeps.ListProviders()
}

func (d *composerTestDeps) ListAgents(device, repo, harness, state string, includeStale bool) (any, error) {
	if d.agents != nil {
		return d.agents, nil
	}
	return d.fakeDeps.ListAgents(device, repo, harness, state, includeStale)
}

func (d *composerTestDeps) ListPaths(device, query string, limit int) (any, error) {
	if d.paths != nil {
		return d.paths, nil
	}
	return d.fakeDeps.ListPaths(device, query, limit)
}

func (d *composerTestDeps) InspectAgent(target string) (any, error) {
	if d.inspectResp != nil {
		return d.inspectResp, nil
	}
	return d.fakeDeps.InspectAgent(target)
}

func (d *composerTestDeps) FollowUpAgent(ctx context.Context, fromChannel, to, message, mode string) (any, error) {
	d.mu.Lock()
	d.followUps = append(d.followUps, map[string]any{"from": fromChannel, "to": to, "message": message, "mode": mode})
	d.mu.Unlock()
	return d.fakeDeps.FollowUpAgent(ctx, fromChannel, to, message, mode)
}

func (d *composerTestDeps) SpawnAgent(ctx context.Context, req SpawnAgentRequest) (SpawnAgentResult, error) {
	if d.spawnHook != nil {
		return d.spawnHook(req)
	}
	return d.fakeDeps.SpawnAgent(ctx, req)
}

func TestDecisionModelUpgradesToJev116(t *testing.T) {
	t.Parallel()
	if DefaultDecisionModel != "typesafe/jev-1.16" {
		t.Fatalf("expected DefaultDecisionModel=typesafe/jev-1.16, got %q", DefaultDecisionModel)
	}
	cfg := NormalizeConfig(Config{
		BaseURL: DefaultOpenRouterURL,
		ZDR:     true,
		Models:  ModelConfig{Decision: "typesafe/jev-1.14"},
	})
	if cfg.Models.Decision != "typesafe/jev-1.16" {
		t.Fatalf("expected jev-1.14 to auto-upgrade to typesafe/jev-1.16, got %q", cfg.Models.Decision)
	}
}

func TestComposerAssistBatchedSingleCallAndWarmup(t *testing.T) {
	t.Parallel()

	var mcpInitHits atomic.Int32
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			mcpInitHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "serverInfo": map[string]any{"name": "github-warm"}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": []any{}},
			})
		}
	}))
	defer mcpSrv.Close()

	var decideCalls atomic.Int32
	var seenModel string
	var sawQuestionIDs []string
	var targetTopicID string

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/alpha/decisions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model     string                    `json:"model"`
			Questions map[string]map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seenModel = body.Model
		sawQuestionIDs = sawQuestionIDs[:0]
		for id, q := range body.Questions {
			typ, _ := q["type"].(string)
			switch typ {
			case "noul", "choice", "score", "box":
			default:
				http.Error(w, "invalid_union", http.StatusBadRequest)
				return
			}
			sawQuestionIDs = append(sawQuestionIDs, id)
		}
		decideCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"target_topic":            map[string]any{"type": "choice", "choice": targetTopicID, "confidence": 0.91},
				"needs_frontier":          map[string]any{"type": "noul", "noul": 0.87},
				"is_compound_multi_topic": map[string]any{"type": "noul", "noul": 0.12},
				"fast_path":               map[string]any{"type": "choice", "choice": "spawn_session", "confidence": 0.92},
				"delivery_mode":           map[string]any{"type": "choice", "choice": "queue", "confidence": 0.88},
				"missing_slot":            map[string]any{"type": "choice", "choice": "file_missing", "confidence": 0.84},
				"needs_location":          map[string]any{"type": "noul", "noul": 0.81},
				"needs_vault_grant":       map[string]any{"type": "noul", "noul": 0.83},
				"needs_sandbox":           map[string]any{"type": "noul", "noul": 0.86},
				"target_channel":          map[string]any{"type": "choice", "choice": "work", "confidence": 0.89},
				"target_device":           map[string]any{"type": "choice", "choice": "laptop", "confidence": 0.93},
				"target_harness":          map[string]any{"type": "choice", "choice": "codex", "confidence": 0.90},
				"target_repo":             map[string]any{"type": "choice", "choice": "~/workspace/fleet", "confidence": 0.91},
				"warm_mcp_server":         map[string]any{"type": "choice", "choice": "github_warm", "confidence": 0.85},
			},
		})
	}))
	defer llmSrv.Close()

	deps := &composerTestDeps{
		fakeDeps: &fakeDeps{lhWorker: LighthouseWorkerStatus{Device: "mini", WorkerOnline: true}},
		providers: map[string]any{
			"nodes": []map[string]any{
				{"device": "laptop", "online": true},
				{"device": "mini", "online": true},
			},
		},
		agents: []map[string]any{
			{"session_id": "laptop:codex:111", "name": "auth-worker", "device": "laptop", "repo": "fleet", "harness": "codex", "state": "working", "live": true},
		},
		paths: []map[string]any{
			{"repo": "fleet", "path": "/Users/dat/workspace/fleet", "tilde_path": "~/workspace/fleet"},
			{"repo": "docs", "path": "/Users/dat/workspace/docs", "tilde_path": "~/workspace/docs"},
		},
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	_, _ = eng.store.UpsertChannel("work", "#work", "Work repos and builds", "")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Auth Cleanup", Slug: "auth-cleanup"})
	targetTopicID = top.ID

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Sandbox.Enabled = true
	cfg.MCPServers = []MCPServerConfig{{
		Name:     "github_warm",
		URL:      mcpSrv.URL,
		Enabled:  true,
		LoadMode: MCPLoadModeOnDemand,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	res, err := eng.ComposerAssist(t.Context(), ComposerAssistRequest{
		Channel:           "general",
		Draft:             "Check this screenshot and spawn codex on laptop with sk-test1234567890abcdef1234",
		PendingFileCount:  0,
		HasActiveRun:      true,
		CanSteerActiveRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Enabled {
		t.Fatal("expected assist Enabled=true")
	}
	if decideCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 batched Jev call, got %d", decideCalls.Load())
	}
	if seenModel != "typesafe/jev-1.16" {
		t.Fatalf("expected typesafe/jev-1.16, got %q", seenModel)
	}
	if res.Topic == nil || res.Topic.TopicID != top.ID || res.Topic.Mode != "existing" {
		t.Fatalf("expected predicted topic %s, got %+v", top.ID, res.Topic)
	}
	if res.ModelTier == nil || res.ModelTier.RecommendedTier != "frontier" {
		t.Fatalf("expected frontier model tier, got %+v", res.ModelTier)
	}
	if res.Delivery == nil || res.Delivery.Mode != "queue" {
		t.Fatalf("expected queue delivery mode, got %+v", res.Delivery)
	}
	if res.FastPath == nil || res.FastPath.Kind != "spawn_session" || !res.FastPath.AutoExecute || res.FastPath.Device != "laptop" || res.FastPath.Harness != "codex" || res.FastPath.RepoPath != "~/workspace/fleet" {
		t.Fatalf("unexpected fast_path: %+v", res.FastPath)
	}
	wantNudges := map[string]bool{
		"file_missing":      false,
		"needs_location":    false,
		"needs_vault_grant": false,
		"needs_sandbox":     false,
		"wrong_channel":     false,
		"sensitive_warning": false,
	}
	for _, n := range res.Nudges {
		if _, ok := wantNudges[n.Kind]; ok {
			wantNudges[n.Kind] = true
		}
	}
	for k, seen := range wantNudges {
		if !seen {
			t.Fatalf("expected nudge %q in %+v", k, res.Nudges)
		}
	}
	if len(res.WarmedMCPServers) != 1 || res.WarmedMCPServers[0] != "github_warm" {
		t.Fatalf("expected github_warm warmed, got %+v", res.WarmedMCPServers)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && mcpInitHits.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if mcpInitHits.Load() == 0 {
		t.Fatal("expected background WarmServer to initialize github_warm MCP server")
	}

	// Second call within 15s cooldown should NOT re-warm github_warm.
	res2, err := eng.ComposerAssist(t.Context(), ComposerAssistRequest{
		Channel: "general",
		Draft:   "Check this screenshot again on laptop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.WarmedMCPServers) != 0 {
		t.Fatalf("expected cooldown to suppress duplicate warm-up, got %+v", res2.WarmedMCPServers)
	}
}

func TestPostSendTopicResolutionSkipsJev(t *testing.T) {
	t.Parallel()

	var decisionsCalls atomic.Int32
	var sawTargetTopic atomic.Bool
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/alpha/decisions"):
			decisionsCalls.Add(1)
			var req struct {
				Questions map[string]any `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if _, ok := req.Questions["target_topic"]; ok {
				sawTargetTopic.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.15}}}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"KEEP"}}]}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer llmSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.Routing.Mode = RoutingModeAuto
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	recentTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Recent Work", Slug: "recent-work"})
	refTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Old Ref", Slug: "old-ref", Status: TopicStatusDone})
	_ = eng.store.TouchTopic(recentTop.ID, "recent")

	// 1. Fast send without topic_id -> 10m ongoing-only recency fallback, zero target_topic Jev call.
	if _, _, err := eng.EnqueueUserMessage("general", "quick follow up without waiting", ""); err != nil {
		t.Fatal(err)
	}
	waitTurnCompleted(t, sub)
	if sawTargetTopic.Load() {
		t.Fatal("expected post-send turn resolution to skip target_topic Jev classification")
	}
	msgs, _ := eng.store.ListMessagesByTopic("general", recentTop.ID, 10)
	if len(msgs) < 2 {
		t.Fatalf("expected ongoing-only 10m recency fallback onto %s, got %+v", recentTop.ID, msgs)
	}
	if gotRef, err := eng.store.GetTopic(refTop.ID); err != nil || gotRef.Status != TopicStatusDone {
		t.Fatalf("expected done topic %s to remain closed, got %+v err=%v", refTop.ID, gotRef, err)
	}

	// 2. Pre-send topic_id + PrecomputedFrontierProb + ReferencedTopicIDs -> zero Jev calls total!
	before := decisionsCalls.Load()
	p := 0.92
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "precomputed frontier turn", UserMessageOptions{
		TopicID:                 recentTop.ID,
		ReferencedTopicIDs:      []string{refTop.ID},
		PrecomputedFrontierProb: &p,
	}); err != nil {
		t.Fatal(err)
	}
	waitTurnCompleted(t, sub)
	if decisionsCalls.Load() != before {
		t.Fatalf("expected 0 post-send Jev calls when precomputed frontier prob provided, got %d new calls", decisionsCalls.Load()-before)
	}
	updatedMsgs, _ := eng.store.ListMessagesByTopic("general", recentTop.ID, 10)
	lastAsst := updatedMsgs[len(updatedMsgs)-1]
	if lastAsst.Model != DefaultFrontierModel {
		t.Fatalf("expected frontier model %s from PrecomputedFrontierProb, got %q", DefaultFrontierModel, lastAsst.Model)
	}
}

func TestComposerFastPathSpawnAndFollowUp(t *testing.T) {
	t.Parallel()

	var chatCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chatCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"device":"laptop","harness":"codex","repo_path":"~/workspace/fleet","name":"auth-fix","prompt":"fix token refresh"}`,
				},
			}},
		})
	}))
	defer llmSrv.Close()

	var spawnedReq SpawnAgentRequest
	deps := &composerTestDeps{
		fakeDeps: &fakeDeps{lhWorker: LighthouseWorkerStatus{Device: "mini", WorkerOnline: true}},
		providers: map[string]any{
			"nodes": []map[string]any{
				{"device": "laptop", "online": true},
				{"device": "mini", "online": true},
			},
		},
		paths: []map[string]any{
			{"repo": "fleet", "path": "/Users/dat/workspace/fleet", "tilde_path": "~/workspace/fleet"},
		},
		inspectResp: map[string]any{
			"session_id": "laptop:codex:peer-1",
			"name":       "auth-worker",
			"state":      "working",
		},
		spawnHook: func(req SpawnAgentRequest) (SpawnAgentResult, error) {
			spawnedReq = req
			return SpawnAgentResult{
				SessionID:    "laptop:codex:auth-fix",
				TargetDevice: cmpOrTest(req.Device, "laptop"),
				Harness:      cmpOrTest(req.Harness, "codex"),
				SessionName:  "auth-fix",
				RepoPath:     cmpOrTest(req.RepoPath, "~/workspace/fleet"),
				Status:       "working",
				WorkerOnline: true,
			}, nil
		},
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL + "/v1"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Workstation spawn executes directly, stays topicless with deferred watch, and records fastpath messages.
	res, err := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel: "general",
		Content: "spawn codex on laptop for fleet to fix token refresh",
		Kind:    "spawn_session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Handled || res.Spawn == nil || res.Spawn.SessionID != "laptop:codex:auth-fix" {
		t.Fatalf("expected handled spawn fast-path, got %+v", res)
	}
	if spawnedReq.Policy != "auto" || spawnedReq.Device != "laptop" || spawnedReq.Harness != "codex" {
		t.Fatalf("unexpected SpawnAgentRequest: %+v", spawnedReq)
	}
	if res.TopicID != "" {
		t.Fatalf("expected unfocused spawn fast-path to remain topicless, got TopicID=%q", res.TopicID)
	}
	if res.Message == nil || res.Message.TopicID != "" || res.AssistantMessage == nil || res.AssistantMessage.Source != "fastpath" || res.AssistantMessage.TopicID != "" || res.AssistantMessage.ReplyToID != res.Message.ID {
		t.Fatalf("expected topicless linked user + fastpath confirmation messages, got user=%+v asst=%+v", res.Message, res.AssistantMessage)
	}
	meta, hasMeta := extractDirectActionMeta(res.AssistantMessage.Widgets)
	if !hasMeta || meta.ActionID != "spawn_session" || meta.SessionID != "laptop:codex:auth-fix" || !meta.WatchOnEscalate {
		t.Fatalf("expected direct_action metadata with deferred watch on fastpath message, got %+v (ok=%v)", meta, hasMeta)
	}
	if topics, tErr := eng.store.ListTopics("general", 1, true); tErr != nil || len(topics) != 0 {
		t.Fatalf("expected 0 topics created before escalation, got %+v (err=%v)", topics, tErr)
	}
	if len(deps.watches) != 0 {
		t.Fatalf("expected 0 watches registered before escalation, got %+v", deps.watches)
	}

	// 2. Lighthouse device falls back safely to prefilled modal without spawning.
	lhRes, err := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel: "general",
		Content: "spawn agy on mini to restart homebrew service",
		Kind:    "spawn_session",
		Device:  "mini",
	})
	if err != nil {
		t.Fatal(err)
	}
	if lhRes.Handled || lhRes.Fallback != "modal" || lhRes.ModalPrefill == nil || lhRes.ModalPrefill.Device != "mini" {
		t.Fatalf("expected lighthouse fast-path to fall back to modal, got %+v", lhRes)
	}

	// 3. Unfocused direct peer follow-up also stays topicless without creating a topic.
	chatCallsBefore := chatCalls.Load()
	fuUnfocused, err := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel:       "general",
		Content:       "tell auth-worker to check status",
		Kind:          "follow_up_peer",
		PeerSessionID: "laptop:codex:peer-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fuUnfocused.Handled || fuUnfocused.TopicID != "" || fuUnfocused.AssistantMessage == nil || fuUnfocused.AssistantMessage.TopicID != "" || fuUnfocused.AssistantMessage.Source != "fastpath" {
		t.Fatalf("expected topicless follow-up fast-path, got %+v", fuUnfocused)
	}
	if topics, tErr := eng.store.ListTopics("general", 1, true); tErr != nil || len(topics) != 0 {
		t.Fatalf("expected still 0 topics after unfocused follow-up, got %+v (err=%v)", topics, tErr)
	}

	// 4. Escalating the direct spawn message creates one topic (with empty model), moves both messages, binds session, and registers the watch.
	escTop, err := eng.ReassignMessageTopic(res.AssistantMessage.ID, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if escTop.ID == "" || escTop.Model != "" {
		t.Fatalf("expected escalated topic with empty model (never harness name), got %+v", escTop)
	}
	movedUser, uErr := eng.store.GetMessageByID(res.Message.ID)
	movedAsst, aErr := eng.store.GetMessageByID(res.AssistantMessage.ID)
	if uErr != nil || aErr != nil || movedUser.TopicID != escTop.ID || movedAsst.TopicID != escTop.ID {
		t.Fatalf("expected both spawn messages moved to %s, got user=%+v asst=%+v", escTop.ID, movedUser, movedAsst)
	}
	if !slices.Contains(escTop.ActiveSessions, "laptop:codex:auth-fix") {
		t.Fatalf("expected spawned session bound to escalated topic %s (active_sessions=%v)", escTop.ID, escTop.ActiveSessions)
	}
	if len(deps.watches) != 1 || deps.watches[0].TopicID != escTop.ID {
		t.Fatalf("expected 1 watch registered on escalated topic %s, got %+v", escTop.ID, deps.watches)
	}

	// 5. Focused direct peer follow-up attaches to the explicit topic without creating a second topic.
	fuRes, err := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel:       "general",
		TopicID:       escTop.ID,
		Content:       "tell auth-worker to run make test",
		Kind:          "follow_up_peer",
		PeerSessionID: "laptop:codex:peer-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fuRes.Handled || fuRes.TopicID != escTop.ID || fuRes.AssistantMessage == nil || fuRes.AssistantMessage.TopicID != escTop.ID || fuRes.AssistantMessage.Source != "fastpath" {
		t.Fatalf("expected focused follow-up on topic %s, got %+v", escTop.ID, fuRes)
	}
	if topics, tErr := eng.store.ListTopics("general", 1, true); tErr != nil || len(topics) != 1 {
		t.Fatalf("expected exactly 1 topic after focused follow-up, got %+v (err=%v)", topics, tErr)
	}
	if chatCalls.Load() != chatCallsBefore {
		t.Fatalf("expected 0 chat completion calls for follow_up_peer, got %d", chatCalls.Load()-chatCallsBefore)
	}

	// 6. Replying directly to a topicless direct action promotes both messages into a new topic and registers its watch.
	res2, err := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel: "general",
		Content: "spawn codex on laptop for fleet to inspect CI",
		Kind:    "spawn_session",
	})
	if err != nil || !res2.Handled || res2.TopicID != "" || res2.AssistantMessage == nil {
		t.Fatalf("expected second topicless spawn fast-path, got %+v (err=%v)", res2, err)
	}
	replyMsg, _, err := eng.EnqueueUserMessageWithTopic("general", "check its progress", UserMessageOptions{
		ReplyToID: res2.AssistantMessage.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if replyMsg.TopicID == "" || replyMsg.TopicID == escTop.ID {
		t.Fatalf("expected reply to create a dedicated topic, got %q", replyMsg.TopicID)
	}
	promoUser, _ := eng.store.GetMessageByID(res2.Message.ID)
	promoAsst, _ := eng.store.GetMessageByID(res2.AssistantMessage.ID)
	if promoUser == nil || promoAsst == nil || promoUser.TopicID != replyMsg.TopicID || promoAsst.TopicID != replyMsg.TopicID {
		t.Fatalf("expected reply promotion to move both fastpath messages into %s, got user=%+v asst=%+v", replyMsg.TopicID, promoUser, promoAsst)
	}
	if len(deps.watches) != 2 || deps.watches[1].TopicID != replyMsg.TopicID {
		t.Fatalf("expected 2nd watch bound to reply-promoted topic %s, got %+v", replyMsg.TopicID, deps.watches)
	}

	deps.mu.Lock()
	defer deps.mu.Unlock()
	if len(deps.followUps) != 2 || !strings.Contains(deps.followUps[1]["message"].(string), "run make test") {
		t.Fatalf("expected FollowUpAgent called twice with stripped prompt, got %+v", deps.followUps)
	}
}

func waitTurnCompleted(t *testing.T, sub chan StreamEvent) {
	t.Helper()
	dl := time.After(5 * time.Second)
	for {
		select {
		case ev := <-sub:
			if ev.Type == "run.ended" {
				if m, ok := ev.Data.(map[string]any); ok && m["status"] == "completed" {
					return
				}
			}
		case <-dl:
			t.Fatal("timed out waiting for run.ended(completed)")
		}
	}
}

func cmpOrTest(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
