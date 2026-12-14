package events

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultConsumerBatchSize   = 100
	defaultConsumerMaxAttempts = 3
	defaultConsumerBackoff     = 500 * time.Millisecond
	deadEventNoticeCooldown    = 5 * time.Minute
)

// ConsumerSource abstracts durable event reading, subscription, and cursor persistence for RunConsumer.
type ConsumerSource interface {
	List(f Filter) ([]Event, error)
	Subscribe() chan Event
	Unsubscribe(ch chan Event)
	GetConsumerCursor(name string) (int64, bool, error)
	SetConsumerCursor(name string, lastEventID int64) error
	RecordDeadEvent(ev DeadEvent) (DeadEvent, error)
	Publish(ev Event) (Event, bool, error)
}

// ConsumerConfig configures a durable ordered event consumer with bounded retries and DLQ isolation.
type ConsumerConfig struct {
	Name        string
	MaxAttempts int
	BatchSize   int
	Backoff     time.Duration
	OnTick      func(ctx context.Context, now time.Time)
	TickEvery   time.Duration
	OnDeadEvent func(ctx context.Context, dead DeadEvent, ev Event)
}

// ConsumerHandler processes one raw event; returning an error triggers bounded retries and eventual DLQ isolation.
type ConsumerHandler func(ctx context.Context, ev Event) error

// RunConsumer catches up from the persisted consumer cursor and processes live bus events in strict ID order.
// Poison events failing MaxAttempts are recorded into dead_events and skipped so the cursor never deadlocks.
func RunConsumer(ctx context.Context, src ConsumerSource, cfg ConsumerConfig, handler ConsumerHandler) error {
	if src == nil || handler == nil {
		return nil
	}
	name := strings.ToLower(strings.TrimSpace(cfg.Name))
	if name == "" {
		return fmt.Errorf("consumer name is required")
	}
	maxAttempts := max(cfg.MaxAttempts, 1)
	if cfg.MaxAttempts <= 0 {
		maxAttempts = defaultConsumerMaxAttempts
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultConsumerBatchSize
	}
	backoff := cfg.Backoff
	if backoff <= 0 {
		backoff = defaultConsumerBackoff
	}

	cursor, _, err := src.GetConsumerCursor(name)
	if err != nil {
		return err
	}

	runner := &consumerRunner{
		src:         src,
		name:        name,
		maxAttempts: maxAttempts,
		batchSize:   batchSize,
		backoff:     backoff,
		onDeadEvent: cfg.OnDeadEvent,
		cursor:      cursor,
		alertedAt:   make(map[string]time.Time),
	}

	sub := src.Subscribe()
	if sub != nil {
		defer src.Unsubscribe(sub)
	}

	if err := runner.drain(ctx, handler); err != nil {
		return err
	}

	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if cfg.OnTick != nil && cfg.TickEvery > 0 {
		ticker = time.NewTicker(cfg.TickEvery)
		defer ticker.Stop()
		tickCh = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tickCh:
			cfg.OnTick(ctx, now)
		case ev, ok := <-sub:
			if !ok {
				return nil
			}
			// Drain from durable cursor so bursts or channel drops never lose ordering or skip events.
			if ev.ID == 0 {
				_ = runner.handleWithDLQ(ctx, ev, handler)
				continue
			}
			if ev.ID > runner.cursor {
				if dErr := runner.drain(ctx, handler); dErr != nil && ctx.Err() != nil {
					return nil
				}
			}
		}
	}
}

type consumerRunner struct {
	src         ConsumerSource
	name        string
	maxAttempts int
	batchSize   int
	backoff     time.Duration
	onDeadEvent func(ctx context.Context, dead DeadEvent, ev Event)
	cursor      int64

	alertMu   sync.Mutex
	alertedAt map[string]time.Time
}

func (r *consumerRunner) drain(ctx context.Context, handler ConsumerHandler) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		batch, err := r.src.List(Filter{
			SinceID:  r.cursor,
			OrderAsc: true,
			Limit:    r.batchSize,
		})
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, ev := range batch {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := r.handleWithDLQ(ctx, ev, handler); err != nil {
				return err
			}
			if ev.ID > r.cursor {
				r.cursor = ev.ID
				_ = r.src.SetConsumerCursor(r.name, r.cursor)
			}
		}
		if len(batch) < r.batchSize {
			return nil
		}
	}
}

func (r *consumerRunner) handleWithDLQ(ctx context.Context, ev Event, handler ConsumerHandler) error {
	var lastErr error
	for attempt := 1; attempt <= r.maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = handler(ctx, ev)
		if lastErr == nil {
			return nil
		}
		if attempt < r.maxAttempts {
			timer := time.NewTimer(r.backoff * time.Duration(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(ev.Type), deadEventAlertType) {
		return nil
	}
	rawJSON, _ := json.Marshal(ev)
	dead, dErr := r.src.RecordDeadEvent(DeadEvent{
		Stage:          DeadEventStageConsumer,
		Consumer:       r.name,
		RawEventID:     ev.ID,
		Source:         ev.Source,
		EventType:      ev.Type,
		RawPayloadJSON: string(rawJSON),
		ErrorCode:      DeadEventErrHandlerError,
		ErrorMessage:   lastErr.Error(),
		Attempts:       r.maxAttempts,
	})
	if dErr == nil {
		if r.onDeadEvent != nil {
			r.onDeadEvent(ctx, dead, ev)
		}
		r.publishDeadEventAlert(dead)
	}
	return nil
}

func (r *consumerRunner) publishDeadEventAlert(dead DeadEvent) {
	if dead.ID <= 0 {
		return
	}
	key := r.name + "|" + dead.ErrorCode
	now := time.Now().UTC()
	r.alertMu.Lock()
	last := r.alertedAt[key]
	if !last.IsZero() && now.Sub(last) < deadEventNoticeCooldown {
		r.alertMu.Unlock()
		return
	}
	r.alertedAt[key] = now
	r.alertMu.Unlock()

	_, _, _ = r.src.Publish(Event{
		Type:      deadEventAlertType,
		Severity:  "warn",
		Source:    "fleet",
		Subject:   r.name,
		DedupeKey: fmt.Sprintf("dlq:%s:%s:%d", r.name, dead.ErrorCode, now.Unix()/300),
		Title:     fmt.Sprintf("Dead event isolated in %s", r.name),
		Summary:   fmt.Sprintf("%s (%s): %s", cmp.Or(dead.EventType, "event"), dead.ErrorCode, truncateEventRunes(dead.ErrorMessage, 200)),
		Payload: map[string]any{
			"dead_event_id": dead.ID,
			"stage":         dead.Stage,
			"consumer":      dead.Consumer,
			"raw_event_id":  dead.RawEventID,
			"error_code":    dead.ErrorCode,
		},
	})
}
