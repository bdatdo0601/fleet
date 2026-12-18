package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// CorrelationCandidate summarizes one candidate live Briefing surfaced by Tier A/B correlation.
type CorrelationCandidate struct {
	BriefingID string   `json:"briefing_id"`
	Headline   string   `json:"headline"`
	GroupLabel string   `json:"group_label,omitempty"`
	TrackKinds []string `json:"track_kinds,omitempty"`
	Source     string   `json:"source"`
	Confidence float64  `json:"confidence"`
	Margin     float64  `json:"margin,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// CorrelationResult holds the 3-tier cross-stream correlation decision for one DigestPacket.
type CorrelationResult struct {
	Verdict            string
	TargetBriefing     *BriefingItem
	MatchedTrack       *BriefingTrack
	TrackKind          string
	TrackLabel         string
	LinkSource         string
	Confidence         float64
	Margin             float64
	MatchedKeys        []string
	RelatedSessionID   string
	EntityKeys         []EntityKeyEntry
	CandidateBriefings []CorrelationCandidate
	MergeCandidates    []CorrelationCandidate
	NeverGroupKinds    map[string]bool
	HitRuleIDs         []string
}

func appendUniqueEntityKey(dst []EntityKeyEntry, seen map[string]bool, raw, explicitKind, source string) []EntityKeyEntry {
	ek, eKind, ok := normalizeBriefingEntityKey(raw, explicitKind)
	if !ok || seen[ek] {
		return dst
	}
	seen[ek] = true
	return append(dst, EntityKeyEntry{
		Key:    ek,
		Kind:   eKind,
		Source: source,
	})
}

func extractPRKeysFromEvent(ev events.Event, canonRepo string) []string {
	evURL := cmp.Or(strings.TrimSpace(ev.URL), strings.TrimSpace(strVal(ev.Payload["url"])))
	evType := normalizeGitHubEventType(ev.Type)
	var out []string
	seen := make(map[string]bool)
	add := func(repo, num string) {
		r := strings.ToLower(strings.TrimSpace(repo))
		n := strings.TrimSpace(num)
		if r == "" || !strings.Contains(r, "/") || n == "" {
			return
		}
		k := "gh:pr:" + r + "#" + n
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if prNum := cmp.Or(eventEntityString(ev, "pr_number"), extractGitHubPRNumber(ev, evURL, evType)); prNum != "" && canonRepo != "" {
		add(canonRepo, prNum)
	}
	checkPRURL := func(u string) {
		if idx := strings.Index(u, "/pull/"); idx > 0 {
			repo := extractCanonicalRepoFromGitHubURL(u[:idx+1])
			if m := ghPRURLRE.FindStringSubmatch(u); len(m) == 2 && repo != "" {
				add(repo, m[1])
			}
		}
	}
	checkPRURL(evURL)
	for _, l := range ev.Links {
		checkPRURL(l.URL)
	}
	if canonRepo != "" && (isReleaseGitHubEvent(evType, ev) || strings.HasPrefix(evType, "github.workflow_") || evType == "github.push") {
		for _, m := range ghMergeParenPRRE.FindAllStringSubmatch(ev.Title+"\n"+ev.Summary, 4) {
			if len(m) == 2 {
				add(canonRepo, m[1])
			}
		}
	}
	return out
}

// ExtractEventNarrowKeys extracts all narrow correlation keys from a single bus event.
func ExtractEventNarrowKeys(ev events.Event) []EntityKeyEntry {
	var out []EntityKeyEntry
	seen := make(map[string]bool)
	trustSrc := LinkSourceDeterministic
	if ev.Trust != nil && ev.Trust.Verdict == TrustVerdictUntrusted {
		trustSrc = "untrusted_event"
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	ghType := normalizeGitHubEventType(evType)
	if sid := strings.TrimSpace(cmp.Or(eventEntityString(ev, "session_id"), strVal(ev.Payload["session_id"]))); sid != "" {
		out = appendUniqueEntityKey(out, seen, "agent:"+sid, "session", LinkSourceDeterministic)
	} else if strings.HasPrefix(evType, "agent.") && strings.TrimSpace(ev.Subject) != "" {
		out = appendUniqueEntityKey(out, seen, "agent:"+strings.TrimSpace(ev.Subject), "session", LinkSourceDeterministic)
	}
	if tid := strings.TrimSpace(strVal(ev.Payload["topic_id"])); tid != "" {
		out = appendUniqueEntityKey(out, seen, "topic:"+tid, "topic", LinkSourceDeterministic)
	}
	canonRepo := extractCanonicalEventRepo(ev)
	if canonRepo != "" {
		if branch := extractEventBranch(ev); !isDefaultGitBranch(branch) {
			out = appendUniqueEntityKey(out, seen, "gh:branch:"+canonRepo+":"+strings.ToLower(branch), "gh_branch", trustSrc)
		}
		for _, prKey := range extractPRKeysFromEvent(ev, canonRepo) {
			out = appendUniqueEntityKey(out, seen, prKey, "gh_pr", trustSrc)
		}
		evURL := cmp.Or(strings.TrimSpace(ev.URL), strings.TrimSpace(strVal(ev.Payload["url"])))
		if sha := extractGitHubCommitSHA(ev, evURL); sha != "" {
			out = appendUniqueEntityKey(out, seen, "gh:commit:"+canonRepo+"@"+sha, "gh_commit", trustSrc)
		}
		if issueNum := extractGitHubIssueNumber(ev, evURL, ghType); issueNum != "" {
			out = appendUniqueEntityKey(out, seen, "gh:issue:"+canonRepo+"#"+issueNum, "gh_issue", trustSrc)
		}
	}
	if tk := deriveEventTraceKey(ev); tk != "" {
		out = appendUniqueEntityKey(out, seen, tk, "", trustSrc)
	}
	return out
}

// ExtractPacketNarrowKeys gathers narrow correlation keys across a DigestPacket, its raw events, and CorrelationRules.
func ExtractPacketNarrowKeys(
	pkt DigestPacket,
	rawEvs []DigestRawEvent,
	busMap map[int64]events.Event,
	corrRules []CorrelationRule,
) (keys []EntityKeyEntry, neverGroupKinds map[string]bool, hitRuleIDs []string) {
	seen := make(map[string]bool)
	src := LinkSourceDeterministic
	if !pkt.Trusted {
		src = "untrusted_event"
	}
	if sid := strings.TrimSpace(pkt.SessionID); sid != "" {
		keys = appendUniqueEntityKey(keys, seen, "agent:"+sid, "session", LinkSourceDeterministic)
	}
	if tk := strings.TrimSpace(pkt.TraceKey); tk != "" {
		keys = appendUniqueEntityKey(keys, seen, tk, "", src)
	}
	for _, l := range pkt.ExternalLinks {
		if m := ghPRURLRE.FindStringSubmatch(l.URL); len(m) == 2 {
			if repo := extractCanonicalRepoFromGitHubURL(l.URL); repo != "" {
				keys = appendUniqueEntityKey(keys, seen, "gh:pr:"+repo+"#"+m[1], "gh_pr", src)
			}
		}
	}
	for _, b := range pkt.Bindings {
		if ek, _, ok := topicBindingToNarrowKey(b); ok {
			keys = appendUniqueEntityKey(keys, seen, ek, "", src)
		}
	}
	for _, re := range rawEvs {
		ev, ok := busMap[re.RawEventID]
		if !ok {
			ev = busEventFromDigestRaw(pkt, re)
		}
		for _, ek := range ExtractEventNarrowKeys(ev) {
			if !seen[ek.Key] {
				seen[ek.Key] = true
				keys = append(keys, ek)
			}
		}
	}
	extraKeys, neverKinds, ruleHits := EvaluateCorrelationRulesForPacket(corrRules, pkt, rawEvs, busMap)
	for _, ek := range extraKeys {
		if !seen[ek.Key] {
			seen[ek.Key] = true
			keys = append(keys, ek)
		}
	}
	return keys, neverKinds, ruleHits
}

func inferTrackKind(pkt DigestPacket, rawEvs []DigestRawEvent, keys []EntityKeyEntry) string {
	cat := strings.ToLower(strings.TrimSpace(pkt.Category))
	traceL := strings.ToLower(strings.TrimSpace(pkt.TraceKey))
	if cat == "agent" || pkt.SessionID != "" || strings.HasPrefix(traceL, "agent:") {
		return "agent"
	}
	if strings.HasPrefix(traceL, "gh:release:") {
		return "release"
	}
	for _, re := range rawEvs {
		evType := normalizeGitHubEventType(re.EventType)
		if isReleaseGitHubEvent(evType, events.Event{Type: re.EventType, Title: re.Title}) {
			return "release"
		}
	}
	if cat == "github" || strings.HasPrefix(traceL, "gh:") {
		if strings.HasPrefix(traceL, "gh:pr:") {
			return "pr"
		}
		hasPR := false
		hasCI := false
		for _, re := range rawEvs {
			evType := normalizeGitHubEventType(re.EventType)
			if strings.HasPrefix(evType, "github.pr") {
				hasPR = true
			}
			if isCIGitHubEvent(evType) {
				hasCI = true
			}
		}
		if hasPR {
			return "pr"
		}
		if hasCI {
			return "ci"
		}
		for _, k := range keys {
			if k.Kind == "gh_pr" {
				return "pr"
			}
		}
		return "ci"
	}
	switch cat {
	case "slack", "mail", "calendar", "rss", "vault":
		return cat
	case "infra":
		return "incident"
	default:
		return "other"
	}
}

func defaultTrackLabel(pkt DigestPacket, kind, repo, branch string) string {
	switch kind {
	case "agent":
		for _, re := range pkt.RawEvents {
			if re.PayloadExcerpt != "" {
				var p map[string]any
				if json.Unmarshal([]byte(re.PayloadExcerpt), &p) == nil {
					if name := strings.TrimSpace(strVal(p["name"])); name != "" {
						return truncateText(name, 80)
					}
				}
			}
		}
		return truncateText(cmp.Or(pkt.SessionID, pkt.Title, "Session"), 80)
	case "pr":
		for _, l := range pkt.ExternalLinks {
			if strings.Contains(l.URL, "/pull/") && l.Label != "" {
				return truncateText(l.Label, 80)
			}
		}
		if strings.HasPrefix(strings.ToLower(pkt.TraceKey), "gh:pr:") {
			if _, num, ok := strings.Cut(pkt.TraceKey, "#"); ok && num != "" {
				return "PR #" + num
			}
		}
		return truncateText(cmp.Or(pkt.Title, "Pull Request"), 80)
	case "ci":
		if branch != "" {
			return truncateText("CI · "+branch, 80)
		}
		return truncateText(cmp.Or(pkt.Title, "CI"), 80)
	case "release":
		return truncateText(cmp.Or(pkt.Title, "Release"), 80)
	case "slack":
		for _, b := range pkt.Bindings {
			if b.Provider == "slack" && b.ChannelName != "" {
				return "Slack · #" + strings.TrimPrefix(b.ChannelName, "#")
			}
		}
		return truncateText(cmp.Or(pkt.Title, "Slack"), 80)
	case "rss":
		return truncateText(cmp.Or(extractRSSFeedSources(pkt), pkt.Title, "RSS"), 80)
	default:
		_ = repo
		return truncateText(cmp.Or(pkt.Title, pkt.Subject, kind), 80)
	}
}

func trackRepoPriority(kind string) int {
	switch kind {
	case "pr":
		return 5
	case "release":
		return 4
	case "ci":
		return 3
	case "agent":
		return 2
	default:
		return 1
	}
}

func computePrimaryDomainGroup(tracks []BriefingTrack, fallbackCat, fallbackRepo, fallbackSubj, fallbackGroupKey, fallbackGroupLabel string) (groupKey, groupLabel string) {
	bestRepo := ""
	bestRepoRank := 0
	for _, tr := range tracks {
		repo := strings.ToLower(strings.TrimSpace(tr.Repo))
		if !strings.Contains(repo, "/") {
			for _, l := range tr.ExternalLinks {
				if cr := extractCanonicalRepoFromGitHubURL(l.URL); cr != "" {
					repo = cr
					break
				}
			}
		}
		if strings.Contains(repo, "/") {
			r := trackRepoPriority(tr.Kind)
			if r > bestRepoRank {
				bestRepoRank = r
				bestRepo = repo
			}
		}
	}
	if bestRepo != "" {
		return "repo:" + bestRepo, bestRepo
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(fallbackRepo)), "/") {
		clean := strings.ToLower(strings.TrimSpace(fallbackRepo))
		return "repo:" + clean, clean
	}
	for _, tr := range tracks {
		switch tr.Kind {
		case "slack":
			if strings.HasPrefix(strings.ToLower(tr.TraceKey), "conv:slack:") {
				parts := strings.Split(strings.ToLower(tr.TraceKey), ":")
				if len(parts) >= 4 {
					gk := strings.Join(parts[:4], ":")
					gl := tr.Label
					if !strings.HasPrefix(strings.ToLower(gl), "slack") {
						gl = "Slack"
					}
					return gk, gl
				}
			}
			return cmp.Or(fallbackGroupKey, "slack"), cmp.Or(tr.Label, fallbackGroupLabel, "Slack")
		case "mail":
			return "mail", "Mail"
		case "rss":
			return cmp.Or(normalizeExplicitGroupKey(fallbackGroupKey), "rss"), cmp.Or(nonGenericGroupLabel(fallbackGroupLabel), "Reading & RSS")
		case "vault":
			return "vault", "Vault"
		case "calendar":
			return "calendar", "Calendar"
		case "incident":
			return "infra", "Infra"
		case "agent":
			return "agent", "Agent Sessions"
		}
	}
	_ = fallbackSubj
	return cmp.Or(normalizeExplicitGroupKey(fallbackGroupKey), fallbackCat, "other"), cmp.Or(nonGenericGroupLabel(fallbackGroupLabel), deriveCategoryGroupLabel(fallbackCat))
}

func keyStringSet(keys []EntityKeyEntry) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Key)
	}
	return out
}

func trackKindList(tracks []BriefingTrack) []string {
	out := make([]string, 0, len(tracks))
	for _, tr := range tracks {
		out = appendUniqueString(out, tr.Kind)
	}
	return out
}

func isBriefingExcludedForPacket(s *Store, b BriefingItem, pktKeys []string, pktTrace string, neverKinds map[string]bool, maxTracks int) bool {
	if maxTracks > 0 && len(b.Tracks) >= maxTracks {
		return true
	}
	for _, tr := range b.Tracks {
		if neverKinds != nil && neverKinds[tr.Kind] {
			return true
		}
	}
	srcKeys := append([]string(nil), pktKeys...)
	if pktTrace != "" {
		srcKeys = appendUniqueString(srcKeys, pktTrace)
	}
	candKeys := append([]string{b.TraceKey}, b.EntityKeys...)
	for _, tr := range b.Tracks {
		if tr.TraceKey != "" {
			candKeys = appendUniqueString(candKeys, tr.TraceKey)
		}
	}
	return s.IsBriefingPairExcluded(srcKeys, candKeys)
}

func findCIRelatedPRTrack(liveBoard []BriefingItem, keys []EntityKeyEntry, s *Store, pktTrace string) (*BriefingItem, *BriefingTrack, []string) {
	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k.Kind == "gh_pr" || k.Kind == "gh_branch" || k.Kind == "gh_commit" {
			keySet[strings.ToLower(k.Key)] = true
		}
	}
	if len(keySet) == 0 {
		return nil, nil, nil
	}
	srcList := keyStringSet(keys)
	for i := range liveBoard {
		b := &liveBoard[i]
		var matched []string
		for _, ek := range b.EntityKeys {
			if keySet[strings.ToLower(ek)] {
				matched = appendUniqueString(matched, ek)
			}
		}
		for _, tr := range b.Tracks {
			if tr.TraceKey != "" && keySet[strings.ToLower(tr.TraceKey)] {
				matched = appendUniqueString(matched, tr.TraceKey)
			}
			if trRepo := strings.ToLower(strings.TrimSpace(tr.Repo)); strings.Contains(trRepo, "/") && !isDefaultGitBranch(tr.Branch) {
				bk := "gh:branch:" + trRepo + ":" + strings.ToLower(strings.TrimSpace(tr.Branch))
				if keySet[bk] {
					matched = appendUniqueString(matched, bk)
				}
			}
		}
		if len(matched) == 0 {
			continue
		}
		for j := range b.Tracks {
			if b.Tracks[j].Kind == "pr" {
				if s.IsBriefingPairExcluded(append(srcList, pktTrace), append([]string{b.TraceKey}, b.EntityKeys...)) {
					break
				}
				tr := b.Tracks[j]
				return b, &tr, matched
			}
		}
	}
	return nil, nil, nil
}

func foldCIIntoExistingPRTrack(brief *BriefingItem, keys []EntityKeyEntry) *BriefingTrack {
	if brief == nil {
		return nil
	}
	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		keySet[strings.ToLower(k.Key)] = true
	}
	var prTracks []BriefingTrack
	for _, tr := range brief.Tracks {
		if tr.Kind != "pr" {
			continue
		}
		prTracks = append(prTracks, tr)
		if tr.TraceKey != "" && keySet[strings.ToLower(tr.TraceKey)] {
			match := tr
			return &match
		}
		if trRepo := strings.ToLower(strings.TrimSpace(tr.Repo)); strings.Contains(trRepo, "/") && !isDefaultGitBranch(tr.Branch) {
			if keySet["gh:branch:"+trRepo+":"+strings.ToLower(strings.TrimSpace(tr.Branch))] {
				match := tr
				return &match
			}
		}
	}
	if len(prTracks) == 1 {
		match := prTracks[0]
		return &match
	}
	return nil
}

func findMergeCandidatesForBriefing(
	s *Store,
	primaryID string,
	liveBoard []BriefingItem,
	keys []EntityKeyEntry,
	pktTrace string,
	neverKinds map[string]bool,
) []CorrelationCandidate {
	if len(keys) == 0 || len(liveBoard) == 0 {
		return nil
	}
	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		keySet[strings.ToLower(k.Key)] = true
	}
	srcList := keyStringSet(keys)
	var out []CorrelationCandidate
	for _, b := range liveBoard {
		if b.ID == primaryID || !isLiveBriefingState(b.State) {
			continue
		}
		if isBriefingExcludedForPacket(s, b, srcList, pktTrace, neverKinds, 0) {
			continue
		}
		matched := false
		for _, ek := range b.EntityKeys {
			if keySet[strings.ToLower(ek)] {
				matched = true
				break
			}
		}
		if !matched && b.TraceKey != "" && keySet[strings.ToLower(b.TraceKey)] {
			matched = true
		}
		if matched {
			out = append(out, CorrelationCandidate{
				BriefingID: b.ID,
				Headline:   b.Headline,
				GroupLabel: b.GroupLabel,
				TrackKinds: trackKindList(b.Tracks),
				Source:     LinkSourceDeterministic,
				Confidence: 1.0,
				Reason:     "shared narrow entity key",
			})
		}
	}
	return out
}

func sessionSnapMatchesGitHubKeys(s attentionAgentSnapshot, prKeys, branchKeys map[string]bool, rawRepo string) bool {
	canonRepo := cmp.Or(events.CanonicalRepoFromRemoteURL(s.GitRemoteURL), strings.ToLower(strings.TrimSpace(s.Repo)))
	if !strings.Contains(canonRepo, "/") {
		canonRepo = strings.ToLower(strings.TrimSpace(rawRepo))
	}
	for _, l := range s.ExternalLinks {
		if m := ghPRURLRE.FindStringSubmatch(l.URL); len(m) == 2 {
			if r := extractCanonicalRepoFromGitHubURL(l.URL); r != "" && prKeys["gh:pr:"+r+"#"+m[1]] {
				return true
			}
		}
	}
	return canonRepo != "" && !isDefaultGitBranch(s.Branch) && branchKeys["gh:branch:"+canonRepo+":"+strings.ToLower(strings.TrimSpace(s.Branch))]
}

func (e *Engine) findUniqueLiveSessionForGitHubPacket(keys []EntityKeyEntry, rawRepo string) string {
	if e == nil || e.deps == nil || len(keys) == 0 {
		return ""
	}
	prKeys := make(map[string]bool)
	branchKeys := make(map[string]bool)
	for _, k := range keys {
		switch k.Kind {
		case "gh_pr":
			prKeys[k.Key] = true
		case "gh_branch":
			branchKeys[k.Key] = true
		}
	}
	if len(prKeys) == 0 && len(branchKeys) == 0 {
		return ""
	}
	raw, err := e.deps.ListAgents("", "", "", "", false)
	if err != nil || raw == nil {
		return ""
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	var snaps []attentionAgentSnapshot
	if json.Unmarshal(b, &snaps) != nil {
		return ""
	}
	var matches []string
	for _, s := range snaps {
		if sessionSnapMatchesGitHubKeys(s, prKeys, branchKeys, rawRepo) {
			matches = appendUniqueString(matches, s.SessionID)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}

func (e *Engine) hasCompetingPRKey(b BriefingItem, trackKind string, keys []EntityKeyEntry) bool {
	if trackKind != "pr" {
		return false
	}
	incomingPRs := make(map[string]bool)
	for _, k := range keys {
		if k.Kind == "gh_pr" {
			incomingPRs[k.Key] = true
		}
	}
	if len(incomingPRs) == 0 {
		return false
	}
	for _, tr := range b.Tracks {
		if tr.Kind != "pr" {
			continue
		}
		lowT := strings.ToLower(tr.TraceKey)
		if strings.HasPrefix(lowT, "gh:pr:") && !incomingPRs[lowT] {
			return true
		}
	}
	return false
}

func (e *Engine) buildJevCandidateChoices(
	gCfg *BriefingGroupingConfig,
	pkt DigestPacket,
	keys []EntityKeyEntry,
	liveBoard []BriefingItem,
	neverKinds map[string]bool,
) (map[string]string, map[string]BriefingItem) {
	srcKeys := keyStringSet(keys)
	criteria := make(map[string]string, 13)
	byID := make(map[string]BriefingItem, 12)
	for _, b := range liveBoard {
		if isBriefingExcludedForPacket(e.store, b, srcKeys, pkt.TraceKey, neverKinds, gCfg.MaxTracksPerBriefing) {
			continue
		}
		byID[b.ID] = b
		var trParts []string
		for _, tr := range b.Tracks {
			trParts = append(trParts, tr.Kind+":"+tr.Label+"("+tr.Status+")")
		}
		desc := b.Headline
		if len(trParts) > 0 {
			desc += " | tracks: " + strings.Join(trParts, ", ")
		}
		if b.GroupLabel != "" {
			desc += " | domain: " + b.GroupLabel
		}
		criteria[b.ID] = truncateText(desc, 220)
		if len(byID) >= 12 {
			break
		}
	}
	if len(byID) == 0 {
		return nil, nil
	}
	criteria["new_briefing"] = "Independent issue, different PR/task, or unrelated request requiring its own Briefing"
	return criteria, byID
}

func collectJevSuggestedCandidates(gCfg *BriefingGroupingConfig, ans DecisionAnswer, byID map[string]BriefingItem) (runnerUp float64, candidates []CorrelationCandidate) {
	choice := strings.TrimSpace(ans.Value)
	for k, pv := range ans.Probabilities {
		if k != choice && pv > runnerUp {
			runnerUp = pv
		}
		if k != "new_briefing" && pv >= gCfg.JevSuggestThreshold {
			if cb, exists := byID[k]; exists {
				candidates = append(candidates, CorrelationCandidate{
					BriefingID: cb.ID,
					Headline:   cb.Headline,
					GroupLabel: cb.GroupLabel,
					TrackKinds: trackKindList(cb.Tracks),
					Source:     LinkSourceJev,
					Confidence: pv,
					Reason:     "Jev semantic match",
				})
			}
		}
	}
	slices.SortStableFunc(candidates, func(a, b CorrelationCandidate) int {
		switch {
		case a.Confidence > b.Confidence:
			return -1
		case a.Confidence < b.Confidence:
			return 1
		default:
			return 0
		}
	})
	return runnerUp, candidates
}

func (e *Engine) evaluateJevChoiceAnswer(
	gCfg *BriefingGroupingConfig,
	pkt DigestPacket,
	trackKind string,
	keys []EntityKeyEntry,
	ans DecisionAnswer,
	byID map[string]BriefingItem,
) (verdict string, winner *BriefingItem, prob, margin float64, candidates []CorrelationCandidate) {
	choice := strings.TrimSpace(ans.Value)
	if choice == "" || choice == "new_briefing" {
		return "none", nil, 0, 0, nil
	}
	winBrief, found := byID[choice]
	if !found {
		return "none", nil, 0, 0, nil
	}
	p := ans.Confidence
	if p == 0 && len(ans.Probabilities) > 0 {
		p = ans.Probabilities[choice]
	}
	runnerUp, candidates := collectJevSuggestedCandidates(gCfg, ans, byID)
	m := p - runnerUp
	capped := false
	if e.hasCompetingPRKey(winBrief, trackKind, keys) {
		capped = true
		p = min(p, 0.70)
	}
	if !pkt.Trusted && winBrief.Trusted && gCfg.UntrustedSemanticMode == UntrustedSemanticSuggestOnly {
		capped = true
		p = min(p, 0.80)
	}
	if !capped && p >= gCfg.JevAutoAttachThreshold && m >= gCfg.JevAutoAttachMargin {
		return "jev_attach", &winBrief, p, m, candidates
	}
	if p < gCfg.JevSuggestThreshold {
		return "none", nil, p, m, nil
	}
	if len(candidates) == 0 {
		candidates = []CorrelationCandidate{{
			BriefingID: winBrief.ID,
			Headline:   winBrief.Headline,
			GroupLabel: winBrief.GroupLabel,
			TrackKinds: trackKindList(winBrief.Tracks),
			Source:     LinkSourceJev,
			Confidence: p,
			Margin:     m,
			Reason:     "Jev medium-confidence match",
		}}
	}
	return "jev_medium", &winBrief, p, m, candidates
}

func (e *Engine) runJevCorrelationClassifier(
	ctx context.Context,
	cfg Config,
	gCfg *BriefingGroupingConfig,
	pkt DigestPacket,
	trackKind string,
	keys []EntityKeyEntry,
	liveBoard []BriefingItem,
	neverKinds map[string]bool,
	lessons []string,
) (verdict string, winner *BriefingItem, prob, margin float64, candidates []CorrelationCandidate) {
	if e.llm == nil || (strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled) || len(liveBoard) == 0 {
		return "none", nil, 0, 0, nil
	}
	if strings.TrimSpace(cfg.Models.Decision) == "" {
		return "none", nil, 0, 0, nil
	}
	criteria, byID := e.buildJevCandidateChoices(gCfg, pkt, keys, liveBoard, neverKinds)
	if len(byID) == 0 {
		return "none", nil, 0, 0, nil
	}
	instructions := "Select the target briefing ONLY if this event clearly belongs to the exact same deliverable, PR, user request, or incident. Different PRs or unrelated bugs in the same repo must choose new_briefing. Also match an existing rolling digest/feed briefing (e.g. RSS/reading/newsletters) when the incoming event is another update to the same digest stream."
	if gCfg.GroupingInstructions != "" {
		instructions += "\nUser instructions: " + gCfg.GroupingInstructions
	}
	if len(lessons) > 0 {
		instructions += "\nRecent feedback: " + strings.Join(lessons[:min(len(lessons), 4)], "; ")
	}
	state := map[string]any{
		"incoming": map[string]any{
			"category": pkt.Category,
			"kind":     trackKind,
			"repo":     pkt.Repo,
			"title":    pkt.Title,
			"summary":  truncateText(pkt.Summary, 300),
			"keys":     keyStringSet(keys),
		},
	}
	dCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	dCtx = telemetry.WithInferenceMeta(dCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "triage.correlation",
	})
	ansMap, err := e.llm.DecideState(dCtx, cfg, state, []DecisionQuestion{{
		ID:           "target_briefing",
		Type:         "choice",
		Instructions: instructions,
		Criteria:     criteria,
	}})
	if err != nil {
		return "none", nil, 0, 0, nil
	}
	ans, ok := ansMap["target_briefing"]
	if !ok {
		return "none", nil, 0, 0, nil
	}
	return e.evaluateJevChoiceAnswer(gCfg, pkt, trackKind, keys, ans, byID)
}

func buildExcludedBriefingIDsForPacket(liveBoard []BriefingItem, maxTracks int, neverKinds map[string]bool) map[string]bool {
	excluded := make(map[string]bool)
	for _, b := range liveBoard {
		if maxTracks > 0 && len(b.Tracks) >= maxTracks {
			excluded[b.ID] = true
			continue
		}
		for _, tr := range b.Tracks {
			if neverKinds != nil && neverKinds[tr.Kind] {
				excluded[b.ID] = true
				break
			}
		}
	}
	return excluded
}

func (e *Engine) tryDeterministicBriefingMatch(
	pkt DigestPacket,
	trackKind string,
	keys []EntityKeyEntry,
	liveBoard []BriefingItem,
	neverKinds map[string]bool,
	excludedIDs map[string]bool,
	maxTracks int,
	res *CorrelationResult,
) bool {
	if e.store != nil && len(keys) > 0 {
		if brief, tr, matchedKey, err := e.store.FindLiveBriefingByEntityKeys(keys, pkt.TraceKey, excludedIDs); err == nil && brief != nil {
			if trackKind == "ci" {
				if prTr := foldCIIntoExistingPRTrack(brief, keys); prTr != nil {
					tr = prTr
				}
			}
			res.Verdict = "deterministic"
			res.TargetBriefing = brief
			res.MatchedTrack = tr
			res.LinkSource = LinkSourceDeterministic
			res.Confidence = 1.0
			res.MatchedKeys = []string{matchedKey}
			res.MergeCandidates = findMergeCandidatesForBriefing(e.store, brief.ID, liveBoard, keys, pkt.TraceKey, neverKinds)
			return true
		}
	}
	sid := e.findUniqueLiveSessionForGitHubPacket(keys, pkt.Repo)
	if sid == "" || e.store == nil {
		return false
	}
	res.RelatedSessionID = sid
	owner, err := e.store.GetSessionOwner(sid)
	if err != nil || owner == nil || owner.OwnerKind != SessionOwnerKindBriefing || excludedIDs[owner.OwnerID] {
		return false
	}
	brief, bErr := e.store.GetBriefingItem(owner.OwnerID)
	if bErr != nil || brief == nil || !isLiveBriefingState(brief.State) {
		return false
	}
	if isBriefingExcludedForPacket(e.store, *brief, keyStringSet(keys), pkt.TraceKey, neverKinds, maxTracks) {
		return false
	}
	var matchedTr *BriefingTrack
	if trackKind == "ci" {
		matchedTr = foldCIIntoExistingPRTrack(brief, keys)
	}
	res.Verdict = "deterministic"
	res.TargetBriefing = brief
	res.MatchedTrack = matchedTr
	res.LinkSource = LinkSourceDeterministic
	res.Confidence = 0.98
	res.MatchedKeys = []string{"agent:" + strings.ToLower(sid)}
	res.MergeCandidates = findMergeCandidatesForBriefing(e.store, brief.ID, liveBoard, keys, pkt.TraceKey, neverKinds)
	return true
}

func (e *Engine) resolveBriefingCorrelation(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	pkt DigestPacket,
	rawEvs []DigestRawEvent,
	busMap map[int64]events.Event,
	liveBoard []BriefingItem,
	corrRules []CorrelationRule,
	lessons []string,
) CorrelationResult {
	keys, neverKinds, ruleHits := ExtractPacketNarrowKeys(pkt, rawEvs, busMap, corrRules)
	for _, rid := range ruleHits {
		_ = e.store.RecordCorrelationRuleHit(rid, formatTimerUTC(e.nowUTC()))
	}
	trackKind := inferTrackKind(pkt, rawEvs, keys)
	canonBranch := extractBranchFromKeys(keys)
	res := CorrelationResult{
		Verdict:         "none",
		TrackKind:       trackKind,
		TrackLabel:      defaultTrackLabel(pkt, trackKind, pkt.Repo, canonBranch),
		EntityKeys:      keys,
		NeverGroupKinds: neverKinds,
		HitRuleIDs:      ruleHits,
	}

	if e.matchExactOrCITrack(pkt, trackKind, keys, liveBoard, neverKinds, &res) {
		return res
	}
	gCfg := normalizeBriefingGroupingConfig(tCfg.Grouping)
	if gCfg.Enabled != nil && !*gCfg.Enabled {
		return res
	}
	excludedIDs := buildExcludedBriefingIDsForPacket(liveBoard, gCfg.MaxTracksPerBriefing, neverKinds)
	if e.tryDeterministicBriefingMatch(pkt, trackKind, keys, liveBoard, neverKinds, excludedIDs, gCfg.MaxTracksPerBriefing, &res) {
		return res
	}
	if matched, skipJev := tryRollingDigestBriefingMatch(pkt, e.ResolveStreamProfiles(), liveBoard, &res); matched || skipJev {
		return res
	}
	if gCfg.JevEnabled == nil || *gCfg.JevEnabled {
		verdict, win, p, m, cands := e.runJevCorrelationClassifier(ctx, cfg, gCfg, pkt, trackKind, keys, liveBoard, neverKinds, lessons)
		res.Verdict = verdict
		res.TargetBriefing = win
		res.Confidence = p
		res.Margin = m
		res.CandidateBriefings = cands
		if verdict == "jev_attach" {
			res.LinkSource = LinkSourceJev
		}
	}
	return res
}

func extractBranchFromKeys(keys []EntityKeyEntry) string {
	for _, k := range keys {
		if k.Kind == "gh_branch" {
			if parts := strings.SplitN(k.Key, ":", 4); len(parts) == 4 {
				return parts[3]
			}
		}
	}
	return ""
}

func (e *Engine) matchExactOrCITrack(
	pkt DigestPacket,
	trackKind string,
	keys []EntityKeyEntry,
	liveBoard []BriefingItem,
	neverKinds map[string]bool,
	res *CorrelationResult,
) bool {
	if pkt.TraceKey != "" && e.store != nil {
		if brief, tr, err := e.store.FindLiveBriefingTrackByTraceKey(pkt.TraceKey); err == nil && brief != nil {
			res.Verdict = "exact_track"
			res.TargetBriefing = brief
			res.MatchedTrack = tr
			res.LinkSource = LinkSourceDeterministic
			res.Confidence = 1.0
			res.MatchedKeys = []string{pkt.TraceKey}
			res.MergeCandidates = findMergeCandidatesForBriefing(e.store, brief.ID, liveBoard, keys, pkt.TraceKey, neverKinds)
			return true
		}
	}
	if trackKind == "ci" && e.store != nil {
		if brief, prTrack, matched := findCIRelatedPRTrack(liveBoard, keys, e.store, pkt.TraceKey); brief != nil && prTrack != nil {
			res.Verdict = "exact_track"
			res.TargetBriefing = brief
			res.MatchedTrack = prTrack
			res.LinkSource = LinkSourceDeterministic
			res.Confidence = 1.0
			res.MatchedKeys = matched
			res.MergeCandidates = findMergeCandidatesForBriefing(e.store, brief.ID, liveBoard, keys, pkt.TraceKey, neverKinds)
			return true
		}
	}
	return false
}
