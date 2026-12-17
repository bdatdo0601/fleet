package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func isOpenRouterConfig(cfg CuratorConfig) bool {
	return cfg.Provider == "openrouter" || strings.Contains(strings.ToLower(cfg.BaseURL), "openrouter.ai")
}

func isOllamaConfig(cfg CuratorConfig) bool {
	return cfg.Provider == "ollama" || strings.Contains(strings.ToLower(cfg.BaseURL), ":11434")
}

func buildChatPayload(cfg CuratorConfig, messages []map[string]string, responseFormat any, maxTokens int) map[string]any {
	payload := map[string]any{
		"model":       cfg.Model,
		"messages":    messages,
		"temperature": 0,
	}
	if maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	}
	if responseFormat != nil {
		payload["response_format"] = responseFormat
	}
	if isOpenRouterConfig(cfg) {
		payload["usage"] = map[string]any{"include": true}
		prov := map[string]any{
			"data_collection": cmp.Or(cfg.DataCollection, "deny"),
		}
		if _, isSchema := responseFormat.(map[string]any)["json_schema"]; isSchema {
			prov["require_parameters"] = true
		}
		if cfg.ZDR {
			prov["zdr"] = true
		}
		payload["provider"] = prov
	}
	if isOllamaConfig(cfg) {
		// Disable extended thinking on local reasoning models (e.g. qwen3:8b) so
		// structured JSON curation decisions don't burn thousands of reasoning tokens
		// and exceed the HTTP timeout. Models that reject reasoning_effort are retried
		// without it in doChatRequest.
		payload["reasoning_effort"] = "none"
		if cfg.KeepAlive != "" {
			payload["keep_alive"] = cfg.KeepAlive
		}
		if cfg.NumCtx > 0 {
			payload["options"] = map[string]any{"num_ctx": cfg.NumCtx}
		}
	}
	return payload
}

const decisionMaxTokens = 4096

type chatResult struct {
	content      string
	finishReason string
	status       int
	rawBody      string
}

func (c *Curator) doChatRequest(ctx context.Context, cfg CuratorConfig, payload map[string]any) (chatResult, error) {
	res, err := c.doChatRequestOnce(ctx, cfg, payload)
	if err != nil && res.status == 400 {
		if _, hasReasoning := payload["reasoning_effort"]; hasReasoning {
			low := strings.ToLower(res.rawBody)
			if strings.Contains(low, "thinking") || strings.Contains(low, "reasoning") {
				retryPayload := maps.Clone(payload)
				delete(retryPayload, "reasoning_effort")
				retryCtx := ctx
				if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
					meta.IsFallback = true
					retryCtx = telemetry.WithInferenceMeta(ctx, meta)
				}
				return c.doChatRequestOnce(retryCtx, cfg, retryPayload)
			}
		}
	}
	return res, err
}

func (c *Curator) recordCuratorCall(ctx context.Context, cfg CuratorConfig, started time.Time, statusCode int, finishReason string, usage *curatorUsage, upstreamProv string, err error) {
	if c == nil || c.store == nil {
		return
	}
	isLocal := isOllamaConfig(cfg)
	rec := telemetry.InferenceCall{
		Source:           "memory",
		CreatedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		Lane:             "background",
		Module:           "memory_curator",
		Stream:           "memory_curator.curate",
		CallKind:         "complete_text",
		Provider:         telemetry.InferProviderName(cfg.BaseURL, isLocal, cfg.Provider),
		UpstreamProvider: strings.TrimSpace(upstreamProv),
		Model:            cfg.Model,
		IsLocal:          isLocal,
		Status:           "ok",
		HTTPStatus:       statusCode,
		FinishReason:     finishReason,
		DurationMS:       time.Since(started).Milliseconds(),
	}
	if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
		if meta.Lane != "" {
			rec.Lane = meta.Lane
		}
		if meta.Module != "" {
			rec.Module = meta.Module
		}
		if meta.Stream != "" {
			rec.Stream = meta.Stream
		}
		rec.IsFallback = meta.IsFallback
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
	if err != nil {
		rec.Status = telemetry.ClassifyErrorStatus(ctx, err)
		rec.ErrorText = err.Error()
	}
	_ = c.store.RecordInferenceCall(rec)
}

