package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	composerWarmCooldown = 15 * time.Second
	composerWarmTimeout  = 3 * time.Second
)

var composerSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bsk-(?:proj-|live-|test-|ant-|or-v1-)?[A-Za-z0-9_-]{18,}\b`),
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bxox[bp]-[A-Za-z0-9-]{14,}\b`),
}

// WarmServer initializes an enabled MCP server connection if it is not already connected.
func (m *MCPManager) WarmServer(ctx context.Context, name string) error {
	if m == nil || m.IsConnected(name) {
		return nil
	}
	_, err := m.ensureConn(ctx, name)
	return err
}

func (e *Engine) interpretComposerAssistAnswers(
	cfg Config,
	req ComposerAssistRequest,
	trimmed string,
	actx composerAssistContext,
	ans map[string]DecisionAnswer,
	candSet map[string]Topic,
	briefingMap map[string]BriefingItem,
	metaMap map[string]topicCandidateMeta,
) ComposerAssistResponse {
	var resp ComposerAssistResponse

	if actx.TopicUnresolved {
		resp.Topic = interpretComposerTopicPrediction(cfg, actx, ans, candSet, briefingMap, metaMap)
	} else if hint := buildLocalResolvedTopicHint(actx.ParsedInput); hint != nil {
		resp.Topic = hint
	}

	if nf, ok := ans["needs_frontier"]; ok {
		p := nf.Prob("true")
		routing := normalizeRoutingConfig(cfg.Routing)
		rec := "balanced"
		if p >= routing.GateProb {
			rec = "frontier"
		}
		resp.ModelTier = &ComposerModelTierHint{
			FrontierProb:    p,
			RecommendedTier: rec,
			Borderline:      p >= routing.BorderlineProb && p < routing.GateProb,
			GateProb:        routing.GateProb,
			FrontierModel:   cfg.Models.Frontier,
			BalancedModel:   concreteDefaultChat(cfg),
		}
	}

	if req.CanSteerActiveRun {
		if dm, ok := ans["delivery_mode"]; ok {
			resp.Delivery = interpretDeliveryAnswer(dm)
		}
	}

	fp, slotNudges := interpretComposerFastPath(req, trimmed, actx, ans, &resp)
	resp.FastPath = fp
	resp.Nudges = append(resp.Nudges, slotNudges...)
	resp.Nudges = append(resp.Nudges, interpretComposerNudges(req, trimmed, actx, ans)...)
	return resp
}

func buildLocalResolvedTopicHint(parsed parsedTopicInput) *ComposerTopicPrediction {
	if parsed.TargetTopic != nil {
		return &ComposerTopicPrediction{
			Mode:               "existing",
			TopicID:            parsed.TargetTopic.ID,
			TopicSlug:          parsed.TargetTopic.Slug,
			TopicTitle:         parsed.TargetTopic.Title,
			Confidence:         1.0,
			ReferencedTopicIDs: parsed.ReferencedIDs,
		}
	}
	if parsed.ForceNew {
		return &ComposerTopicPrediction{
			Mode:               "new",
			Confidence:         1.0,
			ReferencedTopicIDs: parsed.ReferencedIDs,
		}
	}
	return nil
}

