package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	machineSamplerInterval   = 60 * time.Second
	machineProfileRPCTimeout = 4 * time.Second
)

func registerMachineSampleRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	startedAt time.Time,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/telemetry/machines/sample", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Device string `json:"device"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		sampled, errMap := triggerMachineSampling(r.Context(), fleet, startedAt, strings.TrimSpace(req.Device))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"sampled": sampled,
			"errors":  errMap,
		})
		return nil
	}))
}

func resolveLighthouseName(fleet *core.Fleet) string {
	if fleet != nil && fleet.Registry != nil {
		if lh, err := fleet.Registry.Lighthouse(); err == nil && lh != nil && strings.TrimSpace(lh.Name) != "" {
			return strings.TrimSpace(lh.Name)
		}
	}
	return "lighthouse"
}

func triggerMachineSampling(
	ctx context.Context,
	fleet *core.Fleet,
	startedAt time.Time,
	targetDevice string,
) (sampled []string, errMap map[string]string) {
	errMap = map[string]string{}
	if fleet == nil {
		return []string{}, errMap
	}
	lhName := resolveLighthouseName(fleet)

	var mu sync.Mutex
	var wg sync.WaitGroup

	if targetDevice == "" || targetDevice == lhName {
		wg.Go(func() {
			sCtx, cancel := context.WithTimeout(ctx, machineProfileRPCTimeout)
			defer cancel()
			sample, err := telemetry.CollectMachineSample(sCtx, telemetry.MachineCollectOpts{
				Device:     lhName,
				Collector:  "lighthouse",
				DaemonName: "fleet serve",
				StartedAt:  startedAt,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errMap[lhName] = err.Error()
				return
			}
			sample.Device = lhName
			if fleet.MachineCache != nil {
				fleet.MachineCache.Update(sample)
			}
			observability.DefaultHose(fleet.Root).RecordMachineSample(sample)
			sampled = append(sampled, lhName)
		})
	}

	if fleet.Broker != nil {
		for dev := range fleet.Broker.OnlineDevices() {
			if dev == lhName {
				continue
			}
			if targetDevice != "" && dev != targetDevice {
				continue
			}
			wg.Go(func() {
				callCtx, cancel := context.WithTimeout(ctx, machineProfileRPCTimeout)
				defer cancel()
				var sample telemetry.MachineSample
				if err := fleet.Broker.Call(callCtx, dev, agents.RPCNodeProfile, nil, &sample); err != nil {
					mu.Lock()
					errMap[dev] = err.Error()
					mu.Unlock()
					return
				}
				sample.Device = dev
				if fleet.MachineCache != nil {
					fleet.MachineCache.Update(sample)
				}
				observability.DefaultHose(fleet.Root).RecordMachineSample(sample)
				mu.Lock()
				sampled = append(sampled, dev)
				mu.Unlock()
			})
		}
	}

	wg.Wait()
	slices.Sort(sampled)
	if sampled == nil {
		sampled = []string{}
	}
	return sampled, errMap
}

func startMachineSampler(ctx context.Context, wg *sync.WaitGroup, fleet *core.Fleet, bridge *AssistantBridge) {
	startedAt := time.Now().UTC()
	wg.Go(func() {
		runMachineSampler(ctx, fleet, bridge, startedAt)
	})
}

func runMachineSampler(ctx context.Context, fleet *core.Fleet, bridge *AssistantBridge, startedAt time.Time) {
	if fleet == nil {
		return
	}
	if _, ok := plugins.ResolveObservabilityEndpoints(fleet.Root); ok {
		sampleLighthouseOnce(ctx, fleet, startedAt)
		sampleOpsHealthOnce(ctx, fleet, bridge)
	}

	ticker := time.NewTicker(machineSamplerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, ok := plugins.ResolveObservabilityEndpoints(fleet.Root); ok {
				sampleLighthouseOnce(ctx, fleet, startedAt)
				sampleOpsHealthOnce(ctx, fleet, bridge)
			}
		}
	}
}

