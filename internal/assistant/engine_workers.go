package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func (e *Engine) runWorker(ctx context.Context) {
	defer e.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		busy, pool := e.busyRunKeysAndPoolSnapshot()
		if pool.ActiveTotal >= maxConcurrentWorkers {
			e.waitWorkerWake(ctx)
			continue
		}
		ev, err := e.store.ClaimNextInboxWithLimits(busy, pool.ActiveBackground < maxBackgroundWorkers)
		if err != nil || ev == nil {
			e.waitWorkerWake(ctx)
			continue
		}
		e.launchInboxTurn(ctx, *ev)
	}
}

func (e *Engine) waitWorkerWake(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-e.notifyCh:
	case <-time.After(2 * time.Second):
	}
}

func resolveActiveRunTriggerSource(ev InboxEvent, payload map[string]any) string {
	if strArg(payload, "trigger_digest_id") != "" && (ev.Source == "triage_escalate" || ev.Source == "event") {
		return "triage_escalate"
	}
	return cmp.Or(strArg(payload, "trigger_source"), ev.Source)
}

func buildActiveRunTriggerPreview(ev InboxEvent, payload map[string]any, spec InboxWorkerSpec) string {
	var raw string
	if ev.Source == "chat" {
		raw = cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"), spec.Title)
	} else {
		raw = cmp.Or(
			spec.Title,
			strArg(payload, "topic_summary"),
			strArg(payload, "topic_title"),
			strArg(payload, "reason"),
			stripUntrustedEventFence(cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))),
		)
	}
	return truncateText(strings.Join(strings.Fields(raw), " "), 90)
}

func (e *Engine) launchInboxTurn(parent context.Context, ev InboxEvent) {
	turnCtx, turnCancel := context.WithCancel(parent)
	var triggerPayload map[string]any
	_ = json.Unmarshal([]byte(ev.PayloadJSON), &triggerPayload)
	spec := ParseInboxWorkerSpec(ev, triggerPayload)
	initKey := InboxEventRunKey(ev, spec)
	runID := runIDOfEvent(ev.ID)
	topicTitle := ""
	if ev.TopicID != "" {
		if t, err := e.store.GetTopic(ev.TopicID); err == nil && t != nil {
			topicTitle = t.Title
		}
	}
	topicTitle = cmp.Or(topicTitle, strArg(triggerPayload, "topic_title"))
	triggerSource := resolveActiveRunTriggerSource(ev, triggerPayload)
	triggerPreview := buildActiveRunTriggerPreview(ev, triggerPayload, spec)
	entry := &activeRunEntry{
		RunID:          runID,
		EventID:        ev.ID,
		ChannelID:      ev.ChannelID,
		TopicID:        ev.TopicID,
		TopicTitle:     topicTitle,
		Source:         ev.Source,
		TriggerSource:  triggerSource,
		Lane:           spec.Lane,
		Visibility:     spec.Visibility,
		ApprovalPolicy: spec.ApprovalPolicy,
		TriggerPreview: triggerPreview,
		Phase:          "routing",
		MaxRounds:      e.effectiveMaxToolRounds(),
		StartedAt:      registry.NowISO(),
		cancel:         turnCancel,
	}
	e.runMu.Lock()
	e.activeRuns[initKey] = entry
	startSnap := cloneActiveRun(entry.ActiveRun)
	e.runMu.Unlock()
	e.publishEvent(StreamEvent{
		Type:      "run.started",
		RunID:     runID,
		ChannelID: ev.ChannelID,
		TopicID:   ev.TopicID,
		Data:      startSnap,
	})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID})
	e.publishEvent(StreamEvent{
		Type:      "inbox_updated",
		ChannelID: ev.ChannelID,
		TopicID:   ev.TopicID,
		Data:      map[string]any{"id": ev.ID, "status": "running"},
	})

	e.wg.Go(func() {
		terminalStatus := "completed"
		defer func() {
			turnCancel()
			removedRun, removed := e.clearActiveRunByEvent(ev.ID)
			if removed {
				endedData := map[string]any{"status": terminalStatus, "event_id": ev.ID}
				if vis := cmp.Or(removedRun.Visibility, spec.Visibility); vis != "" {
					endedData["visibility"] = vis
				}
				e.publishEvent(StreamEvent{
					Type:      "run.ended",
					RunID:     cmp.Or(removedRun.RunID, runID),
					ChannelID: ev.ChannelID,
					TopicID:   cmp.Or(removedRun.TopicID, ev.TopicID),
					Data:      endedData,
				})
				e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: removedRun.TopicID})
			}
			e.notify()
		}()

		runErr := e.processInboxEvent(turnCtx, ev)
		switch {
		case errors.Is(runErr, errRequeuedForBusyTopic):
			terminalStatus = "requeued"
			return
		case errors.Is(runErr, errSplitDispatched):
			terminalStatus = "split"
			e.warnErr("finish inbox done failed", e.store.FinishInbox(ev.ID, "done", ""), "event_id", ev.ID)
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "done"}})
		case runErr == nil:
			e.warnErr("finish inbox done failed", e.store.FinishInbox(ev.ID, "done", ""), "event_id", ev.ID)
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "done"}})
		case parent.Err() != nil && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)):
			// Graceful daemon shutdown interrupted this turn: keep status='running'
			// so RecoverRunningInbox() requeues and completes it on restart.
			terminalStatus = "interrupted"
			return
		case errors.Is(runErr, context.Canceled) && parent.Err() == nil:
			e.warnErr("finish inbox cancelled failed", e.store.FinishInbox(ev.ID, "cancelled", "cancelled by user"), "event_id", ev.ID)
			e.warnErr("finish run cancelled failed", e.store.FinishRunByInboxEvent(ev.ID, RunStatusCancelled), "event_id", ev.ID)
			removedRun, _ := e.clearActiveRunByEvent(ev.ID)
			finalTopic := cmp.Or(removedRun.TopicID, ev.TopicID)
			cancelledData := map[string]any{"status": "cancelled", "event_id": ev.ID}
			if vis := cmp.Or(removedRun.Visibility, spec.Visibility); vis != "" {
				cancelledData["visibility"] = vis
			}
			e.publishEvent(StreamEvent{
				Type:      "run.ended",
				RunID:     cmp.Or(removedRun.RunID, runID),
				ChannelID: ev.ChannelID,
				TopicID:   finalTopic,
				Data:      cancelledData,
			})
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: finalTopic})
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "cancelled"}})
		default:
			terminalStatus = e.handleInboxTurnError(ev, runID, triggerPayload, runErr)
		}
	})
}
