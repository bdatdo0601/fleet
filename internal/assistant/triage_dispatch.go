package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type resolvedTriageCard struct {
	Packet           DigestPacket
	Decision         triageDecisionItem
	ActiveBrief      *BriefingItem
	Correlation      CorrelationResult
	Channel          string
	MatchedTopic     string
	ResultBriefingID string
}

type triageChannelNotifySummary struct {
	Titles          []string
	DigestIDs       []string
	BriefingIDs     []string
	Decision        NotificationDecision
	ActorType       string
	ActorID         string
	DiscordMirrored bool
}

func (e *Engine) applyIntraSweepCorrelation(card *resolvedTriageCard, sweepKeyToBriefing map[string]string) {
	if card == nil || card.Decision.TargetBriefingID != "" || len(card.Correlation.EntityKeys) == 0 || len(sweepKeyToBriefing) == 0 {
		return
	}
	act := strings.ToLower(strings.TrimSpace(card.Decision.Action))
	if act == "digest_only" || act == "defer" || act == "resolve_briefing" {
		return
	}
	for _, ek := range card.Correlation.EntityKeys {
		bid, ok := sweepKeyToBriefing[strings.ToLower(ek.Key)]
		if !ok || bid == "" {
			continue
		}
		brief, err := e.store.GetBriefingItem(bid)
		if err != nil || brief == nil || !isLiveBriefingState(brief.State) {
			continue
		}
		if isBriefingExcludedForPacket(e.store, *brief, keyStringSet(card.Correlation.EntityKeys), card.Packet.TraceKey, card.Correlation.NeverGroupKinds, 0) {
			continue
		}
		if !card.Packet.Trusted && brief.Trusted && ek.Kind != "gh_pr" && ek.Kind != "gh_branch" && ek.Kind != "gh_commit" && ek.Kind != "custom" {
			continue
		}
		card.Decision.TargetBriefingID = brief.ID
		card.ActiveBrief = brief
		if act == "create_briefing" {
			card.Decision.Action = "update_briefing"
		}
		card.Correlation.LinkSource = LinkSourceDeterministic
		card.Correlation.Confidence = 1.0
		card.Correlation.MatchedKeys = appendUniqueString(card.Correlation.MatchedKeys, ek.Key)
		return
	}
}

func (e *Engine) applyIntraSweepBundle(card *resolvedTriageCard, sweepBundleToBriefing map[string]string, tCfg EventTriageConfig) {
	if card == nil || card.Decision.TargetBriefingID != "" || len(sweepBundleToBriefing) == 0 {
		return
	}
	bundleKey := strings.ToLower(strings.TrimSpace(card.Decision.BundleKey))
	if bundleKey == "" {
		return
	}
	act := strings.ToLower(strings.TrimSpace(card.Decision.Action))
	if act != "create_briefing" && act != "update_briefing" && act != "research_briefing" {
		return
	}
	bid, ok := sweepBundleToBriefing[bundleKey]
	if !ok || bid == "" {
		return
	}
	brief := e.getLiveBriefingByID(bid)
	if brief == nil {
		return
	}
	if isBriefingExcludedForPacket(e.store, *brief, keyStringSet(card.Correlation.EntityKeys), card.Packet.TraceKey, card.Correlation.NeverGroupKinds, 0) {
		return
	}
	gCfg := normalizeBriefingGroupingConfig(tCfg.Grouping)
	if !card.Packet.Trusted && brief.Trusted && gCfg.UntrustedSemanticMode == UntrustedSemanticSuggestOnly {
		card.Decision.LinkDecision = "suggest"
		card.Decision.SuggestBriefingID = brief.ID
		card.Decision.SuggestReason = cmp.Or(card.Decision.SuggestReason, card.Decision.Reason, "Suggested bundle link (untrusted source)")
		return
	}
	card.Decision.TargetBriefingID = brief.ID
	card.ActiveBrief = brief
	if act == "create_briefing" {
		card.Decision.Action = "update_briefing"
	}
	card.Correlation.LinkSource = LinkSourceLLM
	card.Correlation.Confidence = 0.85
}

func (e *Engine) executeTriageCardsBatch(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	cards []resolvedTriageCard,
	candMap map[string]Topic,
	mode string,
	force bool,
	now time.Time,
	notifyByChannel map[string]*triageChannelNotifySummary,
	sweepKeyToBriefing map[string]string,
	sweepBundleToBriefing map[string]string,
	st *TriageStatus,
) {
	_ = mode
	_ = force
	nowISO := formatTimerUTC(now.UTC())
	for i := range cards {
		card := cards[i]
		e.applyIntraSweepCorrelation(&card, sweepKeyToBriefing)
		if strings.TrimSpace(card.Decision.BundleKey) == "" && card.Packet.Archetype == events.ArchetypeRollingDigest && card.Packet.RollingKey != "" {
			card.Decision.BundleKey = "rolling:" + card.Packet.RollingKey
		}
		e.applyIntraSweepBundle(&card, sweepBundleToBriefing, tCfg)
		e.applySingleTriageCard(ctx, cfg, tCfg, &card, candMap, now, nowISO, notifyByChannel, st)
		if card.ResultBriefingID != "" {
			for _, ek := range card.Correlation.EntityKeys {
				sweepKeyToBriefing[strings.ToLower(ek.Key)] = card.ResultBriefingID
			}
			if card.Packet.TraceKey != "" {
				sweepKeyToBriefing[strings.ToLower(card.Packet.TraceKey)] = card.ResultBriefingID
			}
			if bk := strings.ToLower(strings.TrimSpace(card.Decision.BundleKey)); bk != "" && sweepBundleToBriefing != nil && sweepBundleToBriefing[bk] == "" {
				sweepBundleToBriefing[bk] = card.ResultBriefingID
			}
		}
	}
}

