package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

type observedBullet struct {
	Priority     string `json:"priority"`
	ReferencedAt string `json:"referenced_at,omitempty"`
	Body         string `json:"body"`
}

type reflectNodePlan struct {
	Scope      string      `json:"scope,omitempty"`
	Key        string      `json:"key"`
	Kind       string      `json:"kind"`
	Status     string      `json:"status,omitempty"`
	ValidUntil string      `json:"valid_until,omitempty"`
	Summary    string      `json:"summary"`
	Body       string      `json:"body"`
	Reason     string      `json:"reason,omitempty"`
	Links      []EdgeInput `json:"links,omitempty"`
}

type reflectSupersedePlan struct {
	NewScope string `json:"new_scope,omitempty"`
	NewKey   string `json:"new_key"`
	OldScope string `json:"old_scope,omitempty"`
	OldKey   string `json:"old_key"`
	Reason   string `json:"reason,omitempty"`
}

type reflectPlan struct {
	Nodes          []reflectNodePlan         `json:"nodes"`
	Supersede      []reflectSupersedePlan    `json:"supersede,omitempty"`
	WikiCandidates []WikiGraduationCandidate `json:"wiki_candidates,omitempty"`
}

func (r *Reflector) callChatJSON(ctx context.Context, cfg ReflectorConfig, model, lane, stream, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	model = cmp.Or(strings.TrimSpace(model), cfg.Model)
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.1,
		"max_tokens":  maxTokens,
		"response_format": map[string]string{
			"type": "json_object",
		},
	}
	if cfg.Provider == "openrouter" {
		provOpts := map[string]any{}
		if cfg.DataCollection != "" {
			provOpts["data_collection"] = cfg.DataCollection
		}
		if cfg.ZDR {
			provOpts["zdr"] = true
		}
		if len(provOpts) > 0 {
			payload["provider"] = provOpts
		}
	}
	if cfg.Provider == "ollama" {
		// Ollama's OpenAI-compatible endpoint uses reasoning_effort for Qwen3.
		family, _, _ := strings.Cut(model, ":")
		if stream == "memory_reflector.observe" && strings.EqualFold(family, "qwen3") {
			payload["reasoning_effort"] = "none"
		}
		if cfg.KeepAlive != "" {
			payload["keep_alive"] = cfg.KeepAlive
		}
		if cfg.NumCtx > 0 {
			payload["options"] = map[string]any{"num_ctx": cfg.NumCtx}
		}
	}

	rawReq, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	started := time.Now()
	resp, err := r.httpClient.Do(req)
	durMS := time.Since(started).Milliseconds()
	isLocal := cfg.Provider == "ollama" || strings.Contains(strings.ToLower(cfg.BaseURL), ":11434")
	if err != nil {
		r.recordReflectCall(ctx, cfg, model, lane, stream, isLocal, 0, durMS, nil, err)
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	durMS = time.Since(started).Milliseconds()
	if err != nil {
		r.recordReflectCall(ctx, cfg, model, lane, stream, isLocal, resp.StatusCode, durMS, nil, err)
		return "", err
	}
	if resp.StatusCode >= 400 {
		hErr := fmt.Errorf("reflector HTTP %d: %s", resp.StatusCode, TruncateRunes(strings.TrimSpace(string(respBytes)), 240))
		r.recordReflectCall(ctx, cfg, model, lane, stream, isLocal, resp.StatusCode, durMS, nil, hErr)
		return "", hErr
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *curatorUsage `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		r.recordReflectCall(ctx, cfg, model, lane, stream, isLocal, resp.StatusCode, durMS, nil, err)
		return "", fmt.Errorf("decode reflector response: %w", err)
	}
	r.recordReflectCall(ctx, cfg, model, lane, stream, isLocal, resp.StatusCode, durMS, parsed.Usage, nil)
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("reflector returned no choices")
	}
	return stripJSONCodeFence(parsed.Choices[0].Message.Content), nil
}

func (r *Reflector) recordReflectCall(ctx context.Context, cfg ReflectorConfig, model, lane, stream string, isLocal bool, httpStatus int, durMS int64, usage *curatorUsage, err error) {
	if r == nil || r.store == nil {
		return
	}
	status := "ok"
	var errText string
	if err != nil {
		status = telemetry.ClassifyErrorStatus(ctx, err)
		errText = err.Error()
	}
	rec := telemetry.InferenceCall{
		Source:     "memory",
		CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Lane:       lane,
		Module:     "memory_reflector",
		Stream:     stream,
		CallKind:   "complete_text",
		Provider:   telemetry.InferProviderName(cfg.BaseURL, isLocal, cfg.Provider),
		Model:      model,
		IsLocal:    isLocal,
		Status:     status,
		HTTPStatus: httpStatus,
		ErrorText:  errText,
		DurationMS: durMS,
	}
	if usage != nil {
		rec.PromptTokens = usage.PromptTokens
		rec.CompletionTokens = usage.CompletionTokens
		rec.CostUSD = usage.effectiveCost()
		if usage.PromptTokensDetails != nil {
			rec.CachedTokens = usage.PromptTokensDetails.CachedTokens
		}
		if usage.CompletionTokensDetails != nil {
			rec.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
		}
	}
	_ = r.store.RecordInferenceCall(rec)
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

func (r *Reflector) probeLLM(ctx context.Context, cfg ReflectorConfig) error {
	_, err := r.callChatJSON(ctx, cfg, cfg.Model, "probe", "memory_reflector.test",
		`Return JSON {"ok": true}.`, `Health check.`, 32)
	return err
}

func (r *Reflector) callObserverLLM(ctx context.Context, cfg ReflectorConfig, scope, transcript string) ([]observedBullet, error) {
	sys := `You are the Fleet Memory Observer (Mastra Observational Memory style).
Distill the raw conversation/tool transcript into 1-6 concise, dated observations as JSON:
{"observations":[{"priority":"high|med|low","referenced_at":"optional YYYY-MM-DD","body":"concrete observation"}]}.
Capture decisions, constraints, preferences, commitments, errors fixed, and state changes.
Drop verbose tool dumps, greetings, and ephemeral chatter.`
	user := fmt.Sprintf("Scope: %s\nToday (UTC): %s\n\nTranscript:\n%s",
		scope, time.Now().UTC().Format("2006-01-02"), TruncateRunes(transcript, 14000))
	raw, err := r.callChatJSON(ctx, cfg, cmp.Or(cfg.ObserverModel, cfg.Model), "background", "memory_reflector.observe", sys, user, 1024)
	if err != nil {
		return nil, err
	}
	var out struct {
		Observations []observedBullet `json:"observations"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out.Observations, nil
}

func (r *Reflector) callReflectorLLM(ctx context.Context, cfg ReflectorConfig, scope string, obs []Observation, existing []Item) (reflectPlan, error) {
	sys := `You are the Fleet Memory Reflector. Consolidate unreflected observations into durable typed graph nodes and edges.
Return strict JSON:
{
  "nodes": [
    {
      "scope": "global|assistant|repo:<name>|channel:<id>|device:<name>",
      "key": "short-kebab-slug",
      "kind": "preference|constraint|decision|procedure|project|commitment|person",
      "valid_until": "optional RFC3339 for time-boxed commitments",
      "summary": "<=180 chars one-line summary",
      "body": "concise durable knowledge",
      "reason": "why created/updated",
      "links": [{"rel":"supersedes|overrides|derived_from|requires|supports|contradicts|references|part_of","target_scope":"optional","target_key":"slug","reason":"short"}]
    }
  ],
  "supersede": [{"new_scope":"","new_key":"","old_scope":"","old_key":"","reason":""}],
  "wiki_candidates": [{"slug":"short-slug","title":"Title","section":"concepts|comparisons|entities","summary":"when 5+ rich facts warrant a wiki page"}]
}
Update existing keys instead of creating duplicates. Promote standing cross-project preferences/constraints to scope "global". Never store trivial one-off chatter.`

	var b strings.Builder
	fmt.Fprintf(&b, "Target scope: %s\n\nExisting memories:\n", scope)
	for _, it := range existing {
		pinTag := ""
		if it.Pinned {
			pinTag = " [PINNED]"
		}
		fmt.Fprintf(&b, "- %s/%s (%s, %s%s): %s\n", it.Scope, it.Key, it.Kind, it.Status, pinTag, it.Summary)
	}
	b.WriteString("\nUnreflected observations:\n")
	for _, o := range obs {
		fmt.Fprintf(&b, "- [%s %s %s/%s] %s\n", o.ObservedAt, o.Priority, o.SourceKind, o.SourceID, o.Body)
	}
	raw, err := r.callChatJSON(ctx, cfg, cfg.Model, "background", "memory_reflector.reflect", sys, b.String(), 2048)
	if err != nil {
		return reflectPlan{}, err
	}
	var plan reflectPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return reflectPlan{}, fmt.Errorf("parse reflector plan: %w", err)
	}
	return plan, nil
}
