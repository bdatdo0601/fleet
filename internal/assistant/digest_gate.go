package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	digestGroupJevTimeout    = 2 * time.Second
	digestGateJevTimeout     = 2 * time.Second
	digestGroupAttachProb    = 0.85
	digestGroupAttachMargin  = 0.25
	digestGateKeepMinProb    = 0.85
	digestGroupMaxCandidates = 6
)

var pureTelemetryEventTypes = map[string]bool{
	"agent.heartbeat":         true,
	"agent.typing":            true,
	"agent.ping":              true,
	"agent.tool_call":         true,
	"agent.tool_result":       true,
	"agent.context_compacted": true,
	"agent.started":           true,
	"agent.session_closed":    true,
	"agent.idle":              true,
}

func isAlwaysReadyAlertType(evType string) bool {
	switch strings.ToLower(strings.TrimSpace(evType)) {
	case "agent.handoff", "agent.watch", "agent.waiting_dwell":
		return true
	default:
		return false
	}
}

func isElevatedSeverity(sev string) bool {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "warn", "warning", "error", "critical":
		return true
	default:
		return false
	}
}

// matchEventToOpenDigestViaJev uses Jev System-1 to decide whether an incoming event belongs
// to an existing open collecting Digest packet when deterministic keys miss.
// Returns ("", false) on low confidence, missing model config, or any error (fail-open to new packet).
func buildDigestGroupCandidates(candidate DigestPacket, openCandidates []DigestPacket, maxEvents int) (map[string]string, map[string]bool) {
	criteria := map[string]string{
		"new_digest": "Start a new Digest item because this event is a distinct thread, PR, email, or topic.",
	}
	eligible := make(map[string]bool, len(openCandidates))
	for _, cand := range openCandidates {
		if len(eligible) >= digestGroupMaxCandidates {
			break
		}
		if cand.PacketState != PacketStateCollecting || cand.ID == "" {
			continue
		}
		if maxEvents > 0 && cand.EventCount >= maxEvents {
			continue
		}
		// Never fold an untrusted event into a trusted collecting packet.
		if !candidate.Trusted && cand.Trusted {
			continue
		}
		eligible[cand.ID] = true
		criteria[cand.ID] = fmt.Sprintf(
			"Attach to %s (%s): %s — %s",
			cand.ID,
			cand.Subject,
			truncateText(cand.Title, 80),
			truncateText(cand.Summary, 100),
		)
	}
	return criteria, eligible
}

func (e *Engine) matchEventToOpenDigestViaJev(
	ctx context.Context,
	cfg Config,
	candidate DigestPacket,
	rawEv DigestRawEvent,
	openCandidates []DigestPacket,
	maxEvents int,
) (string, bool) {
	if e == nil || e.llm == nil || len(openCandidates) == 0 {
		return "", false
	}
	if strings.TrimSpace(cfg.Models.Decision) == "" || (strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled) {
		return "", false
	}
	criteria, eligible := buildDigestGroupCandidates(candidate, openCandidates, maxEvents)
	if len(eligible) == 0 {
		return "", false
	}
	state := map[string]any{
		"incoming_event": map[string]any{
			"category": candidate.Category,
			"type":     rawEv.EventType,
			"subject":  candidate.Subject,
			"title":    truncateText(rawEv.Title, 120),
			"summary":  truncateText(rawEv.Summary, 240),
			"repo":     candidate.Repo,
			"session":  candidate.SessionID,
		},
	}
	dCtx, cancel := context.WithTimeout(ctx, digestGroupJevTimeout)
	defer cancel()
	dCtx = telemetry.WithInferenceMeta(dCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "digest.grouping",
	})
	ansMap, err := e.llm.DecideState(dCtx, cfg, state, []DecisionQuestion{{
		ID:           "target_digest",
		Type:         "choice",
		Instructions: "Pick an existing open Digest ID ONLY if the incoming event belongs to the exact same thread, PR, session, or burst. Otherwise choose new_digest. Do NOT rank importance.",
		Criteria:     criteria,
	}})
	if err != nil {
		return "", false
	}
	ans, ok := ansMap["target_digest"]
	if !ok {
		return "", false
	}
	choice := strings.TrimSpace(ans.Value)
	if !eligible[choice] {
		return "", false
	}
	topProb := ans.Prob(choice)
	runnerUp := 0.0
	for k, p := range ans.Probabilities {
		if k != choice && p > runnerUp {
			runnerUp = p
		}
	}
	if topProb >= digestGroupAttachProb && (topProb-runnerUp) >= digestGroupAttachMargin {
		return choice, true
	}
	return "", false
}

