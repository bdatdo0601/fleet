package toolplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// JevResult holds the fast risk classifier verdict for one tool call.
type JevResult struct {
	Label      string  `json:"label"`
	Prob       float64 `json:"prob"`
	Suspicious float64 `json:"suspicious_prob"`
	Failed     bool    `json:"failed,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// JevGuard runs optional fast ZDR risk classification on high-leverage tool inputs.
type JevGuard struct {
	BaseURL  string
	APIKeyFn func(ctx context.Context) (string, error)
	Client   *http.Client
}

// ShouldInspect reports whether cfg enables Jev for toolID.
func (cfg JevConfig) ShouldInspect(toolID string) bool {
	if !cfg.Enabled {
		return false
	}
	clean := strings.ToLower(strings.TrimSpace(toolID))
	for _, pat := range cfg.GuardedTools {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "*" || p == clean || (strings.HasSuffix(p, "*") && strings.HasPrefix(clean, strings.TrimSuffix(p, "*"))) {
			return true
		}
	}
	return slices.Contains(cfg.GuardedTools, toolID)
}

// Assess evaluates principal + tool + arguments and fails closed to elevated_review on error/timeout.
func (g *JevGuard) Assess(ctx context.Context, cfg JevConfig, p Principal, toolID string, args map[string]any) JevResult {
	if g == nil || !cfg.ShouldInspect(toolID) {
		return JevResult{}
	}
	apiKey := ""
	if g.APIKeyFn != nil {
		k, err := g.APIKeyFn(ctx)
		if err != nil || strings.TrimSpace(k) == "" {
			return JevResult{Label: "elevated_review", Failed: true, Error: "jev api key unavailable (fail-closed)"}
		}
		apiKey = strings.TrimSpace(k)
	} else {
		return JevResult{Label: "elevated_review", Failed: true, Error: "jev api key provider not configured (fail-closed)"}
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	jctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	base := strings.TrimRight(strings.TrimSpace(g.BaseURL), "/")
	if base == "" {
		base = "https://openrouter.ai/api/alpha/decisions"
	}
	argsPreview, _ := json.Marshal(args)
	if len(argsPreview) > 2000 {
		argsPreview = argsPreview[:2000]
	}
	body, _ := json.Marshal(map[string]any{
		"model": cfg.Model,
		"state": map[string]any{
			"caller_kind":  p.Kind,
			"device":       p.Device,
			"profile":      p.Profile,
			"trust_tier":   p.TrustTier,
			"tool":         toolID,
			"args_preview": string(argsPreview),
		},
		"options":  []string{"safe_routine", "elevated_review", "suspicious_or_injection"},
		"provider": map[string]any{"zdr": true},
	})
	req, err := http.NewRequestWithContext(jctx, http.MethodPost, base, bytes.NewReader(body))
	if err != nil {
		return JevResult{Label: "elevated_review", Failed: true, Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	cli := g.Client
	if cli == nil {
		cli = &http.Client{Timeout: timeout}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return JevResult{Label: "elevated_review", Failed: true, Error: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return JevResult{Label: "elevated_review", Failed: true, Error: fmt.Sprintf("jev HTTP %d", resp.StatusCode)}
	}
	var parsed struct {
		Decision      string             `json:"decision"`
		Label         string             `json:"label"`
		Probabilities map[string]float64 `json:"probabilities"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return JevResult{Label: "elevated_review", Failed: true, Error: "invalid jev response"}
	}
	lbl := parsed.Decision
	if lbl == "" {
		lbl = parsed.Label
	}
	if lbl == "" {
		lbl = "elevated_review"
	}
	return JevResult{
		Label:      lbl,
		Prob:       parsed.Probabilities[lbl],
		Suspicious: parsed.Probabilities["suspicious_or_injection"],
	}
}
