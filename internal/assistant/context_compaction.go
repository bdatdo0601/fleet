package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	CompactionStatusPending   = "pending"
	CompactionStatusCandidate = "candidate"
	CompactionStatusAdopted   = "adopted"
	CompactionStatusDiscarded = "discarded"
	CompactionStatusFailed    = "failed"

	CompactionOriginProactiveBG = "proactive_bg"
	CompactionOriginMidTurn     = "mid_turn_budget"
	CompactionOriginHandoff     = "model_handoff"
	CompactionOriginManual      = "manual"
)

// TopicCompaction records a Prepare -> Candidate -> Adopt compaction boundary for one topic.
type TopicCompaction struct {
	ID              string   `json:"id"`
	ChannelID       string   `json:"channel_id"`
	TopicID         string   `json:"topic_id"`
	ContextEpoch    int      `json:"context_epoch"`
	Origin          string   `json:"origin"`
	Status          string   `json:"status"`
	FromMsgID       int64    `json:"from_msg_id"`
	ThroughMsgID    int64    `json:"through_msg_id"`
	ThroughRunID    string   `json:"through_run_id,omitempty"`
	ThroughRunRound int      `json:"through_run_round,omitempty"`
	ParentID        string   `json:"parent_id,omitempty"`
	SummaryMarkdown string   `json:"summary_markdown"`
	OpenLoops       []string `json:"open_loops,omitempty"`
	KeyArtifacts    []string `json:"key_artifacts,omitempty"`
	SourceTokens    int      `json:"source_tokens"`
	SummaryTokens   int      `json:"summary_tokens"`
	Model           string   `json:"model,omitempty"`
	TargetModel     string   `json:"target_model,omitempty"`
	CreatedAt       string   `json:"created_at"`
	AdoptedAt       string   `json:"adopted_at,omitempty"`
}

type compactionAdoptedStepPayload struct {
	CompactionID    string   `json:"compaction_id"`
	ThroughRound    int      `json:"through_round"`
	SummaryMarkdown string   `json:"summary_markdown"`
	OpenLoops       []string `json:"open_loops,omitempty"`
}

const compactionSelectCols = `id, channel_id, topic_id, context_epoch, origin, status,
	from_msg_id, through_msg_id, through_run_id, through_run_round, parent_id,
	summary_markdown, open_loops_json, key_artifacts_json, source_tokens, summary_tokens,
	model, target_model, created_at, adopted_at`

func scanCompaction(scanner interface{ Scan(...any) error }) (TopicCompaction, error) {
	var c TopicCompaction
	var loopsRaw, artsRaw string
	if err := scanner.Scan(
		&c.ID, &c.ChannelID, &c.TopicID, &c.ContextEpoch, &c.Origin, &c.Status,
		&c.FromMsgID, &c.ThroughMsgID, &c.ThroughRunID, &c.ThroughRunRound, &c.ParentID,
		&c.SummaryMarkdown, &loopsRaw, &artsRaw, &c.SourceTokens, &c.SummaryTokens,
		&c.Model, &c.TargetModel, &c.CreatedAt, &c.AdoptedAt,
	); err != nil {
		return TopicCompaction{}, err
	}
	if strings.TrimSpace(loopsRaw) != "" {
		_ = json.Unmarshal([]byte(loopsRaw), &c.OpenLoops)
	}
	if strings.TrimSpace(artsRaw) != "" {
		_ = json.Unmarshal([]byte(artsRaw), &c.KeyArtifacts)
	}
	return c, nil
}

// CreateCompaction inserts a new compaction row (typically status=pending).
func (s *Store) CreateCompaction(c TopicCompaction) (TopicCompaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return TopicCompaction{}, errStoreClosed()
	}
	if c.ID == "" {
		c.ID = randomHexID("cmp")
	}
	c.ContextEpoch = max(c.ContextEpoch, 1)
	c.CreatedAt = cmp.Or(c.CreatedAt, registry.NowISO())
	c.Status = cmp.Or(c.Status, CompactionStatusPending)
	loopsJSON, _ := json.Marshal(c.OpenLoops)
	if len(c.OpenLoops) == 0 {
		loopsJSON = []byte("[]")
	}
	artsJSON, _ := json.Marshal(c.KeyArtifacts)
	if len(c.KeyArtifacts) == 0 {
		artsJSON = []byte("[]")
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_topic_compactions(
			id, channel_id, topic_id, context_epoch, origin, status,
			from_msg_id, through_msg_id, through_run_id, through_run_round, parent_id,
			summary_markdown, open_loops_json, key_artifacts_json, source_tokens, summary_tokens,
			model, target_model, created_at, adopted_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.ChannelID, c.TopicID, c.ContextEpoch, c.Origin, c.Status,
		c.FromMsgID, c.ThroughMsgID, c.ThroughRunID, c.ThroughRunRound, c.ParentID,
		c.SummaryMarkdown, string(loopsJSON), string(artsJSON), c.SourceTokens, c.SummaryTokens,
		c.Model, c.TargetModel, c.CreatedAt, c.AdoptedAt,
	)
	return c, err
}

