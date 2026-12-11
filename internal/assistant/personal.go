package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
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

// PersonalVaultExposed reports whether at least one Obsidian vault is exposed to personal devices.
func (e *Engine) PersonalVaultExposed(isPersonal bool) bool {
	if e == nil || !isPersonal {
		return false
	}
	return len(e.exposedVaultNames()) > 0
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

func (e *Engine) exposedVaultNames() map[string]bool {
	cfg := e.Config()
	out := make(map[string]bool)
	if NormalizeExposure(cfg.VaultExposure) == ExposurePersonalDevices {
		out[PrimaryVaultName] = true
	}
	for _, m := range cfg.ExtraVaults {
		if NormalizeExposure(m.Exposure) == ExposurePersonalDevices {
			out[strings.ToLower(m.Name)] = true
		}
	}
	return out
}

func (e *Engine) resolvePersonalVault(vaultName string) (*Vault, VaultMount, error) {
	clean := strings.ToLower(cmp.Or(strings.TrimSpace(vaultName), PrimaryVaultName))
	exposed := e.exposedVaultNames()
	if !exposed[clean] {
		return nil, VaultMount{}, newErr(fmt.Sprintf("vault %q is restricted to assistant_only", clean), http.StatusForbidden)
	}
	return e.ResolveVault(clean)
}

// PersonalVaultSearch searches Obsidian vaults whose exposure is set to personal_devices.
func (e *Engine) PersonalVaultSearch(ctx context.Context, query, vaultName string, limit int) (any, error) {
	cleanQuery := strings.TrimSpace(query)
	if cleanQuery == "" {
		return nil, newErr("query is required", http.StatusBadRequest)
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	exposed := e.exposedVaultNames()
	if len(exposed) == 0 {
		return nil, newErr("no vaults have exposure=personal_devices enabled", http.StatusForbidden)
	}
	target := strings.ToLower(strings.TrimSpace(vaultName))
	var names []string
	if target == "" || target == "all" {
		for k := range exposed {
			names = append(names, k)
		}
		slices.Sort(names)
	} else {
		if !exposed[target] {
			return nil, newErr(fmt.Sprintf("vault %q is restricted to assistant_only", target), http.StatusForbidden)
		}
		names = []string{target}
	}
	type personalHit struct {
		Vault   string  `json:"vault"`
		Path    string  `json:"path"`
		Title   string  `json:"title"`
		Heading string  `json:"heading,omitempty"`
		Snippet string  `json:"snippet"`
		Score   float64 `json:"score,omitempty"`
	}
	var results []personalHit
	for _, name := range names {
		v, _, err := e.ResolveVault(name)
		if err != nil {
			continue
		}
		hits, sErr := v.Search(cleanQuery, limit)
		if sErr != nil {
			continue
		}
		for _, h := range hits {
			results = append(results, personalHit{
				Vault:   name,
				Path:    h.Path,
				Title:   h.Title,
				Heading: h.Heading,
				Snippet: h.Snippet,
				Score:   h.Score,
			})
			if len(results) >= limit {
				break
			}
		}
		if len(results) >= limit {
			break
		}
	}
	_ = ctx
	return map[string]any{"query": cleanQuery, "vaults": names, "hits": results}, nil
}

// PersonalVaultRead reads one Markdown note from a personal_devices-exposed vault.
func (e *Engine) PersonalVaultRead(vaultName, relPath string) (any, error) {
	v, mount, err := e.resolvePersonalVault(vaultName)
	if err != nil {
		return nil, err
	}
	content, err := v.ReadFile(relPath)
	if err != nil {
		return nil, err
	}
	return map[string]any{"vault": mount.Name, "path": relPath, "content": content}, nil
}

// PersonalVaultCapture writes or appends a note into an auto-writable folder of a personal_devices-exposed vault.
func (e *Engine) PersonalVaultCapture(ctx context.Context, vaultName, relPath, content string, appendMode bool) (any, error) {
	v, mount, err := e.resolvePersonalVault(vaultName)
	if err != nil {
		return nil, err
	}
	if mount.ReadOnly {
		return nil, newErr(fmt.Sprintf("vault %q is read-only", mount.Name), http.StatusForbidden)
	}
	if !IsAutoWritable(relPath, mount.AutoWriteDirs) {
		return nil, newErr(fmt.Sprintf("path %q is outside auto-write directories (%s) of vault %q", relPath, strings.Join(mount.AutoWriteDirs, ", "), mount.Name), http.StatusForbidden)
	}
	var clean string
	if appendMode {
		clean, err = v.AppendFile(relPath, content)
	} else {
		clean, err = v.WriteFile(relPath, content)
	}
	if err != nil {
		return nil, err
	}
	if mount.Name == PrimaryVaultName {
		v.MaybeGitCommitContext(ctx, e.Config().GitAutoCommit, "personal-mcp: update "+clean)
	}
	return map[string]any{"vault": mount.Name, "path": clean, "status": "saved"}, nil
}
