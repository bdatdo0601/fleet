package events

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SchemaVersionV1 is the canonical uniform Fleet event envelope version.
const (
	SchemaVersionV1  = "fleet.event.v1"
	MaxPayloadBytes  = 256 * 1024
	eventSchemaIDURL = "https://fleet.local/schemas/fleet-event-v1.schema.json"
)

// EventKind constants for uniform envelope classification.
const (
	EventKindAgent        = "agent"
	EventKindConversation = "conversation"
	EventKindVCS          = "vcs"
	EventKindCI           = "ci"
	EventKindInfra        = "infra"
	EventKindSchedule     = "schedule"
	EventKindAlert        = "alert"
	EventKindAudit        = "audit"
	EventKindCustom       = "custom"
)

// TrustVerdict constants for stamped trust metadata.
const (
	TrustVerdictTrusted   = "trusted"
	TrustVerdictUntrusted = "untrusted"
)

//go:embed fleet-event-v1.schema.json
var fleetEventV1SchemaBytes []byte

var (
	compiledSchemaOnce sync.Once
	compiledSchema     *jsonschema.Schema
	compiledSchemaErr  error
)

// EventTrustStamp records deterministic trust classification attached to an event.
type EventTrustStamp struct {
	Verdict string `json:"verdict"` // trusted | untrusted
	Source  string `json:"source"`
}

