package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/codemode"
)

func (e *Engine) newCompositeDispatcher(tctx *toolExecContext) *CompositeDispatcher {
	d := &CompositeDispatcher{
		ToolPlane: e.ToolPlane(),
	}
	if tctx != nil {
		d.ChannelID = tctx.ChannelID
		d.TopicID = tctx.TopicID
		d.RunID = tctx.RunID
		if isUntrustedEventTurn(tctx) {
			d.TrustTier = "untrusted"
		} else {
			d.TrustTier = "trusted"
		}
		d.Local = func(ctx context.Context, tool string, args map[string]any, _ func() func()) (any, error) {
			raw, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			localCtx := *tctx
			localCtx.ApprovedReplay = false
			localCtx.ApprovalID = ""
			localCtx.ApprovalTicket = ""
			localCtx.ApprovalArgsJSON = ""
			localCtx.CodeTimers = slices.Clone(tctx.CodeTimers)
			return e.executeTool(ctx, ToolCall{
				ID:       randomHexID("tc"),
				Type:     "function",
				Function: ToolCallFunction{Name: tool, Arguments: string(raw)},
			}, &localCtx)
		}
	}
	return d
}

// CompositeDispatcher implements codemode.Dispatcher inside fleet-assistant with zero circular
// dependencies: local assistant namespaces execute in-process while Tool Plane packs forward
// strictly one-way over toolplane.sock.
type CompositeDispatcher struct {
	Local     func(ctx context.Context, tool string, args map[string]any, pause func() func()) (any, error)
	ToolPlane *ToolPlaneClient
	ChannelID string
	TopicID   string
	RunID     string
	TrustTier string
}

func isLocalAssistantTool(tool string) bool {
	low := strings.ToLower(strings.TrimSpace(tool))
	for _, prefix := range []string{
		"ui.", "topic.", "topic_", "timer.", "timer_",
		"goal.", "goal_", "discovery.", "discovery_",
		"role.", "role_", "host.", "host_",
		"sandbox.", "sandbox_", "outbox_notify", "util.",
		"config.", "assistant_config_", "action_admin.",
	} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

// Search merges Tool Plane search results for the assistant principal.
func (d *CompositeDispatcher) Search(ctx context.Context, query, namespace, _ string, limit int) (any, error) {
	if d.ToolPlane == nil {
		return map[string]any{"tools": []any{}}, nil
	}
	tools, err := d.ToolPlane.SearchTools(ctx, d.ChannelID, d.TrustTier, query, namespace, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tools": tools}, nil
}

// Info describes matching tool IDs from Tool Plane.
func (d *CompositeDispatcher) Info(ctx context.Context, names []string, _ string) (any, error) {
	if d.ToolPlane == nil || len(names) == 0 {
		return map[string]any{"tools": []any{}}, nil
	}
	return d.ToolPlane.SearchTools(ctx, d.ChannelID, d.TrustTier, strings.Join(names, " "), "", len(names))
}

// ReadSkill fetches a Skill Pack from Tool Plane over toolplane.sock.
func (d *CompositeDispatcher) ReadSkill(ctx context.Context, slug, file string) (any, error) {
	if d.ToolPlane == nil {
		return nil, &codemode.CallError{Status: 503, Code: "toolplane_unavailable", Message: "toolplane client not configured"}
	}
	return d.ToolPlane.ReadPack(ctx, d.ChannelID, d.TrustTier, slug, file)
}

// Fetch rejects direct credentialed fetch from general assistant code_exec unless mediated by Tool Plane packs.
func (d *CompositeDispatcher) Fetch(_ context.Context, _ codemode.FetchRequest) (codemode.FetchResponse, error) {
	return codemode.FetchResponse{}, &codemode.CallError{Status: 403, Code: "fetch_forbidden", Message: "use Tool Plane API/Bundle packs for credentialed outbound HTTP"}
}

// Call routes assistant-private tools locally in-process and forwards all other tools one-way to toolplane.sock.
func (d *CompositeDispatcher) Call(ctx context.Context, tool string, args map[string]any, pause func() func()) (any, error) {
	if isLocalAssistantTool(tool) && d.Local != nil {
		return d.Local(ctx, tool, args, pause)
	}
	if d.ToolPlane == nil {
		return nil, &codemode.CallError{Status: 503, Code: "toolplane_unavailable", Message: "toolplane client not configured"}
	}
	res, err := d.ToolPlane.CallTool(ctx, d.ChannelID, d.TopicID, d.RunID, d.TrustTier, tool, args)
	if err != nil {
		return nil, &codemode.CallError{Status: 400, Code: "tool_error", Message: err.Error()}
	}
	return res, nil
}
