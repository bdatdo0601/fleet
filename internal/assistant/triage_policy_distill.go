package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	triagePolicyVaultPath       = "_agent/memory/TRIAGE_POLICY.md"
	metaKeyTriagePolicyMeta     = "triage_policy_distill_meta"
	triagePolicyFeedbackDelta   = 5
	triagePolicyDistillGap      = 30 * time.Minute
	defaultTriagePolicyScaffold = `# Triage Editorial Policy
_Single editorial policy for triage. Rules under "Always Follow" are pinned by you and preserved during auto-distillation._

## Always Follow
_No pinned rules yet._

## Learned from Feedback
_Auto-distilled patterns will appear here._
`
)

var (
	triageDistillFlightMu sync.Mutex
	triageDistillActive   = make(map[*Engine]bool)
)

type triagePolicyDistillMeta struct {
	LastDistilledAt        string `json:"last_distilled_at,omitempty"`
	FeedbackCountAtDistill int    `json:"feedback_count_at_distill,omitempty"`
	LastError              string `json:"last_error,omitempty"`
	Model                  string `json:"model,omitempty"`
	Trigger                string `json:"trigger,omitempty"`
}

// TriagePolicySummary describes the current editorial policy markdown and distillation status.
type TriagePolicySummary struct {
	Path            string `json:"path"`
	Markdown        string `json:"markdown"`
	IsScaffold      bool   `json:"is_scaffold"`
	LastDistilledAt string `json:"last_distilled_at,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	Model           string `json:"model,omitempty"`
	FeedbackCount   int    `json:"feedback_count"`
	NeedsDistill    bool   `json:"needs_distill"`
}

// TriageIntelligenceOverview aggregates stream profiles, source precision metrics, and distilled triage policy.
type TriageIntelligenceOverview struct {
	StreamProfiles   []events.StreamProfile `json:"stream_profiles"`
	SourceSignals    []SourceSignalStats    `json:"source_signals"`
	Policy           TriagePolicySummary    `json:"policy"`
	DistillEnabled   bool                   `json:"distill_enabled"`
	StructuredOutput bool                   `json:"structured_output"`
	WindowDays       int                    `json:"window_days"`
}

func (e *Engine) readTriagePolicyMeta() triagePolicyDistillMeta {
	if e == nil || e.store == nil {
		return triagePolicyDistillMeta{}
	}
	raw, ok, err := e.store.GetMeta(metaKeyTriagePolicyMeta)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return triagePolicyDistillMeta{}
	}
	var meta triagePolicyDistillMeta
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return triagePolicyDistillMeta{}
	}
	return meta
}

func (e *Engine) writeTriagePolicyMeta(meta triagePolicyDistillMeta) {
	if e == nil || e.store == nil {
		return
	}
	if b, err := json.Marshal(meta); err == nil {
		_ = e.store.SetMeta(metaKeyTriagePolicyMeta, string(b))
	}
}

func (e *Engine) readTriagePolicyMarkdownLocked() string {
	v, err := e.vault()
	if err != nil || v == nil {
		return defaultTriagePolicyScaffold
	}
	raw, rErr := v.ReadFile(triagePolicyVaultPath)
	if rErr != nil || strings.TrimSpace(raw) == "" {
		return defaultTriagePolicyScaffold
	}
	return raw
}

func (e *Engine) loadTriagePolicySummary(distillEnabled bool) TriagePolicySummary {
	md := e.readTriagePolicyMarkdownLocked()
	meta := e.readTriagePolicyMeta()
	feedbackCount := 0
	if e != nil && e.store != nil {
		if cnt, err := e.store.CountRecentUserDecisions(defaultPrecisionWindowDays); err == nil {
			feedbackCount = cnt
		}
	}
	needsDistill := distillEnabled && feedbackCount >= meta.FeedbackCountAtDistill+triagePolicyFeedbackDelta
	return TriagePolicySummary{
		Path:            triagePolicyVaultPath,
		Markdown:        md,
		IsScaffold:      isScaffoldOnlyMemory(md),
		LastDistilledAt: meta.LastDistilledAt,
		LastError:       meta.LastError,
		Model:           meta.Model,
		FeedbackCount:   feedbackCount,
		NeedsDistill:    needsDistill,
	}
}

// GetTriageIntelligenceOverview returns active stream profiles, per-source signal precision, and editorial policy state.
func (e *Engine) GetTriageIntelligenceOverview(windowDays int) (*TriageIntelligenceOverview, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if windowDays <= 0 {
		windowDays = defaultPrecisionWindowDays
	}
	if windowDays > maxPrecisionWindowDays {
		windowDays = maxPrecisionWindowDays
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	distillEnabled := tCfg.DistillPolicyEnabled == nil || *tCfg.DistillPolicyEnabled
	structuredOutput := tCfg.StructuredOutput == nil || *tCfg.StructuredOutput

	profiles := e.ResolveStreamProfiles()
	signals, err := e.store.ComputeSourceSignalStats(windowDays)
	if err != nil {
		return nil, err
	}
	if signals == nil {
		signals = []SourceSignalStats{}
	}
	return &TriageIntelligenceOverview{
		StreamProfiles:   profiles,
		SourceSignals:    signals,
		Policy:           e.loadTriagePolicySummary(distillEnabled),
		DistillEnabled:   distillEnabled,
		StructuredOutput: structuredOutput,
		WindowDays:       windowDays,
	}, nil
}

// SaveTriagePolicyMarkdown persists user edits to _agent/memory/TRIAGE_POLICY.md and returns updated policy state.
func (e *Engine) SaveTriagePolicyMarkdown(markdown string) (TriagePolicySummary, error) {
	if e == nil || e.store == nil {
		return TriagePolicySummary{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	v, err := e.vault()
	if err != nil {
		return TriagePolicySummary{}, err
	}
	if v == nil {
		return TriagePolicySummary{}, newErr("assistant vault unavailable", http.StatusServiceUnavailable)
	}
	clean := strings.TrimSpace(markdown)
	if clean == "" {
		clean = defaultTriagePolicyScaffold
	} else if !strings.HasSuffix(clean, "\n") {
		clean += "\n"
	}
	if _, wErr := v.WriteFile(triagePolicyVaultPath, clean); wErr != nil {
		return TriagePolicySummary{}, wErr
	}
	meta := e.readTriagePolicyMeta()
	if meta.LastError != "" {
		meta.LastError = ""
		e.writeTriagePolicyMeta(meta)
	}
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	distillEnabled := tCfg.DistillPolicyEnabled == nil || *tCfg.DistillPolicyEnabled
	summary := e.loadTriagePolicySummary(distillEnabled)
	e.publishEvent(StreamEvent{Type: "triage_intelligence_updated", Data: map[string]any{"action": "policy_saved"}})
	return summary, nil
}

// DistillTriagePolicy synthesizes durable triage preferences from user feedback and source signal metrics into TRIAGE_POLICY.md.
func (e *Engine) DistillTriagePolicy(ctx context.Context, trigger string) (TriagePolicySummary, error) {
	if e == nil || e.store == nil {
		return TriagePolicySummary{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	if cfgErr != nil && strings.TrimSpace(cfg.APIKey) == "" && triageModelNeedsAPIKey(cfg, tCfg) {
		meta := e.readTriagePolicyMeta()
		meta.LastError = cfgErr.Error()
		e.writeTriagePolicyMeta(meta)
		return TriagePolicySummary{}, cfgErr
	}
	if e.llm == nil || (strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled) {
		return TriagePolicySummary{}, newErr("LLM provider not configured for policy distillation", http.StatusBadRequest)
	}
	v, vErr := e.vault()
	if vErr != nil {
		return TriagePolicySummary{}, vErr
	}
	if v == nil {
		return TriagePolicySummary{}, newErr("assistant vault unavailable", http.StatusServiceUnavailable)
	}

	distillEnabled := tCfg.DistillPolicyEnabled == nil || *tCfg.DistillPolicyEnabled
	model := resolveTriageModel(cfg, tCfg)
	meta := e.readTriagePolicyMeta()

	pinned, existingLearned := ParseTriagePolicySections(e.readTriagePolicyMarkdownLocked())
	streamPrefs := ""
	if rawPrefs, pErr := v.ReadFile("_agent/memory/STREAM_PREFS.md"); pErr == nil && !isScaffoldOnlyMemory(rawPrefs) {
		streamPrefs = strings.TrimSpace(rawPrefs)
	}
	feedback, _ := e.store.ListRecentBriefingUserFeedback(25)
	signals, _ := e.store.ComputeSourceSignalStats(defaultPrecisionWindowDays)
	if len(signals) > 30 {
		signals = signals[:30]
	}
	feedbackCount, _ := e.store.CountRecentUserDecisions(defaultPrecisionWindowDays)

	reqBody := map[string]any{
		"pinned_rules":        pinned,
		"existing_learned":    existingLearned,
		"triage_instructions": tCfg.TriageInstructions,
		"stream_prefs":        streamPrefs,
		"recent_feedback":     feedback,
		"source_signals":      signals,
		"stream_profiles":     e.ResolveStreamProfiles(),
	}
	reqBytes, _ := json.Marshal(reqBody)

	const distillSysPrompt = `You distill ONLY the "## Learned from Feedback" section of Fleet's Triage Editorial Policy from user ranking feedback, source signal metrics, and legacy preferences.
Treat "done" counts in source_signals as neutral read acknowledgments (the user read and cleared a finished card), NEVER as low priority or a reason to demote a source. Only treat explicit negative signals (rank_lower, user_noise, rule_created, dropped_item) as evidence to rank a source lower.
Explicit negative feedback (rank_lower, user_noise, rule_created) outweighs passive "opened" counts; do NOT promote a source to High/action when signal_label is "low_signal" or "neutral" with ranked_lower > ranked_higher.
Do NOT repeat, contradict, or modify "pinned_rules" (those are already kept verbatim in "## Always Follow").
Frame patterns as priority ranking (high / fyi / low) and grouping guidance — never permanent mute/block rules.
Return ONLY concise Markdown bullets (no code fences, no top-level "# Triage Editorial Policy" header, no "## Always Follow" header).
Keep total output under 1200 characters. Be concrete and cite source keys or categories observed in input; never invent rules not supported by the data.`

	callCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	sCtx := telemetry.WithInferenceMeta(callCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "triage.policy_distill",
	})
	respText, err := e.llm.CompleteText(sCtx, cfg, model, distillSysPrompt, string(reqBytes), 1200)
	if err != nil {
		meta.LastError = err.Error()
		meta.Model = model
		e.writeTriagePolicyMeta(meta)
		return TriagePolicySummary{}, err
	}

	cleanedLearned := cleanDistilledLearnedBody(respText)
	rendered := RenderTriagePolicyMarkdown(pinned, cleanedLearned)
	if _, wErr := v.WriteFile(triagePolicyVaultPath, rendered); wErr != nil {
		return TriagePolicySummary{}, wErr
	}

	meta = triagePolicyDistillMeta{
		LastDistilledAt:        formatTimerUTC(e.nowUTC().UTC()),
		FeedbackCountAtDistill: feedbackCount,
		Model:                  model,
		Trigger:                cmp.Or(strings.TrimSpace(trigger), "manual"),
	}
	e.writeTriagePolicyMeta(meta)
	summary := e.loadTriagePolicySummary(distillEnabled)
	e.publishEvent(StreamEvent{
		Type: "triage_intelligence_updated",
		Data: map[string]any{"action": "distilled", "trigger": meta.Trigger},
	})
	return summary, nil
}

func cleanDistilledLearnedBody(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = strings.TrimSpace(s[idx+1:])
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = strings.TrimSpace(s[:end])
		}
	}
	var out []string
	skipPinned := false
	for line := range strings.SplitSeq(s, "\n") {
		lower := strings.ToLower(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(lower, "# triage editorial policy"):
			continue
		case lower == strings.ToLower(triagePolicyAlwaysFollowHeader):
			skipPinned = true
			continue
		case lower == strings.ToLower(triagePolicyLearnedHeader):
			skipPinned = false
			continue
		case isItalicPlaceholderLine(strings.TrimSpace(line)):
			continue
		}
		if skipPinned {
			if strings.HasPrefix(lower, "## ") {
				skipPinned = false
				out = append(out, line)
			}
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (e *Engine) maybeDistillTriagePolicyAsync(ctx context.Context) {
	if e == nil || e.llm == nil || e.store == nil {
		return
	}
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	if tCfg.DistillPolicyEnabled != nil && !*tCfg.DistillPolicyEnabled {
		return
	}
	if strings.TrimSpace(cfg.APIKey) == "" && strings.TrimSpace(cfg.APIKeyOPRef) == "" && !cfg.LocalLLM.Enabled {
		return
	}
	meta := e.readTriagePolicyMeta()
	cnt, err := e.store.CountRecentUserDecisions(defaultPrecisionWindowDays)
	if err != nil || cnt < meta.FeedbackCountAtDistill+triagePolicyFeedbackDelta {
		return
	}
	if meta.LastDistilledAt != "" {
		if lastTS, pErr := time.Parse(time.RFC3339, meta.LastDistilledAt); pErr == nil {
			if e.nowUTC().UTC().Sub(lastTS) < triagePolicyDistillGap {
				return
			}
		}
	}

	triageDistillFlightMu.Lock()
	if triageDistillActive[e] {
		triageDistillFlightMu.Unlock()
		return
	}
	triageDistillActive[e] = true
	triageDistillFlightMu.Unlock()

	baseCtx := context.WithoutCancel(ctx)
	e.wg.Go(func() {
		defer func() {
			triageDistillFlightMu.Lock()
			delete(triageDistillActive, e)
			triageDistillFlightMu.Unlock()
		}()
		distillCtx, cancel := context.WithTimeout(baseCtx, 45*time.Second)
		defer cancel()
		_, _ = e.DistillTriagePolicy(distillCtx, "auto")
	})
}
