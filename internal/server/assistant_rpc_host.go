package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/system"
)

func (s *AssistantRPCServer) registerHostTicketRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	registerRPC(mux, s, auth, "/rpc/v1/host/available", "", nil, func(ctx context.Context, _ struct{}) (map[string]bool, error) {
		if err := s.opts.HostExec.Available(ctx); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})
	capHostExec := func(c assistant.OwnerCapabilities) bool { return c.OwnerHostExec }
	registerRPC(mux, s, auth, "/rpc/v1/host/exec", "owner_host_exec", capHostExec, func(ctx context.Context, req assistant.HostExecRequest) (assistant.HostExecResult, error) {
		if s.opts.Signer == nil {
			return assistant.HostExecResult{}, &core.FleetError{Msg: "approval ticket verifier unavailable", Status: http.StatusServiceUnavailable}
		}
		pol, pErr := s.loadPolicy()
		if pErr != nil {
			return assistant.HostExecResult{}, pErr
		}
		if err := s.opts.Signer.VerifyAndConsume(req.ApprovalTicket, req.ApprovalID, "host_exec", req.ApprovalArgsJSON); err != nil {
			return assistant.HostExecResult{}, &core.FleetError{Msg: err.Error(), Status: http.StatusForbidden}
		}
		var stateRoot string
		if s.opts.Fleet != nil {
			stateRoot = s.opts.Fleet.Root
		}
		if err := bindHostExecRequest(&req, pol, s.opts.OwnerHome, cmp.Or(s.opts.PolicyDir, stateRoot)); err != nil {
			return assistant.HostExecResult{}, err
		}
		return s.opts.HostExec.ExecHost(ctx, req)
	})
	capHostACL := func(c assistant.OwnerCapabilities) bool { return c.OwnerHostACL }
	registerRPC(mux, s, auth, "/rpc/v1/host/grant-acl", "owner_host_acl", capHostACL, func(ctx context.Context, req struct {
		Path       string `json:"path"`
		Mode       string `json:"mode"`
		Reason     string `json:"reason"`
		ApprovalID string `json:"approval_id"`
		Ticket     string `json:"ticket"`
		ArgsJSON   string `json:"args_json"`
	},
	) (assistant.POSIXPathGrant, error) {
		return s.deps.GrantHostPathACL(ctx, req.Path, req.Mode, req.Reason, req.ApprovalID, req.Ticket, req.ArgsJSON)
	})
}

