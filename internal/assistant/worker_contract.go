package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	// WorkerLaneForeground bypasses the background worker concurrency cap and takes queue priority.
	WorkerLaneForeground = "foreground"
	// WorkerLaneBackground runs inside the bounded background worker pool.
	WorkerLaneBackground = "background"

	// WorkerVisibilityChat persists the worker output into Chat messages and topics.
	WorkerVisibilityChat = "chat"
	// WorkerVisibilitySilent runs headless and persists output only to assistant_runs / domain stores.
	WorkerVisibilitySilent = "silent"

	// ApprovalPolicyAuto allows trusted proactive background actions without waiting on approval cards.
	ApprovalPolicyAuto = "auto"
	// ApprovalPolicyRequireApproval enforces HITL confirmation on side-effecting tool calls.
	ApprovalPolicyRequireApproval = "require_approval"
	// ApprovalPolicyReadOnly restricts the turn to read-only inspection tools plus any explicit commit contract tool.
	ApprovalPolicyReadOnly = "read_only"
)

// InboxWorkerSpec describes the request-driven execution policy extracted from an inbox payload.
type InboxWorkerSpec struct {
	Lane            string   `json:"lane"`
	Visibility      string   `json:"visibility"`
	ApprovalPolicy  string   `json:"approval_policy,omitempty"`
	RequiredTool    string   `json:"required_tool,omitempty"`
	TargetDigestIDs []string `json:"target_digest_ids,omitempty"`
	EscalateOnBlock bool     `json:"escalate_on_block,omitempty"`
	Title           string   `json:"title,omitempty"`
}

// NormalizeWorkerLane canonicalizes a worker lane ("foreground" or "background").
func NormalizeWorkerLane(raw, source string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WorkerLaneForeground:
		return WorkerLaneForeground
	case WorkerLaneBackground:
		return WorkerLaneBackground
	default:
		if IsInteractiveInboxSource(source) {
			return WorkerLaneForeground
		}
		return WorkerLaneBackground
	}
}

// NormalizeWorkerVisibility canonicalizes output visibility ("chat" or "silent").
func NormalizeWorkerVisibility(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WorkerVisibilitySilent:
		return WorkerVisibilitySilent
	default:
		return WorkerVisibilityChat
	}
}

// NormalizeApprovalPolicy canonicalizes a topic or worker approval policy ("", "auto", "require_approval", "read_only").
func NormalizeApprovalPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ApprovalPolicyAuto:
		return ApprovalPolicyAuto
	case ApprovalPolicyRequireApproval, "ask":
		return ApprovalPolicyRequireApproval
	case ApprovalPolicyReadOnly, "readonly":
		return ApprovalPolicyReadOnly
	default:
		return ""
	}
}

