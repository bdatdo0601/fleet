package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantTriageAndRuleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	handleBriefingAction := route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action        string `json:"action"`
			ChannelID     string `json:"channel_id"`
			Note          string `json:"note"`
			Prompt        string `json:"prompt"`
			MessageID     int64  `json:"message_id"`
			Hours         *int   `json:"hours"`
			SnoozeHours   int    `json:"snooze_hours"`
			UntilPreset   string `json:"until_preset"`
			Scope         string `json:"scope"`
			WaitFor       string `json:"wait_for"`
			OnTimeout     string `json:"on_timeout"`
			ForceNewTopic bool   `json:"force_new_topic"`
			MatchExpr     string `json:"match_expr"`
			RuleName      string `json:"rule_name"`
			RuleAction    string `json:"rule_action"`
			NoiseCategory string `json:"noise_category"`
			PolicyRule    string `json:"policy_rule"`
			MuteSource    bool   `json:"mute_source"`
			ItemText      string `json:"item_text"`
			ItemURL       string `json:"item_url"`
			ItemTitle     string `json:"item_title"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		hours := req.SnoozeHours
		if req.Hours != nil {
			hours = *req.Hours
		}
		res, err := eng.ExecuteDigestActionWithOptions(r.Context(), r.PathValue("id"), assistant.DigestActionOptions{
			Action:        req.Action,
			ChannelID:     req.ChannelID,
			Note:          req.Note,
			Prompt:        req.Prompt,
			MessageID:     req.MessageID,
			Hours:         hours,
			UntilPreset:   req.UntilPreset,
			Scope:         req.Scope,
			WaitFor:       req.WaitFor,
			OnTimeout:     req.OnTimeout,
			ForceNewTopic: req.ForceNewTopic,
			MatchExpr:     req.MatchExpr,
			RuleName:      req.RuleName,
			RuleAction:    req.RuleAction,
			NoiseCategory: req.NoiseCategory,
			PolicyRule:    req.PolicyRule,
			MuteSource:    req.MuteSource,
			ItemText:      req.ItemText,
			ItemURL:       req.ItemURL,
			ItemTitle:     req.ItemTitle,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	})
	mux.HandleFunc("POST /v1/assistant/digest/{id}/action", handleBriefingAction)
	mux.HandleFunc("POST /v1/assistant/briefing/{id}/action", handleBriefingAction)

	registerTriageRulesRoutes(mux, eng, route)
	registerTriageDigestsAndLogRoutes(mux, eng, route)
	registerAssistantBriefingRoutes(mux, eng, route)
	registerAssistantBriefingTrackRoutes(mux, eng, route)
	registerAssistantEventTraceRoutes(mux, eng, route)
}

func registerTriageRulesRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/triage/rules", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		rules, err := eng.Store().ListTriageRules()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/rules", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var rule assistant.TriageRule
		if err := readJSONBody(w, r, &rule); err != nil {
			return err
		}
		if rule.Origin == "" {
			rule.Origin = assistant.TriageRuleOriginUser
		}
		saved, err := eng.Store().UpsertTriageRule(rule)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": saved})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/triage/rules/reorder", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := eng.Store().ReorderTriageRules(req.IDs); err != nil {
			return err
		}
		rules, err := eng.Store().ListTriageRules()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rules": rules})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/triage/rules/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var rule assistant.TriageRule
		if err := readJSONBody(w, r, &rule); err != nil {
			return err
		}
		rule.ID = r.PathValue("id")
		saved, err := eng.Store().UpsertTriageRule(rule)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": saved})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/triage/rules/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.Store().DeleteTriageRule(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/rules/simulate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			MatchExpr string `json:"match_expr"`
			Limit     int    `json:"limit"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.SimulateTriageRule(req.MatchExpr, req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/suggestions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		items, err := eng.Store().ListTriageRuleSuggestions(q.Get("status"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"suggestions": items})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/suggestions/{id}/accept", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rule, sug, err := eng.Store().AcceptTriageRuleSuggestion(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": rule, "suggestion": sug})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/suggestions/{id}/dismiss", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		sug, err := eng.Store().DismissTriageRuleSuggestion(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "suggestion": sug})
		return nil
	}))
}

func registerTriageDigestsAndLogRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/triage/run", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Mode string `json:"mode"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		st := eng.RunTriageSweep(r.Context(), time.Now(), assistant.TriageSweepOptions{
			Mode:  req.Mode,
			Force: true,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/status", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.GetTriageStatus())
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/digests", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		page, err := eng.Store().ListDigestPacketsPage(assistant.DigestListOptions{
			PacketState: q.Get("packet_state"),
			Outcome:     q.Get("outcome"),
			Category:    q.Get("category"),
			Channel:     q.Get("channel"),
			Before:      q.Get("before"),
			Limit:       queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, page)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/digests/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pkt, err := eng.Store().GetDigestPacket(r.PathValue("id"))
		if err != nil {
			return err
		}
		if pkt == nil {
			return &core.FleetError{Msg: "digest packet not found", Status: http.StatusNotFound}
		}
		pkt.SourceSignal = eng.LookupDigestSourceSignal(*pkt)
		writeJSON(w, http.StatusOK, map[string]any{"digest": pkt})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/digests/{id}/triage", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		pkt, err := eng.ForceTriageDigestPacket(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "digest": pkt})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/digests/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		trace, err := eng.GetDigestTrace(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, trace)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/digests/{id}/promote", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		brief, err := eng.PromoteDigestToBriefing(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "briefing": brief})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/prompt-preview", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.GetTriageSystemPromptPreview())
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/decisions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		items, err := eng.Store().ListRecentEventDecisions(q.Get("stage"), q.Get("outcome"), q.Get("search"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": items})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/intelligence", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		overview, err := eng.GetTriageIntelligenceOverview(queryInt(r, "window_days"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, overview)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/policy/distill", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		summary, err := eng.DistillTriagePolicy(r.Context(), "manual")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": summary})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/triage/policy/memory", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Markdown string `json:"markdown"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		summary, err := eng.SaveTriagePolicyMarkdown(req.Markdown)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": summary})
		return nil
	}))
}

func registerAssistantWorkstreamRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	upsert := func(w http.ResponseWriter, r *http.Request, keyOverride string) error {
		var ws assistant.BriefingWorkstream
		if err := readJSONBody(w, r, &ws); err != nil {
			return err
		}
		if keyOverride != "" {
			ws.Key = keyOverride
		}
		saved, err := eng.Store().UpsertWorkstream(ws)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workstream": saved})
		return nil
	}
	mux.HandleFunc("GET /v1/assistant/workstreams", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		includeArchived := r.URL.Query().Get("include_archived") == "1" || r.URL.Query().Get("include_archived") == "true"
		list, err := eng.Store().ListWorkstreams(includeArchived)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"workstreams": list})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/workstreams", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return upsert(w, r, "")
	}))
	mux.HandleFunc("PUT /v1/assistant/workstreams/{key}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return upsert(w, r, r.PathValue("key"))
	}))
	mux.HandleFunc("POST /v1/assistant/workstreams/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			SourceKey string `json:"source_key"`
			TargetKey string `json:"target_key"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ws, moved, err := eng.Store().MergeWorkstreams(req.SourceKey, req.TargetKey)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workstream": ws, "moved_count": moved})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/workstreams/{key}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		archive := r.URL.Query().Get("hard") != "1"
		if err := eng.Store().ArchiveOrDeleteWorkstream(r.PathValue("key"), archive); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil
	}))
}

func registerAssistantBriefingRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/briefing", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, board)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/briefing/{id}/digests", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		links, err := eng.Store().ListBriefingDigests(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"digests": links})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/briefing/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		trace, err := eng.GetBriefingTrace(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, trace)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/briefing/{id}/recheck", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		jobID, err := eng.RecheckBriefingNow(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job_id": jobID})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/briefing/{id}/surface", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Intent string `json:"intent"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		item, err := eng.GenerateBriefingUISurface(r.Context(), r.PathValue("id"), req.Intent)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/briefing/{id}/workstream", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			WorkstreamKey   string `json:"workstream_key"`
			WorkstreamLabel string `json:"workstream_label"`
			Pin             bool   `json:"pin"`
			RememberRule    bool   `json:"remember_rule"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		item, ws, err := eng.AssignBriefingWorkstream(r.PathValue("id"), req.WorkstreamKey, req.WorkstreamLabel, req.Pin, req.RememberRule)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item, "workstream": ws})
		return nil
	}))
	registerAssistantWorkstreamRoutes(mux, eng, route)
	mux.HandleFunc("POST /v1/assistant/briefing/clear", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Scope         string `json:"scope"`
			GroupKey      string `json:"group_key"`
			WorkstreamKey string `json:"workstream_key"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		key := req.GroupKey
		if req.Scope == "workstream" && req.WorkstreamKey != "" {
			key = req.WorkstreamKey
		}
		cleared, board, err := eng.ClearLiveBriefingBoard(req.Scope, key)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared, "board": board})
		return nil
	}))
	registerAssistantSessionAttachmentRoutes(mux, route, eng, "/v1/assistant/briefing/{id}/sessions", assistant.SessionOwnerKindBriefing, "briefing_id")
}

func decodedAssistantPathParam(r *http.Request, name string) string {
	raw := strings.TrimSpace(r.PathValue(name))
	if raw == "" {
		return ""
	}
	if unesc, err := url.PathUnescape(raw); err == nil {
		return strings.TrimSpace(unesc)
	}
	return raw
}

func registerAssistantEventTraceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/events/decisions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var ids []int64
		for part := range strings.SplitSeq(r.URL.Query().Get("raw_event_ids"), ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
		decs, err := eng.LatestEventDecisionsByRawIDs(ids)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": decs})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/events/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid event id", Status: http.StatusBadRequest}
		}
		rep, err := eng.TraceRawEvent(id)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/digest/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rep, err := eng.TraceDigest(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/approvals/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rep, err := eng.TraceApproval(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
}
