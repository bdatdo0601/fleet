package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const composerAssistMinDraftRunes = 6

// ComposerAssistRequest describes the debounced draft state sent from the chat composer.
type ComposerAssistRequest struct {
	Channel           string   `json:"channel"`
	Draft             string   `json:"draft"`
	FocusedTopicID    string   `json:"focused_topic_id,omitempty"`
	ReplyToID         int64    `json:"reply_to_id,omitempty"`
	PendingFileCount  int      `json:"pending_file_count,omitempty"`
	PendingFileNames  []string `json:"pending_file_names,omitempty"`
	HasActiveRun      bool     `json:"has_active_run,omitempty"`
	CanSteerActiveRun bool     `json:"can_steer_active_run,omitempty"`
	ActiveRunHeadline string   `json:"active_run_headline,omitempty"`
	SelectedModel     string   `json:"selected_model,omitempty"`
	SandboxMode       string   `json:"sandbox_mode,omitempty"`
	LocationActive    bool     `json:"location_active,omitempty"`
	HasVaultGrant     bool     `json:"has_vault_grant,omitempty"`
}

// ComposerTopicPrediction reports the predicted topic target for a composer draft.
type ComposerTopicPrediction struct {
	Mode               string   `json:"mode"` // "existing" | "new" | "briefing" | "split"
	TopicID            string   `json:"topic_id,omitempty"`
	TopicSlug          string   `json:"topic_slug,omitempty"`
	TopicTitle         string   `json:"topic_title,omitempty"`
	BriefingDigestID   string   `json:"briefing_digest_id,omitempty"`
	BriefingTitle      string   `json:"briefing_title,omitempty"`
	Confidence         float64  `json:"confidence,omitempty"`
	ReferencedTopicIDs []string `json:"referenced_topic_ids,omitempty"`
	IsCompoundSplit    bool     `json:"is_compound_split,omitempty"`
	CompoundProb       float64  `json:"compound_prob,omitempty"`
}

// ComposerModelTierHint reports the Jev frontier vs balanced prediction for a composer draft.
type ComposerModelTierHint struct {
	FrontierProb    float64 `json:"frontier_prob"`
	RecommendedTier string  `json:"recommended_tier"` // "balanced" | "frontier"
	Borderline      bool    `json:"borderline,omitempty"`
	GateProb        float64 `json:"gate_prob"`
	FrontierModel   string  `json:"frontier_model,omitempty"`
	BalancedModel   string  `json:"balanced_model,omitempty"`
}

// ComposerDeliveryHint recommends how to deliver a message while a topic run is active.
type ComposerDeliveryHint struct {
	Mode       string  `json:"mode"` // "steer" | "queue" | "cancel_replace"
	Confidence float64 `json:"confidence,omitempty"`
}

// ComposerFastPathHint describes a direct action or slash fast-path detected by Jev.
type ComposerFastPathHint struct {
	Kind               string  `json:"kind"`
	ActionID           string  `json:"action_id,omitempty"`
	Source             string  `json:"source,omitempty"`
	TargetKind         string  `json:"target_kind,omitempty"`
	ExecutionPolicy    string  `json:"execution_policy,omitempty"`
	HasForm            bool    `json:"has_form,omitempty"`
	Confidence         float64 `json:"confidence,omitempty"`
	AutoExecute        bool    `json:"auto_execute,omitempty"`
	Label              string  `json:"label"`
	Device             string  `json:"device,omitempty"`
	Harness            string  `json:"harness,omitempty"`
	RepoPath           string  `json:"repo_path,omitempty"`
	PeerSessionID      string  `json:"peer_session_id,omitempty"`
	PeerHandle         string  `json:"peer_handle,omitempty"`
	MergeTargetTopicID string  `json:"merge_target_topic_id,omitempty"`
	MergeTargetSlug    string  `json:"merge_target_slug,omitempty"`
	SlashCommand       string  `json:"slash_command,omitempty"`
}

// ComposerOption represents one selectable slot option inside a composer nudge.
type ComposerOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// ComposerNudge describes an actionable pre-send preparation or slot chip.
type ComposerNudge struct {
	Kind          string           `json:"kind"`
	Label         string           `json:"label"`
	Detail        string           `json:"detail,omitempty"`
	TargetChannel string           `json:"target_channel,omitempty"`
	Options       []ComposerOption `json:"options,omitempty"`
	Confidence    float64          `json:"confidence,omitempty"`
}

