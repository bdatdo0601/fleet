package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	defaultPluginCheckCooldown = 15 * time.Second
	pluginErrorBackoffBase     = 2 * time.Minute
	pluginErrorBackoffMax      = 15 * time.Minute
	pluginRateLimitBackoffMax  = 65 * time.Minute
)

type pendingPluginCheck struct {
	reason        string
	bypassBackoff bool
}

type pluginSyncState struct {
	mu               sync.Mutex
	lastCheckAt      map[string]time.Time
	errStreak        map[string]int
	backoffUntil     map[string]time.Time
	rateLimitUntil   time.Time
	pendingAll       bool
	pendingAllReason string
	pendingAllBypass bool
	pendingNames     map[string]pendingPluginCheck
	workerRunning    bool
	nowFn            func() time.Time
}

func (m *pluginManager) now() time.Time {
	if m != nil && m.sync.nowFn != nil {
		return m.sync.nowFn()
	}
	return time.Now()
}

func (m *pluginManager) logWriter() io.Writer {
	if m != nil && m.logW != nil {
		return m.logW
	}
	return os.Stderr
}

func (m *pluginManager) triggerCheck(name, reason string) (bool, time.Duration, error) {
	if m == nil || m.fleet == nil {
		return false, 0, nil
	}
	target := strings.ToLower(strings.TrimSpace(name))
	cleanReason := cmp.Or(strings.TrimSpace(reason), "plugin_check")
	isBackground := cleanReason == "periodic" || cleanReason == "startup"
	now := m.now()

	m.sync.mu.Lock()
	if !isBackground {
		if m.sync.lastCheckAt == nil {
			m.sync.lastCheckAt = make(map[string]time.Time)
		}
		if last, ok := m.sync.lastCheckAt[target]; ok {
			elapsed := now.Sub(last)
			if elapsed < defaultPluginCheckCooldown {
				m.sync.mu.Unlock()
				return false, defaultPluginCheckCooldown - elapsed, nil
			}
		}
		m.sync.lastCheckAt[target] = now
	}
	if target == "" {
		m.sync.pendingAll = true
		m.sync.pendingAllReason = cleanReason
		m.sync.pendingAllBypass = m.sync.pendingAllBypass || !isBackground
	} else {
		if m.sync.pendingNames == nil {
			m.sync.pendingNames = make(map[string]pendingPluginCheck)
		}
		prev := m.sync.pendingNames[target]
		m.sync.pendingNames[target] = pendingPluginCheck{
			reason:        cleanReason,
			bypassBackoff: prev.bypassBackoff || !isBackground,
		}
	}
	if !m.sync.workerRunning {
		m.sync.workerRunning = true
		go m.drainPendingChecks()
	}
	m.sync.mu.Unlock()
	return true, 0, nil
}