// UpdateCompactionCandidate transitions a pending compaction to candidate with summary payload.
func (s *Store) UpdateCompactionCandidate(id, summary, model string, openLoops, keyArtifacts []string, summaryTokens int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	loopsJSON, _ := json.Marshal(openLoops)
	if len(openLoops) == 0 {
		loopsJSON = []byte("[]")
	}
	artsJSON, _ := json.Marshal(keyArtifacts)
	if len(keyArtifacts) == 0 {
		artsJSON = []byte("[]")
	}
	_, err := s.db.Exec(
		`UPDATE assistant_topic_compactions
		 SET status = ?, summary_markdown = ?, open_loops_json = ?, key_artifacts_json = ?, summary_tokens = ?, model = ?
		 WHERE id = ? AND status = ?`,
		CompactionStatusCandidate, summary, string(loopsJSON), string(artsJSON), summaryTokens, model, id, CompactionStatusPending,
	)
	return err
}

// FailCompaction marks a pending compaction row as failed.
func (s *Store) FailCompaction(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_topic_compactions SET status = ? WHERE id = ? AND status = ?`,
		CompactionStatusFailed, id, CompactionStatusPending,
	)
	return err
}

// DiscardCompactionCandidate marks a pending or candidate compaction discarded.
func (s *Store) DiscardCompactionCandidate(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_topic_compactions SET status = ? WHERE id = ? AND status IN ('pending', 'candidate')`,
		CompactionStatusDiscarded, id,
	)
	return err
}

// AdoptCompaction atomically adopts a candidate compaction, discards older candidates,
// and enqueues a memory extraction row when the topic is not incognito.
func (s *Store) AdoptCompaction(id string) (TopicCompaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return TopicCompaction{}, errStoreClosed()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return TopicCompaction{}, err
	}
	defer func() { _ = tx.Rollback() }()
	c, err := scanCompaction(tx.QueryRow(`SELECT `+compactionSelectCols+` FROM assistant_topic_compactions WHERE id = ?`, id))
	if err != nil {
		return TopicCompaction{}, err
	}
	if c.Status == CompactionStatusAdopted {
		return c, nil
	}
	if c.Status != CompactionStatusCandidate {
		return TopicCompaction{}, newErr("compaction must be in candidate status to adopt", 409)
	}
	now := registry.NowISO()
	if _, err := tx.Exec(
		`UPDATE assistant_topic_compactions SET status = 'discarded' WHERE topic_id = ? AND status = 'candidate' AND id != ?`,
		c.TopicID, c.ID,
	); err != nil {
		return TopicCompaction{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_topic_compactions SET status = 'adopted', adopted_at = ? WHERE id = ?`,
		now, c.ID,
	); err != nil {
		return TopicCompaction{}, err
	}
	// Enqueue durable memory extraction atomically unless the topic is incognito.
	if c.ThroughMsgID > c.FromMsgID && c.TopicID != "" {
		var incog int
		_ = tx.QueryRow(`SELECT incognito FROM assistant_topics WHERE id = ?`, c.TopicID).Scan(&incog)
		if incog == 0 {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO assistant_memory_extractions
				 (channel_id, topic_id, after_msg_id, through_msg_id, trigger_kind, intent, status, created_at, updated_at)
				 VALUES (?, ?, ?, ?, 'compaction', 'extract', 'queued', ?, ?)`,
				c.ChannelID, c.TopicID, c.FromMsgID, c.ThroughMsgID, now, now,
			); err != nil {
				return TopicCompaction{}, err
			}
		}
	}
	c.Status = CompactionStatusAdopted
	c.AdoptedAt = now
	if err := tx.Commit(); err != nil {
		return TopicCompaction{}, err
	}
	return c, nil
}