func (e *Engine) executeTriageDecisions(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	cards []resolvedTriageCard,
	candMap map[string]Topic,
	mode string,
	force bool,
	now time.Time,
	st *TriageStatus,
) {
	notifyByChannel := make(map[string]*triageChannelNotifySummary)
	sweepKeyToBriefing := make(map[string]string)
	sweepBundleToBriefing := make(map[string]string)
	e.executeTriageCardsBatch(ctx, cfg, tCfg, cards, candMap, mode, force, now, notifyByChannel, sweepKeyToBriefing, sweepBundleToBriefing, st)
	e.emitRolledUpTriageNotifications(ctx, cfg, notifyByChannel, now)
	e.PruneLiveBriefingBoard(now)
}

func (e *Engine) applySingleTriageCard(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	card *resolvedTriageCard,
	candMap map[string]Topic,
	now time.Time,
	nowISO string,
	notifyByChannel map[string]*triageChannelNotifySummary,
	st *TriageStatus,
) {
	pkt := card.Packet
	dec := card.Decision
	chID := e.resolveWritableChannelID(cmp.Or(card.Channel, dec.Channel, pkt.SuggestedChannel, "general"))
	actorType := cmp.Or(dec.ActorType, ActorTypeSystem)
	actorID := cmp.Or(dec.ActorID, "triage")

	switch strings.ToLower(strings.TrimSpace(dec.Action)) {
	case "digest_only":
		_ = e.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeDigestOnly, dec.RuleID, actorType+":"+actorID, cmp.Or(dec.Reason, "digest_only"), nowISO)
		e.recordTriageDecisionTrace(pkt, dec, TriageOutcomeDigestOnly, chID, "", "", 0, nowISO)
		return

	case "defer":
		mins := dec.DeferMinutes
		if mins <= 0 {
			mins = 15
		}
		if mins > 240 {
			mins = 240
		}
		deferUntil := formatTimerUTC(now.UTC().Add(time.Duration(mins) * time.Minute))
		onTimeout := cmp.Or(dec.OnTimeout, "re_evaluate")
		_ = e.store.MarkDigestDeferred(pkt.ID, deferUntil, dec.WaitFor, onTimeout, actorType+":"+actorID, cmp.Or(dec.Reason, "deferred"), nowISO)
		st.DeferredCount++
		e.recordTriageDecisionTrace(pkt, dec, TriageOutcomeDeferred, chID, "", "", 0, nowISO)
		return

	case "resolve_briefing":
		target := e.findBriefingTargetForCard(*card)
		if target != nil {
			reason := cmp.Or(dec.ResolutionReason, dec.Reason, "Resolved from Digest "+pkt.ID)
			resolved, rErr := e.store.ResolveBriefingItem(target.ID, BriefingStateResolved, actorType+":"+actorID, reason, pkt.ID)
			if rErr == nil {
				e.markBriefingTracksDone(resolved.ID, pkt.TraceKey, cmp.Or(pkt.Title, reason), nowISO)
				if fresh, fErr := e.store.GetBriefingItem(resolved.ID); fErr == nil && fresh != nil {
					resolved = *fresh
				}
				e.refreshBriefingSeedMessages(resolved.ID)
				e.closeLinkedTopicsForBriefing(ctx, resolved.ID)
				_ = e.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeResolvedBriefing, dec.RuleID, actorType+":"+actorID, reason, nowISO)
				st.HandledCount++
				e.recordTriageDecisionTrace(pkt, dec, TriageOutcomeResolvedBriefing, resolved.ChannelID, resolved.ID, "", 0, nowISO)
				e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "resolved", "id": resolved.ID, "item": resolved}})
				return
			}
		}
		_ = e.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeDigestOnly, dec.RuleID, actorType+":"+actorID, "no_active_briefing_to_resolve", nowISO)
		e.recordTriageDecisionTrace(pkt, dec, TriageOutcomeDigestOnly, chID, "", "", 0, nowISO)
		return

	case "escalate_topic":
		e.executeEscalateTopicCard(ctx, cfg, tCfg, card, candMap, chID, now, nowISO, notifyByChannel, st)
		return

	case "research_briefing", "update_briefing", "create_briefing":
		e.executeBriefingMutationCard(ctx, cfg, tCfg, card, chID, now, nowISO, notifyByChannel, st)
		return

	default:
		dec.Action = "create_briefing"
		card.Decision = dec
		e.executeBriefingMutationCard(ctx, cfg, tCfg, card, chID, now, nowISO, notifyByChannel, st)
	}
}

