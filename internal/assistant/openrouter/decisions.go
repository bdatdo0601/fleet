package openrouter

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func decisionsEndpoint(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base, ok := strings.CutSuffix(trimmed, "/api/v1"); ok {
		return base + "/api/alpha/decisions"
	}
	return trimmed + "/api/alpha/decisions"
}

// supportedDecisionQuestionTypes mirrors the Decisions API "type" discriminator; any other
// value makes the endpoint reject the whole request with HTTP 400 invalid_union.
var supportedDecisionQuestionTypes = map[string]bool{"noul": true, "choice": true, "score": true, "box": true}

// ValidateDecisionQuestions rejects question types the Decisions API cannot evaluate.
func ValidateDecisionQuestions(questions []DecisionQuestion) error {
	for _, q := range questions {
		if q.ID == "" {
			continue
		}
		typ := cmp.Or(q.Type, "choice")
		if !supportedDecisionQuestionTypes[typ] {
			return fmt.Errorf("decision question %q has unsupported type %q (expected noul, choice, score, or box)", q.ID, typ)
		}
	}
	return nil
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

// BuildDecisionsRequestBody constructs the payload for OpenRouter's /api/alpha/decisions endpoint.
func BuildDecisionsRequestBody(cfg Config, state map[string]any, questions []DecisionQuestion) map[string]any {
	payload := map[string]any{
		"model":     cfg.DecisionModel,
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
func (c *Client) Decide(ctx context.Context, cfg Config, input string, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	return c.DecideState(ctx, cfg, map[string]any{"input": input}, questions)
}

// DecideState evaluates typed System-1 decisions for structured state via OpenRouter's Decisions API.
func (c *Client) DecideState(ctx context.Context, cfg Config, state map[string]any, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	if strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.DecisionModel) == "" {
		return nil, errors.New("decision model not configured")
	}
	timeout := cfg.DecisionTimeout
	if timeout <= 0 {
		timeout = defaultDecisionTimeout
	}
	dCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rec := buildCallBase(ctx, "decision", telemetry.InferProviderName(cfg.BaseURL, false, ""), cfg.DecisionModel, false, "background", "decisions", "decisions.evaluate")
	if err := ValidateDecisionQuestions(questions); err != nil {
		rec.Status = "error"
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}
	payload := BuildDecisionsRequestBody(cfg, state, questions)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := decisionsEndpoint(cfg.BaseURL)
	httpCli := c.StreamHTTP
	if httpCli == nil {
		httpCli = c.HTTP
	}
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
			InputTokens      int     `json:"input_tokens"`
			OutputTokens     int     `json:"output_tokens"`
			PromptTokens     int     `json:"prompt_tokens"`
			CompletionTokens int     `json:"completion_tokens"`
			Cost             float64 `json:"cost"`
			CostDetails      *struct {
				UpstreamInferenceCost float64 `json:"upstream_inference_cost"`
			} `json:"cost_details"`
			InputTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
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
		rec.PromptTokens = cmp.Or(meta.Usage.InputTokens, meta.Usage.PromptTokens)
		rec.CompletionTokens = cmp.Or(meta.Usage.OutputTokens, meta.Usage.CompletionTokens)
		rec.CostUSD = meta.Usage.Cost
		if rec.CostUSD <= 0 && meta.Usage.CostDetails != nil && meta.Usage.CostDetails.UpstreamInferenceCost > 0 {
			rec.CostUSD = meta.Usage.CostDetails.UpstreamInferenceCost
		}
		switch {
		case meta.Usage.InputTokensDetails != nil:
			rec.CachedTokens = meta.Usage.InputTokensDetails.CachedTokens
		case meta.Usage.PromptTokensDetails != nil:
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
		probs := ParseDecisionProbabilities(a.Probabilities)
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

// ParseDecisionProbabilities normalizes object, nested-object, or list probability encodings from Decisions API responses.
func ParseDecisionProbabilities(raw json.RawMessage) map[string]float64 {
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
