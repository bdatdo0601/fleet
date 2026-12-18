package server

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type correlationRuleRequest struct {
	ID           string `json:"id"`
	Position     int    `json:"position"`
	Name         string `json:"name"`
	Enabled      *bool  `json:"enabled"`
	Origin       string `json:"origin"`
	MatchExpr    string `json:"match_expr"`
	Action       string `json:"action"`
	KeyPrefix    string `json:"key_prefix"`
	ExtractRegex string `json:"extract_regex"`
	TargetKind   string `json:"target_kind"`
	Reason       string `json:"reason"`
}

func (r correlationRuleRequest) toRule(defaultEnabled bool) assistant.CorrelationRule {
	enabled := defaultEnabled
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	return assistant.CorrelationRule{
		ID:           strings.TrimSpace(r.ID),
		Position:     r.Position,
		Name:         r.Name,
		Enabled:      enabled,
		Origin:       r.Origin,
		MatchExpr:    r.MatchExpr,
		Action:       r.Action,
		KeyPrefix:    r.KeyPrefix,
		ExtractRegex: r.ExtractRegex,
		TargetKind:   r.TargetKind,
		Reason:       r.Reason,
	}
}

func registerAssistantBriefingTrackRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerBriefingTrackActionRoutes(mux, eng, route)
	registerCorrelationRuleAndFeedbackRoutes(mux, eng, route)
}

func registerBriefingTrackActionRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/briefing/{id}/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			SourceID string `json:"source_id"`
			TargetID string `json:"target_id"`
			Reason   string `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		targetID := strings.TrimSpace(cmp.Or(req.TargetID, id))
		sourceID := strings.TrimSpace(req.SourceID)
		if sourceID == "" && strings.TrimSpace(req.TargetID) != "" {
			sourceID = id
		}
		res, err := eng.MergeBriefingsAction(r.Context(), targetID, sourceID, req.Reason)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/assistant/briefing/{id}/tracks/{trackId}/split", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Reason string `json:"reason"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.SplitBriefingTrackAction(r.Context(), r.PathValue("id"), r.PathValue("trackId"), req.Reason)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/assistant/briefing/{id}/suggestions/{sugId}/accept", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.AcceptBriefingLinkSuggestionAction(r.Context(), r.PathValue("id"), r.PathValue("sugId"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/assistant/briefing/{id}/suggestions/{sugId}/dismiss", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.DismissBriefingLinkSuggestionAction(r.Context(), r.PathValue("id"), r.PathValue("sugId"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}

func registerCorrelationRuleAndFeedbackRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/triage/correlation-rules", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		rules, err := eng.Store().ListCorrelationRules()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
		return nil
	}))

	mux.HandleFunc("POST /v1/assistant/triage/correlation-rules", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req correlationRuleRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		saved, err := eng.Store().UpsertCorrelationRule(req.toRule(true))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": saved})
		return nil
	}))

	mux.HandleFunc("PUT /v1/assistant/triage/correlation-rules/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ruleID := strings.TrimSpace(r.PathValue("id"))
		if ruleID == "" {
			return &core.FleetError{Msg: "correlation rule id is required", Status: http.StatusBadRequest}
		}
		var req correlationRuleRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		defaultEnabled := true
		if req.Enabled == nil {
			if existing, _ := eng.Store().GetCorrelationRule(ruleID); existing != nil {
				defaultEnabled = existing.Enabled
			}
		}
		rule := req.toRule(defaultEnabled)
		rule.ID = ruleID
		saved, err := eng.Store().UpsertCorrelationRule(rule)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": saved})
		return nil
	}))

	mux.HandleFunc("DELETE /v1/assistant/triage/correlation-rules/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.Store().DeleteCorrelationRule(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))

	mux.HandleFunc("POST /v1/assistant/triage/correlation-rules/simulate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Rule         *correlationRuleRequest `json:"rule"`
			Name         string                  `json:"name"`
			MatchExpr    string                  `json:"match_expr"`
			Action       string                  `json:"action"`
			KeyPrefix    string                  `json:"key_prefix"`
			ExtractRegex string                  `json:"extract_regex"`
			TargetKind   string                  `json:"target_kind"`
			Enabled      *bool                   `json:"enabled"`
			Limit        int                     `json:"limit"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		var rule assistant.CorrelationRule
		if req.Rule != nil {
			rule = req.Rule.toRule(true)
		} else {
			flat := correlationRuleRequest{
				Name:         req.Name,
				MatchExpr:    req.MatchExpr,
				Action:       req.Action,
				KeyPrefix:    req.KeyPrefix,
				ExtractRegex: req.ExtractRegex,
				TargetKind:   req.TargetKind,
				Enabled:      req.Enabled,
			}
			rule = flat.toRule(true)
		}
		res, err := eng.SimulateCorrelationRule(rule, req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("GET /v1/assistant/triage/grouping/feedback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		summary, err := eng.Store().BuildGroupingCalibrationSummary(queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, summary)
		return nil
	}))
}
