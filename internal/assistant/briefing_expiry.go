package assistant

import "time"

func parseMinutesDuration(mins int) time.Duration {
	if mins <= 0 {
		return time.Minute
	}
	return time.Duration(mins) * time.Minute
}

// PruneLiveBriefingBoard enforces visible FYI TTL and board cap rules from Triage Policy.
func (e *Engine) PruneLiveBriefingBoard(now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	exp, ov, err := e.store.ExpireAndCapBriefingBoard(now, tCfg.BoardMaxItems, tCfg.OverflowMode)
	if err != nil {
		return 0
	}
	total := exp + ov
	if total > 0 {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "action": "pruned", "count": total},
		})
	}
	return total
}