// LatestAdoptedCompaction returns the most recent adopted message-level compaction for (topicID, epoch).
func (s *Store) LatestAdoptedCompaction(topicID string, epoch int) (*TopicCompaction, error) {
	if s == nil || strings.TrimSpace(topicID) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	c, err := scanCompaction(s.db.QueryRow(
		`SELECT `+compactionSelectCols+` FROM assistant_topic_compactions
		 WHERE topic_id = ? AND context_epoch = ? AND status = 'adopted' AND through_run_id = ''
		 ORDER BY through_msg_id DESC, adopted_at DESC LIMIT 1`,
		topicID, max(epoch, 1),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// LatestCandidateCompaction returns the newest ready candidate compaction for topicID.
func (s *Store) LatestCandidateCompaction(topicID string) (*TopicCompaction, error) {
	if s == nil || strings.TrimSpace(topicID) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	c, err := scanCompaction(s.db.QueryRow(
		`SELECT `+compactionSelectCols+` FROM assistant_topic_compactions
		 WHERE topic_id = ? AND status = 'candidate' AND through_run_id = ''
		 ORDER BY through_msg_id DESC, created_at DESC LIMIT 1`,
		topicID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ListCompactions lists recent compaction records (optionally filtered to topicID).
func (s *Store) ListCompactions(topicID string, limit int) ([]TopicCompaction, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `SELECT ` + compactionSelectCols + ` FROM assistant_topic_compactions`
	var args []any
	if strings.TrimSpace(topicID) != "" {
		query += ` WHERE topic_id = ?`
		args = append(args, strings.TrimSpace(topicID))
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanCompaction, query, args...)
}

type compactionSummaryJSON struct {
	SummaryMarkdown string   `json:"summary_markdown"`
	OpenLoops       []string `json:"open_loops"`
	KeyArtifacts    []string `json:"key_artifacts"`
}

func parseCompactionSummary(raw string) compactionSummaryJSON {
	trimmed := strings.TrimSpace(raw)
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		if end := strings.LastIndexByte(trimmed, '}'); end > start {
			var parsed compactionSummaryJSON
			if json.Unmarshal([]byte(trimmed[start:end+1]), &parsed) == nil && strings.TrimSpace(parsed.SummaryMarkdown) != "" {
				return parsed
			}
		}
	}
	return compactionSummaryJSON{SummaryMarkdown: trimmed}
}

func (e *Engine) summarizeForCompaction(ctx context.Context, cfg Config, chID, topicID, inputText string) (compactionSummaryJSON, string, error) {
	sys := `You are a conversation compactor. Summarize the provided conversation span accurately so the assistant can seamlessly continue without losing facts, decisions, exact IDs, file paths, or open loops.
Return strict JSON: {"summary_markdown":"...","open_loops":["..."],"key_artifacts":["..."]}.
Keep important fleet://topic/<id>/msg/<id> pointers inline where helpful. Be concise and factual.`
	model := cmp.Or(strings.TrimSpace(cfg.Models.Observer), strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	compCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "context_compaction",
		Stream:    "compaction.summarize",
		ChannelID: chID,
		TopicID:   topicID,
	})
	raw, err := e.completeTextWithFallback(compCtx, cfg, model, sys, inputText, 2048)
	if err != nil {
		return compactionSummaryJSON{}, model, err
	}
	return parseCompactionSummary(raw), model, nil
}

// PrepareTopicCompaction builds a candidate compaction keeping min_verbatim_tail_msgs newest messages verbatim.
func (e *Engine) PrepareTopicCompaction(ctx context.Context, channelID, topicID, origin, targetModel string) (*TopicCompaction, error) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return nil, newErr("topic_id is required", 400)
	}
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return nil, err
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return nil, err
	}
	prev, _ := e.store.LatestAdoptedCompaction(topicID, ch.ContextEpoch)
	var afterID int64
	parentID := ""
	prevSummary := ""
	if prev != nil {
		afterID = prev.ThroughMsgID
		parentID = prev.ID
		prevSummary = prev.SummaryMarkdown
	}
	msgs, err := e.store.ListTopicMessagesAfterID(ch.ID, ch.ContextEpoch, topicID, afterID, 200)
	if err != nil {
		return nil, err
	}
	tailKeep := cfg.Compaction.MinVerbatimTailMsgs
	if tailKeep <= 0 {
		tailKeep = DefaultMinVerbatimTailMsgs
	}
	if origin == CompactionOriginManual && len(msgs) >= 2 {
		tailKeep = min(tailKeep, max(len(msgs)/2, 1))
	}
	if len(msgs) <= tailKeep {
		return nil, nil
	}
	toCompact := msgs[:len(msgs)-tailKeep]
	throughID := toCompact[len(toCompact)-1].ID
	var transcript strings.Builder
	if prevSummary != "" {
		transcript.WriteString("## Previous Compacted Summary\n" + prevSummary + "\n\n## New Messages\n")
	}
	for _, m := range toCompact {
		fmt.Fprintf(&transcript, "[fleet://topic/%s/msg/%d %s %s] %s\n", topicID, m.ID, m.CreatedAt, m.Role, m.Content)
	}
	srcTokens := (transcript.Len() + 3) / 4
	row, err := e.store.CreateCompaction(TopicCompaction{
		ChannelID:    ch.ID,
		TopicID:      topicID,
		ContextEpoch: ch.ContextEpoch,
		Origin:       cmp.Or(origin, CompactionOriginProactiveBG),
		Status:       CompactionStatusPending,
		FromMsgID:    afterID,
		ThroughMsgID: throughID,
		ParentID:     parentID,
		SourceTokens: srcTokens,
		TargetModel:  targetModel,
	})
	if err != nil {
		return nil, err
	}
	parsed, usedModel, sumErr := e.summarizeForCompaction(ctx, cfg, ch.ID, topicID, transcript.String())
	if sumErr != nil || strings.TrimSpace(parsed.SummaryMarkdown) == "" {
		_ = e.store.FailCompaction(row.ID)
		if sumErr != nil {
			return nil, sumErr
		}
		return nil, errors.New("compaction summary was empty")
	}
	sumTokens := (len(parsed.SummaryMarkdown) + 3) / 4
	if err := e.store.UpdateCompactionCandidate(row.ID, parsed.SummaryMarkdown, usedModel, parsed.OpenLoops, parsed.KeyArtifacts, sumTokens); err != nil {
		return nil, err
	}
	row.Status = CompactionStatusCandidate
	row.SummaryMarkdown = parsed.SummaryMarkdown
	row.OpenLoops = parsed.OpenLoops
	row.KeyArtifacts = parsed.KeyArtifacts
	row.SummaryTokens = sumTokens
	row.Model = usedModel
	return &row, nil
}

// CompactTopicNow synchronously prepares and adopts a compaction for topicID.
func (e *Engine) CompactTopicNow(ctx context.Context, topicID, origin string) (*TopicCompaction, error) {
	top, err := e.store.GetTopic(topicID)
	if err != nil {
		return nil, err
	}
	cand, err := e.PrepareTopicCompaction(ctx, top.ChannelID, top.ID, cmp.Or(origin, CompactionOriginManual), "")
	if err != nil {
		return nil, err
	}
	if cand == nil {
		return nil, newErr("not enough messages to compact yet", 400)
	}
	adopted, err := e.store.AdoptCompaction(cand.ID)
	if err != nil {
		return nil, err
	}
	e.notifyExtractor()
	e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: top.ChannelID, TopicID: top.ID, Data: map[string]any{"reason": "compacted", "topic_id": top.ID}})
	return &adopted, nil
}

