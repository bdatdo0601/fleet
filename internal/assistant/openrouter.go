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
	"net/http"
	"sort"
	"strings"
	"time"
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
	http         *http.Client
	streamHTTP   *http.Client
	acquireLocal func(context.Context) (func(), error)
}

func newOpenRouterClient() *openRouterClient {
	streamTransport := &http.Transport{
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &openRouterClient{
		http:       &http.Client{Timeout: 120 * time.Second},
		streamHTTP: &http.Client{Transport: streamTransport},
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
	if strings.Contains(strings.ToLower(targetBaseURL), "openrouter.ai") {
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
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ChatTurnResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return ChatTurnResult{}, err
	}
	applyOpenRouterHeaders(req, apiKey, isLocal)

	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return ChatTurnResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return ChatTurnResult{}, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBytes)))
	}
	return readChatSSE(resp.Body, onDelta, onReasoning...)
}

type streamChunk struct {
	Error *struct {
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
	} `json:"usage"`
}

func readChatSSE(r io.Reader, onDelta func(string), onReasoning ...func(string)) (ChatTurnResult, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var content strings.Builder
	var reasoning strings.Builder
	var reasonFn func(string)
	if len(onReasoning) > 0 && onReasoning[0] != nil {
		reasonFn = onReasoning[0]
	}
	var finishReason string
	var usage StreamUsage
	tcMap := map[int]*ToolCall{}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			msg := strings.TrimSpace(chunk.Error.Message)
			if msg == "" {
				msg = "upstream stream error"
			}
			if chunk.Error.Code != nil {
				return ChatTurnResult{}, fmt.Errorf("LLM stream error (%v): %s", chunk.Error.Code, msg)
			}
			return ChatTurnResult{}, fmt.Errorf("LLM stream error: %s", msg)
		}
		if chunk.Usage != nil {
			usage.PromptTokens = chunk.Usage.PromptTokens
			usage.CompletionTokens = chunk.Usage.CompletionTokens
			usage.CostUSD = chunk.Usage.Cost
			if chunk.Usage.PromptTokensDetails != nil {
				usage.CachedTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			finishReason = ch.FinishReason
		}
		if rDelta := cmp.Or(ch.Delta.Reasoning, ch.Delta.ReasoningContent); rDelta != "" {
			reasoning.WriteString(rDelta)
			if reasonFn != nil {
				reasonFn(rDelta)
			}
		}
		if ch.Delta.Content != "" {
			content.WriteString(ch.Delta.Content)
			if onDelta != nil {
				onDelta(ch.Delta.Content)
			}
		}
		mergeToolCallDeltas(tcMap, ch.Delta.ToolCalls)
	}
	if err := scanner.Err(); err != nil {
		return ChatTurnResult{}, err
	}
	return ChatTurnResult{
		Content:      content.String(),
		Reasoning:    reasoning.String(),
		ToolCalls:    sortedToolCalls(tcMap),
		FinishReason: finishReason,
		Usage:        usage,
	}, nil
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

// CompleteText performs a non-streaming completion for Observer, Reflector, or connectivity checks.
func (c *openRouterClient) CompleteText(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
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
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return "", err
	}
	applyOpenRouterHeaders(req, apiKey, isLocal)
	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				Reasoning        string `json:"reasoning"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("LLM returned no choices")
	}
	choice := parsed.Choices[0]
	if strings.TrimSpace(choice.Message.Content) == "" && (choice.FinishReason != "" || choice.Message.Reasoning != "" || choice.Message.ReasoningContent != "") {
		hasReasoning := strings.TrimSpace(choice.Message.Reasoning) != "" || strings.TrimSpace(choice.Message.ReasoningContent) != ""
		return "", fmt.Errorf("LLM %s returned empty content (finish_reason=%q, reasoning_present=%v)", effModel, choice.FinishReason, hasReasoning)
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
	req, err := http.NewRequestWithContext(dCtx, http.MethodPost, decisionsEndpoint(cfg.BaseURL), bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	applyOpenRouterHeaders(req, cfg.APIKey, false)
	httpCli := c.streamHTTP
	if httpCli == nil {
		httpCli = c.http
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("decisions HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	return parseDecisionAnswers(respBytes)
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
