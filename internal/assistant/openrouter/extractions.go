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

const defaultExtractionNullThreshold = 0.5

var supportedExtractionFieldTypes = map[string]bool{
	"text":     true,
	"number":   true,
	"date":     true,
	"time":     true,
	"datetime": true,
	"duration": true,
	"list":     true,
	"estimate": true,
	"forecast": true,
}

func extractionsEndpoint(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base, ok := strings.CutSuffix(trimmed, "/api/v1"); ok {
		return base + "/api/alpha/extractions"
	}
	return trimmed + "/api/alpha/extractions"
}

// ValidateExtractionFields rejects unsupported extraction field types or invalid list schemas.
func ValidateExtractionFields(fields map[string]ExtractionFieldSpec) error {
	if len(fields) == 0 {
		return errors.New("at least one extraction field is required")
	}
	for name, spec := range fields {
		if strings.TrimSpace(name) == "" {
			return errors.New("extraction field name cannot be empty")
		}
		typ := strings.ToLower(strings.TrimSpace(spec.Type))
		if typ == "" {
			typ = "text"
		}
		if !supportedExtractionFieldTypes[typ] {
			return fmt.Errorf("extraction field %q has unsupported type %q", name, spec.Type)
		}
		if typ == "list" && strings.TrimSpace(spec.Items) == "" {
			return fmt.Errorf("extraction list field %q requires items type", name)
		}
	}
	return nil
}

// BuildExtractionsRequestBody constructs the payload for OpenRouter's /api/alpha/extractions endpoint.
func BuildExtractionsRequestBody(cfg Config, state any, fields map[string]ExtractionFieldSpec) map[string]any {
	normFields := make(map[string]any, len(fields))
	for name, spec := range fields {
		if strings.TrimSpace(name) == "" {
			continue
		}
		typ := cmp.Or(strings.ToLower(strings.TrimSpace(spec.Type)), "text")
		entry := map[string]any{
			"type": typ,
		}
		if inst := strings.TrimSpace(spec.Instructions); inst != "" {
			entry["instructions"] = inst
		}
		if typ == "list" {
			if items := strings.ToLower(strings.TrimSpace(spec.Items)); items != "" {
				entry["items"] = items
			}
		}
		if unit := strings.TrimSpace(spec.Unit); unit != "" {
			entry["unit"] = unit
		}
		if spec.Decimals > 0 && (typ == "number" || typ == "duration" || typ == "list") {
			entry["decimals"] = spec.Decimals
		}
		if spec.NullThreshold > 0 {
			entry["null_threshold"] = spec.NullThreshold
		}
		normFields[name] = entry
	}
	payload := map[string]any{
		"model":  cfg.ExtractionModel,
		"state":  stringifyExtractionState(state),
		"fields": normFields,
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

func stringifyExtractionState(state any) string {
	switch v := state.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		if raw, err := json.Marshal(v); err == nil {
			return string(raw)
		}
		return fmt.Sprint(v)
	}
}

// ExtractFields evaluates structured extraction fields using OpenRouter's System-1 Extractions API (Clairic).
func (c *Client) ExtractFields(ctx context.Context, cfg Config, state any, fields map[string]ExtractionFieldSpec) (map[string]ExtractionAnswer, error) {
	model := strings.TrimSpace(cfg.ExtractionModel)
	if strings.TrimSpace(cfg.APIKey) == "" || model == "" || strings.EqualFold(model, "off") {
		return nil, errors.New("extraction model not configured")
	}
	eCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := cfg.ExtractionTimeout
		if timeout <= 0 {
			timeout = defaultExtractionTimeout
		}
		var cancel context.CancelFunc
		eCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	rec := buildCallBase(ctx, "extraction", telemetry.InferProviderName(cfg.BaseURL, false, ""), model, false, "foreground", "extractions", "extractions.extract")
	if err := ValidateExtractionFields(fields); err != nil {
		rec.Status = "error"
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}

	payload := BuildExtractionsRequestBody(cfg, state, fields)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := extractionsEndpoint(cfg.BaseURL)
	httpCli := c.StreamHTTP
	if httpCli == nil {
		httpCli = c.HTTP
	}
	started := time.Now()
	resp, err := c.doHTTPWithRetry(eCtx, httpCli, func() (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(eCtx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if reqErr != nil {
			return nil, reqErr
		}
		applyOpenRouterHeaders(req, cfg.APIKey, false)
		return req, nil
	})
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(eCtx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	rec.HTTPStatus = resp.StatusCode

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = telemetry.ClassifyErrorStatus(eCtx, err)
		rec.ErrorText = err.Error()
		c.emitCall(rec)
		return nil, err
	}
	if resp.StatusCode >= 400 {
		callErr := fmt.Errorf("extractions HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		rec.DurationMS = time.Since(started).Milliseconds()
		rec.Status = "error"
		rec.ErrorText = callErr.Error()
		c.emitCall(rec)
		return nil, callErr
	}
	rec.DurationMS = time.Since(started).Milliseconds()
	applyDecisionUsage(&rec, respBytes)
	answers, parseErr := parseExtractionAnswers(respBytes, fields)
	if parseErr != nil {
		rec.Status = "error"
		rec.ErrorText = parseErr.Error()
		c.emitCall(rec)
		return nil, parseErr
	}
	c.emitCall(rec)
	return answers, nil
}

type rawExtractionEntry struct {
	Type       string  `json:"type"`
	Value      any     `json:"value"`
	Confidence float64 `json:"confidence"`
	PNull      float64 `json:"p_null"`
	Span       []int   `json:"span"`
}

func parseExtractionAnswers(respBytes []byte, specs map[string]ExtractionFieldSpec) (map[string]ExtractionAnswer, error) {
	var parsed struct {
		Answers     map[string]rawExtractionEntry `json:"answers"`
		Results     map[string]rawExtractionEntry `json:"results"`
		Extractions map[string]rawExtractionEntry `json:"extractions"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, err
	}
	rawMap := parsed.Answers
	if len(rawMap) == 0 {
		rawMap = parsed.Results
	}
	if len(rawMap) == 0 {
		rawMap = parsed.Extractions
	}
	out := make(map[string]ExtractionAnswer, len(rawMap))
	for field, entry := range rawMap {
		threshold := defaultExtractionNullThreshold
		if spec, ok := specs[field]; ok && spec.NullThreshold > 0 {
			threshold = spec.NullThreshold
		}
		val := entry.Value
		if entry.PNull > threshold {
			val = nil
		}
		out[field] = ExtractionAnswer{
			Field:      field,
			Type:       entry.Type,
			Value:      val,
			Confidence: entry.Confidence,
			PNull:      entry.PNull,
			Span:       entry.Span,
		}
	}
	return out, nil
}
