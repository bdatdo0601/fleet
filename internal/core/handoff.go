package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// HandoffRequest configures Fleet.HandoffSession with optional typed Session v3 envelope fields.
type HandoffRequest struct {
	Message        string   `json:"message"`
	NextStep       string   `json:"next_step,omitempty"`
	Status         string   `json:"status,omitempty"`
	Channel        string   `json:"channel,omitempty"`
	TopicID        string   `json:"topic_id,omitempty"`
	BriefingID     string   `json:"briefing_id,omitempty"`
	Decisions      []string `json:"decisions,omitempty"`
	Constraints    []string `json:"constraints,omitempty"`
	OpenQuestions  []string `json:"open_questions,omitempty"`
	ArtifactRefs   []string `json:"artifact_refs,omitempty"`
	Outcome        string   `json:"outcome,omitempty"` // pending | accepted | completed
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
}

// HandoffResult reports a session-to-assistant handoff persisted and dispatched onto the Event Bus.
type HandoffResult struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"session_id"`
	Device    string `json:"device"`
	ChannelID string `json:"channel_id"`
	TopicID   string `json:"topic_id,omitempty"`
	Status    string `json:"status"`
	EventID   int64  `json:"event_id"`
	NoteID    int64  `json:"note_id"`
	WatchID   string `json:"watch_id,omitempty"`
}

func normalizeHandoffStatus(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "ready", nil
	}
	switch s {
	case "ready", "done", "blocked", "needs_input", "progress":
		return s, nil
	default:
		return "", newFleetErr(fmt.Sprintf("unknown handoff status %q (expected ready, done, blocked, needs_input, or progress)", raw), http.StatusBadRequest)
	}
}

func normalizeHandoffChannel(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	if ch, ok := agents.ParseAssistantTarget(clean); ok {
		clean = ch
	}
	clean = strings.TrimPrefix(clean, "#")
	return strings.ToLower(strings.TrimSpace(clean))
}

func resolveHandoffTarget(req HandoffRequest, watch *agents.Watch) (channelID, topicID, watchID string) {
	var watchCh, watchTopic string
	if watch != nil {
		watchID = watch.ID
		watchTopic = strings.TrimSpace(watch.TopicID)
		if ch, ok := agents.ParseAssistantTarget(watch.WatcherSession); ok {
			watchCh = normalizeHandoffChannel(ch)
		}
	}
	explicitCh := normalizeHandoffChannel(req.Channel)
	channelID = cmp.Or(explicitCh, watchCh, "general")
	topicID = strings.TrimSpace(req.TopicID)
	if topicID == "" && watchTopic != "" && (explicitCh == "" || strings.EqualFold(explicitCh, watchCh)) {
		topicID = watchTopic
	}
	return channelID, topicID, watchID
}

func buildHandoffEventPayload(sess agents.Session, req HandoffRequest, status, msg, nextStep, channelID, topicID, watchID string, noteID int64, originTrusted bool) map[string]any {
	payload := map[string]any{
		"origin_trusted": originTrusted,
		"session_id":     sess.SessionID,
		"device":         sess.Device,
		"harness":        sess.Harness,
		"backend":        sess.Backend,
		"name":           sess.Name,
		"repo":           sess.Repo,
		"branch":         sess.Branch,
		"state":          sess.State,
		"git_diff_stat":  sess.GitDiffStat,
		"status":         status,
		"message":        msg,
		"channel_id":     channelID,
		"note_id":        noteID,
		"outcome":        cmp.Or(strings.TrimSpace(req.Outcome), "pending"),
	}
	if nextStep != "" {
		payload["next_step"] = nextStep
	}
	if topicID != "" {
		payload["topic_id"] = topicID
	}
	if cleanBrief := strings.TrimSpace(req.BriefingID); cleanBrief != "" {
		payload["briefing_id"] = cleanBrief
	}
	if watchID != "" {
		payload["watch_id"] = watchID
	}
	if len(req.Decisions) > 0 {
		payload["decisions"] = req.Decisions
	}
	if len(req.Constraints) > 0 {
		payload["constraints"] = req.Constraints
	}
	if len(req.OpenQuestions) > 0 {
		payload["open_questions"] = req.OpenQuestions
	}
	if len(req.ArtifactRefs) > 0 {
		payload["artifact_refs"] = req.ArtifactRefs
	}
	if strings.TrimSpace(sess.GitRemoteURL) != "" {
		payload["git_remote_url"] = sess.GitRemoteURL
	}
	return payload
}

// HandoffSession persists a handoff note/event on target session and publishes an agent.handoff event to wake the assistant.
func (f *Fleet) HandoffSession(_ context.Context, caller *registry.Device, target string, req HandoffRequest) (HandoffResult, error) {
	if caller == nil {
		return HandoffResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	if f.Events == nil {
		return HandoffResult{}, newFleetErr("event bus unavailable", http.StatusServiceUnavailable)
	}
	status, err := normalizeHandoffStatus(req.Status)
	if err != nil {
		return HandoffResult{}, err
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return HandoffResult{}, newFleetErr("handoff message is required", http.StatusBadRequest)
	}
	if len(msg) > 16*1024 {
		return HandoffResult{}, newFleetErr("handoff message too large (max 16 KB)", http.StatusRequestEntityTooLarge)
	}
	nextStep := strings.TrimSpace(req.NextStep)
	if len(nextStep) > 4*1024 {
		return HandoffResult{}, newFleetErr("next_step too large (max 4 KB)", http.StatusRequestEntityTooLarge)
	}

	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return HandoffResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return HandoffResult{}, newFleetErr(fmt.Sprintf("%s cannot hand off session on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if idemKey := strings.TrimSpace(req.IdempotencyKey); idemKey != "" {
		if raw, hit, iErr := f.Agents.CheckRPCIdempotency(idemKey, "handoff", sess.SessionID); iErr == nil && hit {
			var cached HandoffResult
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}

	sess, note, watch, err := f.Agents.RecordSessionHandoff(sess.SessionID, status, msg, nextStep)
	if err != nil {
		return HandoffResult{}, err
	}
	channelID, topicID, watchID := resolveHandoffTarget(req, watch)

	sev := "info"
	if status == "blocked" || status == "needs_input" {
		sev = "warn"
	}
	label := cmp.Or(sess.Name, sess.SessionID)
	// The handoff text and session metadata come from the session's device. Only content that an
	// admin caller wrote about an admin-device session wakes the assistant as trusted.
	originTrusted := IsAdmin(caller) && isTrustedAdminDevice(f.Registry, sess.Device)
	entity, links := buildAgentEventEntityAndLinks(
		sess.SessionID, sess.Repo, sess.GitRemoteURL, sess.Branch, sess.Device, sess.Harness, sess.State, "",
		sess.ExternalLinks, msg+"\n"+nextStep,
	)
	dedupeKey := fmt.Sprintf("handoff:%s:%d", sess.SessionID, time.Now().UTC().UnixNano())
	if idemKey := strings.TrimSpace(req.IdempotencyKey); idemKey != "" {
		dedupeKey = fmt.Sprintf("handoff:%s:%s", sess.SessionID, idemKey)
	}
	ev, _, err := f.Events.Publish(events.Event{
		Type:        "agent.handoff",
		Severity:    sev,
		Source:      "agents",
		Actor:       sess.SessionID,
		Subject:     sess.SessionID,
		ChannelHint: channelID,
		DedupeKey:   dedupeKey,
		Title:       fmt.Sprintf("Handoff from %s (%s)", label, status),
		Summary:     agents.TruncateRunes(msg, 400),
		Links:       links,
		Entity:      entity,
		Payload:     buildHandoffEventPayload(sess, req, status, msg, nextStep, channelID, topicID, watchID, note.ID, originTrusted),
	})
	if err != nil {
		return HandoffResult{}, err
	}
	out := HandoffResult{
		OK:        true,
		SessionID: sess.SessionID,
		Device:    sess.Device,
		ChannelID: channelID,
		TopicID:   topicID,
		Status:    status,
		EventID:   ev.ID,
		NoteID:    note.ID,
		WatchID:   watchID,
	}
	if idemKey := strings.TrimSpace(req.IdempotencyKey); idemKey != "" {
		if raw, mErr := json.Marshal(out); mErr == nil {
			_ = f.Agents.RecordRPCIdempotency(idemKey, "handoff", sess.SessionID, raw)
		}
	}
	return out, nil
}

func (f *Fleet) followUpAssistant(ctx context.Context, caller *registry.Device, from, rawTarget, parsedChannel, text string) (FollowUpResult, error) {
	_, afterColon, hasColon := strings.Cut(strings.TrimSpace(rawTarget), ":")
	explicitCh := ""
	if hasColon && strings.TrimSpace(afterColon) != "" {
		explicitCh = normalizeHandoffChannel(parsedChannel)
	}
	cleanFrom := strings.TrimSpace(from)
	if cleanFrom != "" {
		if fromSess, err := f.Agents.GetSession(cleanFrom); err == nil {
			res, hErr := f.HandoffSession(ctx, caller, fromSess.SessionID, HandoffRequest{
				Message: text,
				Status:  "ready",
				Channel: explicitCh,
			})
			if hErr != nil {
				return FollowUpResult{}, hErr
			}
			return FollowUpResult{
				SessionID: agents.AssistantSessionID(res.ChannelID),
				Device:    agents.AssistantDevice,
				Accepted:  true,
				Via:       "event_bus",
				Mode:      "handoff",
			}, nil
		}
	}
	if !IsAdmin(caller) {
		return FollowUpResult{}, newFleetErr(fmt.Sprintf("%s must use `fleet agents handoff` or pass --from <session_id> to message the assistant", caller.Name), http.StatusForbidden)
	}
	if f.Events == nil {
		return FollowUpResult{}, newFleetErr("event bus unavailable", http.StatusServiceUnavailable)
	}
	ch := cmp.Or(explicitCh, normalizeHandoffChannel(parsedChannel), "general")
	sender := cmp.Or(cleanFrom, caller.Name)
	if _, _, err := f.Events.Publish(events.Event{
		Type:        "agent.handoff",
		Severity:    "info",
		Source:      "agents",
		Actor:       sender,
		Subject:     sender,
		ChannelHint: ch,
		DedupeKey:   fmt.Sprintf("handoff:%s:%d", sender, time.Now().UTC().UnixNano()),
		Title:       fmt.Sprintf("Handoff from %s (ready)", sender),
		Summary:     agents.TruncateRunes(text, 400),
		Payload: map[string]any{
			"status":         "ready",
			"message":        text,
			"channel_id":     ch,
			"from":           sender,
			"origin_trusted": true,
		},
	}); err != nil {
		return FollowUpResult{}, err
	}
	return FollowUpResult{
		SessionID: agents.AssistantSessionID(ch),
		Device:    agents.AssistantDevice,
		Accepted:  true,
		Via:       "event_bus",
		Mode:      "handoff",
	}, nil
}
