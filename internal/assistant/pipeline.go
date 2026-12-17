package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	metaKeyFilterCursor      = "events_filter_cursor"
	filterConsumerName       = "filter_stream"
	filterConsumerAttempts   = 3
	eventRouterQueueCapacity = 256
)

// EventContext flows through the Event Filter Stream middleware chain for one raw bus event.
type EventContext struct {
	Event            events.Event
	Now              time.Time
	Config           Config
	Trusted          bool
	TrustSource      string
	UntrustedRefs    []UntrustedEventRef
	Sink             string // noise | digest | escalate
	RuleID           string
	RuleName         string
	Reason           string
	ChannelID        string
	Priority         string
	DigestID         string
	DigestOutcome    string // created | coalesced
	InboxID          int64
	TopicID          string
	SkipTrace        bool
	DecisionRecorded bool
}

// EventHandler handles one EventContext step in the ingestion/filter pipeline.
type EventHandler func(ctx context.Context, ec *EventContext) error

// EventMiddleware wraps an EventHandler to compose orthogonal concerns.
type EventMiddleware func(next EventHandler) EventHandler

func chainEventMiddleware(h EventHandler, mws ...EventMiddleware) EventHandler {
	for _, mw := range slices.Backward(mws) {
		if mw != nil {
			h = mw(h)
		}
	}
	return h
}

func idempotencyMiddleware(e *Engine) EventMiddleware {
	return func(next EventHandler) EventHandler {
		return func(ctx context.Context, ec *EventContext) error {
			if e != nil && e.store != nil && ec.Event.ID > 0 {
				if prior, err := e.store.ListEventDecisionsByRawEvent(ec.Event.ID); err == nil {
					for _, d := range prior {
						if d.Stage == DecisionStageIngress {
							ec.SkipTrace = true
							ec.DecisionRecorded = true
							return nil
						}
					}
				}
			}
			return next(ctx, ec)
		}
	}
}

func trustStampMiddleware(e *Engine) EventMiddleware {
	return func(next EventHandler) EventHandler {
		return func(ctx context.Context, ec *EventContext) error {
			if e != nil {
				trusted, trustSrc := e.evaluateEventTrustWithSource(ec.Event)
				if boolVal(ec.Event.Payload["untrusted_event"]) {
					trusted = false
					trustSrc = cmp.Or(trustSrc, "payload")
				}
				ec.Trusted = trusted
				ec.TrustSource = trustSrc
				if !trusted {
					ec.UntrustedRefs = resolveEventUntrustedRefs(ec.Event, trustSrc)
				}
			} else {
				ec.Trusted = true
			}
			return next(ctx, ec)
		}
	}
}

func decisionTraceMiddleware(e *Engine) EventMiddleware {
	return func(next EventHandler) EventHandler {
		return func(ctx context.Context, ec *EventContext) error {
			err := next(ctx, ec)
			if err != nil || ec.SkipTrace || ec.DecisionRecorded || e == nil || e.store == nil {
				return err
			}
			trustVerdict := TrustVerdictTrusted
			if !ec.Trusted {
				trustVerdict = TrustVerdictUntrusted
			}
			actorType := ActorTypeSystem
			actorID := cmp.Or(ec.RuleID, "fallback")
			if strings.HasPrefix(ec.Reason, "ingress_rule:") {
				actorType = ActorTypeRule
				actorID = strings.TrimPrefix(ec.Reason, "ingress_rule:")
			} else if ec.RuleID != "" {
				actorType = ActorTypeRule
			}
			_, _ = e.store.RecordEventDecision(EventDecision{
				RawEventID:   ec.Event.ID,
				DigestID:     ec.DigestID,
				InboxID:      ec.InboxID,
				TopicID:      ec.TopicID,
				Stage:        DecisionStageIngress,
				Outcome:      cmp.Or(ec.Sink, IngressSinkNoise),
				ActorType:    actorType,
				ActorID:      actorID,
				Reason:       cmp.Or(ec.Reason, ec.Sink),
				TrustVerdict: trustVerdict,
				TrustSource:  ec.TrustSource,
				ChannelID:    ec.ChannelID,
				CreatedAt:    formatTimerUTC(ec.Now.UTC()),
			})
			if ec.DigestID != "" && ec.DigestOutcome != "" {
				_, _ = e.store.RecordEventDecision(EventDecision{
					RawEventID:   ec.Event.ID,
					DigestID:     ec.DigestID,
					Stage:        DecisionStageDigest,
					Outcome:      ec.DigestOutcome,
					ActorType:    ActorTypeSystem,
					ActorID:      "digest_generator",
					Reason:       cmp.Or(ec.Reason, "coalesced"),
					TrustVerdict: trustVerdict,
					TrustSource:  ec.TrustSource,
					ChannelID:    ec.ChannelID,
					CreatedAt:    formatTimerUTC(ec.Now.UTC()),
				})
			}
			if ec.InboxID > 0 {
				_, _ = e.store.RecordEventDecision(EventDecision{
					RawEventID:   ec.Event.ID,
					DigestID:     ec.DigestID,
					InboxID:      ec.InboxID,
					TopicID:      ec.TopicID,
					Stage:        DecisionStageInbox,
					Outcome:      "enqueued",
					ActorType:    actorType,
					ActorID:      actorID,
					Reason:       cmp.Or(ec.Reason, "escalate"),
					TrustVerdict: trustVerdict,
					TrustSource:  ec.TrustSource,
					ChannelID:    ec.ChannelID,
					CreatedAt:    formatTimerUTC(ec.Now.UTC()),
				})
			}
			ec.DecisionRecorded = true
			return nil
		}
	}
}

