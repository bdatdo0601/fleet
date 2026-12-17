package core

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type spawnKeyLock struct {
	mu   sync.Mutex
	refs int
}

func canonicalSpawnLockKeys(dedupeKey, messageKey, normHarness, sessName string) []string {
	seen := map[string]bool{}
	var keys []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if dk := strings.TrimSpace(dedupeKey); dk != "" {
		add("dedupe:" + dk)
	}
	if mk := strings.TrimSpace(messageKey); mk != "" {
		add("message:" + mk)
	}
	if sn := strings.ToLower(strings.TrimSpace(sessName)); sn != "" {
		add("session:" + normHarness + ":" + sn)
	}
	slices.Sort(keys)
	return keys
}

func (f *Fleet) lockSpawnKeys(dedupeKey, messageKey, normHarness, sessName string) func() {
	keys := canonicalSpawnLockKeys(dedupeKey, messageKey, normHarness, sessName)
	if len(keys) == 0 {
		return func() {}
	}
	type heldLock struct {
		key   string
		entry *spawnKeyLock
	}
	held := make([]heldLock, 0, len(keys))
	f.spawnLocksMu.Lock()
	if f.spawnLocks == nil {
		f.spawnLocks = map[string]*spawnKeyLock{}
	}
	for _, k := range keys {
		entry := f.spawnLocks[k]
		if entry == nil {
			entry = &spawnKeyLock{}
			f.spawnLocks[k] = entry
		}
		entry.refs++
		held = append(held, heldLock{key: k, entry: entry})
	}
	f.spawnLocksMu.Unlock()

	for _, h := range held {
		h.entry.mu.Lock()
	}

	return func() {
		for _, h := range slices.Backward(held) {
			h.entry.mu.Unlock()
		}
		f.spawnLocksMu.Lock()
		for _, h := range held {
			h.entry.refs--
			if h.entry.refs == 0 && f.spawnLocks[h.key] == h.entry {
				delete(f.spawnLocks, h.key)
			}
		}
		f.spawnLocksMu.Unlock()
	}
}

func resolveDedupScope(caller *registry.Device, devs, defaultDevices []string) []string {
	if caller != nil && !IsAdmin(caller) {
		return []string{caller.Name}
	}
	if len(devs) > 0 {
		return slices.Clone(devs)
	}
	if len(defaultDevices) > 0 {
		return slices.Clone(defaultDevices)
	}
	return nil
}

func filterSessionsToDevices(live []agents.Session, allowedDevices []string) []agents.Session {
	if len(allowedDevices) == 0 {
		return live
	}
	out := make([]agents.Session, 0, len(live))
	for _, s := range live {
		if slices.Contains(allowedDevices, s.Device) {
			out = append(out, s)
		}
	}
	return out
}

func choosePrimarySession(live []agents.Session, preferredSID, preferredDevice string) (agents.Session, bool) {
	if len(live) == 0 {
		return agents.Session{}, false
	}
	if preferredSID != "" {
		for _, s := range live {
			if s.SessionID == preferredSID {
				return s, true
			}
		}
	}
	if preferredDevice != "" {
		for _, s := range live {
			if !strings.HasPrefix(s.FullRawID, "pid-") && s.Device == preferredDevice {
				return s, true
			}
		}
		for _, s := range live {
			if s.Device == preferredDevice {
				return s, true
			}
		}
		return agents.Session{}, false
	}
	for _, s := range live {
		if !strings.HasPrefix(s.FullRawID, "pid-") {
			return s, true
		}
	}
	return live[0], true
}

func (f *Fleet) killDuplicateSession(ctx context.Context, winner, dup agents.Session) {
	if dup.Device == winner.Device && dup.PID != nil && winner.PID != nil && *dup.PID > 0 && *dup.PID == *winner.PID {
		if f.Agents != nil {
			_ = f.Agents.MarkSessionClosed(dup.SessionID, "coalesced_pid_session")
		}
		return
	}
	f.dupKillMu.Lock()
	if f.dupKilling == nil {
		f.dupKilling = map[string]bool{}
	}
	if f.dupKilling[dup.SessionID] {
		f.dupKillMu.Unlock()
		return
	}
	f.dupKilling[dup.SessionID] = true
	f.dupKillMu.Unlock()
	defer func() {
		f.dupKillMu.Lock()
		delete(f.dupKilling, dup.SessionID)
		f.dupKillMu.Unlock()
	}()

	if f.Broker != nil && f.Broker.IsOnline(dup.Device) {
		rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeRPCTimeout)
		defer cancel()
		_ = f.Broker.Call(rpcCtx, dup.Device, agents.RPCNodeClose, agents.NodeCloseParams{
			DuplicateSpawn: true,
			SessionID:      dup.SessionID,
			Harness:        dup.Harness,
			Name:           dup.Name,
			FullRawID:      dup.FullRawID,
			PID:            dup.PID,
		}, nil)
	}
	if f.Agents != nil {
		_ = f.Agents.MarkSessionClosed(dup.SessionID, "duplicate_spawn")
	}
}