// ComposerAssistResponse bundles all pre-send predictions, fast-paths, nudges, and warm-ups.
type ComposerAssistResponse struct {
	Enabled          bool                     `json:"enabled"`
	Topic            *ComposerTopicPrediction `json:"topic,omitempty"`
	ModelTier        *ComposerModelTierHint   `json:"model_tier,omitempty"`
	Delivery         *ComposerDeliveryHint    `json:"delivery,omitempty"`
	FastPath         *ComposerFastPathHint    `json:"fast_path,omitempty"`
	Nudges           []ComposerNudge          `json:"nudges,omitempty"`
	WarmedMCPServers []string                 `json:"warmed_mcp_servers,omitempty"`
}

type composerPeerInfo struct {
	SessionID string
	Handle    string
	Device    string
	Repo      string
	Harness   string
	State     string
	Task      string
}

type composerRepoInfo struct {
	Device string
	Repo   string
	Path   string
}

type composerFleetSnapshot struct {
	Peers            []composerPeerInfo
	OnlineDevices    []string
	KnownDevices     []string
	LighthouseDevice string
	Repos            []composerRepoInfo
}

type composerAssistContext struct {
	Channel          Channel
	CleanText        string
	ParsedInput      parsedTopicInput
	TopicUnresolved  bool
	Ongoing          []Topic
	Candidates       []Topic
	TopicByID        map[string]Topic
	FocusedTopic     *Topic
	ReplyToMessage   *Message
	TopicMessages    []Message
	ChannelMessages  []Message
	BriefingItems    []BriefingItem
	WritableChannels []Channel
	Fleet            composerFleetSnapshot
	ColdOnDemandMCP  []string
	CandidateActions []ComposerAction
}

// ComposerAssist runs a single batched Jev Decisions pass over a composer draft for pre-send topic,
// model tier, delivery mode, direct fast-path, nudges, and speculative MCP/topic warm-up.
func (e *Engine) ComposerAssist(ctx context.Context, req ComposerAssistRequest) (ComposerAssistResponse, error) {
	if e == nil || e.store == nil || e.llm == nil {
		return ComposerAssistResponse{Enabled: false}, nil
	}
	channelID := cmp.Or(strings.TrimSpace(req.Channel), "general")
	if channelID == "events" {
		return ComposerAssistResponse{Enabled: false}, nil
	}
	trimmed := strings.TrimSpace(req.Draft)
	if len([]rune(trimmed)) < composerAssistMinDraftRunes {
		return ComposerAssistResponse{Enabled: false}, nil
	}
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		cfg = e.Config()
	}
	if normalizeRoutingConfig(cfg.Routing).Mode == RoutingModeOff ||
		strings.TrimSpace(cfg.APIKey) == "" ||
		strings.TrimSpace(cfg.Models.Decision) == "" {
		return ComposerAssistResponse{Enabled: false}, nil
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return ComposerAssistResponse{}, err
	}
	if strings.HasPrefix(trimmed, "/") {
		return ComposerAssistResponse{Enabled: true}, nil
	}

	actx := e.gatherComposerAssistContext(ctx, cfg, *ch, req, trimmed)
	state, questions, candSet, briefingMap, metaMap := e.buildComposerDecisionInputs(cfg, req, actx)
	if len(questions) == 0 {
		resp := ComposerAssistResponse{Enabled: true}
		if actx.TopicUnresolved {
			resp.Topic = buildLocalResolvedTopicHint(actx.ParsedInput)
		}
		return resp, nil
	}

	dCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "foreground",
		Module:    "composer",
		Stream:    "composer.assist",
		ChannelID: ch.ID,
		TopicID:   strings.TrimSpace(req.FocusedTopicID),
	})
	ans, err := e.llm.DecideState(dCtx, cfg, state, questions)
	if err != nil {
		e.warnErr("composer assist decide failed", err, "channel_id", ch.ID)
		return ComposerAssistResponse{Enabled: false}, nil
	}

	resp := e.interpretComposerAssistAnswers(cfg, req, trimmed, actx, ans, candSet, briefingMap, metaMap)
	resp.Enabled = true
	resp.WarmedMCPServers = e.scheduleComposerWarmup(ctx, actx, resp.Topic, resp.FastPath, ans)
	return resp, nil
}