func extractStringSliceArg(payload map[string]any, key string) []string {
	if len(payload) == 0 {
		return nil
	}
	raw, exists := payload[key]
	if !exists || raw == nil {
		return nil
	}
	var items []string
	switch v := raw.(type) {
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				items = append(items, s)
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		clean := strings.TrimSpace(s)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// ParseInboxWorkerSpec extracts the execution contract driven by ev and its parsed payload.
func ParseInboxWorkerSpec(ev InboxEvent, payload map[string]any) InboxWorkerSpec {
	if payload == nil {
		var parsed map[string]any
		if strings.TrimSpace(ev.PayloadJSON) != "" {
			_ = json.Unmarshal([]byte(ev.PayloadJSON), &parsed)
		}
		payload = parsed
	}
	escalateOnBlock, _ := payload["escalate_on_block"].(bool)
	return InboxWorkerSpec{
		Lane:            NormalizeWorkerLane(strArg(payload, "lane"), ev.Source),
		Visibility:      NormalizeWorkerVisibility(strArg(payload, "visibility")),
		ApprovalPolicy:  NormalizeApprovalPolicy(strArg(payload, "approval_policy")),
		RequiredTool:    strings.TrimSpace(strArg(payload, "required_tool")),
		TargetDigestIDs: extractStringSliceArg(payload, "target_digest_ids"),
		EscalateOnBlock: escalateOnBlock,
		Title:           strings.TrimSpace(cmp.Or(strArg(payload, "title"), strArg(payload, "intent"))),
	}
}

// InboxEventRunKey computes the concurrency lock key for an inbox request.
// Silent topicless jobs run under an isolated per-job key so they never serialize behind foreground Chat turns.
func InboxEventRunKey(ev InboxEvent, spec InboxWorkerSpec) string {
	if strings.TrimSpace(ev.TopicID) == "" && spec.Visibility == WorkerVisibilitySilent && ev.ID > 0 {
		return runKey(ev.ChannelID, fmt.Sprintf("job:%d", ev.ID))
	}
	return runKey(ev.ChannelID, ev.TopicID)
}

var errMissingRequiredCommit = errors.New("worker stopped before completing required commit tool")

type missingCommitError struct {
	RequiredTool    string
	CommittedIDs    []string
	MissingIDs      []string
	ResultSummary   string
	PartialPayload  bool
	EscalatedTopic  string
	UnderlyingCause string
}

func (e *missingCommitError) Error() string {
	return fmt.Sprintf("worker stopped without calling %s for %d remaining item(s): %s",
		cmp.Or(e.RequiredTool, "required commit tool"), len(e.MissingIDs), strings.Join(e.MissingIDs, ", "))
}

func (e *missingCommitError) Unwrap() error {
	return errMissingRequiredCommit
}

// EscalatedWorkerResult describes the Chat topic created or reused when escalating a worker run.
type EscalatedWorkerResult struct {
	OK        bool   `json:"ok"`
	InboxID   int64  `json:"inbox_id"`
	RunID     string `json:"run_id,omitempty"`
	ChannelID string `json:"channel_id"`
	TopicID   string `json:"topic_id"`
	MessageID int64  `json:"message_id,omitempty"`
}

// EscalateInboxRunToChat promotes a background/silent worker run into an interactive Chat topic seeded with its summary and findings.
func (e *Engine) EscalateInboxRunToChat(_ context.Context, inboxEventID int64, channelID string) (EscalatedWorkerResult, error) {
	if e == nil || e.store == nil {
		return EscalatedWorkerResult{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ev, err := e.store.GetInboxEvent(inboxEventID)
	if err != nil {
		return EscalatedWorkerResult{}, err
	}
	if ev == nil {
		return EscalatedWorkerResult{}, newErr("inbox item not found", http.StatusNotFound)
	}
	run, steps, rErr := e.store.GetRunByInboxEventID(inboxEventID)
	if rErr != nil {
		return EscalatedWorkerResult{}, rErr
	}

	targetChID := cmp.Or(normalizeDigestChannel(channelID), normalizeDigestChannel(ev.ChannelID), "general")
	if targetChID == "events" {
		targetChID = "general"
	}
	ch, chErr := e.store.GetChannel(targetChID)
	if chErr != nil || ch == nil {
		ch, chErr = e.store.GetChannel("general")
		if chErr != nil || ch == nil {
			return EscalatedWorkerResult{}, newErr("target channel not found", http.StatusNotFound)
		}
	}

	if run != nil && strings.TrimSpace(run.EscalatedTopicID) != "" {
		if existing, tErr := e.store.GetTopic(run.EscalatedTopicID); tErr == nil && existing != nil {
			return EscalatedWorkerResult{
				OK:        true,
				InboxID:   inboxEventID,
				RunID:     run.ID,
				ChannelID: existing.ChannelID,
				TopicID:   existing.ID,
			}, nil
		}
	}
	if strings.TrimSpace(ev.TopicID) != "" {
		if existing, tErr := e.store.GetTopic(ev.TopicID); tErr == nil && existing != nil {
			return EscalatedWorkerResult{
				OK:        true,
				InboxID:   inboxEventID,
				RunID:     runIDFromPtr(run),
				ChannelID: existing.ChannelID,
				TopicID:   existing.ID,
			}, nil
		}
	}

	spec := ParseInboxWorkerSpec(*ev, nil)
	title := cmp.Or(spec.Title, fmt.Sprintf("Worker #%d (%s)", ev.ID, cmp.Or(ev.Source, "background")))
	created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        truncateText(title, 90),
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		return EscalatedWorkerResult{}, err
	}

	seedText := buildWorkerEscalationSeed(*ev, run, steps, spec)
	modelName := cmp.Or(runModelFromPtr(run), ev.ModelOverride, "worker")
	savedMsg, msgErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      created.ID,
		Role:         "assistant",
		Content:      seedText,
		Model:        modelName,
	})
	if msgErr != nil {
		return EscalatedWorkerResult{}, msgErr
	}
	_ = e.store.TouchTopic(created.ID, truncateText(seedText, 160), true)
	if run != nil {
		_ = e.store.SetRunEscalatedTopic(run.ID, created.ID)
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: created.ID})
	e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: created.ID, Data: savedMsg})
	e.publishEvent(StreamEvent{
		Type:      "inbox_updated",
		ChannelID: ev.ChannelID,
		TopicID:   created.ID,
		Data:      map[string]any{"id": ev.ID, "escalated_topic_id": created.ID, "channel_id": ch.ID},
	})
	return EscalatedWorkerResult{
		OK:        true,
		InboxID:   inboxEventID,
		RunID:     runIDFromPtr(run),
		ChannelID: ch.ID,
		TopicID:   created.ID,
		MessageID: savedMsg.ID,
	}, nil
}

