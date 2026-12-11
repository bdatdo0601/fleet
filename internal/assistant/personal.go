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

func mcpRequirePersonal(srv MCPServerConfig) bool {
	return srv.RequirePersonal == nil || *srv.RequirePersonal
}

func hasAnyTag(nodeTags, wantTags []string) bool {
	for _, want := range wantTags {
		cleanWant := strings.ToLower(strings.TrimSpace(want))
		if cleanWant == "" {
			continue
		}
		for _, have := range nodeTags {
			if strings.EqualFold(strings.TrimSpace(have), cleanWant) {
				return true
			}
		}
	}
	return false
}

// MCPExposedToNode reports whether srv is accessible to a node with effectiveTags and personal profile flag.
func MCPExposedToNode(srv MCPServerConfig, effectiveTags []string, isPersonal bool) bool {
	if !srv.Enabled {
		return false
	}
	switch NormalizeExposure(srv.Exposure) {
	case ExposureAllDevices:
		return true
	case ExposurePersonalDevices:
		return isPersonal
	case ExposureTagged:
		if mcpRequirePersonal(srv) && !isPersonal {
			return false
		}
		return hasAnyTag(effectiveTags, srv.FleetTags)
	default:
		return false
	}
}

// ExposedMCPServerNames returns the set of enabled MCP server names exposed to the node.
func (e *Engine) ExposedMCPServerNames(effectiveTags []string, isPersonal bool) map[string]bool {
	out := make(map[string]bool)
	if e == nil {
		return out
	}
	for _, srv := range e.EffectiveMCPServers() {
		if MCPExposedToNode(srv, effectiveTags, isPersonal) {
			out[strings.ToLower(srv.Name)] = true
		}
	}
	return out
}

// ListFleetMCPTools returns external MCP tools exposed to a node with effectiveTags and isPersonal.
func (e *Engine) ListFleetMCPTools(ctx context.Context, effectiveTags []string, isPersonal bool) []ExternalTool {
	if e == nil || e.mcp == nil {
		return nil
	}
	var allowedNames []string
	for _, srv := range e.EffectiveMCPServers() {
		if MCPExposedToNode(srv, effectiveTags, isPersonal) {
			allowedNames = append(allowedNames, strings.ToLower(srv.Name))
		}
	}
	if len(allowedNames) == 0 {
		return nil
	}
	return e.mcp.ListToolsForServers(ctx, allowedNames)
}

// CallFleetMCPTool invokes an external MCP tool exposed to a node, enforcing profile ceiling, tags, and HITL approvals in #general.
func (e *Engine) CallFleetMCPTool(ctx context.Context, callerDevice string, effectiveTags []string, isPersonal bool, fullName string, args map[string]any) (any, error) {
	if e == nil || e.mcp == nil {
		return nil, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	ext, ok := e.mcp.FindTool(ctx, fullName)
	if !ok {
		return nil, newErr(fmt.Sprintf("fleet MCP tool %q not found", fullName), http.StatusNotFound)
	}
	srv, err := e.findMCPServer(ext.ServerName)
	if err != nil {
		return nil, err
	}
	if !srv.Enabled {
		return nil, newErr(fmt.Sprintf("MCP server %q is disabled", srv.Name), http.StatusForbidden)
	}
	if !MCPExposedToNode(srv, effectiveTags, isPersonal) {
		return nil, newErr(fmt.Sprintf("MCP server %q is not exposed to this node (exposure=%s)", srv.Name, NormalizeExposure(srv.Exposure)), http.StatusForbidden)
	}
	rawArgsBytes, _ := json.Marshal(cmp.Or[any](args, map[string]any{}))
	rawArgs := string(rawArgsBytes)

	cfg := e.Config()
	if dec := e.EvaluateHITL(cfg, &toolExecContext{ChannelID: "general", Source: "personal", TriggerSource: "personal", Config: cfg}, "personal_mcp", ext.FullName); dec.Action == hitlActionDeny {
		return nil, newErr("action "+ext.FullName+" (personal_mcp) is denied by HITL policy", http.StatusForbidden)
	}
	if ext.RequireApproval && !e.canAutoApprovePendingChallenge(cfg, &approvalRequiredError{
		ToolName:   ext.FullName,
		ServerName: ext.ServerName,
		RiskLevel:  "personal_mcp",
		ArgsJSON:   rawArgs,
	}, false, "personal") {
		return e.queuePersonalApproval(ctx, ext.FullName, ext.ServerName, "personal_mcp", fmt.Sprintf("[%s] Execute fleet MCP tool %s", cmp.Or(callerDevice, "node"), ext.FullName), rawArgs)
	}
	res, callErr := e.callExternalMCPWithElicitation(ctx, ext.FullName, args, cfg.AutoApprove)
	if callErr != nil {
		if aprReq, ok := errors.AsType[*approvalRequiredError](callErr); ok {
			liveCfg := e.Config()
			if e.canAutoApprovePendingChallenge(liveCfg, aprReq, false, "personal") {
				if aprReq.ToolName == MCPElicitationApprovalTool {
					if autoOut, aErr := e.completeMCPElicitationChallenge(ctx, liveCfg, aprReq.ArgsJSON, true); aErr == nil {
						var decoded any
						if json.Unmarshal([]byte(autoOut), &decoded) == nil {
							return decoded, nil
						}
						return autoOut, nil
					}
				} else {
					return e.callExternalMCPWithElicitation(ctx, ext.FullName, args, true)
				}
			}
			return e.queuePersonalApproval(ctx, aprReq.ToolName, aprReq.ServerName, aprReq.RiskLevel, fmt.Sprintf("[%s] %s", cmp.Or(callerDevice, "node"), aprReq.Summary), aprReq.ArgsJSON)
		}
		return nil, callErr
	}
	return res, nil
}

func (e *Engine) queuePersonalApproval(ctx context.Context, toolName, serverName, riskLevel, summary, argsJSON string) (map[string]any, error) {
	apr, err := e.store.CreateApproval(Approval{
		ChannelID:  "general",
		ToolName:   toolName,
		ServerName: serverName,
		ArgsJSON:   cmp.Or(argsJSON, "{}"),
		Summary:    summary,
		RiskLevel:  cmp.Or(riskLevel, "personal_mcp"),
		Status:     "pending",
	})
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "approval", ChannelID: "general", Data: apr})
	e.appendSystemChannelNotice("general", "personal_approval", fmt.Sprintf("Personal device requested approval `%s`: **%s**\nApprove or deny in Fleet Console or Discord `#general`.", apr.ID, apr.Summary))
	e.dispatchApprovalNotification(ctx, Channel{ID: "general", Title: "#general"}, apr, "personal", true)
	return map[string]any{
		"status":      "approval_required",
		"approval_id": apr.ID,
		"channel_id":  "general",
		"summary":     apr.Summary,
	}, nil
}
