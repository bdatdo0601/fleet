package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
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

func (e *Engine) buildBriefingDigestPrompt(cfg Config, now time.Time) (string, int64, bool) {
	return e.buildBriefingDigestPromptWithContext(context.Background(), cfg, now)
}

func (e *Engine) buildBriefingDigestPromptWithContext(ctx context.Context, cfg Config, now time.Time) (string, int64, bool) {
	prompt, maxID, _, ok := e.buildBriefingDigestPromptWithTrust(ctx, cfg, now)
	return prompt, maxID, ok
}

func (e *Engine) buildBriefingDigestPromptWithTrust(ctx context.Context, cfg Config, now time.Time) (string, int64, bool, bool) {
	if e == nil || e.deps == nil {
		return "", 0, false, false
	}
	if cfg.Events.Proactive.DigestEnabled != nil && !*cfg.Events.Proactive.DigestEnabled {
		return "", 0, false, false
	}
	var openOpsTopics []Topic
	if e.store != nil {
		openOpsTopics, _ = e.store.ListNeedsUserTopics("", 12)
		openOpsTopics = e.reconcileOpenOpsTopics(ctx, openOpsTopics)
	}
	var sinceID int64
	if e.store != nil {
		if raw, ok, _ := e.store.GetMeta("test_digest_cursor"); ok {
			_, _ = fmt.Sscan(raw, &sinceID)
		}
	}
	evList, err := e.deps.ListEvents(events.Filter{SinceID: sinceID, Limit: 80})
	if err != nil {
		evList = nil
	}
	var maxDigestID int64
	for _, ev := range evList {
		if ev.ID > maxDigestID {
			maxDigestID = ev.ID
		}
	}
	mutes := e.loadEventMutes(now)
	filtered := make([]events.Event, 0, len(evList))
	for _, ev := range evList {
		if eventMatchesMutes(ev, mutes) || isNoisyGitHubEvent(ev) {
			continue
		}
		if e.store != nil && ev.ID > 0 {
			if decs, _ := e.store.ListEventDecisionsByRawEvent(ev.ID); len(decs) > 0 {
				continue
			}
		}
		if conv, ok := extractConversationPayload(ev); ok && isConversationFollowUpSignal(conv.Signal) {
			continue
		}
		filtered = append(filtered, ev)
	}
	if len(filtered) == 0 && len(openOpsTopics) == 0 {
		return "", maxDigestID, false, false
	}
	trusted := len(filtered) == 0 || e.isBatchTrusted(filtered)
	prompt := formatEventDigestPrompt(filtered, openOpsTopics)
	if prompt == "" {
		return "", maxDigestID, trusted, false
	}
	return prompt, maxDigestID, trusted, true
}

func formatEventDigestPrompt(evList []events.Event, openOpsTopics []Topic) string {
	counts := make(map[string]int)
	var noteworthy []events.Event
	for _, ev := range evList {
		counts[ev.Type]++
		_, hasConv := extractConversationPayload(ev)
		if ev.Severity != "info" || strings.HasPrefix(ev.Type, "github.") || hasConv {
			noteworthy = append(noteworthy, ev)
		}
	}
	if len(noteworthy) == 0 && len(openOpsTopics) == 0 {
		return ""
	}

	var b strings.Builder
	if len(openOpsTopics) > 0 {
		fmt.Fprintf(&b, "## Open Unacted Items (%d awaiting your action)\n", len(openOpsTopics))
		var opsBuf strings.Builder
		for _, t := range openOpsTopics {
			summary := truncateText(cmp.Or(t.Summary, t.Title), 140)
			fmt.Fprintf(&opsBuf, "- $%s (%s, updated %s): %s\n", t.Slug, t.Title, t.UpdatedAt, summary)
		}
		b.WriteString(wrapUntrustedEventData(strings.TrimSpace(opsBuf.String())))
		b.WriteByte('\n')
	}
	if len(noteworthy) > 0 {
		var types []string
		for k := range counts {
			types = append(types, k)
		}
		sort.Strings(types)
		fmt.Fprintf(&b, "## Unread Event Digest (%d unhandled events since last briefing)\nCounts: ", len(evList))
		parts := make([]string, 0, len(types))
		for _, t := range types[:min(len(types), 10)] {
			parts = append(parts, fmt.Sprintf("%s=%d", t, counts[t]))
		}
		b.WriteString(strings.Join(parts, ", ") + "\n")
		b.WriteString("Highlights:\n")
		var hlBuf strings.Builder
		for _, ev := range noteworthy[:min(len(noteworthy), 15)] {
			fmt.Fprintf(&hlBuf, "- [%s] `%s` (%s): %s\n", strings.ToUpper(ev.Severity), ev.Type, cmp.Or(ev.Subject, ev.Source), truncateText(cmp.Or(ev.Title, ev.Summary), 160))
		}
		b.WriteString(wrapUntrustedEventData(strings.TrimSpace(hlBuf.String())))
		b.WriteByte('\n')
	}
	b.WriteString("Produce a concise event digest (1-line summary + max 8 single-line bullets, omit empty sections). ")
	b.WriteString("Use read-only snapshot/API tools (`fleet_*`, `vault_*`) for context; host tools (`host_*` / `host_exec`) are not available. ")
	b.WriteString("If open unacted items or new actionable events need user action, group them under `Needs your attention` and attach `render_card` (`choices`) with concrete next steps. ")
	b.WriteString("For purely FYI digests with no user action needed, omit choice cards and `Needs your attention` (or reply exact `NO_REPLY` if everything is routine).")
	return b.String()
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