func runIDFromPtr(run *AssistantRun) string {
	if run == nil {
		return ""
	}
	return run.ID
}

func runModelFromPtr(run *AssistantRun) string {
	if run == nil {
		return ""
	}
	return run.Model
}

func buildWorkerEscalationSeed(ev InboxEvent, run *AssistantRun, steps []RunStep, spec InboxWorkerSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Escalated from Worker #%d** (`%s` · `%s`)\n\n", ev.ID, cmp.Or(ev.Source, "worker"), cmp.Or(spec.Lane, WorkerLaneBackground))
	if run != nil && strings.TrimSpace(run.ResultSummary) != "" {
		b.WriteString(strings.TrimSpace(run.ResultSummary))
		b.WriteString("\n\n")
	} else if ev.Error != "" {
		fmt.Fprintf(&b, "Status: %s — %s\n\n", ev.Status, ev.Error)
	}
	if run != nil && strings.TrimSpace(run.ResultJSON) != "" && run.ResultJSON != "{}" {
		fmt.Fprintf(&b, "Structured output:\n```json\n%s\n```\n\n", truncateText(run.ResultJSON, 1200))
	}
	var toolLines []string
	for _, st := range steps {
		if st.Kind != RunStepToolResult || st.ToolName == "" {
			continue
		}
		var tr toolResultStepPayload
		_ = json.Unmarshal([]byte(st.PayloadJSON), &tr)
		summary := cmp.Or(strings.TrimSpace(tr.Step.Summary), strings.TrimSpace(tr.Step.Error))
		if summary != "" {
			toolLines = append(toolLines, fmt.Sprintf("- `%s` (%s): %s", st.ToolName, cmp.Or(tr.Step.Status, "ok"), truncateText(summary, 180)))
		} else {
			toolLines = append(toolLines, fmt.Sprintf("- `%s` (%s)", st.ToolName, cmp.Or(tr.Step.Status, "ok")))
		}
		if len(toolLines) >= 6 {
			break
		}
	}
	if len(toolLines) > 0 {
		b.WriteString("Recent tool steps:\n")
		b.WriteString(strings.Join(toolLines, "\n"))
		b.WriteString("\n\n")
	}
	b.WriteString("Reply here to guide or continue this task.")
	return strings.TrimSpace(b.String())
}

// WorkerRunStepView summarizes a durable run checkpoint for the Workers inspection UI.
type WorkerRunStepView struct {
	ID         int64  `json:"id"`
	Round      int    `json:"round"`
	Kind       string `json:"kind"`
	CallID     string `json:"call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Status     string `json:"status,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Output     string `json:"output,omitempty"`
	CreatedAt  string `json:"created_at"`
}

// WorkerRunSummary embeds lightweight run metadata onto GET /v1/assistant/inbox items.
type WorkerRunSummary struct {
	RunID            string      `json:"run_id"`
	Status           string      `json:"status"`
	Model            string      `json:"model,omitempty"`
	Lane             string      `json:"lane,omitempty"`
	Visibility       string      `json:"visibility,omitempty"`
	ApprovalPolicy   string      `json:"approval_policy,omitempty"`
	Round            int         `json:"round"`
	ResultSummary    string      `json:"result_summary,omitempty"`
	ResultJSON       string      `json:"result_json,omitempty"`
	EscalatedTopicID string      `json:"escalated_topic_id,omitempty"`
	Usage            StreamUsage `json:"usage"`
	UpdatedAt        string      `json:"updated_at,omitempty"`
}

