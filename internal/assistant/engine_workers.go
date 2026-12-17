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
	triggerPreview := truncateText(strings.TrimSpace(cmp.Or(strArg(triggerPayload, "content"), strArg(triggerPayload, "prompt"), spec.Title)), 90)
	entry := &activeRunEntry{
		RunID:          runID,
		EventID:        ev.ID,
		ChannelID:      ev.ChannelID,
		TopicID:        ev.TopicID,
		TopicTitle:     topicTitle,
		Source:         ev.Source,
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
				e.publishEvent(StreamEvent{
					Type:      "run.ended",
					RunID:     cmp.Or(removedRun.RunID, runID),
					ChannelID: ev.ChannelID,
					TopicID:   cmp.Or(removedRun.TopicID, ev.TopicID),
					Data:      map[string]any{"status": terminalStatus, "event_id": ev.ID},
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
			e.publishEvent(StreamEvent{
				Type:      "run.ended",
				RunID:     cmp.Or(removedRun.RunID, runID),
				ChannelID: ev.ChannelID,
				TopicID:   finalTopic,
				Data:      map[string]any{"status": "cancelled", "event_id": ev.ID},
			})
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: finalTopic})
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "cancelled"}})
		default:
			terminalStatus = e.handleInboxTurnError(ev, runID, triggerPayload, runErr)
		}
	})
}