func interpretComposerTopicPrediction(
	cfg Config,
	actx composerAssistContext,
	ans map[string]DecisionAnswer,
	candSet map[string]Topic,
	briefingMap map[string]BriefingItem,
	metaMap map[string]topicCandidateMeta,
) *ComposerTopicPrediction {
	if len(actx.Candidates) == 0 && len(actx.BriefingItems) == 0 {
		return &ComposerTopicPrediction{Mode: "new", Confidence: 1.0}
	}
	cls, _ := interpretTopicClassifierAnswers(
		ans, actx.CleanText, actx.Candidates, candSet, briefingMap, metaMap,
		normalizeTopicsConfig(cfg.Topics).SmartContinueProb,
	)
	if cls.IsCompoundSplit {
		cp := ans["is_compound_multi_topic"].Prob("true")
		return &ComposerTopicPrediction{
			Mode:            "split",
			IsCompoundSplit: true,
			CompoundProb:    cp,
			Confidence:      cp,
		}
	}
	if cls.MatchedBriefingDigestID != "" {
		bTitle := cls.MatchedBriefingDigestID
		for _, it := range actx.BriefingItems {
			if it.ID == cls.MatchedBriefingDigestID {
				bTitle = it.Headline
				break
			}
		}
		return &ComposerTopicPrediction{
			Mode:             "briefing",
			BriefingDigestID: cls.MatchedBriefingDigestID,
			BriefingTitle:    bTitle,
			Confidence:       ans["target_topic"].Prob("triage:" + cls.MatchedBriefingDigestID),
		}
	}
	if cls.TopicID != "" {
		top := candSet[cls.TopicID]
		return &ComposerTopicPrediction{
			Mode:               "existing",
			TopicID:            top.ID,
			TopicSlug:          top.Slug,
			TopicTitle:         top.Title,
			Confidence:         ans["target_topic"].Prob(top.ID),
			ReferencedTopicIDs: cls.ReferencedTopicIDs,
		}
	}
	return &ComposerTopicPrediction{
		Mode:       "new",
		Confidence: max(ans["target_topic"].Prob("new_topic"), 0.5),
	}
}

func interpretDeliveryAnswer(dm DecisionAnswer) *ComposerDeliveryHint {
	pQueue := dm.Prob("queue")
	pCancel := dm.Prob("cancel_replace")
	pSteer := dm.Prob("steer")
	if pCancel >= 0.78 && (dm.Value == "cancel_replace" || pCancel >= max(pQueue, pSteer)) {
		return &ComposerDeliveryHint{Mode: "cancel_replace", Confidence: pCancel}
	}
	if pQueue >= 0.70 && (dm.Value == "queue" || pQueue >= pSteer) {
		return &ComposerDeliveryHint{Mode: "queue", Confidence: pQueue}
	}
	return &ComposerDeliveryHint{Mode: "steer", Confidence: max(pSteer, dm.Confidence)}
}

func findCandidateAction(actions []ComposerAction, id string) (ComposerAction, bool) {
	for _, a := range actions {
		if a.ID == id {
			return a, true
		}
	}
	return ComposerAction{}, false
}

func decorateFastPathFromAction(hint *ComposerFastPathHint, act ComposerAction, hasAction bool) *ComposerFastPathHint {
	if hint == nil || !hasAction {
		return hint
	}
	hint.ActionID = act.ID
	hint.Source = act.Source
	hint.TargetKind = act.TargetKind
	hint.ExecutionPolicy = act.ExecutionPolicy
	hint.HasForm = actionHasForm(act)
	return hint
}

