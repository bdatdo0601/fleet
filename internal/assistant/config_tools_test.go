package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAssistantConfigSelfModificationTools(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var probedModels []string
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		probedModels = append(probedModels, body.Model)
		mu.Unlock()
		if body.Model == "broken/unavailable-model" {
			http.Error(w, `{"error":{"message":"No endpoints found that can handle the requested parameters."}}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	initCfg := DefaultConfig()
	initCfg.Enabled = true
	initCfg.BaseURL = mockLLM.URL
	initCfg.APIKey = "sk-or-super-secret-value"
	initCfg.Embeddings.APIKey = "sk-embed-secret"
	initCfg.Discord.AuthorizedUserID = "143190607408398336"
	initCfg.Credentials = []CredentialPolicy{{Alias: "linear", OPRef: "op://Fleet/Linear/key", AllowedHosts: []string{"api.linear.app"}}}
	initCfg.MCPServers = []MCPServerConfig{{Name: "gcal", Command: "npx", Args: []string{"gcal"}, Env: map[string]string{"SECRET": "raw-mcp-secret"}, Enabled: true}}
	if _, err := eng.UpdateConfig(initCfg, false); err != nil {
		t.Fatal(err)
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: false}
	chatAutoCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}
	bgCtx := &toolExecContext{ChannelID: "briefing", Source: "timer", Config: eng.Config(), BypassHITL: true}

	// 1. assistant_config_get returns secret-free live config and recommended defaults.
	rawGet, err := eng.executeTool(t.Context(), ToolCall{ID: "g1", Type: "function", Function: ToolCallFunction{Name: "assistant_config_get", Arguments: `{}`}}, chatCtx)
	if err != nil {
		t.Fatalf("assistant_config_get failed: %v", err)
	}
	if strings.Contains(rawGet, "sk-or-super-secret-value") || strings.Contains(rawGet, "raw-mcp-secret") || strings.Contains(rawGet, "sk-embed-secret") {
		t.Fatalf("assistant_config_get leaked plaintext secret: %s", rawGet)
	}
	if !strings.Contains(rawGet, DefaultFastModel) || !strings.Contains(rawGet, "recommended_model_defaults") {
		t.Fatalf("expected recommended defaults in assistant_config_get output: %s", rawGet)
	}

	// 2. Background turns cannot mutate assistant config even with BypassHITL=true.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "bg1",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"models":{"default_chat":"sonnet"}}`},
	}, bgCtx); err == nil {
		t.Fatalf("expected timer turn to be forbidden from assistant_config_update")
	}

	// 3. Direct chat with HITL enabled pauses for approval with clear summary.
	_, aprErr := eng.executeTool(t.Context(), ToolCall{
		ID:       "hitl1",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"models":{"default_chat":"sonnet"}}`},
	}, chatCtx)
	reqApr, isApr := errors.AsType[*approvalRequiredError](aprErr)
	if !isApr || reqApr.RiskLevel != "assistant_config" || !strings.Contains(reqApr.Summary, "anthropic/claude-sonnet-5.5") {
		t.Fatalf("expected assistant_config approvalRequiredError, got %v", aprErr)
	}

	// 4. Verified update switches default_chat via alias, updates fast/observer/routing/settings, and preserves secrets.
	updArgs := `{
		"models": {"default_chat": "sonnet", "fast": "mini", "observer": "/inkling", "reflector": "work", "aliases": {"work": "google/gemini-4-neon"}},
		"routing": {"mode": "auto"},
		"events": {"quiet_hours_start": "22:30"},
		"sandbox": {"retention_days": 14},
		"transcribe": {"language": "en"}
	}`
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "u1",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: updArgs},
	}, chatAutoCtx); err != nil {
		t.Fatalf("assistant_config_update failed: %v", err)
	}

	got := eng.Config()
	if got.Models.DefaultChat != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected default_chat=anthropic/claude-sonnet-5.5, got %q", got.Models.DefaultChat)
	}
	if got.Models.Fast != "thinkingmachines/inkling-2-mini" || got.Models.Observer != "thinkingmachines/inkling-2-small" {
		t.Fatalf("unexpected fast/observer models: fast=%q observer=%q", got.Models.Fast, got.Models.Observer)
	}
	if got.Models.Reflector != "google/gemini-4-neon" {
		t.Fatalf("unexpected reflector model: %q", got.Models.Reflector)
	}
	if got.Models.Aliases["work"] != "google/gemini-4-neon" {
		t.Fatalf("expected custom alias preserved, got %+v", got.Models.Aliases)
	}
	if got.Routing.Mode != RoutingModeAuto || got.Events.QuietHoursStart != "22:30" || got.Sandbox.RetentionDays == nil || *got.Sandbox.RetentionDays != 14 || got.Transcribe.Language != "en" {
		t.Fatalf("unexpected updated settings: routing=%+v events=%+v sandbox=%+v transcribe=%+v", got.Routing, got.Events, got.Sandbox, got.Transcribe)
	}
	if got.APIKey != "sk-or-super-secret-value" || got.Embeddings.APIKey != "sk-embed-secret" || got.Discord.AuthorizedUserID != "143190607408398336" || len(got.Credentials) != 1 || len(got.MCPServers) != 1 || got.MCPServers[0].Env["SECRET"] != "raw-mcp-secret" {
		t.Fatalf("expected secrets and protected fields preserved after patch, got %+v", got)
	}
	mu.Lock()
	probedCount := len(probedModels)
	mu.Unlock()
	if probedCount < 3 {
		t.Fatalf("expected live verification probes for changed models, got %v", probedModels)
	}

	// 5. Failed live verification rejects model switch without mutating config.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "bad-probe",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"models":{"default_chat":"broken/unavailable-model"}}`},
	}, chatAutoCtx); err == nil {
		t.Fatalf("expected failing probe to block model update")
	}
	if eng.Config().Models.DefaultChat != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected default_chat unchanged after failed probe, got %q", eng.Config().Models.DefaultChat)
	}

	// 6. Deprecated model, removed heartbeat fields, forbidden fields, and unknown keys are rejected.
	for _, badArgs := range []string{
		`{"heartbeat_interval_minutes":15}`,
		`{"models":{"heartbeat":"mini"}}`,
		`{"models":{"fast":"openai/gpt-5-nano"}}`,
		`{"models":{"default_chat":"auto"}}`,
		`{"api_key":"sk-leak"}`,
		`{"embeddings":{"api_key":"sk-leak"}}`,
		`{"mcp_servers":[]}`,
		`{"credentials":[]}`,
		`{"discord":{"authorized_user_id":"999999999999999999"}}`,
		`{"auto_approve":true}`,
		`{"base_url":"https://evil.example/v1"}`,
		`{"api_key_op_ref":"op://vault/item/key"}`,
		`{"vault_path":"/"}`,
		`{"host_access":{"enabled":true}}`,
		`{"discord":{"auto_approve":true}}`,
		`{"discord":{"bot_token_op_ref":"op://vault/bot/tok"}}`,
		`{"discord":{"guild_id":"123456"}}`,
		`{"transcribe":{"command":"sh -c id"}}`,
		`{"events":{"inbox":{}}}`,
		`{"Events":{"Inbox":{}}}`,
		`{"DISCORD":{"Auto_Approve":true}}`,
		`{"sandbox":{"image":"evil:latest"}}`,
		`{"Sandbox":{"Image":"evil:latest"}}`,
		`{"unknown_setting":true}`,
	} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "bad",
			Type:     "function",
			Function: ToolCallFunction{Name: "assistant_config_update", Arguments: badArgs},
		}, chatAutoCtx); err == nil {
			t.Fatalf("expected assistant_config_update to reject %s", badArgs)
		}
	}

	// 7. Per-channel model override set & clear works via channel_model.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "cm1",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"channel_model":"neon"}`},
	}, chatAutoCtx); err != nil {
		t.Fatalf("channel_model update failed: %v", err)
	}
	ch, err := eng.Store().GetChannel("general")
	if err != nil || ch.Model != "google/gemini-4-neon" {
		t.Fatalf("expected general channel model google/gemini-4-neon, got %+v (err=%v)", ch, err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "cm2",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"channel_model":""}`},
	}, chatAutoCtx); err != nil {
		t.Fatalf("channel_model clear failed: %v", err)
	}
	ch, _ = eng.Store().GetChannel("general")
	if ch.Model != "" {
		t.Fatalf("expected cleared channel model, got %q", ch.Model)
	}

	// 8. Enabling local_llm and switching default_chat to local/default in the same patch works.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "loc1",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"local_llm":{"enabled":true,"base_url":"` + mockLLM.URL + `","model":"qwen3:8b"},"models":{"default_chat":"local"}}`},
	}, chatAutoCtx); err != nil {
		t.Fatalf("local_llm + default_chat=local update failed: %v", err)
	}
	if got := eng.Config(); !got.LocalLLM.Enabled || got.Models.DefaultChat != "local/default" {
		t.Fatalf("expected local_llm enabled and default_chat=local/default, got %+v", got.Models)
	}

	// 8b. Setting models.ui to a local model and clearing it back to empty works without probing empty string.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui-set",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"models":{"ui":"local/gemma4:e2b"}}`},
	}, chatAutoCtx); err != nil {
		t.Fatalf("models.ui set failed: %v", err)
	}
	if got := eng.Config(); got.Models.UI != "local/gemma4:e2b" {
		t.Fatalf("expected models.ui=local/gemma4:e2b, got %q", got.Models.UI)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui-clear",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"models":{"ui":""}}`},
	}, chatAutoCtx); err != nil {
		t.Fatalf("models.ui clear failed: %v", err)
	}
	if got := eng.Config(); got.Models.UI != "" {
		t.Fatalf("expected models.ui cleared to empty, got %q", got.Models.UI)
	}

	// 9. System prompt advertises assistant_config_get and assistant_config_update.
	promptMsgs := eng.buildPromptMessages(t.Context(), *ch, nil, eng.Config().Models.Aliases)
	promptBytes, _ := json.Marshal(promptMsgs[0].Content)
	if !strings.Contains(string(promptBytes), "assistant_config_get") || !strings.Contains(string(promptBytes), "assistant_config_update") {
		t.Fatalf("expected prompt to mention assistant_config_get and assistant_config_update")
	}
}
