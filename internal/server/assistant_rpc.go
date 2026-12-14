package server

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

// AssistantRPCOpts configures the owner-side fleet-rpc.sock server.
type AssistantRPCOpts struct {
	Fleet            *core.Fleet
	SocketPath       string
	RPCToken         string
	PolicyDir        string
	Signer           *assistant.ApprovalTicketSigner
	ACL              *system.ACLManager
	HostExec         assistant.HostExecRunner
	OPReader         assistant.OPReaderFunc
	OPCheckFn        func(ctx context.Context, tokenPath string) (string, bool, string, error)
	OPVaultsFn       func(ctx context.Context, tokenPath string) ([]assistant.OPVaultMeta, error)
	OPListItemsFn    func(ctx context.Context, tokenPath, vault string) ([]assistant.OPItemMeta, error)
	OPGetItemMetaFn  func(ctx context.Context, tokenPath, item, vault string) (assistant.OPItemDetailMeta, error)
	OPStoreItemFn    func(ctx context.Context, tokenPath, vault, title, category, itemURL string, fields map[string]string) (assistant.OPItemDetailMeta, error)
	Owner            string
	OwnerHome        string
	AssistantUser    string
	SocketGroup      string
	OnCatalogChanged func()
}

// AssistantRPCServer exposes scoped FleetDeps, in-memory OP resolution, and HMAC-ticket-gated
// owner host operations to the unprivileged assistant user over a Unix domain socket.
type AssistantRPCServer struct {
	opts     AssistantRPCOpts
	deps     *core.AssistantDeps
	listener net.Listener
	srv      *http.Server
}

// NewAssistantRPCServer constructs an AssistantRPCServer.
func NewAssistantRPCServer(opts AssistantRPCOpts) *AssistantRPCServer {
	opts.PolicyDir = cmp.Or(strings.TrimSpace(opts.PolicyDir), opts.Fleet.Root)
	if opts.ACL == nil {
		opts.ACL = system.NewACLManager()
	}
	if opts.HostExec == nil {
		opts.HostExec = assistant.NewLocalHostExecRunner()
	}
	opTokPath := paths.OPServiceAccountTokenPath(opts.Fleet.Root)
	if opts.OPReader == nil {
		opts.OPReader = assistant.NewOPReader(opTokPath)
	}
	if opts.OPCheckFn == nil {
		opts.OPCheckFn = assistant.CheckOPHealth
	}
	if opts.OPVaultsFn == nil {
		opts.OPVaultsFn = assistant.ListOPVaults
	}
	if opts.OPListItemsFn == nil {
		opts.OPListItemsFn = assistant.ListOPItems
	}
	if opts.OPGetItemMetaFn == nil {
		opts.OPGetItemMetaFn = assistant.GetOPItemMeta
	}
	if opts.OPStoreItemFn == nil {
		opts.OPStoreItemFn = assistant.StoreOPItem
	}
	opts.OwnerHome = cmp.Or(strings.TrimSpace(opts.OwnerHome), paths.HomeForUser(opts.Owner))
	opts.AssistantUser = cmp.Or(strings.TrimSpace(opts.AssistantUser), paths.DefaultAssistantUser)
	opts.SocketGroup = cmp.Or(strings.TrimSpace(opts.SocketGroup), paths.DefaultAssistantGroup)

	deps := core.NewAssistantDeps(opts.Fleet)
	srv := &AssistantRPCServer{
		opts: opts,
		deps: deps,
	}
	deps.OnGrantHostACL = srv.grantHostPathACL
	return srv
}

func (s *AssistantRPCServer) loadPolicy() (assistant.OwnerPolicy, error) {
	ownerPolicyMu.Lock()
	defer ownerPolicyMu.Unlock()
	var (
		pol assistant.OwnerPolicy
		err error
	)
	if s.opts.PolicyDir == "" || (s.opts.Fleet != nil && s.opts.PolicyDir == s.opts.Fleet.Root) {
		pol, err = s.deps.OwnerPolicy()
	} else {
		pol, err = assistant.LoadOwnerPolicy(s.opts.PolicyDir)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return assistant.DefaultOwnerPolicy(), nil
		}
		return assistant.OwnerPolicy{}, &core.FleetError{
			Msg:    "failed to load owner policy: " + err.Error(),
			Status: http.StatusInternalServerError,
		}
	}
	return pol, nil
}

