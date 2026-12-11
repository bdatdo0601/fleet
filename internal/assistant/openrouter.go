package assistant

import (
	"bufio"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// ToolSpec defines an OpenAI-compatible function tool schema.
type ToolSpec struct {
	Type     string           `json:"type"`
	Function ToolFunctionSpec `json:"function"`
}

// ToolFunctionSpec describes the function name, description, and JSON Schema parameters.
type ToolFunctionSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall represents one assistant tool invocation.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction holds tool name and JSON arguments string.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// PromptPart allows attaching Anthropic/OpenRouter cache_control breakpoints to prefix blocks.
type PromptPart struct {
	Type         string         `json:"type"`
	Text         string         `json:"text"`
	CacheControl map[string]any `json:"cache_control,omitempty"`
}

// ImageURLPart references an inline or remote image in OpenAI/OpenRouter multimodal content parts.
type ImageURLPart struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// ContentPart represents a multimodal text or image block inside a ChatMessage.
type ContentPart struct {
	Type         string         `json:"type"`
	Text         string         `json:"text,omitempty"`
	ImageURL     *ImageURLPart  `json:"image_url,omitempty"`
	CacheControl map[string]any `json:"cache_control,omitempty"`
}

// ChatMessage represents a message sent to OpenRouter /chat/completions.
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// StreamUsage captures token and cost metrics returned by OpenRouter.
type StreamUsage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// ChatTurnResult is the completed result of one streaming chat completion call.
type ChatTurnResult struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        StreamUsage
}

// DecisionQuestion specifies one typed question for OpenRouter's Decisions API.
type DecisionQuestion struct {
	ID           string   `json:"id"`
	Type         string   `json:"type"` // "noul", "choice", "score"
	Instructions string   `json:"instructions,omitempty"`
	Prompt       string   `json:"prompt,omitempty"`
	Criteria     any      `json:"criteria,omitempty"`
	Options      []string `json:"options,omitempty"`
}

