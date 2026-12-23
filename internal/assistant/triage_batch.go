package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	triageMaxLLMBatchSize   = 8
	triageMinBatchMaxTokens = 4096
	triageMaxBatchMaxTokens = 8192
)

func triageMaxTokensForBatch(n int) int {
	return min(max(2400+n*500, triageMinBatchMaxTokens), triageMaxBatchMaxTokens)
}

func triageModelMaxTokens(cfg Config, model string) int {
	maxOut := ModelContextWindow(cfg, model)
	if cfg.LocalLLM.Enabled && strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "local/") {
		local := normalizeLocalLLMConfig(cfg.LocalLLM)
		if local.NumCtx > 0 && (maxOut <= 0 || local.NumCtx < maxOut) {
			maxOut = local.NumCtx
		}
	}
	return maxOut
}

func triageBatchMaxTokens(cfg Config, model string, n int) int {
	budget := triageMaxTokensForBatch(n)
	if modelMax := triageModelMaxTokens(cfg, model); modelMax > 0 && budget > modelMax {
		return modelMax
	}
	return budget
}

func isSplittableStage2Error(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "returned truncated content") ||
		strings.Contains(msg, "returned empty content") ||
		strings.Contains(msg, "invalid json")
}

type stage1ChunkPlan struct {
	directCards   []resolvedTriageCard
	synthItems    []stage2LLMRequestPacket
	enrichPackets []DigestPacket
	recheckBriefs []BriefingItem
	urgentEnrich  []DigestPacket
	enrichGoals   map[string]string
	recheckGoals  map[string]string
	urgentGoals   map[string]string
	deferCount    int
	autoCount     int
	digestIDs     []string
	summaryItems  []digestSummaryEntry
}

func (e *Engine) planStage1Chunk(
	chunk []stage2LLMRequestPacket,
	routes map[string]triageRouteDecision,
	tCfg EventTriageConfig,
	nowISO string,
) stage1ChunkPlan {
	plan := stage1ChunkPlan{
		enrichGoals:  make(map[string]string),
		recheckGoals: make(map[string]string),
		urgentGoals:  make(map[string]string),
		digestIDs:    make([]string, 0, len(chunk)),
		summaryItems: make([]digestSummaryEntry, 0, len(chunk)),
	}
	for _, item := range chunk {
		pkt := item.Packet
		plan.digestIDs = append(plan.digestIDs, pkt.ID)
		rt, ok := routes[pkt.ID]
		if !ok {
			rt = fallbackRouteDecision(item)
		}
		e.recordRouterDecisionTrace(pkt, rt, nowISO)
		e.routeItemIntoPlan(&plan, item, rt, tCfg, nowISO)
	}
	return plan
}

