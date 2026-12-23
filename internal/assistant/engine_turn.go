package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

type ephemeralToolResult struct {
	CallID   string
	ToolName string
	ArgsJSON string
	Content  string
}

type turnOptions struct {
	EventID                 int64
	TopicID                 string
	ReplyToID               int64
	UserMessageID           int64
	ReferencedTopicIDs      []string
	PrecomputedFrontierProb *float64
	RetryReplaceMsgID       int64
	TrackGrant              bool
	AutoApprove             bool
	SandboxMode             string
	NotifyOnDone            bool
	TriggerSource           string
	ReplyToDiscord          bool
	TriggerActor            string
	TriggerDigestID         string
	TriggerEventIDs         []int64
	EventType               string
	TriggerUserText         string
	ProactiveDecision       string
	TurnStartedAt           time.Time
	ReplyToExternalID       string
	EphemeralUserPrompt     string
	EphemeralToolResult     *ephemeralToolResult
	InitialWidgets          []WidgetPayload
	ClientContext           *ClientContext
	TopicResolvedInTurn     bool
	QueuedBehindReply       bool
	TurnAlert               *TurnAlertOverride
	CriticalSystemAlert     bool
	ReassignCount           int
	InboxPayload            map[string]any
	ResumeRunID             string
	ResumeRunRound          int
	ResumeSkipCallID        string
	UntrustedEvent          bool
	UntrustedEventSet       bool
	UntrustedEvents         []UntrustedEventRef
	DisableHostTools        bool
	FinalizeRunState        *AssistantRun
	FinalizeRunStatus       string
	PauseRunState           *AssistantRun
	Lane                    string
	Visibility              string
	ApprovalPolicy          string
	RequiredTool            string
	TargetDigestIDs         []string
	EscalateOnBlock         bool
}

type turnRoute struct {
	Model          string
	CleanText      string
	BypassHITL     bool
	NotifyOnDone   bool
	Escalate       *frontierEscalationArgs
	BorderlineProb float64
	UsedGrant      *FrontierGrant
}

func (e *Engine) streamTurnRound(
	ctx context.Context,
	cfg Config,
	chID, topicID, activeKey, model string,
	eventID int64,
	roundNum int,
	msgs []ChatMessage,
	tools []ToolSpec,
	canBeSilent, silentVisibility bool,
) (ChatTurnResult, error) {
	runID := e.activeRunID(activeKey, eventID)
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Round = roundNum
		r.Phase = "thinking"
		r.ToolName = ""
		r.ActiveTools = nil
	})
	streamed := false
	streamingOpen := !canBeSilent
	var deltaBuf strings.Builder
	onDelta := func(delta string) {
		if delta == "" {
			return
		}
		if !streamingOpen {
			deltaBuf.WriteString(delta)
			cur := deltaBuf.String()
			if len(cur) <= 24 && couldMatchSilentPrefix(cur) {
				return
			}
			streamingOpen = true
			delta = cur
			deltaBuf.Reset()
		}
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Text = appendBoundedText(r.Text, delta, maxRunTextStoredBytes)
			if !streamed {
				r.Phase = "streaming"
			}
		})
		streamed = true
		if !silentVisibility {
			e.publishEvent(StreamEvent{
				Type:      "run.delta",
				RunID:     runID,
				ChannelID: chID,
				TopicID:   topicID,
				Data: map[string]any{
					"kind":  "text",
					"delta": delta,
					"round": roundNum,
				},
			})
		}
	}
	onReasoning := func(rDelta string) {
		if rDelta == "" {
			return
		}
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Reasoning = appendBoundedText(r.Reasoning, rDelta, maxReasoningStoredBytes)
		})
		if !silentVisibility {
			e.publishEvent(StreamEvent{
				Type:      "run.delta",
				RunID:     runID,
				ChannelID: chID,
				TopicID:   topicID,
				Data: map[string]any{
					"kind":  "reasoning",
					"delta": rDelta,
					"round": roundNum,
				},
			})
		}
	}
	return e.llm.StreamChat(ctx, cfg, model, msgs, tools, onDelta, onReasoning)
}

