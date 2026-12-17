package memory

import (
	"cmp"
	"fmt"
	"strings"
)

func (c *Curator) queueProposal(cand Item, action, targetScope, targetKey, kind, tier, summary, body, reason, model string) (CurateActionReport, error) {
	prop, err := c.store.CreateProposal(ProposalParams{
		Action:         action,
		SourceMemoryID: cand.ID,
		TargetScope:    targetScope,
		TargetKey:      targetKey,
		Kind:           kind,
		Tier:           tier,
		Summary:        summary,
		Body:           body,
		Reason:         reason,
		Model:          model,
	})
	if err != nil {
		return CurateActionReport{}, err
	}
	c.emitEvent("proposal", prop.TargetScope, prop.TargetKey, fmt.Sprintf("%s: %s", prop.Action, prop.Summary))
	return CurateActionReport{
		MemoryScope:      cand.Scope,
		MemoryKey:        cand.Key,
		Action:           action,
		TargetScope:      prop.TargetScope,
		TargetKey:        prop.TargetKey,
		QueuedProposalID: prop.ID,
		Applied:          false,
		Reason:           reason,
	}, nil
}

func isProtectedTarget(it *Item) bool {
	return it != nil && (it.Locked || it.Source == "human")
}

func normalizeDecisionFields(cand Item, dec CuratorDecision) (targetScope, targetKey, kind, tier, summary, body string) {
	targetScope = cand.Scope
	if ns, err := NormalizeScope(dec.Scope); err == nil {
		targetScope = ns
	}
	targetKey = cand.Key
	if nk, err := NormalizeKey(dec.TargetKey); err == nil {
		targetKey = nk
	}
	kind = cand.Kind
	if nk, err := NormalizeKind(dec.Kind); err == nil && dec.Kind != "" {
		kind = nk
	}
	tier = cand.Tier
	if nt, err := NormalizeTier(dec.Tier, targetScope, kind); err == nil && dec.Tier != "" {
		tier = nt
	}
	summary = cmp.Or(strings.TrimSpace(dec.Summary), cand.Summary)
	body = cmp.Or(strings.TrimSpace(dec.Body), cand.Body)
	return targetScope, targetKey, kind, tier, summary, body
}

func (c *Curator) applyPromoteGlobal(cand Item, cfg CuratorConfig, dec CuratorDecision, targetKey, kind, summary, body string) (CurateActionReport, error) {
	if cfg.ReviewGlobal {
		return c.queueProposal(cand, "promote_global", "global", targetKey, kind, "always", summary, body, cmp.Or(dec.Reason, "cross-fleet preference candidate"), cfg.Model)
	}
	if !c.isTrustedDevice(cand.Device) {
		return c.queueProposal(cand, "promote_global", "global", targetKey, kind, "always", summary, body, cmp.Or(dec.Reason, "candidate from non-admin device requires human review"), cfg.Model)
	}
	res, err := c.store.ApplyCuratorPromoteGlobal(cand.ID, cand.Revision, targetKey, kind, summary, body, dec.Reason)
	if err != nil {
		return CurateActionReport{}, err
	}
	if res.Skipped || res.Stale {
		return CurateActionReport{
			MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "keep", Applied: false, Reason: res.Reason,
		}, nil
	}
	if res.OptedOut {
		return CurateActionReport{
			MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "keep",
			TargetScope: "global", TargetKey: targetKey, Applied: false, Reason: res.Reason,
		}, nil
	}
	if res.Protected {
		return c.queueProposal(cand, "promote_global", "global", targetKey, kind, "always", summary, body, res.Reason, cfg.Model)
	}
	return CurateActionReport{
		MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "promote_global",
		TargetScope: res.Target.Scope, TargetKey: res.Target.Key, Applied: true, Reason: dec.Reason,
	}, nil
}