func interpretComposerFastPath(
	req ComposerAssistRequest,
	trimmed string,
	actx composerAssistContext,
	ans map[string]DecisionAnswer,
	resp *ComposerAssistResponse,
) (*ComposerFastPathHint, []ComposerNudge) {
	fp, ok := ans["fast_path"]
	if !ok {
		return nil, nil
	}
	kind := strings.TrimSpace(fp.Value)
	prob := fp.Prob(kind)
	if kind == "" || kind == "none" || prob < 0.80 {
		return nil, nil
	}
	act, hasAct := findCandidateAction(actx.CandidateActions, kind)

	if kind == "slash_new" {
		if len(strings.Fields(trimmed)) > 5 && len([]rune(trimmed)) >= 24 {
			resp.Topic = &ComposerTopicPrediction{Mode: "new", Confidence: prob}
			return nil, nil
		}
		return decorateFastPathFromAction(&ComposerFastPathHint{
			Kind:         "slash_new",
			Confidence:   prob,
			AutoExecute:  prob >= 0.86,
			Label:        "Start new topic",
			SlashCommand: "/new",
		}, act, hasAct), nil
	}

	switch kind {
	case "spawn_session":
		hint, nudges := interpretSpawnFastPath(prob, actx, ans)
		if match := overlappingSession(req, actx.Fleet.Peers, hint, ans); match != nil {
			nudges = append(nudges, *match)
		}
		return decorateFastPathFromAction(hint, act, hasAct), nudges
	case "follow_up_peer":
		hint, nudges := interpretFollowUpFastPath(prob, actx, ans)
		return decorateFastPathFromAction(hint, act, hasAct), nudges
	case "slash_merge":
		return decorateFastPathFromAction(interpretMergeFastPath(prob, req, actx, ans), act, hasAct), nil
	case "slash_done":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Close topic"}, act, hasAct), nil
	case "slash_archive":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Archive topic"}, act, hasAct), nil
	case "slash_tidy":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Tidy topics", SlashCommand: "/tidy"}, act, hasAct), nil
	case "slash_grant":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Grant Vault 30m", SlashCommand: "/grant 30m"}, act, hasAct), nil
	case "slash_revoke":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Revoke Vault grant", SlashCommand: "/revoke"}, act, hasAct), nil
	case "cancel_run":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Stop active run"}, act, hasAct), nil
	case "open_schedules":
		return decorateFastPathFromAction(&ComposerFastPathHint{Kind: kind, Confidence: prob, AutoExecute: prob >= 0.86, Label: "Open schedules"}, act, hasAct), nil
	default:
		if !hasAct {
			return nil, nil
		}
		autoExec := prob >= 0.86 && act.ExecutionPolicy == ActionPolicyAuto
		return decorateFastPathFromAction(&ComposerFastPathHint{
			Kind:        act.ID,
			Confidence:  prob,
			AutoExecute: autoExec,
			Label:       act.Label,
		}, act, true), nil
	}
}

func resolveFastPathSpawnDevice(actx composerAssistContext, ans map[string]DecisionAnswer) string {
	if td, ok := ans["target_device"]; ok && td.Value != "" && td.Value != "auto" && td.Prob(td.Value) >= 0.65 {
		return td.Value
	}
	var workstations []string
	for _, d := range actx.Fleet.OnlineDevices {
		if actx.Fleet.LighthouseDevice == "" || !strings.EqualFold(d, actx.Fleet.LighthouseDevice) {
			workstations = append(workstations, d)
		}
	}
	if len(workstations) == 1 {
		return workstations[0]
	}
	return ""
}

func buildFastPathRepoNudge(prob float64, actx composerAssistContext, ans map[string]DecisionAnswer) (ComposerNudge, bool) {
	if len(actx.Fleet.Repos) == 0 {
		return ComposerNudge{}, false
	}
	opts := make([]ComposerOption, 0, min(4, len(actx.Fleet.Repos)))
	for _, r := range actx.Fleet.Repos {
		opts = append(opts, ComposerOption{Label: cmp.Or(r.Repo, r.Path), Value: r.Path})
		if len(opts) >= 4 {
			break
		}
	}
	return ComposerNudge{
		Kind:       "pick_repo",
		Label:      "Pick repo",
		Options:    opts,
		Confidence: max(ans["missing_slot"].Prob("target_repo"), prob),
	}, true
}

func buildFastPathDeviceNudge(prob float64, actx composerAssistContext, ans map[string]DecisionAnswer) (ComposerNudge, bool) {
	if len(actx.Fleet.OnlineDevices) < 2 {
		return ComposerNudge{}, false
	}
	opts := make([]ComposerOption, 0, min(4, len(actx.Fleet.OnlineDevices)))
	for _, d := range actx.Fleet.OnlineDevices {
		opts = append(opts, ComposerOption{Label: d, Value: d})
		if len(opts) >= 4 {
			break
		}
	}
	return ComposerNudge{
		Kind:       "pick_device",
		Label:      "Pick device",
		Options:    opts,
		Confidence: max(ans["missing_slot"].Prob("target_device"), prob),
	}, true
}

