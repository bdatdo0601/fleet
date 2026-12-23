package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
)

// A process-wide telemetry worker can flush after a test removes its TempDir.
func TestMain(m *testing.M) {
	if err := os.Setenv("FLEET_OBSERVABILITY_DISABLED", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func agentTransition(id int64, sid, oldState, newState, summary string) events.Event {
	return events.Event{
		ID: id, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Title: "Agent " + sid + ": " + newState, Summary: summary,
		Payload: map[string]any{"session_id": sid, "device": "laptop", "harness": "antigravity", "old_state": oldState, "new_state": newState, "summary": summary},
	}
}

func seedCollectingDigestPacket(t *testing.T, eng *Engine, subj, chID, cat, sev, title, summary string, evID int64, now time.Time) DigestPacket {
	t.Helper()
	pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         subj,
		Category:         cat,
		Subject:          subj,
		SuggestedChannel: chID,
		Title:            title,
		Summary:          summary,
		Severity:         sev,
		Repo:             "org/app",
		Trusted:          true,
		SettleTier: SettleTierConfig{
			ID: "fast", Label: "Fast", DebounceSeconds: 0, MaxWaitSeconds: 0, MaxEventsPerPacket: 20,
		},
		RawEvent: DigestRawEvent{
			RawEventID: evID,
			EventType:  cat + ".event",
			Source:     cat,
			Title:      title,
			Summary:    summary,
			Severity:   sev,
			Trusted:    true,
			CreatedAt:  formatTimerUTC(now.UTC()),
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pkt
}

func (e *Engine) recordOpenDigest(
	ctx context.Context,
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) (DigestPacket, error) {
	_ = ctx
	_ = reason
	now := time.Now().UTC()
	cat, repo, sessID, sev := inferDigestCategoryAndMeta(evs)
	if severity != "" {
		sev = severity
	}
	subj, traceKey := resolveDigestBatchSubjectAndTrace(subject, evs)
	var pkt DigestPacket
	var err error
	tier := SettleTierConfig{
		ID:                 "immediate",
		Label:              "Test",
		DebounceSeconds:    0,
		MaxWaitSeconds:     0,
		MaxEventsPerPacket: 20,
	}
	if len(evs) == 0 {
		pkt, _, err = e.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         traceKey,
			Category:         cat,
			Subject:          subj,
			SuggestedChannel: suggestedChannel,
			Title:            cmp.Or(title, subject),
			Summary:          summary,
			Severity:         sev,
			Repo:             repo,
			SessionID:        sessID,
			Trusted:          true,
			SettleTier:       tier,
			Now:              now,
		})
		return pkt, err
	}
	for i, ev := range evs {
		trusted, src := e.evaluateEventTrustWithSource(ev)
		var untrusted []UntrustedEventRef
		if !trusted {
			untrusted = resolveEventUntrustedRefs(ev, src)
		}
		evSev := strings.ToLower(strings.TrimSpace(ev.Severity))
		if evSev == "" {
			evSev = sev
		}
		rawEv := DigestRawEvent{
			RawEventID:  ev.ID,
			EventType:   ev.Type,
			Source:      ev.Source,
			Actor:       ev.Actor,
			Title:       ev.Title,
			Summary:     ev.Summary,
			Severity:    evSev,
			Trusted:     trusted,
			TrustSource: src,
			CreatedAt:   cmp.Or(ev.CreatedAt, formatTimerUTC(now)),
		}
		pkt, _, err = e.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         traceKey,
			Category:         cat,
			Subject:          subj,
			SuggestedChannel: suggestedChannel,
			Title:            cmp.Or(title, subject, ev.Title),
			Summary:          cmp.Or(summary, ev.Summary),
			Severity:         cmp.Or(severity, evSev, sev),
			Repo:             repo,
			SessionID:        sessID,
			Trusted:          trusted,
			UntrustedEvents:  untrusted,
			Bindings: mergeDigestBindings(
				extractConversationBindingsFromEvents([]events.Event{ev}),
				extractOpsBindingsFromEvents([]events.Event{ev}),
			),
			SettleTier: tier,
			RawEvent:   rawEv,
			Now:        now.Add(time.Duration(i) * time.Millisecond),
		})
		if err != nil {
			return pkt, err
		}
	}
	return pkt, nil
}

