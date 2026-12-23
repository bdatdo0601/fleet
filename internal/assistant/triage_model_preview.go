package assistant

// BuildTriageSystemPrompt returns the combined Stage 1 Router + Stage 3 Synthesizer system prompt preview.
func BuildTriageSystemPrompt(cfg Config, tCfg EventTriageConfig) string {
	_ = cfg
	norm := normalizeEventTriageConfig(tCfg)
	return "=== STAGE 1: ROUTER ===\n" + buildStage1RouterSystemPrompt() +
		"\n\n=== STAGE 3: SYNTHESIZER & RANKER ===\n" + buildStage3SynthesizerSystemPrompt(norm)
}

// GetTriageSystemPromptPreview returns the exact Stage 1 + Stage 3 prompts plus resolved model settings.
func (e *Engine) GetTriageSystemPromptPreview() map[string]any {
	cfg := e.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	return map[string]any{
		"system_prompt":          BuildTriageSystemPrompt(cfg, tCfg),
		"router_prompt":          buildStage1RouterSystemPrompt(),
		"synthesizer_prompt":     buildStage3SynthesizerSystemPrompt(tCfg),
		"triage_instructions":    tCfg.TriageInstructions,
		"model":                  resolveTriageModel(cfg, tCfg),
		"compaction_model":       resolveCompactionModel(cfg, tCfg),
		"research_model":         resolveResearchModel(cfg, tCfg),
		"worker_max_tool_rounds": tCfg.WorkerMaxToolRounds,
		"worker_batch_size":      tCfg.WorkerBatchSize,
		"suggest_rules":          tCfg.SuggestRules != nil && *tCfg.SuggestRules,
		"structured_output":      tCfg.StructuredOutput == nil || *tCfg.StructuredOutput,
		"distill_policy_enabled": tCfg.DistillPolicyEnabled == nil || *tCfg.DistillPolicyEnabled,
		"stream_profiles_count":  len(e.ResolveStreamProfiles()),
	}
}
