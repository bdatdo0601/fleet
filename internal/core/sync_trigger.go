package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// SyncNowReqFile is watched by launchd WatchPaths / systemd .path to wake root `fleet sync` immediately.
const SyncNowReqFile = "sync-now.req"

// SyncNowRequest describes an urgent sync wake-up trigger written by `fleet serve` or `fleet node`.
type SyncNowRequest struct {
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
	Reason      string `json:"reason"`
}

// RequestSyncNow writes SyncNowReqFile in place so launchd WatchPaths / systemd .path fires immediately.
func RequestSyncNow(stateDir, reason string) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	req := SyncNowRequest{
		ID:          strconv.FormatInt(time.Now().UTC().UnixNano(), 10),
		RequestedAt: registry.NowISO(),
		Reason:      strings.TrimSpace(reason),
	}
	if req.Reason == "" {
		req.Reason = "sync_now"
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(filepath.Join(stateDir, SyncNowReqFile), data, 0o644)
}
