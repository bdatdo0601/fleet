package core

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
)

func (f *Fleet) wireEvents() {
	if f.Agents != nil && f.Broker != nil {
		f.Agents.SetOnlineDevicesFn(f.Broker.OnlineDevices)
	}
	if f.Events == nil {
		return
	}
	if f.Agents != nil {
		f.Agents.SetOnTransition(f.publishAgentTransition)
		f.Agents.SetOnProgress(f.publishAgentProgress)
		f.Agents.SetOnWatchTriggered(f.publishAssistantWatch)
		f.Agents.SetOnUsage(f.publishUsageThreshold)
		f.Agents.SetOnHealth(f.publishDeviceHealth)
	}
	if f.Curator != nil {
		f.Curator.SetOnEvent(f.publishCuratorEvent)
	}
}

func (f *Fleet) publishAgentProgress(sess agents.Session) {
	if f.Assistant != nil {
		f.Assistant.PublishSessionProgress(sess)
	}
}

func (f *Fleet) publishAgentTransition(ev agents.StateTransition) {
	if !ev.StateChanged {
		return
	}
	if f.Assistant != nil {
		f.Assistant.PublishAttentionUpdated("agent", ev.SessionID, ev.NewState)
	}
	if f.Events == nil {
		return
	}
	if ev.NewState == "working" && !agents.IsWaitingState(ev.OldState) {
		return
	}
	sev := "info"
	if agents.IsWaitingState(ev.NewState) {
		sev = "warn"
	}
	label := cmp.Or(ev.Name, ev.SessionID)
	summary := fmt.Sprintf("%s (%s on %s) -> %s", label, ev.Harness, ev.Device, ev.NewState)
	if ev.Summary != "" {
		summary += " — " + ev.Summary
	}
	_, _, _ = f.Events.Publish(events.Event{
		Type:      "agent.transition",
		Severity:  sev,
		Source:    "agents",
		Actor:     ev.SessionID,
		Subject:   ev.SessionID,
		DedupeKey: fmt.Sprintf("tr:%s:%s:%s:%d", ev.SessionID, ev.NewState, ev.ChangedAt, time.Now().UTC().UnixNano()),
		Title:     fmt.Sprintf("Agent %s: %s", label, ev.NewState),
		Summary:   summary,
		Payload: map[string]any{
			"origin_trusted": isTrustedAdminDevice(f.Registry, ev.Device),
			"session_id":     ev.SessionID,
			"device":         ev.Device,
			"harness":        ev.Harness,
			"backend":        ev.Backend,
			"name":           ev.Name,
			"title":          ev.Title,
			"repo":           ev.Repo,
			"branch":         ev.Branch,
			"cwd":            ev.CWD,
			"old_state":      ev.OldState,
			"new_state":      ev.NewState,
			"close_reason":   ev.CloseReason,
			"pending_action": ev.PendingAction,
			"summary":        ev.Summary,
			"git_status":     ev.GitStatus,
			"git_diff_stat":  ev.GitDiffStat,
			"last_assistant": ev.LastAssistant,
			"live_progress":  ev.LiveProgress,
			"changed_at":     ev.ChangedAt,
		},
	})
}

func (f *Fleet) publishAssistantWatch(w agents.Watch, ev agents.StateTransition) {
	if f.Events == nil || w.WatcherDevice != agents.AssistantDevice {
		return
	}
	channelID, ok := agents.ParseAssistantTarget(w.WatcherSession)
	if !ok {
		channelID = "fleet-ops"
	}
	sev := "info"
	if agents.IsWaitingState(ev.NewState) {
		sev = "warn"
	}
	label := cmp.Or(ev.Name, ev.SessionID)
	payload := map[string]any{
		"origin_trusted": isTrustedAdminDevice(f.Registry, ev.Device),
		"watch_id":       w.ID,
		"session_id":     ev.SessionID,
		"device":         ev.Device,
		"harness":        ev.Harness,
		"backend":        ev.Backend,
		"name":           ev.Name,
		"repo":           ev.Repo,
		"branch":         ev.Branch,
		"cwd":            ev.CWD,
		"old_state":      ev.OldState,
		"new_state":      ev.NewState,
		"close_reason":   ev.CloseReason,
		"pending_action": ev.PendingAction,
		"summary":        ev.Summary,
		"git_status":     ev.GitStatus,
		"git_diff_stat":  ev.GitDiffStat,
		"last_assistant": ev.LastAssistant,
		"live_progress":  ev.LiveProgress,
	}
	if w.TopicID != "" {
		payload["topic_id"] = w.TopicID
	}
	_, _, _ = f.Events.Publish(events.Event{
		Type:        "agent.watch",
		Severity:    sev,
		Source:      "agents",
		Actor:       ev.SessionID,
		Subject:     ev.SessionID,
		ChannelHint: channelID,
		DedupeKey:   fmt.Sprintf("watch:%s:%s:%d", w.ID, ev.NewState, time.Now().UTC().UnixNano()),
		Title:       fmt.Sprintf("Watched agent %s: %s", label, ev.NewState),
		Summary:     fmt.Sprintf("Watched %s session %s (%s on %s) transitioned to %s.", ev.Harness, label, ev.SessionID, ev.Device, ev.NewState),
		Payload:     payload,
	})
}

func maxWindowBucket(windows []agents.UsageWindow, label string) int {
	for _, w := range windows {
		if w.Label != label {
			continue
		}
		if w.UsedPercent >= 95 {
			return 95
		}
		if w.UsedPercent >= 85 {
			return 85
		}
	}
	return 0
}