func (e *Engine) maybeScheduleProactiveCompaction(ctx context.Context, cfg Config, ch Channel, topicID string, promptTokens, tailCount int) {
	if topicID == "" || !canRunBackgroundLLM(cfg) {
		return
	}
	win := ModelContextWindow(cfg, concreteDefaultChat(cfg))
	softThreshold := int(float64(win) * cfg.Compaction.SoftCompactRatio)
	proactiveTail := cfg.Compaction.ProactiveTailMsgs
	if proactiveTail <= 0 {
		proactiveTail = DefaultProactiveTailMsgs
	}
	if promptTokens < softThreshold && tailCount < proactiveTail {
		return
	}
	if cand, _ := e.store.LatestCandidateCompaction(topicID); cand != nil {
		return
	}
	e.spawnBG(ctx, observerBGTimeout, func(bgCtx context.Context) {
		if _, err := e.PrepareTopicCompaction(bgCtx, ch.ID, topicID, CompactionOriginProactiveBG, ""); err != nil {
			e.warnErr("proactive compaction failed", err, "topic_id", topicID)
		}
	})
}

// maybeAdoptCompactionBeforeTurn adopts a ready candidate (or compacts inline) when calibrated tokens exceed hard_compact_ratio.
func (e *Engine) maybeAdoptCompactionBeforeTurn(ctx context.Context, cfg Config, ch Channel, topicID, model string, msgs []ChatMessage, tools []ToolSpec) (*TopicCompaction, bool) {
	if topicID == "" {
		return nil, false
	}
	adopted, _ := e.store.LatestAdoptedCompaction(topicID, ch.ContextEpoch)
	est := estimatePromptTokens(msgs, tools)
	cal := e.store.CalibratedPromptTokens(model, calibrationRouteKey(cfg.BaseURL, model), est)
	hardThreshold := int(float64(ModelContextWindow(cfg, model)) * cfg.Compaction.HardCompactRatio)
	if cal < hardThreshold {
		return adopted, false
	}
	if cand, _ := e.store.LatestCandidateCompaction(topicID); cand != nil {
		if next, err := e.store.AdoptCompaction(cand.ID); err == nil {
			e.notifyExtractor()
			return &next, true
		}
	}
	if !canRunBackgroundLLM(cfg) {
		return adopted, false
	}
	if next, err := e.CompactTopicNow(ctx, topicID, CompactionOriginProactiveBG); err == nil && next != nil {
		return next, true
	}
	return adopted, false
}

