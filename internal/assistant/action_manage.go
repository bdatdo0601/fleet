package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// ActionTestRequest specifies utterances and channel context for a dry-run Stage 1 + Stage 2 test.
type ActionTestRequest struct {
	Utterances     []string `json:"utterances"`
	Channel        string   `json:"channel,omitempty"`
	FocusedTopicID string   `json:"focused_topic_id,omitempty"`
	ReplyToID      int64    `json:"reply_to_id,omitempty"`
}

// ActionTestResponse summarizes Stage 1 and Stage 2 dry-run results across sample utterances.
type ActionTestResponse struct {
	ActionID  string                 `json:"action_id"`
	AllPassed bool                   `json:"all_passed"`
	Cases     []ActionTestCaseResult `json:"cases"`
}

// ComposerActionModelInfo returns the active decision (Jev) and extraction (Clairic) model slugs.
func (e *Engine) ComposerActionModelInfo(ctx context.Context) (decisionModel, extractionModel string) {
	if e == nil {
		return "", ""
	}
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		cfg = e.Config()
	}
	return strings.TrimSpace(cfg.Models.Decision), strings.TrimSpace(cfg.Models.Extraction)
}

// GetComposerAction fetches a single registered action by ID after syncing built-ins and plugins.
func (e *Engine) GetComposerAction(ctx context.Context, id string) (ComposerAction, error) {
	if e == nil || e.store == nil {
		return ComposerAction{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	return e.store.GetAction(id)
}

// SaveComposerAction validates and upserts a custom action created or edited via the web console.
func (e *Engine) SaveComposerAction(ctx context.Context, id string, raw map[string]any) (ComposerAction, error) {
	if e == nil || e.store == nil {
		return ComposerAction{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	args := cloneJSONObjectMap(raw)
	args["id"] = id
	act, err := parseActionWriteInput(args)
	if err != nil {
		return ComposerAction{}, err
	}
	if err := e.validateActionDefinition(ctx, act); err != nil {
		return ComposerAction{}, err
	}
	act.ApprovedBy = "ui"
	saved, err := e.store.UpsertAction(act)
	if err != nil {
		return ComposerAction{}, err
	}
	e.invalidateActionVectorCache()
	e.triggerActionEmbeddingBackfill(ctx)
	return saved, nil
}

// SetComposerActionEnabled toggles whether an action participates in Stage 1 matching and Stage 3 execution.
func (e *Engine) SetComposerActionEnabled(ctx context.Context, id string, enabled bool) (ComposerAction, error) {
	if e == nil || e.store == nil {
		return ComposerAction{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	updated, err := e.store.SetActionEnabled(id, enabled)
	if err != nil {
		return ComposerAction{}, err
	}
	e.invalidateActionVectorCache()
	return updated, nil
}

// DeleteComposerAction removes a custom action from SQLite while blocking deletion of builtin/plugin actions.
func (e *Engine) DeleteComposerAction(ctx context.Context, id string) error {
	if e == nil || e.store == nil {
		return newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	existing, err := e.store.GetAction(id)
	if err != nil {
		return err
	}
	if existing.Source != ActionSourceCustom {
		return newErr(fmt.Sprintf("cannot delete %s action %q; disable it instead", existing.Source, existing.ID), http.StatusBadRequest)
	}
	if err := e.store.DeleteAction(existing.ID); err != nil {
		return err
	}
	e.invalidateActionVectorCache()
	return nil
}

// TestComposerAction dry-runs Stage 1 retrieval/Jev matching and Stage 2 extraction/A2UI compilation.
func (e *Engine) TestComposerAction(ctx context.Context, id string, req ActionTestRequest) (ActionTestResponse, error) {
	if e == nil || e.store == nil {
		return ActionTestResponse{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.ToLower(strings.TrimSpace(id))
	if cleanID == "" {
		return ActionTestResponse{}, newErr("id is required", http.StatusBadRequest)
	}
	e.ensureActionsSynced(ctx)
	act, err := e.store.GetAction(cleanID)
	if err != nil {
		return ActionTestResponse{}, err
	}
	utterances := sanitizeTestUtterances(req.Utterances)
	if len(utterances) == 0 {
		return ActionTestResponse{}, newErr("utterances must contain at least one sample string", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(req.Channel), "general"))
	if err != nil {
		return ActionTestResponse{}, err
	}
	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	if cfgErr != nil {
		cfg = e.Config()
	}
	focused := strings.TrimSpace(req.FocusedTopicID)
	results := make([]ActionTestCaseResult, 0, len(utterances))
	passedAll := true
	for _, utt := range utterances {
		tc := e.evalActionTestCase(ctx, cfg, *ch, act, focused, req.ReplyToID, utt)
		if !tc.RetrievedTop || !tc.Stage1Passed || !tc.UICompiled {
			passedAll = false
		}
		results = append(results, tc)
	}
	return ActionTestResponse{
		ActionID:  act.ID,
		AllPassed: passedAll,
		Cases:     results,
	}, nil
}

func sanitizeTestUtterances(raw []string) []string {
	var out []string
	for _, item := range raw {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
			if len(out) >= 10 {
				break
			}
		}
	}
	return out
}

func (e *Engine) evalActionTestCase(ctx context.Context, cfg Config, ch Channel, act ComposerAction, focused string, replyToID int64, utt string) ActionTestCaseResult {
	assistCtx := e.gatherComposerAssistContext(ctx, cfg, ch, ComposerAssistRequest{
		Channel:        ch.ID,
		Draft:          utt,
		FocusedTopicID: focused,
		ReplyToID:      replyToID,
	}, utt)
	_, retrieved := findCandidateAction(assistCtx.CandidateActions, act.ID)
	res := ActionTestCaseResult{
		Utterance:    utt,
		RetrievedTop: retrieved,
	}
	if retrieved {
		e.evalActionStage1Decision(ctx, cfg, ch.ID, focused, utt, act.ID, assistCtx, &res)
	}
	extCtx := e.buildActionExtractContext(cfg, ch, focused, replyToID, utt, "")
	extArgs, missing, valErrs := e.extractActionInputs(ctx, cfg, act, extCtx, nil, false)
	res.ExtractedArgs = extArgs
	res.MissingFields = missing
	res.ValidationErrors = valErrs
	if _, uiErr := buildActionFormSurface(act, extArgs, missing, valErrs, buildActionDynamicOptions(act, extCtx), ""); uiErr == nil {
		res.UICompiled = true
	} else {
		res.Error = cmp.Or(res.Error, uiErr.Error())
	}
	return res
}

func (e *Engine) evalActionStage1Decision(
	ctx context.Context,
	cfg Config,
	channelID, focused, utt, actionID string,
	assistCtx composerAssistContext,
	res *ActionTestCaseResult,
) {
	if e.llm == nil || strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return
	}
	fpCriteria := map[string]string{"none": "Normal assistant prompt or question requiring an LLM reply"}
	for _, cand := range assistCtx.CandidateActions {
		fpCriteria[cand.ID] = cmp.Or(cand.Trigger, cand.Label)
	}
	dCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "foreground",
		Module:    "composer",
		Stream:    "composer.action_test",
		ChannelID: channelID,
	})
	state := map[string]any{"input": utt, "focused_topic_id": focused, "channel": channelID}
	attachComposerMessageContext(state, assistCtx, nil)
	ans, dErr := e.llm.DecideState(dCtx, cfg, state, []DecisionQuestion{{
		ID:           "fast_path",
		Type:         "choice",
		Instructions: "Does the user message directly map to an immediate Fleet action rather than a normal assistant turn?",
		Criteria:     fpCriteria,
	}})
	if dErr != nil {
		res.Error = dErr.Error()
		return
	}
	if fp, ok := ans["fast_path"]; ok {
		res.MatchedActionID = fp.Value
		res.MatchedConfidence = fp.Prob(fp.Value)
		res.Stage1Passed = fp.Value == actionID && res.MatchedConfidence >= 0.80
	}
}
