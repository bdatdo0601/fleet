package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	ExtractionTriggerCompaction = "compaction"
	ExtractionTriggerTopicClose = "topic_close"
	ExtractionTriggerIdle       = "idle"
	ExtractionTriggerExplicit   = "explicit"
	ExtractionTriggerReset      = "reset"

	ExtractionStatusQueued  = "queued"
	ExtractionStatusRunning = "running"
	ExtractionStatusDone    = "done"
	ExtractionStatusFailed  = "failed"
	ExtractionStatusSkipped = "skipped"

	observerCheckInterval = 5 * time.Minute
	observerBGTimeout     = 90 * time.Second
)

// MemoryExtractionJob represents one queued extraction span in assistant_memory_extractions.
type MemoryExtractionJob struct {
	ID             int64  `json:"id"`
	ChannelID      string `json:"channel_id"`
	TopicID        string `json:"topic_id"`
	AfterMsgID     int64  `json:"after_msg_id"`
	ThroughMsgID   int64  `json:"through_msg_id"`
	TriggerKind    string `json:"trigger_kind"`
	Intent         string `json:"intent"`
	Instruction    string `json:"instruction,omitempty"`
	Status         string `json:"status"`
	Attempts       int    `json:"attempts"`
	LastError      string `json:"last_error,omitempty"`
	ExtractedCount int    `json:"extracted_count"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

func canRunBackgroundLLM(cfg Config) bool {
	return strings.TrimSpace(cfg.APIKey) != "" || strings.TrimSpace(cfg.APIKeyOPRef) != "" || cfg.LocalLLM.Enabled
}

func hasSubstantiveMessages(msgs []Message) bool {
	if len(msgs) < 2 {
		return false
	}
	var hasUser, hasAssistant bool
	var chars int
	for _, m := range msgs {
		trimmed := strings.TrimSpace(m.Content)
		if trimmed == "" {
			continue
		}
		chars += len(trimmed)
		switch m.Role {
		case "user":
			hasUser = true
		case "assistant":
			hasAssistant = true
		}
	}
	if hasUser && hasAssistant {
		return chars >= 20
	}
	return chars >= 80
}

func parseMessageTime(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func (e *Engine) logExtractor(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "%s assistant memory-extractor: "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

func (e *Engine) notifyExtractor() {
	if e == nil || e.extractorNotifyCh == nil {
		return
	}
	select {
	case e.extractorNotifyCh <- struct{}{}:
	default:
	}
}

func (s *Store) MaxTopicMessageID(topicID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var id sql.NullInt64
	_ = s.db.QueryRow(`SELECT MAX(id) FROM assistant_messages WHERE topic_id = ?`, strings.TrimSpace(topicID)).Scan(&id)
	if id.Valid {
		return id.Int64
	}
	return 0
}

// EnqueueMemoryExtraction idempotently adds a durable extraction job for non-incognito topics.
func (s *Store) EnqueueMemoryExtraction(channelID, topicID string, afterMsgID, throughMsgID int64, triggerKind, intent, instruction string) (MemoryExtractionJob, error) {
	topID := strings.TrimSpace(topicID)
	if topID == "" || throughMsgID <= afterMsgID {
		return MemoryExtractionJob{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return MemoryExtractionJob{}, errStoreClosed()
	}
	var incog int
	if err := s.db.QueryRow(`SELECT incognito FROM assistant_topics WHERE id = ?`, topID).Scan(&incog); err == nil && incog != 0 {
		return MemoryExtractionJob{}, nil
	}
	now := registry.NowISO()
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	trig := cmp.Or(strings.TrimSpace(triggerKind), ExtractionTriggerIdle)
	it := cmp.Or(strings.TrimSpace(intent), "extract")
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO assistant_memory_extractions
		 (channel_id, topic_id, after_msg_id, through_msg_id, trigger_kind, intent, instruction, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?)`,
		ch, topID, afterMsgID, throughMsgID, trig, it, strings.TrimSpace(instruction), now, now,
	)
	if err != nil {
		return MemoryExtractionJob{}, err
	}
	return s.getExtractionJobByKeyLocked(topID, afterMsgID, throughMsgID, trig)
}

func scanExtractionJob(scanner interface{ Scan(...any) error }) (MemoryExtractionJob, error) {
	var j MemoryExtractionJob
	err := scanner.Scan(
		&j.ID, &j.ChannelID, &j.TopicID, &j.AfterMsgID, &j.ThroughMsgID,
		&j.TriggerKind, &j.Intent, &j.Instruction, &j.Status, &j.Attempts,
		&j.LastError, &j.ExtractedCount, &j.CreatedAt, &j.UpdatedAt,
	)
	return j, err
}

const extractionSelectCols = `id, channel_id, topic_id, after_msg_id, through_msg_id, trigger_kind, intent, instruction, status, attempts, last_error, extracted_count, created_at, updated_at`