type assistantConsumerSource struct {
	eng  *Engine
	deps FleetDeps
}

func (s *assistantConsumerSource) List(f events.Filter) ([]events.Event, error) {
	if s.deps == nil {
		return nil, nil
	}
	return s.deps.ListEvents(f)
}

func (s *assistantConsumerSource) Subscribe() chan events.Event {
	if s.deps == nil {
		return nil
	}
	raw := s.deps.SubscribeEvents()
	if raw == nil {
		return nil
	}
	// Drain the underlying bus channel in a dedicated goroutine into a larger channel
	// so bursts > 128 never overflow the publisher channel while a handler blocks.
	out := make(chan events.Event, eventRouterQueueCapacity)
	go func() {
		defer close(out)
		for ev := range raw {
			if ev.ID > 0 {
				select {
				case out <- ev:
				default:
					// Coalesce wake signals when out is saturated; RunConsumer reads ordered events from List(AfterID).
				}
				continue
			}
			out <- ev
		}
	}()
	return out
}

func (s *assistantConsumerSource) Unsubscribe(ch chan events.Event) {
	if ch == nil || s.deps == nil {
		return
	}
	// Caller cannot directly map wrapped channel back unless tracked; runEventRouter unsubscribes explicitly.
}

func (s *assistantConsumerSource) GetConsumerCursor(name string) (int64, bool, error) {
	var deadErr error
	if dead, ok := s.deps.(DeadEventAccess); ok {
		var id int64
		var found bool
		id, found, deadErr = dead.GetConsumerCursor(name)
		if deadErr == nil && found {
			return id, true, nil
		}
	}
	if s.eng != nil && s.eng.store != nil {
		if raw, ok, err := s.eng.store.GetMeta(metaKeyFilterCursor); err == nil && ok {
			var v int64
			_, _ = fmt.Sscan(strings.TrimSpace(raw), &v)
			if v > 0 {
				return v, true, nil
			}
		}
	}
	if deadErr != nil {
		return 0, false, deadErr
	}
	// On a fresh database without a persisted cursor, advance past events older than 1h
	// so deploy-time replay cannot flood historical notifications or reopen closed topics.
	if s.deps != nil {
		if recent, err := s.deps.ListEvents(events.Filter{Limit: 100}); err == nil && len(recent) > 0 {
			cutoff := time.Now().UTC().Add(-1 * time.Hour)
			var maxOldID int64
			for _, ev := range recent {
				ts := parseStoreTimestampUTC(cmp.Or(ev.CreatedAt, ev.OccurredAt), time.Time{})
				if !ts.IsZero() && ts.Before(cutoff) && ev.ID > maxOldID {
					maxOldID = ev.ID
				}
			}
			if maxOldID > 0 {
				_ = s.SetConsumerCursor(name, maxOldID)
				return maxOldID, true, nil
			}
		}
	}
	return 0, false, nil
}