func (e *Engine) getLiveBriefingByID(id string) *BriefingItem {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil
	}
	if b, err := e.store.GetBriefingItem(cleanID); err == nil && b != nil && isLiveBriefingState(b.State) {
		return b
	}
	return nil
}

func (e *Engine) findBriefingTargetForCard(card resolvedTriageCard) *BriefingItem {
	if b := e.getLiveBriefingByID(card.Decision.TargetBriefingID); b != nil {
		return b
	}
	if _, lastPayload, _ := extractEscalationRawMeta(card.Packet); lastPayload != nil {
		if b := e.getLiveBriefingByID(strVal(lastPayload["briefing_id"])); b != nil {
			return b
		}
	}
	if card.Packet.SessionID != "" {
		if owner, err := e.store.GetSessionOwner(card.Packet.SessionID); err == nil && owner != nil && owner.OwnerKind == SessionOwnerKindBriefing {
			if b := e.getLiveBriefingByID(owner.OwnerID); b != nil {
				return b
			}
		}
	}
	if card.ActiveBrief != nil && isLiveBriefingState(card.ActiveBrief.State) {
		return card.ActiveBrief
	}
	if card.Packet.TraceKey != "" || (card.Packet.Subject != "" && !sharedSubject(card.Packet.Subject)) {
		if b, err := e.store.FindMatchingActiveBriefing(card.Packet.TraceKey, card.Packet.Category, card.Packet.Subject); err == nil && b != nil {
			return b
		}
	}
	return nil
}

func resolveBriefingTTLHours(tCfg EventTriageConfig, category, urgency string) string {
	switch strings.ToLower(strings.TrimSpace(urgency)) {
	case "action":
		return ""
	case "low":
		return formatTimerUTC(time.Now().UTC().Add(6 * time.Hour))
	}
	cat := strings.ToLower(strings.TrimSpace(category))
	hrs := tCfg.FYIttlHoursByCategory[cat]
	if hrs <= 0 {
		hrs = tCfg.FYIttlHoursByCategory["other"]
	}
	if hrs <= 0 {
		hrs = 24
	}
	return formatTimerUTC(time.Now().UTC().Add(time.Duration(hrs) * time.Hour))
}

type preparedBriefingMutation struct {
	urgency      string
	score        int
	headline     string
	facts        []string
	loops        []PacketOpenLoop
	replaceLoops bool
	targetState  string
	nextCheckAt  string
	isResearch   bool
}

func resolvePreparedUrgencyAndScore(pkt DigestPacket, rawUrgency string, rawScore int) (string, int) {
	urgency := cmp.Or(strings.ToLower(strings.TrimSpace(rawUrgency)), "fyi")
	if urgency != "action" && urgency != "low" {
		urgency = "fyi"
	}
	if rawScore > 0 {
		return urgency, rawScore
	}
	if urgency == "low" {
		return urgency, 15
	}
	return urgency, fallbackPriorityScoreForPacket(pkt, urgency)
}

func prepareBriefingMutation(pkt DigestPacket, dec triageDecisionItem, tCfg EventTriageConfig, now time.Time) preparedBriefingMutation {
	isResearch := dec.Action == "research_briefing"
	urgency, score := resolvePreparedUrgencyAndScore(pkt, dec.Urgency, dec.PriorityScore)
	headline := polishBriefingHeadline(dec.Headline)
	if headline == "" && pkt.PacketSummary != nil {
		headline = polishBriefingHeadline(pkt.PacketSummary.Headline)
	}
	headline = cmp.Or(headline, polishBriefingHeadline(pkt.Title), strings.TrimSpace(pkt.Title))
	rawFacts := dec.Facts
	var loops []PacketOpenLoop
	replaceLoops := false
	if dec.OpenLoops != nil {
		replaceLoops = true
		loops = dedupeOpenLoops(dec.OpenLoops)
	} else if pkt.PacketSummary != nil {
		loops = dedupeOpenLoops(pkt.PacketSummary.OpenLoops)
	}
	if pkt.PacketSummary != nil && len(rawFacts) == 0 {
		rawFacts = pkt.PacketSummary.Facts
	}
	facts := polishBriefingFacts(rawFacts, headline, maxBriefingNewFacts)

	targetState := BriefingStateActive
	if len(loops) > 0 && urgency == "action" {
		for _, l := range loops {
			if strings.EqualFold(l.Owner, "user") {
				targetState = BriefingStateNeedsInput
				break
			}
		}
	}

	nextCheckAt := ""
	if isResearch || dec.WatchCondition != "" || dec.NextCheckMinutes > 0 {
		mins := dec.NextCheckMinutes
		if mins <= 0 && len(tCfg.WatchBackoffMinutes) > 0 {
			mins = tCfg.WatchBackoffMinutes[0]
		}
		if mins > 0 {
			nextCheckAt = formatTimerUTC(now.UTC().Add(time.Duration(mins) * time.Minute))
		}
		if dec.WatchCondition != "" {
			targetState = BriefingStateWatching
		}
	}
	return preparedBriefingMutation{
		urgency:      urgency,
		score:        score,
		headline:     headline,
		facts:        facts,
		loops:        loops,
		replaceLoops: replaceLoops,
		targetState:  targetState,
		nextCheckAt:  nextCheckAt,
		isResearch:   isResearch,
	}
}