func (e *Engine) runAgentTurn(ctx context.Context, cfg Config, ch Channel, source, userText, explicitModel string, opts turnOptions) error {
	if !opts.UntrustedEventSet && isUntrustedEventSource(source) {
		opts.UntrustedEvent = true
		opts.UntrustedEventSet = true
	}
	run, crashRequeued, runErr := e.acquireTurnRun(ch, opts)
	if runErr != nil {
		return runErr
	}
	if run != nil && run.Status == RunStatusCompleted {
		return nil
	}

	existingSteps, excludeMsgIDs := e.loadRunStepsForTurn(run, crashRequeued, opts)

	var skills []Skill
	if v, err := e.vault(); err == nil && v != nil {
		skills, _ = v.ListSkills()
	}
	tail, queuedBehindReply, err := e.loadTurnTail(ch, source, opts, excludeMsgIDs)
	if err != nil {
		return err
	}
	opts.QueuedBehindReply = queuedBehindReply

	directCrashResume := run != nil && crashRequeued && opts.ResumeRunID == ""
	route, escalated, err := e.resolveTurnRouteForRun(ctx, cfg, ch, source, userText, explicitModel, tail, skills, opts, run, directCrashResume)
	if err != nil || escalated {
		return err
	}
	if route.NotifyOnDone {
		opts.NotifyOnDone = true
	}
	model := route.Model
	if opts.TurnStartedAt.IsZero() {
		opts.TurnStartedAt = time.Now()
	}

	disableHostTools := opts.DisableHostTools || isBackgroundTurnSource(source)
	msgs := e.prepareTurnMessages(ctx, cfg, ch, tail, source, userText, opts)
	tools := e.buildTurnToolsForDecision(ctx, ch.ID, opts, disableHostTools)
	msgs = e.applyTurnCompactionAndHandoff(ctx, cfg, ch, source, userText, opts, tail, model, msgs, tools)
	activeKey := InboxEventRunKey(
		InboxEvent{ID: opts.EventID, ChannelID: ch.ID, TopicID: opts.TopicID, Source: source},
		InboxWorkerSpec{Visibility: opts.Visibility},
	)
	toolLimit := e.effectiveMaxToolRoundsForTurn(source, opts.ProactiveDecision)

	ts := &turnExecState{
		cfg:                 cfg,
		ch:                  ch,
		source:              source,
		route:               route,
		model:               model,
		opts:                opts,
		run:                 run,
		msgs:                msgs,
		tools:               tools,
		activeKey:           activeKey,
		toolLimit:           toolLimit,
		widgets:             append([]WidgetPayload(nil), opts.InitialWidgets...),
		lastUIToolRoundText: "",
		committedDigestIDs:  make(map[string]struct{}),
	}
	if ts.run != nil {
		if ts.run.RestartCount >= e.effectiveMaxRunRestarts() {
			stopMsg := fmt.Sprintf("Stopped after %d interrupted restarts to prevent a crash loop. Send a new message to retry.", ts.run.RestartCount)
			return e.finalizeAgentTurnWithRun(ctx, cfg, ch, model, stopMsg, ts.run.Usage, ts.widgets, ts.steps, ts.run.Reasoning, ts.run.Notes, route, opts, ts.run.TopicResolved, ts.turnAlert, ts.run, RunStatusFailed)
		}
		ts.opts.ResumeRunID = ts.run.ID
		if ts.run.Model == "" {
			ts.run.Model = model
		}
	}

	tctx := newTurnToolExecContext(ch, source, activeKey, disableHostTools, cfg, route, opts, ts)
	if ts.run != nil {
		tctx.RunID = ts.run.ID
		e.linkDiscoveryRunID(opts.InboxPayload, ts.run.ID)
	}

	paused, err := e.restoreDurableRunState(ctx, ts, tctx, existingSteps, crashRequeued, directCrashResume)
	if err != nil || paused {
		return err
	}

	e.publishThinkingRunStart(ch, ts)

	return e.runTurnRoundsLoop(ctx, ts, tctx)
}

