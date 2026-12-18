package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// EventTraceReport aggregates full provenance for a raw event, digest card, or HITL approval.
type EventTraceReport struct {
	RawEvents []events.Event  `json:"raw_events,omitempty"`
	Digest    *DigestPacket   `json:"digest,omitempty"`
	Briefing  *BriefingItem   `json:"briefing,omitempty"`
	Decisions []EventDecision `json:"decisions"`
	Approvals []Approval      `json:"approvals,omitempty"`
}

// LatestEventDecisionsByRawIDs returns the most recent EventDecision keyed by raw_event_id.
func (e *Engine) LatestEventDecisionsByRawIDs(rawEventIDs []int64) (map[int64]EventDecision, error) {
	if e == nil || e.store == nil {
		return map[int64]EventDecision{}, nil
	}
	return e.store.LatestEventDecisionsByRawIDs(rawEventIDs)
}

// TraceRawEvent returns the chronological decision trace, linked digest, and approvals for rawEventID.
func (e *Engine) TraceRawEvent(rawEventID int64) (EventTraceReport, error) {
	if e == nil || e.store == nil {
		return EventTraceReport{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if rawEventID <= 0 {
		return EventTraceReport{}, newErr("event_id must be positive", http.StatusBadRequest)
	}
	rep := EventTraceReport{Decisions: []EventDecision{}}
	if e.deps != nil {
		if evs, err := e.deps.ListEvents(events.Filter{ID: rawEventID, Limit: 1}); err == nil && len(evs) > 0 {
			rep.RawEvents = evs
		}
	}
	decisions, err := e.store.ListEventDecisionsByRawEvent(rawEventID)
	if err != nil {
		return EventTraceReport{}, err
	}
	if decisions != nil {
		rep.Decisions = decisions
	}
	digestID, _ := e.store.FindDigestIDByRawEvent(rawEventID)
	if digestID == "" {
		for _, d := range rep.Decisions {
			if d.DigestID != "" {
				digestID = d.DigestID
				break
			}
		}
	}
	if digestID != "" {
		if pkt, gErr := e.store.GetDigestPacket(digestID); gErr == nil && pkt != nil {
			rep.Digest = pkt
			if pkt.BriefingID != "" {
				if br, bErr := e.store.GetBriefingItem(pkt.BriefingID); bErr == nil && br != nil {
					rep.Briefing = br
				}
			}
		}
	}
	if aprs, aErr := e.store.ListApprovalsByTrace(digestID, rawEventID); aErr == nil && len(aprs) > 0 {
		rep.Approvals = aprs
	}
	return rep, nil
}

// TraceDigest returns the chronological decision trace, contributing raw events, and approvals for digestID.
func (e *Engine) TraceDigest(digestID string) (EventTraceReport, error) {
	if e == nil || e.store == nil {
		return EventTraceReport{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(digestID)
	if cleanID == "" {
		return EventTraceReport{}, newErr("digest_id is required", http.StatusBadRequest)
	}
	item, err := e.store.GetDigestPacket(cleanID)
	if err != nil {
		return EventTraceReport{}, err
	}
	rep := EventTraceReport{
		Digest:    item,
		Decisions: []EventDecision{},
	}
	if item != nil && item.BriefingID != "" {
		if br, bErr := e.store.GetBriefingItem(item.BriefingID); bErr == nil && br != nil {
			rep.Briefing = br
		}
	}
	decisions, dErr := e.store.ListEventDecisionsByDigest(cleanID)
	if dErr != nil {
		return EventTraceReport{}, dErr
	}
	if decisions != nil {
		rep.Decisions = decisions
	}
	rawRows, _ := e.store.ListDigestRawEvents(cleanID)
	var firstRawID int64
	if len(rawRows) > 0 {
		firstRawID = rawRows[0].RawEventID
		if e.deps != nil {
			evs := make([]events.Event, 0, len(rawRows))
			for _, rr := range rawRows[:min(len(rawRows), 20)] {
				if list, lErr := e.deps.ListEvents(events.Filter{ID: rr.RawEventID, Limit: 1}); lErr == nil && len(list) > 0 {
					evs = append(evs, list[0])
				}
			}
			rep.RawEvents = evs
		}
		if len(rep.RawEvents) == 0 {
			synth := make([]events.Event, 0, len(rawRows))
			for _, rr := range rawRows {
				synth = append(synth, events.Event{
					ID:        rr.RawEventID,
					Type:      rr.EventType,
					Source:    rr.Source,
					Actor:     rr.Actor,
					Title:     rr.Title,
					Summary:   rr.Summary,
					Severity:  rr.Severity,
					CreatedAt: rr.CreatedAt,
				})
			}
			rep.RawEvents = synth
		}
	}
	if aprs, aErr := e.store.ListApprovalsByTrace(cleanID, firstRawID); aErr == nil && len(aprs) > 0 {
		rep.Approvals = aprs
	}
	return rep, nil
}

// TraceApproval returns the full provenance chain for approvalID.
func (e *Engine) TraceApproval(approvalID string) (EventTraceReport, error) {
	if e == nil || e.store == nil {
		return EventTraceReport{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(approvalID)
	if cleanID == "" {
		return EventTraceReport{}, newErr("approval_id is required", http.StatusBadRequest)
	}
	apr, err := e.store.GetApproval(cleanID)
	if err != nil {
		return EventTraceReport{}, err
	}
	if apr == nil {
		return EventTraceReport{}, newErr("approval not found", http.StatusNotFound)
	}
	rep := EventTraceReport{
		Approvals: []Approval{*apr},
		Decisions: []EventDecision{},
	}
	if decisions, dErr := e.store.ListEventDecisionsByApproval(cleanID); dErr == nil && len(decisions) > 0 {
		rep.Decisions = decisions
	}
	if apr.TriggerDigestID != "" {
		if digRep, tErr := e.TraceDigest(apr.TriggerDigestID); tErr == nil {
			rep.Digest = digRep.Digest
			rep.Briefing = digRep.Briefing
			rep.RawEvents = digRep.RawEvents
			rep.Decisions = mergeEventDecisionsOrdered(digRep.Decisions, rep.Decisions)
		}
	} else if len(apr.TriggerEventIDs) > 0 && e.deps != nil {
		for _, eid := range apr.TriggerEventIDs {
			if list, lErr := e.deps.ListEvents(events.Filter{ID: eid, Limit: 1}); lErr == nil && len(list) > 0 {
				rep.RawEvents = append(rep.RawEvents, list[0])
			}
			if rawDecs, rErr := e.store.ListEventDecisionsByRawEvent(eid); rErr == nil {
				rep.Decisions = mergeEventDecisionsOrdered(rep.Decisions, rawDecs)
			}
		}
	}
	return rep, nil
}

func mergeEventDecisionsOrdered(a, b []EventDecision) []EventDecision {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]EventDecision, 0, len(a)+len(b))
	for _, d := range append(slices.Clone(a), b...) {
		if d.ID > 0 {
			if seen[d.ID] {
				continue
			}
			seen[d.ID] = true
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(x, y EventDecision) int {
		if x.ID < y.ID {
			return -1
		}
		if x.ID > y.ID {
			return 1
		}
		return strings.Compare(x.CreatedAt, y.CreatedAt)
	})
	return out
}

func (e *Engine) execFleetEventsTraceTool(args map[string]any) (any, error) {
	if eventID := int64(intArg(args, "event_id", 0)); eventID > 0 {
		return e.TraceRawEvent(eventID)
	}
	if digestID := strArg(args, "digest_id"); digestID != "" {
		return e.TraceDigest(digestID)
	}
	if approvalID := strArg(args, "approval_id"); approvalID != "" {
		return e.TraceApproval(approvalID)
	}
	return nil, newErr("event_id, digest_id, or approval_id is required", http.StatusBadRequest)
}

func (e *Engine) execFleetEventsDeadListTool(args map[string]any) (any, error) {
	dead, ok := e.deps.(DeadEventAccess)
	if !ok || dead == nil {
		return map[string]any{"items": []events.DeadEvent{}, "count": 0}, nil
	}
	status := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "status"))), events.DeadEventStatusDead)
	if status == "all" {
		status = ""
	}
	items, err := dead.ListDeadEvents(events.DeadEventFilter{
		Status:   status,
		Stage:    strArg(args, "stage"),
		Consumer: strArg(args, "consumer"),
		Limit:    intArg(args, "limit", 50),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "count": len(items)}, nil
}

// ReplayDeadEvent re-publishes a valid dead_event onto the Event Bus and marks it replayed.
func (e *Engine) ReplayDeadEvent(id int64, note string) (map[string]any, error) {
	dead, ok := e.deps.(DeadEventAccess)
	if !ok || dead == nil {
		return nil, newErr("dead event store unavailable", http.StatusServiceUnavailable)
	}
	row, err := dead.GetDeadEvent(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, newErr("dead event not found", http.StatusNotFound)
	}
	ev := events.Event{
		Type:      cmp.Or(row.EventType, "external.replayed"),
		Severity:  "info",
		Source:    cmp.Or(row.Source, "dlq_replay"),
		Subject:   fmt.Sprintf("dlq:%d", row.ID),
		Title:     cmp.Or(row.EventType, "Replayed dead event"),
		Summary:   fmt.Sprintf("Replayed dead_event #%d (%s)", row.ID, row.ErrorCode),
		DedupeKey: fmt.Sprintf("dlq-replay:%d:%d", row.ID, time.Now().UTC().UnixNano()),
		Payload: map[string]any{
			"replayed_dead_event_id": row.ID,
			"raw_payload":            row.RawPayloadJSON,
			"source_stage":           row.Stage,
			"origin_trusted":         false,
		},
	}
	pubEv, _, pubErr := e.deps.PublishEvent(ev)
	if pubErr != nil {
		return nil, pubErr
	}
	updated, mErr := dead.MarkDeadEventStatus(row.ID, events.DeadEventStatusReplayed, cmp.Or(note, "Replayed onto event bus"))
	if mErr != nil {
		return nil, mErr
	}
	if e.store != nil {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID: pubEv.ID,
			Stage:      DecisionStageConsumer,
			Outcome:    "dlq_replayed",
			ActorType:  ActorTypeUser,
			ActorID:    "dlq_action",
			Reason:     cmp.Or(note, "Replayed dead event"),
			CreatedAt:  registry.NowISO(),
			Metadata:   map[string]any{"dead_event_id": row.ID},
		})
	}
	return map[string]any{"ok": true, "dead_event": updated, "published_event": pubEv}, nil
}

