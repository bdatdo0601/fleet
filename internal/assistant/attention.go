package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	metaKeyAttentionSessionAcks   = "attention_session_acks"
	attentionIdleLookback         = 24 * time.Hour
	attentionSessionAckRetention  = 7 * 24 * time.Hour
	attentionSessionAckMaxEntries = 200
)

type attentionSessionAck struct {
	StateChangedAt string `json:"state_changed_at"`
	AckedAt        string `json:"acked_at"`
}

type attentionProgressStep struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

type attentionLiveProgress struct {
	Phase        string                  `json:"phase,omitempty"`
	Steps        []attentionProgressStep `json:"steps,omitempty"`
	RecentText   string                  `json:"recent_text,omitempty"`
	FilesTouched []string                `json:"files_touched,omitempty"`
	CommandsRun  []string                `json:"commands_run,omitempty"`
	Links        []string                `json:"links,omitempty"`
	LastError    string                  `json:"last_error,omitempty"`
	UpdatedAt    string                  `json:"updated_at,omitempty"`
}

type attentionCapabilityStatus struct {
	OK           bool   `json:"ok"`
	Code         string `json:"code,omitempty"`
	Via          string `json:"via,omitempty"`
	Reason       string `json:"reason,omitempty"`
	ParallelSafe bool   `json:"parallel_safe,omitempty"`
}

type attentionCapabilities struct {
	RemoteUI      string                    `json:"remote_ui,omitempty"`
	FollowUpIdle  attentionCapabilityStatus `json:"follow_up_idle"`
	SteerMidTurn  attentionCapabilityStatus `json:"steer_mid_turn"`
	LiveStream    attentionCapabilityStatus `json:"live_stream"`
	RemoteApprove attentionCapabilityStatus `json:"remote_approve"`
}

type attentionAgentSnapshot struct {
	SessionID       string                 `json:"session_id"`
	Device          string                 `json:"device"`
	Harness         string                 `json:"harness"`
	Backend         string                 `json:"backend"`
	Name            string                 `json:"name"`
	Title           string                 `json:"title"`
	Repo            string                 `json:"repo"`
	Branch          string                 `json:"branch"`
	CWD             string                 `json:"cwd"`
	State           string                 `json:"state"`
	StateChangedAt  string                 `json:"state_changed_at"`
	StateAgeSeconds int                    `json:"state_age_seconds"`
	WaitingSeconds  *int                   `json:"waiting_seconds,omitempty"`
	PendingAction   map[string]string      `json:"pending_action,omitempty"`
	Capabilities    *attentionCapabilities `json:"effective_capabilities,omitempty"`
	LiveProgress    *attentionLiveProgress `json:"live_progress,omitempty"`
	Summary         string                 `json:"summary"`
	GitDiffStat     string                 `json:"git_diff_stat"`
	TurnCount       int                    `json:"turn_count"`
	UpdatedAt       string                 `json:"updated_at"`
	LastDigest      *struct {
		FinalAssistant string `json:"final_assistant"`
	} `json:"last_digest,omitempty"`
}

// AttentionAgentItem represents one live agent session needing user review or action.
type AttentionAgentItem struct {
	SessionID       string                 `json:"session_id"`
	Device          string                 `json:"device"`
	Harness         string                 `json:"harness"`
	Backend         string                 `json:"backend"`
	Name            string                 `json:"name"`
	Title           string                 `json:"title"`
	Repo            string                 `json:"repo"`
	Branch          string                 `json:"branch"`
	CWD             string                 `json:"cwd"`
	State           string                 `json:"state"`
	StateChangedAt  string                 `json:"state_changed_at"`
	StateAgeSeconds int                    `json:"state_age_seconds"`
	WaitingSeconds  *int                   `json:"waiting_seconds,omitempty"`
	PendingAction   map[string]string      `json:"pending_action,omitempty"`
	Capabilities    *attentionCapabilities `json:"effective_capabilities,omitempty"`
	LiveProgress    *attentionLiveProgress `json:"live_progress,omitempty"`
	Summary         string                 `json:"summary"`
	LastAssistant   string                 `json:"last_assistant,omitempty"`
	GitDiffStat     string                 `json:"git_diff_stat,omitempty"`
	TurnCount       int                    `json:"turn_count"`
	UpdatedAt       string                 `json:"updated_at"`
	Reason          string                 `json:"reason"`
}