func newTurnToolExecContext(
	ch Channel,
	source, activeKey string,
	disableHostTools bool,
	cfg Config,
	route turnRoute,
	opts turnOptions,
	ts *turnExecState,
) *toolExecContext {
	return &toolExecContext{
		ChannelID:          ch.ID,
		TopicID:            opts.TopicID,
		ActiveKey:          activeKey,
		EventID:            opts.EventID,
		Source:             source,
		TriggerSource:      opts.TriggerSource,
		TriggerActor:       opts.TriggerActor,
		TriggerDigestID:    opts.TriggerDigestID,
		TriggerEventIDs:    opts.TriggerEventIDs,
		Config:             cfg,
		BypassHITL:         route.BypassHITL,
		DisableHostTools:   disableHostTools,
		UntrustedEvent:     opts.UntrustedEvent,
		UntrustedEventSet:  opts.UntrustedEventSet,
		UntrustedEvents:    opts.UntrustedEvents,
		SandboxMode:        opts.SandboxMode,
		Widgets:            &ts.widgets,
		Published:          &publishedPathTracker{},
		ToolsDirty:         &ts.toolsDirty,
		HasSideEffects:     &ts.hasSideEffects,
		TopicResolved:      &ts.topicResolved,
		NeedsInputBlocked:  &ts.needsInputBlocked,
		TurnAlert:          &ts.turnAlert,
		ReboundTopic:       &ts.reboundTopic,
		UserMessageID:      opts.UserMessageID,
		ReassignCount:      opts.ReassignCount,
		InboxPayload:       opts.InboxPayload,
		Visibility:         opts.Visibility,
		ApprovalPolicy:     opts.ApprovalPolicy,
		RequiredTool:       opts.RequiredTool,
		CommittedDigestIDs: ts.committedDigestIDs,
		CommittedMu:        &ts.committedMu,
	}
}

func (e *Engine) applyTurnCompactionAndHandoff(ctx context.Context, cfg Config, ch Channel, source, userText string, opts turnOptions, tail []Message, model string, msgs []ChatMessage, tools []ToolSpec) []ChatMessage {
	if opts.TopicID == "" || e.store == nil {
		return msgs
	}
	prevModel := lastAssistantModel(tail)
	adopted, didAdopt := e.maybeAdoptCompactionBeforeTurn(ctx, cfg, ch, opts.TopicID, model, msgs, tools)
	if didAdopt && adopted != nil {
		if reloaded, rErr := e.store.ListTopicMessagesAfterID(ch.ID, ch.ContextEpoch, opts.TopicID, adopted.ThroughMsgID, 200); rErr == nil {
			msgs = e.prepareTurnMessages(ctx, cfg, ch, reloaded, source, userText, opts)
		}
	}
	return injectCompactionAndHandoffMsgs(msgs, adopted, prevModel, model)
}

func (e *Engine) linkDiscoveryRunID(payload map[string]any, runID string) {
	discRunID := strArg(payload, "discovery_run_id")
	if discRunID == "" || e.store == nil {
		return
	}
	if dr, dErr := e.store.GetDiscoveryRun(discRunID); dErr == nil && dr != nil && dr.RunID == "" {
		dr.RunID = runID
		_, _ = e.store.UpdateDiscoveryRun(*dr)
	}
}