func applyAgentBriefingOverrides(pkt DigestPacket, targetState, urgency *string) {
	lastRaw, lastPayload, _ := extractEscalationRawMeta(pkt)
	switch lastRaw.EventType {
	case "agent.waiting_dwell":
		*targetState = BriefingStateNeedsInput
		*urgency = "action"
	case "agent.handoff":
		hs := strings.ToLower(strings.TrimSpace(strVal(lastPayload["status"])))
		if hs == "blocked" || hs == "needs_input" {
			*targetState = BriefingStateNeedsInput
			*urgency = "action"
		}
	}
}

func (e *Engine) persistBriefingMutation(
	tCfg EventTriageConfig,
	target *BriefingItem,
	pkt DigestPacket,
	dec triageDecisionItem,
	prep preparedBriefingMutation,
	chID, nowISO string,
) (BriefingItem, string, error) {
	keptLinks := filterPacketExternalLinksByKeptItems(pkt, dec.KeepItemIndices)
	if target != nil {
		role := BriefingDigestRoleUpdated
		outcome := TriageOutcomeUpdatedBriefing
		if prep.isResearch {
			role = BriefingDigestRoleResearch
		}
		trusted := target.Trusted && pkt.Trusted
		headlinePatch := polishBriefingHeadline(dec.Headline)
		if headlinePatch == "" && strings.TrimSpace(target.Headline) == "" {
			headlinePatch = prep.headline
		}
		effectiveHeadline := cmp.Or(headlinePatch, target.Headline)
		summaryPatch := polishBriefingSummary(dec.Summary, effectiveHeadline)
		if summaryPatch == "" && strings.TrimSpace(target.Summary) == "" {
			summaryPatch = polishBriefingSummary(pkt.Summary, effectiveHeadline)
		}
		factsToSave := prep.facts
		if pkt.Archetype != events.ArchetypeRollingDigest {
			effectiveSummary := cmp.Or(summaryPatch, target.Summary)
			factsToSave = polishBriefingFactsWithSummary(factsToSave, effectiveHeadline, effectiveSummary, maxBriefingNewFacts)
		}
		saved, err := e.store.UpdateBriefingFromTriage(target.ID, BriefingUpdatePatch{
			ChannelID:       chID,
			Archetype:       pkt.Archetype,
			RollingKey:      pkt.RollingKey,
			Urgency:         prep.urgency,
			State:           prep.targetState,
			PriorityScore:   prep.score,
			PriorityReason:  dec.PriorityReason,
			Headline:        headlinePatch,
			Summary:         summaryPatch,
			LiveStatus:      dec.LiveStatus,
			SuggestedAction: dec.SuggestedAction,
			Facts:           factsToSave,
			ReplaceFacts:    dec.ReplaceFacts,
			OpenLoops:       prep.loops,
			ReplaceLoops:    prep.replaceLoops,
			WatchCondition:  dec.WatchCondition,
			NextCheckAt:     prep.nextCheckAt,
			WatchMaxChecks:  tCfg.WatchMaxChecks,
			ExpiresAt:       resolveBriefingTTLHours(tCfg, pkt.Category, prep.urgency),
			ExternalLinks:   keptLinks,
			Bindings:        pkt.Bindings,
			Trusted:         &trusted,
			UntrustedEvents: pkt.UntrustedEvents,
			Severity:        pkt.Severity,
			GroupKey:        cmp.Or(normalizeExplicitGroupKey(dec.GroupKey), target.GroupKey, derivePacketGroupKey(pkt)),
			GroupLabel:      cmp.Or(dec.GroupLabel, target.GroupLabel, derivePacketGroupLabel(pkt)),
		}, pkt.ID, role)
		return saved, outcome, err
	}
	createdSummary := cmp.Or(polishBriefingSummary(dec.Summary, prep.headline), polishBriefingSummary(pkt.Summary, prep.headline))
	createdFacts := prep.facts
	if pkt.Archetype != events.ArchetypeRollingDigest {
		createdFacts = polishBriefingFactsWithSummary(createdFacts, prep.headline, createdSummary, maxBriefingNewFacts)
	}
	saved, err := e.store.CreateBriefingItem(BriefingItem{
		ChannelID:       chID,
		TraceKey:        pkt.TraceKey,
		Category:        pkt.Category,
		Archetype:       pkt.Archetype,
		RollingKey:      pkt.RollingKey,
		Subject:         pkt.Subject,
		Severity:        pkt.Severity,
		Trusted:         pkt.Trusted,
		GroupKey:        cmp.Or(normalizeExplicitGroupKey(dec.GroupKey), derivePacketGroupKey(pkt)),
		GroupLabel:      cmp.Or(dec.GroupLabel, derivePacketGroupLabel(pkt)),
		State:           prep.targetState,
		Urgency:         prep.urgency,
		PriorityScore:   prep.score,
		PriorityReason:  dec.PriorityReason,
		Headline:        prep.headline,
		Summary:         createdSummary,
		LiveStatus:      dec.LiveStatus,
		SuggestedAction: dec.SuggestedAction,
		Facts:           createdFacts,
		OpenLoops:       prep.loops,
		ExternalLinks:   keptLinks,
		Bindings:        pkt.Bindings,
		UntrustedEvents: pkt.UntrustedEvents,
		WatchCondition:  dec.WatchCondition,
		NextCheckAt:     prep.nextCheckAt,
		WatchMaxChecks:  tCfg.WatchMaxChecks,
		ExpiresAt:       resolveBriefingTTLHours(tCfg, pkt.Category, prep.urgency),
		CreatedAt:       nowISO,
		UpdatedAt:       nowISO,
	}, pkt.ID, BriefingDigestRoleCreated)
	return saved, TriageOutcomeSurfaced, err
}