// AttentionTopicItem represents one open needs_user topic in the Attention Inbox.
type AttentionTopicItem struct {
	TopicID          string         `json:"topic_id"`
	ChannelID        string         `json:"channel_id"`
	Slug             string         `json:"slug"`
	Title            string         `json:"title"`
	Summary          string         `json:"summary"`
	Source           string         `json:"source"`
	AttentionState   string         `json:"attention_state"`
	NeedsUser        bool           `json:"needs_user"`
	PendingApprovals int            `json:"pending_approvals"`
	UpdatedAt        string         `json:"updated_at"`
	Bindings         []TopicBinding `json:"bindings,omitempty"`
	CanMute          bool           `json:"can_mute"`
	MuteTarget       string         `json:"mute_target,omitempty"`
	MuteLabel        string         `json:"mute_label,omitempty"`
}

// AttentionCounts holds summary counters for the unified Attention Inbox.
type AttentionCounts struct {
	Total           int `json:"total"`
	UnreadDigest    int `json:"unread_digest"`
	ReadDigest      int `json:"read_digest"`
	EscalatedDigest int `json:"escalated_digest"`
	HandledDigest   int `json:"handled_digest"`
	NoiseDigest     int `json:"noise_digest"`
	WaitingAgents   int `json:"waiting_agents"`
	IdleAgents      int `json:"idle_agents"`
	Topics          int `json:"topics"`
	Approvals       int `json:"approvals"`
	QueuedInbox     int `json:"queued_inbox"`
	RunningInbox    int `json:"running_inbox"`
}

// AttentionFeed aggregates live agent attention items, digest cards, action topics, approvals, active mutes, and notify jobs.
type AttentionFeed struct {
	Agents            []AttentionAgentItem `json:"agents"`
	Digest            []DigestItem         `json:"digest"`
	Topics            []AttentionTopicItem `json:"topics"`
	Approvals         []Approval           `json:"approvals"`
	Mutes             []EventMuteRule      `json:"mutes"`
	NotifyJobs        []NotifyJob          `json:"notify_jobs"`
	RetiredNotifyJobs []NotifyJob          `json:"retired_notify_jobs,omitempty"`
	Counts            AttentionCounts      `json:"counts"`
}

func (e *Engine) loadAttentionSessionAcksLocked(now time.Time) map[string]attentionSessionAck {
	out := make(map[string]attentionSessionAck)
	if e == nil || e.store == nil {
		return out
	}
	raw, ok, err := e.store.GetMeta(metaKeyAttentionSessionAcks)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return out
	}
	var parsed map[string]attentionSessionAck
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return out
	}
	cutoff := now.Add(-attentionSessionAckRetention)
	for sid, ack := range parsed {
		if ts, ok := parseMessageTime(ack.AckedAt); ok && ts.Before(cutoff) {
			continue
		}
		out[sid] = ack
	}
	return out
}

func (e *Engine) saveAttentionSessionAcksLocked(acks map[string]attentionSessionAck) error {
	if e == nil || e.store == nil {
		return nil
	}
	if len(acks) > attentionSessionAckMaxEntries {
		type entry struct {
			sid string
			at  string
		}
		all := make([]entry, 0, len(acks))
		for sid, ack := range acks {
			all = append(all, entry{sid: sid, at: ack.AckedAt})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at > all[j].at })
		trimmed := make(map[string]attentionSessionAck, attentionSessionAckMaxEntries)
		for _, item := range all[:attentionSessionAckMaxEntries] {
			trimmed[item.sid] = acks[item.sid]
		}
		acks = trimmed
	}
	b, err := json.Marshal(acks)
	if err != nil {
		return err
	}
	return e.store.SetMeta(metaKeyAttentionSessionAcks, string(b))
}

func (e *Engine) clearAttentionSessionAck(sessionID string) {
	clean := strings.TrimSpace(sessionID)
	if e == nil || e.store == nil || clean == "" {
		return
	}
	e.routerMu.Lock()
	acks := e.loadAttentionSessionAcksLocked(time.Now().UTC())
	if _, ok := acks[clean]; !ok {
		e.routerMu.Unlock()
		return
	}
	delete(acks, clean)
	_ = e.saveAttentionSessionAcksLocked(acks)
	e.routerMu.Unlock()
}

