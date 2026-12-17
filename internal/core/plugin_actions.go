package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	pluginActionSpawn        = "plugin.action.spawn"
	pluginActionTrackedPaths = "plugin.action.tracked_paths"
)

type pluginSpawnActionPayload struct {
	Scope      string            `json:"scope"`
	DedupeKey  string            `json:"dedupe_key"`
	MessageKey string            `json:"message_key"`
	Harness    string            `json:"harness"`
	Backend    string            `json:"backend"`
	Name       string            `json:"name"`
	Device     string            `json:"device"`
	Devices    []string          `json:"devices"`
	Strategy   string            `json:"strategy"`
	Policy     string            `json:"policy"`
	Model      string            `json:"model"`
	RepoPath   string            `json:"repo_path"`
	Prompt     string            `json:"prompt"`
	UseTmux    bool              `json:"use_tmux"`
	Meta       map[string]string `json:"meta"`
}

type pluginTrackedPathEntry struct {
	Device   string   `json:"device"`
	Devices  []string `json:"devices"`
	Path     string   `json:"path"`
	RepoName string   `json:"repo_name"`
}

func (f *Fleet) handlePluginSpawnAction(ctx context.Context, inst plugins.InstalledPlugin, ev events.Event) {
	if f == nil || ev.Payload == nil {
		return
	}
	raw, err := json.Marshal(ev.Payload)
	if err != nil {
		return
	}
	var spec pluginSpawnActionPayload
	if err := json.Unmarshal(raw, &spec); err != nil {
		return
	}
	spawnLinks := append([]events.EventLink(nil), ev.Links...)
	if u := strings.TrimSpace(spec.Meta["permalink"]); u != "" {
		spawnLinks = append(spawnLinks, events.EventLink{Rel: "source", URL: u})
	}
	if u := strings.TrimSpace(spec.Meta["channel_url"]); u != "" {
		spawnLinks = append(spawnLinks, events.EventLink{Rel: "thread", URL: u})
	}
	normEv := ev
	normEv.Links = spawnLinks
	normLinks := events.NormalizeEventLinks(&normEv)

	req := SpawnAgentRequest{
		Source:     "plugin:" + inst.Manifest.Name,
		Scope:      strings.TrimSpace(spec.Scope),
		DedupeKey:  cmp.Or(strings.TrimSpace(spec.DedupeKey), strings.TrimSpace(ev.DedupeKey)),
		MessageKey: strings.TrimSpace(spec.MessageKey),
		Harness:    strings.TrimSpace(spec.Harness),
		Backend:    strings.TrimSpace(spec.Backend),
		Name:       strings.TrimSpace(spec.Name),
		Device:     strings.TrimSpace(spec.Device),
		Devices:    spec.Devices,
		Strategy:   strings.TrimSpace(spec.Strategy),
		Policy:     strings.TrimSpace(spec.Policy),
		Model:      strings.TrimSpace(spec.Model),
		RepoPath:   strings.TrimSpace(spec.RepoPath),
		Prompt:     spec.Prompt,
		UseTmux:    spec.UseTmux,
		Meta:       spec.Meta,
		Links:      normLinks,
	}
	if _, err := f.SpawnAgent(ctx, InternalAdminCaller(), req); err != nil && f.Events != nil {
		prefix := "plugin." + inst.Manifest.Name + "."
		if inst.Manifest.Events != nil && strings.TrimSpace(inst.Manifest.Events.EmitsPrefix) != "" {
			prefix = strings.TrimSpace(inst.Manifest.Events.EmitsPrefix)
		}
		_, _, _ = f.Events.Publish(events.Event{
			Type:        prefix + "spawn_failed",
			Severity:    "warn",
			Source:      "plugin:" + inst.Manifest.Name,
			Actor:       "plugin:" + inst.Manifest.Name,
			Subject:     cmp.Or(strings.TrimSpace(ev.Subject), req.Scope),
			ChannelHint: strings.TrimSpace(ev.ChannelHint),
			DedupeKey:   fmt.Sprintf("plugin-spawn-fail:%s:%s:%d", inst.Manifest.Name, cmp.Or(req.DedupeKey, req.Name), time.Now().UnixNano()),
			Title:       fmt.Sprintf("%s spawn failed (%s)", inst.Manifest.Name, req.Harness),
			Summary:     err.Error(),
			Payload: map[string]any{
				"origin_plugin": inst.Manifest.Name,
				"harness":       req.Harness,
				"scope":         req.Scope,
				"error":         err.Error(),
			},
		})
	}
}

func (f *Fleet) handlePluginTrackedPathsAction(inst plugins.InstalledPlugin, ev events.Event) {
	if f == nil || f.Agents == nil || ev.Payload == nil {
		return
	}
	raw, err := json.Marshal(ev.Payload)
	if err != nil {
		return
	}
	var body struct {
		Entries []pluginTrackedPathEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Entries) == 0 {
		return
	}
	rCfg, err := agents.LoadRoutingConfig(f.AgentConfigPath)
	if err != nil {
		return
	}
	sourceTag := "plugin:" + inst.Manifest.Name
	for _, entry := range body.Entries {
		path := strings.TrimSpace(entry.Path)
		if path == "" {
			continue
		}
		devs := append([]string(nil), entry.Devices...)
		if d := strings.TrimSpace(entry.Device); d != "" {
			devs = append(devs, d)
		}
		for _, dev := range rCfg.EffectiveDevices(devs) {
			resolved, pErr := rCfg.ResolveRepoPath(dev, path)
			if pErr != nil || resolved == "" {
				continue
			}
			repoName := cmp.Or(strings.TrimSpace(entry.RepoName), agents.RepoNameFromPath(resolved))
			_ = f.Agents.RecordPath(dev, resolved, repoName, sourceTag, false)
		}
	}
}