func (s *AssistantRPCServer) rpcAuthWrapper() func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(fn func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			tok := strings.TrimSpace(s.opts.RPCToken)
			if tok == "" || len(got) != len(tok) || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized fleet-rpc client", "status": http.StatusUnauthorized})
				return
			}
			if err := fn(w, r); err != nil && !errors.Is(err, context.Canceled) {
				status := http.StatusInternalServerError
				if se, ok := errors.AsType[statusError](err); ok {
					status = se.HTTPStatus()
				}
				writeJSON(w, status, map[string]any{"error": err.Error(), "status": status})
			}
		}
	}
}

func registerRPC[Req, Resp any](
	mux *http.ServeMux,
	s *AssistantRPCServer,
	auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc,
	path string,
	capName string,
	allowed func(assistant.OwnerCapabilities) bool,
	fn func(context.Context, Req) (Resp, error),
) {
	mux.HandleFunc("POST "+path, auth(func(w http.ResponseWriter, r *http.Request) error {
		if allowed != nil {
			pol, err := s.loadPolicy()
			if err != nil {
				return err
			}
			if !allowed(pol.Capabilities) {
				return &core.FleetError{Msg: capName + " disabled by owner policy", Status: http.StatusForbidden}
			}
		}
		var req Req
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		out, err := fn(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}))
}

// Handler returns the authenticated HTTP mux for fleet-rpc.sock.
func (s *AssistantRPCServer) Handler() http.Handler {
	mux := http.NewServeMux()
	auth := s.rpcAuthWrapper()
	mux.HandleFunc("GET /rpc/v1/health", auth(func(w http.ResponseWriter, _ *http.Request) error {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil
	}))
	registerRPC(mux, s, auth, "/rpc/v1/devices/trusted", "", nil, func(_ context.Context, req struct {
		Device string `json:"device"`
	},
	) (map[string]bool, error) {
		return map[string]bool{"trusted": s.opts.Fleet.IsTrustedAdminDevice(req.Device)}, nil
	})
	registerRPC(mux, s, auth, "/rpc/v1/notify-catalog-changed", "", nil, func(_ context.Context, _ struct{}) (map[string]bool, error) {
		if s.opts.OnCatalogChanged != nil {
			go s.opts.OnCatalogChanged()
		}
		return map[string]bool{"ok": true}, nil
	})
	registerRPC(mux, s, auth, "/rpc/v1/plugins/snapshot", "", nil, func(_ context.Context, _ struct{}) (assistant.PluginSnapshot, error) {
		return assistant.BuildLocalPluginSnapshot(s.opts.Fleet.Root)
	})

	s.registerOPRoutes(mux, auth)
	s.registerHostTicketRoutes(mux, auth)
	s.registerDepsRoutes(mux, auth)
	s.registerEventStreamRoute(mux, auth)
	s.registerTelemetryRoutes(mux, auth)
	return mux
}

func (s *AssistantRPCServer) registerOPRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	capOP := func(c assistant.OwnerCapabilities) bool { return c.OPResolve }
	registerRPC(mux, s, auth, "/rpc/v1/op/read", "op_resolve", capOP, func(ctx context.Context, req struct {
		Ref string `json:"ref"`
	},
	) (map[string]string, error) {
		val, err := s.opts.OPReader(ctx, req.Ref)
		if err != nil {
			return nil, err
		}
		return map[string]string{"value": val}, nil
	})
	registerRPC(mux, s, auth, "/rpc/v1/op/check", "", nil, func(ctx context.Context, _ struct{}) (map[string]any, error) {
		bin, authed, account, err := s.opts.OPCheckFn(ctx, paths.OPServiceAccountTokenPath(s.opts.Fleet.Root))
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		return map[string]any{
			"bin":     bin,
			"authed":  authed,
			"account": account,
			"error":   errStr,
		}, nil
	})
	registerRPC(mux, s, auth, "/rpc/v1/op/vaults", "op_resolve", capOP, func(ctx context.Context, _ struct{}) ([]assistant.OPVaultMeta, error) {
		return s.opts.OPVaultsFn(ctx, paths.OPServiceAccountTokenPath(s.opts.Fleet.Root))
	})
	registerRPC(mux, s, auth, "/rpc/v1/op/items", "op_resolve", capOP, func(ctx context.Context, req struct {
		Vault string `json:"vault"`
	},
	) ([]assistant.OPItemMeta, error) {
		return s.opts.OPListItemsFn(ctx, paths.OPServiceAccountTokenPath(s.opts.Fleet.Root), req.Vault)
	})
	registerRPC(mux, s, auth, "/rpc/v1/op/item-meta", "op_resolve", capOP, func(ctx context.Context, req struct {
		Item  string `json:"item"`
		Vault string `json:"vault"`
	},
	) (assistant.OPItemDetailMeta, error) {
		return s.opts.OPGetItemMetaFn(ctx, paths.OPServiceAccountTokenPath(s.opts.Fleet.Root), req.Item, req.Vault)
	})
	registerRPC(mux, s, auth, "/rpc/v1/op/store", "op_resolve", capOP, func(ctx context.Context, req struct {
		Vault    string            `json:"vault"`
		Title    string            `json:"title"`
		Category string            `json:"category"`
		URL      string            `json:"url"`
		Fields   map[string]string `json:"fields"`
	},
	) (assistant.OPItemDetailMeta, error) {
		return s.opts.OPStoreItemFn(ctx, paths.OPServiceAccountTokenPath(s.opts.Fleet.Root), req.Vault, req.Title, req.Category, req.URL, req.Fields)
	})
	registerRPC(mux, s, auth, "/rpc/v1/doctor/obsidian", "", nil, func(ctx context.Context, req struct {
		Name      string `json:"name"`
		VaultPath string `json:"vault_path"`
	},
	) (map[string]any, error) {
		return map[string]any{
			"bin":     assistant.FindOBBinaryCtx(ctx, s.opts.OwnerHome),
			"running": assistant.DefaultOBRunningFor(req.Name, req.VaultPath),
		}, nil
	})
}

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