func (s *Store) getExtractionJobByKeyLocked(topicID string, afterID, throughID int64, triggerKind string) (MemoryExtractionJob, error) {
	return scanExtractionJob(s.db.QueryRow(
		`SELECT `+extractionSelectCols+` FROM assistant_memory_extractions
		 WHERE topic_id = ? AND after_msg_id = ? AND through_msg_id = ? AND trigger_kind = ?`,
		topicID, afterID, throughID, triggerKind,
	))
}

// ListMemoryExtractions returns recent extraction queue jobs.
func (s *Store) ListMemoryExtractions(status string, limit int) ([]MemoryExtractionJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + extractionSelectCols + ` FROM assistant_memory_extractions`
	var args []any
	if st := strings.TrimSpace(status); st != "" {
		q += ` WHERE status = ?`
		args = append(args, st)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanExtractionJob, q, args...)
}

// CountPendingMemoryExtractions returns queued/running extraction count.
func (s *Store) CountPendingMemoryExtractions() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var cnt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_memory_extractions WHERE status IN ('queued', 'running')`).Scan(&cnt)
	return cnt
}

// ClaimNextMemoryExtraction atomically claims one queued job.
func (s *Store) ClaimNextMemoryExtraction() (*MemoryExtractionJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	j, err := scanExtractionJob(tx.QueryRow(
		`SELECT ` + extractionSelectCols + ` FROM assistant_memory_extractions WHERE status = 'queued' ORDER BY id ASC LIMIT 1`,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := registry.NowISO()
	j.Status = ExtractionStatusRunning
	j.Attempts++
	j.UpdatedAt = now
	if _, err := tx.Exec(
		`UPDATE assistant_memory_extractions SET status = 'running', attempts = ?, updated_at = ? WHERE id = ?`,
		j.Attempts, now, j.ID,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

// FinishMemoryExtraction sets the terminal or retried state of an extraction job.
func (s *Store) FinishMemoryExtraction(id int64, status, lastErr string, extractedCount int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_memory_extractions SET status = ?, last_error = ?, extracted_count = ?, updated_at = ? WHERE id = ?`,
		status, truncateText(lastErr, 500), extractedCount, registry.NowISO(), id,
	)
	return err
}