func onlineDevicesForRepoPath(fleet composerFleetSnapshot, repoPath string) []string {
	cleanPath := strings.TrimSpace(repoPath)
	if cleanPath == "" {
		return nil
	}
	onlineSet := make(map[string]bool, len(fleet.OnlineDevices))
	for _, d := range fleet.OnlineDevices {
		onlineSet[strings.ToLower(strings.TrimSpace(d))] = true
	}
	var matched []string
	for _, r := range fleet.Repos {
		if strings.TrimSpace(r.Device) == "" || !strings.EqualFold(strings.TrimSpace(r.Path), cleanPath) {
			continue
		}
		if len(onlineSet) > 0 && !onlineSet[strings.ToLower(strings.TrimSpace(r.Device))] {
			continue
		}
		if fleet.LighthouseDevice != "" && strings.EqualFold(r.Device, fleet.LighthouseDevice) {
			continue
		}
		if !containsFold(matched, r.Device) {
			matched = append(matched, r.Device)
		}
	}
	return matched
}

func reconcileSpawnDeviceWithRepo(device, repoPath string, fleet composerFleetSnapshot, ans map[string]DecisionAnswer) string {
	repoDevs := onlineDevicesForRepoPath(fleet, repoPath)
	if len(repoDevs) != 1 {
		return device
	}
	tdProb := 0.0
	if td, ok := ans["target_device"]; ok && td.Value != "" {
		tdProb = td.Prob(td.Value)
	}
	if device == "" || (!strings.EqualFold(device, repoDevs[0]) && tdProb < 0.85) {
		return repoDevs[0]
	}
	return device
}

func interpretSpawnFastPath(prob float64, actx composerAssistContext, ans map[string]DecisionAnswer) (*ComposerFastPathHint, []ComposerNudge) {
	device := resolveFastPathSpawnDevice(actx, ans)

	harness := "claude"
	if th, ok := ans["target_harness"]; ok && th.Value != "" && th.Value != "auto" && th.Prob(th.Value) >= 0.60 {
		harness = th.Value
	}

	repoPath := ""
	if tr, ok := ans["target_repo"]; ok && tr.Value != "" && tr.Value != "none" && tr.Prob(tr.Value) >= 0.65 {
		repoPath = tr.Value
	}
	device = reconcileSpawnDeviceWithRepo(device, repoPath, actx.Fleet, ans)

	isLH := actx.Fleet.LighthouseDevice != "" && strings.EqualFold(device, actx.Fleet.LighthouseDevice)
	label := "Spawn " + harness
	if device != "" {
		label += " on " + device
	}

	var nudges []ComposerNudge
	if repoPath == "" {
		if nudge, ok := buildFastPathRepoNudge(prob, actx, ans); ok {
			nudges = append(nudges, nudge)
		}
	}
	if device == "" {
		if nudge, ok := buildFastPathDeviceNudge(prob, actx, ans); ok {
			nudges = append(nudges, nudge)
		}
	}

	return &ComposerFastPathHint{
		Kind:        "spawn_session",
		Confidence:  prob,
		AutoExecute: prob >= 0.86 && !isLH,
		Label:       label,
		Device:      device,
		Harness:     harness,
		RepoPath:    repoPath,
	}, nudges
}

