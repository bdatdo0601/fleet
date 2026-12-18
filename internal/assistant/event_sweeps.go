package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func inQuietHours(cfg EventsConfig, now time.Time) bool {
	startMin, ok1 := parseHHMM(cfg.QuietHoursStart)
	endMin, ok2 := parseHHMM(cfg.QuietHoursEnd)
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	loc := time.Local
	if strings.EqualFold(cfg.Timezone, "UTC") {
		loc = time.UTC
	} else if cfg.Timezone != "" && !strings.EqualFold(cfg.Timezone, "Local") {
		if l, err := time.LoadLocation(cfg.Timezone); err == nil {
			loc = l
		}
	}
	localNow := now.In(loc)
	curMin := localNow.Hour()*60 + localNow.Minute()
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	return curMin >= startMin || curMin < endMin
}

type sweepAgentSnapshot struct {
	SessionID       string                 `json:"session_id"`
	Device          string                 `json:"device"`
	Harness         string                 `json:"harness"`
	Name            string                 `json:"name"`
	Repo            string                 `json:"repo"`
	Branch          string                 `json:"branch"`
	CWD             string                 `json:"cwd"`
	State           string                 `json:"state"`
	StateChangedAt  string                 `json:"state_changed_at"`
	StateAgeSeconds int                    `json:"state_age_seconds"`
	UpdatedAt       string                 `json:"updated_at"`
	Summary         string                 `json:"summary"`
	GitDiffStat     string                 `json:"git_diff_stat"`
	GitRemoteURL    string                 `json:"git_remote_url,omitempty"`
	ExternalLinks   []events.EventLink     `json:"external_links,omitempty"`
	TurnCount       int                    `json:"turn_count"`
	PendingAction   map[string]string      `json:"pending_action,omitempty"`
	LiveProgress    *attentionLiveProgress `json:"live_progress,omitempty"`
	LastDigest      *struct {
		FinalAssistant string `json:"final_assistant"`
	} `json:"last_digest,omitempty"`
}

func (e *Engine) listSweepAgentSnapshots() ([]sweepAgentSnapshot, error) {
	if e == nil || e.deps == nil {
		return nil, nil
	}
	raw, err := e.deps.ListAgents("", "", "", "", false)
	if err != nil || raw == nil {
		return nil, err
	}
	b, mErr := json.Marshal(raw)
	if mErr != nil {
		return nil, mErr
	}
	var snaps []sweepAgentSnapshot
	if err := json.Unmarshal(b, &snaps); err != nil {
		return nil, err
	}
	return snaps, nil
}

func (e *Engine) runEventSweeps(_ context.Context, now time.Time, tickCount int) {
	if e == nil || e.deps == nil {
		return
	}
	e.deps.SweepStaleAgents(now)

	cfg := e.Config()
	if cfg.Events.Enabled != nil && !*cfg.Events.Enabled {
		return
	}
	snaps, _ := e.listSweepAgentSnapshots()
	e.sweepWaitingAgentsFromSnapshots(cfg.Events, snaps, now)
	if tickCount%120 == 1 {
		e.sweepExpiringCerts(now)
	}
	if tickCount%720 == 0 {
		e.pruneOldDigestsAndDecisions(now)
	}
}

func (e *Engine) pruneOldDigestsAndDecisions(now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	_, _ = e.store.PruneOldDigests(now, tCfg.DigestRetentionDays)
	_, _ = e.store.PruneOldBriefings(now, tCfg.BriefingRetentionDays)
	_, _ = e.store.PruneExpiredTriageRules(now)
}

func nowOrNowUTC() time.Time {
	return time.Now().UTC()
}

func (e *Engine) ensureWaitingAlertedLoadedLocked() {
	if e.waitingAlertedLoaded {
		return
	}
	e.waitingAlertedLoaded = true
	if e.waitingAlerted == nil {
		e.waitingAlerted = make(map[string]string)
	}
	if e.store == nil {
		return
	}
	raw, ok, err := e.store.GetMeta(metaKeyWaitingAgentAlerted)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return
	}
	var saved map[string]string
	if json.Unmarshal([]byte(raw), &saved) == nil {
		for k, v := range saved {
			if _, exists := e.waitingAlerted[k]; !exists && v != "" {
				e.waitingAlerted[k] = v
			}
		}
	}
}

func (e *Engine) persistWaitingAlertedLocked(now time.Time) {
	if e.store == nil {
		return
	}
	cutoff := now.UTC().Add(-7 * 24 * time.Hour)
	pruned := make(map[string]string, len(e.waitingAlerted))
	for sid, stamp := range e.waitingAlerted {
		if stamp == "" {
			continue
		}
		if ts := parseStoreTimestampUTC(stamp, time.Time{}); !ts.IsZero() && ts.Before(cutoff) {
			delete(e.waitingAlerted, sid)
			continue
		}
		pruned[sid] = stamp
	}
	raw, err := json.Marshal(pruned)
	if err == nil {
		_ = e.store.SetMeta(metaKeyWaitingAgentAlerted, string(raw))
	}
}

