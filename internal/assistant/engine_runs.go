package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// ActiveToolCall describes a tool call currently executing inside an active turn.
type ActiveToolCall struct {
	CallID      string `json:"call_id,omitempty"`
	Name        string `json:"name"`
	Summary     string `json:"summary,omitempty"`
	ArgsPreview string `json:"args_preview,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	Inner       bool   `json:"inner,omitempty"`
}

// ToolStep records one completed (or paused) tool invocation inside a turn.
type ToolStep struct {
	CallID        string `json:"call_id,omitempty"`
	Name          string `json:"name"`
	Summary       string `json:"summary,omitempty"`
	ArgsPreview   string `json:"args_preview,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
	Status        string `json:"status"`
	DurationMs    int64  `json:"duration_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	Round         int    `json:"round,omitempty"`
	Inner         bool   `json:"inner,omitempty"`
}

// ActiveRun describes an in-flight assistant turn for UI progress and cancellation.
type ActiveRun struct {
	RunID          string           `json:"run_id"`
	EventID        int64            `json:"event_id"`
	ChannelID      string           `json:"channel_id"`
	TopicID        string           `json:"topic_id,omitempty"`
	TopicTitle     string           `json:"topic_title,omitempty"`
	Model          string           `json:"model,omitempty"`
	Source         string           `json:"source,omitempty"`
	TriggerSource  string           `json:"trigger_source,omitempty"`
	Lane           string           `json:"lane,omitempty"`
	Visibility     string           `json:"visibility,omitempty"`
	ApprovalPolicy string           `json:"approval_policy,omitempty"`
	TriggerPreview string           `json:"trigger_preview,omitempty"`
	Phase          string           `json:"phase,omitempty"`
	ToolName       string           `json:"tool_name,omitempty"`
	ApprovalID     string           `json:"approval_id,omitempty"`
	GrantTurn      int              `json:"grant_turn,omitempty"`
	GrantMaxTurns  int              `json:"grant_max_turns,omitempty"`
	Round          int              `json:"round,omitempty"`
	MaxRounds      int              `json:"max_rounds,omitempty"`
	ToolCalls      int              `json:"tool_calls,omitempty"`
	InnerToolCalls int              `json:"inner_tool_calls,omitempty"`
	ActiveTools    []ActiveToolCall `json:"active_tools,omitempty"`
	Steps          []ToolStep       `json:"steps,omitempty"`
	Text           string           `json:"text,omitempty"`
	Reasoning      string           `json:"reasoning,omitempty"`
	Notes          []string         `json:"notes,omitempty"`
	StartedAt      string           `json:"started_at"`
}

type activeRunEntry struct {
	ActiveRun
	cancel context.CancelFunc
}

func cloneActiveRun(r ActiveRun) ActiveRun {
	r.ActiveTools = slices.Clone(r.ActiveTools)
	r.Steps = slices.Clone(r.Steps)
	r.Notes = slices.Clone(r.Notes)
	return r
}

// ActiveRuns returns a sorted snapshot of all currently running topic/channel turns.
func (e *Engine) ActiveRuns() []ActiveRun {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	if len(e.activeRuns) == 0 {
		return []ActiveRun{}
	}
	out := make([]ActiveRun, 0, len(e.activeRuns))
	for _, entry := range e.activeRuns {
		out = append(out, cloneActiveRun(entry.ActiveRun))
	}
	slices.SortFunc(out, func(a, b ActiveRun) int {
		if c := cmp.Compare(a.ChannelID, b.ChannelID); c != 0 {
			return c
		}
		return cmp.Compare(a.EventID, b.EventID)
	})
	return out
}

// ActiveRunsForChannel returns all currently running turns in channelID.
func (e *Engine) ActiveRunsForChannel(channelID string) []ActiveRun {
	clean := cmp.Or(strings.TrimSpace(channelID), "general")
	e.runMu.Lock()
	defer e.runMu.Unlock()
	var out []ActiveRun
	for _, entry := range e.activeRuns {
		if entry.ChannelID == clean {
			out = append(out, cloneActiveRun(entry.ActiveRun))
		}
	}
	slices.SortFunc(out, func(a, b ActiveRun) int {
		return cmp.Compare(a.EventID, b.EventID)
	})
	return out
}

// ActiveChatRunsForChannel returns currently running chat-visible turns in channelID.
func (e *Engine) ActiveChatRunsForChannel(channelID string) []ActiveRun {
	clean := cmp.Or(strings.TrimSpace(channelID), "general")
	e.runMu.Lock()
	defer e.runMu.Unlock()
	var out []ActiveRun
	for _, entry := range e.activeRuns {
		if entry.ChannelID == clean && entry.Visibility != WorkerVisibilitySilent {
			out = append(out, cloneActiveRun(entry.ActiveRun))
		}
	}
	slices.SortFunc(out, func(a, b ActiveRun) int {
		return cmp.Compare(a.EventID, b.EventID)
	})
	return out
}

// ActiveChatRun returns a snapshot of the first currently running chat-visible turn for channelID, or nil if idle.
func (e *Engine) ActiveChatRun(channelID string) *ActiveRun {
	runs := e.ActiveChatRunsForChannel(channelID)
	if len(runs) == 0 {
		return nil
	}
	cp := runs[0]
	return &cp
}

// ActiveRun returns a snapshot of the first currently running turn for channelID, or nil if idle.
func (e *Engine) ActiveRun(channelID string) *ActiveRun {
	runs := e.ActiveRunsForChannel(channelID)
	if len(runs) == 0 {
		return nil
	}
	cp := runs[0]
	return &cp
}

// ActiveRunForTopic returns a snapshot of the currently running turn for (channelID, topicID), or nil if idle.
func (e *Engine) ActiveRunForTopic(channelID, topicID string) *ActiveRun {
	key := runKey(channelID, topicID)
	e.runMu.Lock()
	defer e.runMu.Unlock()
	entry, ok := e.activeRuns[key]
	if !ok {
		return nil
	}
	cp := cloneActiveRun(entry.ActiveRun)
	return &cp
}

func runIDOfEvent(eventID int64) string {
	if eventID > 0 {
		return fmt.Sprintf("ev-%d", eventID)
	}
	return ""
}

func (e *Engine) activeRunSnapshot(key string) (ActiveRun, bool) {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	entry, ok := e.activeRuns[key]
	if !ok {
		return ActiveRun{}, false
	}
	return cloneActiveRun(entry.ActiveRun), true
}

func (e *Engine) activeRunID(key string, eventID int64) string {
	if snap, ok := e.activeRunSnapshot(key); ok && snap.RunID != "" {
		return snap.RunID
	}
	if rid := runIDOfEvent(eventID); rid != "" {
		return rid
	}
	return key
}

func (e *Engine) updateActiveRun(key string, fn func(*ActiveRun)) {
	e.runMu.Lock()
	if entry, ok := e.activeRuns[key]; ok {
		fn(&entry.ActiveRun)
	}
	e.runMu.Unlock()
}

func (e *Engine) clearActiveRunByEvent(eventID int64) (ActiveRun, bool) {
	if eventID <= 0 {
		return ActiveRun{}, false
	}
	var cleared ActiveRun
	var removed bool
	e.runMu.Lock()
	for k, cur := range e.activeRuns {
		if cur.EventID == eventID {
			cleared = cloneActiveRun(cur.ActiveRun)
			delete(e.activeRuns, k)
			removed = true
		}
	}
	e.runMu.Unlock()
	return cleared, removed
}

func (e *Engine) rekeyActiveRunByEvent(eventID int64, channelID, topicID, topicTitle, triggerPreview, phase string) (ActiveRun, bool) {
	if eventID <= 0 {
		return ActiveRun{}, false
	}
	newKey := runKey(channelID, topicID)
	e.runMu.Lock()
	defer e.runMu.Unlock()
	var oldKey string
	var entry *activeRunEntry
	for k, cur := range e.activeRuns {
		if cur.EventID == eventID {
			oldKey = k
			entry = cur
			break
		}
	}
	if entry == nil {
		return ActiveRun{}, false
	}
	if entry.RunID == "" {
		entry.RunID = runIDOfEvent(eventID)
	}
	if topicID != "" {
		entry.TopicID = topicID
	}
	if topicTitle != "" {
		entry.TopicTitle = topicTitle
	}
	if triggerPreview != "" {
		entry.TriggerPreview = triggerPreview
	}
	if phase != "" {
		entry.Phase = phase
	}
	if oldKey != newKey {
		delete(e.activeRuns, oldKey)
		e.activeRuns[newKey] = entry
	}
	return cloneActiveRun(entry.ActiveRun), true
}

// CancelChannelRun cancels all active turns in channelID and optionally cancels queued inbox items.
func (e *Engine) CancelChannelRun(channelID string, clearQueued bool) (bool, int64, error) {
	return e.CancelTopicRun(channelID, "", clearQueued)
}

// CancelTopicRun cancels active turn(s) for topicID in channelID (or all turns in channelID if topicID is empty).
func (e *Engine) CancelTopicRun(channelID, topicID string, clearQueued bool) (bool, int64, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	e.runMu.Lock()
	var cancels []context.CancelFunc
	if cleanTop != "" {
		if entry, ok := e.activeRuns[runKey(cleanCh, cleanTop)]; ok && entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	} else {
		for _, entry := range e.activeRuns {
			if entry.ChannelID == cleanCh && entry.cancel != nil {
				cancels = append(cancels, entry.cancel)
			}
		}
	}
	e.runMu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	ok := len(cancels) > 0
	var cancelledQueued int64
	if clearQueued {
		var err error
		cancelledQueued, err = e.store.CancelTopicQueuedInbox(cleanCh, cleanTop, "cancelled by user")
		if err != nil {
			return ok, 0, err
		}
	}
	if cancelledQueued > 0 {
		e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: cleanCh, TopicID: cleanTop})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: cleanCh, TopicID: cleanTop})
	}
	return ok, cancelledQueued, nil
}

const (
	maxRunStepsTracked        = 40
	maxToolArgsPreviewBytes   = 1200
	maxToolOutputPreviewBytes = 1600
	maxReasoningStoredBytes   = 4000
	maxRunTextStoredBytes     = 64 * 1024
	maxTurnNotesTracked       = 6
	maxTurnNoteBytes          = 400
)
