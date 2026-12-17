package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

func (e *Engine) dispatchCredentialTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "credential_list_aliases":
		return tctx.Config.View("").Credentials, nil
	case "onepassword_list_vaults":
		return e.listOPVaultsCached(ctx)
	case "onepassword_list_items":
		return e.listOPItems(ctx, strArg(args, "vault"))
	case "onepassword_get_item_meta":
		return e.getOPItemMeta(ctx, strArg(args, "item"), strArg(args, "vault"))
	case "onepassword_store_item":
		scrubbedArgs := scrubToolArgsJSONForStorage(name, cmp.Or(rawArgs, "{}"))
		if err := e.checkToolHITL(tctx, "credential_write", name, fmt.Sprintf("Create 1Password item %q in vault %q", strArg(args, "title"), strArg(args, "vault")), scrubbedArgs); err != nil {
			if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
				aprErr.rawArgsJSON = cmp.Or(rawArgs, "{}")
			}
			return nil, err
		}
		fields := map[string]string{}
		if rawFields, ok := args["fields"].(map[string]any); ok {
			for k, v := range rawFields {
				s := fmt.Sprint(v)
				if s == "[redacted]" {
					return nil, newErr("1Password item secret fields were redacted across restart; please re-issue onepassword_store_item", http.StatusBadRequest)
				}
				fields[k] = s
			}
		}
		return e.storeOPItem(ctx, strArg(args, "vault"), strArg(args, "title"), strArg(args, "category"), strArg(args, "url"), fields)
	case "http_request_with_credential":
		return e.execCredentialHTTPTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown credential tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) resolveSandboxSaveTarget(tctx *toolExecContext, rawDest string) (absDst, cleanRel string, err error) {
	dest := strings.TrimSpace(rawDest)
	if dest == "" {
		return "", "", nil
	}
	if !tctx.Config.Sandbox.Enabled || e.sandbox == nil || strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return "", "", newErr("sandbox is disabled; cannot save response to sandbox", http.StatusBadRequest)
	}
	trimmed := strings.TrimPrefix(filepath.ToSlash(dest), "/work/")
	if !strings.Contains(trimmed, "/") {
		trimmed = "in/" + SanitizeFileName(trimmed)
	}
	return e.sandbox.ResolveWorkPath(tctx.ChannelID, trimmed)
}

func (e *Engine) prepareOAuthCredentialRequest(ctx context.Context, oauthServer, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, *MCPServerConfig, error) {
	srv, err := e.findMCPServer(oauthServer)
	if err != nil {
		return CredentialHTTPRequest{}, nil, err
	}
	if !srv.Enabled || srv.OAuth == nil || !srv.OAuth.Enabled {
		return CredentialHTTPRequest{}, nil, newErr(fmt.Sprintf("MCP server %q does not have OAuth enabled", srv.Name), http.StatusBadRequest)
	}
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return CredentialHTTPRequest{}, nil, newErr("MCP OAuth manager unavailable", http.StatusServiceUnavailable)
	}
	method := strings.ToUpper(req.Method)
	isRead := method == http.MethodGet || method == http.MethodHead
	canAutoRead := srv.ApprovalPolicy == MCPApprovalPolicyWritesOnly || srv.ApprovalPolicy == MCPApprovalPolicyNone
	if !isRead || !canAutoRead {
		if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (OAuth %s)", method, req.URL, srv.Name), cmp.Or(rawArgs, "{}")); err != nil {
			return CredentialHTTPRequest{}, nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "credential_http") == hitlActionDeny {
		return CredentialHTTPRequest{}, nil, newErr("action http_request_with_credential (credential_http) is denied by HITL policy", http.StatusForbidden)
	}
	var allowed []string
	if isGoogleMCPOAuth(srv) {
		allowed = []string{"*.googleapis.com"}
	} else if u, uErr := url.Parse(srv.URL); uErr == nil && u.Hostname() != "" {
		allowed = []string{u.Hostname()}
	}
	if len(allowed) == 0 {
		return CredentialHTTPRequest{}, nil, newErr(fmt.Sprintf("OAuth MCP server %q has no allowlisted API host", srv.Name), http.StatusForbidden)
	}
	tok, secrets, err := e.mcp.OAuth().GetAccessToken(ctx, srv, e.getOPReader(), false)
	if err != nil {
		return CredentialHTTPRequest{}, nil, err
	}
	req.Alias = srv.Name
	req.BearerToken = tok
	req.ScrubSecrets = secrets
	req.AllowedHosts = allowed
	return req, &srv, nil
}

