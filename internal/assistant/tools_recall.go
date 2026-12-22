package assistant

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
)

func (e *Engine) execTopicRecallTool(args map[string]any, tctx *toolExecContext) (any, error) {
	mode := strings.ToLower(cmp.Or(strings.TrimSpace(strArg(args, "mode")), "search"))
	callerTopic := ""
	if tctx != nil {
		callerTopic = tctx.TopicID
	}
	switch mode {
	case "search":
		q := strings.TrimSpace(strArg(args, "query"))
		if q == "" {
			return nil, newErr("query is required for topic_recall search", http.StatusBadRequest)
		}
		includeArchived := true
		if raw, exists := args["include_archived"]; exists {
			if b, ok := raw.(bool); ok {
				includeArchived = b
			}
		}
		return e.store.RecallSearch(
			q,
			strArg(args, "channel_id"),
			strArg(args, "topic_id"),
			callerTopic,
			includeArchived,
			int64Arg(args, "through_msg_id"),
			intArg(args, "limit", 12),
		)
	case "context":
		return e.store.RecallContext(
			strArg(args, "topic_id"),
			callerTopic,
			int64Arg(args, "anchor_msg_id"),
			int64Arg(args, "through_msg_id"),
			intArg(args, "before", 4),
			intArg(args, "after", 4),
		)
	default:
		return nil, newErr("mode must be search or context", http.StatusBadRequest)
	}
}

func (e *Engine) execMemoryRememberTool(_ context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	instruction := strings.TrimSpace(strArg(args, "instruction"))
	if instruction == "" {
		return nil, newErr("instruction is required", http.StatusBadRequest)
	}
	if tctx == nil || tctx.TopicID == "" {
		return nil, newErr("memory_remember requires an active topic", http.StatusBadRequest)
	}
	top, err := e.store.GetTopic(tctx.TopicID)
	if err != nil {
		return nil, err
	}
	if top.Incognito {
		return nil, newErr("memory extraction is disabled for incognito topics", http.StatusForbidden)
	}
	maxMsgID := e.store.MaxTopicMessageID(top.ID)
	job, err := e.store.EnqueueMemoryExtraction(top.ChannelID, top.ID, 0, maxMsgID, ExtractionTriggerExplicit, "remember", instruction)
	if err != nil {
		return nil, err
	}
	e.notifyExtractor()
	return map[string]any{"queued": true, "extraction": job}, nil
}

func (e *Engine) execMemorySuppressTool(args map[string]any) (any, error) {
	v2, ok := e.deps.(MemoryV2Deps)
	if !ok {
		return nil, newErr("memory v2 deps unavailable", http.StatusServiceUnavailable)
	}
	var expRev *int
	if _, exists := args["expected_revision"]; exists {
		v := intArg(args, "expected_revision", 0)
		expRev = &v
	}
	return v2.MemorySuppress(strArg(args, "scope"), strArg(args, "key"), expRev, strArg(args, "reason"))
}

func (e *Engine) execMemoryEvidenceTool(args map[string]any) (any, error) {
	v2, ok := e.deps.(MemoryV2Deps)
	if !ok {
		return nil, newErr("memory v2 deps unavailable", http.StatusServiceUnavailable)
	}
	mode := strings.ToLower(cmp.Or(strings.TrimSpace(strArg(args, "mode")), "list"))
	if mode == "add" {
		return v2.MemoryAddEvidence(strArg(args, "scope"), strArg(args, "key"), memory.AddEvidenceParams{
			SourceKind: cmp.Or(strArg(args, "source_kind"), "assistant_topic"),
			ChannelID:  strArg(args, "channel_id"),
			TopicID:    strArg(args, "topic_id"),
			SessionID:  strArg(args, "session_id"),
			AfterSeq:   int64Arg(args, "after_seq"),
			ThroughSeq: int64Arg(args, "through_seq"),
			Excerpt:    strArg(args, "excerpt"),
		})
	}
	return v2.MemoryListEvidence(strArg(args, "scope"), strArg(args, "key"), intArg(args, "limit", 25))
}
