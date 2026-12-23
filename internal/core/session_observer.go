package core

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func formatSessionDigest(d *agents.TurnDigest) string {
	if d == nil {
		return ""
	}
	var parts []string
	if s := strings.TrimSpace(d.UserPrompt); s != "" {
		parts = append(parts, "prompt: "+s)
	}
	if s := strings.TrimSpace(d.FinalAssistant); s != "" {
		parts = append(parts, "reply: "+s)
	}
	if len(d.FilesModified) > 0 {
		parts = append(parts, "files: "+strings.Join(d.FilesModified, ", "))
	}
	return strings.Join(parts, " | ")
}

func buildSessionDeltaTranscript(evts []agents.SessionEvent, afterSeq int64, digestText string) (string, int64, int) {
	var (
		sb         strings.Builder
		maxSeq     = afterSeq
		deltaCount int
	)
	for _, ev := range evts {
		if ev.ID <= afterSeq {
			continue
		}
		if ev.ID > maxSeq {
			maxSeq = ev.ID
		}
		summary := strings.TrimSpace(ev.Summary)
		if summary == "" {
			continue
		}
		fmt.Fprintf(&sb, "[%s %s] %s\n", ev.CreatedAt, ev.Kind, summary)
		deltaCount++
	}
	if deltaCount == 0 && afterSeq == 0 && digestText != "" {
		fmt.Fprintf(&sb, "[digest] %s\n", digestText)
		return sb.String(), 1, 1
	}
	return sb.String(), maxSeq, deltaCount
}

func sessionScope(sess agents.Session) string {
	if slug := memory.NormalizeSlug(cmp.Or(sess.Repo, sess.CWD), 80); slug != "" {
		if ns, err := memory.NormalizeScope("repo:" + slug); err == nil {
			return ns
		}
	}
	return "global"
}

// ObserveCodingSession distills new transcript deltas from a coding-agent session
// (claude, codex, antigravity) into repo-scoped Mastra observations in memory.db.
func (f *Fleet) ObserveCodingSession(ctx context.Context, sess agents.Session) (int, error) {
	if f == nil || f.Memory == nil || f.Reflector == nil || f.Agents == nil {
		return 0, nil
	}
	sid := strings.TrimSpace(sess.SessionID)
	if sid == "" || strings.HasPrefix(sid, "assistant:") {
		return 0, nil
	}
	pol, err := f.Memory.GetPolicy()
	if err != nil {
		return 0, err
	}
	if !pol.Enabled {
		return 0, nil
	}

	afterSeq, err := f.Memory.LatestSourceSeq("agent_session", sid)
	if err != nil {
		return 0, err
	}
	digestText := formatSessionDigest(sess.LastDigest)

	_, evts, evErr := f.Agents.ListSessionEvents(sid, nil, 40)
	if evErr != nil && digestText == "" {
		return 0, nil
	}
	transcript, maxSeq, deltaCount := buildSessionDeltaTranscript(evts, afterSeq, digestText)
	if deltaCount == 0 || maxSeq <= afterSeq {
		return 0, nil
	}

	if art, aErr := f.ReadSessionArtifact(ctx, InternalAdminCaller(), sid, "transcript", "", false, 12, 6000); aErr == nil && strings.TrimSpace(art.Content) != "" {
		transcript += "\nTranscript excerpt:\n" + memory.TruncateRunes(strings.TrimSpace(art.Content), 5000)
	}

	obs, err := f.Reflector.ObserveTranscript(ctx, memory.ObserveInput{
		Scope:      sessionScope(sess),
		SourceKind: "agent_session",
		SourceID:   sid,
		AfterSeq:   afterSeq,
		ThroughSeq: maxSeq,
		Transcript: transcript,
	})
	if err != nil {
		return 0, err
	}
	return len(obs), nil
}

// ObserveRecentCodingSessions scans active and recently closed coding sessions and records new observations.
func (f *Fleet) ObserveRecentCodingSessions(ctx context.Context, limit int) (int, error) {
	return f.observeRecentCodingSessions(ctx, limit, time.Time{})
}

func (f *Fleet) observeRecentCodingSessions(ctx context.Context, limit int, startBefore time.Time) (int, error) {
	if f == nil || f.Agents == nil || f.Memory == nil || f.Reflector == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 20
	}
	sessions, err := f.Agents.ListSessions("", "", "", "", true)
	if err != nil {
		return 0, err
	}
	return observeSessionBatch(ctx, sessions, limit, startBefore, f.ObserveCodingSession)
}

func observeSessionBatch(ctx context.Context, sessions []agents.Session, limit int, startBefore time.Time, observe func(context.Context, agents.Session) (int, error)) (int, error) {
	total := 0
	count := 0
	for _, s := range sessions {
		if count >= limit || (!startBefore.IsZero() && !time.Now().Before(startBefore)) {
			break
		}
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		switch strings.ToLower(strings.TrimSpace(s.State)) {
		case "idle", "closed", "waiting_process", "waiting_question":
		default:
			continue
		}
		n, oErr := observe(ctx, s)
		if oErr == nil && n > 0 {
			total += n
		}
		count++
	}
	return total, nil
}

// StartCodingSessionObserver periodically observes idle/completed coding-agent sessions into memory.db.
func (f *Fleet) StartCodingSessionObserver(ctx context.Context) {
	if f == nil || f.Reflector == nil || f.Agents == nil {
		return
	}
	go func() {
		const interval = 4 * time.Minute
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Stop starting sessions halfway through the interval. Each in-flight
				// session keeps its own artifact (20s) and reflector HTTP (90s)
				// timeouts, even when earlier sessions took most of the window.
				_, _ = f.observeRecentCodingSessions(ctx, 12, time.Now().Add(interval/2))
			}
		}
	}()
}