func (f *Fleet) killDuplicateSessionsAsync(ctx context.Context, winner agents.Session, live []agents.Session) {
	for _, dup := range live {
		if dup.SessionID == winner.SessionID {
			continue
		}
		go f.killDuplicateSession(ctx, winner, dup)
	}
}

// ReconcileDuplicateSpawn promotes pending spawn_dedup receipts once a session lands and terminates any duplicate live spawns.
func (f *Fleet) ReconcileDuplicateSpawn(ctx context.Context, sess agents.Session) {
	if f.Agents == nil || sess.State == "closed" || strings.TrimSpace(sess.Name) == "" {
		return
	}
	rec, err := f.Agents.LookupSpawnDedupBySessionName(sess.Harness, sess.Name)
	if err != nil || rec == nil {
		return
	}
	if len(rec.AllowedDevices) > 0 && !slices.Contains(rec.AllowedDevices, sess.Device) {
		return
	}
	live, err := f.Agents.FindLiveSessionsByName(sess.Harness, sess.Name)
	if err != nil || len(live) == 0 {
		return
	}
	if len(rec.AllowedDevices) > 0 {
		live = filterSessionsToDevices(live, rec.AllowedDevices)
	} else if rec.TargetDevice != "" {
		live = filterSessionsToDevices(live, []string{rec.TargetDevice, sess.Device})
	}
	winner, ok := choosePrimarySession(live, rec.SessionID, rec.TargetDevice)
	if !ok {
		return
	}
	if (rec.Pending || rec.SessionID == "") && !strings.HasPrefix(winner.FullRawID, "pid-") {
		_ = f.Agents.ConfirmSpawnDedupBySessionName(sess.Harness, rec.SessionName, winner)
	}
	if len(live) > 1 {
		f.killDuplicateSessionsAsync(ctx, winner, live)
	}
}

func (f *Fleet) dedupResultFromLiveSession(
	caller *registry.Device,
	allowedDevices []string,
	dedupeKey, messageKey, harness, backend, sessName, fallbackRepo string,
	winner agents.Session,
	status string,
	deduplicated bool,
) (SpawnAgentResult, error) {
	if !IsAdmin(caller) && winner.Device != caller.Name {
		return SpawnAgentResult{}, newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, winner.Device), http.StatusForbidden)
	}
	resolvedRepo := cmp.Or(winner.CWD, fallbackRepo)
	finalBackend := cmp.Or(winner.Backend, backend)
	finalName := cmp.Or(winner.Name, sessName)
	if f.Agents != nil && (dedupeKey != "" || messageKey != "") {
		_ = f.Agents.RecordSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			SessionID:      winner.SessionID,
			TargetDevice:   winner.Device,
			Harness:        harness,
			Backend:        finalBackend,
			SessionName:    finalName,
			RepoPath:       resolvedRepo,
			RawID:          winner.FullRawID,
			AllowedDevices: allowedDevices,
		})
	}
	sCopy := winner
	return SpawnAgentResult{
		SessionID:    winner.SessionID,
		TargetDevice: winner.Device,
		Harness:      harness,
		Backend:      finalBackend,
		SessionName:  finalName,
		RepoPath:     resolvedRepo,
		RawID:        winner.FullRawID,
		Status:       status,
		WorkerOnline: f.Broker != nil && f.Broker.IsOnline(winner.Device),
		Deduplicated: deduplicated,
		Session:      &sCopy,
	}, nil
}

