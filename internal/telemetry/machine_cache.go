package telemetry

import (
	"slices"
	"strings"
	"sync"
)

// MachineSnapshotCache holds the latest full MachineSample per device in memory.
type MachineSnapshotCache struct {
	mu      sync.RWMutex
	samples map[string]MachineSample
}

// NewMachineSnapshotCache constructs an empty MachineSnapshotCache.
func NewMachineSnapshotCache() *MachineSnapshotCache {
	return &MachineSnapshotCache{
		samples: make(map[string]MachineSample),
	}
}

// Update stores a copy of sample keyed by its normalized device name.
func (c *MachineSnapshotCache) Update(sample MachineSample) {
	if c == nil {
		return
	}
	dev := strings.TrimSpace(sample.Device)
	if dev == "" {
		return
	}
	sample.Device = dev
	sample.FleetProcesses = slices.Clone(sample.FleetProcesses)
	sample.TopHostProcesses = slices.Clone(sample.TopHostProcesses)
	if sample.GoRuntime != nil {
		rt := *sample.GoRuntime
		sample.GoRuntime = &rt
	}
	c.mu.Lock()
	c.samples[dev] = sample
	c.mu.Unlock()
}

// Snapshot returns a shallow-cloned map of the latest MachineSample per device.
func (c *MachineSnapshotCache) Snapshot() map[string]MachineSample {
	if c == nil {
		return map[string]MachineSample{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]MachineSample, len(c.samples))
	for k, v := range c.samples {
		v.FleetProcesses = slices.Clone(v.FleetProcesses)
		v.TopHostProcesses = slices.Clone(v.TopHostProcesses)
		if v.GoRuntime != nil {
			rt := *v.GoRuntime
			v.GoRuntime = &rt
		}
		out[k] = v
	}
	return out
}