func (e *Engine) gatherComposerAssistContext(ctx context.Context, cfg Config, ch Channel, req ComposerAssistRequest, trimmed string) composerAssistContext {
	allTopics, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	ongoing, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
	slugAliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	topicByID := make(map[string]Topic, len(allTopics))
	for _, t := range allTopics {
		if t.ID != "" {
			topicByID[t.ID] = t
		}
	}
	parsed := parseTopicInputWithAliases(trimmed, allTopics, slugAliases, cfg.Models.Aliases)
	_, _, cleanText := parseTurnDirectives(trimmed, cfg.Models.Aliases)

	replyMsg := e.loadSameChannelReplyMessage(ch.ID, req.ReplyToID)
	topicUnresolved := strings.TrimSpace(req.FocusedTopicID) == "" && parsed.TargetTopic == nil && !parsed.ForceNew
	if topicUnresolved && replyMsg != nil && replyMsg.TopicID != "" {
		topicUnresolved = false
	}

	scopeTopicID := resolveScopeTopicID(req.FocusedTopicID, replyMsg, parsed)
	focusedTopicPtr := e.resolveActionTopicPtr(ch.ID, scopeTopicID, topicByID)
	topicMsgs, channelMsgs := e.loadVisibleActionContextMessages(ch.ID, scopeTopicID, replyMsg)

	ongoingSorted := sortTopicsByUpdatedDesc(ongoing)
	candidates := ongoingSorted
	if len(candidates) > 8 {
		candidates = candidates[:8]
	}

	var briefingItems []BriefingItem
	if topicUnresolved {
		briefingItems = e.loadBriefingDigestCandidates(ch, req.ReplyToID)
	}

	channels, _ := e.store.ListChannels()
	writable := make([]Channel, 0, len(channels))
	for _, c := range channels {
		if c.ID != "" && c.ID != "events" {
			writable = append(writable, c)
		}
	}

	actx := composerAssistContext{
		Channel:          ch,
		CleanText:        cmp.Or(strings.TrimSpace(cleanText), trimmed),
		ParsedInput:      parsed,
		TopicUnresolved:  topicUnresolved,
		Ongoing:          ongoingSorted,
		Candidates:       candidates,
		TopicByID:        topicByID,
		FocusedTopic:     focusedTopicPtr,
		ReplyToMessage:   replyMsg,
		TopicMessages:    topicMsgs,
		ChannelMessages:  channelMsgs,
		BriefingItems:    briefingItems,
		WritableChannels: writable,
		Fleet:            e.collectComposerFleetSnapshot(),
		ColdOnDemandMCP:  e.listColdOnDemandMCPServers(),
	}
	actx.CandidateActions = e.narrowActionsForDraft(ctx, cfg, req, actx, maxComposerActionCandidates)
	return actx
}

func (e *Engine) collectComposerFleetSnapshot() composerFleetSnapshot {
	var snap composerFleetSnapshot
	if e == nil || e.deps == nil {
		return snap
	}
	lh := e.deps.LighthouseWorkerStatus()
	snap.LighthouseDevice = strings.TrimSpace(lh.Device)

	if rawProv, err := e.deps.ListProviders(); err == nil && rawProv != nil {
		snap.OnlineDevices, snap.KnownDevices = decodeProviderDevices(rawProv)
	}
	if rawAgents, err := e.deps.ListAgents("", "", "", "", false); err == nil && rawAgents != nil {
		snap.Peers = decodeLivePeerInfos(rawAgents)
	}
	if rawPaths, err := e.deps.ListPaths("", "", 32); err == nil && rawPaths != nil {
		snap.Repos = decodeTrackedRepos(rawPaths)
	}
	return snap
}

