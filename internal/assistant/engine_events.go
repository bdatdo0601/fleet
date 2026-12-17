package assistant

import (
	"net/http"
	"strings"
	"time"
)

// StreamEvent is pushed over SSE to open Fleet Console #chat sessions.
type StreamEvent struct {
	Type      string `json:"type"`
	Seq       uint64 `json:"seq,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	TopicID   string `json:"topic_id,omitempty"`
	Data      any    `json:"data,omitempty"`
}

// SubscribeWithSeq registers an SSE subscriber channel and returns the latest emitted event sequence number.
func (e *Engine) SubscribeWithSeq() (chan StreamEvent, uint64) {
	ch := make(chan StreamEvent, 512)
	e.subMu.Lock()
	e.subscribers[ch] = struct{}{}
	seq := e.eventSeq.Load()
	e.subMu.Unlock()
	return ch, seq
}

// CurrentEventSeq returns the latest monotonically increasing StreamEvent sequence number.
func (e *Engine) CurrentEventSeq() uint64 {
	if e == nil {
		return 0
	}
	return e.eventSeq.Load()
}

// Unsubscribe removes an SSE subscriber channel.
func (e *Engine) Unsubscribe(ch chan StreamEvent) {
	e.subMu.Lock()
	delete(e.subscribers, ch)
	e.subMu.Unlock()
}

func (e *Engine) hasSubscribers() bool {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	return len(e.subscribers) > 0
}

// RecordWebPresenceDetail tracks Fleet Console tab visibility, user activity, route, channel, and focused topic.
func (e *Engine) RecordWebPresenceDetail(visible, active bool, route, channelID, topicID string) {
	if e == nil {
		return
	}
	e.presenceMu.Lock()
	e.webPresenceSeen = true
	if visible {
		e.webLastVisibleAt = time.Now()
		e.webPresenceActive = active
		e.webVisibleRoute = strings.ToLower(strings.TrimSpace(route))
		e.webVisibleChannel = strings.TrimSpace(channelID)
		e.webVisibleTopic = strings.TrimSpace(topicID)
	} else {
		e.webLastVisibleAt = time.Time{}
		e.webPresenceActive = false
		e.webVisibleRoute = ""
		e.webVisibleChannel = ""
		e.webVisibleTopic = ""
	}
	e.presenceMu.Unlock()
}

// IsWebUserViewing reports whether an open Fleet Console tab was recently reported visible and active.
func (e *Engine) IsWebUserViewing(now time.Time) bool {
	if e == nil || !e.hasSubscribers() {
		return false
	}
	e.presenceMu.Lock()
	seen := e.webPresenceSeen
	active := e.webPresenceActive
	last := e.webLastVisibleAt
	e.presenceMu.Unlock()
	if !seen {
		return true
	}
	return active && !last.IsZero() && now.Sub(last) <= webPresenceTTLSeconds*time.Second
}

// ListDelegations returns all active assistant watch delegations sorted/normalized (never nil).
func (e *Engine) ListDelegations() ([]AgentWatchInfo, error) {
	if e == nil || e.deps == nil {
		return []AgentWatchInfo{}, nil
	}
	watches, err := e.deps.ListWatches("")
	if err != nil {
		return nil, err
	}
	if watches == nil {
		return []AgentWatchInfo{}, nil
	}
	return watches, nil
}

// DeleteWatch removes an active session watch by its ID and publishes a watch_deleted SSE event.
func (e *Engine) DeleteWatch(id string) (int, error) {
	if e == nil || e.deps == nil {
		return 0, newErr("fleet watch control unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(id)
	if !strings.HasPrefix(cleanID, "w-") {
		return 0, newErr("invalid watch id", http.StatusBadRequest)
	}
	deleted, err := e.deps.DeleteWatch("", cleanID)
	if err != nil {
		return 0, err
	}
	if deleted > 0 {
		e.publishEvent(StreamEvent{
			Type: "watch_deleted",
			Data: map[string]any{"id": cleanID, "deleted": deleted},
		})
	}
	return deleted, nil
}

// PublishSessionProgress broadcasts a zero-token live session progress snapshot to SSE subscribers.
func (e *Engine) PublishSessionProgress(sess any) {
	if e == nil || sess == nil {
		return
	}
	e.publishEvent(StreamEvent{
		Type: "session_progress",
		Data: sess,
	})
}

func (e *Engine) publishEvent(ev StreamEvent) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	ev.Seq = e.eventSeq.Add(1)
	for ch := range e.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (e *Engine) notify() {
	select {
	case e.notifyCh <- struct{}{}:
	default:
	}
	e.publishEvent(StreamEvent{Type: "inbox_updated"})
}
