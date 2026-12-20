package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DefaultSoftCompactRatio     = 0.65
	DefaultHardCompactRatio     = 0.82
	DefaultMinVerbatimTailMsgs  = 8
	DefaultProactiveTailMsgs    = 30
	defaultFallbackModelContext = 128000
)

// ModelCalibration stores the last observed provider prompt token count for a (model, route_key) pair.
type ModelCalibration struct {
	Model             string `json:"model"`
	RouteKey          string `json:"route_key"`
	CheckpointID      string `json:"checkpoint_id,omitempty"`
	ActualInputTokens int    `json:"actual_input_tokens"`
	EstimatedTokens   int    `json:"estimated_tokens"`
	UpdatedAt         string `json:"updated_at"`
}

func builtInModelContextWindow(model string) int {
	low := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(low, "gemini"):
		return 1000000
	case strings.Contains(low, "claude"):
		return 200000
	case strings.Contains(low, "gpt-6"), strings.Contains(low, "gpt-5"), strings.Contains(low, "o3"), strings.Contains(low, "o4"):
		return 200000
	case strings.Contains(low, "deepseek"):
		return 128000
	case strings.Contains(low, "qwen"), strings.Contains(low, "ollama"), strings.HasPrefix(low, "local/"):
		return 16384
	default:
		return defaultFallbackModelContext
	}
}

// ModelContextWindow resolves the effective context window for model, honoring user overrides.
func ModelContextWindow(cfg Config, model string) int {
	key := strings.TrimSpace(model)
	if len(cfg.Compaction.ModelContextWindows) > 0 {
		if v, ok := cfg.Compaction.ModelContextWindows[key]; ok && v >= 2048 {
			return v
		}
		low := strings.ToLower(key)
		for k, v := range cfg.Compaction.ModelContextWindows {
			if strings.ToLower(strings.TrimSpace(k)) == low && v >= 2048 {
				return v
			}
		}
	}
	return builtInModelContextWindow(key)
}

func estimateMessageTokens(m ChatMessage) int {
	tokens := 6
	switch c := m.Content.(type) {
	case string:
		tokens += (len(c) + 3) / 4
	case []PromptPart:
		for _, p := range c {
			tokens += (len(p.Text) + 3) / 4
		}
	case []ContentPart:
		for _, p := range c {
			if p.Type == "image_url" {
				tokens += 1200
			} else {
				tokens += (len(p.Text) + 3) / 4
			}
		}
	default:
		if b, err := json.Marshal(c); err == nil {
			tokens += (len(b) + 3) / 4
		}
	}
	for _, tc := range m.ToolCalls {
		tokens += 12 + (len(tc.Function.Name)+len(tc.Function.Arguments)+3)/4
	}
	return tokens
}

// estimatePromptTokens estimates prompt tokens across messages and tool specs (~4 chars/token + overhead).
func estimatePromptTokens(msgs []ChatMessage, tools []ToolSpec) int {
	total := 0
	for _, m := range msgs {
		total += estimateMessageTokens(m)
	}
	for _, t := range tools {
		total += 16 + (len(t.Function.Name)+len(t.Function.Description)+3)/4
		if b, err := json.Marshal(t.Function.Parameters); err == nil {
			total += (len(b) + 3) / 4
		}
	}
	return total
}

func calibrationRouteKey(baseURL, model string) string {
	host := strings.ToLower(strings.TrimSpace(baseURL))
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "local/") {
		return "local"
	}
	if strings.Contains(host, "openrouter.ai") {
		return "openrouter"
	}
	return cmp.Or(host, "default")
}

// RecordModelCalibration persists a measured provider prompt-token sample for (model, routeKey).
func (s *Store) RecordModelCalibration(model, routeKey, checkpointID string, actualInput, estimated int) error {
	if s == nil || actualInput <= 0 || estimated <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_model_calibration(model, route_key, checkpoint_id, actual_input_tokens, estimated_tokens, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(model, route_key) DO UPDATE SET
		   checkpoint_id = excluded.checkpoint_id,
		   actual_input_tokens = excluded.actual_input_tokens,
		   estimated_tokens = excluded.estimated_tokens,
		   updated_at = excluded.updated_at`,
		strings.TrimSpace(model), cmp.Or(strings.TrimSpace(routeKey), "default"),
		strings.TrimSpace(checkpointID), actualInput, estimated, registry.NowISO(),
	)
	return err
}

// GetModelCalibration returns the last calibration sample for (model, routeKey), if present.
func (s *Store) GetModelCalibration(model, routeKey string) (*ModelCalibration, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	var c ModelCalibration
	err := s.db.QueryRow(
		`SELECT model, route_key, checkpoint_id, actual_input_tokens, estimated_tokens, updated_at
		 FROM assistant_model_calibration WHERE model = ? AND route_key = ?`,
		strings.TrimSpace(model), cmp.Or(strings.TrimSpace(routeKey), "default"),
	).Scan(&c.Model, &c.RouteKey, &c.CheckpointID, &c.ActualInputTokens, &c.EstimatedTokens, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CalibratedPromptTokens calibrates currentEst against the last provider sample for (model, routeKey).
func (s *Store) CalibratedPromptTokens(model, routeKey string, currentEst int) int {
	if currentEst <= 0 {
		return 0
	}
	sample, err := s.GetModelCalibration(model, routeKey)
	if err != nil || sample == nil || sample.ActualInputTokens <= 0 {
		return currentEst
	}
	if currentEst >= sample.EstimatedTokens {
		return sample.ActualInputTokens + (currentEst - sample.EstimatedTokens)
	}
	diff := sample.EstimatedTokens - currentEst
	if diff >= sample.ActualInputTokens {
		return currentEst
	}
	return sample.ActualInputTokens - diff
}
