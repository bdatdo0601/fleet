package uidsl

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// A2UIVersion is the canonical A2UI protocol version emitted by fleet UI payloads.
const A2UIVersion = "v0.9"

// Lifecycle statuses for interactive widget action state.
const (
	WidgetActionStatusOpen       = "open"
	WidgetActionStatusSelected   = "selected"
	WidgetActionStatusExpired    = "expired"
	WidgetActionStatusSuperseded = "superseded"
	WidgetActionStatusResolved   = "resolved"
)

// WidgetActionState tracks reactive completion or expiry for an interactive widget.
type WidgetActionState struct {
	Status        string `json:"status"`
	SelectedLabel string `json:"selected_label,omitempty"`
	SelectedIndex *int   `json:"selected_index,omitempty"`
	ButtonID      string `json:"button_id,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ResolvedBy    string `json:"resolved_by,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	ResolvedAt    string `json:"resolved_at,omitempty"`
}

// WidgetPayload represents either a typed native UI card or a sandboxed generative HTML widget.
type WidgetPayload struct {
	Kind        string             `json:"kind"`
	Title       string             `json:"title,omitempty"`
	Summary     string             `json:"summary,omitempty"`
	HTML        string             `json:"html,omitempty"`
	Data        any                `json:"data,omitempty"`
	ActionState *WidgetActionState `json:"action_state,omitempty"`
}

// A2UIActionButton represents a resolved action button extracted from an A2UI surface.
type A2UIActionButton struct {
	Label  string
	Prompt string
}

func strArg(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func boolArg(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func intArg(m map[string]any, key string, defVal int) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return defVal
	}
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strArg(m, k); s != "" {
			return s
		}
	}
	return ""
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func truncateText(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return strings.TrimSpace(truncateUTF8Bytes(s, maxLen)) + "..."
}

func newErr(msg string) error {
	return errors.New(msg)
}