func (e *Engine) listColdOnDemandMCPServers() []string {
	var out []string
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name == "" || !srv.Enabled || srv.LoadMode != MCPLoadModeOnDemand {
			continue
		}
		if e.mcp != nil && e.mcp.IsConnected(srv.Name) {
			continue
		}
		out = append(out, srv.Name)
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func (e *Engine) buildComposerDecisionInputs(
	cfg Config,
	req ComposerAssistRequest,
	actx composerAssistContext,
) (map[string]any, []DecisionQuestion, map[string]Topic, map[string]BriefingItem, map[string]topicCandidateMeta) {
	var (
		state       map[string]any
		questions   []DecisionQuestion
		candSet     map[string]Topic
		briefingMap map[string]BriefingItem
		metaMap     map[string]topicCandidateMeta
	)

	if actx.TopicUnresolved && (len(actx.Candidates) > 0 || len(actx.BriefingItems) > 0) {
		state, questions, candSet, briefingMap, metaMap = e.buildTopicClassificationInputs(
			actx.Channel, actx.CleanText, actx.Candidates, actx.BriefingItems, false, false,
		)
	} else {
		state = map[string]any{
			"input":        actx.CleanText,
			"user_message": actx.CleanText,
			"channel":      actx.Channel.ID,
		}
	}

	enrichComposerState(state, req, actx, candSet)

	if strings.TrimSpace(req.SelectedModel) == "" && strings.TrimSpace(actx.Channel.Model) == "" {
		questions = append(questions, DecisionQuestion{
			ID:   "needs_frontier",
			Type: "noul",
			Instructions: "Does this turn require a frontier reasoning model (complex architecture, subtle debugging, multi-step planning, self-configuration, custom tool/skill authoring, deep trade-off analysis) " +
				"rather than a fast balanced assistant model?",
			Criteria: map[string]string{
				"true":  "Requires deep reasoning, complex planning, architecture design, or subtle analysis",
				"false": "Routine chat, lookups, greetings, simple edits, or straightforward summarization",
			},
		})
	}

	if actx.TopicUnresolved && len([]rune(strings.TrimSpace(actx.CleanText))) >= 24 && canRunBackgroundLLM(cfg) &&
		(len(actx.Candidates) > 0 || len(actx.BriefingItems) > 0) {
		questions = append(questions, DecisionQuestion{
			ID:   "is_compound_multi_topic",
			Type: "noul",
			Instructions: "Does this single message contain 2 or more genuinely independent requests/questions belonging to DIFFERENT topics that should be split into separate topics? " +
				"Do NOT mark true for multiple checklist items in one project.",
			Criteria: map[string]string{
				"true":  "Contains 2+ independent requests spanning different topics",
				"false": "Single topic or related checklist for one project",
			},
		})
	}

	questions = append(questions, buildComposerRoutingQuestions(cfg, req, actx)...)
	return state, questions, candSet, briefingMap, metaMap
}

func attachComposerMessageContext(state map[string]any, actx composerAssistContext, skipTopicIDs map[string]bool) {
	if actx.FocusedTopic != nil {
		state["focused_topic"] = map[string]string{
			"id":    actx.FocusedTopic.ID,
			"slug":  actx.FocusedTopic.Slug,
			"title": actx.FocusedTopic.Title,
		}
	}
	if topicRows := buildComposerAssistRecentMessages(
		actx.TopicMessages, maxComposerAssistTopicMessages, maxComposerAssistMessageChars, maxComposerAssistTotalChars, false, actx.TopicByID, nil,
	); len(topicRows) > 0 {
		state["active_topic_messages"] = topicRows
	}
	if chanRows := buildComposerAssistRecentMessages(
		actx.ChannelMessages, maxComposerAssistChannelMessages, maxComposerAssistMessageChars, maxComposerAssistTotalChars, true, actx.TopicByID, skipTopicIDs,
	); len(chanRows) > 0 {
		state["recent_channel_messages"] = chanRows
	}
	if actx.ReplyToMessage != nil {
		if body := truncatePreservingUntrustedFence(formatActionMessageBody(*actx.ReplyToMessage), maxComposerAssistMessageChars); body != "" {
			state["replied_to_message"] = map[string]string{
				"role":    cmp.Or(strings.TrimSpace(actx.ReplyToMessage.Role), "assistant"),
				"source":  strings.TrimSpace(actx.ReplyToMessage.Source),
				"content": body,
			}
		}
	}
}

func enrichComposerState(state map[string]any, req ComposerAssistRequest, actx composerAssistContext, candSet map[string]Topic) {
	var skipChannelTopics map[string]bool
	if len(candSet) > 0 {
		skipChannelTopics = make(map[string]bool, len(candSet))
		for id := range candSet {
			skipChannelTopics[id] = true
		}
	}
	attachComposerMessageContext(state, actx, skipChannelTopics)
	state["pending_file_count"] = req.PendingFileCount
	if len(req.PendingFileNames) > 0 {
		state["pending_file_names"] = req.PendingFileNames
	}
	state["has_active_run"] = req.HasActiveRun
	state["can_steer_active_run"] = req.CanSteerActiveRun
	if strings.TrimSpace(req.ActiveRunHeadline) != "" {
		state["active_run_headline"] = req.ActiveRunHeadline
	}
	state["location_active"] = req.LocationActive
	state["has_vault_grant"] = req.HasVaultGrant
	if len(actx.WritableChannels) >= 2 {
		chList := make([]map[string]string, 0, len(actx.WritableChannels))
		for _, c := range actx.WritableChannels {
			chList = append(chList, map[string]string{"id": c.ID, "description": truncateText(c.Description, 120)})
		}
		state["writable_channels"] = chList
	}
	if len(actx.Fleet.Peers) > 0 {
		peerRows := make([]map[string]string, 0, len(actx.Fleet.Peers))
		for _, p := range actx.Fleet.Peers {
			row := map[string]string{
				"session_id": p.SessionID,
				"handle":     p.Handle,
				"device":     p.Device,
				"repo":       p.Repo,
				"harness":    p.Harness,
				"state":      p.State,
			}
			if p.Task != "" && req.PendingFileCount == 0 {
				row["task"] = p.Task
			}
			peerRows = append(peerRows, row)
		}
		state["live_peers"] = peerRows
	}
	if len(actx.Fleet.OnlineDevices) > 0 {
		state["online_devices"] = actx.Fleet.OnlineDevices
	}
	if len(actx.Fleet.Repos) > 0 {
		repoRows := make([]map[string]string, 0, len(actx.Fleet.Repos))
		for _, r := range actx.Fleet.Repos {
			row := map[string]string{"repo": r.Repo, "path": r.Path}
			if r.Device != "" {
				row["device"] = r.Device
			}
			repoRows = append(repoRows, row)
		}
		state["tracked_repos"] = repoRows
	}
}

func buildComposerRoutingQuestions(cfg Config, req ComposerAssistRequest, actx composerAssistContext) []DecisionQuestion {
	var qs []DecisionQuestion

	fpCriteria := map[string]string{
		"none": "Normal assistant prompt or question requiring an LLM reply",
	}
	for _, act := range actx.CandidateActions {
		desc := strings.TrimSpace(act.Trigger)
		if desc == "" {
			desc = act.Label
		}
		fpCriteria[act.ID] = desc
	}
	if len(fpCriteria) > 1 {
		qs = append(qs, DecisionQuestion{
			ID:           "fast_path",
			Type:         "choice",
			Instructions: "Does the user message directly map to an immediate Fleet UI/session/library action rather than a normal assistant turn?",
			Criteria:     fpCriteria,
		})
	}

	if req.CanSteerActiveRun {
		qs = append(qs, DecisionQuestion{
			ID:           "delivery_mode",
			Type:         "choice",
			Instructions: "An assistant run is currently active. How should this draft be delivered?",
			Criteria: map[string]string{
				"steer":          "Correction, constraint, or mid-run adjustment to guide the active run",
				"queue":          "Independent next task or follow-up to run after the current task finishes",
				"cancel_replace": "Stop the current work immediately and replace it with this request",
			},
		})
	}

	slotCrit := map[string]string{
		"none":          "No obvious missing attachment or target slot",
		"target_repo":   "User asks to spawn or work on a repo without naming which tracked repo",
		"target_device": "User asks to run on a machine without naming which device",
		"target_peer":   "User refers to an active agent/session ambiguously without naming which peer",
	}
	if req.PendingFileCount == 0 {
		slotCrit["file_missing"] = "User refers to an uploaded/attached screenshot, file, PDF, or document, but pending_file_count is 0"
	}
	qs = append(qs, DecisionQuestion{
		ID:           "missing_slot",
		Type:         "choice",
		Instructions: "Is the draft missing an expected attachment or disambiguating target?",
		Criteria:     slotCrit,
	})

	if !req.LocationActive {
		qs = append(qs, DecisionQuestion{
			ID:           "needs_location",
			Type:         "noul",
			Instructions: "Does answering this message require the user's current geographic location (weather, nearby places, local time/directions)?",
			Criteria:     map[string]string{"true": "Needs current location", "false": "Location not needed"},
		})
	}
	if !req.HasVaultGrant {
		qs = append(qs, DecisionQuestion{
			ID:           "needs_vault_grant",
			Type:         "noul",
			Instructions: "Does this request clearly intend for the assistant to write/edit files in the Vault or skills/tools?",
			Criteria:     map[string]string{"true": "Intends vault writes", "false": "Read-only or non-vault request"},
		})
	}
	if cfg.Sandbox.Enabled && (req.SandboxMode == "" || req.SandboxMode == "auto") {
		qs = append(qs, DecisionQuestion{
			ID:           "needs_sandbox",
			Type:         "noul",
			Instructions: "Does this message explicitly ask to run Python/shell scripts, process uploaded files/CSVs/PDFs, or render data in the sandbox?",
			Criteria:     map[string]string{"true": "Needs sandbox execution", "false": "Sandbox execution not explicitly needed"},
		})
	}
	if len(actx.WritableChannels) >= 2 {
		chCrit := make(map[string]string, len(actx.WritableChannels))
		for _, c := range actx.WritableChannels {
			chCrit[c.ID] = cmp.Or(strings.TrimSpace(c.Description), "Channel #"+c.ID)
		}
		qs = append(qs, DecisionQuestion{
			ID:           "target_channel",
			Type:         "choice",
			Instructions: "Which writable channel fits this message best? Default to the current channel unless the message clearly belongs elsewhere.",
			Criteria:     chCrit,
		})
	}
	qs = append(qs, DecisionQuestion{
		ID:           "sensitive_warning",
		Type:         "noul",
		Instructions: "Does this draft appear to contain pasted raw secrets/API keys/private keys or an irreversible destructive production command?",
		Criteria:     map[string]string{"true": "Contains likely secret or destructive command", "false": "Safe routine message"},
	})

	if req.PendingFileCount == 0 {
		if question := overlapQuestion(actx.Fleet.Peers); question != nil {
			qs = append(qs, *question)
		}
	}
	qs = append(qs, buildComposerSlotQuestions(actx)...)
	return qs
}

func buildComposerSlotQuestions(actx composerAssistContext) []DecisionQuestion {
	var qs []DecisionQuestion
	if len(actx.Fleet.Peers) > 0 {
		crit := map[string]string{"none": "No peer selected"}
		for _, p := range actx.Fleet.Peers {
			crit[p.SessionID] = fmt.Sprintf("%s on %s (repo=%s, harness=%s, state=%s)", p.Handle, p.Device, p.Repo, p.Harness, p.State)
		}
		qs = append(qs, DecisionQuestion{
			ID:           "target_peer",
			Type:         "choice",
			Instructions: "If targeting a live Fleet peer session, which session matches best?",
			Criteria:     crit,
		})
	}
	if len(actx.Fleet.OnlineDevices) >= 2 {
		crit := map[string]string{"auto": "Let Fleet routing pick automatically"}
		for _, dev := range actx.Fleet.OnlineDevices {
			label := "Workstation device " + dev
			if actx.Fleet.LighthouseDevice != "" && strings.EqualFold(dev, actx.Fleet.LighthouseDevice) {
				label = "Lighthouse host " + dev
			}
			crit[dev] = label
		}
		qs = append(qs, DecisionQuestion{
			ID:           "target_device",
			Type:         "choice",
			Instructions: "Which online device is requested for spawning or running?",
			Criteria:     crit,
		})
	}
	if len(actx.Fleet.OnlineDevices) > 0 {
		qs = append(qs, DecisionQuestion{
			ID:           "target_harness",
			Type:         "choice",
			Instructions: "Which coding agent harness is requested if spawning?",
			Criteria: map[string]string{
				"auto":   "Unspecified / default harness",
				"claude": "Claude Code",
				"codex":  "Codex CLI / App Server",
				"agy":    "Antigravity IDE",
			},
		})
	}
	if len(actx.Fleet.Repos) > 0 {
		crit := map[string]string{"none": "No tracked repo matched"}
		for _, r := range actx.Fleet.Repos {
			if r.Device != "" {
				crit[r.Path] = fmt.Sprintf("Repo %s on %s (%s)", cmp.Or(r.Repo, r.Path), r.Device, r.Path)
			} else {
				crit[r.Path] = fmt.Sprintf("Repo %s (%s)", cmp.Or(r.Repo, r.Path), r.Path)
			}
		}
		qs = append(qs, DecisionQuestion{
			ID:           "target_repo",
			Type:         "choice",
			Instructions: "Which tracked repository path is referenced?",
			Criteria:     crit,
		})
	}
	if len(actx.ColdOnDemandMCP) > 0 {
		crit := map[string]string{"none": "No on-demand MCP server needed"}
		for _, name := range actx.ColdOnDemandMCP {
			crit[name] = "On-demand MCP server " + name
		}
		qs = append(qs, DecisionQuestion{
			ID:           "warm_mcp_server",
			Type:         "choice",
			Instructions: "Which cold on-demand MCP server will likely be needed to answer this message?",
			Criteria:     crit,
		})
	}
	return qs
}