func interpretFollowUpFastPath(prob float64, actx composerAssistContext, ans map[string]DecisionAnswer) (*ComposerFastPathHint, []ComposerNudge) {
	var peer composerPeerInfo
	if tp, ok := ans["target_peer"]; ok && tp.Value != "" && tp.Value != "none" && tp.Prob(tp.Value) >= 0.65 {
		for _, p := range actx.Fleet.Peers {
			if p.SessionID == tp.Value {
				peer = p
				break
			}
		}
	}
	if peer.SessionID == "" && len(actx.Fleet.Peers) == 1 {
		peer = actx.Fleet.Peers[0]
	}

	label := "Follow up peer"
	if peer.Handle != "" {
		label = "Send to @" + peer.Handle
	}

	var nudges []ComposerNudge
	if peer.SessionID == "" && len(actx.Fleet.Peers) > 0 {
		opts := make([]ComposerOption, 0, min(4, len(actx.Fleet.Peers)))
		for _, p := range actx.Fleet.Peers {
			opts = append(opts, ComposerOption{Label: cmp.Or(p.Handle, p.SessionID), Value: p.SessionID})
			if len(opts) >= 4 {
				break
			}
		}
		nudges = append(nudges, ComposerNudge{
			Kind:       "pick_peer",
			Label:      "Pick peer",
			Options:    opts,
			Confidence: max(ans["missing_slot"].Prob("target_peer"), prob),
		})
	}

	return &ComposerFastPathHint{
		Kind:          "follow_up_peer",
		Confidence:    prob,
		AutoExecute:   prob >= 0.86 && peer.SessionID != "",
		Label:         label,
		PeerSessionID: peer.SessionID,
		PeerHandle:    peer.Handle,
	}, nudges
}

func interpretMergeFastPath(prob float64, req ComposerAssistRequest, actx composerAssistContext, ans map[string]DecisionAnswer) *ComposerFastPathHint {
	var target *Topic
	if tt, ok := ans["target_topic"]; ok && tt.Value != "" && tt.Value != "new_topic" {
		for i := range actx.Ongoing {
			if actx.Ongoing[i].ID == tt.Value && actx.Ongoing[i].ID != req.FocusedTopicID {
				target = &actx.Ongoing[i]
				break
			}
		}
	}
	if target == nil {
		for i := range actx.Ongoing {
			if actx.Ongoing[i].ID != req.FocusedTopicID {
				target = &actx.Ongoing[i]
				break
			}
		}
	}
	if target == nil || target.Slug == "" {
		return nil
	}
	return &ComposerFastPathHint{
		Kind:               "slash_merge",
		Confidence:         prob,
		AutoExecute:        prob >= 0.86 && strings.TrimSpace(req.FocusedTopicID) != "",
		Label:              "Merge into $" + target.Slug,
		MergeTargetTopicID: target.ID,
		MergeTargetSlug:    target.Slug,
		SlashCommand:       "/merge $" + target.Slug,
	}
}

func interpretComposerNudges(
	req ComposerAssistRequest,
	trimmed string,
	actx composerAssistContext,
	ans map[string]DecisionAnswer,
) []ComposerNudge {
	var nudges []ComposerNudge
	if req.PendingFileCount == 0 {
		if ms, ok := ans["missing_slot"]; ok && ms.Value == "file_missing" && ms.Prob("file_missing") >= 0.75 {
			nudges = append(nudges, ComposerNudge{
				Kind:       "file_missing",
				Label:      "Attach file",
				Detail:     "Draft mentions a file or image, with none attached yet",
				Confidence: ms.Prob("file_missing"),
			})
		}
	}
	if !req.LocationActive {
		if p := ans["needs_location"].Prob("true"); p >= 0.75 {
			nudges = append(nudges, ComposerNudge{
				Kind:       "needs_location",
				Label:      "Share location",
				Confidence: p,
			})
		}
	}
	if !req.HasVaultGrant {
		if p := ans["needs_vault_grant"].Prob("true"); p >= 0.78 {
			nudges = append(nudges, ComposerNudge{
				Kind:       "needs_vault_grant",
				Label:      "Grant Vault 30m",
				Confidence: p,
			})
		}
	}
	if req.SandboxMode == "" || req.SandboxMode == "auto" {
		if p := ans["needs_sandbox"].Prob("true"); p >= 0.78 {
			nudges = append(nudges, ComposerNudge{
				Kind:       "needs_sandbox",
				Label:      "Sandbox: Force",
				Confidence: p,
			})
		}
	}
	if tc, ok := ans["target_channel"]; ok && tc.Value != "" && tc.Value != actx.Channel.ID && tc.Prob(tc.Value) >= 0.82 {
		for _, c := range actx.WritableChannels {
			if c.ID == tc.Value {
				nudges = append(nudges, ComposerNudge{
					Kind:          "wrong_channel",
					Label:         "Switch to #" + c.ID,
					TargetChannel: c.ID,
					Confidence:    tc.Prob(tc.Value),
				})
				break
			}
		}
	}
	if hasLikelySecretText(trimmed) {
		nudges = append(nudges, ComposerNudge{
			Kind:       "sensitive_warning",
			Label:      "Check secret or token",
			Detail:     "Draft matches a secret or private key pattern",
			Confidence: 1.0,
		})
	} else if p := ans["sensitive_warning"].Prob("true"); p >= 0.82 {
		nudges = append(nudges, ComposerNudge{
			Kind:       "sensitive_warning",
			Label:      "Check sensitive action",
			Detail:     "Draft may include sensitive credentials or a destructive command",
			Confidence: p,
		})
	}
	return nudges
}

