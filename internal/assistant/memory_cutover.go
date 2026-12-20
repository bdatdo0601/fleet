package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	metaKeyMemoryV2CutoverDone = "memory_v2_cutover_done"
	legacyCutoverArchivePath   = "_agent/memory/archive/legacy-pre-v2-cutover.md"
)

// RunLegacyMemoryCutover performs a one-time idempotent migration of legacy REFLECTIONS.md and
// OBSERVATIONS.md into memory.db (scope="assistant") after writing a lossless git-committed archive.
func (e *Engine) RunLegacyMemoryCutover(ctx context.Context) (int, error) {
	if e == nil || e.store == nil {
		return 0, nil
	}
	if val, ok, _ := e.store.GetMeta(metaKeyMemoryV2CutoverDone); ok && val == "1" {
		return 0, nil
	}
	v, err := e.vault()
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	refl, _ := v.ReadFile("_agent/memory/REFLECTIONS.md")
	obs, _ := v.ReadFile("_agent/memory/OBSERVATIONS.md")
	hasRefl := strings.TrimSpace(refl) != "" && !isScaffoldOnlyMemory(refl)
	hasObs := strings.TrimSpace(obs) != "" && !isScaffoldOnlyMemory(obs)
	if !hasRefl && !hasObs {
		_ = e.store.SetMeta(metaKeyMemoryV2CutoverDone, "1")
		return 0, nil
	}

	cfg := e.Config()
	var archiveContent string
	if existing, rErr := v.ReadFile(legacyCutoverArchivePath); rErr == nil && strings.TrimSpace(existing) != "" {
		archiveContent = existing
	} else {
		var archive strings.Builder
		fmt.Fprintf(&archive, "# Legacy Observational Memory Archive (%s)\n\n", time.Now().UTC().Format(time.RFC3339))
		if hasRefl {
			archive.WriteString("## Legacy REFLECTIONS.md\n\n" + strings.TrimSpace(refl) + "\n\n")
		}
		if hasObs {
			archive.WriteString("## Legacy OBSERVATIONS.md\n\n" + strings.TrimSpace(obs) + "\n\n")
		}
		archiveContent = archive.String()
		if _, err := v.WriteFile(legacyCutoverArchivePath, archiveContent); err != nil {
			return 0, err
		}
		v.MaybeGitCommitContext(ctx, cfg.GitAutoCommit, "assistant: archive legacy observational memory before v2 cutover")
	}

	extracted := 0
	if v2, ok := e.deps.(MemoryV2Deps); ok && canRunBackgroundLLM(cfg) {
		n, extErr := e.extractLegacyArchiveMemories(ctx, cfg, v2, archiveContent)
		if extErr != nil {
			return 0, extErr
		}
		extracted = n
	}
	_ = e.store.SetMeta(metaKeyMemoryV2CutoverDone, "1")
	e.log().Info("completed legacy observational memory cutover", "archive", legacyCutoverArchivePath, "extracted", extracted)
	return extracted, nil
}

func (e *Engine) extractLegacyArchiveMemories(ctx context.Context, cfg Config, v2 MemoryV2Deps, archiveContent string) (int, error) {
	sys := `Convert legacy personal assistant notes (REFLECTIONS.md / OBSERVATIONS.md) into structured long-term memories as a JSON array.
Each element: {"scope":"assistant","key":"short-slug","kind":"preference|feedback|project|reference|commitment|person","tier":"always|searchable","summary":"<=180 chars","body":"concise durable fact"}.
Skip obsolete or duplicate items. Return [] if empty.`
	model := cmp.Or(strings.TrimSpace(cfg.Models.Observer), strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	cCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "memory_cutover",
		Stream: "memory_cutover.extract",
	})
	raw, llmErr := e.completeTextWithFallback(cCtx, cfg, model, sys, archiveContent, 4096)
	if llmErr != nil {
		return 0, fmt.Errorf("legacy cutover extraction failed: %w", llmErr)
	}
	items := parseExtractedMemories(raw)
	writes := make([]memory.ReconcileWrite, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Key) == "" || strings.TrimSpace(it.Body) == "" {
			continue
		}
		writes = append(writes, memory.ReconcileWrite{
			Scope:   "assistant",
			Key:     it.Key,
			Kind:    cmp.Or(strings.TrimSpace(it.Kind), "reference"),
			Tier:    it.Tier,
			Summary: it.Summary,
			Body:    it.Body,
			Source:  "legacy_cutover",
			Reason:  "migrated_from_legacy_vault",
			Evidence: []memory.AddEvidenceParams{{
				SourceKind: "vault_file",
				SessionID:  "vault:" + legacyCutoverArchivePath,
				Excerpt:    truncateText(strings.TrimSpace(it.Summary), 240),
			}},
		})
	}
	if len(writes) == 0 {
		return 0, nil
	}
	res, rErr := v2.MemoryReconcile(writes)
	if rErr != nil {
		return 0, fmt.Errorf("legacy cutover reconcile failed: %w", rErr)
	}
	extracted := 0
	for _, r := range res {
		if r.Action == "created" || r.Action == "updated" {
			extracted++
		}
	}
	return extracted, nil
}