// DecisionAnswer captures the returned top choice and probabilities.
type DecisionAnswer struct {
	ID            string             `json:"id"`
	Value         string             `json:"value"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// Prob returns the probability for key (case-insensitive), falling back to Confidence when Value matches.
func (a DecisionAnswer) Prob(key string) float64 {
	if len(a.Probabilities) > 0 {
		if p, ok := a.Probabilities[key]; ok {
			return p
		}
		for k, p := range a.Probabilities {
			if strings.EqualFold(k, key) {
				return p
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(a.Value), strings.TrimSpace(key)) {
		if a.Confidence > 0 {
			return a.Confidence
		}
		return 1.0
	}
	return 0
}

type openRouterClient struct {
	http           *http.Client
	streamHTTP     *http.Client
	acquireLocal   func(context.Context) (func(), error)
	onCall         func(telemetry.InferenceCall)
	maxHTTPRetries int
	retryBaseDelay time.Duration
	retryMaxDelay  time.Duration
	sseIdleTimeout time.Duration
}

func (c *openRouterClient) emitCall(rec telemetry.InferenceCall) {
	if c != nil && c.onCall != nil {
		c.onCall(rec)
	}
}

func buildCallBase(ctx context.Context, callKind, provider, model string, isLocal bool, defLane, defModule, defStream string) telemetry.InferenceCall {
	rec := telemetry.InferenceCall{
		Source:    "assistant",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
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

func newOpenRouterClient() *openRouterClient {
	streamTransport := &http.Transport{
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &openRouterClient{
		http:           &http.Client{Timeout: 120 * time.Second},
		streamHTTP:     &http.Client{Transport: streamTransport},
		maxHTTPRetries: 3,
		retryBaseDelay: 250 * time.Millisecond,
		retryMaxDelay:  3 * time.Second,
		sseIdleTimeout: 45 * time.Second,
	}
}

func isRetryableHTTPStatus(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || (statusCode >= 500 && statusCode <= 599)
}

func (c *openRouterClient) retryDelayForAttempt(attempt int, resp *http.Response) time.Duration {
	base := 250 * time.Millisecond
	maxDelay := 3 * time.Second
	if c != nil {
		if c.retryBaseDelay > 0 {
			base = c.retryBaseDelay
		}
		if c.retryMaxDelay > 0 {
			maxDelay = c.retryMaxDelay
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

func (c *openRouterClient) doHTTPWithRetry(
	ctx context.Context,
	httpCli *http.Client,
	makeReq func() (*http.Request, error),
) (*http.Response, error) {
	retries := 3
	if c != nil && c.maxHTTPRetries > 0 {
		retries = c.maxHTTPRetries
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
		if !isRetryableHTTPStatus(resp.StatusCode) || attempt >= retries {
			return resp, nil
		}
		delay := c.retryDelayForAttempt(attempt, resp)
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

func resolveLLMTarget(cfg Config, model string) (baseURL, apiKey, effModel string, isLocal bool, err error) {
	trimmed := strings.TrimSpace(model)
	if len(trimmed) >= 6 && strings.EqualFold(trimmed[:6], "local/") {
		if !cfg.LocalLLM.Enabled {
			return "", "", "", true, newErr("local LLM is disabled; enable local_llm in Assistant Settings", http.StatusBadRequest)
		}
		localCfg := normalizeLocalLLMConfig(cfg.LocalLLM)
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
	return cfg.BaseURL, cfg.APIKey, cmp.Or(trimmed, concreteDefaultChat(cfg)), false, nil
}

func flattenPromptParts(msgs []ChatMessage) []ChatMessage {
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

func isDefaultOnReasoningModel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(low, "meta/muse-")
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

func openRouterSessionID(ctx context.Context) string {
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

func applyOpenRouterSessionID(body map[string]any, targetBaseURL string, isLocal bool, sessionID string) {
	if isLocal || !isOpenRouterURL(targetBaseURL) || sessionID == "" {
		return
	}
	body["session_id"] = sessionID
}

func buildChatRequestBody(cfg Config, targetBaseURL, model string, msgs []ChatMessage, tools []ToolSpec, stream bool, maxTokens int, isLocal bool) map[string]any {
	sendMsgs := msgs
	if isLocal {
		sendMsgs = flattenPromptParts(msgs)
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
		if strings.Contains(strings.ToLower(targetBaseURL), ":11434") {
			localCfg := normalizeLocalLLMConfig(cfg.LocalLLM)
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
		if !stream && isDefaultOnReasoningModel(model) {
			effort := "low"
			if maxTokens > 0 && maxTokens < 1024 {
				effort = "minimal"
			}
			body["reasoning"] = map[string]any{"effort": effort}
		}
		if stream && supportsTopLevelCacheControl(model) {
			body["cache_control"] = map[string]any{"type": "ephemeral"}
		}
	}
	return body
}

// StreamChat performs a streaming chat completion request, calling onDelta for each text chunk
// and optional onReasoning callbacks for reasoning/thinking deltas.
func (c *openRouterClient) StreamChat(
	ctx context.Context,
	cfg Config,
	model string,
	msgs []ChatMessage,
	tools []ToolSpec,
	onDelta func(string),
	onReasoning ...func(string),
) (ChatTurnResult, error) {
	baseURL, apiKey, effModel, isLocal, err := resolveLLMTarget(cfg, model)
	if err != nil {
		return ChatTurnResult{}, err
	}
	if isLocal && c.acquireLocal != nil {
		release, acqErr := c.acquireLocal(ctx)
		if acqErr != nil {
			return ChatTurnResult{}, acqErr
		}
		defer release()
	}
	payload := buildChatRequestBody(cfg, baseURL, effModel, msgs, tools, true, 8192, isLocal)
	applyOpenRouterSessionID(payload, baseURL, isLocal, openRouterSessionID(ctx))
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ChatTurnResult{}, err
	}
	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"
	rec := buildCallBase(ctx, "stream_chat", telemetry.InferProviderName(baseURL, isLocal, ""), effModel, isLocal, "foreground", "chat", "chat.stream")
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
		return ChatTurnResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		callErr := fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBytes)))
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = "error"
		rec.HTTPStatus = resp.StatusCode
		rec.ErrorText = callErr.Error()
		c.emitCall(rec)
		return ChatTurnResult{}, callErr
	}
	idleTimeout := c.sseIdleTimeout
	res, meta, readErr := readChatSSEWithIdleTimeout(resp.Body, idleTimeout, onDelta, onReasoning...)
	rec.DurationMS = time.Since(started).Milliseconds()
	rec.HTTPStatus = resp.StatusCode
	rec.UpstreamProvider = meta.upstreamProvider
	rec.FinishReason = res.FinishReason
	rec.PromptTokens = res.Usage.PromptTokens
	rec.CachedTokens = res.Usage.CachedTokens
	rec.CompletionTokens = res.Usage.CompletionTokens
	rec.ReasoningTokens = meta.reasoningTokens
	rec.CostUSD = res.Usage.CostUSD
	if !meta.firstTokenAt.IsZero() {
		rec.TTFTMS = max(meta.firstTokenAt.Sub(started).Milliseconds(), 0)
	}
	if readErr != nil {
		rec.Status = telemetry.ClassifyErrorStatus(ctx, readErr)
		rec.ErrorText = readErr.Error()
		c.emitCall(rec)
		return ChatTurnResult{}, readErr
	}
	c.emitCall(rec)
	return res, nil
}

type streamChunk struct {
	Provider string `json:"provider"`
	Error    *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int     `json:"prompt_tokens"`
		CompletionTokens    int     `json:"completion_tokens"`
		Cost                float64 `json:"cost"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

type sseStreamMeta struct {
	firstTokenAt     time.Time
	upstreamProvider string
	reasoningTokens  int
}

func applySSEUsage(chunk *streamChunk, usage *StreamUsage, meta *sseStreamMeta) {
	if chunk.Provider != "" {
		meta.upstreamProvider = strings.TrimSpace(chunk.Provider)
	}
	if chunk.Usage == nil {
		return
	}
	usage.PromptTokens = chunk.Usage.PromptTokens
	usage.CompletionTokens = chunk.Usage.CompletionTokens
	usage.CostUSD = chunk.Usage.Cost
	if chunk.Usage.PromptTokensDetails != nil {
		usage.CachedTokens = chunk.Usage.PromptTokensDetails.CachedTokens
	}
	if chunk.Usage.CompletionTokensDetails != nil {
		meta.reasoningTokens = chunk.Usage.CompletionTokensDetails.ReasoningTokens
	}
}

type idleTimeoutReadCloser struct {
	rc       io.ReadCloser
	timeout  time.Duration
	timedOut atomic.Bool

	mu    sync.Mutex
	timer *time.Timer
}

func (r *idleTimeoutReadCloser) Read(p []byte) (int, error) {
	if r.timeout > 0 {
		r.mu.Lock()
		if r.timer == nil {
			r.timer = time.AfterFunc(r.timeout, func() {
				r.timedOut.Store(true)
				_ = r.rc.Close()
			})
		} else {
			r.timer.Reset(r.timeout)
		}
		r.mu.Unlock()
	}
	n, err := r.rc.Read(p)
	if r.timeout > 0 {
		r.mu.Lock()
		if r.timer != nil {
			r.timer.Stop()
		}
		r.mu.Unlock()
	}
	return n, err
}

func (r *idleTimeoutReadCloser) StopTimer() {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
}

func readChatSSEWithMeta(r io.Reader, onDelta func(string), onReasoning ...func(string)) (ChatTurnResult, sseStreamMeta, error) {
	return readChatSSEWithIdleTimeout(r, 0, onDelta, onReasoning...)
}

type sseParseState struct {
	content      strings.Builder
	reasoning    strings.Builder
	reasonFn     func(string)
	onDelta      func(string)
	finishReason string
	sawDone      bool
	usage        StreamUsage
	meta         sseStreamMeta
	tcMap        map[int]*ToolCall
}

func parseSSEChunk(data string) (*streamChunk, bool) {
	var chunk streamChunk
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return nil, false
	}
	return &chunk, true
}