// DiscardDeadEvent marks a dead_event discarded so it leaves the active DLQ queue.
func (e *Engine) DiscardDeadEvent(id int64, note string) (events.DeadEvent, error) {
	dead, ok := e.deps.(DeadEventAccess)
	if !ok || dead == nil {
		return events.DeadEvent{}, newErr("dead event store unavailable", http.StatusServiceUnavailable)
	}
	updated, err := dead.MarkDeadEventStatus(id, events.DeadEventStatusDiscarded, cmp.Or(note, "Discarded"))
	if err != nil {
		return events.DeadEvent{}, err
	}
	if e.store != nil {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID: updated.RawEventID,
			Stage:      DecisionStageConsumer,
			Outcome:    "dlq_discarded",
			ActorType:  ActorTypeUser,
			ActorID:    "dlq_action",
			Reason:     cmp.Or(note, "Discarded dead event"),
			CreatedAt:  registry.NowISO(),
			Metadata:   map[string]any{"dead_event_id": updated.ID},
		})
	}
	return updated, nil
}

func (e *Engine) execFleetEventsDeadActionTool(_ context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") || isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_events_dead_action is only allowed during trusted direct user chat", http.StatusForbidden)
	}
	id := int64(intArg(args, "id", 0))
	if id <= 0 {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	note := strings.TrimSpace(strArg(args, "note"))
	switch action {
	case "replay":
		return e.ReplayDeadEvent(id, note)
	case "discard":
		item, err := e.DiscardDeadEvent(id, note)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dead_event": item}, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_events_dead_action action %q (expected replay or discard)", action), http.StatusBadRequest)
	}
}