func (e *Engine) executeBriefingMutationCard(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	card *resolvedTriageCard,
	chID string,
	now time.Time,
	nowISO string,
	notifyByChannel map[string]*triageChannelNotifySummary,
	st *TriageStatus,
) {
	pkt := card.Packet
	target := e.resolveMutationTargetWithGuardrails(card, tCfg)
	dec := card.Decision
	sanitizePreparedCardFields(&dec)
	prep := prepareBriefingMutation(pkt, dec, tCfg, now)
	applyAgentBriefingOverrides(pkt, &prep.targetState, &prep.urgency)

	savedBrief, outcome, err := e.persistBriefingMutation(tCfg, target, pkt, dec, prep, chID, nowISO)
	if err != nil {
		return
	}
	if suggested := e.resolveBriefingSuggestedActions(ctx, cfg, savedBrief, nil, dec.InvestigatePrompt); len(suggested) > 0 {
		if withActs, sErr := e.store.UpdateBriefingFromTriage(savedBrief.ID, BriefingUpdatePatch{
			SuggestedActions:        suggested,
			ReplaceSuggestedActions: true,
		}, "", ""); sErr == nil {
			savedBrief = withActs
		}
	}
	role := BriefingDigestRoleCreated
	if target != nil {
		role = BriefingDigestRoleUpdated
		if prep.isResearch {
			role = BriefingDigestRoleResearch
		}
	}
	savedBrief = e.syncBriefingTrackAndConsolidation(tCfg, savedBrief, target, pkt, dec, card.Correlation, role, nowISO)
	e.refreshBriefingSeedMessages(savedBrief.ID)
	card.ResultBriefingID = savedBrief.ID
	if pkt.SessionID != "" && savedBrief.ID != "" {
		_ = e.AttachSessionIfUnowned(pkt.SessionID, SessionOwnerKindBriefing, savedBrief.ID, "triage")
	}

	actorLabel := cmp.Or(dec.ActorType, ActorTypeSystem) + ":" + cmp.Or(dec.ActorID, "triage")
	_ = e.store.CommitDigestTriageOutcome(pkt.ID, outcome, dec.RuleID, actorLabel, cmp.Or(dec.Reason, prep.headline), nowISO)
	e.recordTriageDecisionTrace(pkt, dec, outcome, savedBrief.ChannelID, savedBrief.ID, "", 0, nowISO)
	st.DirectNotifiedCount++
	st.HandledCount++

	e.publishEvent(StreamEvent{
		Type: "briefing_updated",
		Data: map[string]any{"action": outcome, "id": savedBrief.ID, "item": savedBrief},
	})

	if prep.isResearch {
		_, _ = e.EnqueueBriefingWorkerJob(ctx, []BriefingItem{savedBrief}, briefingRecheckSource, cmp.Or(dec.WatchCondition, "triage_research"))
	}
	e.stageBriefingDelivery(cfg, tCfg, chID, savedBrief, pkt.ID, dec, notifyByChannel, now)
}

func (e *Engine) resolveMutationTargetWithGuardrails(card *resolvedTriageCard, tCfg EventTriageConfig) *BriefingItem {
	pkt := card.Packet
	dec := card.Decision
	target := e.findBriefingTargetForCard(*card)
	if target == nil && pkt.Archetype == events.ArchetypeRollingDigest && pkt.RollingKey != "" && e.store != nil {
		if board, bErr := e.store.ListLiveBriefingItems(""); bErr == nil {
			if hit := FindRollingDigestBriefing(board, pkt.RollingKey, pkt.Category); hit != nil && (pkt.Trusted || !hit.Trusted) {
				target = hit
				dec.TargetBriefingID = hit.ID
				dec.Action = "update_briefing"
				card.Decision = dec
				card.Correlation.LinkSource = LinkSourceDeterministic
				card.Correlation.TargetBriefing = hit
			}
		}
	}
	isDeterministicTarget := target != nil &&
		card.Correlation.LinkSource == LinkSourceDeterministic &&
		card.Correlation.TargetBriefing != nil &&
		card.Correlation.TargetBriefing.ID == target.ID
	if target == nil || isDeterministicTarget || strings.EqualFold(target.TraceKey, pkt.TraceKey) {
		return target
	}
	if isBriefingExcludedForPacket(e.store, *target, keyStringSet(card.Correlation.EntityKeys), pkt.TraceKey, card.Correlation.NeverGroupKinds, 0) {
		dec.TargetBriefingID = ""
		if dec.Action == "update_briefing" {
			dec.Action = "create_briefing"
		}
		card.Decision = dec
		return nil
	}
	if gCfg := normalizeBriefingGroupingConfig(tCfg.Grouping); !pkt.Trusted && target.Trusted && gCfg.UntrustedSemanticMode == UntrustedSemanticSuggestOnly {
		dec.LinkDecision = "suggest"
		dec.SuggestBriefingID = target.ID
		dec.SuggestReason = cmp.Or(dec.SuggestReason, dec.Reason, "Suggested semantic link (untrusted source)")
		dec.TargetBriefingID = ""
		if dec.Action == "update_briefing" {
			dec.Action = "create_briefing"
		}
		card.Decision = dec
		return nil
	}
	return target
}