func (s *sseParseState) consumeLine(line string) error {
	data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
	if !ok {
		return nil
	}
	data = strings.TrimSpace(data)
	if data == "[DONE]" {
		s.sawDone = true
		return nil
	}
	chunk, ok := parseSSEChunk(data)
	if !ok {
		return nil
	}
	applySSEUsage(chunk, &s.usage, &s.meta)
	if chunk.Error != nil {
		msg := cmp.Or(strings.TrimSpace(chunk.Error.Message), "upstream stream error")
		if chunk.Error.Code != nil {
			return fmt.Errorf("LLM stream error (%v): %s", chunk.Error.Code, msg)
		}
		return fmt.Errorf("LLM stream error: %s", msg)
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	ch := chunk.Choices[0]
	if ch.FinishReason != "" {
		s.finishReason = ch.FinishReason
	}
	rDelta := cmp.Or(ch.Delta.Reasoning, ch.Delta.ReasoningContent)
	if s.meta.firstTokenAt.IsZero() && (ch.Delta.Content != "" || rDelta != "" || len(ch.Delta.ToolCalls) > 0) {
		s.meta.firstTokenAt = time.Now()
	}
	if rDelta != "" {
		s.reasoning.WriteString(rDelta)
		if s.reasonFn != nil {
			s.reasonFn(rDelta)
		}
	}
	if ch.Delta.Content != "" {
		s.content.WriteString(ch.Delta.Content)
		if s.onDelta != nil {
			s.onDelta(ch.Delta.Content)
		}
	}
	mergeToolCallDeltas(s.tcMap, ch.Delta.ToolCalls)
	return nil
}

func readChatSSEWithIdleTimeout(r io.Reader, idleTimeout time.Duration, onDelta func(string), onReasoning ...func(string)) (ChatTurnResult, sseStreamMeta, error) {
	src := r
	var watchdog *idleTimeoutReadCloser
	if idleTimeout > 0 {
		if rc, ok := r.(io.ReadCloser); ok {
			watchdog = &idleTimeoutReadCloser{rc: rc, timeout: idleTimeout}
			src = watchdog
			defer watchdog.StopTimer()
		}
	}
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	st := sseParseState{onDelta: onDelta, tcMap: map[int]*ToolCall{}}
	if len(onReasoning) > 0 && onReasoning[0] != nil {
		st.reasonFn = onReasoning[0]
	}
	for scanner.Scan() {
		if err := st.consumeLine(scanner.Text()); err != nil {
			return ChatTurnResult{Usage: st.usage}, st.meta, err
		}
		if st.sawDone {
			break
		}
	}
	if watchdog != nil && watchdog.timedOut.Load() {
		return ChatTurnResult{Usage: st.usage}, st.meta, fmt.Errorf("SSE stream idle timeout after %s", idleTimeout)
	}
	if err := scanner.Err(); err != nil {
		return ChatTurnResult{Usage: st.usage}, st.meta, err
	}
	if !st.sawDone && st.finishReason == "" {
		return ChatTurnResult{
			Content:   st.content.String(),
			Reasoning: st.reasoning.String(),
			ToolCalls: sortedToolCalls(st.tcMap),
			Usage:     st.usage,
		}, st.meta, errors.New("SSE stream ended prematurely before [DONE] with empty finish_reason")
	}
	return ChatTurnResult{
		Content:      st.content.String(),
		Reasoning:    st.reasoning.String(),
		ToolCalls:    sortedToolCalls(st.tcMap),
		FinishReason: st.finishReason,
		Usage:        st.usage,
	}, st.meta, nil
}

func mergeToolCallDeltas(tcMap map[int]*ToolCall, deltas []struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
},
) {
	for _, tc := range deltas {
		cur, exists := tcMap[tc.Index]
		if !exists {
			cur = &ToolCall{Type: cmp.Or(tc.Type, "function")}
			tcMap[tc.Index] = cur
		}
		if tc.ID != "" {
			cur.ID = tc.ID
		}
		if tc.Type != "" {
			cur.Type = tc.Type
		}
		if tc.Function.Name != "" {
			cur.Function.Name += tc.Function.Name
		}
		if tc.Function.Arguments != "" {
			cur.Function.Arguments += tc.Function.Arguments
		}
	}
}