func (e *Engine) routeItemIntoPlan(plan *stage1ChunkPlan, item stage2LLMRequestPacket, rt triageRouteDecision, tCfg EventTriageConfig, nowISO string) {
	pkt := item.Packet
	ch := cmp.Or(item.Constraints.ForceChannel, rt.Channel, pkt.SuggestedChannel, "general")
	addSummary := func(outcome, reason, briefingID string) {
		plan.summaryItems = append(plan.summaryItems, digestSummaryEntry{
			DigestID:   pkt.ID,
			Category:   pkt.Category,
			Title:      cmp.Or(cleanEventText(pkt.Title), cleanEventText(pkt.Summary), pkt.Subject, pkt.ID),
			Subject:    pkt.Subject,
			Outcome:    outcome,
			Reason:     truncateText(strings.TrimSpace(reason), 140),
			BriefingID: briefingID,
		})
	}
	switch rt.Route {
	case triageRouteDefer:
		if pkt.DeferCount >= tCfg.MaxDefers {
			plan.synthItems = append(plan.synthItems, item)
			addSummary("briefed", rt.Reason, rt.TargetBriefingID)
			return
		}
		plan.deferCount++
		addSummary("deferred", cmp.Or(rt.WaitFor, rt.Reason), rt.TargetBriefingID)
		plan.directCards = append(plan.directCards, resolvedTriageCard{
			Packet: pkt, ActiveBrief: item.ActiveBrief, Correlation: item.Correlation, Channel: ch,
			Decision: triageDecisionItem{
				DigestID: pkt.ID, Action: "defer", NotifyMode: "silent",
				DeferMinutes: cmp.Or(rt.DeferMinutes, 15), WaitFor: cmp.Or(rt.WaitFor, "additional context"),
				OnTimeout: cmp.Or(rt.OnTimeout, "surface"), Reason: rt.Reason,
				ActorType: cmp.Or(rt.ActorType, ActorTypeSystem), ActorID: cmp.Or(rt.ActorID, "router"),
			},
		})
	case triageRouteResolve:
		plan.autoCount++
		addSummary("resolved", cmp.Or(rt.ResolutionReason, rt.Reason), rt.TargetBriefingID)
		plan.directCards = append(plan.directCards, resolvedTriageCard{
			Packet: pkt, ActiveBrief: item.ActiveBrief, Correlation: item.Correlation, Channel: ch,
			Decision: triageDecisionItem{
				DigestID: pkt.ID, Action: "resolve_briefing", NotifyMode: "silent",
				TargetBriefingID: rt.TargetBriefingID, ResolutionReason: cmp.Or(rt.ResolutionReason, rt.Reason),
				Reason: rt.Reason, ActorType: cmp.Or(rt.ActorType, ActorTypeSystem), ActorID: cmp.Or(rt.ActorID, "router"),
			},
		})
	case triageRouteEscalateTopic:
		addSummary("escalated", rt.Reason, rt.TargetBriefingID)
		plan.directCards = append(plan.directCards, resolvedTriageCard{
			Packet: pkt, ActiveBrief: item.ActiveBrief, Correlation: item.Correlation, Channel: ch, MatchedTopic: rt.MatchedTopicID,
			Decision: triageDecisionItem{
				DigestID: pkt.ID, Action: "escalate_topic", NotifyMode: "notify", Urgency: "action", PriorityScore: 85,
				Headline: pkt.Title, Summary: pkt.Summary, MatchedTopicID: rt.MatchedTopicID,
				Reason: rt.Reason, ActorType: cmp.Or(rt.ActorType, ActorTypeSystem), ActorID: cmp.Or(rt.ActorID, "router"),
			},
		})
	case triageRouteEnrichDigest:
		sev := strings.ToLower(strings.TrimSpace(pkt.Severity))
		goal := cmp.Or(rt.WorkerGoal, rt.Reason, "Inspect external context")
		addSummary("enriching", goal, rt.TargetBriefingID)
		if sev == "error" || sev == "critical" {
			plan.synthItems = append(plan.synthItems, item)
			plan.urgentEnrich = append(plan.urgentEnrich, pkt)
			plan.urgentGoals[pkt.ID] = goal
		} else {
			plan.enrichPackets = append(plan.enrichPackets, pkt)
			plan.enrichGoals[pkt.ID] = goal
		}
	case triageRouteRecheckBriefing:
		target := item.ActiveBrief
		if target == nil && rt.TargetBriefingID != "" {
			target = e.getLiveBriefingByID(rt.TargetBriefingID)
		}
		if target != nil {
			goal := cmp.Or(rt.WorkerGoal, rt.Reason, "Verify latest status")
			addSummary("rechecking", goal, target.ID)
			plan.recheckBriefs = append(plan.recheckBriefs, *target)
			plan.recheckGoals[target.ID] = goal
			_ = e.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeUpdatedBriefing, "", cmp.Or(rt.ActorType, ActorTypeSystem)+":router", cmp.Or(rt.Reason, "queued recheck"), nowISO)
		} else {
			goal := cmp.Or(rt.WorkerGoal, rt.Reason, "Inspect external context")
			addSummary("enriching", goal, "")
			plan.enrichPackets = append(plan.enrichPackets, pkt)
			plan.enrichGoals[pkt.ID] = goal
		}
	default:
		addSummary("briefed", rt.Reason, rt.TargetBriefingID)
		plan.synthItems = append(plan.synthItems, item)
	}
}

func (e *Engine) resolveUrgentRecheckTargets(plan *stage1ChunkPlan, sweepKeyToBriefing map[string]string) {
	for _, pkt := range plan.urgentEnrich {
		bid := sweepKeyToBriefing[pkt.TraceKey]
		var target *BriefingItem
		if bid != "" {
			target = e.getLiveBriefingByID(bid)
		}
		if target == nil && pkt.TraceKey != "" {
			target, _, _ = e.store.FindLiveBriefingTrackByTraceKey(pkt.TraceKey)
		}
		if target != nil {
			plan.recheckBriefs = append(plan.recheckBriefs, *target)
			plan.recheckGoals[target.ID] = cmp.Or(plan.urgentGoals[pkt.ID], "Inspect external context")
		}
	}
}

