package server

import (
	"cmp"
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
	machineSamplerInterval    = 60 * time.Second
	machineFreshnessThreshold = 45 * time.Second
	machineProfileRPCTimeout  = 4 * time.Second
)

func registerMachineTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	startedAt time.Time,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/machines", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		now := time.Now().UTC()
		winLabel, winDur, _ := telemetry.ParseMachineWindow(q.Get("window"))
		sinceISO := now.Add(-winDur).Format(time.RFC3339)

		devices := buildMachineDeviceSpecs(fleet)
		var latest map[string]telemetry.MachineSample
		var points []telemetry.MachineSamplePoint
		if fleet != nil && fleet.Agents != nil {
			if l, err := fleet.Agents.ListLatestMachineSamples(); err == nil {
				latest = l
			}
			if pts, err := fleet.Agents.ListMachineSamplePoints("", sinceISO, 25000); err == nil {
				points = pts
			}
		}

		dash := telemetry.BuildMachineDashboard(telemetry.MachineDashboardInput{
			Window:         winLabel,
			Now:            now,
			SelectedDevice: q.Get("device"),
			Devices:        devices,
			Latest:         latest,
			Points:         points,
		})
		writeJSON(w, http.StatusOK, dash)
		return nil
	}))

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

func buildMachineDeviceSpecs(fleet *core.Fleet) []telemetry.MachineDeviceSpec {
	if fleet == nil {
		return nil
	}
	var onlineMap map[string]bool
	if fleet.Broker != nil {
		onlineMap = fleet.Broker.OnlineDevices()
	}
	devs, err := fleet.List()
	if err != nil {
		return nil
	}
	out := make([]telemetry.MachineDeviceSpec, 0, len(devs))
	for _, d := range devs {
		if d.Kind == "mobile" || (d.RevokedAt != nil && *d.RevokedAt != "") {
			continue
		}
		online := d.Kind == "lighthouse" || onlineMap[d.Name]
		out = append(out, telemetry.MachineDeviceSpec{
			Name:   d.Name,
			Kind:   cmp.Or(d.Kind, "mac"),
			Online: online,
		})
	}
	return out
}

func triggerMachineSampling(
	ctx context.Context,
	fleet *core.Fleet,
	startedAt time.Time,
	targetDevice string,
) (sampled []string, errMap map[string]string) {
	errMap = map[string]string{}
	if fleet == nil || fleet.Agents == nil {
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
			if rErr := fleet.Agents.RecordMachineSample(sample); rErr != nil {
				errMap[lhName] = rErr.Error()
				return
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
				if rErr := fleet.Agents.RecordMachineSample(sample); rErr != nil {
					mu.Lock()
					errMap[dev] = rErr.Error()
					mu.Unlock()
					return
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

func startMachineSampler(ctx context.Context, wg *sync.WaitGroup, fleet *core.Fleet) {
	startedAt := time.Now().UTC()
	wg.Go(func() {
		runMachineSampler(ctx, fleet, startedAt)
	})
}

func runMachineSampler(ctx context.Context, fleet *core.Fleet, startedAt time.Time) {
	if fleet == nil || fleet.Agents == nil {
		return
	}
	if _, ok := plugins.ResolveObservabilityEndpoints(fleet.Root); ok {
		sampleLighthouseOnce(ctx, fleet, startedAt, false)
	}

	ticker := time.NewTicker(machineSamplerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, ok := plugins.ResolveObservabilityEndpoints(fleet.Root); ok {
				sampleLighthouseOnce(ctx, fleet, startedAt, true)
			}
		}
	}
}

func sampleLighthouseOnce(ctx context.Context, fleet *core.Fleet, startedAt time.Time, respectFreshness bool) {
	lhName := resolveLighthouseName(fleet)
	if respectFreshness {
		if ts, ok := fleet.Agents.LatestMachineSampleTime(lhName); ok && time.Since(ts) < machineFreshnessThreshold {
			return
		}
	}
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
	_ = fleet.Agents.RecordMachineSample(sample)
	observability.DefaultHose(fleet.Root).RecordMachineSample(sample)
}