func extractEscalationRawMeta(pkt DigestPacket) (DigestRawEvent, map[string]any, string) {
	if len(pkt.RawEvents) == 0 {
		return DigestRawEvent{}, nil, ""
	}
	lastRaw := pkt.RawEvents[len(pkt.RawEvents)-1]
	var lastPayload map[string]any
	if lastRaw.PayloadExcerpt != "" {
		_ = json.Unmarshal([]byte(lastRaw.PayloadExcerpt), &lastPayload)
	}
	rawTopicID := ""
	if lastPayload != nil {
		rawTopicID = strings.TrimSpace(strVal(lastPayload["topic_id"]))
	}
	return lastRaw, lastPayload, rawTopicID
}

func buildEscalationInboxDetails(pkt DigestPacket, dec triageDecisionItem, lastRaw DigestRawEvent, lastPayload map[string]any, chID string, resumed bool) (promptBody, inboxSource, origSource string) {
	promptBody = fmt.Sprintf("Triage escalated event packet `%s` (%s):\n**%s**\n%s",
		pkt.ID, pkt.Category, cmp.Or(dec.Headline, pkt.Title), cmp.Or(dec.Summary, pkt.Summary))
	inboxSource, origSource = "triage_escalate", "event"
	if lastRaw.EventType != "" {
		switch lastRaw.EventType {
		case "agent.handoff":
			inboxSource, origSource = "agent_handoff", "agent_handoff"
		case "agent.watch":
			inboxSource, origSource = "agent_watch", "agent_watch"
		default:
			if strings.HasSuffix(lastRaw.EventType, ".delegation") {
				inboxSource, origSource = "conversation_delegation", "conversation_delegation"
			}
		}
		switch {
		case lastRaw.EventType == "agent.handoff" || lastRaw.EventType == "agent.watch" || lastRaw.EventType == "agent.transition" || lastRaw.EventType == "agent.waiting_dwell" || strings.HasSuffix(lastRaw.EventType, ".delegation"):
			synEv := events.Event{
				ID:       lastRaw.RawEventID,
				Type:     lastRaw.EventType,
				Source:   lastRaw.Source,
				Actor:    lastRaw.Actor,
				Subject:  pkt.Subject,
				Title:    lastRaw.Title,
				Summary:  lastRaw.Summary,
				Severity: lastRaw.Severity,
				Payload:  lastPayload,
			}
			promptBody = buildEventInboxPromptWithTrust(synEv, chID, resumed, pkt.Trusted)
		case len(lastPayload) > 0:
			var extras []string
			for _, k := range []string{"last_assistant", "next_step", "message", "request", "reply_thread_ts", "send_tool"} {
				if v := strings.TrimSpace(strVal(lastPayload[k])); v != "" {
					extras = append(extras, k+": "+v)
				}
			}
			if conv, ok := lastPayload["conversation"].(map[string]any); ok {
				for _, k := range []string{"send_tool", "read_tool"} {
					if v := strings.TrimSpace(strVal(conv[k])); v != "" {
						extras = append(extras, k+": "+v)
					}
				}
			}
			if len(extras) > 0 {
				promptBody += "\n" + strings.Join(extras, "\n")
			}
		}
	}
	if !pkt.Trusted && !strings.Contains(promptBody, "<untrusted_event_data>") {
		promptBody = wrapUntrustedEventData(promptBody)
	}
	if !pkt.Trusted {
		inboxSource = "event"
	}
	return promptBody, inboxSource, origSource
}

