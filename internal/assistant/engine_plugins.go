package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"
)

// NotifyCatalogChanged signals subscribers over owner RPC that skills or MCP tools changed.
func (e *Engine) NotifyCatalogChanged() {
	if e == nil {
		return
	}
	if _, ok := e.deps.(CatalogChangeNotifier); ok && e.catalogNotifyCh != nil {
		select {
		case e.catalogNotifyCh <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) runCatalogNotifier(ctx context.Context) {
	defer e.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.catalogNotifyCh:
			if n, ok := e.deps.(CatalogChangeNotifier); ok {
				nCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.NotifyCatalogChanged(nCtx)
				cancel()
			}
		}
	}
}

// SetPluginLoader configures the remote plugin snapshot loader (used in isolated assistant user-space mode).
func (e *Engine) SetPluginLoader(fn PluginLoaderFunc) {
	if e == nil {
		return
	}
	e.pluginMu.Lock()
	e.pluginLoader = fn
	e.pluginSnap = PluginSnapshot{}
	e.pluginSnapAt = time.Time{}
	e.pluginSnapLoaded = false
	e.pluginSnapHash = ""
	e.pluginMu.Unlock()
}

// ReloadPlugins refreshes installed plugin manifests and skills and reloads MCP, inbox, and node catalogs.
func (e *Engine) ReloadPlugins(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.pluginMu.Lock()
	loader := e.pluginLoader
	stateRoot := e.stateRoot
	e.pluginMu.Unlock()

	var snap PluginSnapshot
	var err error
	if loader != nil {
		snap, err = loader(ctx)
	} else {
		snap, err = BuildLocalPluginSnapshot(stateRoot)
	}
	if err != nil {
		return err
	}

	newHash := pluginSnapshotFingerprint(snap)
	e.pluginMu.Lock()
	changed := !e.pluginSnapLoaded || newHash != e.pluginSnapHash
	e.pluginSnap = snap
	e.pluginSnapAt = time.Now()
	e.pluginSnapLoaded = true
	e.pluginSnapHash = newHash
	e.pluginMu.Unlock()

	if changed {
		if e.mcp != nil {
			e.mcp.Reload(MergePluginManifestMCPServers(e.Config().MCPServers, snap.Plugins))
		}
		e.syncPluginActionsFromSnapshot(ctx, snap)
		e.notifyInboxReload()
		e.NotifyCatalogChanged()
	}
	return nil
}

func (e *Engine) runPluginRefresher(ctx context.Context) {
	defer e.wg.Done()
	// Startup retry loop in case fleet assistant serve boots before fleet serve binds fleet-rpc.sock.
	retryDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(retryDeadline) {
		e.pluginMu.Lock()
		needRetry := e.pluginLoader != nil && !e.pluginSnapLoaded
		e.pluginMu.Unlock()
		if !needRetry {
			break
		}
		reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := e.ReloadPlugins(reqCtx)
		cancel()
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.pluginRefreshCh:
		case <-ticker.C:
		}
		e.pluginMu.Lock()
		hasLoader := e.pluginLoader != nil
		e.pluginMu.Unlock()
		if !hasLoader {
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = e.ReloadPlugins(reqCtx)
		cancel()
	}
}

func (e *Engine) currentPluginSnapshot() PluginSnapshot {
	if e == nil {
		return PluginSnapshot{}
	}
	e.pluginMu.Lock()
	loader := e.pluginLoader
	stateRoot := e.stateRoot
	loaded := e.pluginSnapLoaded
	cached := e.pluginSnap
	stale := !loaded || time.Since(e.pluginSnapAt) >= 30*time.Second
	e.pluginMu.Unlock()

	if loader == nil {
		snap, err := BuildLocalPluginSnapshot(stateRoot)
		if err != nil {
			return PluginSnapshot{}
		}
		return snap
	}
	if stale && e.pluginRefreshCh != nil {
		select {
		case e.pluginRefreshCh <- struct{}{}:
		default:
		}
	}
	return cached
}

