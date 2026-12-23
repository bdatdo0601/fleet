package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// BriefingTraceResponse aggregates provenance, correlation, worker runs, and linked digests for a Briefing card.
type BriefingTraceResponse struct {
	Briefing          BriefingItem         `json:"briefing"`
	Decisions         []EventDecision      `json:"decisions"`
	CorrelationEvents []BriefingLinkEvent  `json:"correlation_events,omitempty"`
	WorkerRuns        []WorkerRunDetail    `json:"worker_runs,omitempty"`
	Digests           []BriefingDigestLink `json:"digests"`
}

// DigestTraceResponse aggregates provenance, worker runs, and linked briefing for a Digest packet.
type DigestTraceResponse struct {
	Digest     DigestPacket      `json:"digest"`
	Decisions  []EventDecision   `json:"decisions"`
	WorkerRuns []WorkerRunDetail `json:"worker_runs,omitempty"`
	Briefing   *BriefingItem     `json:"briefing,omitempty"`
}

// GetBriefingTrace loads the complete advanced trace view for one Briefing item.
func (e *Engine) GetBriefingTrace(briefingID string) (BriefingTraceResponse, error) {
	if e == nil || e.store == nil {
		return BriefingTraceResponse{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(briefingID)
	brief, err := e.store.GetBriefingItem(cleanID)
	if err != nil {
		return BriefingTraceResponse{}, err
	}
	if brief == nil {
		return BriefingTraceResponse{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	digests, _ := e.store.ListBriefingDigests(cleanID)
	if digests == nil {
		digests = []BriefingDigestLink{}
	}
	targetIDs := []string{cleanID}
	decMap := make(map[int64]EventDecision)
	addDecs := func(list []EventDecision) {
		for _, d := range list {
			decMap[d.ID] = d
		}
	}
	if bDecs, dErr := e.store.listEventDecisionsByField("briefing_id", cleanID); dErr == nil {
		addDecs(bDecs)
	}
	for _, link := range digests {
		targetIDs = appendUniqueString(targetIDs, link.DigestID)
		if dDecs, dErr := e.store.ListEventDecisionsByDigest(link.DigestID); dErr == nil {
			addDecs(dDecs)
		}
	}
	decisions := make([]EventDecision, 0, len(decMap))
	for _, d := range decMap {
		decisions = append(decisions, d)
	}
	slices.SortFunc(decisions, func(a, b EventDecision) int {
		if a.CreatedAt != b.CreatedAt {
			return cmp.Compare(a.CreatedAt, b.CreatedAt)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	corrEvents, _ := e.store.ListBriefingLinkEventsForBriefing(cleanID, 30)
	workerRuns := e.loadWorkerRunDetailsForTargets(targetIDs)
	return BriefingTraceResponse{
		Briefing:          *brief,
		Decisions:         decisions,
		CorrelationEvents: corrEvents,
		WorkerRuns:        workerRuns,
		Digests:           digests,
	}, nil
}

// GetDigestTrace loads the complete advanced trace view for one Digest packet.
func (e *Engine) GetDigestTrace(digestID string) (DigestTraceResponse, error) {
	if e == nil || e.store == nil {
		return DigestTraceResponse{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(digestID)
	pkt, err := e.store.GetDigestPacket(cleanID)
	if err != nil {
		return DigestTraceResponse{}, err
	}
	if pkt == nil {
		return DigestTraceResponse{}, newErr(fmt.Sprintf("digest %q not found", cleanID), http.StatusNotFound)
	}
	pkt.SourceSignal = e.LookupDigestSourceSignal(*pkt)
	decisions, _ := e.store.ListEventDecisionsByDigest(cleanID)
	if decisions == nil {
		decisions = []EventDecision{}
	}
	var brief *BriefingItem
	if pkt.BriefingID != "" {
		brief, _ = e.store.GetBriefingItem(pkt.BriefingID)
	}
	workerRuns := e.loadWorkerRunDetailsForTargets([]string{cleanID})
	return DigestTraceResponse{
		Digest:     *pkt,
		Decisions:  decisions,
		WorkerRuns: workerRuns,
		Briefing:   brief,
	}, nil
}

func (e *Engine) loadWorkerRunDetailsForTargets(targetIDs []string) []WorkerRunDetail {
	if e == nil || e.store == nil || len(targetIDs) == 0 {
		return nil
	}
	seen := make(map[int64]bool)
	var details []WorkerRunDetail
	for _, tid := range targetIDs {
		ids := e.store.findInboxEventIDsForTarget(tid, 6)
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			if d, err := e.InspectInboxWorkerRun(id); err == nil {
				details = append(details, d)
			}
		}
	}
	return details
}

func (s *Store) findInboxEventIDsForTarget(targetID string, limit int) []int64 {
	if s == nil || s.db == nil || strings.TrimSpace(targetID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT DISTINCT i.id
		 FROM assistant_inbox i, json_each(i.payload_json, '$.target_digest_ids') t
		 WHERE t.value = ? AND i.source IN (?, ?)
		 ORDER BY i.id DESC LIMIT ?`,
		targetID, briefingEnrichSource, briefingRecheckSource, limit,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	if rows.Err() != nil {
		return nil
	}
	return ids
}

func (s *Store) ListBriefingLinkEventsForBriefing(briefingID string, limit int) ([]BriefingLinkEvent, error) {
	if s == nil || s.db == nil || strings.TrimSpace(briefingID) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, event_kind, briefing_id, target_briefing_id, track_id, digest_id, track_kind,
		        peer_track_kinds, link_source, jev_prob, jev_margin, matched_keys_json, repo, channel_id, reason, created_at
		 FROM assistant_briefing_link_events
		 WHERE briefing_id = ? OR target_briefing_id = ?
		 ORDER BY id DESC LIMIT ?`,
		briefingID, briefingID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BriefingLinkEvent
	for rows.Next() {
		ev, sErr := scanBriefingLinkEvent(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// PromoteDigestToBriefing forces a digest_only or deferred Digest directly into Stage 3 synthesis onto the Briefing board.
func (e *Engine) PromoteDigestToBriefing(ctx context.Context, digestID string) (BriefingItem, error) {
	if e == nil || e.store == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	pkt, err := e.store.GetDigestPacket(digestID)
	if err != nil {
		return BriefingItem{}, err
	}
	if pkt == nil {
		return BriefingItem{}, newErr(fmt.Sprintf("digest %q not found", digestID), http.StatusNotFound)
	}
	now := e.nowUTC()
	nowISO := formatTimerUTC(now.UTC())
	cfg, _ := e.resolveSweepRuntimeConfig(ctx)
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	item := stage2LLMRequestPacket{Packet: *pkt}
	cards := e.synthesizeStage3Batch(ctx, cfg, tCfg, []stage2LLMRequestPacket{item}, map[string]triageRouteDecision{
		pkt.ID: {DigestID: pkt.ID, Route: triageRouteSynthesize, ActorType: ActorTypeUser, ActorID: "user", Reason: "Promoted from Digest"},
	}, e.buildTriageUserContext(), nil, nil, now)
	if len(cards) == 0 {
		return BriefingItem{}, newErr("failed to synthesize briefing card", http.StatusInternalServerError)
	}
	card := cards[0]
	card.Decision.ActorType = ActorTypeUser
	card.Decision.ActorID = "user"
	card.Decision.Reason = "Promoted from Digest"
	st := e.GetTriageStatus()
	notifyByChannel := make(map[string]*triageChannelNotifySummary)
	e.executeBriefingMutationCard(ctx, cfg, tCfg, &card, e.resolveWritableChannelID(card.Channel), now, nowISO, notifyByChannel, &st)
	if card.ResultBriefingID == "" {
		return BriefingItem{}, newErr("failed to create briefing item", http.StatusInternalServerError)
	}
	brief, _ := e.store.GetBriefingItem(card.ResultBriefingID)
	if brief == nil {
		return BriefingItem{}, newErr("promoted briefing not found", http.StatusInternalServerError)
	}
	return *brief, nil
}

// RecheckBriefingNow queues an immediate silent autonomous background worker recheck for one Briefing card.
func (e *Engine) RecheckBriefingNow(ctx context.Context, briefingID string) (int64, error) {
	if e == nil || e.store == nil {
		return 0, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	brief, err := e.store.GetBriefingItem(briefingID)
	if err != nil {
		return 0, err
	}
	if brief == nil {
		return 0, newErr(fmt.Sprintf("briefing %q not found", briefingID), http.StatusNotFound)
	}
	return e.EnqueueBriefingWorkerJobWithGoals(ctx, []BriefingItem{*brief}, briefingRecheckSource, "manual recheck", map[string]string{
		brief.ID: "Verify current state and gather fresh external evidence",
	})
}

type digestSummaryEntry struct {
	DigestID   string `json:"digest_id"`
	Category   string `json:"category,omitempty"`
	Title      string `json:"title"`
	Subject    string `json:"subject,omitempty"`
	Outcome    string `json:"outcome"` // briefed | enriching | rechecking | deferred | resolved | escalated | digest_only | checked
	Reason     string `json:"reason,omitempty"`
	BriefingID string `json:"briefing_id,omitempty"`
}

func (e *Engine) appendCollapsedDigestSummaryMessage(entries []digestSummaryEntry) {
	if e == nil || e.store == nil || len(entries) == 0 {
		return
	}
	ch, err := e.store.GetChannel("general")
	if err != nil || ch == nil {
		return
	}
	var surfaced, enriching, deferred, escalated, autoHandled int
	for _, it := range entries {
		switch it.Outcome {
		case "briefed":
			surfaced++
		case "enriching", "rechecking":
			enriching++
		case "deferred":
			deferred++
		case "escalated":
			escalated++
		case "resolved", "digest_only":
			autoHandled++
		}
	}
	var parts []string
	if surfaced > 0 {
		parts = append(parts, fmt.Sprintf("%d briefed", surfaced))
	}
	if enriching > 0 {
		parts = append(parts, fmt.Sprintf("%d enriching", enriching))
	}
	if deferred > 0 {
		parts = append(parts, fmt.Sprintf("%d deferred", deferred))
	}
	if escalated > 0 {
		parts = append(parts, fmt.Sprintf("%d escalated", escalated))
	}
	if autoHandled > 0 {
		parts = append(parts, fmt.Sprintf("%d auto-handled", autoHandled))
	}
	headline := fmt.Sprintf("Triaged %d digest%s", len(entries), pluralS(len(entries)))
	if len(parts) > 0 {
		headline += " · " + strings.Join(parts, ", ")
	}
	var body strings.Builder
	body.WriteString(headline)
	body.WriteString("\n\n")
	for _, it := range entries {
		label := cmp.Or(it.Category, "event")
		title := cmp.Or(strings.TrimSpace(it.Title), it.Subject, it.DigestID)
		fmt.Fprintf(&body, "- **%s** %s — %s", label, title, it.Outcome)
		if r := strings.TrimSpace(it.Reason); r != "" {
			fmt.Fprintf(&body, " (%s)", r)
		}
		body.WriteByte('\n')
	}
	firstDigestID := "batch"
	if id := strings.TrimSpace(entries[0].DigestID); id != "" {
		firstDigestID = id
	}
	extRef := fmt.Sprintf("digest:%s:%d", firstDigestID, e.nowUTC().UnixNano())
	msg, mErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Role:         "assistant",
		Content:      strings.TrimSpace(body.String()),
		Source:       "digest_summary",
		ExternalID:   extRef,
		Widgets: []WidgetPayload{{
			Kind: "digest_summary_items",
			Data: map[string]any{"items": entries},
		}},
	})
	if mErr == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, Data: msg})
	}
}