// InboxQueueItemView extends InboxEvent with request-driven worker spec and run metadata.
type InboxQueueItemView struct {
	InboxEvent
	Spec InboxWorkerSpec   `json:"spec"`
	Run  *WorkerRunSummary `json:"run,omitempty"`
}

// WorkerRunDetail is returned by GET /v1/assistant/inbox/{id}/run.
type WorkerRunDetail struct {
	Inbox InboxEvent          `json:"inbox"`
	Spec  InboxWorkerSpec     `json:"spec"`
	Run   *AssistantRun       `json:"run,omitempty"`
	Steps []WorkerRunStepView `json:"steps"`
}

// SummarizeWorkerRun builds a compact summary for run.
func SummarizeWorkerRun(run AssistantRun) WorkerRunSummary {
	return WorkerRunSummary{
		RunID:            run.ID,
		Status:           run.Status,
		Model:            run.Model,
		Lane:             run.Lane,
		Visibility:       run.Visibility,
		ApprovalPolicy:   run.ApprovalPolicy,
		Round:            run.Round,
		ResultSummary:    run.ResultSummary,
		ResultJSON:       run.ResultJSON,
		EscalatedTopicID: run.EscalatedTopicID,
		Usage:            run.Usage,
		UpdatedAt:        run.UpdatedAt,
	}
}

// BuildInboxQueueItemViews joins inbox rows with their request spec and persisted run metadata.
func (s *Store) BuildInboxQueueItemViews(items []InboxEvent) []InboxQueueItemView {
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	runs, _ := s.ListRunsByInboxEventIDs(ids)
	out := make([]InboxQueueItemView, 0, len(items))
	for _, it := range items {
		view := InboxQueueItemView{
			InboxEvent: it,
			Spec:       ParseInboxWorkerSpec(it, nil),
		}
		if r, ok := runs[it.ID]; ok {
			sum := SummarizeWorkerRun(r)
			view.Run = &sum
		}
		out = append(out, view)
	}
	return out
}

// InspectInboxWorkerRun loads full run output and step timeline for inboxEventID.
func (e *Engine) InspectInboxWorkerRun(inboxEventID int64) (WorkerRunDetail, error) {
	if e == nil || e.store == nil {
		return WorkerRunDetail{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ev, err := e.store.GetInboxEvent(inboxEventID)
	if err != nil {
		return WorkerRunDetail{}, err
	}
	if ev == nil {
		return WorkerRunDetail{}, newErr("inbox item not found", http.StatusNotFound)
	}
	run, rawSteps, rErr := e.store.GetRunByInboxEventID(inboxEventID)
	if rErr != nil {
		return WorkerRunDetail{}, rErr
	}
	views := make([]WorkerRunStepView, 0, len(rawSteps))
	for _, st := range rawSteps {
		if st.Kind != RunStepToolResult && st.Kind != RunStepCodeCallResult {
			continue
		}
		v := WorkerRunStepView{
			ID:        st.ID,
			Round:     st.Round,
			Kind:      st.Kind,
			CallID:    st.CallID,
			ToolName:  st.ToolName,
			CreatedAt: st.CreatedAt,
		}
		switch st.Kind {
		case RunStepToolResult:
			var tr toolResultStepPayload
			if json.Unmarshal([]byte(st.PayloadJSON), &tr) == nil {
				v.Status = tr.Step.Status
				v.Summary = tr.Step.Summary
				v.Error = tr.Step.Error
				v.DurationMs = tr.Step.DurationMs
				v.Output = truncateText(strings.TrimSpace(cmp.Or(tr.Step.OutputPreview, tr.Content)), 400)
			}
		case RunStepCodeCallResult:
			var cr codeCallResultPayload
			if json.Unmarshal([]byte(st.PayloadJSON), &cr) == nil {
				v.Status = cr.Step.Status
				v.Summary = cr.Step.Summary
				v.Error = cmp.Or(cr.Step.Error, cr.ErrMessage)
				v.DurationMs = cr.Step.DurationMs
				v.Output = truncateText(strings.TrimSpace(cmp.Or(cr.Step.OutputPreview, cr.Shaped)), 400)
			}
		}
		views = append(views, v)
	}
	return WorkerRunDetail{
		Inbox: *ev,
		Spec:  ParseInboxWorkerSpec(*ev, nil),
		Run:   run,
		Steps: views,
	}, nil
}
