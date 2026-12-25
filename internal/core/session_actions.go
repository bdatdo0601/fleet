package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/session"
)

// FollowUpSession validates effective capabilities and dispatches a follow-up prompt over WS RPC.
func (f *Fleet) FollowUpSession(ctx context.Context, caller *registry.Device, from, target, message, mode string) (FollowUpResult, error) {
	return f.FollowUpSessionIdempotent(ctx, caller, from, target, message, mode, "")
}

// FollowUpSessionIdempotent dispatches a capability-checked follow-up with optional idempotency_key deduplication.
func (f *Fleet) FollowUpSessionIdempotent(ctx context.Context, caller *registry.Device, from, target, message, mode, idempotencyKey string) (FollowUpResult, error) {
	if caller == nil {
		return FollowUpResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	text := strings.TrimSpace(message)
	if text == "" {
		return FollowUpResult{}, newFleetErr("follow-up message is required", http.StatusBadRequest)
	}
	if ch, ok := agents.ParseAssistantTarget(target); ok {
		return f.followUpAssistant(ctx, caller, from, target, ch, text)
	}
	normMode, err := agents.NormalizeFollowUpMode(mode)
	if err != nil {
		return FollowUpResult{}, err
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return FollowUpResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return FollowUpResult{}, newFleetErr(fmt.Sprintf("%s cannot control session on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if idemKey := strings.TrimSpace(idempotencyKey); idemKey != "" {
		if raw, hit, iErr := f.Agents.CheckRPCIdempotency(idemKey, "follow_up", sess.SessionID); iErr == nil && hit {
			var cached FollowUpResult
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}
	if capErr := agents.EvaluateFollowUpCapability(sess, normMode); capErr != nil {
		return FollowUpResult{}, capErr
	}
	if f.Broker == nil {
		return FollowUpResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "follow_up",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	fromLabel := cmp.Or(strings.TrimSpace(from), caller.Name)
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var rpcRes agents.NodeFollowUpResult
	if err := f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeFollowUp, agents.NodeFollowUpParams{
		SessionID:      sess.SessionID,
		Harness:        sess.Harness,
		Backend:        sess.Backend,
		FullRawID:      sess.FullRawID,
		PID:            sess.PID,
		Message:        text,
		Mode:           normMode,
		From:           fromLabel,
		IdempotencyKey: strings.TrimSpace(idempotencyKey),
	}, &rpcRes); err != nil {
		return FollowUpResult{}, err
	}
	effMode := cmp.Or(rpcRes.Mode, normMode)
	if rpcRes.Accepted {
		_, _ = f.Agents.RecordSessionFollowUp(sess.SessionID, fromLabel, text, effMode, rpcRes.Via)
	}
	out := FollowUpResult{
		SessionID: sess.SessionID,
		Device:    sess.Device,
		Accepted:  rpcRes.Accepted,
		Via:       rpcRes.Via,
		Mode:      effMode,
	}
	if idemKey := strings.TrimSpace(idempotencyKey); idemKey != "" && out.Accepted {
		if raw, mErr := json.Marshal(out); mErr == nil {
			_ = f.Agents.RecordRPCIdempotency(idemKey, "follow_up", sess.SessionID, raw)
		}
	}
	return out, nil
}

// RespondPendingSession validates effective capabilities and dispatches a pending permission/question response over WS RPC.
func (f *Fleet) RespondPendingSession(ctx context.Context, caller *registry.Device, from, target string, req RespondPendingRequest) (RespondPendingResult, error) {
	if caller == nil {
		return RespondPendingResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	normDec, err := agents.NormalizeRespondDecision(req.Decision)
	if err != nil {
		return RespondPendingResult{}, err
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return RespondPendingResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return RespondPendingResult{}, newFleetErr(fmt.Sprintf("%s cannot respond to session on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if idemKey := strings.TrimSpace(req.IdempotencyKey); idemKey != "" {
		if raw, hit, iErr := f.Agents.CheckRPCIdempotency(idemKey, "respond_pending", sess.SessionID); iErr == nil && hit {
			var cached RespondPendingResult
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}
	if capErr := agents.EvaluateRespondPendingCapability(sess, req.ActionID); capErr != nil {
		return RespondPendingResult{}, capErr
	}
	if f.Broker == nil {
		return RespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	actionID := cmp.Or(strings.TrimSpace(req.ActionID), sess.PendingAction["action_id"])
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var rpcRes agents.NodeRespondPendingResult
	if err := f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeRespondPending, agents.NodeRespondPendingParams{
		SessionID:      sess.SessionID,
		Harness:        sess.Harness,
		Backend:        sess.Backend,
		FullRawID:      sess.FullRawID,
		PID:            sess.PID,
		ActionID:       actionID,
		Decision:       normDec,
		Answer:         strings.TrimSpace(req.Answer),
		OptionIndex:    req.OptionIndex,
		From:           cmp.Or(strings.TrimSpace(from), strings.TrimSpace(req.From), caller.Name),
		IdempotencyKey: strings.TrimSpace(req.IdempotencyKey),
	}, &rpcRes); err != nil {
		return RespondPendingResult{}, err
	}
	out := RespondPendingResult{
		SessionID: sess.SessionID,
		Device:    sess.Device,
		Accepted:  rpcRes.Accepted,
		Via:       rpcRes.Via,
		ActionID:  cmp.Or(rpcRes.ActionID, actionID),
		Decision:  cmp.Or(rpcRes.Decision, normDec),
	}
	if idemKey := strings.TrimSpace(req.IdempotencyKey); idemKey != "" && out.Accepted {
		if raw, mErr := json.Marshal(out); mErr == nil {
			_ = f.Agents.RecordRPCIdempotency(idemKey, "respond_pending", sess.SessionID, raw)
		}
	}
	return out, nil
}

// AskSession dispatches a capability-checked follow-up and waits for the target's next TurnDigest final response.
func (f *Fleet) AskSession(ctx context.Context, caller *registry.Device, from, target, question string, timeoutSec float64) (AskAgentResult, error) {
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return AskAgentResult{}, err
	}
	prevTurns := sess.TurnCount
	fu, err := f.FollowUpSession(ctx, caller, from, sess.SessionID, question, agents.FollowUpWakeIdle)
	if err != nil {
		return AskAgentResult{}, err
	}
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	timeoutSec = min(timeoutSec, 180)
	updated, timedOut, err := f.Agents.WaitForNextTurnDigest(ctx, sess.SessionID, prevTurns, time.Duration(timeoutSec*float64(time.Second)))
	if err != nil {
		return AskAgentResult{}, err
	}
	res := AskAgentResult{
		SessionID:  sess.SessionID,
		Device:     sess.Device,
		Accepted:   fu.Accepted,
		Via:        fu.Via,
		TimedOut:   timedOut,
		State:      updated.State,
		StopReason: updated.StopReason,
		TurnNumber: updated.TurnCount,
	}
	if !timedOut && updated.LastDigest != nil && updated.TurnCount > prevTurns {
		res.Answered = true
		res.Answer = updated.LastDigest.FinalAssistant
		res.FilesModified = updated.LastDigest.FilesModified
		res.GitDiffStat = updated.LastDigest.GitDiffStat
	}
	return res, nil
}

// ReadSessionArtifact fetches an artifact, git diff, or transcript directly from the target node over WS RPC.
func (f *Fleet) ReadSessionArtifact(ctx context.Context, caller *registry.Device, target, kind, path string, finalOnly bool, lastN, maxChars int) (agents.NodeReadArtifactResult, error) {
	if caller == nil {
		return agents.NodeReadArtifactResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return agents.NodeReadArtifactResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return agents.NodeReadArtifactResult{}, newFleetErr(fmt.Sprintf("%s cannot read artifacts on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if f.Broker == nil {
		return agents.NodeReadArtifactResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "read_artifacts",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var res agents.NodeReadArtifactResult
	err = f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
		SessionID:      sess.SessionID,
		Harness:        sess.Harness,
		FullRawID:      sess.FullRawID,
		CWD:            sess.CWD,
		TranscriptPath: sess.TranscriptPath,
		Kind:           kind,
		Path:           path,
		FinalOnly:      finalOnly,
		LastN:          lastN,
		MaxChars:       maxChars,
	}, &res)
	return res, err
}

// KillAgent closes target session immediately via WS RPC and marks it closed in Hub.
func (f *Fleet) KillAgent(caller *registry.Device, sessionID string) (KillAgentResult, error) {
	return f.KillAgentContext(context.Background(), caller, sessionID)
}

// KillAgentContext closes target session via WS RPC and marks it closed in Hub.
func (f *Fleet) KillAgentContext(ctx context.Context, caller *registry.Device, sessionID string) (KillAgentResult, error) {
	if caller == nil {
		return KillAgentResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	if strings.TrimSpace(sessionID) == "" {
		return KillAgentResult{}, newFleetErr("session_id is required", http.StatusBadRequest)
	}
	detail, err := f.Agents.GetSession(sessionID)
	if err != nil {
		return KillAgentResult{}, err
	}
	if !IsAdmin(caller) && detail.Device != caller.Name {
		return KillAgentResult{}, newFleetErr(fmt.Sprintf("%s cannot kill session on %s", caller.Name, detail.Device), http.StatusForbidden)
	}
	online := f.Broker != nil && f.Broker.IsOnline(detail.Device)
	if online {
		rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
		defer cancel()
		_ = f.Broker.Call(rpcCtx, detail.Device, agents.RPCNodeClose, agents.NodeCloseParams{
			SessionID: detail.SessionID,
			Harness:   detail.Harness,
			Name:      detail.Name,
			FullRawID: detail.FullRawID,
			PID:       detail.PID,
		}, nil)
	}
	_ = f.Agents.MarkSessionClosed(detail.SessionID, "closed_by_fleet")
	return KillAgentResult{
		OK:           true,
		SessionID:    detail.SessionID,
		Device:       detail.Device,
		WorkerOnline: online,
	}, nil
}

func (f *Fleet) resolveKillAllParams(caller *registry.Device, rawHarness, rawDevice string) (agentHarness, sessHarness, targetDevice string, err error) {
	cleanHarness := strings.ToLower(strings.TrimSpace(rawHarness))
	sessHarness = "all"
	if cleanHarness != "" && cleanHarness != "all" {
		norm, ok := session.NormalizeHarness(cleanHarness)
		if !ok {
			return "", "", "", newFleetErr(fmt.Sprintf("unknown harness %q (expected claude, agy, codex, or all)", rawHarness), http.StatusBadRequest)
		}
		sessHarness = norm
		if norm == session.HarnessAgy {
			agentHarness = "antigravity"
		} else {
			agentHarness = norm
		}
	}
	targetDevice = strings.TrimSpace(rawDevice)
	if !IsAdmin(caller) {
		if targetDevice != "" && targetDevice != caller.Name {
			return "", "", "", newFleetErr(fmt.Sprintf("%s cannot kill agents on %s", caller.Name, targetDevice), http.StatusForbidden)
		}
		targetDevice = caller.Name
	} else if targetDevice != "" {
		activeDevs, aErr := f.ActiveDeviceNames()
		if aErr != nil {
			return "", "", "", aErr
		}
		if !activeDevs[targetDevice] {
			return "", "", "", newFleetErr(fmt.Sprintf("unknown or revoked device %q (active devices: %s)", targetDevice, formatActiveDeviceList(activeDevs)), http.StatusBadRequest)
		}
	}
	return agentHarness, sessHarness, targetDevice, nil
}

// KillAllAgents closes matching live sessions immediately via WS RPC across online target devices.
func (f *Fleet) KillAllAgents(ctx context.Context, caller *registry.Device, rawHarness, rawDevice string) (KillAllResult, error) {
	if caller == nil {
		return KillAllResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	agentHarness, sessHarness, targetDevice, err := f.resolveKillAllParams(caller, rawHarness, rawDevice)
	if err != nil {
		return KillAllResult{}, err
	}
	liveSessions, err := f.Agents.ListSessions(targetDevice, "", agentHarness, "", false)
	if err != nil {
		return KillAllResult{}, err
	}
	targetsByDevice := map[string][]agents.NodeCloseParams{}
	for _, s := range liveSessions {
		targetsByDevice[s.Device] = append(targetsByDevice[s.Device], agents.NodeCloseParams{
			SessionID: s.SessionID,
			Harness:   s.Harness,
			Name:      s.Name,
			FullRawID: s.FullRawID,
			PID:       s.PID,
		})
	}

	var onlineDevices map[string]bool
	if f.Broker != nil {
		onlineDevices = f.Broker.OnlineDevices()
	}
	devSet := map[string]bool{}
	if targetDevice != "" {
		devSet[targetDevice] = true
	} else {
		for d := range targetsByDevice {
			devSet[d] = true
		}
		for d, online := range onlineDevices {
			if online {
				devSet[d] = true
			}
		}
	}
	targetDevices := make([]string, 0, len(devSet))
	for d := range devSet {
		targetDevices = append(targetDevices, d)
	}
	slices.Sort(targetDevices)

	var offlineDevices []string
	for _, dev := range targetDevices {
		if !onlineDevices[dev] {
			offlineDevices = append(offlineDevices, dev)
			continue
		}
		rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
		_ = f.Broker.Call(rpcCtx, dev, agents.RPCNodeCloseAll, agents.NodeCloseAllParams{
			Harness: sessHarness,
			Targets: targetsByDevice[dev],
		}, nil)
		cancel()
	}
	for _, s := range liveSessions {
		_ = f.Agents.MarkSessionClosed(s.SessionID, "closed_by_fleet")
	}
	return KillAllResult{
		OK:             true,
		Harness:        cmp.Or(agentHarness, "all"),
		Closed:         len(liveSessions),
		Devices:        targetDevices,
		OfflineDevices: offlineDevices,
	}, nil
}
