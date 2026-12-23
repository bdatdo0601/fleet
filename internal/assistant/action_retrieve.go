package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	actionRRFK              = 60.0
	actionMinCosine         = 0.25
	actionQueryEmbedTimeout = 350 * time.Millisecond
)

func jsonMarshalRaw(v any) ([]byte, error) {
	return json.Marshal(v)
}

func unmarshalJSONDefault(raw string, dst any) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	_ = json.Unmarshal([]byte(trimmed), dst)
}

func (e *Engine) invalidateActionVectorCache() {
	if e == nil {
		return
	}
	e.actionMu.Lock()
	e.actionVecCache = nil
	e.actionVecModel = ""
	e.actionMu.Unlock()
}

func (e *Engine) ensureActionsSynced(ctx context.Context) {
	if e == nil || e.store == nil {
		return
	}
	e.actionMu.RLock()
	seeded := e.actionsSeeded
	e.actionMu.RUnlock()
	if !seeded {
		e.actionMu.Lock()
		if !e.actionsSeeded {
			if err := e.store.SyncSourceActions(ActionSourceBuiltin, "", builtinComposerActions()); err != nil {
				e.warnErr("seed builtin composer actions failed", err)
			} else {
				e.actionsSeeded = true
			}
		}
		e.actionMu.Unlock()

		snap := e.currentPluginSnapshot()
		e.syncPluginActionsFromSnapshot(ctx, snap)
	}
}

func pluginActionFromManifest(pluginName string, m plugins.ActionManifest) ComposerAction {
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if id != "" && !strings.Contains(id, ".") && pluginName != "" {
		id = strings.ToLower(strings.TrimSpace(pluginName)) + "." + id
	}
	var when ActionWhen
	if len(m.When) > 0 {
		if b, err := json.Marshal(m.When); err == nil {
			_ = json.Unmarshal(b, &when)
		}
	}
	act := ComposerAction{
		ID:              id,
		Source:          ActionSourcePlugin,
		PluginName:      strings.ToLower(strings.TrimSpace(pluginName)),
		Enabled:         true,
		Label:           strings.TrimSpace(m.Label),
		Description:     strings.TrimSpace(m.Description),
		Trigger:         strings.TrimSpace(m.Trigger),
		Examples:        slices.Clone(m.Examples),
		When:            when,
		InputSchema:     m.InputSchema,
		ExtractFields:   m.ExtractFields,
		UIDSL:           strings.TrimSpace(m.UIDSL),
		TargetKind:      cmp.Or(strings.ToLower(strings.TrimSpace(m.TargetKind)), ActionTargetMCP),
		TargetRef:       strings.TrimSpace(m.TargetRef),
		ExecutionPolicy: cmp.Or(strings.ToLower(strings.TrimSpace(m.ExecutionPolicy)), ActionPolicyConfirm),
		TranscriptMode:  cmp.Or(strings.ToLower(strings.TrimSpace(m.TranscriptMode)), ActionTranscriptCompactLog),
	}
	act.ContentSHA256 = ComputeActionHash(act)
	return act
}

func (e *Engine) syncPluginActionsFromSnapshot(ctx context.Context, snap PluginSnapshot) {
	if e == nil || e.store == nil {
		return
	}
	byPlugin := make(map[string][]ComposerAction, len(snap.Plugins))
	activePlugins := make(map[string]bool, len(snap.Plugins))
	for _, mf := range snap.Plugins {
		name := strings.ToLower(strings.TrimSpace(mf.Name))
		if name == "" {
			continue
		}
		activePlugins[name] = true
		var list []ComposerAction
		for _, am := range mf.Actions {
			list = append(list, pluginActionFromManifest(name, am))
		}
		byPlugin[name] = list
	}
	// Clear actions for any uninstalled/removed plugins first.
	if existing, err := e.store.ListActions(false); err == nil {
		stalePlugins := make(map[string]bool)
		for _, act := range existing {
			if act.Source == ActionSourcePlugin && act.PluginName != "" && !activePlugins[act.PluginName] {
				stalePlugins[act.PluginName] = true
			}
		}
		for plug := range stalePlugins {
			_ = e.store.SyncSourceActions(ActionSourcePlugin, plug, nil)
		}
	}
	for plug, actions := range byPlugin {
		if err := e.store.SyncSourceActions(ActionSourcePlugin, plug, actions); err != nil {
			e.warnErr("sync plugin actions failed", err, "plugin", plug)
		}
	}
	e.invalidateActionVectorCache()
	e.triggerActionEmbeddingBackfill(ctx)
}