// EventEntity provides typed normalized correlation fields across Fleet plugins and consumers.
type EventEntity struct {
	Provider  string `json:"provider,omitempty"`
	Account   string `json:"account,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Branch    string `json:"branch,omitempty"`
	PRNumber  string `json:"pr_number,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Device    string `json:"device,omitempty"`
	Harness   string `json:"harness,omitempty"`
	State     string `json:"state,omitempty"`
	OldState  string `json:"old_state,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	ThreadID  string `json:"thread_id,omitempty"`
}

func (e *EventEntity) isEmpty() bool {
	if e == nil {
		return true
	}
	return e.Provider == "" && e.Account == "" && e.Repo == "" && e.Branch == "" &&
		e.PRNumber == "" && e.SessionID == "" && e.Device == "" && e.Harness == "" &&
		e.State == "" && e.OldState == "" && e.ChannelID == "" && e.ThreadID == ""
}

// EventSchemaJSON returns the embedded fleet.event.v1 JSON Schema bytes.
func EventSchemaJSON() []byte {
	return slices.Clone(fleetEventV1SchemaBytes)
}

func getCompiledEventSchema() (*jsonschema.Schema, error) {
	compiledSchemaOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(fleetEventV1SchemaBytes))
		if err != nil {
			compiledSchemaErr = fmt.Errorf("unmarshal fleet.event.v1 schema: %w", err)
			return
		}
		compiler := jsonschema.NewCompiler()
		if err := compiler.AddResource(eventSchemaIDURL, doc); err != nil {
			compiledSchemaErr = fmt.Errorf("register fleet.event.v1 schema: %w", err)
			return
		}
		compiledSchema, compiledSchemaErr = compiler.Compile(eventSchemaIDURL)
	})
	return compiledSchema, compiledSchemaErr
}

var eventKindPrefixes = []struct {
	prefix string
	kind   string
}{
	{"agent.", EventKindAgent},
	{"conversation.", EventKindConversation},
	{"slack.", EventKindConversation},
	{"slacker.", EventKindConversation},
	{"imessage.", EventKindConversation},
	{"signal.", EventKindConversation},
	{"gmessages.", EventKindConversation},
	{"bigboi.imessage.", EventKindConversation},
	{"bigboi.signal.", EventKindConversation},
	{"bigboi.gmessages.", EventKindConversation},
	{"github.ci.", EventKindCI},
	{"github.workflow_", EventKindCI},
	{"github.check_", EventKindCI},
	{"github.", EventKindVCS},
	{"infra.", EventKindInfra},
	{"mcp.", EventKindInfra},
	{"usage.", EventKindInfra},
	{"memory.", EventKindInfra},
	{"hitl.", EventKindInfra},
	{"topic.", EventKindInfra},
	{"schedule.", EventKindSchedule},
}

func inferConversationKindFromPayload(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	if conv, ok := payload["conversation"].(map[string]any); ok && len(conv) > 0 {
		return true
	}
	return payloadStr(payload, "provider") != "" && (payloadStr(payload, "channel_id") != "" || payloadStr(payload, "thread_id") != "")
}

// NormalizeEventKind canonicalizes or infers the event kind from type and payload.
func NormalizeEventKind(rawKind, evType string, payload map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case EventKindAgent, EventKindConversation, EventKindVCS, EventKindCI,
		EventKindInfra, EventKindSchedule, EventKindAlert, EventKindAudit, EventKindCustom:
		return strings.ToLower(strings.TrimSpace(rawKind))
	}
	lower := canonicalGitHubStreamType(evType)
	for _, entry := range eventKindPrefixes {
		if strings.HasPrefix(lower, entry.prefix) {
			return entry.kind
		}
	}
	if inferConversationKindFromPayload(payload) {
		return EventKindConversation
	}
	return EventKindCustom
}

func normalizeEventVisibility(raw string, payload map[string]any) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" && payload != nil {
		v = strings.ToLower(payloadStr(payload, "visibility"))
		if v == "" && payloadBool(payload, "repo_private") {
			v = "private"
		}
	}
	switch v {
	case "public", "private", "internal":
		return v
	default:
		return ""
	}
}

func normalizeEventTags(tags []string, payload map[string]any) []string {
	raw := tags
	if len(raw) == 0 && payload != nil {
		raw = payloadStringSlice(payload, "tags")
	}
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, min(len(raw), 32))
	for _, t := range raw {
		clean := strings.TrimSpace(t)
		if clean == "" {
			continue
		}
		if len([]rune(clean)) > 64 {
			clean = string([]rune(clean)[:64])
		}
		k := strings.ToLower(clean)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, clean)
		if len(out) >= 32 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeEventEntity(ev *Event) *EventEntity {
	p := ev.Payload
	var ent EventEntity
	if ev.Entity != nil {
		ent = *ev.Entity
	}
	ent.Provider = cmp.Or(strings.TrimSpace(ent.Provider), payloadStr(p, "provider"))
	if ent.Provider == "" && p != nil {
		if conv, ok := p["conversation"].(map[string]any); ok {
			ent.Provider = payloadStr(conv, "provider")
			ent.Account = cmp.Or(strings.TrimSpace(ent.Account), payloadStr(conv, "account"))
			ent.ChannelID = cmp.Or(strings.TrimSpace(ent.ChannelID), payloadStr(conv, "channel_id"))
			ent.ThreadID = cmp.Or(strings.TrimSpace(ent.ThreadID), payloadStr(conv, "thread_id"), payloadStr(conv, "root_id"))
		}
	}
	ent.Account = cmp.Or(strings.TrimSpace(ent.Account), payloadStr(p, "account"))
	ent.Repo = cmp.Or(strings.TrimSpace(ent.Repo), resolveStreamRepo(ev.Subject, p))
	ent.Branch = cmp.Or(strings.TrimSpace(ent.Branch), payloadStr(p, "branch"))
	ent.PRNumber = cmp.Or(strings.TrimSpace(ent.PRNumber), payloadStr(p, "pr_number"), payloadStr(p, "number"))
	if ent.PRNumber == "" {
		if m := streamGHPRTitleRe.FindStringSubmatch(strings.TrimSpace(ev.Title)); len(m) == 4 {
			ent.PRNumber = m[1]
		}
	}
	ent.SessionID = cmp.Or(strings.TrimSpace(ent.SessionID), payloadStr(p, "session_id"))
	if ent.SessionID == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), "agent.") {
		ent.SessionID = strings.TrimSpace(ev.Subject)
	}
	ent.Device = cmp.Or(strings.TrimSpace(ent.Device), payloadStr(p, "device"))
	ent.Harness = cmp.Or(strings.TrimSpace(ent.Harness), payloadStr(p, "harness"))
	ent.State = cmp.Or(strings.TrimSpace(ent.State), payloadStr(p, "new_state"), payloadStr(p, "state"), payloadStr(p, "status"))
	ent.OldState = cmp.Or(strings.TrimSpace(ent.OldState), payloadStr(p, "old_state"))
	ent.ChannelID = cmp.Or(strings.TrimSpace(ent.ChannelID), payloadStr(p, "channel_id"))
	ent.ThreadID = cmp.Or(strings.TrimSpace(ent.ThreadID), payloadStr(p, "thread_id"), payloadStr(p, "thread_ts"))
	if ent.isEmpty() {
		return nil
	}
	return &ent
}

func truncateEventRunes(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || maxRunes <= 0 {
		return trimmed
	}
	r := []rune(trimmed)
	if len(r) <= maxRunes {
		return trimmed
	}
	return strings.TrimSpace(string(r[:maxRunes]))
}

// ValidateEvent validates a normalized Event against the fleet.event.v1 JSON Schema and size caps.
func ValidateEvent(ev Event) error {
	if len(ev.PayloadJSON) > MaxPayloadBytes {
		return fmt.Errorf("event payload exceeds max size (%d > %d bytes)", len(ev.PayloadJSON), MaxPayloadBytes)
	}
	schema, err := getCompiledEventSchema()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal event for schema validation: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("decode event for schema validation: %w", err)
	}
	if err := schema.Validate(doc); err != nil {
		return fmt.Errorf("fleet.event.v1 validation failed: %w", err)
	}
	return nil
}

// ValidateEventNormalized normalizes ev into fleet.event.v1 and validates it without publishing.
func ValidateEventNormalized(ev Event) (Event, error) {
	norm, err := normalizeEvent(ev)
	if err != nil {
		return Event{}, err
	}
	if err := ValidateEvent(norm); err != nil {
		return Event{}, err
	}
	return norm, nil
}
