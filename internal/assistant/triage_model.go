package assistant

import (
	"cmp"
	"strings"
)

func resolveTriageModel(cfg Config, tCfg EventTriageConfig) string {
	if explicit := strings.TrimSpace(tCfg.Model); explicit != "" {
		return explicit
	}
	if fast := strings.TrimSpace(cfg.Models.Fast); fast != "" && fast != DefaultFastModel {
		return fast
	}
	if strings.TrimSpace(cfg.APIKey) != "" {
		return DefaultTriageModel
	}
	return cmp.Or(strings.TrimSpace(cfg.Models.Fast), strings.TrimSpace(cfg.Models.DefaultChat))
}

func resolveCompactionModel(cfg Config, tCfg EventTriageConfig) string {
	if explicit := strings.TrimSpace(tCfg.CompactionModel); explicit != "" {
		return explicit
	}
	return cmp.Or(resolveTriageModel(cfg, tCfg), DefaultTriageCompactionModel)
}

func resolveResearchModel(cfg Config, tCfg EventTriageConfig) string {
	if explicit := strings.TrimSpace(tCfg.ResearchModel); explicit != "" {
		return explicit
	}
	return cmp.Or(resolveTriageModel(cfg, tCfg), DefaultTriageResearchModel)
}

func fallbackPriorityScoreForPacket(pkt DigestPacket, urgency string) int {
	sev := strings.ToLower(strings.TrimSpace(pkt.Severity))
	if sev == "critical" || sev == "error" {
		return 85
	}
	if pkt.PacketSummary != nil {
		switch pkt.PacketSummary.SignalHint {
		case "blocker":
			return 80
		case "request":
			return 72
		}
	}
	if sev == "warn" || sev == "warning" || strings.EqualFold(strings.TrimSpace(urgency), "action") {
		return 65
	}
	return 35
}

func buildActiveBriefingPromptViews(activeBriefings []BriefingItem) []map[string]any {
	if len(activeBriefings) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(activeBriefings))
	for _, b := range activeBriefings {
		bv := map[string]any{
			"id":             b.ID,
			"category":       b.Category,
			"subject":        b.Subject,
			"headline":       b.Headline,
			"summary":        truncateText(b.Summary, 360),
			"state":          b.State,
			"urgency":        b.Urgency,
			"priority_score": b.PriorityScore,
			"digest_count":   b.DigestCount,
			"trusted":        b.Trusted,
			"updated_at":     b.UpdatedAt,
		}
		if b.TraceKey != "" {
			bv["trace_key"] = b.TraceKey
		}
		if b.GroupKey != "" {
			bv["group_key"] = b.GroupKey
		}
		if b.LiveStatus != "" {
			bv["live_status"] = b.LiveStatus
		}
		if len(b.Facts) > 0 {
			bv["facts"] = b.Facts
		}
		if len(b.OpenLoops) > 0 {
			bv["open_loops"] = b.OpenLoops
		}
		if b.WatchCondition != "" {
			if cleanWatch := polishBriefingWatchCondition(b.WatchCondition); cleanWatch != "" {
				bv["watch_condition"] = cleanWatch
			}
		}
		if b.GroupLabel != "" {
			bv["group_label"] = b.GroupLabel
		}
		if len(b.Tracks) > 0 {
			trackViews := make([]map[string]any, 0, len(b.Tracks))
			for _, tr := range b.Tracks {
				tv := map[string]any{
					"id":     tr.ID,
					"kind":   tr.Kind,
					"label":  tr.Label,
					"status": tr.Status,
				}
				if tr.StatusLine != "" {
					tv["status_line"] = tr.StatusLine
				}
				if tr.SessionID != "" {
					tv["session_id"] = tr.SessionID
				}
				if tr.Repo != "" {
					tv["repo"] = tr.Repo
				}
				if tr.Branch != "" {
					tv["branch"] = tr.Branch
				}
				trackViews = append(trackViews, tv)
			}
			bv["tracks"] = trackViews
		}
		if len(b.AttachedSessions) > 0 {
			bv["attached_sessions"] = b.AttachedSessions
		}
		if len(b.ExternalLinks) > 0 {
			bv["external_links"] = b.ExternalLinks
		}
		if len(b.EntityKeys) > 0 {
			bv["entity_keys"] = b.EntityKeys
		}
		out = append(out, bv)
	}
	return out
}

func classifyPriorBriefingClosure(prior *BriefingItem) string {
	if prior == nil {
		return ""
	}
	by := strings.ToLower(strings.TrimSpace(prior.ResolvedBy))
	reason := strings.ToLower(strings.TrimSpace(prior.ResolutionReason))
	switch {
	case prior.State == BriefingStateAcknowledged || by == "user_ack":
		return "user_acknowledged"
	case by == "user_mute_thread":
		return "user_muted_thread"
	case by == "user_noise" || strings.HasPrefix(by, "rule:"):
		return "user_noise"
	case by == "user" || reason == "cleared_from_board":
		return "user_acknowledged"
	case prior.State == BriefingStateDismissed:
		return "user_noise"
	case prior.State == BriefingStateExpired:
		return "expired"
	default:
		return "auto_resolved"
	}
}

func buildPriorClosedBriefingView(prior *BriefingItem) map[string]any {
	if prior == nil {
		return nil
	}
	return map[string]any{
		"id":                prior.ID,
		"trace_key":         prior.TraceKey,
		"state":             prior.State,
		"closure_kind":      classifyPriorBriefingClosure(prior),
		"headline":          prior.Headline,
		"summary":           truncateText(prior.Summary, 200),
		"facts":             prior.Facts,
		"resolution_reason": prior.ResolutionReason,
		"resolved_by":       prior.ResolvedBy,
		"resolved_at":       prior.ResolvedAt,
	}
}
