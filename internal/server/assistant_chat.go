package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantChatRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAssistantChannelRoutes(mux, eng, route)
	registerAssistantMessageRoutes(mux, eng, route)
	registerAssistantTopicRoutes(mux, eng, route)
	mux.HandleFunc("GET /v1/assistant/stream", route(true, handleAssistantSSE(eng)))
	registerAssistantRoutingRoutes(mux, eng, route)
	registerAssistantActionRoutes(mux, eng, route)
}

func registerAssistantChannelRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/channels", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		chs, err := eng.Store().ListChannels()
		if err != nil {
			return err
		}
		counts := eng.Store().ChannelAttentionCounts()
		for i := range chs {
			chs[i].AttentionCount = counts[chs[i].ID]
		}
		writeJSON(w, http.StatusOK, map[string]any{"channels": chs})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Model       string `json:"model"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch, err := eng.UpsertChannel(r.Context(), req.ID, req.Title, req.Description, req.Model)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/channels/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := r.PathValue("id")
		cur, err := eng.Store().GetChannel(id)
		if err != nil {
			return err
		}
		var req struct {
			Title       *string `json:"title"`
			Description *string `json:"description"`
			Model       *string `json:"model"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		title := cur.Title
		if req.Title != nil {
			title = *req.Title
		}
		desc := cur.Description
		if req.Description != nil {
			desc = *req.Description
		}
		model := cur.Model
		if req.Model != nil {
			model = *req.Model
		}
		ch, err := eng.UpsertChannel(r.Context(), id, title, desc, model)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := r.PathValue("id")
		if err := eng.DeleteChannel(r.Context(), id); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels/{id}/reset", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ClearHistory *bool `json:"clear_history"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		clearHistory := true
		if req.ClearHistory != nil {
			clearHistory = *req.ClearHistory
		}
		ch, err := eng.ResetChannel(r.PathValue("id"), clearHistory)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"channel":                    ch,
			"cleared_history":            clearHistory,
			"long_term_memory_preserved": true,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels/{id}/cancel", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicID     string `json:"topic_id"`
			ClearQueued bool   `json:"clear_queued"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		cancelledRun, cancelledQueued, err := eng.CancelTopicRun(r.PathValue("id"), req.TopicID, req.ClearQueued)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"cancelled_run":    cancelledRun,
			"cancelled_queued": cancelledQueued,
		})
		return nil
	}))
}

func registerAssistantMessageRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/messages", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		topicID := strings.TrimSpace(r.URL.Query().Get("topic_id"))
		snapshotSeq := eng.CurrentEventSeq()
		excludeClosed := topicID == "" && ch != "events" && r.URL.Query().Get("include_closed") != "1"
		msgs, err := eng.Store().ListMessagesByTopicWithOptions(ch, topicID, queryInt(r, "limit"), excludeClosed)
		if err != nil {
			return err
		}
		topics, _ := eng.ListChannelTopics(ch, true)
		var compactions []assistant.TopicCompaction
		if topicID != "" {
			compactions, _ = eng.Store().ListCompactions(topicID, 50)
		}
		writeJSONForRequest(w, r, http.StatusOK, map[string]any{
			"channel":      ch,
			"topic_id":     topicID,
			"snapshot_seq": snapshotSeq,
			"messages":     msgs,
			"topics":       topics,
			"compactions":  compactions,
			"grant":        eng.ActiveTopicFrontierGrant(ch, topicID),
			"auth_grants":  eng.ListActiveAuthGrants(ch),
			"active_run":   eng.ActiveChatRun(ch),
			"active_runs":  eng.ActiveChatRunsForChannel(ch),
			"queued_count": eng.Store().CountQueuedChatInbox(ch),
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/messages", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			Channel                 string                           `json:"channel"`
			Content                 string                           `json:"content"`
			Model                   string                           `json:"model"`
			FileIDs                 []string                         `json:"file_ids"`
			AutoApprove             bool                             `json:"auto_approve"`
			SandboxMode             string                           `json:"sandbox_mode"`
			DeliveryMode            string                           `json:"delivery_mode"`
			TopicID                 string                           `json:"topic_id"`
			ReplyToID               int64                            `json:"reply_to_id"`
			ForceNewTopic           bool                             `json:"force_new_topic"`
			Incognito               bool                             `json:"incognito"`
			BriefingDigestID        string                           `json:"briefing_digest_id"`
			SplitCompound           bool                             `json:"split_compound"`
			ReferencedTopicIDs      []string                         `json:"referenced_topic_ids"`
			PrecomputedFrontierProb *float64                         `json:"precomputed_frontier_prob,omitempty"`
			ClientContext           *assistant.ClientContext         `json:"client_context,omitempty"`
			WidgetAction            *assistant.WidgetActionSelection `json:"widget_action,omitempty"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if caller != nil && caller.Name != "" {
			if req.ClientContext == nil {
				req.ClientContext = &assistant.ClientContext{Device: caller.Name}
			} else if req.ClientContext.Device == "" {
				req.ClientContext.Device = caller.Name
			}
		}
		if strings.EqualFold(strings.TrimSpace(req.Content), "/compact") && strings.TrimSpace(req.TopicID) != "" {
			comp, cErr := eng.CompactTopicNow(r.Context(), req.TopicID, assistant.CompactionOriginManual)
			if cErr != nil {
				return cErr
			}
			writeJSON(w, http.StatusOK, map[string]any{"compaction": comp, "event_seq": eng.CurrentEventSeq()})
			return nil
		}
		//nolint:contextcheck // EnqueueUserMessageWithTopic manages detached background enqueue without request ctx.
		msg, ev, err := eng.EnqueueUserMessageWithTopic(req.Channel, req.Content, assistant.UserMessageOptions{
			ModelOverride:           req.Model,
			FileIDs:                 req.FileIDs,
			AutoApprove:             req.AutoApprove,
			SandboxMode:             req.SandboxMode,
			DeliveryMode:            req.DeliveryMode,
			TopicID:                 req.TopicID,
			ReplyToID:               req.ReplyToID,
			ForceNewTopic:           req.ForceNewTopic,
			Incognito:               req.Incognito,
			BriefingDigestID:        req.BriefingDigestID,
			SplitCompound:           req.SplitCompound,
			ReferencedTopicIDs:      req.ReferencedTopicIDs,
			PrecomputedFrontierProb: req.PrecomputedFrontierProb,
			Source:                  "web",
			ClientContext:           req.ClientContext,
			WidgetAction:            req.WidgetAction,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"message":   msg,
			"event":     ev,
			"event_seq": eng.CurrentEventSeq(),
		})
		return nil
	}))
}

func registerAssistantTopicRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/topics", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rawCh := strings.TrimSpace(r.URL.Query().Get("channel"))
		allFlag := strings.TrimSpace(r.URL.Query().Get("all")) == "1"
		includeArchived := strings.TrimSpace(r.URL.Query().Get("include_archived")) != "0"
		if allFlag || strings.EqualFold(rawCh, "all") || rawCh == "*" {
			topics, err := eng.ListAllTopics(includeArchived)
			if err != nil {
				return err
			}
			writeJSONForRequest(w, r, http.StatusOK, map[string]any{"channel": "all", "topics": topics})
			return nil
		}
		ch := cmp.Or(rawCh, "general")
		topics, err := eng.ListChannelTopics(ch, includeArchived)
		if err != nil {
			return err
		}
		writeJSONForRequest(w, r, http.StatusOK, map[string]any{"channel": ch, "topics": topics})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handleCreateAssistantTopic(w, r, eng)
	}))
	mux.HandleFunc("POST /v1/assistant/topics/{id}/reopen", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		top, err := eng.ReopenChannelTopic(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "topic": top})
		return nil
	}))
	registerAssistantSessionAttachmentRoutes(mux, route, eng, "/v1/assistant/topics/{id}/sessions", assistant.SessionOwnerKindTopic, "topic_id")
	mux.HandleFunc("GET /v1/assistant/session-owners", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"owners": eng.ListSessionOwnerSummaries()})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/topics/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handlePatchAssistantTopic(w, r, eng)
	}))
	registerAssistantTopicBatchRoutes(mux, eng, route)
}