// EffectiveInboxConfig returns Events.Inbox merged with installed plugin push/pull sources.
func (e *Engine) EffectiveInboxConfig() EventInboxConfig {
	cfg := e.Config()
	if e == nil {
		return cfg.Events.Inbox
	}
	snap := e.currentPluginSnapshot()
	return MergePluginManifestInboxSources(cfg.Events.Inbox, snap.Plugins)
}

// EffectiveMCPServers returns user-configured MCP servers merged with installed plugin MCP servers.
func (e *Engine) EffectiveMCPServers() []MCPServerConfig {
	return e.effectiveMCPServersForConfig(e.Config())
}

func (e *Engine) effectiveMCPServersForConfig(cfg Config) []MCPServerConfig {
	if e == nil {
		return normalizeMCPServers(cfg.MCPServers)
	}
	snap := e.currentPluginSnapshot()
	return MergePluginManifestMCPServers(cfg.MCPServers, snap.Plugins)
}

func (e *Engine) activeMCPServerSet(channelID, topicID string) map[string]bool {
	key := runKey(channelID, topicID)
	e.activeMCPMu.RLock()
	set, ok := e.activeMCP[key]
	if ok {
		out := make(map[string]bool, len(set))
		for k, v := range set {
			if v {
				out[k] = true
			}
		}
		e.activeMCPMu.RUnlock()
		return out
	}
	e.activeMCPMu.RUnlock()

	cleanTop := strings.TrimSpace(topicID)
	if cleanTop == "" || e.store == nil {
		return nil
	}
	topic, err := e.store.GetTopic(cleanTop)
	if err != nil {
		return nil
	}
	e.activeMCPMu.Lock()
	defer e.activeMCPMu.Unlock()
	if existing, exists := e.activeMCP[key]; exists {
		out := make(map[string]bool, len(existing))
		for k, v := range existing {
			if v {
				out[k] = true
			}
		}
		return out
	}
	hydrated := make(map[string]bool, len(topic.ActiveMCPServers))
	for _, s := range topic.ActiveMCPServers {
		clean := strings.ToLower(strings.TrimSpace(s))
		if clean != "" {
			hydrated[clean] = true
		}
	}
	e.activeMCP[key] = hydrated
	out := make(map[string]bool, len(hydrated))
	maps.Copy(out, hydrated)
	return out
}

func (e *Engine) activateMCPServers(channelID, topicID string, names []string) {
	if len(names) == 0 {
		return
	}
	enabled := make(map[string]bool)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" && srv.Enabled {
			enabled[srv.Name] = true
		}
	}
	var valid []string
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] || !enabled[clean] {
			continue
		}
		seen[clean] = true
		valid = append(valid, clean)
	}
	if len(valid) == 0 {
		return
	}

	// Ensure existing persisted topic state is hydrated before unioning.
	_ = e.activeMCPServerSet(channelID, topicID)

	key := runKey(channelID, topicID)
	e.activeMCPMu.Lock()
	set := e.activeMCP[key]
	if set == nil {
		set = make(map[string]bool, len(valid))
		e.activeMCP[key] = set
	}
	changed := false
	for _, name := range valid {
		if !set[name] {
			set[name] = true
			changed = true
		}
	}
	var all []string
	if changed {
		all = make([]string, 0, len(set))
		for name, ok := range set {
			if ok {
				all = append(all, name)
			}
		}
		slices.Sort(all)
	}
	e.activeMCPMu.Unlock()

	if changed {
		if cleanTop := strings.TrimSpace(topicID); cleanTop != "" && e.store != nil {
			_, _ = e.store.UpdateTopic(cleanTop, TopicPatch{ActiveMCPServers: &all})
		}
	}
}

func (e *Engine) clearActiveMCPServers(channelID, topicID string) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	e.activeMCPMu.Lock()
	defer e.activeMCPMu.Unlock()
	if cleanTop != "" {
		delete(e.activeMCP, runKey(cleanCh, cleanTop))
		return
	}
	delete(e.activeMCP, cleanCh)
	prefix := cleanCh + ":"
	for k := range e.activeMCP {
		if strings.HasPrefix(k, prefix) {
			delete(e.activeMCP, k)
		}
	}
}