func sampleLighthouseOnce(ctx context.Context, fleet *core.Fleet, startedAt time.Time) {
	lhName := resolveLighthouseName(fleet)
	sCtx, cancel := context.WithTimeout(ctx, machineProfileRPCTimeout)
	defer cancel()
	sample, err := telemetry.CollectMachineSample(sCtx, telemetry.MachineCollectOpts{
		Device:     lhName,
		Collector:  "lighthouse",
		DaemonName: "fleet serve",
		StartedAt:  startedAt,
	})
	if err != nil {
		return
	}
	sample.Device = lhName
	if fleet.MachineCache != nil {
		fleet.MachineCache.Update(sample)
	}
	observability.DefaultHose(fleet.Root).RecordMachineSample(sample)
}

func sampleOpsHealthOnce(ctx context.Context, fleet *core.Fleet, bridge *AssistantBridge) {
	if fleet == nil {
		return
	}
	var ops observability.OpsHealthSample
	if bridge != nil {
		sCtx, cancel := context.WithTimeout(ctx, machineProfileRPCTimeout)
		summary, err := bridge.Summary(sCtx)
		cancel()
		if err != nil {
			ops.AssistantError = err.Error()
		} else if summary != nil {
			ops.AssistantReachable = true
			ops.AssistantActiveRuns = summaryInt(summary, "active_runs")
			ops.DailySpendUSD = summaryFloat(summary, "daily_spend_usd")
			ops.DailySoftCapUSD = summaryFloat(summary, "daily_soft_cap_usd")
			ops.LocalLLMEnabled, _ = summary["local_llm_enabled"].(bool)
		}
	}
	if vlSpend := queryVLTodaySpend(ctx, fleet); vlSpend > ops.DailySpendUSD {
		ops.DailySpendUSD = vlSpend
	}
	if fleet.Reflector != nil {
		st := fleet.Reflector.Status(ctx)
		ops.CuratorEnabled = st.Enabled
		ops.CuratorConfigured = st.Configured
		ops.CuratorModel = st.Model
		ops.CuratorPendingJobs = st.PendingJobs
		ops.CuratorFailedJobs = st.FailedJobs
		ops.CuratorLastError = st.LastError
	}
	if fleet.Embedder != nil {
		st := fleet.Embedder.Status()
		ops.EmbedderEnabled = st.Enabled
		ops.EmbedderModel = st.Model
		ops.EmbedderEmbedded = st.EmbeddedCount
		ops.EmbedderPending = st.PendingCount
		ops.EmbedderTotal = st.TotalCount
		ops.EmbedderLastError = st.LastError
	}
	if fleet.Agents != nil {
		var onlineMap map[string]bool
		if fleet.Broker != nil {
			onlineMap = fleet.Broker.OnlineDevices()
		}
		if nodes, err := fleet.Agents.ListNodes(onlineMap); err == nil {
			kindByDev := map[string]string{}
			if fleet.Registry != nil {
				if devs, dErr := fleet.List(); dErr == nil {
					for _, d := range devs {
						kindByDev[d.Name] = d.Kind
					}
				}
			}
			ops.NodesTotal = len(nodes)
			ops.Devices = make([]observability.DeviceOnlineSample, 0, len(nodes))
			for _, n := range nodes {
				if n.Online {
					ops.NodesOnline++
				}
				ops.Devices = append(ops.Devices, observability.DeviceOnlineSample{
					Device: n.Device,
					Kind:   kindByDev[n.Device],
					Online: n.Online,
				})
			}
		}
		if sessions, err := fleet.Agents.ListSessions("", "", "", "", false); err == nil {
			for _, s := range sessions {
				if !s.Live {
					continue
				}
				ops.AgentsLive++
				if s.State == "waiting_permission" || s.State == "waiting_question" {
					ops.AgentsWaiting++
				}
			}
		}
	}
	observability.DefaultHose(fleet.Root).RecordOpsHealth(ops)
}

func summaryInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func summaryFloat(m map[string]any, key string) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}