func (e *Engine) triggerActionEmbeddingBackfill(ctx context.Context) {
	if e == nil || e.store == nil {
		return
	}
	cfg := e.Config()
	if !cfg.Embeddings.Enabled || strings.TrimSpace(cfg.Embeddings.Model) == "" {
		return
	}
	bgCtx := context.WithoutCancel(ctx)
	go func() {
		bCtx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
		defer cancel()
		_ = e.backfillActionEmbeddings(bCtx, cfg.Embeddings, 32)
	}()
}

func (e *Engine) backfillActionEmbeddings(ctx context.Context, embedCfg memory.EmbedConfig, limit int) error {
	if !embedCfg.Enabled || strings.TrimSpace(embedCfg.Model) == "" {
		return nil
	}
	rows, err := e.store.listActionsNeedingEmbedding(embedCfg.Model, limit)
	if err != nil || len(rows) == 0 {
		return err
	}
	texts := make([]string, len(rows))
	for i, r := range rows {
		texts[i] = truncateText(r.searchText, 2000)
	}
	res, err := memory.EmbedTextsWithResult(ctx, &http.Client{Timeout: 3 * time.Second}, embedCfg, texts)
	e.recordVaultEmbedCall(ctx, embedCfg, "background", "action_embeddings.backfill", res, err)
	if err != nil {
		return err
	}
	for i, r := range rows {
		if i >= len(res.Vectors) {
			break
		}
		if blob := memory.EncodeVector(res.Vectors[i]); len(blob) > 0 {
			_ = e.store.setActionEmbedding(r.id, embedCfg.Model, blob)
		}
	}
	e.invalidateActionVectorCache()
	return nil
}

func (e *Engine) cachedActionVectors(model string) []actionVecRow {
	e.actionMu.RLock()
	if e.actionVecModel == model && e.actionVecCache != nil {
		cached := e.actionVecCache
		e.actionMu.RUnlock()
		return cached
	}
	e.actionMu.RUnlock()

	rows, err := e.store.listActionVectors(model)
	if err != nil {
		return nil
	}
	e.actionMu.Lock()
	e.actionVecModel = model
	e.actionVecCache = rows
	e.actionMu.Unlock()
	return rows
}

