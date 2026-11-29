package server

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func recordAgentConfigPaths(fleet *core.Fleet, cfg agents.RoutingConfig) {
	if fleet.Agents == nil {
		return
	}
	for dev, dc := range cfg.Devices {
		if dc.WorkspaceDir != "" {
			_ = fleet.Agents.RecordPath(dev, dc.WorkspaceDir, "", "agent_config", false)
		}
	}
}

func recordAgentJobPath(fleet *core.Fleet, job agents.Job, bump bool) {
	if fleet.Agents == nil || job.RepoPath == "" || job.Action == "kill" || job.Action == "kill-all" || job.Action == "transcript" {
		return
	}
	_ = fleet.Agents.RecordPath(job.TargetDevice, job.RepoPath, agents.RepoNameFromPath(job.RepoPath), "spawn", bump)
}

func buildAgentJobsSummary(fleet *core.Fleet) map[string]any {
	counts, _ := fleet.Agents.JobCounts("")
	workers, _ := fleet.Agents.ListWorkers()
	onlineCount := 0
	for _, w := range workers {
		if w.Online {
			onlineCount++
		}
	}
	return map[string]any{
		"online_workers": onlineCount,
		"total_workers":  len(workers),
		"queued_jobs":    counts["queued"],
		"claimed_jobs":   counts["claimed"],
		"launched_jobs":  counts["launched"],
		"failed_jobs":    counts["failed"],
	}
}

func registerAgentJobRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAgentConfigRoutes(mux, fleet, route)
	registerAgentJobAdminRoutes(mux, fleet, route)
	registerAgentActionRoutes(mux, fleet, route)
}

func registerAgentConfigRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	var cfgMu sync.Mutex

	mux.HandleFunc("GET /v1/agents/config", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var upd agents.RoutingConfigUpdate
		if err := readJSONBody(r, &upd); err != nil {
			return err
		}
		cfgMu.Lock()
		defer cfgMu.Unlock()
		prev, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		activeDevs, err := fleet.ActiveDeviceNames()
		if err != nil {
			return err
		}
		next, err := agents.ApplyRoutingUpdate(prev, upd, activeDevs)
		if err != nil {
			return err
		}
		if err := agents.SaveRoutingConfig(fleet.AgentConfigPath, next); err != nil {
			return err
		}
		recordAgentConfigPaths(fleet, next)
		writeJSON(w, http.StatusOK, map[string]any{"config": next})
		return nil
	}))

	mux.HandleFunc("GET /v1/agents/workers", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		workers, err := fleet.Agents.ListWorkers()
		if err != nil {
			return err
		}
		counts, err := fleet.Agents.JobCounts("")
		if err != nil {
			return err
		}
		pendingCounts, err := fleet.Agents.PendingJobCounts()
		if err != nil {
			pendingCounts = map[string]int{}
		}
		agentCounts := map[string]int{}
		if sessions, lErr := fleet.Agents.ListSessions("", "", "", "", false); lErr == nil {
			for _, s := range sessions {
				if s.Device != "" {
					agentCounts[s.Device]++
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config":         cfg,
			"workers":        workers,
			"counts":         counts,
			"agent_counts":   agentCounts,
			"pending_counts": pendingCounts,
		})
		return nil
	}))
}

func registerAgentJobAdminRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/agents/jobs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		jobs, err := fleet.Agents.ListJobs(q.Get("device"), q.Get("status"), q.Get("source"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
		return nil
	}))

	mux.HandleFunc("GET /v1/agents/jobs/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		job, err := fleet.Agents.GetJob(r.PathValue("id"))
		if err != nil {
			return err
		}
		if job == nil {
			return &core.FleetError{Msg: "job not found", Status: http.StatusNotFound}
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/jobs/{id}/retry", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		job, err := fleet.Agents.RetryJob(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/jobs/{id}/cancel", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		job, err := fleet.Agents.CancelJob(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/jobs/cleanup", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			OlderThan   string `json:"older_than"`
			AllTerminal bool   `json:"all_terminal"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		var olderThan time.Duration
		if req.OlderThan != "" {
			d, err := time.ParseDuration(req.OlderThan)
			if err != nil || d < 0 {
				return &core.FleetError{Msg: "invalid older_than duration", Status: http.StatusBadRequest}
			}
			olderThan = d
		}
		prunedJobs, prunedWorkers, err := fleet.Agents.CleanupJobs(olderThan, req.AllTerminal)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"pruned_jobs": prunedJobs, "pruned_workers": prunedWorkers})
		return nil
	}))
}

func registerAgentActionRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/agents/spawn", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req core.SpawnAgentRequest
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.SpawnAgent(r.Context(), caller, req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/kill", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			SessionID string `json:"session_id"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.KillAgentContext(r.Context(), caller, req.SessionID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/kill-all", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			Harness string `json:"harness"`
			Device  string `json:"device"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.KillAllAgents(r.Context(), caller, req.Harness, req.Device)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/transcript", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req agents.TranscriptRequest
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.FetchAgentTranscript(r.Context(), caller, req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"transcript": res})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/worker/poll", route(false, handleAgentWorkerPoll(fleet)))
	mux.HandleFunc("POST /v1/agents/worker/receipt", route(false, handleAgentWorkerReceipt(fleet)))
}

func handleAgentWorkerPoll(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Timeout *float64 `json:"timeout"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		timeoutSec := optFloat(req.Timeout, 30.0)
		if timeoutSec <= 0 {
			timeoutSec = 0.2
		}
		if timeoutSec > 55.0 {
			timeoutSec = 55.0
		}
		job, err := fleet.Agents.WaitForJob(r.Context(), c.Name, time.Duration(timeoutSec*float64(time.Second)), 90*time.Second)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			return err
		}
		if job != nil {
			recordAgentJobPath(fleet, *job, false)
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job, "device": c.Name})
		return nil
	}
}

const maxWorkerReceiptBodyBytes = 2 << 20

func handleAgentWorkerReceipt(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var rec agents.JobReceipt
		if err := readJSONBodyLimit(r, &rec, maxWorkerReceiptBodyBytes); err != nil {
			return err
		}
		job, err := fleet.Agents.RecordJobReceiptContext(r.Context(), c.Name, rec)
		if err != nil {
			return err
		}
		if rec.Status == "launched" {
			recordAgentJobPath(fleet, job, true)
		}
		fleet.PublishAgentJobEvent(job, rec)
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return nil
	}
}