func (e *Engine) listAttentionAgentSnapshots() ([]attentionAgentSnapshot, error) {
	if e == nil || e.deps == nil {
		return nil, nil
	}
	raw, err := e.deps.ListAgents("", "", "", "", false)
	if err != nil || raw == nil {
		return nil, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var snaps []attentionAgentSnapshot
	if err := json.Unmarshal(b, &snaps); err != nil {
		return nil, err
	}
	return snaps, nil
}

func isAgentWaitingState(state string) bool {
	return state == "waiting_permission" || state == "waiting_question"
}

func buildAttentionAgentItem(s attentionAgentSnapshot, now time.Time, acks map[string]attentionSessionAck) (AttentionAgentItem, bool) {
	state := strings.ToLower(strings.TrimSpace(s.State))
	lastAsst := ""
	if s.LastDigest != nil {
		lastAsst = strings.TrimSpace(s.LastDigest.FinalAssistant)
	}
	var reason string
	var ackStamp string
	switch {
	case isAgentWaitingState(state):
		reason = state
		ackStamp = cmp.Or(strings.TrimSpace(s.StateChangedAt), strings.TrimSpace(s.UpdatedAt))
	case state == "idle":
		if s.TurnCount <= 0 && lastAsst == "" && strings.TrimSpace(s.GitDiffStat) == "" {
			return AttentionAgentItem{}, false
		}
		ts, ok := parseMessageTime(cmp.Or(s.StateChangedAt, s.UpdatedAt))
		if !ok || now.Sub(ts) > attentionIdleLookback {
			return AttentionAgentItem{}, false
		}
		reason = "idle_finished"
		ackStamp = cmp.Or(strings.TrimSpace(s.StateChangedAt), strings.TrimSpace(s.UpdatedAt))
	default:
		// Explicitly exclude working, waiting_process, and closed sessions.
		return AttentionAgentItem{}, false
	}

	if ack, ok := acks[s.SessionID]; ok && ackStamp != "" && ack.StateChangedAt == ackStamp {
		return AttentionAgentItem{}, false
	}

	return AttentionAgentItem{
		SessionID:       s.SessionID,
		Device:          s.Device,
		Harness:         s.Harness,
		Backend:         s.Backend,
		Name:            s.Name,
		Title:           s.Title,
		Repo:            s.Repo,
		Branch:          s.Branch,
		State:           state,
		StateChangedAt:  s.StateChangedAt,
		StateAgeSeconds: s.StateAgeSeconds,
		WaitingSeconds:  s.WaitingSeconds,
		PendingAction:   maps.Clone(s.PendingAction),
		Capabilities:    s.Capabilities,
		LiveProgress:    s.LiveProgress,
		Summary:         s.Summary,
		LastAssistant:   truncateText(lastAsst, 600),
		GitDiffStat:     s.GitDiffStat,
		TurnCount:       s.TurnCount,
		UpdatedAt:       s.UpdatedAt,
		Reason:          reason,
	}, true
}

func (e *Engine) buildAttentionAgents(now time.Time) ([]AttentionAgentItem, int, int) {
	snaps, err := e.listAttentionAgentSnapshots()
	if err != nil || len(snaps) == 0 {
		return []AttentionAgentItem{}, 0, 0
	}
	e.routerMu.Lock()
	acks := e.loadAttentionSessionAcksLocked(now)
	e.routerMu.Unlock()

	var waiting []AttentionAgentItem
	var idle []AttentionAgentItem
	for _, s := range snaps {
		item, keep := buildAttentionAgentItem(s, now, acks)
		if !keep {
			continue
		}
		if isAgentWaitingState(item.State) {
			waiting = append(waiting, item)
		} else {
			idle = append(idle, item)
		}
	}
	slices.SortStableFunc(waiting, func(a, b AttentionAgentItem) int {
		return strings.Compare(cmp.Or(a.StateChangedAt, a.UpdatedAt), cmp.Or(b.StateChangedAt, b.UpdatedAt))
	})
	slices.SortStableFunc(idle, func(a, b AttentionAgentItem) int {
		return strings.Compare(cmp.Or(b.UpdatedAt, b.StateChangedAt), cmp.Or(a.UpdatedAt, a.StateChangedAt))
	})
	combined := make([]AttentionAgentItem, 0, len(waiting)+len(idle))
	combined = append(combined, waiting...)
	combined = append(combined, idle...)
	return combined, len(waiting), len(idle)
}

func deriveTopicMuteSpec(t Topic, bindings []TopicBinding) (source, target, label string) {
	source = "ops"
	for _, b := range bindings {
		switch b.Provider {
		case "github":
			source = "github"
			if subj := strings.TrimSpace(b.Subject); subj != "" {
				return source, subj, "Mute " + subj
			}
		case "infra":
			source = "infra"
			if subj := strings.TrimSpace(b.Subject); subj != "" {
				return source, subj, "Mute " + subj
			}
		case "agent":
			source = "agent"
			if subj := strings.TrimSpace(b.Subject); subj != "" {
				return source, subj, "Mute session"
			}
		default:
			if chID := strings.TrimSpace(b.ChannelID); chID != "" {
				prov := cmp.Or(strings.TrimSpace(b.Provider), "external")
				acct := cmp.Or(strings.TrimSpace(b.Account), "default")
				return prov, fmt.Sprintf("%s:%s:%s*", prov, acct, chID), "Mute channel"
			}
		}
	}
	if len(t.ActiveSessions) > 0 {
		source = "agent"
		if sid := strings.TrimSpace(t.ActiveSessions[0]); sid != "" {
			return source, sid, "Mute session"
		}
	}
	return source, "", ""
}

func (e *Engine) hasTopicMuteSpec(topicID string) bool {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil {
		return false
	}
	bindings, _ := e.store.ListTopicBindings(top.ID)
	_, target, _ := deriveTopicMuteSpec(*top, bindings)
	return target != ""
}

func (e *Engine) buildAttentionTopics() []AttentionTopicItem {
	if e == nil || e.store == nil {
		return []AttentionTopicItem{}
	}
	topics, err := e.store.ListNeedsUserTopics("", 50)
	if err != nil || len(topics) == 0 {
		return []AttentionTopicItem{}
	}
	pendingByChannel := make(map[string]map[string]int)
	out := make([]AttentionTopicItem, 0, len(topics))
	for _, t := range topics {
		if t.ChannelID == "events" {
			continue
		}
		if _, loaded := pendingByChannel[t.ChannelID]; !loaded {
			pendingByChannel[t.ChannelID] = e.store.PendingApprovalsByTopic(t.ChannelID)
		}
		bindings, _ := e.store.ListTopicBindings(t.ID)
		src, muteTarget, muteLabel := deriveTopicMuteSpec(t, bindings)
		out = append(out, AttentionTopicItem{
			TopicID:          t.ID,
			ChannelID:        t.ChannelID,
			Slug:             t.Slug,
			Title:            t.Title,
			Summary:          t.Summary,
			Source:           src,
			AttentionState:   "needs_user",
			NeedsUser:        t.NeedsUser,
			PendingApprovals: pendingByChannel[t.ChannelID][t.ID],
			UpdatedAt:        t.UpdatedAt,
			Bindings:         bindings,
			CanMute:          muteTarget != "",
			MuteTarget:       muteTarget,
			MuteLabel:        muteLabel,
		})
	}
	return out
}

// BuildAttentionFeed returns the unified live Attention Inbox feed without invoking any LLM.
func (e *Engine) BuildAttentionFeed(_ context.Context) (AttentionFeed, error) {
	if e == nil || e.store == nil {
		return AttentionFeed{}, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	agentItems, waitingCount, idleCount := e.buildAttentionAgents(now)
	topicItems := e.buildAttentionTopics()
	approvals, err := e.store.ListActivePendingApprovals(30)
	if err != nil || approvals == nil {
		approvals = []Approval{}
	}
	mutes := e.ListEventMutes(now)
	if mutes == nil {
		mutes = []EventMuteRule{}
	}
	allJobs, _ := e.ListNotifyJobs(true)
	activeJobs := []NotifyJob{}
	var retiredJobs []NotifyJob
	for _, j := range allJobs {
		if j.Status == NotifyJobStatusActive {
			activeJobs = append(activeJobs, j)
		} else if len(retiredJobs) < 10 {
			retiredJobs = append(retiredJobs, j)
		}
	}
	digestItems, _ := e.ListDigestItems(DigestStatusUnread, "", "", 40)
	if digestItems == nil {
		digestItems = []DigestItem{}
	}
	unreadDigest := e.store.CountUnreadDigestItems()
	readDigest := e.store.CountReadDigestItems()
	escalatedDigest := e.store.CountDigestItemsByStatus(DigestStatusEscalated)
	handledDigest := e.store.CountDigestItemsByStatus(DigestStatusHandled)
	noiseDigest := e.store.CountDigestItemsByStatus(DigestStatusNoise)
	inboxCounts := e.store.InboxStatusCounts()
	return AttentionFeed{
		Agents:            agentItems,
		Digest:            digestItems,
		Topics:            topicItems,
		Approvals:         approvals,
		Mutes:             mutes,
		NotifyJobs:        activeJobs,
		RetiredNotifyJobs: retiredJobs,
		Counts: AttentionCounts{
			Total:           waitingCount + idleCount + len(topicItems) + len(approvals) + unreadDigest,
			UnreadDigest:    unreadDigest,
			ReadDigest:      readDigest,
			EscalatedDigest: escalatedDigest,
			HandledDigest:   handledDigest,
			NoiseDigest:     noiseDigest,
			WaitingAgents:   waitingCount,
			IdleAgents:      idleCount,
			Topics:          len(topicItems),
			Approvals:       len(approvals),
			QueuedInbox:     inboxCounts["queued"],
			RunningInbox:    inboxCounts["running"],
		},
	}, nil
}

// PublishAttentionUpdated broadcasts a zero-token attention_updated SSE event.
func (e *Engine) PublishAttentionUpdated(kind, sessionID, state string) {
	if e == nil {
		return
	}
	data := map[string]any{}
	cleanKind := strings.TrimSpace(kind)
	if cleanKind != "" {
		data["kind"] = cleanKind
	}
	cleanSID := strings.TrimSpace(sessionID)
	if cleanSID != "" {
		data["session_id"] = cleanSID
	}
	cleanState := strings.ToLower(strings.TrimSpace(state))
	if cleanState != "" {
		data["state"] = cleanState
	}
	if cleanKind == "agent" && cleanSID != "" {
		switch cleanState {
		case "working", "waiting_permission", "waiting_question":
			e.markSessionTurnActive(cleanSID)
		case "closed":
			e.clearIdleNotifyState(cleanSID)
		}
	}
	e.publishEvent(StreamEvent{
		Type: "attention_updated",
		Data: data,
	})
}

// AttentionBadgeCount returns the total badge count for the unified Attention Inbox.
func (e *Engine) AttentionBadgeCount() int {
	if e == nil || e.store == nil {
		return 0
	}
	feed, err := e.BuildAttentionFeed(context.Background())
	if err != nil {
		return 0
	}
	return feed.Counts.Total
}

// AckAttentionSession marks a session's current state_changed_at snapshot as acknowledged.
func (e *Engine) AckAttentionSession(sessionID, stateChangedAt string) error {
	cleanID := strings.TrimSpace(sessionID)
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", 503)
	}
	if cleanID == "" {
		return newErr("session_id is required", 400)
	}
	stamp := strings.TrimSpace(stateChangedAt)
	if stamp == "" {
		snaps, _ := e.listAttentionAgentSnapshots()
		for _, s := range snaps {
			if s.SessionID == cleanID {
				stamp = cmp.Or(strings.TrimSpace(s.StateChangedAt), strings.TrimSpace(s.UpdatedAt))
				break
			}
		}
	}
	now := time.Now().UTC()
	stamp = cmp.Or(stamp, now.Format(time.RFC3339))

	e.routerMu.Lock()
	acks := e.loadAttentionSessionAcksLocked(now)
	acks[cleanID] = attentionSessionAck{
		StateChangedAt: stamp,
		AckedAt:        now.Format(time.RFC3339),
	}
	err := e.saveAttentionSessionAcksLocked(acks)
	e.routerMu.Unlock()
	if err != nil {
		return err
	}
	e.publishEvent(StreamEvent{
		Type: "attention_updated",
		Data: map[string]any{"kind": "agent", "session_id": cleanID, "acked": true},
	})
	return nil
}

// InvestigateAttentionSession queues an on-demand assistant turn (#general or #work) to inspect a session.
func (e *Engine) InvestigateAttentionSession(ctx context.Context, sessionID string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	cleanID := strings.TrimSpace(sessionID)
	if cleanID == "" {
		return nil, newErr("session_id is required", 400)
	}
	snaps, err := e.listAttentionAgentSnapshots()
	if err != nil {
		return nil, err
	}
	var snap *attentionAgentSnapshot
	for i := range snaps {
		if snaps[i].SessionID == cleanID {
			snap = &snaps[i]
			break
		}
	}
	if snap == nil {
		return nil, newErr("live session not found: "+cleanID, http.StatusNotFound)
	}

	targetChID := resolveEventTargetChannel(e.Config().Events, events.Event{
		Type: "agent.transition",
		Payload: map[string]any{
			"repo": snap.Repo,
			"cwd":  snap.CWD,
		},
	})
	ch, err := e.store.GetChannel(targetChID)
	if err != nil || ch == nil {
		ch, err = e.store.GetChannel("general")
	}
	if err != nil || ch == nil {
		return nil, newErr("target channel unavailable", 503)
	}
	var topicID string
	if matches, mErr := e.store.FindOngoingTopicsBySession(cleanID); mErr == nil {
		for _, m := range matches {
			if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
				topicID = m.ID
				break
			}
		}
	}
	label := cmp.Or(snap.Name, snap.Title, cleanID)
	if topicID == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        "Session: " + truncateText(label, 60),
			Status:       TopicStatusOngoing,
		})
		if cErr != nil {
			return nil, cErr
		}
		topicID = created.ID
	}
	e.bindTopicSession(topicID, cleanID)
	e.bindTopicOpsContexts(topicID, []TopicBinding{{
		Provider:    "agent",
		Account:     cmp.Or(strings.ToLower(strings.TrimSpace(snap.Device)), "default"),
		ChannelID:   cleanID,
		ChannelType: "session",
		Subject:     cleanID,
	}})

	prompt := fmt.Sprintf(
		"Inspect %s session `%s` (`%s` on `%s`, state=`%s`). Use `fleet_inspect_agent`, `fleet_session_events`, or `fleet_agent_transcript` (do NOT send status-check `fleet_follow_up` pokes), then summarize what it did, any blocker, and recommended next actions.",
		cmp.Or(snap.Harness, "agent"), label, cleanID, cmp.Or(snap.Device, "unknown"), snap.State,
	)
	msg, _, _, qErr := e.enqueueMessageWithContext(ctx, ch.ID, prompt, UserMessageOptions{TopicID: topicID, Source: "web"})
	if qErr != nil {
		return nil, qErr
	}
	return map[string]any{
		"queued":     true,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"message_id": msg.ID,
	}, nil
}

