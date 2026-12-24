package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

const (
	ActionSourceBuiltin = "builtin"
	ActionSourcePlugin  = "plugin"
	ActionSourceCustom  = "custom"

	ActionTargetClient     = "client"
	ActionTargetBuiltin    = "builtin"
	ActionTargetMCP        = "mcp"
	ActionTargetCustomTool = "custom_tool"
	ActionTargetHTTP       = "http"
	ActionTargetToolPlane  = "toolplane"

	ActionPolicyAuto    = "auto"
	ActionPolicyConfirm = "confirm"
	ActionPolicyForm    = "form"

	ActionTranscriptSilentToast = "silent_toast"
	ActionTranscriptCompactLog  = "compact_log"

	maxComposerActionCandidates = 12
)

var composerActionIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,79}$`)

// ActionWhen gates when a composer action is eligible for Stage 1 Jev matching.
type ActionWhen struct {
	RequiresFocusedTopic  bool     `json:"requires_focused_topic,omitempty"`
	RequiresOngoingTopics bool     `json:"requires_ongoing_topics,omitempty"`
	MinOngoingTopics      int      `json:"min_ongoing_topics,omitempty"`
	RequiresActiveRun     bool     `json:"requires_active_run,omitempty"`
	RequiresLivePeers     bool     `json:"requires_live_peers,omitempty"`
	RequiresOnlineDevices bool     `json:"requires_online_devices,omitempty"`
	Channels              []string `json:"channels,omitempty"`
}

// ComposerAction represents one built-in, plugin-provided, or assistant-authored quick action.
type ComposerAction struct {
	ID              string         `json:"id"`
	Source          string         `json:"source"`
	PluginName      string         `json:"plugin_name,omitempty"`
	Enabled         bool           `json:"enabled"`
	Label           string         `json:"label"`
	Description     string         `json:"description,omitempty"`
	Trigger         string         `json:"trigger"`
	Examples        []string       `json:"examples,omitempty"`
	When            ActionWhen     `json:"when"`
	InputSchema     map[string]any `json:"input_schema,omitempty"`
	ExtractFields   map[string]any `json:"extract_fields,omitempty"`
	UIDSL           string         `json:"ui_dsl,omitempty"`
	TargetKind      string         `json:"target_kind"`
	TargetRef       string         `json:"target_ref"`
	ExecutionPolicy string         `json:"execution_policy"`
	TranscriptMode  string         `json:"transcript_mode"`
	ContentSHA256   string         `json:"content_sha256,omitempty"`
	ApprovedBy      string         `json:"approved_by,omitempty"`
	CreatedAt       string         `json:"created_at,omitempty"`
	UpdatedAt       string         `json:"updated_at,omitempty"`
}

// ActionPrepareRequest triggers Stage 2 extraction and A2UI form hydration for an action.
type ActionPrepareRequest struct {
	ActionID       string         `json:"action_id"`
	Channel        string         `json:"channel"`
	TopicID        string         `json:"topic_id,omitempty"`
	FocusedTopicID string         `json:"focused_topic_id,omitempty"`
	ReplyToID      int64          `json:"reply_to_id,omitempty"`
	Content        string         `json:"content"`
	Args           map[string]any `json:"args,omitempty"`
	Timezone       string         `json:"timezone,omitempty"`
	BriefingID     string         `json:"briefing_id,omitempty"`
	ForceConfirm   bool           `json:"force_confirm,omitempty"`
}

// ActionPrepareResponse returns extracted parameters, missing fields, and the hydrated A2UI form.
type ActionPrepareResponse struct {
	ActionID        string         `json:"action_id"`
	Label           string         `json:"label"`
	Description     string         `json:"description,omitempty"`
	ExecutionPolicy string         `json:"execution_policy"`
	TargetKind      string         `json:"target_kind"`
	Args            map[string]any `json:"args"`
	MissingFields   []string       `json:"missing_fields,omitempty"`
	Ready           bool           `json:"ready"`
	RequiresConfirm bool           `json:"requires_confirm"`
	Reason          string         `json:"reason,omitempty"`
	UISurface       *WidgetPayload `json:"ui_surface,omitempty"`
}

// ActionExecuteRequest submits Stage 2 + Stage 3 execution for any registered composer action.
type ActionExecuteRequest struct {
	ActionID       string         `json:"action_id"`
	Channel        string         `json:"channel"`
	TopicID        string         `json:"topic_id,omitempty"`
	FocusedTopicID string         `json:"focused_topic_id,omitempty"`
	ReplyToID      int64          `json:"reply_to_id,omitempty"`
	ForceNewTopic  bool           `json:"force_new_topic,omitempty"`
	Content        string         `json:"content"`
	Args           map[string]any `json:"args,omitempty"`
	SkipExtract    bool           `json:"skip_extract,omitempty"`
	Confirmed      bool           `json:"confirmed,omitempty"`
	Timezone       string         `json:"timezone,omitempty"`
	BriefingID     string         `json:"briefing_id,omitempty"`
	ForceConfirm   bool           `json:"force_confirm,omitempty"`
	Autonomous     bool           `json:"-"`
}

// ActionExecuteResponse reports execution status or missing/confirmation UI fallback.
type ActionExecuteResponse struct {
	Handled          bool                  `json:"handled"`
	Status           string                `json:"status"` // "executed" | "needs_input" | "needs_confirm" | "client_action" | "fallback"
	ActionID         string                `json:"action_id"`
	Label            string                `json:"label,omitempty"`
	Fallback         string                `json:"fallback,omitempty"` // "" | "modal" | "chat"
	Reason           string                `json:"reason,omitempty"`
	Summary          string                `json:"summary,omitempty"`
	ToastOnly        bool                  `json:"toast_only,omitempty"`
	TopicID          string                `json:"topic_id,omitempty"`
	ClientCommand    string                `json:"client_command,omitempty"`
	Args             map[string]any        `json:"args,omitempty"`
	MissingFields    []string              `json:"missing_fields,omitempty"`
	UISurface        *WidgetPayload        `json:"ui_surface,omitempty"`
	Result           any                   `json:"result,omitempty"`
	Message          *Message              `json:"message,omitempty"`
	AssistantMessage *Message              `json:"assistant_message,omitempty"`
	Spawn            *SpawnAgentResult     `json:"spawn,omitempty"`
	ModalPrefill     *ComposerSpawnPrefill `json:"modal_prefill,omitempty"`
	EventSeq         uint64                `json:"event_seq,omitempty"`
}

// ActionTestCaseResult reports a dry-run Stage 1 + Stage 2 verification result for one sample utterance.
type ActionTestCaseResult struct {
	Utterance         string         `json:"utterance"`
	RetrievedTop      bool           `json:"retrieved_top"`
	MatchedActionID   string         `json:"matched_action_id,omitempty"`
	MatchedConfidence float64        `json:"matched_confidence,omitempty"`
	Stage1Passed      bool           `json:"stage1_passed"`
	ExtractedArgs     map[string]any `json:"extracted_args,omitempty"`
	MissingFields     []string       `json:"missing_fields,omitempty"`
	ValidationErrors  []string       `json:"validation_errors,omitempty"`
	UICompiled        bool           `json:"ui_compiled"`
	Error             string         `json:"error,omitempty"`
}

// ComputeActionHash computes a deterministic SHA-256 digest over an action's definition and target.
func ComputeActionHash(act ComposerAction) string {
	canonical := struct {
		ID              string         `json:"id"`
		Label           string         `json:"label"`
		Description     string         `json:"description"`
		Trigger         string         `json:"trigger"`
		Examples        []string       `json:"examples"`
		When            ActionWhen     `json:"when"`
		InputSchema     map[string]any `json:"input_schema"`
		ExtractFields   map[string]any `json:"extract_fields"`
		UIDSL           string         `json:"ui_dsl"`
		TargetKind      string         `json:"target_kind"`
		TargetRef       string         `json:"target_ref"`
		ExecutionPolicy string         `json:"execution_policy"`
		TranscriptMode  string         `json:"transcript_mode"`
	}{
		ID:              strings.ToLower(strings.TrimSpace(act.ID)),
		Label:           strings.TrimSpace(act.Label),
		Description:     strings.TrimSpace(act.Description),
		Trigger:         strings.TrimSpace(act.Trigger),
		Examples:        act.Examples,
		When:            act.When,
		InputSchema:     act.InputSchema,
		ExtractFields:   act.ExtractFields,
		UIDSL:           strings.TrimSpace(act.UIDSL),
		TargetKind:      strings.ToLower(strings.TrimSpace(act.TargetKind)),
		TargetRef:       strings.TrimSpace(act.TargetRef),
		ExecutionPolicy: strings.ToLower(strings.TrimSpace(act.ExecutionPolicy)),
		TranscriptMode:  strings.ToLower(strings.TrimSpace(act.TranscriptMode)),
	}
	b, _ := json.Marshal(canonical)
	sum := sha256.Sum256(append([]byte("action-v1\n"), b...))
	return hex.EncodeToString(sum[:])
}

// ComputeActionSearchText returns the searchable text used for FTS5 indexing and embedding invalidation.
func ComputeActionSearchText(act ComposerAction) string {
	parts := []string{
		strings.TrimSpace(act.Label),
		strings.TrimSpace(act.Description),
		strings.TrimSpace(act.Trigger),
		strings.Join(act.Examples, "\n"),
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func actionHasForm(act ComposerAction) bool {
	return strings.TrimSpace(act.UIDSL) != "" || len(schemaPropNames(act.InputSchema)) > 0
}

func builtinComposerActions() []ComposerAction {
	var out []ComposerAction
	out = append(out, builtinSessionAndReminderActions()...)
	out = append(out, builtinTopicActions()...)
	out = append(out, builtinClientQuickActions()...)
	return out
}

func builtinSessionAndReminderActions() []ComposerAction {
	return []ComposerAction{
		{
			ID:          "spawn_session",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Spawn session",
			Description: "Launch a new Fleet coding agent session (Claude, Codex, or Antigravity)",
			Trigger:     "User wants to launch/spawn/start a new Fleet coding agent session (Claude, Codex, or Antigravity)",
			Examples:    []string{"spawn codex on laptop for fleet", "start a claude session on office to fix tests"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"harness":   map[string]any{"type": "string", "title": "Harness", "enum": []string{"claude", "codex", "agy"}},
					"device":    map[string]any{"type": "string", "title": "Device", "x-options-source": "online_devices"},
					"repo_path": map[string]any{"type": "string", "title": "Repository", "x-options-source": "tracked_repos"},
					"name":      map[string]any{"type": "string", "title": "Session name"},
					"prompt":    map[string]any{"type": "string", "title": "Task prompt", "format": "textarea"},
				},
				"required": []string{"prompt"},
			},
			ExtractFields: map[string]any{
				"prompt": map[string]any{"type": "text", "mode": "synthesize", "instructions": "Standalone task prompt with all spawn-session command wrappers and routing tokens stripped; resolve references from active topic or recent chat context"},
				"name":   map[string]any{"type": "text", "instructions": "Optional short kebab-case session name for the spawned task itself; never copy the focused topic slug verbatim unless the task continues that exact topic"},
			},
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "spawn_session",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptCompactLog,
		},
		{
			ID:          "follow_up_peer",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Follow up peer",
			Description: "Send a direct instruction or follow-up to an active live Fleet peer session",
			Trigger:     "User wants to send a direct instruction or follow-up to one of the active live_peers sessions",
			Examples:    []string{"tell auth-worker to run make test", "message the codex session to check logs"},
			When:        ActionWhen{RequiresLivePeers: true},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer_session_id": map[string]any{"type": "string", "title": "Peer session", "x-options-source": "live_peers"},
					"message":         map[string]any{"type": "string", "title": "Message", "format": "textarea"},
				},
				"required": []string{"peer_session_id", "message"},
			},
			ExtractFields: map[string]any{
				"message": map[string]any{"type": "text", "mode": "synthesize", "instructions": "Self-contained instruction or follow-up text for the peer session without routing command prefixes"},
			},
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "follow_up_peer",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptCompactLog,
		},
		{
			ID:          "reminder_create",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Create reminder",
			Description: "Schedule a one-shot reminder or timed alert",
			Trigger:     "User wants to set a reminder or be reminded about something at a time or in the future",
			Examples:    []string{"remind me to buy eggs", "remind me in 30 minutes to check deploy", "set a reminder tomorrow at 9am to call Alice"},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":         map[string]any{"type": "string", "title": "Remind me to"},
					"preset":        map[string]any{"type": "string", "title": "Quick time", "enum": []string{"30m", "1h", "tonight_18", "tomorrow_09"}},
					"fire_at":       map[string]any{"type": "string", "title": "Fire at", "format": "date-time"},
					"delay_seconds": map[string]any{"type": "integer", "title": "Delay seconds"},
				},
				"required": []string{"title"},
			},
			ExtractFields: map[string]any{
				"title":   map[string]any{"type": "text", "instructions": "What the user wants to be reminded about without 'remind me to' filler; resolve abbreviated references from active topic or recent chat context"},
				"fire_at": map[string]any{"type": "datetime", "instructions": "Explicit date/time for the reminder, null if no time is specified"},
				"delay":   map[string]any{"type": "duration", "instructions": "Relative delay such as 30 minutes or 2 hours, null if not specified"},
			},
			UIDSL:           `Form("", [TextField("title", "Remind me to", placeholder="Buy eggs"), ChoicePicker("preset", [{"label":"In 30m","value":"30m"},{"label":"In 1h","value":"1h"},{"label":"Tonight 6pm","value":"tonight_18"},{"label":"Tomorrow 9am","value":"tomorrow_09"}], "Quick time"), DateTimeInput("fire_at", "Or pick date & time", time=true)], submit="Set Reminder", action="submit_action")`,
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "reminder_create",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptCompactLog,
		},
	}
}

func builtinTopicActions() []ComposerAction {
	return []ComposerAction{
		{
			ID:          "slash_done",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Close topic",
			Description: "Mark the current or selected topic done/closed",
			Trigger:     "User wants to close or mark the current topic done/completed",
			Examples:    []string{"close this topic", "mark topic done", "done with this topic"},
			When:        ActionWhen{RequiresOngoingTopics: true},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"topic_id": map[string]any{"type": "string", "title": "Topic", "x-options-source": "ongoing_topics"},
				},
				"required": []string{"topic_id"},
			},
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "slash_done",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:          "slash_archive",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Archive topic",
			Description: "Archive the current or selected topic",
			Trigger:     "User wants to archive the current topic",
			Examples:    []string{"archive this topic", "archive topic"},
			When:        ActionWhen{RequiresOngoingTopics: true},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"topic_id": map[string]any{"type": "string", "title": "Topic", "x-options-source": "ongoing_topics"},
				},
				"required": []string{"topic_id"},
			},
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "slash_archive",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:          "slash_merge",
			Source:      ActionSourceBuiltin,
			Enabled:     true,
			Label:       "Merge topic",
			Description: "Merge the current topic into another ongoing topic",
			Trigger:     "User wants to merge the current topic into another ongoing topic",
			When:        ActionWhen{MinOngoingTopics: 2},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"target_topic_id": map[string]any{"type": "string", "title": "Merge into topic", "x-options-source": "ongoing_topics"},
				},
				"required": []string{"target_topic_id"},
			},
			TargetKind:      ActionTargetBuiltin,
			TargetRef:       "slash_merge",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
	}
}

func builtinClientQuickActions() []ComposerAction {
	return []ComposerAction{
		{
			ID:              "slash_new",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Start new topic",
			Description:     "Clear focused topic and start a fresh chat topic",
			Trigger:         "User explicitly wants to start a fresh chat topic",
			TargetKind:      ActionTargetClient,
			TargetRef:       "slash_new",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:              "slash_tidy",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Tidy topics",
			Description:     "Auto-archive stale or completed topics",
			Trigger:         "User wants to tidy/clean up/auto-archive topics",
			TargetKind:      ActionTargetClient,
			TargetRef:       "slash_tidy",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:              "slash_grant",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Grant Vault 30m",
			Description:     "Grant temporary vault authorization for this topic/channel",
			Trigger:         "User asks to grant full vault authorization for this topic/channel",
			TargetKind:      ActionTargetClient,
			TargetRef:       "slash_grant",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:              "slash_revoke",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Revoke Vault grant",
			Description:     "Revoke temporary vault authorization",
			Trigger:         "User asks to revoke vault authorization",
			TargetKind:      ActionTargetClient,
			TargetRef:       "slash_revoke",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:              "cancel_run",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Stop active run",
			Description:     "Cancel the currently running assistant task",
			Trigger:         "User asks to stop/cancel/abort the currently running assistant task",
			When:            ActionWhen{RequiresActiveRun: true},
			TargetKind:      ActionTargetClient,
			TargetRef:       "cancel_run",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
		{
			ID:              "open_schedules",
			Source:          ActionSourceBuiltin,
			Enabled:         true,
			Label:           "Open schedules",
			Description:     "Open the scheduled jobs and timers drawer",
			Trigger:         "User asks to view/manage scheduled jobs or timers UI",
			TargetKind:      ActionTargetClient,
			TargetRef:       "open_schedules",
			ExecutionPolicy: ActionPolicyAuto,
			TranscriptMode:  ActionTranscriptSilentToast,
		},
	}
}
