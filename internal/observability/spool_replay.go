package observability

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// HoseDeliveryStatus describes recent live push health and background spool replay progress.
type HoseDeliveryStatus struct {
	LastPushOK          bool   `json:"last_push_ok"`
	LastPushAt          string `json:"last_push_at,omitempty"`
	LastPushStatus      int    `json:"last_push_status,omitempty"`
	LastPushError       string `json:"last_push_error,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	Replaying           bool   `json:"replaying,omitempty"`
	ReplayedRecords     int64  `json:"replayed_records,omitempty"`
}

const (
	spoolReplayCooldown  = 15 * time.Second
	spoolReplayBatchSize = 256
	spoolDrainingSuffix  = ".draining"
	staleDrainingMaxAge  = time.Hour
)

// DeliveryStatus returns a snapshot of the hose's most recent plugin push result and replay state.
func (h *Hose) DeliveryStatus() HoseDeliveryStatus {
	if h == nil || h.noop {
		return HoseDeliveryStatus{}
	}
	h.deliveryMu.Lock()
	defer h.deliveryMu.Unlock()
	out := HoseDeliveryStatus{
		LastPushOK:          h.lastPushOK,
		LastPushStatus:      h.lastPushStatus,
		LastPushError:       h.lastPushError,
		ConsecutiveFailures: h.consecutiveFailures,
		Replaying:           h.replaying,
		ReplayedRecords:     h.replayedRecords,
	}
	if !h.lastPushAt.IsZero() {
		out.LastPushAt = h.lastPushAt.UTC().Format(time.RFC3339)
	}
	return out
}

func (h *Hose) recordPushResult(res httpPostResult) {
	now := h.nowFn().UTC()
	h.deliveryMu.Lock()
	h.lastPushAt = now
	h.lastPushStatus = res.statusCode
	if res.ok {
		h.lastPushOK = true
		h.lastPushError = ""
		h.consecutiveFailures = 0
	} else {
		h.lastPushOK = false
		if res.errText != "" {
			h.lastPushError = res.errText
		} else if res.statusCode > 0 {
			h.lastPushError = fmt.Sprintf("HTTP %d", res.statusCode)
		}
		h.consecutiveFailures++
	}
	h.deliveryMu.Unlock()
}

// TriggerSpoolReplay asynchronously replays buffered spool files to the installed observability plugin.
func (h *Hose) TriggerSpoolReplay() (bool, error) {
	if h == nil || h.noop {
		return false, nil
	}
	upstream := h.resolvePluginUpstream()
	if upstream == "" {
		return false, errors.New("observability plugin is not installed")
	}
	if InspectSpool(h.stateDir).FileCount == 0 {
		return false, nil
	}
	return h.startSpoolReplay(upstream, true), nil
}

func (h *Hose) maybeTriggerAutoReplay(upstream string) {
	if h == nil || h.noop || upstream == "" {
		return
	}
	if InspectSpool(h.stateDir).FileCount == 0 {
		return
	}
	h.startSpoolReplay(upstream, false)
}

func (h *Hose) startSpoolReplay(upstream string, ignoreCooldown bool) bool {
	now := h.nowFn().UTC()
	h.deliveryMu.Lock()
	if h.closing || h.replaying {
		h.deliveryMu.Unlock()
		return false
	}
	if !ignoreCooldown && !h.lastReplayAttempt.IsZero() && now.Sub(h.lastReplayAttempt) < spoolReplayCooldown {
		h.deliveryMu.Unlock()
		return false
	}
	h.replaying = true
	h.lastReplayAttempt = now
	h.wg.Add(1)
	h.deliveryMu.Unlock()

	go func() {
		defer h.wg.Done()
		h.replayAllSpoolFiles(upstream)
	}()
	return true
}

func (h *Hose) replayAllSpoolFiles(upstream string) {
	defer func() {
		h.deliveryMu.Lock()
		h.replaying = false
		h.deliveryMu.Unlock()
	}()

	spoolDir := filepath.Join(h.stateDir, "telemetry")
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, spoolFilePrefix) && strings.HasSuffix(name, spoolFileExt) {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	for _, name := range names {
		select {
		case <-h.doneCh:
			return
		default:
		}
		if !h.replayOneSpoolFile(upstream, filepath.Join(spoolDir, name)) {
			return
		}
	}
}

func (h *Hose) replayOneSpoolFile(upstream, spoolPath string) bool {
	drainingPath := fmt.Sprintf("%s%s.%d", spoolPath, spoolDrainingSuffix, os.Getpid())
	if err := os.Rename(spoolPath, drainingPath); err != nil {
		return false
	}

	rawLines, readErr := readSpoolRawLines(drainingPath)
	if readErr != nil || len(rawLines) == 0 {
		_ = os.Remove(drainingPath)
		return true
	}

	metricsBatch := make([]string, 0, spoolReplayBatchSize)
	logsBatch := make([]string, 0, spoolReplayBatchSize)
	committedIdx := 0

	flushBatches := func() bool {
		if len(metricsBatch) > 0 {
			if !h.postToPluginRaw(upstream, "metric", metricsBatch) {
				return false
			}
			metricsBatch = metricsBatch[:0]
		}
		if len(logsBatch) > 0 {
			if !h.postToPluginRaw(upstream, "log", logsBatch) {
				return false
			}
			logsBatch = logsBatch[:0]
		}
		return true
	}

	for i, line := range rawLines {
		var rec spoolRecord
		if json.Unmarshal(line, &rec) != nil || strings.TrimSpace(rec.Payload) == "" {
			continue
		}
		switch rec.Kind {
		case "log":
			logsBatch = append(logsBatch, rec.Payload)
		default:
			metricsBatch = append(metricsBatch, rec.Payload)
		}
		if len(metricsBatch) >= spoolReplayBatchSize || len(logsBatch) >= spoolReplayBatchSize {
			if !flushBatches() {
				requeueRemainingSpoolLines(spoolPath, drainingPath, rawLines[committedIdx:])
				return false
			}
			replayed := int64(i + 1 - committedIdx)
			h.addReplayedCount(replayed)
			committedIdx = i + 1
		}
	}

	if !flushBatches() {
		requeueRemainingSpoolLines(spoolPath, drainingPath, rawLines[committedIdx:])
		return false
	}
	if committedIdx < len(rawLines) {
		h.addReplayedCount(int64(len(rawLines) - committedIdx))
	}
	_ = os.Remove(drainingPath)
	return true
}

func (h *Hose) addReplayedCount(delta int64) {
	if delta <= 0 {
		return
	}
	h.deliveryMu.Lock()
	h.replayedRecords += delta
	h.deliveryMu.Unlock()
}

func readSpoolRawLines(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var lines [][]byte
	for sc.Scan() {
		trimmed := bytes.TrimSpace(sc.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		cp := make([]byte, len(trimmed))
		copy(cp, trimmed)
		lines = append(lines, cp)
	}
	return lines, sc.Err()
}

func requeueRemainingSpoolLines(spoolPath, drainingPath string, remaining [][]byte) {
	if len(remaining) == 0 {
		_ = os.Remove(drainingPath)
		return
	}
	f, err := os.OpenFile(spoolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	for _, line := range remaining {
		_, _ = f.Write(line)
		_, _ = f.WriteString("\n")
	}
	_ = f.Close()
	_ = os.Remove(drainingPath)
}

// ClearSpool removes all buffered telemetry spool files under stateDir/telemetry.
func ClearSpool(stateDir string) (int, error) {
	clean := strings.TrimSpace(stateDir)
	if clean == "" {
		return 0, nil
	}
	spoolDir := filepath.Join(filepath.Clean(clean), "telemetry")
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, spoolFilePrefix) {
			continue
		}
		if strings.HasSuffix(name, spoolFileExt) || strings.Contains(name, spoolFileExt+spoolDrainingSuffix) {
			if rErr := os.Remove(filepath.Join(spoolDir, name)); rErr == nil {
				removed++
			}
		}
	}
	return removed, nil
}

func chownPathToDirOwner(stateDir, targetPath string) {
	if os.Geteuid() != 0 {
		return
	}
	info, err := os.Stat(stateDir)
	if err != nil {
		return
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	_ = os.Chown(targetPath, int(st.Uid), int(st.Gid))
}

func readHTTPErrorSnippet(r io.Reader) string {
	if r == nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(r, 256))
	msg := strings.TrimSpace(string(b))
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	if len(msg) > 160 {
		msg = msg[:157] + "..."
	}
	return msg
}