func (s *assistantConsumerSource) SetConsumerCursor(name string, lastEventID int64) error {
	if dead, ok := s.deps.(DeadEventAccess); ok {
		if err := dead.SetConsumerCursor(name, lastEventID); err != nil {
			return err
		}
	}
	if s.eng != nil && s.eng.store != nil && lastEventID > 0 {
		_ = s.eng.store.SetMeta(metaKeyFilterCursor, fmt.Sprint(lastEventID))
	}
	return nil
}

func (s *assistantConsumerSource) RecordDeadEvent(ev events.DeadEvent) (events.DeadEvent, error) {
	if dead, ok := s.deps.(DeadEventAccess); ok {
		return dead.RecordDeadEvent(ev)
	}
	return ev, nil
}

func (s *assistantConsumerSource) Publish(ev events.Event) (events.Event, bool, error) {
	if s.deps == nil {
		return ev, false, nil
	}
	return s.deps.PublishEvent(ev)
}

func (e *Engine) startTriageWakeWorker(ctx context.Context, wg *sync.WaitGroup) func() {
	wakeCh := make(chan struct{}, 1)
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-wakeCh:
				e.maybeRunTriageSweep(ctx, time.Now())
			}
		}
	})
	return func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) runEventRouter(ctx context.Context) {
	defer e.wg.Done()
	if e.deps == nil {
		return
	}
	var wakeWG sync.WaitGroup
	defer wakeWG.Wait()
	triggerTriage := e.startTriageWakeWorker(ctx, &wakeWG)

	for ctx.Err() == nil {
		rawSub := e.deps.SubscribeEvents()
		if rawSub == nil {
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				continue
			}
		}
		fwdCh := make(chan events.Event, eventRouterQueueCapacity)
		fwdDone := make(chan struct{})
		go func() {
			defer close(fwdDone)
			defer close(fwdCh)
			for ev := range rawSub {
				select {
				case fwdCh <- ev:
				case <-ctx.Done():
					return
				}
			}
		}()

		src := &wrappedSubConsumerSource{
			assistantConsumerSource: &assistantConsumerSource{eng: e, deps: e.deps},
			subCh:                   fwdCh,
		}
		err := events.RunConsumer(ctx, src, events.ConsumerConfig{
			Name:        filterConsumerName,
			MaxAttempts: filterConsumerAttempts,
			BatchSize:   100,
			Backoff:     250 * time.Millisecond,
			TickEvery:   2 * time.Second,
			OnTick: func(_ context.Context, _ time.Time) {
				triggerTriage()
			},
			OnDeadEvent: func(_ context.Context, dead events.DeadEvent, ev events.Event) {
				if e.store != nil {
					_, _ = e.store.RecordEventDecision(EventDecision{
						RawEventID: ev.ID,
						Stage:      DecisionStageConsumer,
						Outcome:    "dead_letter",
						ActorType:  ActorTypeSystem,
						ActorID:    filterConsumerName,
						Reason:     cmp.Or(dead.ErrorCode, "handler_error"),
						CreatedAt:  registry.NowISO(),
						Metadata:   map[string]any{"dead_event_id": dead.ID, "error_message": dead.ErrorMessage},
					})
				}
			},
		}, func(hCtx context.Context, ev events.Event) error {
			if pErr := e.processBusEvent(hCtx, ev, time.Now()); pErr != nil {
				return pErr
			}
			triggerTriage()
			return nil
		})
		e.deps.UnsubscribeEvents(rawSub)
		<-fwdDone
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			e.warnErr("event router consumer exited; restarting", err)
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

type wrappedSubConsumerSource struct {
	*assistantConsumerSource
	subCh chan events.Event
}

func (w *wrappedSubConsumerSource) Subscribe() chan events.Event {
	return w.subCh
}

func (w *wrappedSubConsumerSource) Unsubscribe(_ chan events.Event) {}

func (e *Engine) processBusEvent(ctx context.Context, ev events.Event, now time.Time) error {
	if e == nil || e.store == nil {
		return nil
	}
	if e.testOnEventProcess != nil {
		e.testOnEventProcess(ctx, ev)
	}
	if now.IsZero() {
		now = time.Now()
	}
	if ev.Payload != nil {
		ev.Payload = maps.Clone(ev.Payload)
	}
	ec := &EventContext{
		Event:  ev,
		Now:    now,
		Config: e.Config(),
	}
	handler := chainEventMiddleware(
		e.handleFilterStreamIngress,
		idempotencyMiddleware(e),
		trustStampMiddleware(e),
		decisionTraceMiddleware(e),
	)
	return handler(ctx, ec)
}
