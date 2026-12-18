package assistant

import (
	"context"
	"net/http"
	"time"
)

// ExecuteCredentialHTTP resolves a 1Password secret in memory, enforces host allowlisting,
// sends the HTTP request, and scrubs any echoed secret before returning the response.
func ExecuteCredentialHTTP(
	ctx context.Context,
	cfg Config,
	reader OPReaderFunc,
	httpClient *http.Client,
	reqSpec CredentialHTTPRequest,
) (map[string]any, error) {
	res, secrets, err := ExecuteCredentialHTTPBytes(ctx, cfg, reader, httpClient, reqSpec)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":       res.Status,
		"content_type": res.ContentType,
		"body":         scrubAllSecrets(string(res.Body), secrets),
	}, nil
}

func (e *Engine) sweepWaitingAgents(cfg EventsConfig, now time.Time) {
	snaps, err := e.listSweepAgentSnapshots()
	if err != nil {
		return
	}
	e.sweepWaitingAgentsFromSnapshots(cfg, snaps, now)
}

func (e *Engine) buildPromptMessages(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string) []ChatMessage {
	return e.buildPromptMessagesWithTurnContext(ctx, ch, tail, slashAliases, "", "", "", "")
}

func (e *Engine) buildPromptMessagesWithTurnContext(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string, refContext, clientCtxLine, source, proactiveDecision string) []ChatMessage {
	return e.buildPromptMessagesWithMemory(ctx, ch, tail, slashAliases, refContext, clientCtxLine, source, proactiveDecision, "", false)
}

func (e *Engine) buildToolSpecs(ctx context.Context, channelID, topicID string) []ToolSpec {
	return e.buildToolSpecsForMode(ctx, channelID, topicID, "")
}

func (e *Engine) buildToolSpecsForMode(ctx context.Context, channelID, topicID, sandboxMode string) []ToolSpec {
	return e.buildToolSpecsForTurn(ctx, channelID, topicID, sandboxMode, false)
}

func (e *Engine) buildDirectToolSpecs(ctx context.Context, channelID, topicID, sandboxMode string) []ToolSpec {
	return e.buildDirectToolSpecsForTurn(ctx, channelID, topicID, sandboxMode, false)
}

func (e *Engine) buildCodeCatalog(ctx context.Context, channelID, topicID, sandboxMode string) []codeCatalogEntry {
	return e.buildCodeCatalogForTurn(ctx, channelID, topicID, sandboxMode, false)
}

func buildToolRoutingPromptSection(cfg Config, lh LighthouseWorkerStatus) string {
	return buildToolRoutingPromptSectionForTurn(cfg, lh, false)
}

func (e *Engine) buildPromptMessagesWithMemory(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string, refContext, clientCtxLine, source, proactiveDecision, sandboxMode string, skipTailMemory bool) []ChatMessage {
	return e.buildPromptMessagesForTurn(ctx, ch, tail, slashAliases, refContext, clientCtxLine, source, proactiveDecision, sandboxMode, skipTailMemory, isBackgroundTurnSource(source))
}

// SetNowFunc overrides the clock used for grant expiration checks (used in tests).
func (e *Engine) SetNowFunc(fn func() time.Time) {
	e.cfgMu.Lock()
	e.nowFn = fn
	e.cfgMu.Unlock()
}

// SetSandboxRunner overrides the container runtime backend (used in tests).
func (e *Engine) SetSandboxRunner(r SandboxRunner) {
	if e.sandbox != nil {
		e.sandbox.setRunner(r)
	}
}

func (m *SandboxManager) setRunner(r SandboxRunner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r != nil {
		m.runner = r
	}
}

// SetHTTPClient replaces the HTTP client used for discovery and token requests.
func (m *MCPOAuthManager) SetHTTPClient(cli *http.Client) {
	if cli == nil {
		return
	}
	m.mu.Lock()
	m.httpClient = cli
	m.mu.Unlock()
}

// SetHTTPClient sets the HTTP client used for HTTP MCP calls and OAuth exchanges.
func (m *MCPManager) SetHTTPClient(cli *http.Client) {
	if cli == nil {
		return
	}
	m.mu.Lock()
	m.httpClient = cli
	m.customHTTPClient = true
	for _, conn := range m.conns {
		conn.mu.Lock()
		conn.httpClient = cli
		conn.mu.Unlock()
	}
	m.mu.Unlock()
	if m.oauth != nil {
		m.oauth.SetHTTPClient(cli)
	}
}

// RecordWebPresence tracks whether an authenticated Fleet Console tab is actively visible.
func (e *Engine) RecordWebPresence(visible bool, channelID string) {
	e.RecordWebPresenceDetail(visible, visible, "", channelID, "")
}

// EnqueueUserMessage stores a user message, queues a wakeup, and wakes the worker.
func (e *Engine) EnqueueUserMessage(channelID, content, modelOverride string) (Message, InboxEvent, error) {
	return e.EnqueueUserMessageWithOptions(channelID, content, modelOverride, nil, false)
}

// EnqueueExternalMessage idempotently ingests a user message from an external bridge (e.g. Discord).
func (e *Engine) EnqueueExternalMessage(channelID, content, source, externalID string, fileIDs []string) (Message, InboxEvent, bool, error) {
	return e.enqueueMessageInternal(channelID, content, UserMessageOptions{
		FileIDs:    fileIDs,
		Source:     source,
		ExternalID: externalID,
	})
}

// EnqueueUserMessageWithFiles stores a user message with optional uploaded file attachments and wakes the worker.
func (e *Engine) EnqueueUserMessageWithFiles(channelID, content, modelOverride string, fileIDs []string) (Message, InboxEvent, error) {
	return e.EnqueueUserMessageWithOptions(channelID, content, modelOverride, fileIDs, false)
}

// EnqueueUserMessageWithOptions stores a user message with optional attachments and per-turn auto-approve override.
func (e *Engine) EnqueueUserMessageWithOptions(channelID, content, modelOverride string, fileIDs []string, autoApprove bool) (Message, InboxEvent, error) {
	msg, ev, _, err := e.enqueueMessageInternal(channelID, content, UserMessageOptions{
		ModelOverride: modelOverride,
		FileIDs:       fileIDs,
		AutoApprove:   autoApprove,
		Source:        "web",
	})
	return msg, ev, err
}

// DecideApproval resolves a pending HITL approval and queues worker resumption.
func (e *Engine) DecideApproval(id string, approve bool, note string) (Approval, error) {
	return e.DecideApprovalWithScope(id, approve, "", note)
}

// ActiveFrontierGrant returns the currently valid frontier topic grant for channelID, if any.
func (e *Engine) ActiveFrontierGrant(channelID string) *FrontierGrant {
	return e.ActiveTopicFrontierGrant(channelID, "")
}

// RevokeFrontierGrant clears any active frontier topic grants on channelID and notifies SSE clients.
func (e *Engine) RevokeFrontierGrant(channelID string) error {
	return e.RevokeTopicFrontierGrant(channelID, "")
}

// Subscribe registers an SSE subscriber channel for tests.
func (e *Engine) Subscribe() chan StreamEvent {
	ch, _ := e.SubscribeWithSeq()
	return ch
}
