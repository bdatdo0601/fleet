package agents

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const maxHealthIssues = 32

func normalizeHealthIssues(raw []HealthIssue) []HealthIssue {
	out := make([]HealthIssue, 0, min(len(raw), maxHealthIssues))
	for _, it := range raw {
		code := strings.TrimSpace(it.Code)
		if code == "" {
			continue
		}
		sev := strings.ToLower(strings.TrimSpace(it.Severity))
		if sev != "error" {
			sev = "warn"
		}
		out = append(out, HealthIssue{
			Code:         TruncateRunes(code, 64),
			Severity:     sev,
			Feature:      TruncateRunes(cmp.Or(strings.TrimSpace(it.Feature), "system"), 64),
			Summary:      TruncateRunes(strings.TrimSpace(it.Summary), 240),
			AutoRepaired: it.AutoRepaired,
		})
		if len(out) >= maxHealthIssues {
			break
		}
	}
	slices.SortStableFunc(out, func(a, b HealthIssue) int {
		return cmp.Compare(a.Code, b.Code)
	})
	return out
}

func scanDeviceHealthRow(scanner interface{ Scan(...any) error }) (DeviceHealthReport, error) {
	var rep DeviceHealthReport
	var issuesRaw string
	if err := scanner.Scan(&rep.Device, &rep.Status, &issuesRaw, &rep.CheckedAt); err != nil {
		return DeviceHealthReport{}, err
	}
	rep.Issues = []HealthIssue{}
	if strings.TrimSpace(issuesRaw) != "" {
		_ = json.Unmarshal([]byte(issuesRaw), &rep.Issues)
		if rep.Issues == nil {
			rep.Issues = []HealthIssue{}
		}
	}
	return rep, nil
}

// UpsertDeviceHealth persists a device's unrepaired health status and notifies subscribers with full issue details.
func (h *Hub) UpsertDeviceHealth(report DeviceHealthReport) (DeviceHealthReport, error) {
	dev := strings.TrimSpace(report.Device)
	if dev == "" {
		return DeviceHealthReport{}, newAgentErr("device name is required", 400)
	}
	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return DeviceHealthReport{}, err
	}
	prevPtr, err := h.getDeviceHealthLocked(dev)
	if err != nil {
		h.mu.Unlock()
		return DeviceHealthReport{}, err
	}
	persisted, full, cb, err := h.upsertDeviceHealthLocked(dev, report, prevPtr)
	h.mu.Unlock()
	if err != nil {
		return DeviceHealthReport{}, err
	}
	if cb != nil {
		cb(prevPtr, full)
	}
	return persisted, nil
}

// ClearDeviceHealthIssues removes matching issue codes from device's persisted health report and notifies subscribers on change.
func (h *Hub) ClearDeviceHealthIssues(device string, codes ...string) (DeviceHealthReport, bool, error) {
	dev := strings.TrimSpace(device)
	if dev == "" || len(codes) == 0 {
		return DeviceHealthReport{}, false, nil
	}
	drop := make(map[string]bool, len(codes))
	for _, c := range codes {
		if clean := strings.TrimSpace(c); clean != "" {
			drop[clean] = true
		}
	}
	if len(drop) == 0 {
		return DeviceHealthReport{}, false, nil
	}

	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return DeviceHealthReport{}, false, err
	}
	prevPtr, err := h.getDeviceHealthLocked(dev)
	if err != nil || prevPtr == nil || len(prevPtr.Issues) == 0 {
		h.mu.Unlock()
		return DeviceHealthReport{}, false, err
	}
	remaining := make([]HealthIssue, 0, len(prevPtr.Issues))
	removed := false
	for _, it := range prevPtr.Issues {
		if drop[strings.TrimSpace(it.Code)] {
			removed = true
			continue
		}
		remaining = append(remaining, it)
	}
	if !removed {
		cur := *prevPtr
		h.mu.Unlock()
		return cur, false, nil
	}
	persisted, full, cb, err := h.upsertDeviceHealthLocked(dev, DeviceHealthReport{
		Device:    dev,
		Issues:    remaining,
		CheckedAt: registry.NowISO(),
	}, prevPtr)
	h.mu.Unlock()
	if err != nil {
		return DeviceHealthReport{}, false, err
	}
	if cb != nil {
		cb(prevPtr, full)
	}
	return persisted, true, nil
}

func (h *Hub) getDeviceHealthLocked(dev string) (*DeviceHealthReport, error) {
	row := h.db.QueryRow(
		"SELECT device, status, issues_json, checked_at FROM device_health WHERE device = ?",
		dev,
	)
	prev, err := scanDeviceHealthRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &prev, nil
}

func (h *Hub) upsertDeviceHealthLocked(dev string, report DeviceHealthReport, prevPtr *DeviceHealthReport) (persisted, full DeviceHealthReport, cb func(*DeviceHealthReport, DeviceHealthReport), err error) {
	_ = prevPtr
	checkedAt := cmp.Or(strings.TrimSpace(report.CheckedAt), registry.NowISO())
	allIssues := normalizeHealthIssues(report.Issues)
	persistedIssues := make([]HealthIssue, 0, len(allIssues))
	for _, it := range allIssues {
		if !it.AutoRepaired {
			persistedIssues = append(persistedIssues, it)
		}
	}
	status := "ok"
	if len(persistedIssues) > 0 {
		status = "degraded"
	}
	persisted = DeviceHealthReport{
		Device:    dev,
		Status:    status,
		Issues:    persistedIssues,
		CheckedAt: checkedAt,
	}
	issuesBytes, err := json.Marshal(persistedIssues)
	if err != nil {
		return DeviceHealthReport{}, DeviceHealthReport{}, nil, err
	}
	_, err = h.db.Exec(`
		INSERT INTO device_health (device, status, issues_json, checked_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(device) DO UPDATE SET
			status = excluded.status,
			issues_json = excluded.issues_json,
			checked_at = excluded.checked_at
	`, persisted.Device, persisted.Status, string(issuesBytes), persisted.CheckedAt)
	if err != nil {
		return DeviceHealthReport{}, DeviceHealthReport{}, nil, err
	}
	full = DeviceHealthReport{
		Device:    dev,
		Status:    status,
		Issues:    allIssues,
		CheckedAt: checkedAt,
	}
	return persisted, full, h.onHealth, nil
}

// GetDeviceHealth returns the latest persisted health report for device, or nil if none exists.
func (h *Hub) GetDeviceHealth(device string) (*DeviceHealthReport, error) {
	dev := strings.TrimSpace(device)
	if dev == "" {
		return nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	row := h.db.QueryRow(
		"SELECT device, status, issues_json, checked_at FROM device_health WHERE device = ?",
		dev,
	)
	rep, err := scanDeviceHealthRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rep, nil
}

// ListDeviceHealth returns all persisted device health reports ordered by device name.
func (h *Hub) ListDeviceHealth() ([]DeviceHealthReport, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query("SELECT device, status, issues_json, checked_at FROM device_health ORDER BY device ASC")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DeviceHealthReport{}
	for rows.Next() {
		rep, sErr := scanDeviceHealthRow(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, rep)
	}
	return out, rows.Err()
}