// maybeCompactMidTurn checks calibrated token usage inside runTurnRoundsLoop and compacts older rounds atomically.
func (e *Engine) maybeCompactMidTurn(ctx context.Context, ts *turnExecState, roundNum int) bool {
	if roundNum <= 2 || !canRunBackgroundLLM(ts.cfg) {
		return false
	}
	est := estimatePromptTokens(ts.msgs, ts.tools)
	cal := e.store.CalibratedPromptTokens(ts.model, calibrationRouteKey(ts.cfg.BaseURL, ts.model), est)
	hardThreshold := int(float64(ModelContextWindow(ts.cfg, ts.model)) * ts.cfg.Compaction.HardCompactRatio)
	if cal < hardThreshold {
		return false
	}
	// Keep system message (index 0) and the last 2 messages (latest round assistant/tool exchange).
	if len(ts.msgs) <= 4 {
		return false
	}
	keepTail := 2
	for len(ts.msgs)-keepTail > 1 && ts.msgs[len(ts.msgs)-keepTail].Role == "tool" {
		keepTail++
	}
	if len(ts.msgs)-keepTail <= 2 {
		return false
	}
	middle := ts.msgs[1 : len(ts.msgs)-keepTail]
	var sb strings.Builder
	for i, m := range middle {
		fmt.Fprintf(&sb, "[msg %d role=%s] %s\n", i+1, m.Role, truncateText(formatChatMessageText(m), 1800))
	}
	parsed, usedModel, err := e.summarizeForCompaction(ctx, ts.cfg, ts.ch.ID, ts.opts.TopicID, sb.String())
	if err != nil || strings.TrimSpace(parsed.SummaryMarkdown) == "" {
		return false
	}
	compRow, _ := e.store.CreateCompaction(TopicCompaction{
		ChannelID:       ts.ch.ID,
		TopicID:         ts.opts.TopicID,
		ContextEpoch:    ts.ch.ContextEpoch,
		Origin:          CompactionOriginMidTurn,
		Status:          CompactionStatusAdopted,
		ThroughRunID:    runIDOfPtr(ts.run),
		ThroughRunRound: roundNum - 1,
		SummaryMarkdown: parsed.SummaryMarkdown,
		OpenLoops:       parsed.OpenLoops,
		KeyArtifacts:    parsed.KeyArtifacts,
		SourceTokens:    (sb.Len() + 3) / 4,
		SummaryTokens:   (len(parsed.SummaryMarkdown) + 3) / 4,
		Model:           usedModel,
		AdoptedAt:       registry.NowISO(),
	})
	if ts.run != nil && e.store != nil {
		if payload, mErr := json.Marshal(compactionAdoptedStepPayload{
			CompactionID:    compRow.ID,
			ThroughRound:    roundNum - 1,
			SummaryMarkdown: parsed.SummaryMarkdown,
			OpenLoops:       parsed.OpenLoops,
		}); mErr == nil {
			_ = e.store.RecordRunStep(RunStep{
				RunID:       ts.run.ID,
				Round:       roundNum - 1,
				Kind:        RunStepCompactionAdopted,
				CallID:      compRow.ID,
				PayloadJSON: string(payload),
			})
		}
	}
	compMsg := ChatMessage{
		Role:    "system",
		Content: "[Mid-turn compaction of earlier tool rounds]\n" + parsed.SummaryMarkdown,
	}
	rebuilt := make([]ChatMessage, 0, 2+keepTail)
	rebuilt = append(rebuilt, ts.msgs[0], compMsg)
	rebuilt = append(rebuilt, ts.msgs[len(ts.msgs)-keepTail:]...)
	ts.msgs = rebuilt
	return true
}

func runIDOfPtr(r *AssistantRun) string {
	if r == nil {
		return ""
	}
	return r.ID
}

func formatChatMessageText(m ChatMessage) string {
	switch c := m.Content.(type) {
	case string:
		return c
	default:
		if b, err := json.Marshal(c); err == nil {
			return string(b)
		}
		return ""
	}
}