func (m *pluginManager) drainPendingChecks() {
	for {
		var (
			runAll  bool
			reason  string
			bypass  bool
			oneName string
		)
		m.sync.mu.Lock()
		switch {
		case m.sync.pendingAll:
			runAll = true
			reason = m.sync.pendingAllReason
			bypass = m.sync.pendingAllBypass
			m.sync.pendingAll = false
			m.sync.pendingAllReason = ""
			m.sync.pendingAllBypass = false
		case len(m.sync.pendingNames) > 0:
			keys := make([]string, 0, len(m.sync.pendingNames))
			for k := range m.sync.pendingNames {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			oneName = keys[0]
			item := m.sync.pendingNames[oneName]
			reason = item.reason
			bypass = item.bypassBackoff
			delete(m.sync.pendingNames, oneName)
		default:
			m.sync.workerRunning = false
			m.sync.mu.Unlock()
			return
		}
		m.sync.mu.Unlock()

		if runAll {
			m.runPendingAllChecks(reason, bypass)
		} else {
			m.runPendingNamedCheck(oneName, reason, bypass)
		}
	}
}

func (m *pluginManager) runPendingAllChecks(reason string, bypassBackoff bool) {
	if m.fleet == nil {
		return
	}
	all, err := plugins.LoadAll(m.fleet.Root)
	if err != nil {
		return
	}
	for _, p := range all {
		if !p.Manifest.AutoUpdateEnabled() {
			continue
		}
		m.checkAndUpdateWithBackoff(p.Manifest.Name, reason, bypassBackoff)
	}
}

func (m *pluginManager) runPendingNamedCheck(name, reason string, bypassBackoff bool) {
	if m.fleet == nil {
		return
	}
	inst, err := plugins.LoadOne(m.fleet.Root, name)
	if err != nil || !inst.Manifest.AutoUpdateEnabled() {
		return
	}
	m.checkAndUpdateWithBackoff(inst.Manifest.Name, reason, bypassBackoff)
}

func (m *pluginManager) checkAndUpdateWithBackoff(name, reason string, bypassBackoff bool) {
	if !bypassBackoff {
		m.sync.mu.Lock()
		until, hasBackoff := m.sync.backoffUntil[name]
		rlUntil := m.sync.rateLimitUntil
		now := m.now()
		m.sync.mu.Unlock()
		if (hasBackoff && now.Before(until)) || (!rlUntil.IsZero() && now.Before(rlUntil)) {
			return
		}
	}

	res, err := m.checkAndUpdateOneAuto(name)
	now := m.now()
	m.sync.mu.Lock()
	if err != nil {
		if m.sync.errStreak == nil {
			m.sync.errStreak = make(map[string]int)
		}
		if m.sync.backoffUntil == nil {
			m.sync.backoffUntil = make(map[string]time.Time)
		}
		streak := m.sync.errStreak[name] + 1
		m.sync.errStreak[name] = streak
		shift := min(streak-1, 4)
		delay := min(pluginErrorBackoffBase<<shift, pluginErrorBackoffMax)
		if rlErr, isRL := errors.AsType[*plugins.RateLimitError](err); isRL {
			rlDelay := rlErr.RetryDelay(now)
			if rlDelay <= 0 {
				rlDelay = max(delay, pluginErrorBackoffMax)
			}
			delay = min(max(rlDelay, pluginErrorBackoffBase), pluginRateLimitBackoffMax)
			until := now.Add(delay)
			if until.After(m.sync.rateLimitUntil) {
				m.sync.rateLimitUntil = until
			}
		}
		m.sync.backoffUntil[name] = now.Add(delay)
		m.sync.mu.Unlock()
		_, _ = fmt.Fprintf(m.logWriter(), "plugin auto-update: %s check warning (%s): %v (backoff %s)\n", name, reason, err, delay)
		return
	}
	delete(m.sync.errStreak, name)
	delete(m.sync.backoffUntil, name)
	m.sync.rateLimitUntil = time.Time{}
	m.sync.mu.Unlock()

	if res.Updated {
		_, _ = fmt.Fprintf(m.logWriter(), "plugin auto-update: updated %s (%s -> %s) (%s)\n",
			res.Name, cmp.Or(res.OldTag, "local"), res.NewTag, reason)
	} else if res.SkippedReason != "" {
		_, _ = fmt.Fprintf(m.logWriter(), "plugin auto-update: skipped %s (%s -> %s): %s\n",
			res.Name, cmp.Or(res.OldTag, "local"), cmp.Or(res.NewTag, "latest"), res.SkippedReason)
	}
}

func (m *pluginManager) checkAndUpdateOneAuto(name string) (plugins.UpdateResult, error) {
	m.opsMu.Lock()
	defer m.opsMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	res, err := plugins.UpdatePlugin(ctx, m.fleet.Root, name, pluginReleaseFetcher)
	if err != nil {
		return res, err
	}
	if res.Err != nil {
		return res, res.Err
	}
	entries := m.applyPluginUpdateResults(ctx, []plugins.UpdateResult{res})
	if len(entries) == 1 && entries[0].Error != "" {
		return res, errors.New(entries[0].Error)
	}
	return res, nil
}

func (m *pluginManager) handleCheck(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	var req struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	name := strings.TrimSpace(req.Name)
	if name != "" {
		inst, err := plugins.LoadOne(m.fleet.Root, name)
		if err != nil {
			return mapPluginErr(err)
		}
		name = inst.Manifest.Name
	}
	triggered, rem, err := m.triggerCheck(name, cmp.Or(strings.TrimSpace(req.Reason), "admin_plugin_check"))
	if err != nil {
		return err
	}
	cooldownSec := 0
	if rem > 0 {
		cooldownSec = int(math.Ceil(rem.Seconds()))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"triggered":        triggered,
		"cooldown_seconds": cooldownSec,
	})
	return nil
}

func startPluginAutoUpdater(ctx context.Context, wg *sync.WaitGroup, fleet *core.Fleet) {
	if fleet == nil || wg == nil {
		return
	}
	wg.Go(func() {
		startupTimer := time.NewTimer(paths.PluginSyncStartupDelay)
		select {
		case <-ctx.Done():
			startupTimer.Stop()
			return
		case <-startupTimer.C:
			_, _, _ = fleet.TriggerPluginUpdateCheck("", "startup")
		}

		ticker := time.NewTicker(paths.PluginSyncInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _, _ = fleet.TriggerPluginUpdateCheck("", "periodic")
			}
		}
	})
}