func (e *Engine) publishThinkingRunStart(ch Channel, ts *turnExecState) {
	grantTurn, grantMaxTurns := e.resolveTurnGrantCounts(ch.ID, ts.route, ts.opts)
	e.updateActiveRun(ts.activeKey, func(r *ActiveRun) {
		r.Model = ts.model
		r.TopicID = ts.opts.TopicID
		r.Phase = "thinking"
		r.GrantTurn = grantTurn
		r.GrantMaxTurns = grantMaxTurns
		r.Round = ts.startRound + 1
		r.MaxRounds = ts.startRound + ts.toolLimit
		r.ToolName = ""
		r.ActiveTools = nil
		r.ApprovalID = ""
	})
	if ts.opts.Visibility == WorkerVisibilitySilent {
		return
	}
	runSnap, ok := e.activeRunSnapshot(ts.activeKey)
	if !ok {
		runSnap = ActiveRun{
			RunID:          cmp.Or(runIDOfEvent(ts.opts.EventID), ts.activeKey),
			EventID:        ts.opts.EventID,
			ChannelID:      ch.ID,
			TopicID:        ts.opts.TopicID,
			Model:          ts.model,
			Source:         ts.source,
			TriggerSource:  ts.opts.TriggerSource,
			Lane:           ts.opts.Lane,
			Visibility:     ts.opts.Visibility,
			TriggerPreview: truncateText(strings.Join(strings.Fields(ts.opts.TriggerUserText), " "), 90),
			Phase:          "thinking",
			GrantTurn:      grantTurn,
			GrantMaxTurns:  grantMaxTurns,
			Round:          ts.startRound + 1,
			MaxRounds:      ts.startRound + ts.toolLimit,
			StartedAt:      registry.NowISO(),
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(runSnap.RunID, ts.activeKey),
		ChannelID: ch.ID,
		TopicID:   ts.opts.TopicID,
		Data:      runSnap,
	})
}

type turnExecState struct {
	cfg                 Config
	ch                  Channel
	source              string
	route               turnRoute
	model               string
	opts                turnOptions
	run                 *AssistantRun
	msgs                []ChatMessage
	tools               []ToolSpec
	activeKey           string
	toolLimit           int
	startRound          int
	widgets             []WidgetPayload
	steps               []ToolStep
	reasoning           strings.Builder
	notes               []string
	toolsDirty          atomic.Bool
	hasSideEffects      atomic.Bool
	topicResolved       bool
	turnAlert           *TurnAlertOverride
	reboundTopic        *Topic
	totalUsage          StreamUsage
	lastUIToolRoundText string
	committedDigestIDs  map[string]struct{}
	committedMu         sync.Mutex
	repairNudged        bool
	needsInputBlocked   bool
	resultJSON          string
}