func sortedToolCalls(tcMap map[int]*ToolCall) []ToolCall {
	if len(tcMap) == 0 {
		return nil
	}
	indices := make([]int, 0, len(tcMap))
	for idx := range tcMap {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	out := make([]ToolCall, 0, len(indices))
	for _, idx := range indices {
		tc := *tcMap[idx]
		if tc.ID == "" {
			tc.ID = fmt.Sprintf("call_%d", idx)
		}
		out = append(out, tc)
	}
	return out
}

const (
	minCompleteTextMaxTokens      = 256
	maxCompleteTextLengthRetryCap = 2048
)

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

// CompleteText performs a non-streaming completion for Observer, Reflector, or connectivity checks.
func (c *openRouterClient) CompleteText(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	if maxTokens > 0 && maxTokens < minCompleteTextMaxTokens {
		maxTokens = minCompleteTextMaxTokens
	}
	baseURL, apiKey, effModel, isLocal, err := resolveLLMTarget(cfg, model)
	if err != nil {
		return "", err
	}
	if isLocal && c.acquireLocal != nil {
		release, acqErr := c.acquireLocal(ctx)
		if acqErr != nil {
			return "", acqErr
		}
		defer release()
	}
	msgs := []ChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}
	payload := buildChatRequestBody(cfg, baseURL, effModel, msgs, nil, false, maxTokens, isLocal)
	content, httpStatus, rawErrBody, err := c.completeTextOnce(ctx, baseURL, apiKey, effModel, isLocal, payload)
	if err != nil && httpStatus == http.StatusBadRequest && payload["reasoning"] != nil && strings.Contains(strings.ToLower(rawErrBody), "reasoning") {
		retryPayload := maps.Clone(payload)
		delete(retryPayload, "reasoning")
		payload = retryPayload
		retryCtx := ctx
		if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
			meta.IsFallback = true
			retryCtx = telemetry.WithInferenceMeta(ctx, meta)
		}
		content, _, _, err = c.completeTextOnce(retryCtx, baseURL, apiKey, effModel, isLocal, retryPayload)
	}
	var emptyErr *emptyContentError
	if err != nil && errors.As(err, &emptyErr) && emptyErr.finishReason == "length" && maxTokens > 0 && maxTokens < maxCompleteTextLengthRetryCap && ctx.Err() == nil {
		retryPayload := maps.Clone(payload)
		retryPayload["max_tokens"] = min(max(maxTokens*2, 1024), maxCompleteTextLengthRetryCap)
		retryCtx := ctx
		if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
			meta.IsFallback = true
			retryCtx = telemetry.WithInferenceMeta(ctx, meta)
		}
		content, _, _, err = c.completeTextOnce(retryCtx, baseURL, apiKey, effModel, isLocal, retryPayload)
	}
	return content, err
}