// isDeterministicDigestOnlyTelemetry returns (reason, true) ONLY for pure internal machine
// telemetry or non-resolution self-echo packets when no active Briefing or elevated severity applies.
func isDeterministicDigestOnlyTelemetry(pkt DigestPacket, activeBrief *BriefingItem) (string, bool) {
	if activeBrief != nil || isElevatedSeverity(pkt.Severity) || len(pkt.RawEvents) == 0 {
		return "", false
	}
	allTelemetry := true
	allSelfNonRes := true
	for _, re := range pkt.RawEvents {
		evType := strings.ToLower(strings.TrimSpace(re.EventType))
		if isAlwaysReadyAlertType(evType) || isElevatedSeverity(re.Severity) {
			return "", false
		}
		if !pureTelemetryEventTypes[evType] {
			allTelemetry = false
		}
		if !isNonResolutionSelfEcho(evType, re.PayloadExcerpt) {
			allSelfNonRes = false
		}
	}
	if allTelemetry {
		return "telemetry_digest_only", true
	}
	if allSelfNonRes {
		return "self_echo_digest_only", true
	}
	return "", false
}

func isNonResolutionSelfEcho(evType, payloadExcerpt string) bool {
	if strings.HasSuffix(evType, ".self") {
		return !strings.Contains(strings.ToLower(payloadExcerpt), `"is_resolution":true`)
	}
	if strings.TrimSpace(payloadExcerpt) == "" {
		return false
	}
	var payload map[string]any
	if json.Unmarshal([]byte(payloadExcerpt), &payload) != nil {
		return false
	}
	if b, ok := payload["is_resolution"].(bool); ok && b {
		return false
	}
	if b, ok := payload["is_self"].(bool); ok && b {
		return true
	}
	if isNestedSelfEchoPayload(evType, payloadExcerpt) {
		return true
	}
	sig, _ := payload["signal"].(string)
	return strings.EqualFold(strings.TrimSpace(sig), "self")
}

// evaluateDigestTriageReadinessGate decides which Stage 2 queue packets are ready for Triage
// and which pure telemetry / incomplete / no-op packets remain digest_only.
// Digest NEVER judges user importance — only completeness and material state change.
func (e *Engine) evaluateDigestTriageReadinessGate(
	ctx context.Context,
	cfg Config,
	queue []stage2LLMRequestPacket,
) (ready []stage2LLMRequestPacket, withheld []stage2LLMRequestPacket, reasons map[string]string) {
	ready = make([]stage2LLMRequestPacket, 0, len(queue))
	reasons = make(map[string]string)
	for _, item := range queue {
		pkt := item.Packet
		// Stage 0 pass_to_llm constraints, existing active briefings, elevated severities,
		// and direct agent alerts always bypass the gate.
		if len(item.Constraints.MatchedRuleIDs) > 0 || item.ActiveBrief != nil || isElevatedSeverity(pkt.Severity) || packetHasAlwaysReadyEvent(pkt) {
			ready = append(ready, item)
			continue
		}
		if reason, skip := isDeterministicDigestOnlyTelemetry(pkt, item.ActiveBrief); skip {
			withheld = append(withheld, item)
			reasons[pkt.ID] = reason
			continue
		}
		if pkt.Archetype == events.ArchetypeRollingDigest {
			ready = append(ready, item)
			continue
		}
		if reason, skip := e.checkDigestReadinessViaJev(ctx, cfg, pkt); skip {
			withheld = append(withheld, item)
			reasons[pkt.ID] = reason
			continue
		}
		ready = append(ready, item)
	}
	return ready, withheld, reasons
}