func (c *Curator) doChatRequestOnce(ctx context.Context, cfg CuratorConfig, payload map[string]any) (chatResult, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return chatResult{}, err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return chatResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	if isOpenRouterConfig(cfg) {
		req.Header.Set("HTTP-Referer", "https://github.com/bdatdo0601/fleet")
		req.Header.Set("X-Title", "fleet-memory-curator")
	}

	started := time.Now()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.recordCuratorCall(ctx, cfg, started, 0, "", nil, "", err)
		return chatResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		c.recordCuratorCall(ctx, cfg, started, resp.StatusCode, "", nil, "", err)
		return chatResult{status: resp.StatusCode}, err
	}
	raw := string(respBytes)
	if resp.StatusCode >= 400 {
		callErr := fmt.Errorf("curator HTTP %d: %s", resp.StatusCode, TruncateRunes(strings.TrimSpace(raw), 240))
		c.recordCuratorCall(ctx, cfg, started, resp.StatusCode, "", nil, "", callErr)
		return chatResult{status: resp.StatusCode, rawBody: raw}, callErr
	}

	var parsed struct {
		Provider string        `json:"provider"`
		Usage    *curatorUsage `json:"usage"`
		Choices  []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		decErr := fmt.Errorf("decode curator response: %w", err)
		c.recordCuratorCall(ctx, cfg, started, resp.StatusCode, "", nil, "", decErr)
		return chatResult{status: resp.StatusCode, rawBody: raw}, decErr
	}
	if len(parsed.Choices) == 0 {
		noChoicesErr := errors.New("curator returned no choices")
		c.recordCuratorCall(ctx, cfg, started, resp.StatusCode, "", parsed.Usage, parsed.Provider, noChoicesErr)
		return chatResult{status: resp.StatusCode, rawBody: raw}, noChoicesErr
	}
	c.recordCuratorCall(ctx, cfg, started, resp.StatusCode, parsed.Choices[0].FinishReason, parsed.Usage, parsed.Provider, nil)
	return chatResult{
		content:      parsed.Choices[0].Message.Content,
		finishReason: parsed.Choices[0].FinishReason,
		status:       resp.StatusCode,
		rawBody:      raw,
	}, nil
}

// TestConnection verifies credentials, endpoint reachability, and model JSON support.
func (c *Curator) TestConnection(ctx context.Context, cfg CuratorConfig) error {
	tCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "probe",
		Module: "memory_curator",
		Stream: "memory_curator.test",
	})
	msgs := []map[string]string{
		{"role": "system", "content": "Return valid json only."},
		{"role": "user", "content": `Reply with valid json: {"ok":true}`},
	}
	payload := buildChatPayload(cfg, msgs, map[string]any{"type": "json_object"}, 128)
	res, err := c.doChatRequest(tCtx, cfg, payload)
	if err != nil && (res.status == 400 || res.status == 404) && strings.Contains(strings.ToLower(res.rawBody), "response_format") {
		payloadNoRF := buildChatPayload(cfg, msgs, nil, 128)
		fbCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
			Lane:       "probe",
			Module:     "memory_curator",
			Stream:     "memory_curator.test",
			IsFallback: true,
		})
		_, err = c.doChatRequest(fbCtx, cfg, payloadNoRF)
	}
	if err != nil {
		return newMemoryErr("curator preflight failed: "+err.Error(), 400)
	}
	return nil
}

func stripCodeFences(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

func (c *Curator) requestDecision(ctx context.Context, cfg CuratorConfig, msgs []map[string]string) (chatResult, error) {
	payload := buildChatPayload(cfg, msgs, decisionJSONSchema, decisionMaxTokens)
	res, err := c.doChatRequest(ctx, cfg, payload)
	if err != nil && (res.status == 400 || res.status == 404) {
		low := strings.ToLower(res.rawBody)
		if strings.Contains(low, "response_format") || strings.Contains(low, "json_schema") || strings.Contains(low, "provider") || strings.Contains(low, "parameters") {
			fallbackPayload := buildChatPayload(cfg, msgs, map[string]any{"type": "json_object"}, decisionMaxTokens)
			fbCtx := ctx
			if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
				meta.IsFallback = true
				fbCtx = telemetry.WithInferenceMeta(ctx, meta)
			}
			return c.doChatRequest(fbCtx, cfg, fallbackPayload)
		}
	}
	return res, err
}