// ActOnAttentionTopic executes done, clear, snooze, or mute actions on an Attention Inbox topic.
func (e *Engine) ActOnAttentionTopic(ctx context.Context, topicID, action string, hours int) (map[string]any, error) {
	return e.actOnAttentionTopicWithSkip(ctx, topicID, action, hours, "")
}

func (e *Engine) actOnAttentionTopicWithSkip(ctx context.Context, topicID, action string, hours int, skipDiscordExternalID string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	cleanID := strings.TrimSpace(topicID)
	if cleanID == "" {
		return nil, newErr("topic_id is required", 400)
	}
	top, err := e.store.GetTopic(cleanID)
	if err != nil || top == nil {
		return nil, newErr("topic not found", http.StatusNotFound)
	}
	bindings, _ := e.store.ListTopicBindings(cleanID)
	_, muteTarget, _ := deriveTopicMuteSpec(*top, bindings)

	act := strings.ToLower(strings.TrimSpace(action))
	var patch TopicPatch
	var rule *EventMuteRule
	switch act {
	case "done":
		done := TopicStatusDone
		patch.Status = &done
	case "clear":
		cleared := false
		patch.NeedsUser = &cleared
	case "snooze":
		if muteTarget == "" {
			return nil, newErr("topic has no muteable source binding", 400)
		}
		if hours <= 0 {
			hours = 4
		}
		until := time.Now().UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
		added, mErr := e.AddEventMute(EventMuteRule{
			Subject: muteTarget,
			Until:   until,
			Reason:  fmt.Sprintf("Snoozed %dh from %s", hours, cmp.Or(top.Title, top.Slug, top.ID)),
		})
		if mErr != nil {
			return nil, mErr
		}
		rule = &added
		cleared := false
		patch.NeedsUser = &cleared
	case "mute":
		if muteTarget == "" {
			return nil, newErr("topic has no muteable source binding", 400)
		}
		added, mErr := e.AddEventMute(EventMuteRule{
			Subject: muteTarget,
			Reason:  fmt.Sprintf("Muted from %s", cmp.Or(top.Title, top.Slug, top.ID)),
		})
		if mErr != nil {
			return nil, mErr
		}
		rule = &added
		done := TopicStatusDone
		patch.Status = &done
	default:
		return nil, newErr(fmt.Sprintf("unsupported attention topic action %q", action), 400)
	}

	updated, err := e.updateChannelTopicInternal(ctx, cleanID, patch, skipDiscordExternalID)
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{
		Type:      "attention_updated",
		ChannelID: updated.ChannelID,
		TopicID:   updated.ID,
		Data:      map[string]any{"kind": "topic", "topic_id": updated.ID, "action": act},
	})
	resp := map[string]any{"ok": true, "action": act, "topic": updated}
	if rule != nil {
		resp["rule"] = *rule
	}
	return resp, nil
}