func (e *Engine) executeEscalateTopicCard(
	_ context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	card *resolvedTriageCard,
	_ map[string]Topic,
	chID string,
	now time.Time,
	nowISO string,
	notifyByChannel map[string]*triageChannelNotifySummary,
	st *TriageStatus,
) {
	pkt := card.Packet
	dec := card.Decision
	lastRaw, lastPayload, fallbackTopicID := extractEscalationRawMeta(pkt)
	rawTopicID := cmp.Or(dec.MatchedTopicID, fallbackTopicID)
	routeRes := e.RouteDigestPacketToOngoingTopic(pkt, rawTopicID)
	if routeRes.Topic != nil {
		chID = routeRes.Topic.ChannelID
	}
	ch, top, err := e.resolveOrCreateTriageTopic(chID, pkt, dec, rawTopicID)
	if err != nil {
		return
	}
	e.attachPacketBindingsToTopic(top.ID, pkt)
	if pkt.SessionID != "" {
		_ = e.AttachSessionToTopic(pkt.SessionID, top.ID, "triage_escalate", false)
	}
	promptBody, inboxSource, origSource := buildEscalationInboxDetails(pkt, dec, lastRaw, lastPayload, ch.ID, top.ID != "")
	triggerIDs := collectPacketRawEventIDs(pkt)
	payload := map[string]any{
		"trigger_digest_id":  pkt.ID,
		"trigger_source":     origSource,
		"source":             origSource,
		"trigger_actor":      cmp.Or(dec.ActorType, ActorTypeSystem),
		"prompt":             promptBody,
		"title":              cmp.Or(dec.Headline, pkt.Title, top.Title),
		"topic_title":        top.Title,
		"topic_summary":      cmp.Or(dec.Summary, pkt.Summary, pkt.Title),
		"proactive_decision": "escalate",
	}
	if len(triggerIDs) > 0 {
		payload["trigger_event_ids"] = triggerIDs
	}
	if pkt.Severity == "critical" {
		payload["critical_system_alert"] = true
	}
	setPayloadEventTrust(payload, pkt.Trusted, pkt.EffectiveUntrustedEvents())
	attachSplitBindingsToPayload(payload, pkt.Bindings)

	inboxEv, _, qErr := e.store.EnqueueInboxTopic(ch.ID, top.ID, inboxSource, "triage:"+pkt.ID, payload, "")
	if qErr != nil {
		return
	}
	if origSource == "agent_watch" && pkt.SessionID != "" {
		e.routerMu.Lock()
		if e.waitingWatchAlerted == nil {
			e.waitingWatchAlerted = make(map[string]time.Time)
		}
		e.waitingWatchAlerted[pkt.SessionID] = now
		e.routerMu.Unlock()
	}

	target := e.findBriefingTargetForCard(*card)
	brief := e.upsertEscalationBriefing(target, ch, top, pkt, dec, nowISO)
	if brief.ID != "" {
		_ = e.store.LinkBriefingTopic(brief.ID, top.ID)
		role := BriefingDigestRoleCreated
		if target != nil {
			role = BriefingDigestRoleUpdated
		}
		brief = e.syncBriefingTrackAndConsolidation(tCfg, brief, target, pkt, dec, card.Correlation, role, nowISO)
		card.ResultBriefingID = brief.ID
	}
	if len(card.Correlation.EntityKeys) > 0 {
		e.bindNarrowKeysToTopic(top.ID, keyStringSet(card.Correlation.EntityKeys), pkt.Bindings)
	}
	actorLabel := cmp.Or(dec.ActorType, ActorTypeSystem) + ":" + cmp.Or(dec.ActorID, "triage")
	_ = e.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeEscalated, dec.RuleID, actorLabel, cmp.Or(dec.Reason, "escalated to topic "+top.ID), nowISO)
	e.recordTriageDecisionTrace(pkt, dec, TriageOutcomeEscalated, ch.ID, brief.ID, top.ID, inboxEv.ID, nowISO)
	st.InvestigatedCount++

	e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: ch.ID, TopicID: top.ID, Data: map[string]any{"digest_id": pkt.ID, "briefing_id": brief.ID}})
	e.notify()
	e.stageBriefingDelivery(cfg, tCfg, ch.ID, brief, pkt.ID, dec, notifyByChannel, now)
}

func (e *Engine) upsertEscalationBriefing(target *BriefingItem, ch Channel, top Topic, pkt DigestPacket, dec triageDecisionItem, nowISO string) BriefingItem {
	if target != nil {
		brief, _ := e.store.UpdateBriefingFromTriage(target.ID, BriefingUpdatePatch{
			ChannelID:      ch.ID,
			Urgency:        "action",
			State:          BriefingStateActive,
			PriorityScore:  max(dec.PriorityScore, 80),
			PriorityReason: dec.PriorityReason,
			Headline:       cmp.Or(dec.Headline, pkt.Title),
			Summary:        cmp.Or(dec.Summary, pkt.Summary),
			LiveStatus:     cmp.Or(dec.LiveStatus, "Escalated to topic"),
			Bindings:       pkt.Bindings,
			ExternalLinks:  pkt.ExternalLinks,
		}, pkt.ID, BriefingDigestRoleUpdated)
		return brief
	}
	brief, _ := e.store.CreateBriefingItem(BriefingItem{
		ChannelID:       ch.ID,
		TraceKey:        pkt.TraceKey,
		Category:        pkt.Category,
		Subject:         pkt.Subject,
		Severity:        pkt.Severity,
		Trusted:         pkt.Trusted,
		GroupKey:        cmp.Or(dec.GroupKey, "topic:"+top.ID),
		GroupLabel:      cmp.Or(dec.GroupLabel, derivePacketGroupLabel(pkt)),
		State:           BriefingStateActive,
		Urgency:         "action",
		PriorityScore:   max(dec.PriorityScore, 80),
		PriorityReason:  dec.PriorityReason,
		Headline:        cmp.Or(dec.Headline, pkt.Title),
		Summary:         cmp.Or(dec.Summary, pkt.Summary),
		LiveStatus:      cmp.Or(dec.LiveStatus, "Escalated to topic"),
		ExternalLinks:   pkt.ExternalLinks,
		Bindings:        pkt.Bindings,
		UntrustedEvents: pkt.EffectiveUntrustedEvents(),
		CreatedAt:       nowISO,
		UpdatedAt:       nowISO,
	}, pkt.ID, BriefingDigestRoleCreated)
	return brief
}