func handleCreateAssistantTopic(w http.ResponseWriter, r *http.Request, eng *assistant.Engine) error {
	var req struct {
		Channel    string `json:"channel"`
		Title      string `json:"title"`
		Model      string `json:"model"`
		Incognito  bool   `json:"incognito"`
		SessionID  string `json:"session_id"`
		BriefingID string `json:"briefing_id"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	chID := strings.TrimSpace(req.Channel)
	briefID := strings.TrimSpace(req.BriefingID)
	if briefID != "" {
		b, err := eng.Store().GetBriefingItem(briefID)
		if err != nil {
			return err
		}
		if b == nil {
			return &core.FleetError{Msg: "briefing not found", Status: http.StatusNotFound}
		}
		if chID == "" {
			chID = b.ChannelID
		}
	}
	top, err := eng.CreateChannelTopicWithOptions(chID, req.Title, req.Model, req.Incognito)
	if err != nil {
		return err
	}
	if briefID != "" {
		if err := eng.Store().LinkBriefingTopic(briefID, top.ID); err != nil {
			return err
		}
		if err := eng.PromoteBriefingSessionsToTopic(briefID, top.ID, "topic_create"); err != nil {
			return err
		}
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		if err := eng.AttachSessionToTopic(sid, top.ID, "user", false); err != nil {
			return err
		}
	}
	if reloaded, rErr := eng.Store().GetTopic(top.ID); rErr == nil && reloaded != nil {
		top = *reloaded
	}
	writeJSON(w, http.StatusCreated, map[string]any{"topic": top})
	return nil
}

func registerAssistantSessionAttachmentRoutes(
	mux *http.ServeMux,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
	eng *assistant.Engine,
	basePath, ownerKind, idField string,
) {
	mux.HandleFunc("POST "+basePath, route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			SessionID     string `json:"session_id"`
			ExplicitWatch bool   `json:"explicit_watch"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		targetID := strings.TrimSpace(r.PathValue("id"))
		var attachErr error
		if ownerKind == assistant.SessionOwnerKindTopic {
			attachErr = eng.AttachSessionToTopic(req.SessionID, targetID, "user", req.ExplicitWatch)
		} else {
			attachErr = eng.AttachSessionToBriefing(req.SessionID, targetID, "user", req.ExplicitWatch)
		}
		if attachErr != nil {
			return attachErr
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, idField: targetID, "session_id": strings.TrimSpace(req.SessionID)})
		return nil
	}))
	mux.HandleFunc("DELETE "+basePath+"/{session_id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		targetID := strings.TrimSpace(r.PathValue("id"))
		sid := decodedAssistantPathParam(r, "session_id")
		if sid == "" {
			return &core.FleetError{Msg: "session_id is required", Status: http.StatusBadRequest}
		}
		owner, err := eng.Store().GetSessionOwner(sid)
		if err != nil {
			return err
		}
		if owner == nil {
			return &core.FleetError{Msg: "session attachment not found", Status: http.StatusNotFound}
		}
		if owner.OwnerKind != ownerKind || owner.OwnerID != targetID {
			return &core.FleetError{Msg: fmt.Sprintf("session is not attached to this %s", ownerKind), Status: http.StatusConflict}
		}
		if err := eng.DetachSessionOwner(sid); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, idField: targetID, "session_id": sid})
		return nil
	}))
}