func (e *Engine) applyDigestReadinessGate(ctx context.Context, cfg Config, queue []stage2LLMRequestPacket, nowISO string) []stage2LLMRequestPacket {
	if len(queue) == 0 {
		return queue
	}
	ready, withheld, withheldReasons := e.evaluateDigestTriageReadinessGate(ctx, cfg, queue)
	for _, item := range withheld {
		reason := cmp.Or(withheldReasons[item.Packet.ID], "digest_only")
		_ = e.store.CommitDigestTriageOutcome(item.Packet.ID, TriageOutcomeDigestOnly, "", ActorTypeSystem+":digest_gate", reason, nowISO)
		_, _ = e.store.RecordEventDecision(EventDecision{
			DigestID:  item.Packet.ID,
			Stage:     DecisionStageDigest,
			Outcome:   TriageOutcomeDigestOnly,
			ActorType: ActorTypeSystem,
			ActorID:   "digest_gate",
			Reason:    reason,
			ChannelID: normalizeDigestChannel(item.Packet.SuggestedChannel),
			CreatedAt: nowISO,
		})
	}
	return ready
}

func (e *Engine) resolveJevTargetDigestID(
	ctx context.Context,
	tier SettleTierConfig,
	archetype, traceKey, cat, subj string,
	candidatePkt DigestPacket,
	rawEv DigestRawEvent,
) string {
	if e.store == nil || tier.ID == "immediate" || archetype == events.ArchetypeRollingDigest {
		return ""
	}
	if e.store.HasOpenCollectingPacketMatch(traceKey, cat, subj, tier.MaxEventsPerPacket) {
		return ""
	}
	openCands, lErr := e.store.ListOpenCollectingPackets(cat, digestGroupMaxCandidates)
	if lErr != nil || len(openCands) == 0 {
		return ""
	}
	if matchedID, ok := e.matchEventToOpenDigestViaJev(ctx, e.Config(), candidatePkt, rawEv, openCands, tier.MaxEventsPerPacket); ok {
		return matchedID
	}
	return ""
}

func packetHasAlwaysReadyEvent(pkt DigestPacket) bool {
	for _, re := range pkt.RawEvents {
		if isAlwaysReadyAlertType(re.EventType) {
			return true
		}
	}
	return false
}

func (e *Engine) checkDigestReadinessViaJev(ctx context.Context, cfg Config, pkt DigestPacket) (string, bool) {
	if e == nil || e.llm == nil || strings.TrimSpace(cfg.Models.Decision) == "" {
		return "", false
	}
	if strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled {
		return "", false
	}
	evTypes := make([]string, 0, len(pkt.RawEvents))
	for _, re := range pkt.RawEvents {
		if len(evTypes) >= 8 {
			break
		}
		evTypes = appendUniqueString(evTypes, re.EventType)
	}
	state := map[string]any{
		"digest_id":   pkt.ID,
		"category":    pkt.Category,
		"subject":     pkt.Subject,
		"event_types": evTypes,
		"event_count": pkt.EventCount,
		"severity":    pkt.Severity,
		"title":       truncateText(pkt.Title, 140),
		"summary":     truncateText(pkt.Summary, 300),
	}
	dCtx, cancel := context.WithTimeout(ctx, digestGateJevTimeout)
	defer cancel()
	dCtx = telemetry.WithInferenceMeta(dCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "digest.triage_gate",
	})
	ansMap, err := e.llm.DecideState(dCtx, cfg, state, []DecisionQuestion{{
		ID:           "triage_readiness",
		Type:         "choice",
		Instructions: "Decide ONLY whether this Digest packet has a complete, material update ready for Triage to group and rank. Do NOT decide whether it is important to the user — promotional emails, newsletters, Slack messages, and PR updates MUST be show_to_triage. Choose keep_in_digest ONLY for pure machine telemetry, heartbeats, incomplete/partial status pings with no material change, or empty no-op events.",
		Criteria: map[string]string{
			"show_to_triage": "Contains a real message, email, feed/news update, PR/CI status, alert, or material state change ready for Triage.",
			"keep_in_digest": "Pure machine telemetry, heartbeat, typing/tool-call chatter, incomplete partial ping, or empty no-op with no material change.",
		},
	}})
	if err != nil {
		return "", false
	}
	ans, ok := ansMap["triage_readiness"]
	if !ok {
		return "", false
	}
	if strings.EqualFold(strings.TrimSpace(ans.Value), "keep_in_digest") && ans.Prob("keep_in_digest") >= digestGateKeepMinProb {
		return "jev_digest_only", true
	}
	return "", false
}