func hasLikelySecretText(text string) bool {
	for _, re := range composerSecretPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func collectWarmupMCPServers(
	actx composerAssistContext,
	topicPred *ComposerTopicPrediction,
	fastPath *ComposerFastPathHint,
	ans map[string]DecisionAnswer,
) ([]string, string) {
	coldSet := make(map[string]bool, len(actx.ColdOnDemandMCP))
	for _, name := range actx.ColdOnDemandMCP {
		coldSet[name] = true
	}

	var toWarm []string
	seen := make(map[string]bool)
	addServer := func(raw string) {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] || !coldSet[clean] {
			return
		}
		seen[clean] = true
		toWarm = append(toWarm, clean)
	}

	if wm, ok := ans["warm_mcp_server"]; ok && wm.Value != "" && wm.Value != "none" && wm.Prob(wm.Value) >= 0.70 {
		addServer(wm.Value)
	}
	if fastPath != nil && fastPath.ActionID != "" {
		if act, ok := findCandidateAction(actx.CandidateActions, fastPath.ActionID); ok && act.TargetKind == ActionTargetMCP {
			if srv, _, ok := parseActionMCPTarget(act.TargetRef); ok {
				addServer(srv)
			}
		}
	}
	predictedTopicID := ""
	if topicPred != nil && topicPred.TopicID != "" {
		predictedTopicID = topicPred.TopicID
		for _, t := range actx.Candidates {
			if t.ID == predictedTopicID {
				for _, srv := range t.ActiveMCPServers {
					addServer(srv)
				}
				break
			}
		}
	}
	return toWarm, predictedTopicID
}

func (e *Engine) claimComposerWarmupServers(servers []string) []string {
	if len(servers) == 0 || e.mcp == nil {
		return nil
	}
	now := time.Now()
	var ready []string
	e.composerWarmMu.Lock()
	if e.composerWarmAt == nil {
		e.composerWarmAt = make(map[string]time.Time)
	}
	for _, name := range servers {
		if last, ok := e.composerWarmAt[name]; ok && now.Sub(last) < composerWarmCooldown {
			continue
		}
		e.composerWarmAt[name] = now
		ready = append(ready, name)
	}
	e.composerWarmMu.Unlock()
	return ready
}

func (e *Engine) scheduleComposerWarmup(
	ctx context.Context,
	actx composerAssistContext,
	topicPred *ComposerTopicPrediction,
	fastPath *ComposerFastPathHint,
	ans map[string]DecisionAnswer,
) []string {
	toWarm, predictedTopicID := collectWarmupMCPServers(actx, topicPred, fastPath, ans)
	readyServers := e.claimComposerWarmupServers(toWarm)

	if len(readyServers) > 0 || predictedTopicID != "" {
		bgBase := context.WithoutCancel(ctx)
		go func(baseCtx context.Context, servers []string, chID, tid string) {
			warmCtx, cancel := context.WithTimeout(baseCtx, composerWarmTimeout)
			defer cancel()
			for _, name := range servers {
				_ = e.mcp.WarmServer(warmCtx, name)
			}
			if tid != "" && e.store != nil {
				_, _ = e.store.ListMessagesByTopic(chID, tid, 20)
			}
		}(bgBase, readyServers, actx.Channel.ID, predictedTopicID)
	}

	return readyServers
}