func handlePatchAssistantTopic(w http.ResponseWriter, r *http.Request, eng *assistant.Engine) error {
	var req struct {
		ChannelID      *string `json:"channel_id"`
		Title          *string `json:"title"`
		Model          *string `json:"model"`
		Status         *string `json:"status"`
		Pinned         *bool   `json:"pinned"`
		NeedsUser      *bool   `json:"needs_user"`
		ApprovalPolicy *string `json:"approval_policy"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	if req.ApprovalPolicy != nil {
		switch strings.ToLower(strings.TrimSpace(*req.ApprovalPolicy)) {
		case "", assistant.ApprovalPolicyAuto, assistant.ApprovalPolicyRequireApproval, "ask":
		default:
			return &core.FleetError{Msg: "invalid approval_policy (expected '', auto, or require_approval)", Status: http.StatusBadRequest}
		}
	}
	topicID := r.PathValue("id")
	var top assistant.Topic
	var moved bool
	if req.ChannelID != nil && strings.TrimSpace(*req.ChannelID) != "" {
		var mErr error
		top, mErr = eng.MoveTopicToChannel(r.Context(), topicID, *req.ChannelID)
		if mErr != nil {
			return mErr
		}
		moved = true
	}
	hasPatch := req.Title != nil || req.Model != nil || req.Status != nil || req.Pinned != nil || req.NeedsUser != nil || req.ApprovalPolicy != nil
	if hasPatch || !moved {
		patch := assistant.TopicPatch{
			Title:          req.Title,
			Model:          req.Model,
			Status:         req.Status,
			Pinned:         req.Pinned,
			NeedsUser:      req.NeedsUser,
			ApprovalPolicy: req.ApprovalPolicy,
		}
		if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
			locked := true
			patch.TitleLocked = &locked
		}
		var uErr error
		top, uErr = eng.UpdateChannelTopic(r.Context(), topicID, patch)
		if uErr != nil {
			return uErr
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"topic": top})
	return nil
}

func registerAssistantTopicBatchRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/topics/{id}/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TargetTopicID string `json:"target_topic_id"`
			Title         string `json:"title"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		merged, _, err := eng.MergeTopicsBatch(r.Context(), []string{r.PathValue("id")}, req.TargetTopicID, req.Title)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": merged})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			SourceTopicIDs []string `json:"source_topic_ids"`
			TargetTopicID  string   `json:"target_topic_id"`
			Title          string   `json:"title"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		merged, sources, err := eng.MergeTopicsBatch(r.Context(), req.SourceTopicIDs, req.TargetTopicID, req.Title)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": merged, "merged_count": len(sources)})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/batch", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicIDs  []string `json:"topic_ids"`
			Status    *string  `json:"status"`
			Pinned    *bool    `json:"pinned"`
			NeedsUser *bool    `json:"needs_user"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if len(req.TopicIDs) == 0 {
			return &core.FleetError{Msg: "topic_ids is required", Status: http.StatusBadRequest}
		}
		patch := assistant.TopicPatch{
			Status:    req.Status,
			Pinned:    req.Pinned,
			NeedsUser: req.NeedsUser,
		}
		updated := make([]assistant.Topic, 0, len(req.TopicIDs))
		for _, tid := range req.TopicIDs {
			cleanID := strings.TrimSpace(tid)
			if cleanID == "" {
				continue
			}
			top, err := eng.UpdateChannelTopic(r.Context(), cleanID, patch)
			if err != nil {
				return err
			}
			updated = append(updated, top)
		}
		writeJSON(w, http.StatusOK, map[string]any{"topics": updated})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/tidy", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		report, err := eng.TriggerTopicLifecycleNow(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "report": report})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/messages/{id}/topic", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		msgID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || msgID <= 0 {
			return &core.FleetError{Msg: "invalid message id", Status: http.StatusBadRequest}
		}
		var req struct {
			TopicID string `json:"topic_id"`
			Split   bool   `json:"split"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		top, err := eng.ReassignMessageTopic(msgID, req.TopicID, req.Split)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": top})
		return nil
	}))
}

func serveAssistantSSE(
	w http.ResponseWriter,
	r *http.Request,
	sub <-chan assistant.StreamEvent,
	keepaliveInterval time.Duration,
	startSeq uint64,
) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return &core.FleetError{Msg: "streaming unsupported", Status: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprintf(w, "event: ready\ndata: {\"seq\":%d}\n\n", startSeq); err != nil {
		return nil
	}
	flusher.Flush()

	keepalive := time.NewTicker(keepaliveInterval)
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
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

func handleAssistantSSE(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		sub, startSeq := eng.SubscribeWithSeq()
		defer eng.Unsubscribe(sub)
		return serveAssistantSSE(w, r, sub, 25*time.Second, startSeq)
	}
}
