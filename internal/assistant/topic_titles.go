package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func (e *Engine) isStarted() bool {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.cancel != nil && !e.stopped
}

func shouldRefineTopicTitle(top *Topic, msgCount int, force bool) bool {
	if top == nil || top.TitleLocked || msgCount < 1 || (!force && msgCount < 2) {
		return false
	}
	if force {
		return true
	}
	if top.TitleMsgCount == 0 && !top.TitleRefined {
		return true
	}
	if top.TitleMsgCount < 4 && msgCount >= 4 {
		return true
	}
	if top.TitleMsgCount < 10 && msgCount >= 10 {
		return true
	}
	if top.TitleMsgCount < 20 && msgCount >= 20 {
		return true
	}
	return msgCount >= 32 && msgCount-top.TitleMsgCount >= 12
}

func formatTopicTitleTranscript(msgs []Message) string {
	var dialog []Message
	var silentOnly []Message
	for _, m := range msgs {
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			if isUntrustedSilentNoteSource(m.Source) {
				silentOnly = append(silentOnly, m)
			} else {
				dialog = append(dialog, m)
			}
		}
	}
	if len(dialog) == 0 {
		dialog = silentOnly
	}
	if len(dialog) > 8 {
		dialog = append(append([]Message(nil), dialog[:2]...), dialog[len(dialog)-6:]...)
	}
	var b strings.Builder
	for i, m := range dialog {
		if i == 2 && len(dialog) > 8 {
			b.WriteString("...\n")
		}
		role := "User"
		if m.Role == "assistant" {
			role = "Assistant"
		}
		text := truncateText(strings.Join(strings.Fields(stripUntrustedEventFence(m.Content)), " "), 220)
		fmt.Fprintf(&b, "%s: %s\n", role, text)
	}
	return strings.TrimSpace(b.String())
}

const (
	topicTitleRefineMaxTokens    = 1024
	topicTitleRefineTimeout      = 25 * time.Second
	topicTitleRefineErrorBackoff = 5 * time.Minute
)

func buildTopicTitlePromptFromTranscript(top Topic, transcript string, force bool) (sys, prompt string) {
	if !top.TitleRefined && top.TitleMsgCount == 0 && !force {
		sys = "Generate a concise, specific 2-4 word title (under 36 characters) summarizing this conversation topic. Avoid generic filler like 'Quick Question' or 'Help With'. Reply ONLY with the plain title (no quotes, markdown, or trailing punctuation)."
		prompt = transcript
		return sys, prompt
	}
	sys = "Review the current topic title against the conversation excerpt. If the current title still accurately captures the full topic and is concise (2-4 words, under 36 characters), reply ONLY with KEEP. Otherwise reply ONLY with a better, concise 2-4 word title under 36 characters (no quotes, markdown, or trailing punctuation)."
	prompt = fmt.Sprintf("Current title: %s\n\nConversation:\n%s", top.Title, transcript)
	return sys, prompt
}

func cleanRefinedTopicTitle(raw string) (title string, keep bool) {
	firstLine := ""
	for line := range strings.SplitSeq(raw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	cleaned := strings.Trim(strings.Join(strings.Fields(firstLine), " "), "\"'`.,:;-")
	if cleaned == "" || strings.EqualFold(cleaned, "KEEP") || strings.HasPrefix(cleaned, "{") || strings.HasPrefix(cleaned, "[") {
		return "", true
	}
	if len([]rune(cleaned)) > maxRefinedTopicTitleRunes {
		cleaned = strings.TrimRight(trimRunesAtWord(cleaned, maxRefinedTopicTitleRunes, 16), "\"'`.,:;- ")
	}
	return cleaned, cleaned == ""
}

func (e *Engine) tryStartTitleRefine(topicID string, force bool) bool {
	e.titleMu.Lock()
	defer e.titleMu.Unlock()
	if e.titleRefining == nil {
		e.titleRefining = make(map[string]bool)
	}
	if e.titleRefining[topicID] {
		return false
	}
	if !force && e.titleRefineErrAt != nil {
		if failedAt, ok := e.titleRefineErrAt[topicID]; ok && e.nowUTC().Sub(failedAt) < topicTitleRefineErrorBackoff {
			return false
		}
	}
	e.titleRefining[topicID] = true
	return true
}

func (e *Engine) finishTitleRefine(topicID string, failed bool) {
	e.titleMu.Lock()
	delete(e.titleRefining, topicID)
	if failed {
		if e.titleRefineErrAt == nil {
			e.titleRefineErrAt = make(map[string]time.Time)
		}
		e.titleRefineErrAt[topicID] = e.nowUTC()
	} else if e.titleRefineErrAt != nil {
		delete(e.titleRefineErrAt, topicID)
	}
	e.titleMu.Unlock()
}

func (e *Engine) maybeRefineTopicTitle(ctx context.Context, cfg Config, ch Channel, topicID string, force bool) {
	if !e.isStarted() || strings.TrimSpace(topicID) == "" || !canRunBackgroundLLM(cfg) {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.TitleLocked {
		return
	}
	msgCount, err := e.store.CountTopicDialogMessages(ch.ID, topicID)
	if err != nil || !shouldRefineTopicTitle(top, msgCount, force) {
		return
	}
	if !e.tryStartTitleRefine(topicID, force) {
		return
	}
	snapshot := *top
	e.spawnBG(ctx, topicTitleRefineTimeout, func(tCtx context.Context) {
		failed := false
		defer func() {
			e.finishTitleRefine(topicID, failed)
		}()
		msgs, mErr := e.store.ListMessagesByTopic(ch.ID, topicID, 30)
		if mErr != nil || len(msgs) == 0 {
			return
		}
		transcript := formatTopicTitleTranscript(msgs)
		if transcript == "" {
			return
		}
		sys, prompt := buildTopicTitlePromptFromTranscript(snapshot, transcript, force)
		rCtx := telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
			Lane:      "background",
			Module:    "topics",
			Stream:    "topics.title_refine",
			ChannelID: ch.ID,
			TopicID:   topicID,
		})
		raw, cErr := e.llm.CompleteText(rCtx, cfg, cmp.Or(cfg.Models.Fast, concreteDefaultChat(cfg)), sys, prompt, topicTitleRefineMaxTokens)
		if cErr != nil {
			failed = true
			return
		}
		cleaned, keep := cleanRefinedTopicTitle(raw)
		refined := true
		patch := TopicPatch{
			TitleRefined:  &refined,
			TitleMsgCount: &msgCount,
		}
		changedTitle := false
		if !keep && !strings.EqualFold(cleaned, snapshot.Title) {
			newSlug := makeTopicSlugBase(cleaned)
			patch.Title = &cleaned
			patch.Slug = &newSlug
			changedTitle = true
		}
		if _, uErr := e.store.UpdateTopic(topicID, patch); uErr == nil && changedTitle {
			e.publishEvent(StreamEvent{
				Type:      "topics_updated",
				ChannelID: ch.ID,
				TopicID:   topicID,
			})
		}
	})
}