// SetMemoryExtractionStatus allows Retry/Skip controls from the Memory UI.
func (s *Store) SetMemoryExtractionStatus(id int64, status string) error {
	st := strings.ToLower(strings.TrimSpace(status))
	if st != ExtractionStatusQueued && st != ExtractionStatusSkipped {
		return newErr("status must be queued or skipped", 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_memory_extractions SET status = ?, last_error = '', updated_at = ? WHERE id = ?`,
		st, registry.NowISO(), id,
	)
	return err
}

func (s *Store) ListTopicMessagesRange(topicID string, afterID, throughID int64) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	rows, err := s.db.Query(
		`SELECT `+messageSelectCols+` FROM assistant_messages
		 WHERE topic_id = ? AND id > ? AND id <= ? AND role IN ('user', 'assistant')
		 ORDER BY id ASC LIMIT 200`,
		strings.TrimSpace(topicID), afterID, throughID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Message
	for rows.Next() {
		raw, err := scanMessageRaw(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, raw.decode())
	}
	return out, rows.Err()
}

type extractedMemoryItem struct {
	Scope          string  `json:"scope"`
	Key            string  `json:"key"`
	Kind           string  `json:"kind"`
	Tier           string  `json:"tier"`
	Summary        string  `json:"summary"`
	Body           string  `json:"body"`
	EvidenceMsgIDs []int64 `json:"evidence_msg_ids"`
}

func parseExtractedMemories(raw string) []extractedMemoryItem {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	start := strings.IndexByte(trimmed, '[')
	end := strings.LastIndexByte(trimmed, ']')
	if start >= 0 && end > start {
		var items []extractedMemoryItem
		if json.Unmarshal([]byte(trimmed[start:end+1]), &items) == nil {
			return items
		}
	}
	if objStart := strings.IndexByte(trimmed, '{'); objStart >= 0 {
		if objEnd := strings.LastIndexByte(trimmed, '}'); objEnd > objStart {
			var wrap struct {
				Memories []extractedMemoryItem `json:"memories"`
			}
			if json.Unmarshal([]byte(trimmed[objStart:objEnd+1]), &wrap) == nil {
				return wrap.Memories
			}
		}
	}
	return nil
}

func recordAssistantTopicObservation(v2 MemoryV2Deps, chID, topicID string, msgs []Message, items []extractedMemoryItem) {
	if len(msgs) == 0 {
		return
	}
	obsBody := make([]string, 0, len(items))
	for _, it := range items {
		if s := strings.TrimSpace(cmp.Or(it.Summary, it.Body)); s != "" {
			obsBody = append(obsBody, s)
		}
	}
	if len(obsBody) == 0 {
		return
	}
	obsScope := "assistant"
	if chSlug := memory.NormalizeSlug(chID, 80); chSlug != "" && chSlug != "general" {
		obsScope = "channel:" + chSlug
	}
	_, _, _ = v2.MemoryAddObservation(memory.ObservationParams{
		Scope:      obsScope,
		SourceKind: "assistant_topic",
		SourceID:   topicID,
		Priority:   "med",
		Body:       strings.Join(obsBody, "; "),
		AfterSeq:   msgs[0].ID,
		ThroughSeq: msgs[len(msgs)-1].ID,
	})
}

func (e *Engine) extractMemoriesFromTranscript(ctx context.Context, cfg Config, chID, topicID, instruction string, msgs []Message) (int, error) {
	v2, ok := e.deps.(MemoryV2Deps)
	if !ok {
		return 0, errors.New("memory v2 deps unavailable")
	}
	if pol, pErr := v2.MemoryPolicy(); pErr == nil && !pol.Enabled {
		return 0, nil
	}
	msgByID := make(map[int64]Message, len(msgs))
	var sb strings.Builder
	for _, m := range msgs {
		msgByID[m.ID] = m
		fmt.Fprintf(&sb, "[msg_id=%d %s %s] %s\n", m.ID, m.CreatedAt, m.Role, m.Content)
	}
	sys := fmt.Sprintf(`Extract ONLY durable, reusable long-term memories from the transcript as a JSON array.
Each element: {"scope":"assistant|channel:%s|project:<slug>|global","key":"short-slug","kind":"preference|constraint|decision|procedure|project|commitment|person","summary":"<=180 chars","body":"concise durable fact","evidence_msg_ids":[123]}.
Omit ephemeral chatter, tool noise, and secrets. Return [] if nothing durable occurred.`, chID)
	if strings.TrimSpace(instruction) != "" {
		sys += "\nExplicit user instruction: " + strings.TrimSpace(instruction)
	}
	model := cmp.Or(strings.TrimSpace(cfg.Models.Observer), strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	extCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "memory_extractor",
		Stream:    "memory_extractor.extract",
		ChannelID: chID,
		TopicID:   topicID,
	})
	raw, err := e.completeTextWithFallback(extCtx, cfg, model, sys, sb.String(), 2048)
	if err != nil {
		return 0, err
	}
	items := parseExtractedMemories(raw)
	if len(items) == 0 {
		return 0, nil
	}
	recordAssistantTopicObservation(v2, chID, topicID, msgs, items)
	writes := make([]memory.ReconcileWrite, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Key) == "" || strings.TrimSpace(it.Body) == "" {
			continue
		}
		sc := cmp.Or(strings.TrimSpace(it.Scope), "assistant")
		var evs []memory.AddEvidenceParams
		for _, mid := range it.EvidenceMsgIDs {
			if m, found := msgByID[mid]; found {
				evs = append(evs, memory.AddEvidenceParams{
					SourceKind: "assistant_topic",
					ChannelID:  chID,
					TopicID:    topicID,
					AfterSeq:   mid,
					ThroughSeq: mid,
					Excerpt:    truncateText(strings.TrimSpace(m.Content), 300),
				})
			}
		}
		writes = append(writes, memory.ReconcileWrite{
			Scope:    sc,
			Key:      it.Key,
			Kind:     cmp.Or(strings.TrimSpace(it.Kind), "project"),
			Summary:  it.Summary,
			Body:     it.Body,
			Source:   "assistant_extract",
			Reason:   "extracted_from_topic",
			Evidence: evs,
		})
	}
	if len(writes) == 0 {
		return 0, nil
	}
	res, err := v2.MemoryReconcile(writes)
	if err != nil {
		return 0, err
	}
	applied := 0
	for _, r := range res {
		if r.Action == "created" || r.Action == "updated" {
			applied++
		}
	}
	return applied, nil
}

// RunMemoryExtractor drains queued extraction jobs from assistant_memory_extractions.
func (e *Engine) RunMemoryExtractor(ctx context.Context, maxJobs int) (int, error) {
	if maxJobs <= 0 {
		maxJobs = 10
	}
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return 0, err
	}
	if !canRunBackgroundLLM(cfg) {
		return 0, nil
	}
	processed := 0
	for range maxJobs {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return processed, ctxErr
		}
		job, claimErr := e.store.ClaimNextMemoryExtraction()
		if claimErr != nil {
			return processed, claimErr
		}
		if job == nil {
			break
		}
		// Double-check incognito gate before reading or sending to LLM.
		if top, tErr := e.store.GetTopic(job.TopicID); tErr == nil && top != nil && top.Incognito {
			_ = e.store.FinishMemoryExtraction(job.ID, ExtractionStatusSkipped, "incognito topic", 0)
			continue
		}
		msgs, err := e.store.ListTopicMessagesRange(job.TopicID, job.AfterMsgID, job.ThroughMsgID)
		if err != nil {
			_ = e.store.FinishMemoryExtraction(job.ID, ExtractionStatusFailed, err.Error(), 0)
			continue
		}
		if !hasSubstantiveMessages(msgs) && job.TriggerKind != ExtractionTriggerExplicit {
			_ = e.store.FinishMemoryExtraction(job.ID, ExtractionStatusSkipped, "no substantive messages", 0)
			continue
		}
		count, extErr := e.extractMemoriesFromTranscript(ctx, cfg, job.ChannelID, job.TopicID, job.Instruction, msgs)
		if extErr != nil {
			_ = e.store.FinishMemoryExtraction(job.ID, ExtractionStatusFailed, extErr.Error(), 0)
			e.logExtractor("job %d (topic=%s) failed: %v", job.ID, job.TopicID, extErr)
			continue
		}
		_ = e.store.FinishMemoryExtraction(job.ID, ExtractionStatusDone, "", count)
		processed++
	}
	return processed, nil
}

func (e *Engine) enqueueTopicExtractionAsync(channelID, topicID, triggerKind string) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.Incognito {
		return
	}
	maxID := e.store.MaxTopicMessageID(topicID)
	if maxID <= 0 {
		return
	}
	afterID := e.store.lastExtractedMsgID(topicID)
	if maxID <= afterID {
		return
	}
	if _, err := e.store.EnqueueMemoryExtraction(channelID, topicID, afterID, maxID, triggerKind, "extract", ""); err == nil {
		e.notifyExtractor()
	}
}

func (s *Store) lastExtractedMsgID(topicID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var maxID sql.NullInt64
	_ = s.db.QueryRow(
		`SELECT MAX(through_msg_id) FROM assistant_memory_extractions WHERE topic_id = ? AND status IN ('queued', 'running', 'done')`,
		strings.TrimSpace(topicID),
	).Scan(&maxID)
	if maxID.Valid {
		return maxID.Int64
	}
	return 0
}

func (e *Engine) maybeEnqueueIdleTopicExtractions(cfg Config, now time.Time) {
	if cfg.ObserverIdleMinutes <= 0 || !canRunBackgroundLLM(cfg) || e.store == nil {
		return
	}
	idleAfter := time.Duration(cfg.ObserverIdleMinutes) * time.Minute
	topics, err := e.store.ListAllOngoingTopics(200)
	if err != nil {
		return
	}
	for _, t := range topics {
		if t.Incognito {
			continue
		}
		ts, ok := parseMessageTime(t.UpdatedAt)
		if !ok || now.Sub(ts) < idleAfter {
			continue
		}
		e.enqueueTopicExtractionAsync(t.ChannelID, t.ID, ExtractionTriggerIdle)
	}
}

func (s *Store) ListAllOngoingTopics(limit int) ([]Topic, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	return queryStoreRows(s, scanTopic, `SELECT `+topicSelectCols+` FROM assistant_topics WHERE status = 'ongoing' ORDER BY updated_at ASC LIMIT ?`, limit)
}

func (e *Engine) runMemoryExtractorLoop(ctx context.Context) {
	defer e.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.extractorNotifyCh:
			_, _ = e.RunMemoryExtractor(ctx, 10)
		}
	}
}

func (e *Engine) completeTextWithFallback(ctx context.Context, cfg Config, primaryModel, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	out, err := e.llm.CompleteText(ctx, cfg, primaryModel, sysPrompt, userPrompt, maxTokens)
	if err == nil && strings.TrimSpace(out) != "" {
		return out, nil
	}
	primaryErr := err
	if primaryErr == nil {
		primaryErr = errors.New("model returned empty content")
	}
	fallbacks := []string{strings.TrimSpace(cfg.Models.Fast), strings.TrimSpace(concreteDefaultChat(cfg))}
	seen := map[string]bool{strings.TrimSpace(primaryModel): true, "": true}
	for _, fb := range fallbacks {
		if seen[fb] {
			continue
		}
		seen[fb] = true
		fbCtx := ctx
		if meta, ok := telemetry.InferenceMetaFromContext(ctx); ok {
			meta.IsFallback = true
			fbCtx = telemetry.WithInferenceMeta(ctx, meta)
		}
		fbOut, fbErr := e.llm.CompleteText(fbCtx, cfg, fb, sysPrompt, userPrompt, maxTokens)
		if fbErr == nil && strings.TrimSpace(fbOut) != "" {
			e.logExtractor("fallback model %s succeeded after %s failed (%v)", fb, cmp.Or(primaryModel, "default"), primaryErr)
			return fbOut, nil
		}
	}
	return "", primaryErr
}