func newMockHTTPMCPServer(t *testing.T, toolName, resultText string, reqCount *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reqCount != nil {
			reqCount.Add(1)
		}
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{{
						"name":        toolName,
						"description": "Mock tool " + toolName,
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					}},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": resultText}},
				},
			})
		}
	}))
}

func waitForAssistantEvent(t *testing.T, sub chan StreamEvent, timeout time.Duration, match func(StreamEvent) bool) StreamEvent {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-sub:
			if match(ev) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for assistant stream event")
		}
	}
}

type fakeMemoryV2Deps struct {
	FleetDeps
	policy        memory.Policy
	reconciled    []memory.ReconcileWrite
	observations  []memory.ObservationParams
	wikiSynced    []memory.WikiResourceParams
	usageRecorded []memory.UsageParams
	edgesAdded    int
}

func (f *fakeMemoryV2Deps) MemoryAssistantContext(string) (string, error) {
	if !f.policy.Enabled || !f.policy.AgentReadEnabled {
		return "", nil
	}
	return "[Unified Fleet Memory]\n- [assistant/coffee] Black pour-over", nil
}

func (f *fakeMemoryV2Deps) MemoryTriageContext() (map[string]any, error) {
	return map[string]any{"memories": "- [assistant/coffee] Black pour-over"}, nil
}

func (f *fakeMemoryV2Deps) MemoryReconcile(writes []memory.ReconcileWrite) ([]memory.ReconcileItemResult, error) {
	f.reconciled = append(f.reconciled, writes...)
	out := make([]memory.ReconcileItemResult, 0, len(writes))
	for _, w := range writes {
		out = append(out, memory.ReconcileItemResult{Scope: w.Scope, Key: w.Key, Action: "created", Revision: 1})
	}
	return out, nil
}

func (f *fakeMemoryV2Deps) MemorySuppress(string, string, *int, string) (any, error) {
	return map[string]string{"status": "suppressed"}, nil
}

func (f *fakeMemoryV2Deps) MemoryListEvidence(string, string, int) (any, error) {
	return []any{}, nil
}

func (f *fakeMemoryV2Deps) MemoryAddEvidence(string, string, memory.AddEvidenceParams) (any, error) {
	return map[string]bool{"ok": true}, nil
}

func (f *fakeMemoryV2Deps) MemoryPolicy() (memory.Policy, error) { return f.policy, nil }

func (f *fakeMemoryV2Deps) MemoryAddObservation(p memory.ObservationParams) (memory.Observation, bool, error) {
	f.observations = append(f.observations, p)
	return memory.Observation{ID: int64(len(f.observations)), Scope: p.Scope, Body: p.Body}, true, nil
}

func (f *fakeMemoryV2Deps) MemorySyncWikiResource(p memory.WikiResourceParams) (memory.Item, error) {
	f.wikiSynced = append(f.wikiSynced, p)
	return memory.Item{Scope: "wiki:" + p.WikiID, Key: memory.WikiResourceKey(p.RelPath), Kind: "resource"}, nil
}

func (f *fakeMemoryV2Deps) MemoryArchiveMissingWikiResources(string, map[string]bool) (int, error) {
	return 0, nil
}

func (f *fakeMemoryV2Deps) MemoryRecordUsage(p memory.UsageParams) (memory.Item, error) {
	f.usageRecorded = append(f.usageRecorded, p)
	return memory.Item{Scope: p.Scope, Key: p.Key}, nil
}

func (f *fakeMemoryV2Deps) MemoryAddEdge(srcScope, srcKey, rel, dstScope, dstKey, reason string) (memory.EdgeView, error) {
	f.edgesAdded++
	return memory.EdgeView{Rel: rel, Reason: reason, SrcScope: srcScope, SrcKey: srcKey, DstScope: dstScope, DstKey: dstKey}, nil
}

func (f *fakeMemoryV2Deps) MemoryGetGraph(memory.GraphFilter) (memory.SubgraphResult, error) {
	return memory.SubgraphResult{}, nil
}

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
