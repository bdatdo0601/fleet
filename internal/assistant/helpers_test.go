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

func (e *Engine) buildBriefingDigestPrompt(cfg Config, now time.Time) (string, int64, bool) {
	return e.buildBriefingDigestPromptWithContext(context.Background(), cfg, now)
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

func buildCodeModePromptSection(cfg Config, mode string) string {
	return buildCodeModePromptSectionForTurn(cfg, mode, false)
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
