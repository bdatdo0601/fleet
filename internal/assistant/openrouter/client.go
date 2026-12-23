package openrouter

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// Client calls OpenRouter and local OpenAI-compatible chat/decision endpoints with retries and telemetry.
type Client struct {
	HTTP           *http.Client
	StreamHTTP     *http.Client
	AcquireLocal   func(context.Context) (func(), error)
	OnCall         func(telemetry.InferenceCall)
	MaxHTTPRetries int
	RetryBaseDelay time.Duration
	RetryMaxDelay  time.Duration
	SSEIdleTimeout time.Duration
}

// NewClient constructs a Client with default timeouts and retry settings.
func NewClient() *Client {
	streamTransport := &http.Transport{
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &Client{
		HTTP:           &http.Client{Timeout: 120 * time.Second},
		StreamHTTP:     &http.Client{Transport: streamTransport},
		MaxHTTPRetries: 3,
		RetryBaseDelay: 250 * time.Millisecond,
		RetryMaxDelay:  3 * time.Second,
		SSEIdleTimeout: 45 * time.Second,
	}
}

func (c *Client) emitCall(rec telemetry.InferenceCall) {
	if c != nil && c.OnCall != nil {
		c.OnCall(rec)
	}
}

func buildCallBase(ctx context.Context, callKind, provider, model string, isLocal bool, defLane, defModule, defStream string) telemetry.InferenceCall {
	rec := telemetry.InferenceCall{
		Source:    "assistant",
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Lane:      defLane,
		Module:    defModule,
		Stream:    defStream,
		CallKind:  callKind,
		Provider:  provider,
		Model:     model,
		IsLocal:   isLocal,
		Status:    "ok",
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
		rec.ChannelID = meta.ChannelID
		rec.TopicID = meta.TopicID
		rec.RoundNum = meta.RoundNum
		rec.IsFallback = meta.IsFallback
	}
	return rec
}

// IsRetryableHTTPStatus reports whether an HTTP response status code should be retried with backoff.
func IsRetryableHTTPStatus(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || (statusCode >= 500 && statusCode <= 599)
}

// RetryDelayForAttempt computes the backoff delay for attempt, honoring Retry-After when present.
func (c *Client) RetryDelayForAttempt(attempt int, resp *http.Response) time.Duration {
	base := 250 * time.Millisecond
	maxDelay := 3 * time.Second
	if c != nil {
		if c.RetryBaseDelay > 0 {
			base = c.RetryBaseDelay
		}
		if c.RetryMaxDelay > 0 {
			maxDelay = c.RetryMaxDelay
		}
	}
	if resp != nil {
		if raw := strings.TrimSpace(resp.Header.Get("Retry-After")); raw != "" {
			if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
				d := min(time.Duration(secs)*time.Second, maxDelay)
				return d
			}
		}
	}
	backoff := min(base<<min(attempt, 6), maxDelay)
	half := backoff / 2
	if half <= 0 {
		return backoff
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) doHTTPWithRetry(
	ctx context.Context,
	httpCli *http.Client,
	makeReq func() (*http.Request, error),
) (*http.Response, error) {
	retries := 3
	if c != nil && c.MaxHTTPRetries > 0 {
		retries = c.MaxHTTPRetries
	}
	if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok && meta.Stream == "topics.title_refine" {
		retries = 0
	}
	for attempt := 0; ; attempt++ {
		req, err := makeReq()
		if err != nil {
			return nil, err
		}
		resp, err := httpCli.Do(req)
		if err != nil {
			return nil, err
		}
		if !IsRetryableHTTPStatus(resp.StatusCode) || attempt >= retries {
			return resp, nil
		}
		delay := c.RetryDelayForAttempt(attempt, resp)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		if sErr := sleepWithContext(ctx, delay); sErr != nil {
			return nil, sErr
		}
	}
}

func applyOpenRouterHeaders(req *http.Request, apiKey string, isLocal bool) {
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if !isLocal {
		req.Header.Set("HTTP-Referer", "https://github.com/bdatdo0601/fleet")
		req.Header.Set("X-Title", "fleet-assistant")
	}
}

func normalizeLocalConfig(l LocalLLMConfig) LocalLLMConfig {
	l.BaseURL = strings.TrimRight(cmp.Or(strings.TrimSpace(l.BaseURL), defaultLocalLLMURL), "/")
	l.Model = cmp.Or(strings.TrimSpace(l.Model), defaultLocalLLMModel)
	l.KeepAlive = cmp.Or(strings.TrimSpace(l.KeepAlive), defaultLocalLLMKeepAlive)
	if l.NumCtx <= 0 {
		l.NumCtx = defaultLocalLLMNumCtx
	} else {
		l.NumCtx = min(max(l.NumCtx, 2048), 65536)
	}
	return l
}

// ResolveLLMTarget resolves the endpoint URL, bearer key, effective model slug, and local flag for model.
func ResolveLLMTarget(cfg Config, model string) (baseURL, apiKey, effModel string, isLocal bool, err error) {
	trimmed := strings.TrimSpace(model)
	if len(trimmed) >= 6 && strings.EqualFold(trimmed[:6], "local/") {
		if !cfg.LocalLLM.Enabled {
			return "", "", "", true, newErr("local LLM is disabled; enable local_llm in Assistant Settings", http.StatusBadRequest)
		}
		localCfg := normalizeLocalConfig(cfg.LocalLLM)
		suffix := strings.TrimSpace(trimmed[6:])
		if suffix == "" || strings.EqualFold(suffix, "default") {
			suffix = localCfg.Model
		}
		if suffix == "" {
			return "", "", "", true, newErr("local_llm.model is not configured", http.StatusBadRequest)
		}
		return localCfg.BaseURL, "", suffix, true, nil
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return "", "", "", false, newErr("assistant API key is not configured", http.StatusBadRequest)
	}
	return cfg.BaseURL, cfg.APIKey, cmp.Or(trimmed, strings.TrimSpace(cfg.DefaultChatModel)), false, nil
}

// FlattenPromptParts converts structured PromptPart/ContentPart slices into plain strings for local models.
func FlattenPromptParts(msgs []ChatMessage) []ChatMessage {
	out := make([]ChatMessage, len(msgs))
	for i, m := range msgs {
		out[i] = m
		switch parts := m.Content.(type) {
		case []PromptPart:
			var b strings.Builder
			for _, p := range parts {
				if p.Text == "" {
					continue
				}
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				b.WriteString(p.Text)
			}
			out[i].Content = b.String()
		case []ContentPart:
			var b strings.Builder
			imageCount := 0
			for _, p := range parts {
				if p.Type == "image_url" || p.ImageURL != nil {
					imageCount++
					continue
				}
				if p.Text == "" {
					continue
				}
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				b.WriteString(p.Text)
			}
			if imageCount > 0 && b.Len() == 0 {
				b.WriteString("[image omitted for local model]")
			}
			out[i].Content = b.String()
		}
	}
	return out
}

func isLocalQwen3Model(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "qwen3")
}