func (e *Engine) runStage2TriageBatches(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	stage2Queue []stage2LLMRequestPacket,
	candMap map[string]Topic,
	candTopics []map[string]any,
	mode string,
	force bool,
	now time.Time,
	notifyByChannel map[string]*triageChannelNotifySummary,
	sweepKeyToBriefing map[string]string,
	sweepBundleToBriefing map[string]string,
	st *TriageStatus,
) (int, error) {
	nowISO := formatTimerUTC(now.UTC())
	var (
		reviewed        int
		lastErr         error
		allSummaryItems = make([]digestSummaryEntry, 0, len(stage2Queue))
	)

	for start := 0; start < len(stage2Queue); start += triageMaxLLMBatchSize {
		end := min(start+triageMaxLLMBatchSize, len(stage2Queue))
		chunk := slices.Clone(stage2Queue[start:end])

		activeBoard, _ := e.store.ListLiveBriefingItems("")
		e.hydrateBriefingAttachedSessions(activeBoard)
		corrRules, _ := e.store.ListCorrelationRules()
		lessons, _ := e.store.ListRecentGroupingLessons(6)
		userCtx := e.buildTriageUserContext()
		var sourceStats []SourceSignalStats
		if e.store != nil {
			sourceStats, _ = e.store.ComputeSourceSignalStats(defaultPrecisionWindowDays)
		}

		e.enrichStage2QueueWithCorrelation(ctx, cfg, tCfg, chunk, activeBoard, corrRules, lessons)
		routes, rErr := e.routeStage1Batch(ctx, cfg, tCfg, chunk, candTopics, activeBoard, sourceStats, now)
		if rErr != nil {
			lastErr = rErr
			st.LastError = rErr.Error()
			remaining := slices.Clone(chunk)
			if end < len(stage2Queue) {
				tail := slices.Clone(stage2Queue[end:])
				e.enrichStage2QueueWithCorrelation(ctx, cfg, tCfg, tail, activeBoard, corrRules, lessons)
				remaining = append(remaining, tail...)
			}
			e.handleStage2TriageFailure(ctx, remaining, mode, rErr, now)
			break
		}

		plan := e.planStage1Chunk(chunk, routes, tCfg, nowISO)

		if len(plan.directCards) > 0 {
			e.executeTriageCardsBatch(ctx, cfg, tCfg, plan.directCards, candMap, mode, force, now, notifyByChannel, sweepKeyToBriefing, sweepBundleToBriefing, st)
		}
		if len(plan.synthItems) > 0 {
			synthCards := e.synthesizeStage3Batch(ctx, cfg, tCfg, plan.synthItems, routes, userCtx, lessons, sourceStats, now)
			if len(synthCards) > 0 {
				e.executeTriageCardsBatch(ctx, cfg, tCfg, synthCards, candMap, mode, force, now, notifyByChannel, sweepKeyToBriefing, sweepBundleToBriefing, st)
				for i := range plan.summaryItems {
					if plan.summaryItems[i].BriefingID != "" {
						continue
					}
					for _, sc := range synthCards {
						if sc.Packet.ID == plan.summaryItems[i].DigestID {
							plan.summaryItems[i].BriefingID = sweepKeyToBriefing[sc.Packet.TraceKey]
							break
						}
					}
				}
			}
			e.resolveUrgentRecheckTargets(&plan, sweepKeyToBriefing)
		}
		if len(plan.enrichPackets) > 0 {
			_, _ = e.EnqueueDigestEnrichJobs(ctx, plan.enrichPackets, plan.enrichGoals, "pre-surface enrichment")
			st.InvestigatedCount += len(plan.enrichPackets)
		}
		if len(plan.recheckBriefs) > 0 {
			_, _ = e.EnqueueBriefingWorkerJobWithGoals(ctx, plan.recheckBriefs, briefingRecheckSource, "router recheck", plan.recheckGoals)
			st.InvestigatedCount += len(plan.recheckBriefs)
		}
		allSummaryItems = append(allSummaryItems, plan.summaryItems...)
		reviewed += len(chunk)
	}

	if reviewed > 0 && lastErr == nil {
		e.appendCollapsedDigestSummaryMessage(allSummaryItems)
	}
	return reviewed, lastErr
}

func (e *Engine) recordRouterDecisionTrace(pkt DigestPacket, rt triageRouteDecision, nowISO string) {
	if e == nil || e.store == nil {
		return
	}
	meta := map[string]any{"route": rt.Route}
	if rt.JevProb > 0 {
		meta["jev_prob"] = rt.JevProb
		meta["jev_margin"] = rt.JevMargin
	}
	if rt.WorkerGoal != "" {
		meta["worker_goal"] = rt.WorkerGoal
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:     pkt.ID,
		BriefingID:   rt.TargetBriefingID,
		Stage:        DecisionStageTriage,
		Outcome:      "route:" + rt.Route,
		ActorType:    cmp.Or(rt.ActorType, ActorTypeSystem),
		ActorID:      cmp.Or(rt.ActorID, "router"),
		Reason:       rt.Reason,
		TrustVerdict: map[bool]string{true: TrustVerdictTrusted, false: TrustVerdictUntrusted}[pkt.Trusted],
		ChannelID:    normalizeDigestChannel(cmp.Or(rt.Channel, pkt.SuggestedChannel)),
		Metadata:     meta,
		CreatedAt:    nowISO,
	})
}