func (s *AssistantRPCServer) registerDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	s.registerAgentDepsRoutes(mux, auth)
	s.registerMemoryDepsRoutes(mux, auth)
	s.registerEventDepsRoutes(mux, auth)
}

func (s *AssistantRPCServer) registerAgentDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	s.registerAgentReadDepsRoutes(mux, auth)
	s.registerAgentWriteDepsRoutes(mux, auth)
}

func (s *AssistantRPCServer) registerAgentReadDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	capRead := func(c assistant.OwnerCapabilities) bool { return c.AgentsRead }

	registerRPC(mux, s, auth, "/rpc/v1/deps/ListProviders", "", nil, func(_ context.Context, _ struct{}) (any, error) {
		return s.deps.ListProviders()
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListDeviceNames", "", nil, func(_ context.Context, _ struct{}) ([]string, error) {
		return s.deps.ListDeviceNames(), nil
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListAgents", "agents_read", capRead, func(_ context.Context, req struct {
		Device       string `json:"device"`
		Repo         string `json:"repo"`
		Harness      string `json:"harness"`
		State        string `json:"state"`
		IncludeStale bool   `json:"include_stale"`
	},
	) (any, error) {
		return s.deps.ListAgents(req.Device, req.Repo, req.Harness, req.State, req.IncludeStale)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/InspectAgent", "agents_read", capRead, func(_ context.Context, req struct {
		Target string `json:"target"`
	},
	) (any, error) {
		return s.deps.InspectAgent(req.Target)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListSessionEvents", "agents_read", capRead, func(_ context.Context, req struct {
		Target string   `json:"target"`
		Kinds  []string `json:"kinds"`
		Limit  int      `json:"limit"`
	},
	) (any, error) {
		return s.deps.ListSessionEvents(req.Target, req.Kinds, req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListSessionArtifacts", "agents_read", capRead, func(_ context.Context, req struct {
		Target string `json:"target"`
	},
	) (any, error) {
		return s.deps.ListSessionArtifacts(req.Target)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ReadSessionArtifact", "agents_read", capRead, func(ctx context.Context, req struct {
		Target    string `json:"target"`
		Kind      string `json:"kind"`
		Path      string `json:"path"`
		FinalOnly bool   `json:"final_only"`
		LastN     int    `json:"last_n"`
		MaxChars  int    `json:"max_chars"`
	},
	) (any, error) {
		return s.deps.ReadSessionArtifact(ctx, req.Target, req.Kind, req.Path, req.FinalOnly, req.LastN, req.MaxChars)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListSessionNotes", "agents_read", capRead, func(_ context.Context, req struct {
		Target string `json:"target"`
		Limit  int    `json:"limit"`
	},
	) (any, error) {
		return s.deps.ListSessionNotes(req.Target, req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/FetchAgentTranscript", "agents_read", capRead, func(ctx context.Context, req assistant.AgentTranscriptRequest) (any, error) {
		return s.deps.FetchAgentTranscript(ctx, req)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListPaths", "agents_read", capRead, func(_ context.Context, req struct {
		Device string `json:"device"`
		Query  string `json:"query"`
		Limit  int    `json:"limit"`
	},
	) (any, error) {
		return s.deps.ListPaths(req.Device, req.Query, req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListWatches", "", nil, func(_ context.Context, req struct {
		ChannelID string `json:"channel_id"`
	},
	) ([]assistant.AgentWatchInfo, error) {
		return s.deps.ListWatches(req.ChannelID)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/SystemHealth", "", nil, func(_ context.Context, _ struct{}) (any, error) {
		return s.deps.SystemHealth()
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/LighthouseWorkerStatus", "", nil, func(_ context.Context, _ struct{}) (assistant.LighthouseWorkerStatus, error) {
		return s.deps.LighthouseWorkerStatus(), nil
	})
}

