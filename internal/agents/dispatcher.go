package agents

import "sync"

type dispatchItem struct {
	progress   *Session
	transition *StateTransition
	triggers   []watchTrigger
	noteTr     *StateTransition
}

type watchSubscriber struct {
	mu     sync.Mutex
	closed bool
	queue  []StateTransition
	notify chan struct{}
}

func newWatchSubscriber() *watchSubscriber {
	return &watchSubscriber{
		notify: make(chan struct{}, 1),
	}
}

func (s *watchSubscriber) push(ev StateTransition) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.queue = append(s.queue, ev)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *watchSubscriber) pop() (StateTransition, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return StateTransition{}, false
	}
	ev := s.queue[0]
	s.queue = s.queue[1:]
	if len(s.queue) > 0 {
		select {
		case s.notify <- struct{}{}:
		default:
		}
	}
	return ev, true
}

func (s *watchSubscriber) close() {
	s.mu.Lock()
	s.closed = true
	s.queue = nil
	s.mu.Unlock()
}

// enqueueDispatchLocked appends one post-commit fan-out batch while h.mu is held so
// drainDispatcher delivers callbacks and watch wakeups in strict SQLite commit order
// with zero non-blocking channel drops (specs/tla/SessionV3.tla, OrderedFanOut).
func (h *Hub) enqueueDispatchLocked(item dispatchItem) {
	if h.closed {
		return
	}
	h.dispatchQueue = append(h.dispatchQueue, item)
}

// drainDispatcher serializes all post-commit fan-out outside h.mu in FIFO commit order.
func (h *Hub) drainDispatcher() {
	h.dispatchMu.Lock()
	defer h.dispatchMu.Unlock()
	for {
		h.mu.Lock()
		if len(h.dispatchQueue) == 0 {
			h.mu.Unlock()
			return
		}
		batch := h.dispatchQueue
		h.dispatchQueue = nil
		onTr := h.onTransition
		onProgress := h.onProgress
		onWatch := h.onWatchTriggered
		subs := make([]*watchSubscriber, 0, len(h.watchSubs))
		for s := range h.watchSubs {
			subs = append(subs, s)
		}
		h.mu.Unlock()

		for _, item := range batch {
			if item.transition != nil {
				for _, s := range subs {
					s.push(*item.transition)
				}
			}
			if item.noteTr != nil {
				for _, s := range subs {
					s.push(*item.noteTr)
				}
			}
			if item.progress != nil && onProgress != nil {
				onProgress(*item.progress)
			}
			if item.transition != nil && onTr != nil {
				onTr(*item.transition)
			}
			if onWatch != nil {
				for _, trig := range item.triggers {
					onWatch(trig.Watch, trig.Event)
				}
			}
		}
	}
}
