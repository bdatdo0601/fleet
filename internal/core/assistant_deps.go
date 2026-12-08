package core

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/slacker"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

// AssistantDeps adapts core.Fleet into assistant.FleetDeps for owner-side RPC or direct wiring.
type AssistantDeps struct {
	fleet          *Fleet
	OnGrantHostACL func(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (assistant.POSIXPathGrant, error)
}

// NewAssistantDeps constructs an AssistantDeps backed by fleet.
func NewAssistantDeps(f *Fleet) *AssistantDeps {
	return &AssistantDeps{fleet: f}
}

func (d *AssistantDeps) ListProviders() (any, error) {
	return d.fleet.ListProviders()
}

func (d *AssistantDeps) ListAgents(device, repo, harness, state string, includeStale bool) (any, error) {
	return d.fleet.Agents.ListSessions(device, repo, harness, state, includeStale)
}

func (d *AssistantDeps) InspectAgent(target string) (any, error) {
	return d.fleet.Agents.GetSessionDetail(target, 30)
}

func (d *AssistantDeps) ListSessionEvents(target string, kinds []string, limit int) (any, error) {
	sess, evts, err := d.fleet.Agents.ListSessionEvents(target, kinds, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session_id": sess.SessionID, "events": evts}, nil
}

func (d *AssistantDeps) ListSessionArtifacts(target string) (any, error) {
	sess, arts, err := d.fleet.Agents.ListSessionArtifacts(target)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session_id": sess.SessionID, "git_diff_stat": sess.GitDiffStat, "artifacts": arts}, nil
}

func (d *AssistantDeps) ReadSessionArtifact(ctx context.Context, target, kind, path string, finalOnly bool, lastN, maxChars int) (any, error) {
	return d.fleet.ReadSessionArtifact(ctx, InternalAdminCaller(), target, kind, path, finalOnly, lastN, maxChars)
}

func (d *AssistantDeps) ListSessionNotes(target string, limit int) (any, error) {
	sess, notes, err := d.fleet.Agents.ListSessionNotes(target, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session_id": sess.SessionID, "notes": notes}, nil
}

func (d *AssistantDeps) AddSessionNote(target, author, body string) (any, error) {
	return d.fleet.Agents.AddSessionNote(target, author, body)
}

func (d *AssistantDeps) FetchAgentTranscript(ctx context.Context, req assistant.AgentTranscriptRequest) (any, error) {
	return d.fleet.ReadSessionArtifact(ctx, InternalAdminCaller(), req.Target, "transcript", "", req.FinalOnly, req.LastN, req.MaxChars)
}

func (d *AssistantDeps) FollowUpAgent(ctx context.Context, fromChannel, to, message, mode string) (any, error) {
	from := agents.AssistantSessionID(fromChannel)
	return d.fleet.FollowUpSession(ctx, InternalAdminCaller(), from, to, message, mode)
}

func (d *AssistantDeps) RespondPendingAgent(ctx context.Context, fromChannel, target string, req assistant.AgentRespondRequest) (any, error) {
	from := agents.AssistantSessionID(fromChannel)
	return d.fleet.RespondPendingSession(ctx, InternalAdminCaller(), from, target, RespondPendingRequest{
		ActionID:    req.ActionID,
		Decision:    req.Decision,
		Answer:      req.Answer,
		OptionIndex: req.OptionIndex,
		From:        from,
	})
}

func (d *AssistantDeps) AskAgent(ctx context.Context, fromChannel, to, question string, timeoutSec float64) (any, error) {
	from := agents.AssistantSessionID(fromChannel)
	return d.fleet.AskSession(ctx, InternalAdminCaller(), from, to, question, timeoutSec)
}

func (d *AssistantDeps) ListPaths(device, query string, limit int) (any, error) {
	list, err := d.fleet.Agents.ListPaths(device, query)
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (d *AssistantDeps) SpawnAgent(ctx context.Context, req assistant.SpawnAgentRequest) (assistant.SpawnAgentResult, error) {
	res, err := d.fleet.SpawnAgent(ctx, InternalAdminCaller(), SpawnAgentRequest{
		Source:   "assistant",
		Harness:  req.Harness,
		Backend:  req.Backend,
		Name:     req.Name,
		Device:   req.Device,
		RepoPath: req.RepoPath,
		Prompt:   req.Prompt,
		Model:    req.Model,
		Policy:   req.Policy,
		UseTmux:  req.UseTmux,
	})
	if err != nil {
		return assistant.SpawnAgentResult{}, err
	}
	return assistant.SpawnAgentResult{
		SessionID:    res.SessionID,
		TargetDevice: res.TargetDevice,
		Harness:      res.Harness,
		Backend:      res.Backend,
		SessionName:  res.SessionName,
		RepoPath:     res.RepoPath,
		Status:       res.Status,
		WorkerOnline: res.WorkerOnline,
	}, nil
}

func (d *AssistantDeps) KillAgent(ctx context.Context, sessionID string) (any, error) {
	return d.fleet.KillAgentContext(ctx, InternalAdminCaller(), sessionID)
}

func toAssistantWatchInfo(w agents.Watch) assistant.AgentWatchInfo {
	ch, ok := agents.ParseAssistantTarget(w.WatcherSession)
	if !ok {
		ch = "general"
	}
	return assistant.AgentWatchInfo{
		ID:             w.ID,
		ChannelID:      ch,
		TopicID:        w.TopicID,
		TargetSession:  w.TargetSession,
		TargetDevice:   w.TargetDevice,
		TargetName:     w.TargetName,
		Events:         w.Events,
		ExplicitEvents: w.ExplicitEvents,
		Once:           w.Once,
		CreatedAt:      w.CreatedAt,
		UpdatedAt:      w.UpdatedAt,
	}
}

func (d *AssistantDeps) WatchAgent(req assistant.AgentWatchRequest) (assistant.AgentWatchInfo, error) {
	w, err := d.fleet.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID(req.ChannelID),
		TopicID:        req.TopicID,
		Target:         req.Target,
		Events:         req.Events,
		ExplicitEvents: req.ExplicitEvents,
		Once:           req.Once,
		AllowPending:   true,
		PendingOnly:    req.PendingOnly,
	})
	if err != nil {
		return assistant.AgentWatchInfo{}, err
	}
	return toAssistantWatchInfo(w), nil
}

func (d *AssistantDeps) ListWatches(channelID string) ([]assistant.AgentWatchInfo, error) {
	ws := ""
	if strings.TrimSpace(channelID) != "" {
		ws = agents.AssistantSessionID(channelID)
	}
	list, err := d.fleet.Agents.ListWatches(agents.AssistantDevice, ws, "")
	if err != nil {
		return nil, err
	}
	out := make([]assistant.AgentWatchInfo, 0, len(list))
	for _, w := range list {
		out = append(out, toAssistantWatchInfo(w))
	}
	return out, nil
}

func (d *AssistantDeps) DeleteWatch(channelID, idOrTarget string) (int, error) {
	ws := ""
	if strings.TrimSpace(channelID) != "" {
		ws = agents.AssistantSessionID(channelID)
	}
	clean := strings.TrimSpace(idOrTarget)
	if strings.HasPrefix(clean, "w-") {
		return d.fleet.Agents.DeleteWatch(agents.AssistantDevice, true, clean, ws, "")
	}
	return d.fleet.Agents.DeleteWatch(agents.AssistantDevice, true, "", ws, clean)
}

func (d *AssistantDeps) SweepStaleAgents(now time.Time) {
	if d.fleet.Agents != nil {
		d.fleet.Agents.SweepStaleSessions(now)
	}
}

func (d *AssistantDeps) SystemHealth() (map[string]any, error) {
	out := map[string]any{}
	if devs, err := d.fleet.List(); err == nil {
		cutoff := time.Now().UTC().Add(14 * 24 * time.Hour)
		var expiring []map[string]any
		for _, dev := range devs {
			if dev.RevokedAt != nil && *dev.RevokedAt != "" {
				continue
			}
			if exp, pErr := time.Parse(time.RFC3339, dev.NotAfter); pErr == nil && !exp.After(cutoff) {
				expiring = append(expiring, map[string]any{"name": dev.Name, "not_after": dev.NotAfter})
			}
		}
		out["devices_total"] = len(devs)
		out["expiring_device_certs"] = expiring
	}
	if neb, err := ReadNebulaHealth(d.fleet.Root); err == nil {
		out["nebula"] = neb
	}
	if tlsCfg, err := d.fleet.TLSConfig(); err == nil && tlsCfg != nil {
		cert := tlsdns.InspectCert(d.fleet.Root+"/tls", tlsCfg.Domain, time.Now().UTC())
		out["tls"] = map[string]any{"domain": tlsCfg.Domain, "cert": cert}
	}
	if d.fleet.Slacker != nil {
		rts, _ := d.fleet.Slacker.ListRuntimes()
		out["slacker_runtimes"] = rts
	}
	if d.fleet.Agents != nil {
		var online map[string]bool
		if d.fleet.Broker != nil {
			online = d.fleet.Broker.OnlineDevices()
		}
		nodes, _ := d.fleet.Agents.ListNodes(online)
		out["nodes"] = nodes
		if usage, err := d.fleet.Agents.ListUsage(); err == nil {
			out["usage"] = usage
		}
	}
	return out, nil
}

func (d *AssistantDeps) LighthouseWorkerStatus() assistant.LighthouseWorkerStatus {
	lh, err := d.fleet.Registry.Lighthouse()
	if err != nil || lh == nil || lh.Name == "" {
		return assistant.LighthouseWorkerStatus{}
	}
	st := assistant.LighthouseWorkerStatus{Device: lh.Name}
	if d.fleet.Broker != nil {
		st.WorkerOnline = d.fleet.Broker.IsOnline(lh.Name)
	}
	if d.fleet.Agents != nil {
		if nodes, nErr := d.fleet.Agents.ListNodes(nil); nErr == nil {
			for _, n := range nodes {
				if n.Device == lh.Name {
					st.LastPollAt = n.LastSeenAt
					if d.fleet.Broker == nil {
						st.WorkerOnline = n.Online
					}
					break
				}
			}
		}
	}
	if cfg, cErr := agents.LoadRoutingConfig(d.fleet.AgentConfigPath); cErr == nil {
		if slices.Contains(cfg.DefaultDevices, lh.Name) {
			st.InDefaultDevices = true
		}
	}
	return st
}

func (d *AssistantDeps) MemorySearch(query, scope, kind, tier string, limit int) (any, error) {
	if strings.EqualFold(strings.TrimSpace(scope), "all") {
		scope = ""
	}
	return d.fleet.Memory.Search(memory.SearchFilter{
		Query: query,
		Scope: scope,
		Kind:  kind,
		Tier:  tier,
		Limit: limit,
	})
}

func (d *AssistantDeps) MemoryGet(scope, key string) (any, error) {
	return d.fleet.Memory.Get(scope, key, false)
}

func (d *AssistantDeps) MemorySet(scope, key, kind, tier, summary, body string) (any, error) {
	res, err := d.fleet.Memory.Upsert(memory.UpsertParams{
		Scope:   cmp.Or(scope, "global"),
		Key:     key,
		Kind:    cmp.Or(kind, "reference"),
		Tier:    cmp.Or(tier, "searchable"),
		Summary: summary,
		Body:    body,
		Source:  "fleet",
		Device:  "lighthouse",
		Harness: "assistant",
	})
	if err != nil {
		return nil, err
	}
	if res.Queued && d.fleet.Curator != nil {
		d.fleet.Curator.Notify()
	}
	return res, nil
}

func (d *AssistantDeps) MemoryContext(repo, device string) (string, error) {
	res, err := d.fleet.Memory.RenderContext(repo, device)
	if err != nil {
		return "", err
	}
	return res.Rendered, nil
}

func (d *AssistantDeps) ListMemoryProposals(status string, limit int) (any, error) {
	return d.fleet.Memory.ListProposals(status, limit)
}

func (d *AssistantDeps) DecideMemoryProposal(id int64, approve bool) (any, error) {
	prop, item, err := d.fleet.Memory.ResolveProposal(id, approve, "assistant")
	if err != nil {
		return nil, err
	}
	return map[string]any{"proposal": prop, "memory": item}, nil
}

func (d *AssistantDeps) slackClient() *slacker.SlackClient {
	if d.fleet.SlackClient != nil {
		return d.fleet.SlackClient
	}
	return &slacker.SlackClient{}
}

func (d *AssistantDeps) SlackChannels(ctx context.Context, account string, includeAll bool, limit int) (any, error) {
	cfg, err := slacker.LoadConfig(d.fleet.SlackerConfigPath)
	if err != nil {
		return nil, err
	}
	acctFilter := strings.ToLower(strings.TrimSpace(account))
	mapped := make([]slacker.ChannelMapping, 0, len(cfg.Channels))
	for _, ch := range cfg.SortedChannels() {
		if acctFilter != "" && cmp.Or(ch.Account, slacker.DefaultAccountID) != acctFilter {
			continue
		}
		mapped = append(mapped, ch)
	}
	res := map[string]any{"mapped_channels": mapped}
	if includeAll {
		acct, rErr := cfg.ResolveAccount(acctFilter, "")
		if rErr != nil {
			return nil, rErr
		}
		if acct.UserToken == "" {
			return nil, newFleetErr("account "+acct.ID+" has no user_token configured", 400)
		}
		chs, lErr := d.slackClient().ListUserChannels(ctx, acct.UserToken, limit)
		if lErr != nil {
			return nil, lErr
		}
		res["channels"] = chs
	}
	return res, nil
}

func (d *AssistantDeps) SlackRead(ctx context.Context, account, channel, threadTS, query, oldest string, limit int) (any, error) {
	cfg, err := slacker.LoadConfig(d.fleet.SlackerConfigPath)
	if err != nil {
		return nil, err
	}
	acct, err := cfg.ResolveAccount(account, channel)
	if err != nil {
		return nil, err
	}
	if acct.UserToken == "" {
		return nil, newFleetErr("account "+acct.ID+" has no user_token configured", 400)
	}
	return d.slackClient().ReadMessages(ctx, acct.UserToken, slacker.ReadMessagesOpts{
		ChannelID: channel,
		ThreadTS:  threadTS,
		Query:     query,
		Oldest:    oldest,
		Limit:     limit,
	})
}

func (d *AssistantDeps) SlackSend(ctx context.Context, account, channel, text, threadTS string) (any, error) {
	cfg, err := slacker.LoadConfig(d.fleet.SlackerConfigPath)
	if err != nil {
		return nil, err
	}
	acct, err := cfg.ResolveAccount(account, channel)
	if err != nil {
		return nil, err
	}
	if !cfg.CanSendToChannel(acct.ID, channel) {
		return nil, newFleetErr("channel "+channel+" is not mapped on account "+acct.ID, 403)
	}
	tok := cmp.Or(acct.BotToken, acct.UserToken)
	if tok == "" {
		return nil, newFleetErr("account "+acct.ID+" has no user_token or bot_token configured", 400)
	}
	return d.slackClient().PostMessage(ctx, tok, channel, text, threadTS)
}

func (d *AssistantDeps) ListEvents(f events.Filter) ([]events.Event, error) {
	if d.fleet.Events == nil {
		return nil, nil
	}
	return d.fleet.Events.List(f)
}

func (d *AssistantDeps) ObservedEventCategories(limit int) ([]events.ObservedEventCategory, error) {
	if d.fleet.Events == nil {
		return nil, nil
	}
	return d.fleet.Events.ObservedEventCategories(limit)
}

func (d *AssistantDeps) OwnerPolicy() (assistant.OwnerPolicy, error) {
	if d.fleet == nil || d.fleet.Root == "" {
		return assistant.DefaultOwnerPolicy(), nil
	}
	return assistant.LoadOwnerPolicy(d.fleet.Root)
}

func (d *AssistantDeps) GrantHostPathACL(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (assistant.POSIXPathGrant, error) {
	if d.OnGrantHostACL != nil {
		return d.OnGrantHostACL(ctx, path, mode, reason, approvalID, ticket, argsJSON)
	}
	return assistant.POSIXPathGrant{}, newFleetErr("POSIX ACL grant handler unavailable", 503)
}

func (d *AssistantDeps) PublishEvent(ev events.Event) (events.Event, bool, error) {
	if d.fleet.Events == nil {
		return events.Event{}, false, nil
	}
	return d.fleet.Events.Publish(ev)
}

func (d *AssistantDeps) SubscribeEvents() chan events.Event {
	if d.fleet.Events == nil {
		return make(chan events.Event)
	}
	return d.fleet.Events.Subscribe()
}

func (d *AssistantDeps) UnsubscribeEvents(ch chan events.Event) {
	if d.fleet.Events != nil {
		d.fleet.Events.Unsubscribe(ch)
	}
}

func (d *AssistantDeps) ListDeviceNames() []string {
	devs, err := d.fleet.List()
	if err != nil || len(devs) == 0 {
		return nil
	}
	names := make([]string, 0, len(devs))
	for _, dev := range devs {
		if dev.RevokedAt != nil && *dev.RevokedAt != "" {
			continue
		}
		if clean := strings.TrimSpace(dev.Name); clean != "" {
			names = append(names, clean)
		}
	}
	return names
}
