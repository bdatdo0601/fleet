package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/transcript"
)

const transcriptRPCTimeout = 15 * time.Second

func buildTailFallbackTranscript(det agents.SessionDetail, req agents.TranscriptRequest, warning string) agents.TranscriptResult {
	items, total, offset, truncated := agents.SliceTranscriptItems(det.Tail, req)
	return agents.TranscriptResult{
		SessionID:      det.SessionID,
		Device:         det.Device,
		Harness:        det.Harness,
		Name:           det.Name,
		TranscriptPath: det.TranscriptPath,
		TotalItems:     total,
		Offset:         offset,
		ReturnedItems:  len(items),
		Truncated:      truncated,
		Source:         "tail_fallback",
		Warning:        warning,
		Items:          items,
	}
}

// FetchAgentTranscript retrieves the full untruncated transcript for target session
// directly on the lighthouse or via the target Mac's agent worker, falling back to
// the stored session tail with a warning when the remote file cannot be fetched.
func (f *Fleet) FetchAgentTranscript(ctx context.Context, caller *registry.Device, req agents.TranscriptRequest) (agents.TranscriptResult, error) {
	if caller == nil {
		return agents.TranscriptResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	target := cmp.Or(strings.TrimSpace(req.Target), strings.TrimSpace(req.SessionID))
	if target == "" {
		return agents.TranscriptResult{}, newFleetErr("agent target or session_id is required", http.StatusBadRequest)
	}
	det, err := f.Agents.GetSession(target)
	if err != nil {
		return agents.TranscriptResult{}, err
	}
	if !IsAdmin(caller) && det.Device != caller.Name {
		return agents.TranscriptResult{}, newFleetErr(fmt.Sprintf("%s cannot fetch transcript for session on %s", caller.Name, det.Device), http.StatusForbidden)
	}

	req.SessionID = det.SessionID
	req.Harness = det.Harness
	req.FullRawID = det.FullRawID
	req.CWD = det.CWD
	if req.TranscriptPath == "" {
		req.TranscriptPath = det.TranscriptPath
	}

	// Fast path: session lives on the lighthouse itself.
	if lh, lErr := f.Registry.Lighthouse(); lErr == nil && lh != nil && det.Device == lh.Name {
		res, rErr := transcript.ReadFull(req)
		if rErr == nil {
			res.SessionID = det.SessionID
			res.Device = det.Device
			res.Name = det.Name
			res.Source = "local_transcript"
			return res, nil
		}
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("local transcript unavailable (%v); returning stored session tail", rErr)), nil
	}

	// Remote Mac path: dispatch a transient read-only transcript job to the device worker.
	online, _ := f.Agents.OnlineWorkers(time.Now(), agents.WorkerOnlineWindow)
	if !online[det.Device] {
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("agent worker on %s is offline; returning stored session tail", det.Device)), nil
	}
	payloadBytes, err := json.Marshal(req)
	if err != nil {
		return agents.TranscriptResult{}, err
	}
	_, job, err := f.Agents.EnqueueJobContext(ctx, agents.Job{
		Source:       "api",
		Action:       "transcript",
		RequestedBy:  cmp.Or(caller.Name, "admin"),
		TargetDevice: det.Device,
		Harness:      det.Harness,
		SessionName:  cmp.Or(det.Name, det.SessionID),
		Prompt:       string(payloadBytes),
	})
	if err != nil {
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("failed to queue transcript fetch on %s (%v); returning stored session tail", det.Device, err)), nil
	}
	defer func() { _ = f.Agents.DeleteJob(job.ID) }()

	doneJob, finished, err := f.Agents.WaitForJobResult(ctx, job.ID, transcriptRPCTimeout)
	if err != nil {
		return agents.TranscriptResult{}, err
	}
	if !finished {
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("timed out waiting for %s worker to return transcript; returning stored session tail", det.Device)), nil
	}
	if doneJob.Status != "launched" || strings.TrimSpace(doneJob.ResultJSON) == "" {
		reason := cmp.Or(doneJob.Error, "empty transcript result (worker may need sync/update)")
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("remote transcript fetch on %s failed: %s; returning stored session tail", det.Device, reason)), nil
	}
	var res agents.TranscriptResult
	if err := json.Unmarshal([]byte(doneJob.ResultJSON), &res); err != nil {
		return buildTailFallbackTranscript(det, req, fmt.Sprintf("invalid transcript payload from %s (%v); returning stored session tail", det.Device, err)), nil
	}
	res.SessionID = det.SessionID
	res.Device = det.Device
	res.Name = det.Name
	res.Source = "worker_transcript"
	return res, nil
}
