package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
)

func (s *AssistantRPCServer) registerHostTicketRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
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