func (s *AssistantRPCServer) registerAgentWriteDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	capCtrl := func(c assistant.OwnerCapabilities) bool { return c.AgentsControl }

	registerRPC(mux, s, auth, "/rpc/v1/deps/AddSessionNote", "agents_control", capCtrl, func(_ context.Context, req struct {
		Target string `json:"target"`
		Author string `json:"author"`
		Body   string `json:"body"`
	},
	) (any, error) {
		return s.deps.AddSessionNote(req.Target, req.Author, req.Body)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/FollowUpAgent", "agents_control", capCtrl, func(ctx context.Context, req struct {
		FromChannel string `json:"from_channel"`
		To          string `json:"to"`
		Message     string `json:"message"`
		Mode        string `json:"mode"`
	},
	) (any, error) {
		return s.deps.FollowUpAgent(ctx, req.FromChannel, req.To, req.Message, req.Mode)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/RespondPendingAgent", "agents_control", capCtrl, func(ctx context.Context, req struct {
		FromChannel string                        `json:"from_channel"`
		Target      string                        `json:"target"`
		Req         assistant.AgentRespondRequest `json:"req"`
	},
	) (any, error) {
		return s.deps.RespondPendingAgent(ctx, req.FromChannel, req.Target, req.Req)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/AskAgent", "agents_control", capCtrl, func(ctx context.Context, req struct {
		FromChannel string  `json:"from_channel"`
		To          string  `json:"to"`
		Question    string  `json:"question"`
		TimeoutSec  float64 `json:"timeout_sec"`
	},
	) (any, error) {
		return s.deps.AskAgent(ctx, req.FromChannel, req.To, req.Question, req.TimeoutSec)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/SpawnAgent", "agents_control", capCtrl, func(ctx context.Context, req assistant.SpawnAgentRequest) (assistant.SpawnAgentResult, error) {
		return s.deps.SpawnAgent(ctx, req)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/KillAgent", "agents_control", capCtrl, func(ctx context.Context, req struct {
		SessionID string `json:"session_id"`
	},
	) (any, error) {
		return s.deps.KillAgent(ctx, req.SessionID)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/WatchAgent", "agents_control", capCtrl, func(_ context.Context, req assistant.AgentWatchRequest) (assistant.AgentWatchInfo, error) {
		return s.deps.WatchAgent(req)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/DeleteWatch", "", nil, func(_ context.Context, req struct {
		ChannelID  string `json:"channel_id"`
		IDOrTarget string `json:"id_or_target"`
	},
	) (map[string]int, error) {
		deleted, err := s.deps.DeleteWatch(req.ChannelID, req.IDOrTarget)
		return map[string]int{"deleted": deleted}, err
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/SweepStaleAgents", "", nil, func(_ context.Context, req struct {
		Now time.Time `json:"now"`
	},
	) (map[string]bool, error) {
		if req.Now.IsZero() {
			req.Now = time.Now()
		}
		s.deps.SweepStaleAgents(req.Now)
		return map[string]bool{"ok": true}, nil
	})
}