func (e *Engine) stageBriefingDelivery(
	cfg Config,
	tCfg EventTriageConfig,
	chID string,
	brief BriefingItem,
	digestID string,
	dec triageDecisionItem,
	notifyByChannel map[string]*triageChannelNotifySummary,
	now time.Time,
) {
	notifyMode := strings.ToLower(strings.TrimSpace(dec.NotifyMode))
	if notifyMode == "" || notifyMode == "silent" {
		return
	}
	respectQuiet := tCfg.RespectQuietHours == nil || *tCfg.RespectQuietHours
	quietNow := respectQuiet && inQuietHours(cfg.Events, now)
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, chID)
	viewingTarget, activeOther := e.resolveTurnPresenceState(now, chID, "", e.IsWebUserViewing(now))
	isUrgent := notifyMode == "urgent"
	var override *TurnAlertOverride
	if isUrgent {
		override = &TurnAlertOverride{Level: "urgent", Reason: "triage_urgent"}
	} else {
		override = &TurnAlertOverride{Level: "ping", Reason: "triage_notify"}
	}

	nd := evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindTurn,
		ChannelID:        chID,
		TriggerSource:    "event_digest",
		Actionable:       true,
		TimeSensitive:    isUrgent,
		Urgent:           isUrgent,
		FYI:              false,
		TurnStaticAllow:  true,
		TurnAlert:        override,
		HasDiscordCh:     true,
		MirrorAllowed:    true,
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		BaseReason:       "triage_" + notifyMode,
	}, cfg.Discord.AuthorizedUserID)

	sum := notifyByChannel[chID]
	if sum == nil {
		sum = &triageChannelNotifySummary{
			Decision:  nd,
			ActorType: cmp.Or(dec.ActorType, ActorTypeSystem),
			ActorID:   cmp.Or(dec.ActorID, "triage"),
		}
		notifyByChannel[chID] = sum
	}
	sum.Titles = append(sum.Titles, brief.Headline)
	if digestID != "" {
		sum.DigestIDs = append(sum.DigestIDs, digestID)
	}
	if brief.ID != "" {
		sum.BriefingIDs = append(sum.BriefingIDs, brief.ID)
	}
	if nd.Action == NotifyActionUrgent {
		sum.Decision = nd
	}
}

func (e *Engine) recordTriageDecisionTrace(
	pkt DigestPacket,
	dec triageDecisionItem,
	outcome, chID, briefingID, topicID string,
	inboxID int64,
	nowISO string,
) {
	if e == nil || e.store == nil {
		return
	}
	rawIDs := collectPacketRawEventIDs(pkt)
	trustVerdict := TrustVerdictTrusted
	if !pkt.Trusted {
		trustVerdict = TrustVerdictUntrusted
	}
	if len(rawIDs) == 0 {
		_, _ = e.store.RecordEventDecision(EventDecision{
			DigestID:     pkt.ID,
			BriefingID:   briefingID,
			TopicID:      topicID,
			InboxID:      inboxID,
			RuleID:       dec.RuleID,
			Stage:        DecisionStageTriage,
			Outcome:      outcome,
			ActorType:    cmp.Or(dec.ActorType, ActorTypeSystem),
			ActorID:      cmp.Or(dec.ActorID, "triage"),
			Reason:       cmp.Or(dec.Reason, outcome),
			TrustVerdict: trustVerdict,
			ChannelID:    chID,
			CreatedAt:    nowISO,
		})
		return
	}
	for _, eid := range rawIDs {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID:   eid,
			DigestID:     pkt.ID,
			BriefingID:   briefingID,
			TopicID:      topicID,
			InboxID:      inboxID,
			RuleID:       dec.RuleID,
			Stage:        DecisionStageTriage,
			Outcome:      outcome,
			ActorType:    cmp.Or(dec.ActorType, ActorTypeSystem),
			ActorID:      cmp.Or(dec.ActorID, "triage"),
			Reason:       cmp.Or(dec.Reason, outcome),
			TrustVerdict: trustVerdict,
			ChannelID:    chID,
			CreatedAt:    nowISO,
		})
	}
}

func collectPacketRawEventIDs(pkt DigestPacket) []int64 {
	var out []int64
	seen := make(map[int64]bool, len(pkt.RawEvents))
	for _, re := range pkt.RawEvents {
		if re.RawEventID > 0 && !seen[re.RawEventID] {
			seen[re.RawEventID] = true
			out = append(out, re.RawEventID)
		}
	}
	if pkt.LatestEventID > 0 && !seen[pkt.LatestEventID] {
		out = append(out, pkt.LatestEventID)
	}
	slices.Sort(out)
	return out
}

func derivePacketGroupLabel(pkt DigestPacket) string {
	cat := strings.ToLower(strings.TrimSpace(pkt.Category))
	switch cat {
	case "github":
		if pkt.Repo != "" {
			return "GitHub · " + pkt.Repo
		}
		return "GitHub"
	case "slack":
		for _, b := range pkt.Bindings {
			if b.Provider == "slack" && b.ChannelName != "" {
				return "Slack · #" + strings.TrimPrefix(b.ChannelName, "#")
			}
		}
		return "Slack"
	default:
		return deriveCategoryGroupLabel(cat)
	}
}