func (c *openRouterClient) completeTextOnce(ctx context.Context, baseURL, apiKey, effModel string, isLocal bool, payload map[string]any) (string, int, string, error) {
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", 0, "", err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"
	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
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
	content, err := parseCompleteTextResponse(respBytes, effModel, &rec)
	if err != nil {
		rec.Status = "error"
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return "", resp.StatusCode, "", err
	}
	c.emitCall(rec)
	return content, resp.StatusCode, "", nil
}

func parseCompleteTextResponse(respBytes []byte, effModel string, rec *telemetry.InferenceCall) (string, error) {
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
			PromptTokens        int     `json:"prompt_tokens"`
			CompletionTokens    int     `json:"completion_tokens"`
			Cost                float64 `json:"cost"`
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
	return choice.Message.Content, nil
}

func decisionsEndpoint(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base, ok := strings.CutSuffix(trimmed, "/api/v1"); ok {
		return base + "/api/alpha/decisions"
	}
	return trimmed + "/api/alpha/decisions"
}

func buildDecisionQuestionsMap(questions []DecisionQuestion) map[string]any {
	qMap := make(map[string]any, len(questions))
	for _, q := range questions {
		if q.ID == "" {
			continue
		}
		entry := map[string]any{
			"type":         cmp.Or(q.Type, "choice"),
			"instructions": cmp.Or(q.Instructions, q.Prompt),
		}
		if q.Criteria != nil {
			entry["criteria"] = q.Criteria
		} else if len(q.Options) > 0 {
			crit := make(map[string]string, len(q.Options))
			for _, opt := range q.Options {
				crit[opt] = opt
			}
			entry["criteria"] = crit
		}
		qMap[q.ID] = entry
	}
	return qMap
}

func buildDecisionsRequestBody(cfg Config, state map[string]any, questions []DecisionQuestion) map[string]any {
	payload := map[string]any{
		"model":     cfg.Models.Decision,
		"state":     state,
		"questions": buildDecisionQuestionsMap(questions),
	}
	if strings.Contains(strings.ToLower(cfg.BaseURL), "openrouter.ai") {
		prov := map[string]any{}
		if cfg.ZDR {
			prov["zdr"] = true
		}
		if cfg.DataCollection != "" {
			prov["data_collection"] = cfg.DataCollection
		}
		if len(prov) > 0 {
			payload["provider"] = prov
		}
	}
	return payload
}

// Decide evaluates typed System-1 decisions for a single text input via OpenRouter's Decisions API.
func (c *openRouterClient) Decide(ctx context.Context, cfg Config, input string, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	return c.DecideState(ctx, cfg, map[string]any{"input": input}, questions)
}