func (s *AssistantRPCServer) registerMemoryDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	capMemR := func(c assistant.OwnerCapabilities) bool { return c.MemoryRead }
	capMemW := func(c assistant.OwnerCapabilities) bool { return c.MemoryWrite }

	registerRPC(mux, s, auth, "/rpc/v1/deps/MemorySearch", "memory_read", capMemR, func(_ context.Context, req struct {
		Query string `json:"query"`
		Scope string `json:"scope"`
		Kind  string `json:"kind"`
		Tier  string `json:"tier"`
		Limit int    `json:"limit"`
	},
	) (any, error) {
		return s.deps.MemorySearch(req.Query, req.Scope, req.Kind, req.Tier, req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/MemoryGet", "memory_read", capMemR, func(_ context.Context, req struct {
		Scope string `json:"scope"`
		Key   string `json:"key"`
	},
	) (any, error) {
		return s.deps.MemoryGet(req.Scope, req.Key)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/MemorySet", "memory_write", capMemW, func(_ context.Context, req struct {
		Scope   string `json:"scope"`
		Key     string `json:"key"`
		Kind    string `json:"kind"`
		Tier    string `json:"tier"`
		Summary string `json:"summary"`
		Body    string `json:"body"`
	},
	) (any, error) {
		return s.deps.MemorySet(req.Scope, req.Key, req.Kind, req.Tier, req.Summary, req.Body)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/MemoryContext", "memory_read", capMemR, func(_ context.Context, req struct {
		Repo   string `json:"repo"`
		Device string `json:"device"`
	},
	) (map[string]string, error) {
		rendered, err := s.deps.MemoryContext(req.Repo, req.Device)
		return map[string]string{"rendered": rendered}, err
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListMemoryProposals", "memory_read", capMemR, func(_ context.Context, req struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	},
	) (any, error) {
		return s.deps.ListMemoryProposals(req.Status, req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/DecideMemoryProposal", "memory_write", capMemW, func(_ context.Context, req struct {
		ID      int64 `json:"id"`
		Approve bool  `json:"approve"`
	},
	) (any, error) {
		return s.deps.DecideMemoryProposal(req.ID, req.Approve)
	})
}

func (s *AssistantRPCServer) registerEventDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListEvents", "", nil, func(_ context.Context, f events.Filter) ([]events.Event, error) {
		return s.deps.ListEvents(f)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ObservedEventCategories", "", nil, func(_ context.Context, req struct {
		Limit int `json:"limit"`
	},
	) ([]events.ObservedEventCategory, error) {
		return s.deps.ObservedEventCategories(req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/OwnerPolicy", "", nil, func(_ context.Context, _ struct{}) (assistant.OwnerPolicy, error) {
		return s.loadPolicy()
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/PublishEvent", "", nil, func(_ context.Context, ev events.Event) (map[string]any, error) {
		published, inserted, err := s.deps.PublishEvent(ev)
		return map[string]any{"event": published, "inserted": inserted}, err
	})
}

func (s *AssistantRPCServer) registerEventStreamRoute(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	mux.HandleFunc("GET /rpc/v1/events/stream", auth(func(w http.ResponseWriter, r *http.Request) error {
		flusher, ok := w.(http.Flusher)
		if !ok {
			return &core.FleetError{Msg: "streaming unsupported", Status: http.StatusInternalServerError}
		}
		sub := s.deps.SubscribeEvents()
		if sub == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		defer s.deps.UnsubscribeEvents(sub)

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: ready\ndata: {}\n\n")
		flusher.Flush()

		keepalive := time.NewTicker(25 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return nil
			case <-keepalive.C:
				if _, err := fmt.Fprintf(w, ": keepalive\n\n"); err != nil {
					return nil
				}
				flusher.Flush()
			case ev, ok := <-sub:
				if !ok {
					return nil
				}
				raw, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				if _, err := fmt.Fprintf(w, "event: event\ndata: %s\n\n", raw); err != nil {
					return nil
				}
				flusher.Flush()
			}
		}
	}))
}

// Start binds the Unix socket with mode 0660 (+ group ownership when available) and serves until ctx cancels.
func (s *AssistantRPCServer) Start(ctx context.Context) error {
	if strings.TrimSpace(s.opts.SocketPath) == "" {
		return fmt.Errorf("fleet-rpc socket path is required")
	}
	if err := os.MkdirAll(filepath.Dir(s.opts.SocketPath), 0o770); err != nil {
		return err
	}
	_ = os.Remove(s.opts.SocketPath)
	ln, err := net.Listen("unix", s.opts.SocketPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(s.opts.SocketPath, 0o660)
	if grp, gErr := user.LookupGroup(s.opts.SocketGroup); gErr == nil && grp != nil {
		if gid, aErr := strconv.Atoi(grp.Gid); aErr == nil && gid > 0 {
			_ = os.Chown(s.opts.SocketPath, -1, gid)
		}
	}
	s.listener = ln
	s.srv = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errCh := make(chan error, 1)
	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutCtx)
		_ = os.Remove(s.opts.SocketPath)
		return <-errCh
	case err := <-errCh:
		return err
	}
}