func (e *Engine) prepareOPRefCredentialRequest(ctx context.Context, opRef string, args map[string]any, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, error) {
	item := strArg(args, "item")
	if item == "" {
		return CredentialHTTPRequest{}, newErr("item is required when using op_ref", http.StatusBadRequest)
	}
	if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (1Password ref %s)", req.Method, req.URL, opRef), cmp.Or(rawArgs, "{}")); err != nil {
		return CredentialHTTPRequest{}, err
	}
	meta, err := e.getOPItemMeta(ctx, item, strArg(args, "vault"))
	if err != nil {
		return CredentialHTTPRequest{}, err
	}
	matchedRef := false
	for _, f := range meta.Fields {
		if strings.TrimSpace(f.Reference) == strings.TrimSpace(opRef) {
			matchedRef = true
			break
		}
	}
	if !matchedRef {
		return CredentialHTTPRequest{}, newErr("op_ref does not belong to the specified 1Password item", http.StatusForbidden)
	}
	var allowed []string
	for _, rawURL := range meta.URLs {
		if u, uErr := url.Parse(rawURL); uErr == nil && u.Hostname() != "" {
			allowed = append(allowed, u.Hostname())
		}
	}
	if len(allowed) == 0 {
		return CredentialHTTPRequest{}, newErr(fmt.Sprintf("1Password item %q has no URLs configured for host allowlist", item), http.StatusForbidden)
	}
	req.OPRef = opRef
	req.AllowedHosts = allowed
	return req, nil
}

func (e *Engine) prepareAliasCredentialRequest(alias, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, error) {
	cp, ok := findCredentialPolicy(tctx.Config, alias)
	if !ok {
		return CredentialHTTPRequest{}, newErr(fmt.Sprintf("unknown credential alias %q", alias), http.StatusNotFound)
	}
	if cp.RequireApproval {
		if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (credential %s)", req.Method, req.URL, alias), cmp.Or(rawArgs, "{}")); err != nil {
			return CredentialHTTPRequest{}, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "credential_http") == hitlActionDeny {
		return CredentialHTTPRequest{}, newErr("action http_request_with_credential (credential_http) is denied by HITL policy", http.StatusForbidden)
	}
	req.Alias = alias
	return req, nil
}