func (f *Fleet) buildConfirmedDedupResult(
	ctx context.Context,
	caller *registry.Device,
	rec *agents.SpawnReceipt,
	normHarness, sessName string,
) (*SpawnAgentResult, error) {
	if !IsAdmin(caller) && rec.TargetDevice != caller.Name {
		return nil, newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, rec.TargetDevice), http.StatusForbidden)
	}
	var storedSess *agents.Session
	if rec.SessionID != "" {
		if s, gErr := f.Agents.GetSession(rec.SessionID); gErr == nil {
			storedSess = &s
		}
	}
	scope := rec.AllowedDevices
	if !IsAdmin(caller) {
		scope = []string{caller.Name}
	} else if len(scope) == 0 && rec.TargetDevice != "" {
		scope = []string{rec.TargetDevice}
	}
	if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, cmp.Or(rec.SessionName, sessName)); lErr == nil && len(live) > 0 {
		scoped := filterSessionsToDevices(live, scope)
		if winner, ok := choosePrimarySession(scoped, rec.SessionID, rec.TargetDevice); ok {
			if len(scoped) > 1 {
				f.killDuplicateSessionsAsync(ctx, winner, scoped)
			}
			if rec.SessionID == "" && !strings.HasPrefix(winner.FullRawID, "pid-") {
				_ = f.Agents.ConfirmSpawnDedupBySessionName(normHarness, cmp.Or(rec.SessionName, sessName), winner)
				storedSess = &winner
			}
		}
	}
	sid, rawID := rec.SessionID, rec.RawID
	if storedSess != nil {
		sid = cmp.Or(sid, storedSess.SessionID)
		rawID = cmp.Or(rawID, storedSess.FullRawID)
	}
	return &SpawnAgentResult{
		SessionID:    sid,
		TargetDevice: rec.TargetDevice,
		Harness:      rec.Harness,
		Backend:      rec.Backend,
		SessionName:  rec.SessionName,
		RepoPath:     rec.RepoPath,
		RawID:        rawID,
		Status:       "deduplicated",
		WorkerOnline: f.Broker != nil && f.Broker.IsOnline(rec.TargetDevice),
		Deduplicated: true,
		Session:      storedSess,
	}, nil
}

func (f *Fleet) checkExistingSpawnDedup(
	ctx context.Context,
	caller *registry.Device,
	allowedDevices []string,
	dedupeKey, messageKey, normHarness, harness, backend, sessName, repoPath string,
) (res *SpawnAgentResult, pendingDevice string, err error) {
	if (dedupeKey == "" && messageKey == "") || f.Agents == nil {
		return nil, "", nil
	}
	rec, err := f.Agents.LookupSpawnDedup(dedupeKey, messageKey)
	if err != nil {
		return nil, "", err
	}
	if rec != nil && !rec.Pending {
		res, cErr := f.buildConfirmedDedupResult(ctx, caller, rec, normHarness, sessName)
		return res, "", cErr
	}
	if rec != nil && rec.Pending {
		if !IsAdmin(caller) && rec.TargetDevice != "" && rec.TargetDevice != caller.Name {
			return nil, "", newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, rec.TargetDevice), http.StatusForbidden)
		}
		pendingDevice = rec.TargetDevice
	}
	if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, sessName); lErr == nil && len(live) > 0 {
		scoped := filterSessionsToDevices(live, allowedDevices)
		if winner, ok := choosePrimarySession(scoped, "", pendingDevice); ok {
			dedupRes, dErr := f.dedupResultFromLiveSession(caller, allowedDevices, dedupeKey, messageKey, harness, backend, sessName, repoPath, winner, "deduplicated", true)
			if dErr != nil {
				return nil, "", dErr
			}
			if len(scoped) > 1 {
				f.killDuplicateSessionsAsync(ctx, winner, scoped)
			}
			return &dedupRes, "", nil
		}
	}
	return nil, pendingDevice, nil
}

func (f *Fleet) handleSpawnConflict(ctx context.Context, err error, allowedDevices []string, dedupeKey, messageKey, targetDevice, normHarness, harness, backend, sessName, resolvedRepo string) (SpawnAgentResult, error) {
	if !isSessionExistsErr(err) {
		return SpawnAgentResult{}, err
	}
	if (dedupeKey != "" || messageKey != "") && f.Agents != nil {
		var sid, rawID string
		var storedSess *agents.Session
		if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, sessName); lErr == nil && len(live) > 0 {
			scoped := filterSessionsToDevices(live, []string{targetDevice})
			if winner, ok := choosePrimarySession(scoped, "", targetDevice); ok {
				if len(scoped) > 1 {
					f.killDuplicateSessionsAsync(ctx, winner, scoped)
				}
				sid = winner.SessionID
				rawID = winner.FullRawID
				storedSess = &winner
			}
		}
		_ = f.Agents.RecordSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			SessionID:      sid,
			TargetDevice:   targetDevice,
			Harness:        harness,
			Backend:        backend,
			SessionName:    sessName,
			RepoPath:       resolvedRepo,
			RawID:          rawID,
			AllowedDevices: allowedDevices,
		})
		return SpawnAgentResult{
			SessionID:    sid,
			TargetDevice: targetDevice,
			Harness:      harness,
			Backend:      backend,
			SessionName:  sessName,
			RepoPath:     resolvedRepo,
			RawID:        rawID,
			Status:       "deduplicated",
			WorkerOnline: true,
			Deduplicated: true,
			Session:      storedSess,
		}, nil
	}
	return SpawnAgentResult{}, newFleetErr(err.Error(), http.StatusConflict)
}