func isDefaultOnReasoningModel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(low, "meta/muse-") || strings.HasPrefix(low, "thinkingmachines/inkling-") || strings.HasPrefix(low, "deepseek/")
}

// isDisableableAdaptiveThinkingModel reports models that run adaptive thinking by default
// but still accept thinking disabled. Claude Haiku 5.5 thinks unless told otherwise, and
// its thinking tokens count against max_tokens, so short non-streaming completions can
// spend the whole budget on reasoning and return empty content (finish_reason=length).
func isDisableableAdaptiveThinkingModel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(low, "anthropic/claude-haiku-5.5")
}

// completeTextReasoning returns the OpenRouter reasoning setting for a non-streaming
// completion, or nil to leave the provider default in place.
func completeTextReasoning(model string, maxTokens int, effortOverride string) map[string]any {
	if effortOverride != "" {
		return map[string]any{"effort": effortOverride}
	}
	switch {
	case isDefaultOnReasoningModel(model):
		effort := "low"
		if maxTokens > 0 && maxTokens < 1024 {
			effort = "minimal"
		}
		return map[string]any{"effort": effort}
	case isDisableableAdaptiveThinkingModel(model):
		return map[string]any{"enabled": false}
	default:
		return nil
	}
}

func hasNonEmptyReasoningDetails(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("[]")) && !bytes.Equal(trimmed, []byte("{}"))
}

func isOpenRouterURL(targetBaseURL string) bool {
	return strings.Contains(strings.ToLower(targetBaseURL), "openrouter.ai")
}

