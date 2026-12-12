package agents

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const defaultMachineSampleLimit = 25000

// RecordMachineSample persists a machine profiling snapshot as both the latest full report and a compact time-series row.
func (h *Hub) RecordMachineSample(sample telemetry.MachineSample) error {
	dev := strings.TrimSpace(sample.Device)
	if dev == "" {
		return newAgentErr("machine sample device is required", 400)
	}
	sample.Device = dev
	sampledAt := strings.TrimSpace(sample.SampledAt)
	if ts, err := time.Parse(time.RFC3339, sampledAt); err == nil {
		sampledAt = ts.UTC().Format(time.RFC3339)
	} else {
		sampledAt = time.Now().UTC().Format(time.RFC3339)
	}
	sample.SampledAt = sampledAt
	if sample.FleetProcesses == nil {
		sample.FleetProcesses = []telemetry.FleetProcessInfo{}
	}
	if sample.TopHostProcesses == nil {
		sample.TopHostProcesses = []telemetry.HostProcessInfo{}
	}

	payloadBytes, err := json.Marshal(sample)
	if err != nil {
		return err
	}

	var goGoroutines int
	var goHeapBytes uint64
	if sample.GoRuntime != nil {
		goGoroutines = sample.GoRuntime.Goroutines
		goHeapBytes = sample.GoRuntime.HeapAllocBytes
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}

	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
		INSERT INTO machine_latest (device, sampled_at, payload_json)
		VALUES (?, ?, ?)
		ON CONFLICT(device) DO UPDATE SET
			sampled_at = excluded.sampled_at,
			payload_json = excluded.payload_json
	`, dev, sampledAt, string(payloadBytes)); err != nil {
		return err
	}

	if _, err := tx.Exec(`
		INSERT INTO machine_samples (
			device, sampled_at, host_cpu_pct, load_1, mem_used_pct, disk_used_pct,
			fleet_cpu_pct, fleet_cpu_host_pct, fleet_rss_bytes, fleet_mem_pct,
			fleet_binary_count, fleet_process_count, browser_cpu_pct, browser_rss_bytes,
			browser_process_count, orphan_count, go_goroutines, go_heap_bytes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		dev, sampledAt, sample.HostCPUPct, sample.Load1, sample.MemUsedPct, sample.DiskUsedPct,
		sample.FleetCPUPct, sample.FleetCPUHostPct, sample.FleetRSSBytes, sample.FleetMemPct,
		sample.FleetBinaryCount, sample.FleetProcessCount, sample.BrowserCPUPct, sample.BrowserRSSBytes,
		sample.BrowserProcessCount, sample.OrphanCount, goGoroutines, int64(goHeapBytes),
	); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	_ = h.pruneLocked(false)
	return nil
}

// ListLatestMachineSamples returns the most recent full machine profiling sample per device.
func (h *Hub) ListLatestMachineSamples() (map[string]telemetry.MachineSample, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}

	rows, err := h.db.Query("SELECT device, payload_json FROM machine_latest")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := map[string]telemetry.MachineSample{}
	for rows.Next() {
		var dev, raw string
		if sErr := rows.Scan(&dev, &raw); sErr != nil {
			return nil, sErr
		}
		var sample telemetry.MachineSample
		if uErr := json.Unmarshal([]byte(raw), &sample); uErr != nil {
			continue
		}
		if sample.FleetProcesses == nil {
			sample.FleetProcesses = []telemetry.FleetProcessInfo{}
		}
		if sample.TopHostProcesses == nil {
			sample.TopHostProcesses = []telemetry.HostProcessInfo{}
		}
		out[dev] = sample
	}
	return out, rows.Err()
}

// LatestMachineSampleTime returns the timestamp of the latest recorded sample for device, if any.
func (h *Hub) LatestMachineSampleTime(device string) (time.Time, bool) {
	dev := strings.TrimSpace(device)
	if dev == "" {
		return time.Time{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return time.Time{}, false
	}
	var raw string
	err := h.db.QueryRow("SELECT sampled_at FROM machine_latest WHERE device = ?", dev).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		return time.Time{}, false
	}
	ts, pErr := time.Parse(time.RFC3339, raw)
	if pErr != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

// ListMachineSamplePoints returns compact time-series rows since sinceISO (ordered ascending by sampled_at).
func (h *Hub) ListMachineSamplePoints(device, sinceISO string, limit int) ([]telemetry.MachineSamplePoint, error) {
	if limit <= 0 {
		limit = defaultMachineSampleLimit
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}

	dev := strings.TrimSpace(device)
	var rows *sql.Rows
	var err error
	const cols = `device, sampled_at, host_cpu_pct, load_1, mem_used_pct, disk_used_pct,
		fleet_cpu_pct, fleet_cpu_host_pct, fleet_rss_bytes, fleet_mem_pct,
		fleet_binary_count, fleet_process_count, browser_cpu_pct, browser_rss_bytes,
		browser_process_count, orphan_count, go_goroutines, go_heap_bytes`
	if dev != "" {
		rows, err = h.db.Query(
			"SELECT "+cols+" FROM machine_samples WHERE device = ? AND sampled_at >= ? ORDER BY sampled_at ASC LIMIT ?",
			dev, sinceISO, limit,
		)
	} else {
		rows, err = h.db.Query(
			"SELECT "+cols+" FROM machine_samples WHERE sampled_at >= ? ORDER BY sampled_at ASC LIMIT ?",
			sinceISO, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []telemetry.MachineSamplePoint
	for rows.Next() {
		var pt telemetry.MachineSamplePoint
		var heapSigned int64
		if sErr := rows.Scan(
			&pt.Device, &pt.SampledAt, &pt.HostCPUPct, &pt.Load1, &pt.MemUsedPct, &pt.DiskUsedPct,
			&pt.FleetCPUPct, &pt.FleetCPUHostPct, &pt.FleetRSSBytes, &pt.FleetMemPct,
			&pt.FleetBinaryCount, &pt.FleetProcessCount, &pt.BrowserCPUPct, &pt.BrowserRSSBytes,
			&pt.BrowserProcessCount, &pt.OrphanCount, &pt.GoGoroutines, &heapSigned,
		); sErr != nil {
			return nil, sErr
		}
		if heapSigned > 0 {
			pt.GoHeapBytes = uint64(heapSigned)
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}