// DecideState evaluates typed System-1 decisions for structured state via OpenRouter's Decisions API.
func (c *openRouterClient) DecideState(ctx context.Context, cfg Config, state map[string]any, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	if strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return nil, errors.New("decision model not configured")
	}
	timeout := time.Duration(normalizeRoutingConfig(cfg.Routing).DecisionTimeoutMS) * time.Millisecond
	dCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	payload := buildDecisionsRequestBody(cfg, state, questions)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := decisionsEndpoint(cfg.BaseURL)
	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
	}
	rec := buildCallBase(ctx, "decision", telemetry.InferProviderName(cfg.BaseURL, false, ""), cfg.Models.Decision, false, "background", "decisions", "decisions.evaluate")
	started := time.Now()
	resp, err := c.doHTTPWithRetry(dCtx, httpCli, func() (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(dCtx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if reqErr != nil {
			return nil, reqErr
		}
		applyOpenRouterHeaders(req, cfg.APIKey, false)
		return req, nil
	})
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(dCtx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	rec.HTTPStatus = resp.StatusCode

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(dCtx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}
	if resp.StatusCode >= 400 {
		callErr := fmt.Errorf("decisions HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = "error"
		rec.ErrorText = callErr.Error()
		c.emitCall(rec)
		return nil, callErr
	}
	rec.DurationMS = time.Since(started).Milliseconds()
	applyDecisionUsage(&rec, respBytes)
	answers, parseErr := parseDecisionAnswers(respBytes)
	if parseErr != nil {
		rec.Status = "error"
		rec.ErrorText = parseErr.Error()
		c.emitCall(rec)
		return nil, parseErr
	}
	c.emitCall(rec)
	return answers, nil
}

func applyDecisionUsage(rec *telemetry.InferenceCall, respBytes []byte) {
	var meta struct {
		Provider string `json:"provider"`
		Usage    *struct {
			PromptTokens        int     `json:"prompt_tokens"`
			CompletionTokens    int     `json:"completion_tokens"`
			Cost                float64 `json:"cost"`
			PromptTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(respBytes, &meta) != nil {
		return
	}
	rec.UpstreamProvider = strings.TrimSpace(meta.Provider)
	if meta.Usage != nil {
		rec.PromptTokens = meta.Usage.PromptTokens
		rec.CompletionTokens = meta.Usage.CompletionTokens
		rec.CostUSD = meta.Usage.Cost
		if meta.Usage.PromptTokensDetails != nil {
			rec.CachedTokens = meta.Usage.PromptTokensDetails.CachedTokens
		}
	}
}

func parseDecisionAnswers(respBytes []byte) (map[string]DecisionAnswer, error) {
	var parsed struct {
		Answers map[string]struct {
			Type          string          `json:"type"`
			Choice        string          `json:"choice"`
			Noul          *float64        `json:"noul"`
			Value         any             `json:"value"`
			Confidence    float64         `json:"confidence"`
			Probabilities json.RawMessage `json:"probabilities"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]DecisionAnswer, len(parsed.Answers))
	for id, a := range parsed.Answers {
		val := a.Choice
		probs := parseDecisionProbabilities(a.Probabilities)
		conf := a.Confidence
		if a.Noul != nil {
			pTrue := *a.Noul
			if val == "" {
				if pTrue >= 0.5 {
					val = "true"
				} else {
					val = "false"
				}
			}
			if probs == nil {
				probs = map[string]float64{"true": pTrue, "false": 1 - pTrue}
			}
			if conf == 0 {
				conf = max(pTrue, 1-pTrue)
			}
		}
		if val == "" && a.Value != nil {
			val = fmt.Sprint(a.Value)
		}
		if val == "" && len(probs) > 0 {
			bestProb := -1.0
			for k, p := range probs {
				if p > bestProb {
					bestProb = p
					val = k
				}
			}
			if conf == 0 && bestProb > 0 {
				conf = bestProb
			}
		}
		out[id] = DecisionAnswer{ID: id, Value: val, Confidence: conf, Probabilities: probs}
	}
	return out, nil
}

func parseDecisionProbabilities(raw json.RawMessage) map[string]float64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	switch trimmed[0] {
	case '{':
		var flat map[string]float64
		if err := json.Unmarshal(trimmed, &flat); err == nil {
			return flat
		}
		var nested map[string]struct {
			Probability float64 `json:"probability"`
		}
		if err := json.Unmarshal(trimmed, &nested); err == nil {
			out := make(map[string]float64, len(nested))
			for k, v := range nested {
				out[k] = v.Probability
			}
			return out
		}
	case '[':
		var list []struct {
			Key         string  `json:"key"`
			Level       string  `json:"level"`
			Probability float64 `json:"probability"`
		}
		if err := json.Unmarshal(trimmed, &list); err == nil {
			out := make(map[string]float64, len(list))
			for _, p := range list {
				if k := cmp.Or(p.Key, p.Level); k != "" {
					out[k] = p.Probability
				}
			}
			return out
		}
	}
	return nil
}