func supportsTopLevelCacheControl(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(low, "anthropic/") || strings.Contains(low, "claude")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// SessionID derives a bounded OpenRouter session_id from InferenceMeta in ctx.
func SessionID(ctx context.Context) string {
	meta, ok := telemetry.InferenceMetaFromContext(ctx)
	if !ok {
		return ""
	}
	ch := strings.TrimSpace(meta.ChannelID)
	top := strings.TrimSpace(meta.TopicID)
	var id string
	switch {
	case ch != "" && top != "":
		id = "fleet:" + ch + ":" + top
	case ch != "":
		id = "fleet:" + ch
	case top != "":
		id = "fleet:topic:" + top
	default:
		return ""
	}
	return truncateUTF8Bytes(id, 256)
}

// ApplySessionID attaches session_id to OpenRouter request payloads when non-empty and non-local.
func ApplySessionID(body map[string]any, targetBaseURL string, isLocal bool, sessionID string) {
	if isLocal || !isOpenRouterURL(targetBaseURL) || sessionID == "" {
		return
	}
	body["session_id"] = sessionID
}

// BuildChatRequestBody constructs the /chat/completions JSON payload for OpenRouter or local models.
func BuildChatRequestBody(cfg Config, targetBaseURL, model string, msgs []ChatMessage, tools []ToolSpec, stream bool, maxTokens int, isLocal bool) map[string]any {
	sendMsgs := msgs
	if isLocal {
		sendMsgs = FlattenPromptParts(msgs)
	}
	body := map[string]any{
		"model":    model,
		"messages": sendMsgs,
		"stream":   stream,
	}
	if maxTokens > 0 {
		body["max_tokens"] = maxTokens
	}
	if len(tools) > 0 {
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if isLocal {
		if !stream && isLocalQwen3Model(model) {
			body["think"] = false
		}
		if strings.Contains(strings.ToLower(targetBaseURL), ":11434") {
			localCfg := normalizeLocalConfig(cfg.LocalLLM)
			if localCfg.KeepAlive != "" {
				body["keep_alive"] = localCfg.KeepAlive
			}
			if localCfg.NumCtx > 0 {
				body["options"] = map[string]any{"num_ctx": localCfg.NumCtx}
			}
		}
		return body
	}
	if isOpenRouterURL(targetBaseURL) {
		body["usage"] = map[string]any{"include": true}
		prov := map[string]any{}
		if cfg.ZDR {
			prov["zdr"] = true
		}
		if cfg.DataCollection != "" {
			prov["data_collection"] = cfg.DataCollection
		}
		if len(prov) > 0 {
			body["provider"] = prov
		}
		if !stream {
			if reasoning := completeTextReasoning(model, maxTokens, cfg.ReasoningEffort); reasoning != nil {
				body["reasoning"] = reasoning
			}
		}
		if stream && supportsTopLevelCacheControl(model) {
			body["cache_control"] = map[string]any{"type": "ephemeral"}
		}
	}
	return body
}

type emptyContentError struct {
	model            string
	finishReason     string
	hasReasoning     bool
	completionTokens int
	reasoningTokens  int
}

func (e *emptyContentError) Error() string {
	return fmt.Sprintf(
		"LLM %s returned empty content (finish_reason=%q, reasoning_present=%v, reasoning_tokens=%d, completion_tokens=%d)",
		e.model, e.finishReason, e.hasReasoning, e.reasoningTokens, e.completionTokens,
	)
}

type truncatedContentError struct {
	model            string
	finishReason     string
	completionTokens int
	reasoningTokens  int
}

func (e *truncatedContentError) Error() string {
	return fmt.Sprintf(
		"LLM %s returned truncated content (finish_reason=%q, reasoning_tokens=%d, completion_tokens=%d)",
		e.model, e.finishReason, e.reasoningTokens, e.completionTokens,
	)
}

func lengthRetryCapForTarget(cfg Config, isLocal bool) int {
	capTokens := MaxCompleteTextLengthRetryCap
	if isLocal {
		if numCtx := normalizeLocalConfig(cfg.LocalLLM).NumCtx; numCtx > 0 && numCtx < capTokens {
			capTokens = numCtx
		}
	}
	return capTokens
}

func shouldRetryLengthTruncation(ctx context.Context, err error, maxTokens, retryCap int) bool {
	if err == nil || maxTokens <= 0 || maxTokens >= retryCap || ctx.Err() != nil {
		return false
	}
	var emptyErr *emptyContentError
	if errors.As(err, &emptyErr) && emptyErr.finishReason == "length" {
		return true
	}
	var truncErr *truncatedContentError
	return errors.As(err, &truncErr) && truncErr.finishReason == "length"
}

// CompleteText performs a non-streaming completion for background memory extraction, compaction, or connectivity checks.
func (c *Client) CompleteText(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return c.completeText(ctx, cfg, model, sysPrompt, userPrompt, maxTokens, false, nil)
}

// CompleteTextStrict performs a non-streaming completion and rejects length-truncated outputs as errors.
func (c *Client) CompleteTextStrict(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return c.completeText(ctx, cfg, model, sysPrompt, userPrompt, maxTokens, true, nil)
}

// CompleteTextJSON requests a JSON object and rejects truncated output.
func (c *Client) CompleteTextJSON(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return c.completeText(ctx, cfg, model, sysPrompt, userPrompt, maxTokens, true, map[string]any{"type": "json_object"})
}

// CompleteTextJSONSchema performs a non-streaming strict completion using OpenAI/OpenRouter json_schema response_format, stripping and retrying on 400 rejection.
func (c *Client) CompleteTextJSONSchema(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int, schemaName string, jsonSchema map[string]any) (string, error) {
	var rf map[string]any
	if len(jsonSchema) > 0 {
		rf = map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   strings.TrimSpace(schemaName),
				"strict": false,
				"schema": jsonSchema,
			},
		}
	}
	return c.completeText(ctx, cfg, model, sysPrompt, userPrompt, maxTokens, true, rf)
}