func (e *Engine) resolveTurnRouteForRun(
	ctx context.Context,
	cfg Config,
	ch Channel,
	source, userText, explicitModel string,
	tail []Message,
	skills []Skill,
	opts turnOptions,
	run *AssistantRun,
	directCrashResume bool,
) (turnRoute, bool, error) {
	if directCrashResume && strings.TrimSpace(run.Model) != "" {
		_, bypassHITL, cleanText := parseTurnDirectives(userText, cfg.Models.Aliases)
		return turnRoute{
			Model:      run.Model,
			CleanText:  cleanText,
			BypassHITL: !isUntrustedTurn(source, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(cfg, opts.AutoApprove, bypassHITL, cmp.Or(opts.TriggerSource, source), opts.UntrustedEvent, opts.UntrustedEventSet),
		}, false, nil
	}
	route := e.resolveTurnRoute(ctx, cfg, ch, source, userText, explicitModel, tail, skills, opts)
	if route.NotifyOnDone {
		opts.NotifyOnDone = true
	}
	if route.Escalate != nil {
		liveCfg := e.Config()
		if !isUntrustedTurn(source, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(liveCfg, opts.AutoApprove, route.BypassHITL, cmp.Or(opts.TriggerSource, source), opts.UntrustedEvent, opts.UntrustedEventSet) {
			route.Model = cmp.Or(route.Escalate.FrontierModel, liveCfg.Models.Frontier)
			route.BypassHITL = true
			route.Escalate = nil
			return route, false, nil
		}
		if run != nil && e.store != nil {
			e.warnErr("finish run waiting approval failed", e.store.FinishRun(run.ID, RunStatusWaitingApproval), "run_id", run.ID)
		}
		return route, true, e.pauseForFrontierEscalation(ctx, ch, route.Escalate, opts)
	}
	return route, false, nil
}

func (e *Engine) runTurnRoundsLoop(ctx context.Context, ts *turnExecState, tctx *toolExecContext) error {
	canBeSilent := isSilentTurnSource(ts.source)
	var loopTracker toolLoopTracker
	for offset := range ts.toolLimit {
		if err := ctx.Err(); err != nil {
			return err
		}
		roundNum := ts.startRound + offset + 1
		tctx.RunRound = roundNum
		if roundNum > 2 {
			e.maybeCompactMidTurn(ctx, ts, roundNum)
		}
		estTokens := estimatePromptTokens(ts.msgs, ts.tools)
		roundCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, roundNum))
		turn, err := e.streamTurnRound(roundCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, roundNum, ts.msgs, ts.tools, canBeSilent, ts.opts.Visibility == WorkerVisibilitySilent)
		if err != nil {
			return err
		}
		if turn.Usage.PromptTokens > 0 && e.store != nil {
			_ = e.store.RecordModelCalibration(ts.model, calibrationRouteKey(ts.cfg.BaseURL, ts.model), ts.opts.TopicID, turn.Usage.PromptTokens, estTokens)
		}
		ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
		ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
		ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
		ts.totalUsage.CostUSD += turn.Usage.CostUSD
		appendBoundedReasoning(&ts.reasoning, turn.Reasoning)
		if goalID := strArg(ts.opts.InboxPayload, "goal_id"); goalID != "" {
			if hit, g := e.accountGoalRoundUsage(ctx, ts.ch, ts.opts.TopicID, goalID, turn.Usage); hit && g != nil {
				stopMsg := fmt.Sprintf("Stopped goal **%s** (`%s`) because budget was exhausted (%d/%d tokens, $%.4f/$%.4f).",
					g.Title, g.ID, g.TokensUsed, g.TokenBudget, g.CostUsedUSD, g.CostBudgetUSD)
				return e.finalizeAgentTurnWithRun(ctx, ts.cfg, ts.ch, ts.model, stopMsg, ts.totalUsage, ts.widgets, ts.steps, ts.reasoning.String(), ts.notes, ts.route, ts.opts, ts.topicResolved, ts.turnAlert, ts.run, RunStatusPausedLimit)
			}
		}

		if len(turn.ToolCalls) == 0 {
			cont, err := e.handleRoundNoToolCalls(ctx, ts, roundNum, offset, turn.Content)
			if cont {
				continue
			}
			return err
		}
		tctx.TurnFinishReason = turn.FinishReason
		ts.notes = e.recordTurnRoundBoundary(ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.opts.EventID, roundNum, turn.Content, ts.notes, ts.opts.Visibility == WorkerVisibilitySilent)
		ts.lastUIToolRoundText = nextUIToolRoundText(turn, ts.lastUIToolRoundText)
		e.checkpointRoundIntents(ts.run, roundNum, ts.model, ts.opts.TopicID, turn, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
		ts.msgs = append(ts.msgs, ChatMessage{Role: "assistant", Content: turn.Content, ToolCalls: sanitizeToolCallsForHistory(turn.ToolCalls, roundNum)})
		toolMsgs, batchSteps, aprErr, batchErr := e.executeToolBatch(ctx, ts.ch.ID, ts.opts.TopicID, ts.model, roundNum, turn.ToolCalls, tctx)
		ts.steps = append(ts.steps, batchSteps...)
		if done, hErr := e.handleTurnBatchError(ts, batchErr); done {
			return hErr
		}
		if aprErr != nil {
			return e.pauseTurnForApproval(ctx, ts, roundNum, aprErr)
		}
		if loopTracker.observe(turn.ToolCalls, toolMsgs, batchSteps, roundNum, offset) {
			return e.finishLoopGuardTurn(ctx, ts, roundNum, toolMsgs, canBeSilent)
		}
		ts.msgs = append(ts.msgs, toolMsgs...)
		e.applyReboundTopic(ts, tctx)
		if ts.toolsDirty.Swap(false) && ts.opts.ProactiveDecision != "fyi" {
			ts.tools = e.buildTurnToolsForDecision(ctx, ts.ch.ID, ts.opts, ts.opts.DisableHostTools || isBackgroundTurnSource(ts.source))
		}
		e.drainTopicSteerMessages(ctx, ts, roundNum, "")
	}
	if missing := missingRequiredDigestIDs(ts); len(missing) > 0 {
		return e.failMissingRequiredCommitTurn(ts, ts.startRound+ts.toolLimit, "", missing)
	}
	if isBackgroundTurnSource(ts.source) && (e == nil || e.maxToolRoundsOverride <= 0) {
		return e.finishBackgroundTurnAtRoundLimit(ctx, ts, canBeSilent)
	}
	stopMsg := buildMaxToolRoundsStopContent(ts.toolLimit, ts.steps, ts.notes)
	ts.widgets = append(ts.widgets, buildMaxToolRoundsChoiceWidget())
	syncTurnRunSnapshot(ts, RunStatusPausedLimit, ts.startRound+ts.toolLimit)
	return e.finalizeAgentTurnWithRun(ctx, ts.cfg, ts.ch, ts.model, stopMsg, ts.totalUsage, ts.widgets, ts.steps, ts.reasoning.String(), ts.notes, ts.route, ts.opts, ts.topicResolved, ts.turnAlert, ts.run, RunStatusPausedLimit)
}

func (e *Engine) handleTurnBatchError(ts *turnExecState, batchErr error) (bool, error) {
	if reasErr, reassigned := errors.AsType[*topicReassignedError](batchErr); reassigned {
		if ts.run != nil && e.store != nil {
			e.warnErr("finish reassigned run completed failed", e.store.FinishRun(ts.run.ID, RunStatusCompleted), "run_id", ts.run.ID)
		}
		if reasErr != nil && reasErr.FromTopicID != "" && e.store != nil {
			if deleted, _ := e.store.DeleteEmptyTopic(reasErr.FromTopicID); deleted {
				e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ts.ch.ID, TopicID: reasErr.FromTopicID})
			}
		}
		e.finishSilentTurn(ts.cfg, ts.ch.ID, ts.totalUsage, ts.route, ts.opts)
		return true, nil
	}
	if batchErr != nil {
		return true, batchErr
	}
	return false, nil
}