func actionMatchesWhen(act ComposerAction, req ComposerAssistRequest, actx composerAssistContext) bool {
	if !act.Enabled {
		return false
	}
	w := act.When
	if w.RequiresFocusedTopic && strings.TrimSpace(req.FocusedTopicID) == "" {
		return false
	}
	if w.RequiresOngoingTopics && strings.TrimSpace(req.FocusedTopicID) == "" && len(actx.Ongoing) == 0 {
		return false
	}
	if w.MinOngoingTopics > 0 && len(actx.Ongoing) < w.MinOngoingTopics {
		return false
	}
	if w.RequiresActiveRun && !req.HasActiveRun {
		return false
	}
	if w.RequiresLivePeers && len(actx.Fleet.Peers) == 0 {
		return false
	}
	if w.RequiresOnlineDevices && len(actx.Fleet.OnlineDevices) == 0 {
		return false
	}
	if len(w.Channels) > 0 {
		chID := strings.ToLower(strings.TrimSpace(actx.Channel.ID))
		matched := false
		for _, allowed := range w.Channels {
			if strings.EqualFold(strings.TrimSpace(allowed), chID) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (e *Engine) narrowActionsForDraft(
	ctx context.Context,
	cfg Config,
	req ComposerAssistRequest,
	actx composerAssistContext,
	maxCandidates int,
) []ComposerAction {
	if maxCandidates <= 0 {
		maxCandidates = maxComposerActionCandidates
	}
	e.ensureActionsSynced(ctx)
	all, err := e.store.ListActions(true)
	if err != nil {
		all = builtinComposerActions()
	}

	eligible := make([]ComposerAction, 0, len(all))
	byID := make(map[string]ComposerAction, len(all))
	for _, act := range all {
		if actionMatchesWhen(act, req, actx) {
			eligible = append(eligible, act)
			byID[act.ID] = act
		}
	}
	if len(eligible) <= maxCandidates {
		return eligible
	}

	query := strings.TrimSpace(cmp.Or(actx.CleanText, req.Draft))
	candLimit := max(maxCandidates*2, 24)

	var ftsRanked []string
	tokens := tokenizeVaultFTS(query)
	if len(tokens) > 0 {
		ftsRanked, _ = e.store.SearchActionsFTS(strings.Join(tokens, " "), candLimit)
		if len(ftsRanked) == 0 && len(tokens) > 1 {
			ftsRanked, _ = e.store.SearchActionsFTS(strings.Join(tokens, " OR "), candLimit)
		}
	}

	var vecRanked []string
	if cfg.Embeddings.Enabled && strings.TrimSpace(cfg.Embeddings.Model) != "" {
		vecRanked = e.searchActionVectors(ctx, query, candLimit, cfg.Embeddings)
	}

	lexRanked := lexicalActionRank(eligible, query)

	scores := make(map[string]float64, len(eligible))
	addRank := func(ids []string, weight float64) {
		rank := 0
		for _, id := range ids {
			if _, ok := byID[id]; !ok {
				continue
			}
			rank++
			scores[id] += weight / (actionRRFK + float64(rank))
		}
	}
	addRank(ftsRanked, 1.0)
	addRank(vecRanked, 1.2)
	addRank(lexRanked, 0.5)

	type scored struct {
		act   ComposerAction
		score float64
		idx   int
	}
	items := make([]scored, 0, len(eligible))
	for i, act := range eligible {
		items = append(items, scored{act: act, score: scores[act.ID], idx: i})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].idx < items[j].idx
	})
	if len(items) > maxCandidates {
		items = items[:maxCandidates]
	}
	out := make([]ComposerAction, len(items))
	for i, it := range items {
		out[i] = it.act
	}
	return out
}

func (e *Engine) searchActionVectors(ctx context.Context, query string, limit int, embedCfg memory.EmbedConfig) []string {
	cands := e.cachedActionVectors(embedCfg.Model)
	if len(cands) == 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, actionQueryEmbedTimeout)
	defer cancel()
	res, err := memory.EmbedTextsWithResult(qCtx, &http.Client{Timeout: actionQueryEmbedTimeout}, embedCfg, []string{query})
	e.recordVaultEmbedCall(qCtx, embedCfg, "foreground", "action_embeddings.query", res, err)
	if err != nil || len(res.Vectors) == 0 {
		return nil
	}
	qVec := memory.DecodeVector(memory.EncodeVector(res.Vectors[0]))
	if len(qVec) == 0 {
		return nil
	}
	type hit struct {
		id  string
		sim float64
	}
	var hits []hit
	for _, c := range cands {
		if sim := memory.DotProduct(qVec, c.vec); sim >= actionMinCosine {
			hits = append(hits, hit{id: c.id, sim: sim})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].sim > hits[j].sim })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.id
	}
	return out
}

func lexicalActionRank(eligible []ComposerAction, query string) []string {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil
	}
	type hit struct {
		id    string
		score int
	}
	var hits []hit
	for _, act := range eligible {
		hay := strings.ToLower(ComputeActionSearchText(act) + " " + act.ID)
		sc := 0
		for _, term := range terms {
			if strings.Contains(hay, term) {
				sc++
			}
		}
		if sc > 0 {
			hits = append(hits, hit{id: act.ID, score: sc})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].id < hits[j].id
	})
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.id
	}
	return out
}

// narrowActionsForBriefing retrieves top-K Action Registry candidates matching a Briefing/Digest context.
func (e *Engine) narrowActionsForBriefing(ctx context.Context, cfg Config, queryText, channelID string, maxCandidates int) []ComposerAction {
	if maxCandidates <= 0 {
		maxCandidates = 8
	}
	req := ComposerAssistRequest{Draft: queryText}
	actx := composerAssistContext{
		Channel:   Channel{ID: cmp.Or(strings.TrimSpace(channelID), "general")},
		CleanText: queryText,
		Fleet:     e.collectComposerFleetSnapshot(),
	}
	all := e.narrowActionsForDraft(ctx, cfg, req, actx, maxCandidates*2)
	out := make([]ComposerAction, 0, min(len(all), maxCandidates))
	for _, act := range all {
		// Skip client-only slash helpers on Briefing cards; keep real executable actions.
		if act.TargetKind == ActionTargetClient {
			continue
		}
		out = append(out, act)
		if len(out) >= maxCandidates {
			break
		}
	}
	return out
}