func (c *Client) completeText(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int, rejectTruncated bool, responseFormat map[string]any) (string, error) {
	if maxTokens > 0 && maxTokens < MinCompleteTextMaxTokens {
		maxTokens = MinCompleteTextMaxTokens
	}
	baseURL, apiKey, effModel, isLocal, err := ResolveLLMTarget(cfg, model)
	if err != nil {
		return "", err
	}
	if isLocal && c.AcquireLocal != nil {
		release, acqErr := c.AcquireLocal(ctx)
		if acqErr != nil {
			return "", acqErr
		}
		defer release()
	}
	msgs := []ChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}
	payload := BuildChatRequestBody(cfg, baseURL, effModel, msgs, nil, false, maxTokens, isLocal)
	if len(responseFormat) > 0 {
		payload["response_format"] = responseFormat
	}
	content, httpStatus, rawErrBody, err := c.completeTextOnce(ctx, baseURL, apiKey, effModel, isLocal, payload, rejectTruncated)
	content, payload, err = c.retryCompleteText4xx(ctx, baseURL, apiKey, effModel, isLocal, payload, rejectTruncated, content, httpStatus, rawErrBody, err)
	retryCap := lengthRetryCapForTarget(cfg, isLocal)
	if shouldRetryLengthTruncation(ctx, err, maxTokens, retryCap) {
		retryPayload := maps.Clone(payload)
		retryPayload["max_tokens"] = min(max(maxTokens*2, 1024), retryCap)
		retryCtx := ctx
		if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
			meta.IsFallback = true
			retryCtx = telemetry.WithInferenceMeta(ctx, meta)
		}
		content, _, _, err = c.completeTextOnce(retryCtx, baseURL, apiKey, effModel, isLocal, retryPayload, rejectTruncated)
	}
	return content, err
}

func (c *Client) retryCompleteText4xx(
	ctx context.Context,
	baseURL, apiKey, effModel string,
	isLocal bool,
	payload map[string]any,
	rejectTruncated bool,
	content string,
	httpStatus int,
	rawErrBody string,
	err error,
) (string, map[string]any, error) {
	if err != nil && (httpStatus == http.StatusBadRequest || httpStatus == http.StatusUnprocessableEntity) && payload["response_format"] != nil {
		lowerErr := strings.ToLower(rawErrBody)
		if strings.Contains(lowerErr, "response_format") || strings.Contains(lowerErr, "json_schema") || strings.Contains(lowerErr, "structured") || strings.Contains(lowerErr, "unsupported") {
			retryPayload := maps.Clone(payload)
			delete(retryPayload, "response_format")
			payload = retryPayload
			retryCtx := ctx
			if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
				meta.IsFallback = true
				retryCtx = telemetry.WithInferenceMeta(ctx, meta)
			}
			content, httpStatus, rawErrBody, err = c.completeTextOnce(retryCtx, baseURL, apiKey, effModel, isLocal, retryPayload, rejectTruncated)
		}
	}
	for _, rejectKey := range []string{"reasoning", "think"} {
		if err != nil && httpStatus == http.StatusBadRequest && payload[rejectKey] != nil && strings.Contains(strings.ToLower(rawErrBody), rejectKey) {
			retryPayload := maps.Clone(payload)
			delete(retryPayload, rejectKey)
			payload = retryPayload
			retryCtx := ctx
			if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
				meta.IsFallback = true
				retryCtx = telemetry.WithInferenceMeta(ctx, meta)
			}
			content, httpStatus, rawErrBody, err = c.completeTextOnce(retryCtx, baseURL, apiKey, effModel, isLocal, retryPayload, rejectTruncated)
		}
	}
	return content, payload, err
}