func (c *Curator) callDecisionLLM(ctx context.Context, cfg CuratorConfig, prompt string) (CuratorDecision, error) {
	sys := `You curate a fleet-wide engineering memory store shared by multiple coding agents.
Decide how to handle the CANDIDATE memory relative to EXISTING matches and STANDING global rules:
- "archive": ONLY if candidate is clearly ephemeral task progress, branch scratch, or zero reusable value. Never archive durable technical project/reference notes.
- "merge": candidate duplicates or extends an existing memory in the SAME scope -> set target_key to that existing key and merge all nuances into summary and body.
- "supersede": candidate directly replaces/contradicts an obsolete memory in the SAME scope -> set target_key to that obsolete key.
- "promote_global": candidate is non-global preference/feedback expressing a cross-repo workflow rule -> set scope="global", tier="always", target_key=short slug, summary, body.
- "update": keep in current scope, optionally refining concise summary (<=200 chars) or kind/tier; preserve detailed body for project/reference notes.
- "keep": already clean as-is.
For "keep", "archive", or "update" when the existing body does not need rewriting, set "body": "" (the server preserves the existing body). Keep "body" concise when actually rewriting, merging, or generalizing for "promote_global".
Return valid JSON matching the schema.`

	msgs := []map[string]string{
		{"role": "system", "content": sys},
		{"role": "user", "content": prompt},
	}
	cCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "memory_curator",
		Stream: "memory_curator.curate",
	})
	res, err := c.requestDecision(cCtx, cfg, msgs)
	if err == nil && (res.finishReason == "length" || strings.TrimSpace(res.content) == "") {
		msgs = append(msgs, map[string]string{
			"role":    "user",
			"content": `Previous output hit length limit; return compact valid JSON with body="" unless rewriting.`,
		})
		fbCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
			Lane:       "background",
			Module:     "memory_curator",
			Stream:     "memory_curator.curate",
			IsFallback: true,
		})
		res, err = c.requestDecision(fbCtx, cfg, msgs)
	}
	if err != nil {
		return CuratorDecision{}, err
	}
	if strings.TrimSpace(res.content) == "" {
		return CuratorDecision{}, fmt.Errorf("curator returned empty response (finish_reason=%s)", cmp.Or(res.finishReason, "unknown"))
	}

	var dec CuratorDecision
	cleaned := stripCodeFences(res.content)
	if err := json.Unmarshal([]byte(cleaned), &dec); err != nil {
		return CuratorDecision{}, fmt.Errorf("parse curator json (finish_reason=%s): %w", cmp.Or(res.finishReason, "unknown"), err)
	}
	dec.Action = cmp.Or(strings.ToLower(strings.TrimSpace(dec.Action)), "keep")
	return dec, nil
}

func (c *Curator) buildCandidatePrompt(cand Item) (string, error) {
	seen := map[int64]bool{cand.ID: true}
	var related []Item

	if cand.Summary != "" || cand.Key != "" {
		matches, err := c.store.Search(SearchFilter{
			Query: cand.Key + " " + cand.Summary,
			Scope: cand.Scope,
			Limit: 6,
		})
		if err != nil {
			return "", err
		}
		for _, m := range matches {
			if !seen[m.ID] && len(related) < 5 {
				seen[m.ID] = true
				related = append(related, m)
			}
		}
	}
	if cand.Scope != "global" && len(related) < 5 {
		gMatches, err := c.store.Search(SearchFilter{
			Query: cand.Key + " " + cand.Summary,
			Scope: "global",
			Limit: 3,
		})
		if err == nil {
			for _, m := range gMatches {
				if !seen[m.ID] && len(related) < 5 {
					seen[m.ID] = true
					related = append(related, m)
				}
			}
		}
	}
	alwaysList, _ := c.store.List(SearchFilter{Tier: "always", Limit: 15})

	var b strings.Builder
	fmt.Fprintf(&b, "CANDIDATE:\nscope: %s\nkey: %s\nkind: %s\ntier: %s\nsummary: %s\nbody:\n%s\n",
		cand.Scope, cand.Key, cand.Kind, cand.Tier, cand.Summary, TruncateRunes(cand.Body, 4000))

	if len(related) > 0 {
		b.WriteString("\nSIMILAR EXISTING MEMORIES:\n")
		for _, r := range related {
			fmt.Fprintf(&b, "- %s/%s (%s, %s, source=%s): %s\n  body: %s\n",
				r.Scope, r.Key, r.Kind, r.Tier, r.Source, r.Summary, TruncateRunes(r.Body, 500))
		}
	}
	if len(alwaysList) > 0 {
		b.WriteString("\nSTANDING ALWAYS MEMORIES:\n")
		for _, a := range alwaysList {
			if a.ID == cand.ID {
				continue
			}
			fmt.Fprintf(&b, "- %s/%s: %s\n", a.Scope, a.Key, a.Summary)
		}
	}
	return b.String(), nil
}