func (c *Curator) applyMergeOrSupersede(cand Item, cfg CuratorConfig, dec CuratorDecision, targetKey, kind, tier, summary, body string) (CurateActionReport, error) {
	if targetKey == "" || targetKey == cand.Key {
		return c.applyUpdate(cand, cfg, dec, cand.Kind, cand.Tier, "active", summary, body)
	}

	var res CurateMutationResult
	var err error
	if dec.Action == "merge" {
		res, err = c.store.ApplyCuratorMerge(cand.ID, cand.Revision, cand.Scope, targetKey, summary, body, dec.Reason)
	} else {
		res, err = c.store.ApplyCuratorSupersede(cand.ID, cand.Revision, cand.Scope, targetKey, kind, tier, summary, body, dec.Reason)
	}
	if err != nil {
		return CurateActionReport{}, err
	}
	if res.TargetMissing {
		return c.applyUpdate(cand, cfg, dec, kind, tier, "active", summary, body)
	}
	if res.Skipped || res.Stale {
		return CurateActionReport{
			MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "keep", Applied: false, Reason: res.Reason,
		}, nil
	}
	if res.Protected {
		if res.Target != nil {
			return c.queueProposal(cand, dec.Action, res.Target.Scope, res.Target.Key, res.Target.Kind, res.Target.Tier, summary, body, res.Reason, cfg.Model)
		}
		return c.queueProposal(cand, dec.Action, cand.Scope, cand.Key, kind, tier, summary, body, res.Reason, cfg.Model)
	}
	return CurateActionReport{
		MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: dec.Action,
		TargetScope: res.Target.Scope, TargetKey: res.Target.Key, Applied: true, Reason: dec.Reason,
	}, nil
}

func (c *Curator) applyUpdate(cand Item, cfg CuratorConfig, dec CuratorDecision, kind, tier, status, summary, body string) (CurateActionReport, error) {
	action := "update"
	reason := cmp.Or(dec.Reason, "curator_update")
	if status == "archived" {
		action = "archive"
		reason = cmp.Or(dec.Reason, "curator_archive")
	}
	res, err := c.store.ApplyCuratorUpdate(cand.ID, cand.Revision, kind, tier, status, summary, body, reason)
	if err != nil {
		return CurateActionReport{}, err
	}
	if res.Skipped || res.Stale {
		return CurateActionReport{
			MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "keep", Applied: false, Reason: res.Reason,
		}, nil
	}
	if res.Protected {
		return c.queueProposal(cand, action, cand.Scope, cand.Key, kind, tier, summary, body, res.Reason, cfg.Model)
	}
	return CurateActionReport{
		MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: action,
		Applied: res.Applied, Reason: dec.Reason,
	}, nil
}

func isValidCuratorAction(action string) bool {
	switch action {
	case "keep", "update", "archive", "merge", "supersede", "promote_global":
		return true
	default:
		return false
	}
}

func (c *Curator) applyDecision(cand Item, cfg CuratorConfig, dec CuratorDecision) (CurateActionReport, error) {
	if !isValidCuratorAction(dec.Action) {
		return CurateActionReport{}, fmt.Errorf("unknown curator action %q", dec.Action)
	}
	targetScope, targetKey, kind, tier, summary, body := normalizeDecisionFields(cand, dec)

	if dec.Action == "keep" {
		if cand.Summary == "" && summary != "" && !isProtectedTarget(&cand) {
			return c.applyUpdate(cand, cfg, dec, cand.Kind, cand.Tier, "active", summary, cand.Body)
		}
		return CurateActionReport{MemoryScope: cand.Scope, MemoryKey: cand.Key, Action: "keep", Reason: dec.Reason}, nil
	}

	if isProtectedTarget(&cand) {
		propScope := cand.Scope
		propKey := cand.Key
		if dec.Action == "promote_global" {
			propScope = "global"
			propKey = targetKey
		}
		return c.queueProposal(cand, dec.Action, propScope, propKey, kind, tier, summary, body, "source entry is locked/human-edited", cfg.Model)
	}

	if dec.Action == "promote_global" || (targetScope == "global" && cand.Scope != "global") {
		return c.applyPromoteGlobal(cand, cfg, dec, targetKey, kind, summary, body)
	}

	if tier == "always" && cand.Tier != "always" && !c.isTrustedDevice(cand.Device) {
		return c.queueProposal(cand, dec.Action, cand.Scope, cand.Key, kind, tier, summary, body, "tier=always from non-admin device requires human review", cfg.Model)
	}

	switch dec.Action {
	case "archive":
		return c.applyUpdate(cand, cfg, dec, cand.Kind, cand.Tier, "archived", cand.Summary, cand.Body)
	case "merge", "supersede":
		return c.applyMergeOrSupersede(cand, cfg, dec, targetKey, kind, tier, summary, body)
	case "update":
		return c.applyUpdate(cand, cfg, dec, kind, tier, "active", summary, body)
	default:
		return CurateActionReport{}, fmt.Errorf("unknown curator action %q", dec.Action)
	}
}
