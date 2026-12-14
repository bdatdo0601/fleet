package openrouter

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
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// StreamChat performs a streaming chat completion request, calling onDelta for each text chunk
// and optional onReasoning callbacks for reasoning/thinking deltas.
func (c *Client) StreamChat(
	ctx context.Context,
	cfg Config,
	model string,
	msgs []ChatMessage,
	tools []ToolSpec,
	onDelta func(string),
	onReasoning ...func(string),
) (ChatTurnResult, error) {
	baseURL, apiKey, effModel, isLocal, err := ResolveLLMTarget(cfg, model)
	if err != nil {
		return ChatTurnResult{}, err
	}
	if isLocal && c.AcquireLocal != nil {
		release, acqErr := c.AcquireLocal(ctx)
		if acqErr != nil {
			return ChatTurnResult{}, acqErr
		}
		defer release()
	}
	payload := BuildChatRequestBody(cfg, baseURL, effModel, msgs, tools, true, 8192, isLocal)
	ApplySessionID(payload, baseURL, isLocal, SessionID(ctx))
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ChatTurnResult{}, err
	}
	httpCli := c.StreamHTTP
	if httpCli == nil {
		httpCli = c.HTTP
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
	idleTimeout := c.SSEIdleTimeout
	res, meta, readErr := ReadChatSSEWithIdleTimeout(resp.Body, idleTimeout, onDelta, onReasoning...)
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

// SSEStreamMeta records timing and provider metadata observed while reading an SSE stream.
type SSEStreamMeta struct {
	firstTokenAt     time.Time
	upstreamProvider string
	reasoningTokens  int
}

func applySSEUsage(chunk *streamChunk, usage *StreamUsage, meta *SSEStreamMeta) {
	if chunk.Provider != "" {
		meta.upstreamProvider = strings.TrimSpace(chunk.Provider)
	}
	if chunk.Usage == nil {
		return
	}
	usage.PromptTokens = chunk.Usage.PromptTokens
	usage.CompletionTokens = chunk.Usage.CompletionTokens
	effCost := chunk.Usage.Cost
	if effCost <= 0 && chunk.Usage.CostDetails != nil && chunk.Usage.CostDetails.UpstreamInferenceCost > 0 {
		effCost = chunk.Usage.CostDetails.UpstreamInferenceCost
	}
	if effCost > 0 {
		usage.CostUSD = effCost
	}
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

type sseParseState struct {
	content      strings.Builder
	reasoning    strings.Builder
	reasonFn     func(string)
	onDelta      func(string)
	finishReason string
	sawDone      bool
	usage        StreamUsage
	meta         SSEStreamMeta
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

// ReadChatSSEWithIdleTimeout parses an OpenAI-style SSE chat stream and enforces a per-read idle timeout.
func ReadChatSSEWithIdleTimeout(r io.Reader, idleTimeout time.Duration, onDelta func(string), onReasoning ...func(string)) (ChatTurnResult, SSEStreamMeta, error) {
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
