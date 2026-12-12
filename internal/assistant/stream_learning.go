package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	streamPrefsVaultRelPath   = "_agent/memory/STREAM_PREFS.md"
	streamPrefsMaxChars       = 1500
	streamPrefsMaxTokens      = 2048
	streamLearnRequestTimeout = 45 * time.Second
	streamLearnBaseCooldown   = 15 * time.Minute
	streamLearnMaxCooldown    = 2 * time.Hour
)

func streamLearnCooldown(failStreak int) time.Duration {
	if failStreak <= 0 {
		return streamLearnBaseCooldown
	}
	return min(streamLearnBaseCooldown<<min(failStreak, 3), streamLearnMaxCooldown)
}

func (e *Engine) recordStreamLearnResult(now time.Time, ok bool) {
	if e == nil {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if !now.IsZero() && now.After(e.lastStreamLearnAt) {
		e.lastStreamLearnAt = now
	}
	if ok {
		e.streamLearnFailStreak = 0
		return
	}
	e.streamLearnFailStreak++
}

// StreamFeedback aggregates user escalation, dismissal, and mute signals per normalized event pattern.
type StreamFeedback struct {
	PatternKey       string   `json:"pattern_key"`
	Category         string   `json:"category"`
	EventType        string   `json:"event_type"`
	EscalatedCount   int      `json:"escalated_count"`
	DismissedCount   int      `json:"dismissed_count"`
	MutedCount       int      `json:"muted_count"`
	PreferredChannel string   `json:"preferred_channel,omitempty"`
	SamplePrompts    []string `json:"sample_prompts,omitempty"`
	LastActionAt     string   `json:"last_action_at"`
	DistilledAt      string   `json:"distilled_at,omitempty"`
}

func streamPatternKey(category, evType, repo, channel, subject string) string {
	head := strings.ToLower(cmp.Or(strings.TrimSpace(evType), strings.TrimSpace(category), "other"))
	if r := strings.ToLower(strings.TrimSpace(repo)); r != "" {
		return head + "|repo:" + r
	}
	if ch := strings.ToLower(strings.TrimSpace(channel)); ch != "" {
		return head + "|channel:" + ch
	}
	if subj := strings.ToLower(strings.TrimSpace(subject)); subj != "" {
		return head + "|subject:" + truncateText(subj, 80)
	}
	return head
}

// RecordStreamFeedback records one user escalation, dismissal, or mute signal for stream preference learning.
func (s *Store) RecordStreamFeedback(patternKey, category, evType, action, channel, userPrompt, nowISO string) error {
	cleanKey := strings.ToLower(strings.TrimSpace(patternKey))
	if cleanKey == "" {
		return nil
	}
	cleanNow := cmp.Or(nowISO, registry.NowISO())
	cleanCat := strings.ToLower(strings.TrimSpace(category))
	cleanType := strings.ToLower(strings.TrimSpace(evType))
	cleanCh := ""
	if ch := normalizeChannelIDValue(channel); ch == "general" || ch == "work" {
		cleanCh = ch
	}
	cleanPrompt := truncateText(strings.TrimSpace(userPrompt), 180)

	var escDelta, disDelta, muteDelta int
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "escalate":
		escDelta = 1
	case "dismiss":
		disDelta = 1
	case "mute":
		muteDelta = 1
	default:
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var esc, dis, mute int
	var prevCh, promptsJSON string
	err := s.db.QueryRow(
		`SELECT escalated_count, dismissed_count, muted_count, preferred_channel, sample_prompts_json FROM assistant_stream_feedback WHERE pattern_key = ?`,
		cleanKey,
	).Scan(&esc, &dis, &mute, &prevCh, &promptsJSON)
	var prompts []string
	if err == nil && strings.TrimSpace(promptsJSON) != "" {
		_ = json.Unmarshal([]byte(promptsJSON), &prompts)
	}
	if cleanPrompt != "" {
		prompts = append(prompts, cleanPrompt)
		if len(prompts) > 5 {
			prompts = prompts[len(prompts)-5:]
		}
	}
	promptsBytes, _ := json.Marshal(prompts)
	if len(prompts) == 0 {
		promptsBytes = []byte("[]")
	}
	prefCh := cmp.Or(cleanCh, prevCh)
	if err != nil {
		_, insErr := s.db.Exec(
			`INSERT INTO assistant_stream_feedback(pattern_key, category, event_type, escalated_count, dismissed_count, muted_count, preferred_channel, sample_prompts_json, last_action_at, distilled_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
			cleanKey, cleanCat, cleanType, escDelta, disDelta, muteDelta, prefCh, string(promptsBytes), cleanNow,
		)
		return insErr
	}
	_, uErr := s.db.Exec(
		`UPDATE assistant_stream_feedback SET category = COALESCE(NULLIF(?, ''), category), event_type = COALESCE(NULLIF(?, ''), event_type),
		 escalated_count = escalated_count + ?, dismissed_count = dismissed_count + ?, muted_count = muted_count + ?,
		 preferred_channel = ?, sample_prompts_json = ?, last_action_at = ? WHERE pattern_key = ?`,
		cleanCat, cleanType, escDelta, disDelta, muteDelta, prefCh, string(promptsBytes), cleanNow, cleanKey,
	)
	return uErr
}

// ListStreamFeedback lists aggregated feedback patterns ordered by most recent action.
func (s *Store) ListStreamFeedback(limit int) ([]StreamFeedback, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT pattern_key, category, event_type, escalated_count, dismissed_count, muted_count, preferred_channel, sample_prompts_json, last_action_at, distilled_at
		 FROM assistant_stream_feedback ORDER BY last_action_at DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StreamFeedback
	for rows.Next() {
		var f StreamFeedback
		var promptsJSON string
		if sErr := rows.Scan(&f.PatternKey, &f.Category, &f.EventType, &f.EscalatedCount, &f.DismissedCount, &f.MutedCount, &f.PreferredChannel, &promptsJSON, &f.LastActionAt, &f.DistilledAt); sErr != nil {
			return nil, sErr
		}
		if strings.TrimSpace(promptsJSON) != "" {
			_ = json.Unmarshal([]byte(promptsJSON), &f.SamplePrompts)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CountUndistilledFeedback returns how many feedback patterns changed since the last distillation pass.
func (s *Store) CountUndistilledFeedback() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_stream_feedback WHERE distilled_at = '' OR last_action_at > distilled_at`).Scan(&n)
	return n
}

// MarkStreamFeedbackDistilled stamps distilled_at on all feedback rows.
func (s *Store) MarkStreamFeedbackDistilled(nowISO string) error {
	cleanNow := cmp.Or(nowISO, registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_stream_feedback SET distilled_at = ?`, cleanNow)
	return err
}

func isProtectedStreamEvent(ev events.Event) bool {
	if ev.Severity == "critical" {
		return true
	}
	if conv, ok := extractConversationPayload(ev); ok && conv.IsDelegation {
		return true
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	return evType == "agent.watch" || evType == "agent.handoff"
}

func (e *Engine) streamSalienceBias(ev events.Event) (bias float64, preferredChannel string) {
	if e == nil || e.store == nil {
		return 0, ""
	}
	cat, repo, _, _ := inferDigestCategoryAndMeta([]events.Event{ev})
	ch := strings.TrimSpace(strVal(ev.Payload["channel_id"]))
	candKeys := []string{
		streamPatternKey(cat, ev.Type, repo, ch, ev.Subject),
		streamPatternKey(cat, "", repo, ch, ev.Subject),
	}
	list, err := e.store.ListStreamFeedback(60)
	if err != nil || len(list) == 0 {
		return 0, ""
	}
	byKey := make(map[string]StreamFeedback, len(list))
	for _, f := range list {
		byKey[f.PatternKey] = f
	}
	for _, k := range candKeys {
		f, ok := byKey[k]
		if !ok {
			continue
		}
		pos := float64(f.EscalatedCount) * 0.5
		neg := float64(f.DismissedCount+f.MutedCount) * 0.4
		if isProtectedStreamEvent(ev) {
			neg = 0
		}
		bias = max(-2.0, min(2.0, pos-neg))
		return bias, f.PreferredChannel
	}
	return 0, ""
}

func (e *Engine) loadLearnedStreamPrefs() string {
	if e == nil || e.eventStream == nil {
		return ""
	}
	v, err := e.vault()
	if err != nil {
		return ""
	}
	_, absPath, pErr := v.ResolveRel(streamPrefsVaultRelPath)
	if pErr != nil {
		return ""
	}
	info, sErr := os.Stat(absPath)
	if sErr != nil {
		return ""
	}
	mod := info.ModTime()
	e.eventStream.prefsMu.Lock()
	defer e.eventStream.prefsMu.Unlock()
	if !e.eventStream.prefsLoadedAt.IsZero() && e.eventStream.prefsModTime.Equal(mod) {
		return e.eventStream.prefsText
	}
	raw, rErr := v.ReadFile(streamPrefsVaultRelPath)
	if rErr != nil {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if !NonEmptyBody(trimmed) {
		trimmed = ""
	} else {
		trimmed = truncateText(trimmed, streamPrefsMaxChars)
	}
	e.eventStream.prefsText = trimmed
	e.eventStream.prefsModTime = mod
	e.eventStream.prefsLoadedAt = time.Now()
	return trimmed
}

// recordTopicCurationFeedback records one-way topic curation signals (merge/reassign/archive_unused)
// for future STREAM_PREFS.md distillation without emitting back into HandleBusEvent.
func (e *Engine) recordTopicCurationFeedback(action, channelID, title, detail string) {
	if e == nil || e.store == nil {
		return
	}
	cleanAct := strings.ToLower(strings.TrimSpace(action))
	if cleanAct == "" {
		return
	}
	fbAction := "escalate"
	if cleanAct == "archive_unused" {
		fbAction = "dismiss"
	}
	cleanCh := cmp.Or(strings.ToLower(strings.TrimSpace(channelID)), "general")
	key := "topic_curation|" + cleanAct + "|channel:" + cleanCh
	summary := strings.TrimSpace(fmt.Sprintf("%s %q: %s", cleanAct, truncateText(title, 60), truncateText(detail, 100)))
	_ = e.store.RecordStreamFeedback(key, "topic_curation", "topic."+cleanAct, fbAction, cleanCh, summary, registry.NowISO())
}

// DistillStreamPreferences condenses accumulated user event feedback and reflections into _agent/memory/STREAM_PREFS.md.
func (e *Engine) DistillStreamPreferences(ctx context.Context, now time.Time) (bool, error) {
	if e == nil || e.store == nil || e.llm == nil {
		return false, nil
	}
	if e.store.CountUndistilledFeedback() == 0 {
		return false, nil
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		return false, nil
	}
	model := cmp.Or(strings.TrimSpace(rtCfg.Models.Reflector), strings.TrimSpace(rtCfg.Models.Fast), strings.TrimSpace(rtCfg.Models.DefaultChat))
	if model == "" {
		return false, nil
	}
	v, vErr := e.vault()
	if vErr != nil {
		return false, vErr
	}
	feedback, fErr := e.store.ListStreamFeedback(40)
	if fErr != nil || len(feedback) == 0 {
		return false, fErr
	}
	existing, _ := v.ReadFile(streamPrefsVaultRelPath)
	reflections, _ := v.ReadFile("_agent/memory/REFLECTIONS.md")

	fbJSON, _ := json.Marshal(feedback)
	sysPrompt := `Maintain a concise, plain-Markdown list of event-filtering preferences for Fleet's Event Filter Stream (under 1400 chars).
Merge existing STREAM_PREFS.md, user escalation/dismissal/mute counts, and any event-routing hints from REFLECTIONS.md.
State concrete rules like:
- Escalate vs keep in Digest
- Preferred channel (#general vs #work)
- User focus patterns from sample_prompts
Never invent rules with 0 evidence. Output ONLY Markdown.`
	userPrompt := fmt.Sprintf("## Existing STREAM_PREFS.md\n%s\n\n## Feedback Stats\n%s\n\n## REFLECTIONS.md\n%s",
		truncateText(existing, 1200), string(fbJSON), truncateText(reflections, 1200))

	tCtx, cancel := context.WithTimeout(ctx, streamLearnRequestTimeout)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.stream_learning",
	})
	out, cErr := e.completeTextWithFallback(tCtx, rtCfg, model, sysPrompt, userPrompt, streamPrefsMaxTokens)
	if cErr != nil {
		e.recordStreamLearnResult(now, false)
		return false, cErr
	}
	cleaned := strings.TrimSpace(out)
	if cleaned == "" {
		e.recordStreamLearnResult(now, false)
		return false, errors.New("empty distilled stream preferences")
	}
	cleaned = truncateText(cleaned, streamPrefsMaxChars) + "\n"
	if _, wErr := v.WriteFile(streamPrefsVaultRelPath, cleaned); wErr != nil {
		e.recordStreamLearnResult(now, false)
		return false, wErr
	}
	if e.eventStream != nil {
		e.eventStream.prefsMu.Lock()
		e.eventStream.prefsLoadedAt = time.Time{}
		e.eventStream.prefsMu.Unlock()
	}
	_ = e.store.MarkStreamFeedbackDistilled(formatTimerUTC(now.UTC()))
	e.recordStreamLearnResult(now, true)
	return true, nil
}

// GetStreamPreferences returns the current contents of _agent/memory/STREAM_PREFS.md.
func (e *Engine) GetStreamPreferences() (string, error) {
	if e == nil {
		return "", newErr("assistant unavailable", 503)
	}
	v, err := e.vault()
	if err != nil {
		return "", err
	}
	raw, rErr := v.ReadFile(streamPrefsVaultRelPath)
	if rErr != nil {
		if errors.Is(rErr, os.ErrNotExist) {
			return "", nil
		}
		return "", rErr
	}
	return raw, nil
}

// SaveStreamPreferences writes _agent/memory/STREAM_PREFS.md and resets the eventStream cache.
func (e *Engine) SaveStreamPreferences(content string) (string, error) {
	if e == nil {
		return "", newErr("assistant unavailable", 503)
	}
	v, err := e.vault()
	if err != nil {
		return "", err
	}
	clean := strings.TrimSpace(content)
	if clean != "" {
		clean = truncateText(clean, streamPrefsMaxChars) + "\n"
	}
	if _, wErr := v.WriteFile(streamPrefsVaultRelPath, clean); wErr != nil {
		return "", wErr
	}
	if e.eventStream != nil {
		e.eventStream.prefsMu.Lock()
		e.eventStream.prefsLoadedAt = time.Time{}
		e.eventStream.prefsMu.Unlock()
	}
	return clean, nil
}
