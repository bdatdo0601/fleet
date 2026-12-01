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
	persisted := DeviceHealthReport{
		Device:    dev,
		Status:    status,
		Issues:    persistedIssues,
		CheckedAt: checkedAt,
	}
	issuesBytes, err := json.Marshal(persistedIssues)
	if err != nil {
		return DeviceHealthReport{}, err
	}

	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return DeviceHealthReport{}, err
	}
	var prevPtr *DeviceHealthReport
	row := h.db.QueryRow(
		"SELECT device, status, issues_json, checked_at FROM device_health WHERE device = ?",
		dev,
	)
	if prev, pErr := scanDeviceHealthRow(row); pErr == nil {
		prevPtr = &prev
	} else if !errors.Is(pErr, sql.ErrNoRows) {
		h.mu.Unlock()
		return DeviceHealthReport{}, pErr
	}

	_, err = h.db.Exec(`
		INSERT INTO device_health (device, status, issues_json, checked_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(device) DO UPDATE SET
			status = excluded.status,
			issues_json = excluded.issues_json,
			checked_at = excluded.checked_at
	`, persisted.Device, persisted.Status, string(issuesBytes), persisted.CheckedAt)
	cb := h.onHealth
	h.mu.Unlock()
	if err != nil {
		return DeviceHealthReport{}, err
	}
	if cb != nil {
		full := DeviceHealthReport{
			Device:    dev,
			Status:    status,
			Issues:    allIssues,
			CheckedAt: checkedAt,
		}
		cb(prevPtr, full)
	}
	return persisted, nil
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