func (e *Engine) sweepWaitingAgentsFromSnapshots(cfg EventsConfig, snaps []sweepAgentSnapshot, now time.Time) {
	dwell := time.Duration(max(cfg.WaitingDwellMinutes, 1)) * time.Minute
	for _, s := range snaps {
		if s.State != "waiting_permission" && s.State != "waiting_question" {
			continue
		}
		refTimeStr := cmp.Or(s.StateChangedAt, s.UpdatedAt)
		refTime, pErr := time.Parse(time.RFC3339, refTimeStr)
		if pErr != nil || now.Sub(refTime) < dwell {
			continue
		}
		stamp := refTimeStr
		e.routerMu.Lock()
		e.ensureWaitingAlertedLoadedLocked()
		prevStamp := e.waitingAlerted[s.SessionID]
		watchAlertedAt := e.waitingWatchAlerted[s.SessionID]
		if prevStamp == stamp || (!watchAlertedAt.IsZero() && !watchAlertedAt.Before(refTime.Add(-5*time.Second))) {
			if e.waitingAlerted[s.SessionID] != stamp {
				e.waitingAlerted[s.SessionID] = stamp
				e.persistWaitingAlertedLocked(now)
			}
			e.routerMu.Unlock()
			continue
		}
		e.waitingAlerted[s.SessionID] = stamp
		e.persistWaitingAlertedLocked(now)
		e.routerMu.Unlock()

		lastAsst := ""
		if s.LastDigest != nil {
			lastAsst = strings.TrimSpace(s.LastDigest.FinalAssistant)
		}
		detail := strings.TrimSpace(s.Summary)
		if detail == "" {
			detail = strings.TrimSpace(s.PendingAction["detail"])
		}
		if detail == "" && lastAsst != "" {
			detail = truncateText(strings.Join(strings.Fields(lastAsst), " "), 180)
		}
		label := cmp.Or(s.Name, s.SessionID)
		payload := map[string]any{
			"origin_trusted": false,
			"session_id":     s.SessionID,
			"device":         s.Device,
			"harness":        s.Harness,
			"name":           s.Name,
			"repo":           s.Repo,
			"branch":         s.Branch,
			"state":          s.State,
			"since":          refTimeStr,
			"turn_count":     s.TurnCount,
		}
		if s.Summary != "" {
			payload["summary"] = s.Summary
		}
		if lastAsst != "" {
			payload["last_assistant"] = lastAsst
		}
		if s.GitDiffStat != "" {
			payload["git_diff_stat"] = s.GitDiffStat
		}
		if len(s.PendingAction) > 0 {
			payload["pending_action"] = s.PendingAction
		}
		if s.GitRemoteURL != "" {
			payload["git_remote_url"] = s.GitRemoteURL
		}
		canonRepo := cmp.Or(events.CanonicalRepoFromRemoteURL(s.GitRemoteURL), s.Repo)
		_, _, _ = e.deps.PublishEvent(events.Event{
			Type:      "agent.waiting_dwell",
			Severity:  "warn",
			Source:    "assistant_sweep",
			Actor:     s.SessionID,
			Subject:   s.SessionID,
			DedupeKey: fmt.Sprintf("dwell:%s:%s", s.SessionID, stamp),
			Title:     fmt.Sprintf("Agent waiting %dm+: %s", int(now.Sub(refTime).Minutes()), label),
			Summary:   strings.TrimSpace(fmt.Sprintf("%s (%s on %s) has been stuck in %s since %s. %s", label, s.Harness, s.Device, s.State, refTimeStr, detail)),
			Links:     s.ExternalLinks,
			Entity: &events.EventEntity{
				SessionID: s.SessionID,
				Repo:      canonRepo,
				Branch:    s.Branch,
				Device:    s.Device,
				Harness:   s.Harness,
				State:     s.State,
			},
			Payload: payload,
		})
	}
}

func (e *Engine) sweepExpiringCerts(now time.Time) {
	health, err := e.deps.SystemHealth()
	if err != nil || health == nil {
		return
	}
	today := now.UTC().Format("2006-01-02")
	if rawList, ok := health["expiring_device_certs"].([]map[string]any); ok {
		for _, item := range rawList {
			name, _ := item["name"].(string)
			notAfter, _ := item["not_after"].(string)
			e.publishCertExpiryEvent("device:"+name, name, notAfter, today, now)
		}
	}
	if tlsMap, ok := health["tls"].(map[string]any); ok {
		domain, _ := tlsMap["domain"].(string)
		if certMap, ok := tlsMap["cert"].(map[string]any); ok {
			notAfter, _ := certMap["not_after"].(string)
			if expAt, pErr := time.Parse(time.RFC3339, notAfter); pErr == nil && expAt.Sub(now) <= 14*24*time.Hour {
				e.publishCertExpiryEvent("tls:"+domain, domain, notAfter, today, now)
			}
		}
	}
}

func (e *Engine) publishCertExpiryEvent(subject, label, notAfter, today string, now time.Time) {
	key := subject + ":" + today
	e.routerMu.Lock()
	if e.certAlerted[subject] == key {
		e.routerMu.Unlock()
		return
	}
	e.certAlerted[subject] = key
	e.routerMu.Unlock()

	sev := "warn"
	if exp, err := time.Parse(time.RFC3339, notAfter); err == nil && exp.Sub(now) <= 3*24*time.Hour {
		sev = "critical"
	}
	_, _, _ = e.deps.PublishEvent(events.Event{
		Type:      "infra.cert_expiring",
		Severity:  sev,
		Source:    "assistant_sweep",
		Subject:   subject,
		DedupeKey: "certexp:" + key,
		Title:     fmt.Sprintf("Certificate expiring soon: %s", label),
		Summary:   fmt.Sprintf("%s expires at %s.", label, notAfter),
		Payload:   map[string]any{"subject": subject, "not_after": notAfter},
	})
}