func (c *Client) completeTextOnce(ctx context.Context, baseURL, apiKey, effModel string, isLocal bool, payload map[string]any, rejectTruncated bool) (string, int, string, error) {
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", 0, "", err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"
	httpCli := c.StreamHTTP
	if httpCli == nil {
		httpCli = c.HTTP
	}
	rec := buildCallBase(ctx, "complete_text", telemetry.InferProviderName(baseURL, isLocal, ""), effModel, isLocal, "background", "assistant", "assistant.complete_text")
	started := time.Now()
	resp, err := c.doHTTPWithRetry(ctx, httpCli, func() (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if reqErr != nil {
			return nil, reqErr
		}
		applyOpenRouterHeaders(req, apiKey, isLocal)
		return req, nil
	})
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(ctx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return "", 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	rec.HTTPStatus = resp.StatusCode

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(ctx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return "", resp.StatusCode, "", err
	}
	if resp.StatusCode >= 400 {
		rawErr := strings.TrimSpace(string(respBytes))
		callErr := fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, rawErr)
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = "error"
		rec.ErrorText = callErr.Error()
		c.emitCall(rec)
		return "", resp.StatusCode, rawErr, callErr
	}
	rec.DurationMS = time.Since(started).Milliseconds()
	var content string
	if rejectTruncated {
		content, err = parseCompleteTextResponse(respBytes, effModel, &rec, true)
	} else {
		content, err = ParseCompleteTextResponse(respBytes, effModel, &rec)
	}
	if err != nil {
		rec.Status = "error"
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return "", resp.StatusCode, "", err
	}
	c.emitCall(rec)
	return content, resp.StatusCode, "", nil
}

// ParseCompleteTextResponse extracts text content and usage/provider telemetry from a non-streaming response.
func ParseCompleteTextResponse(respBytes []byte, effModel string, rec *telemetry.InferenceCall) (string, error) {
	return parseCompleteTextResponse(respBytes, effModel, rec, false)
}

func parseCompleteTextResponse(respBytes []byte, effModel string, rec *telemetry.InferenceCall, rejectTruncated bool) (string, error) {
	var parsed struct {
		Provider string `json:"provider"`
		Choices  []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string          `json:"content"`
				Reasoning        string          `json:"reasoning"`
				ReasoningContent string          `json:"reasoning_content"`
				ReasoningDetails json.RawMessage `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int     `json:"prompt_tokens"`
			CompletionTokens int     `json:"completion_tokens"`
			Cost             float64 `json:"cost"`
			CostDetails      *struct {
				UpstreamInferenceCost float64 `json:"upstream_inference_cost"`
			} `json:"cost_details"`
			PromptTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", err
	}
	rec.UpstreamProvider = strings.TrimSpace(parsed.Provider)
	if parsed.Usage != nil {
		rec.PromptTokens = parsed.Usage.PromptTokens
		rec.CompletionTokens = parsed.Usage.CompletionTokens
		rec.CostUSD = parsed.Usage.Cost
		if rec.CostUSD <= 0 && parsed.Usage.CostDetails != nil && parsed.Usage.CostDetails.UpstreamInferenceCost > 0 {
			rec.CostUSD = parsed.Usage.CostDetails.UpstreamInferenceCost
		}
		if parsed.Usage.PromptTokensDetails != nil {
			rec.CachedTokens = parsed.Usage.PromptTokensDetails.CachedTokens
		}
		if parsed.Usage.CompletionTokensDetails != nil {
			rec.ReasoningTokens = parsed.Usage.CompletionTokensDetails.ReasoningTokens
		}
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("LLM returned no choices")
	}
	choice := parsed.Choices[0]
	rec.FinishReason = choice.FinishReason
	hasReasoning := strings.TrimSpace(choice.Message.Reasoning) != "" ||
		strings.TrimSpace(choice.Message.ReasoningContent) != "" ||
		hasNonEmptyReasoningDetails(choice.Message.ReasoningDetails) ||
		rec.ReasoningTokens > 0
	if strings.TrimSpace(choice.Message.Content) == "" && (choice.FinishReason != "" || hasReasoning) {
		return "", &emptyContentError{
			model:            effModel,
			finishReason:     choice.FinishReason,
			hasReasoning:     hasReasoning,
			completionTokens: rec.CompletionTokens,
			reasoningTokens:  rec.ReasoningTokens,
		}
	}
	if rejectTruncated && choice.FinishReason == "length" {
		return "", &truncatedContentError{
			model:            effModel,
			finishReason:     choice.FinishReason,
			completionTokens: rec.CompletionTokens,
			reasoningTokens:  rec.ReasoningTokens,
		}
	}
	return choice.Message.Content, nil
}
