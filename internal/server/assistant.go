package server

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func buildAssistantSummary(eng *assistant.Engine) map[string]any {
	if eng == nil {
		return map[string]any{"enabled": false, "configured": false}
	}
	view := eng.ConfigView()
	sc := eng.Store().Summary()
	skillsCount := 0
	if v, err := eng.Vault(); err == nil {
		if list, lErr := v.ListSkills(); lErr == nil {
			skillsCount = len(list)
		}
	}
	todayStart := time.Now().UTC().Format("2006-01-02") + "T00:00:00+00:00"
	bCounts := eng.GetLiveBriefingCounts(time.Now().UTC())
	return map[string]any{
		"enabled":               view.Enabled,
		"configured":            view.Configured,
		"default_model":         view.Models.DefaultChat,
		"routing_mode":          view.Routing.Mode,
		"zdr":                   view.ZDR,
		"auto_approve":          view.AutoApprove,
		"channels":              sc.Channels,
		"pending_approvals":     sc.PendingApprovals,
		"needs_user_topics":     sc.NeedsUserTopics,
		"unread_digest":         sc.UnreadDigest,
		"briefing_count":        bCounts.Total,
		"briefing_action_count": bCounts.Action,
		"attention_count":       eng.AttentionBadgeCount(),
		"channel_attention":     sc.ChannelAttention,
		"enabled_timers":        sc.EnabledTimers,
		"active_schedules":      eng.ActiveScheduleCount(),
		"skills":                skillsCount,
		"sandbox_enabled":       view.Sandbox.Enabled,
		"host_access_enabled":   view.HostAccess.Enabled,
		"host_exec_enabled":     view.HostAccess.Enabled && view.HostAccess.AllowExec,
		"daily_spend_usd":       eng.Store().DailySpendUSD(todayStart),
		"daily_soft_cap_usd":    view.Routing.DailySoftCapUSD,
		"active_runs":           len(eng.ActiveRuns()),
		"local_llm_enabled":     view.LocalLLM.Enabled,
	}
}

func registerAssistantRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if eng == nil {
		return
	}
	registerAssistantAdminRoutes(mux, eng, route)
	registerAssistantVoiceRoutes(mux, eng, route)
	registerAssistantWidgetRoutes(mux, eng, route)
	registerAssistantChatRoutes(mux, eng, route)
	registerAssistantSkillRoutes(mux, eng, route)
	registerAssistantVaultRoutes(mux, eng, route)
	registerAssistantSandboxRoutes(mux, eng, route)
	registerAssistantMCPRoutes(mux, eng, route)
	registerAssistantComposerRoutes(mux, eng, route)
	registerAssistantRuntimeV2Routes(mux, eng, route)
}

func registerAssistantAdminRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/status", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.Status())
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/config", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"config": eng.ConfigView()})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			assistant.Config
			ClearAPIKey bool  `json:"clear_api_key"`
			Test        *bool `json:"test"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		view, err := eng.UpdateConfig(req.Config, req.ClearAPIKey)
		if err != nil {
			return err
		}
		if req.Test != nil && *req.Test {
			if tErr := eng.TestConnection(r.Context()); tErr != nil {
				return &core.FleetError{Msg: "saved config but connection test failed: " + tErr.Error(), Status: http.StatusBadRequest}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": view})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.TestConnection(r.Context()); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/doctor", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.Doctor(r.Context()))
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/discord/sync", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.SyncDiscordChannels(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sync": res})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/op-token", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng.UserSpaceMode() {
			return &core.FleetError{Msg: "manage 1Password token on owner daemon", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Token string `json:"token"`
			Clear bool   `json:"clear"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		tok := strings.TrimSpace(req.Token)
		if req.Clear {
			tok = ""
		} else if tok == "" {
			return &core.FleetError{Msg: "token or clear=true is required", Status: http.StatusBadRequest}
		}
		if err := eng.SaveOPServiceAccountToken(tok); err != nil {
			return err
		}
		opCheck := eng.CheckOP(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"ok": opCheck.Status == "ok", "check": opCheck})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/location", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.ResolveUserLocation(nil))
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/location", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req assistant.UserLocation
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Device == "" && caller != nil {
			req.Device = caller.Name
		}
		req.Source = cmp.Or(strings.TrimSpace(req.Source), "api")
		res, err := eng.SetUserLocation(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/location", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		res, err := eng.ClearUserLocation()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))
}

func registerAssistantVoiceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/tts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.TTSRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		return eng.StreamSpeech(r.Context(), req, w, func(ct, prov string) {
			w.Header().Set("Content-Type", cmp.Or(ct, "audio/mpeg"))
			w.Header().Set("X-Fleet-TTS-Provider", prov)
			w.WriteHeader(http.StatusOK)
		})
	}))
	mux.HandleFunc("GET /v1/assistant/speech-hints", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"vocabulary": eng.SpeechHints()})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/speech-hints", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Add []string `json:"add"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		vocab, err := eng.AddSpeechVocabulary(req.Add)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vocabulary": vocab})
		return nil
	}))
}