func (f *Fleet) publishUsageThreshold(prev *agents.HarnessUsage, cur agents.HarnessUsage) {
	if f.Events == nil || cur.Status != "ok" {
		return
	}
	for _, w := range cur.Windows {
		bucket := 0
		sev := "warn"
		if w.UsedPercent >= 95 {
			bucket = 95
			sev = "critical"
		} else if w.UsedPercent >= 85 {
			bucket = 85
		}
		if bucket == 0 {
			continue
		}
		if sev == "critical" && !isTrustedAdminDevice(f.Registry, cur.Device) {
			// Usage values are self-reported; a non-admin device must not raise critical alerts.
			sev = "warn"
		}
		if prev != nil && maxWindowBucket(prev.Windows, w.Label) >= bucket {
			continue
		}
		_, _, _ = f.Events.Publish(events.Event{
			Type:      "usage.threshold",
			Severity:  sev,
			Source:    "usage",
			Actor:     cur.Device,
			Subject:   cur.Harness + ":" + w.Label,
			DedupeKey: fmt.Sprintf("usage:%s:%s:%d:%s", cur.Harness, w.Label, bucket, w.ResetsAt),
			Title:     fmt.Sprintf("%s %s quota at %.0f%%", cur.Harness, w.Label, w.UsedPercent),
			Summary:   fmt.Sprintf("%s %s usage reached %.0f%% (resets %s)", cur.Harness, w.Label, w.UsedPercent, cmp.Or(w.ResetsAt, "soon")),
			Payload: map[string]any{
				"harness":      cur.Harness,
				"device":       cur.Device,
				"label":        w.Label,
				"used_percent": w.UsedPercent,
				"resets_at":    w.ResetsAt,
				"threshold":    bucket,
			},
		})
	}
}

func (f *Fleet) publishCuratorEvent(kind, scope, key, detail string) {
	if f.Events == nil {
		return
	}
	evType := "memory." + kind
	sev := "info"
	if kind == "curator_failed" {
		sev = "error"
	}
	_, _, _ = f.Events.Publish(events.Event{
		Type:      evType,
		Severity:  sev,
		Source:    "memory",
		Subject:   scope + "/" + key,
		DedupeKey: fmt.Sprintf("mem:%s:%s:%s:%d", kind, scope, key, time.Now().UTC().Unix()/60),
		Title:     fmt.Sprintf("Memory %s: %s/%s", strings.ReplaceAll(kind, "_", " "), scope, key),
		Summary:   detail,
		Payload: map[string]any{
			"kind":   kind,
			"scope":  scope,
			"key":    key,
			"detail": detail,
		},
	})
}

func (f *Fleet) publishDeviceHealth(prev *agents.DeviceHealthReport, cur agents.DeviceHealthReport) {
	if f.Events == nil {
		return
	}
	prevCodes := map[string]bool{}
	if prev != nil {
		for _, it := range prev.Issues {
			prevCodes[it.Code] = true
		}
	}
	var alertIssues []agents.HealthIssue
	var codes []string
	var summaries []string
	allRepaired := true
	hasError := false
	for _, it := range cur.Issues {
		if !it.AutoRepaired && prevCodes[it.Code] {
			continue
		}
		alertIssues = append(alertIssues, it)
		codes = append(codes, it.Code)
		if !it.AutoRepaired {
			allRepaired = false
		}
		if it.Severity == "error" {
			hasError = true
		}
		if it.Summary != "" {
			summaries = append(summaries, it.Code+": "+it.Summary)
		} else {
			summaries = append(summaries, it.Code)
		}
	}
	bucket := time.Now().UTC().Unix() / 300
	if len(alertIssues) > 0 {
		sev := "warn"
		if hasError && isTrustedAdminDevice(f.Registry, cur.Device) {
			sev = "error"
		}
		title := fmt.Sprintf("%s degraded: %s", cur.Device, strings.Join(codes, ", "))
		if allRepaired {
			title = fmt.Sprintf("%s auto-repaired: %s", cur.Device, strings.Join(codes, ", "))
		}
		_, _, _ = f.Events.Publish(events.Event{
			Type:      "infra.device_degraded",
			Severity:  sev,
			Source:    "sync",
			Actor:     cur.Device,
			Subject:   "device:" + cur.Device,
			DedupeKey: fmt.Sprintf("devhealth:%s:%s:%d", cur.Device, strings.Join(codes, ","), bucket),
			Title:     title,
			Summary:   strings.Join(summaries, "; "),
			Payload: map[string]any{
				"device":     cur.Device,
				"status":     cur.Status,
				"issues":     alertIssues,
				"checked_at": cur.CheckedAt,
			},
		})
		return
	}
	if prev != nil && prev.Status == "degraded" && cur.Status == "ok" {
		_, _, _ = f.Events.Publish(events.Event{
			Type:      "infra.device_recovered",
			Severity:  "info",
			Source:    "sync",
			Actor:     cur.Device,
			Subject:   "device:" + cur.Device,
			DedupeKey: fmt.Sprintf("devhealth-ok:%s:%d", cur.Device, bucket),
			Title:     fmt.Sprintf("%s health recovered", cur.Device),
			Summary:   fmt.Sprintf("All previously degraded features on %s are now healthy.", cur.Device),
			Payload: map[string]any{
				"device":     cur.Device,
				"checked_at": cur.CheckedAt,
			},
		})
	}
}