func (e *Engine) prepareCredentialHTTPRequest(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (CredentialHTTPRequest, *MCPServerConfig, error) {
	alias := strArg(args, "alias")
	opRef := strArg(args, "op_ref")
	oauthServer := strArg(args, "oauth_server")
	sources := 0
	for _, s := range []string{alias, opRef, oauthServer} {
		if s != "" {
			sources++
		}
	}
	if sources != 1 {
		return CredentialHTTPRequest{}, nil, newErr("specify exactly one of alias, op_ref, or oauth_server", http.StatusBadRequest)
	}
	req := CredentialHTTPRequest{
		Method:  cmp.Or(strArg(args, "method"), http.MethodGet),
		URL:     strArg(args, "url"),
		Headers: strMapArg(args, "headers"),
		Body:    strArg(args, "body"),
	}
	if oauthServer != "" {
		return e.prepareOAuthCredentialRequest(ctx, oauthServer, rawArgs, req, tctx)
	}
	if opRef != "" {
		out, err := e.prepareOPRefCredentialRequest(ctx, opRef, args, rawArgs, req, tctx)
		return out, nil, err
	}
	out, err := e.prepareAliasCredentialRequest(alias, rawArgs, req, tctx)
	return out, nil, err
}

func (e *Engine) writeCredentialResponseToSandbox(channelID, topicID, sourceLabel string, res CredentialHTTPBinaryResult, secrets []string, cleanRel, decodeField string, maxBytes int64) (any, error) {
	if res.Status >= 400 {
		return nil, newErr(fmt.Sprintf("HTTP %d saving to sandbox: %s", res.Status, truncateText(scrubAllSecrets(string(res.Body), secrets), 400)), http.StatusBadGateway)
	}
	if res.Truncated {
		return nil, newErr(fmt.Sprintf("response exceeds %d MB sandbox file limit", e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	outBytes := res.Body
	if decodeField != "" {
		var parsed map[string]any
		if jErr := json.Unmarshal(res.Body, &parsed); jErr != nil {
			return nil, newErr("expected JSON response for decode_json_base64_field: "+jErr.Error(), http.StatusBadGateway)
		}
		encoded, _ := parsed[decodeField].(string)
		if strings.TrimSpace(encoded) == "" {
			return nil, newErr(fmt.Sprintf("JSON field %q missing or empty in response", decodeField), http.StatusBadGateway)
		}
		var err error
		outBytes, err = decodeBase64Payload(encoded)
		if err != nil {
			return nil, err
		}
	}
	if int64(len(outBytes)) > maxBytes {
		return nil, newErr(fmt.Sprintf("decoded file exceeds %d MB sandbox file limit", e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	root, err := e.sandbox.openWorkRoot(channelID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err := writeFileInRoot(root, filepath.FromSlash(cleanRel), outBytes, 0o644); err != nil {
		return nil, err
	}
	_ = e.store.UpsertSandboxFileMeta(channelID, cleanRel, topicID, "http", "", sourceLabel)
	mimeType := detectFileMIME(cleanRel, res.ContentType, outBytes[:min(512, len(outBytes))])
	return map[string]any{
		"status":       res.Status,
		"content_type": res.ContentType,
		"sandbox_path": "/work/" + cleanRel,
		"rel_path":     cleanRel,
		"size_bytes":   len(outBytes),
		"mime_type":    mimeType,
		"is_image":     isSafeInlineImageMIME(mimeType),
	}, nil
}

func (e *Engine) execCredentialHTTPTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	saveTo := strArg(args, "save_to_sandbox")
	decodeField := strArg(args, "decode_json_base64_field")
	if decodeField != "" && saveTo == "" {
		return nil, newErr("decode_json_base64_field requires save_to_sandbox", http.StatusBadRequest)
	}
	_, cleanRel, err := e.resolveSandboxSaveTarget(tctx, saveTo)
	if err != nil {
		return nil, err
	}
	req, oauthSrv, err := e.prepareCredentialHTTPRequest(ctx, args, rawArgs, tctx)
	if err != nil {
		return nil, err
	}
	maxBytes := e.maxSandboxFileBytes()
	if saveTo != "" {
		req.MaxResponseBytes = maxBytes
		if decodeField != "" {
			// Base64 JSON expands payload ~1.37x over raw file size.
			req.MaxResponseBytes = (maxBytes * 2) + 64*1024
		}
	}
	res, secrets, err := ExecuteCredentialHTTPBytes(ctx, tctx.Config, e.getOPReader(), e.credHTTPClient, req)
	if err == nil && res.Status == http.StatusUnauthorized && oauthSrv != nil && e.mcp != nil && e.mcp.OAuth() != nil {
		if tok, refSecrets, tokErr := e.mcp.OAuth().GetAccessToken(ctx, *oauthSrv, e.getOPReader(), true); tokErr == nil && tok != "" {
			req.BearerToken = tok
			req.ScrubSecrets = refSecrets
			res, secrets, err = ExecuteCredentialHTTPBytes(ctx, tctx.Config, e.getOPReader(), e.credHTTPClient, req)
		}
	}
	if err != nil {
		return nil, err
	}
	if saveTo == "" {
		return map[string]any{
			"status":       res.Status,
			"content_type": res.ContentType,
			"body":         scrubAllSecrets(string(res.Body), secrets),
		}, nil
	}
	sourceLabel := ""
	if parsedURL, uErr := url.Parse(req.URL); uErr == nil {
		sourceLabel = parsedURL.Hostname()
	}
	return e.writeCredentialResponseToSandbox(tctx.ChannelID, tctx.TopicID, sourceLabel, res, secrets, cleanRel, decodeField, maxBytes)
}