func (s *AssistantRPCServer) grantHostPathACL(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (assistant.POSIXPathGrant, error) {
	pol, pErr := s.loadPolicy()
	if pErr != nil {
		return assistant.POSIXPathGrant{}, pErr
	}
	if !pol.Capabilities.OwnerHostACL {
		return assistant.POSIXPathGrant{}, &core.FleetError{Msg: "owner_host_acl disabled by owner policy", Status: http.StatusForbidden}
	}
	if s.opts.Signer == nil {
		return assistant.POSIXPathGrant{}, &core.FleetError{Msg: "approval ticket verifier unavailable", Status: http.StatusServiceUnavailable}
	}
	if err := s.opts.Signer.VerifyAndConsume(ticket, approvalID, "host_acl_grant", argsJSON); err != nil {
		return assistant.POSIXPathGrant{}, &core.FleetError{Msg: err.Error(), Status: http.StatusForbidden}
	}
	signedPath, signedMode, signedReason, err := parseSignedHostACLArgs(path, mode, reason, argsJSON)
	if err != nil {
		return assistant.POSIXPathGrant{}, err
	}
	target, err := s.opts.ACL.GrantPathACL(ctx, s.opts.AssistantUser, s.opts.OwnerHome, s.opts.Fleet.Root, signedPath, signedMode)
	if err != nil {
		return assistant.POSIXPathGrant{}, &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	grant := assistant.POSIXPathGrant{
		Path:      target,
		Mode:      signedMode,
		Reason:    signedReason,
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
		GrantedBy: cmp.Or(strings.TrimSpace(approvalID), "approval"),
	}
	if err := s.recordPOSIXGrant(grant); err != nil {
		return assistant.POSIXPathGrant{}, err
	}
	return grant, nil
}

func (s *AssistantRPCServer) recordPOSIXGrant(grant assistant.POSIXPathGrant) error {
	ownerPolicyMu.Lock()
	defer ownerPolicyMu.Unlock()
	pol, err := assistant.LoadOwnerPolicy(s.opts.PolicyDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return &core.FleetError{Msg: "failed to load owner policy: " + err.Error(), Status: http.StatusInternalServerError}
		}
		pol = assistant.DefaultOwnerPolicy()
	}
	pol.PathGrants = upsertPOSIXGrant(pol.PathGrants, grant)
	return assistant.SaveOwnerPolicy(s.opts.PolicyDir, pol)
}

func parseSignedHostACLArgs(reqPath, reqMode, reqReason, argsJSON string) (string, string, string, error) {
	var signed struct {
		Path   string `json:"path"`
		Mode   string `json:"mode"`
		Reason string `json:"reason"`
	}
	if strings.TrimSpace(argsJSON) == "" || json.Unmarshal([]byte(argsJSON), &signed) != nil {
		return "", "", "", &core.FleetError{Msg: "invalid signed approval args_json", Status: http.StatusForbidden}
	}
	signedPath := strings.TrimSpace(signed.Path)
	signedMode := strings.ToLower(strings.TrimSpace(cmp.Or(signed.Mode, assistant.HostPathModeReadOnly)))
	if signedPath == "" {
		return "", "", "", &core.FleetError{Msg: "signed approval args_json missing path", Status: http.StatusForbidden}
	}
	if signedMode != assistant.HostPathModeReadOnly && signedMode != assistant.HostPathModeReadWrite {
		return "", "", "", &core.FleetError{Msg: "signed approval args_json invalid mode", Status: http.StatusForbidden}
	}
	if cleanReqPath := strings.TrimSpace(reqPath); cleanReqPath != "" && cleanReqPath != signedPath {
		return "", "", "", &core.FleetError{Msg: "host_acl path mismatch with signed approval", Status: http.StatusForbidden}
	}
	if cleanReqMode := strings.ToLower(strings.TrimSpace(reqMode)); cleanReqMode != "" && cleanReqMode != signedMode {
		return "", "", "", &core.FleetError{Msg: "host_acl mode mismatch with signed approval", Status: http.StatusForbidden}
	}
	return signedPath, signedMode, cmp.Or(strings.TrimSpace(signed.Reason), strings.TrimSpace(reqReason)), nil
}

type signedHostExecArgs struct {
	Command       string   `json:"command"`
	Argv          []string `json:"argv"`
	WorkDir       string   `json:"work_dir"`
	Writable      bool     `json:"writable"`
	WritablePaths []string `json:"writable_paths"`
	Network       bool     `json:"network"`
	AllowNetwork  *bool    `json:"allow_network"`
	Meta          *struct {
		WorkDir  string `json:"work_dir"`
		Writable bool   `json:"writable"`
		Network  bool   `json:"network"`
	} `json:"_host_exec_meta"`
}

func bindHostExecRequest(req *assistant.HostExecRequest, pol assistant.OwnerPolicy, ownerHome, stateRoot string) error {
	var rawMap map[string]json.RawMessage
	var signed signedHostExecArgs
	rawArgs := strings.TrimSpace(req.ApprovalArgsJSON)
	if rawArgs == "" || json.Unmarshal([]byte(rawArgs), &rawMap) != nil || json.Unmarshal([]byte(rawArgs), &signed) != nil {
		return &core.FleetError{Msg: "invalid signed host_exec approval_args_json", Status: http.StatusForbidden}
	}
	signedWritable, signedNet, err := extractSignedHostExecFlags(rawMap, signed)
	if err != nil {
		return err
	}
	if req.AllowNetwork != signedNet {
		return &core.FleetError{Msg: "host_exec allow_network mismatch with signed approval", Status: http.StatusForbidden}
	}
	req.AllowNetwork = signedNet

	if err := bindSignedHostExecCommand(req, signed, signedWritable, signedNet); err != nil {
		return err
	}
	if err := bindSignedHostExecWorkDir(req, signed); err != nil {
		return err
	}
	denied := assistant.HostDeniedPaths(ownerHome, stateRoot)
	req.DeniedPaths = denied
	if req.WorkDir != "" && assistant.IsDeniedHostPath(req.WorkDir, denied) {
		return &core.FleetError{Msg: "host_exec work_dir is denied by owner policy", Status: http.StatusForbidden}
	}
	_, hasExplicitWP := rawMap["writable_paths"]
	wp, err := validateSignedWritablePaths(req.WritablePaths, signed.WritablePaths, hasExplicitWP, signedWritable || (hasExplicitWP && len(signed.WritablePaths) > 0), pol.PathGrants, denied)
	if err != nil {
		return err
	}
	req.WritablePaths = wp
	return nil
}

func extractSignedHostExecFlags(rawMap map[string]json.RawMessage, signed signedHostExecArgs) (writable, net bool, err error) {
	writable = signed.Writable
	net = signed.Network
	if signed.AllowNetwork != nil {
		if _, hasNet := rawMap["network"]; hasNet && *signed.AllowNetwork != signed.Network {
			return false, false, &core.FleetError{Msg: "conflicting network flags in signed approval", Status: http.StatusForbidden}
		}
		net = *signed.AllowNetwork
	}
	if signed.Meta != nil {
		if signed.Meta.Writable != writable || signed.Meta.Network != net {
			return false, false, &core.FleetError{Msg: "conflicting metadata flags in signed approval", Status: http.StatusForbidden}
		}
	}
	return writable, net, nil
}

func bindSignedHostExecCommand(req *assistant.HostExecRequest, signed signedHostExecArgs, signedWritable, signedNet bool) error {
	signedCmd := strings.TrimSpace(signed.Command)
	if strings.TrimSpace(req.Command) != signedCmd {
		return &core.FleetError{Msg: "host_exec command mismatch with signed approval", Status: http.StatusForbidden}
	}
	req.Command = signedCmd
	if slices.Equal(req.Argv, signed.Argv) {
		req.Argv = slices.Clone(signed.Argv)
	} else {
		tier0GitAllowed := signedCmd == "" && !signedWritable && !signedNet &&
			len(req.WritablePaths) == 0 && !req.AllowNetwork &&
			slices.Equal(req.Argv, hostExecGitSafetyArgv(signed.Argv))
		if !tier0GitAllowed {
			return &core.FleetError{Msg: "host_exec argv mismatch with signed approval", Status: http.StatusForbidden}
		}
		req.Argv = slices.Clone(req.Argv)
	}
	if req.Command == "" && len(req.Argv) == 0 {
		return &core.FleetError{Msg: "host_exec requires command or argv", Status: http.StatusForbidden}
	}
	return nil
}

func hostExecGitSafetyArgv(argv []string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "git" {
		return argv
	}
	out := make([]string, 0, len(argv)+8)
	out = append(out, argv[0], "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "diff.external=", "-c", "core.pager=cat")
	return append(out, argv[1:]...)
}

func bindSignedHostExecWorkDir(req *assistant.HostExecRequest, signed signedHostExecArgs) error {
	signedWD := strings.TrimSpace(signed.WorkDir)
	if signed.Meta != nil && strings.TrimSpace(signed.Meta.WorkDir) != "" {
		metaWD := strings.TrimSpace(signed.Meta.WorkDir)
		if signedWD != "" && filepath.Clean(signedWD) != filepath.Clean(metaWD) {
			return &core.FleetError{Msg: "conflicting work_dir in signed approval", Status: http.StatusForbidden}
		}
		signedWD = metaWD
	}
	reqWD := strings.TrimSpace(req.WorkDir)
	if signedWD == "" {
		if reqWD != "" {
			return &core.FleetError{Msg: "host_exec work_dir not authorized by signed approval", Status: http.StatusForbidden}
		}
		req.WorkDir = ""
		return nil
	}
	if reqWD == "" || filepath.Clean(reqWD) != filepath.Clean(signedWD) {
		return &core.FleetError{Msg: "host_exec work_dir mismatch with signed approval", Status: http.StatusForbidden}
	}
	req.WorkDir = filepath.Clean(signedWD)
	return nil
}

func validateSignedWritablePaths(
	reqPaths, signedPaths []string,
	hasExplicit, signedWritable bool,
	grants []assistant.POSIXPathGrant,
	denied []string,
) ([]string, error) {
	if !signedWritable {
		if len(reqPaths) > 0 {
			return nil, &core.FleetError{Msg: "host_exec writable_paths not authorized by signed approval", Status: http.StatusForbidden}
		}
		return nil, nil
	}
	cleanList := func(in []string) ([]string, error) {
		out := make([]string, 0, len(in))
		for _, p := range in {
			clean, _ := assistant.CanonicalizeHostPath(p)
			if clean == "" || assistant.IsDeniedHostPath(p, denied) {
				return nil, &core.FleetError{Msg: "host_exec writable path denied", Status: http.StatusForbidden}
			}
			out = append(out, filepath.Clean(strings.TrimSpace(p)))
		}
		return out, nil
	}
	reqClean, err := cleanList(reqPaths)
	if err != nil {
		return nil, err
	}
	if hasExplicit {
		signedClean, sErr := cleanList(signedPaths)
		if sErr != nil {
			return nil, sErr
		}
		if !slices.Equal(reqClean, signedClean) {
			return nil, &core.FleetError{Msg: "host_exec writable_paths mismatch with signed approval", Status: http.StatusForbidden}
		}
		return signedClean, nil
	}
	var allowedRoots []string
	for _, g := range grants {
		if strings.EqualFold(g.Mode, system.ACLModeReadWrite) && !assistant.IsDeniedHostPath(g.Path, denied) {
			_, resolved := assistant.CanonicalizeHostPath(g.Path)
			if resolved != "" {
				allowedRoots = append(allowedRoots, resolved)
			}
		}
	}
	out := make([]string, 0, len(reqClean))
	for _, p := range reqClean {
		cleanP, resolvedP := assistant.CanonicalizeHostPath(p)
		permitted := false
		for _, root := range allowedRoots {
			if assistant.IsPathEqualOrUnder(cleanP, root) || assistant.IsPathEqualOrUnder(resolvedP, root) {
				permitted = true
				break
			}
		}
		if !permitted {
			return nil, &core.FleetError{Msg: "host_exec writable path not covered by owner grant", Status: http.StatusForbidden}
		}
		out = append(out, p)
	}
	return out, nil
}

func upsertPOSIXGrant(grants []assistant.POSIXPathGrant, grant assistant.POSIXPathGrant) []assistant.POSIXPathGrant {
	cleanTarget := filepath.Clean(grant.Path)
	out := make([]assistant.POSIXPathGrant, 0, len(grants)+1)
	replaced := false
	for _, g := range grants {
		if filepath.Clean(g.Path) == cleanTarget {
			out = append(out, grant)
			replaced = true
			continue
		}
		out = append(out, g)
	}
	if !replaced {
		out = append(out, grant)
	}
	return out
}