func (e *Engine) pauseTurnForApproval(ctx context.Context, ts *turnExecState, roundNum int, aprErr *approvalRequiredError) error {
	ts.widgets = appendTurnWorkWidgets(ts.widgets, ts.steps, ts.reasoning.String(), ts.notes)
	ts.opts.ResumeRunRound = roundNum
	syncTurnRunSnapshot(ts, RunStatusWaitingApproval, roundNum)
	ts.opts.PauseRunState = ts.run
	e.saveRunState(ts.run, RunStatusWaitingApproval, ts.model, ts.opts.TopicID, roundNum, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
	return e.pauseForApproval(ctx, ts.ch, ts.model, ts.totalUsage, ts.widgets, aprErr, ts.opts)
}

func (e *Engine) applyReboundTopic(ts *turnExecState, tctx *toolExecContext) {
	if ts.reboundTopic == nil {
		return
	}
	rb := ts.reboundTopic
	ts.reboundTopic = nil
	ts.opts.TopicID = rb.ID
	ts.activeKey = runKey(rb.ChannelID, rb.ID)
	tctx.ActiveKey = ts.activeKey
	tctx.TopicID = rb.ID
	tctx.ChannelID = rb.ChannelID
	if newCh, chErr := e.store.GetChannel(rb.ChannelID); chErr == nil && newCh != nil {
		ts.ch = *newCh
	}
	if ts.run != nil {
		ts.run.TopicID = rb.ID
		ts.run.ChannelID = rb.ChannelID
	}
	ts.toolsDirty.Store(true)
}