func decodeProviderDevices(raw any) (online []string, known []string) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, nil
	}
	type nodeItem struct {
		Device string `json:"device"`
		Online bool   `json:"online"`
	}
	var nodes []nodeItem
	if len(b) > 0 && b[0] == '[' {
		_ = json.Unmarshal(b, &nodes)
	} else {
		var wrapper struct {
			Nodes []nodeItem `json:"nodes"`
		}
		_ = json.Unmarshal(b, &wrapper)
		nodes = wrapper.Nodes
	}
	seenKnown := make(map[string]bool, len(nodes))
	seenOnline := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		dev := strings.TrimSpace(n.Device)
		if dev == "" {
			continue
		}
		if !seenKnown[dev] {
			seenKnown[dev] = true
			known = append(known, dev)
		}
		if n.Online && !seenOnline[dev] {
			seenOnline[dev] = true
			online = append(online, dev)
		}
	}
	sort.Strings(online)
	sort.Strings(known)
	return online, known
}

func decodeLivePeerInfos(raw any) []composerPeerInfo {
	list := decodeActivitySessions(raw)
	var out []composerPeerInfo
	for _, item := range list {
		sid := strings.TrimSpace(item.SessionID)
		if sid == "" || !item.isLive() {
			continue
		}
		out = append(out, composerPeerInfo{
			SessionID: sid,
			Handle:    cmp.Or(strings.TrimSpace(item.Handle), strings.TrimSpace(item.Name), sid),
			Device:    strings.TrimSpace(item.Device),
			Repo:      cmp.Or(strings.TrimSpace(item.Repo), strings.TrimSpace(item.RepoName)),
			Harness:   strings.TrimSpace(item.Harness),
			State:     strings.TrimSpace(item.State),
			Task:      item.overlapTask(),
		})
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func isTemporaryWorktreePath(rawPath string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/"))
	if norm == "" {
		return false
	}
	return strings.HasPrefix(norm, "/tmp/") ||
		strings.HasPrefix(norm, "/private/tmp/") ||
		strings.Contains(norm, "/.claude/worktrees/") ||
		strings.Contains(norm, "/.gemini/antigravity/worktrees/") ||
		strings.Contains(norm, "/worktrees/")
}

func decodeTrackedRepos(raw any) []composerRepoInfo {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	type rawPath struct {
		Device    string `json:"device"`
		Repo      string `json:"repo"`
		Path      string `json:"path"`
		TildePath string `json:"tilde_path"`
	}
	var list []rawPath
	if len(b) > 0 && b[0] == '[' {
		_ = json.Unmarshal(b, &list)
	} else {
		var wrapper struct {
			Paths []rawPath `json:"paths"`
		}
		_ = json.Unmarshal(b, &wrapper)
		list = wrapper.Paths
	}
	var out []composerRepoInfo
	seen := make(map[string]bool)
	for _, p := range list {
		pathVal := cmp.Or(strings.TrimSpace(p.TildePath), strings.TrimSpace(p.Path))
		if pathVal == "" || isTemporaryWorktreePath(pathVal) || isTemporaryWorktreePath(p.Path) {
			continue
		}
		dev := strings.TrimSpace(p.Device)
		dedupeKey := strings.ToLower(dev) + "|" + pathVal
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true
		repoName := strings.TrimSpace(p.Repo)
		if repoName == "" {
			parts := strings.Split(strings.TrimRight(pathVal, "/"), "/")
			repoName = parts[len(parts)-1]
		}
		out = append(out, composerRepoInfo{Device: dev, Repo: repoName, Path: pathVal})
		if len(out) >= 12 {
			break
		}
	}
	slices.SortFunc(out, func(a, b composerRepoInfo) int {
		if c := cmp.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Device, b.Device); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	return out
}
