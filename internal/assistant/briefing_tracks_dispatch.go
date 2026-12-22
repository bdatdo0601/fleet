package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

func inferAgentTrackStatus(lastRaw DigestRawEvent, lastPayload map[string]any) string {
	st := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(lastPayload["new_state"]), strVal(lastPayload["state"]), strVal(lastPayload["status"]))))
	switch st {
	case "waiting_permission", "waiting_question", "waiting_process", "blocked", "needs_input":
		return TrackStatusWaiting
	case "idle", "closed", "ready", "done":
		return TrackStatusDone
	default:
		if lastRaw.EventType == "agent.waiting_dwell" {
			return TrackStatusWaiting
		}
		return TrackStatusActive
	}
}

func inferPRTrackStatus(lastRaw DigestRawEvent, severity string) string {
	switch normalizeGitHubEventType(lastRaw.EventType) {
	case "github.pr.merged", "github.pr.closed":
		return TrackStatusDone
	case "github.ci.failed":
		return TrackStatusFailed
	default:
		switch severity {
		case "error", "critical":
			return TrackStatusFailed
		default:
			return TrackStatusActive
		}
	}
}

func deriveTrackStatusAndLine(pkt DigestPacket, dec triageDecisionItem, kind string) (status, statusLine string) {
	status = strings.ToLower(strings.TrimSpace(dec.TrackStatus))
	statusLine = truncateText(strings.TrimSpace(dec.TrackStatusLine), 160)
	lastRaw, lastPayload, _ := extractEscalationRawMeta(pkt)

	if status == "" {
		switch {
		case kind == "agent":
			status = inferAgentTrackStatus(lastRaw, lastPayload)
		case kind == "pr":
			status = inferPRTrackStatus(lastRaw, pkt.Severity)
		case kind == "ci", kind == "release":
			switch {
			case pkt.Severity == "error" || pkt.Severity == "critical":
				status = TrackStatusFailed
			case strings.Contains(strings.ToLower(pkt.Title+" "+pkt.Summary), "succeeded") || strings.Contains(strings.ToLower(pkt.Title+" "+pkt.Summary), "published"):
				status = TrackStatusDone
			default:
				status = TrackStatusActive
			}
		case kind == "incident":
			switch {
			case strings.EqualFold(lastRaw.EventType, "infra.device_recovered"):
				status = TrackStatusDone
			case pkt.Severity == "error" || pkt.Severity == "critical":
				status = TrackStatusFailed
			case dec.Urgency == "action" || pkt.Severity == "warn":
				status = TrackStatusWaiting
			default:
				status = TrackStatusActive
			}
		case dec.Urgency == "action" || pkt.Severity == "warn":
			status = TrackStatusWaiting
		default:
			status = TrackStatusActive
		}
	}
	if statusLine == "" {
		statusLine = truncateText(cmp.Or(dec.LiveStatus, pkt.Title), 140)
	}
	return status, statusLine
}

func resolveTrackLinkProvenance(corr CorrelationResult, dec triageDecisionItem, target *BriefingItem) (linkSource string, confidence float64) {
	if target == nil {
		return LinkSourceDeterministic, 1.0
	}
	switch corr.Verdict {
	case "exact_track", "deterministic":
		return LinkSourceDeterministic, cmp.Or(corr.Confidence, 1.0)
	case "jev_attach":
		return LinkSourceJev, corr.Confidence
	}
	if dec.LinkDecision == "attach" || (dec.TargetBriefingID != "" && dec.TargetBriefingID == target.ID) {
		if corr.Confidence > 0 {
			return LinkSourceLLM, corr.Confidence
		}
		return LinkSourceLLM, 0.75
	}
	return LinkSourceDeterministic, 1.0
}

func extractPacketCanonicalRepoAndBranch(pkt DigestPacket, keys []EntityKeyEntry) (repo, branch string) {
	if strings.Contains(strings.ToLower(pkt.Repo), "/") {
		repo = strings.ToLower(strings.TrimSpace(pkt.Repo))
	}
	for _, k := range keys {
		switch k.Kind {
		case "gh_branch":
			parts := strings.SplitN(k.Key, ":", 4)
			if len(parts) == 4 {
				if repo == "" {
					repo = parts[2]
				}
				if branch == "" {
					branch = parts[3]
				}
			}
		case "gh_pr", "gh_issue":
			if repo == "" {
				rest := strings.TrimPrefix(strings.TrimPrefix(k.Key, "gh:pr:"), "gh:issue:")
				if r, _, ok := strings.Cut(rest, "#"); ok && strings.Contains(r, "/") {
					repo = r
				}
			}
		}
	}
	return repo, branch
}

func isGenericRSSLabel(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "rss", "rss feed", "reading", "reading & rss", "other":
		return true
	default:
		return false
	}
}

func matchExistingTrackByTrace(targetBefore *BriefingItem, trackTrace string) string {
	if targetBefore == nil {
		return ""
	}
	lowTrace := strings.ToLower(strings.TrimSpace(trackTrace))
	for _, existing := range targetBefore.Tracks {
		if strings.EqualFold(existing.TraceKey, trackTrace) {
			return existing.ID
		}
		if existing.Kind == "incident" && strings.HasPrefix(lowTrace, "device:") &&
			strings.HasSuffix(strings.ToLower(existing.TraceKey), ":"+lowTrace) {
			return existing.ID
		}
	}
	return ""
}

func matchReusableFYITrack(targetBefore *BriefingItem, trackKind, desiredLabel string) string {
	if targetBefore == nil {
		return ""
	}
	if trackKind != "rss" && targetBefore.Archetype != events.ArchetypeRollingDigest && (targetBefore.Urgency != "fyi" || (trackKind != "mail" && trackKind != "other")) {
		return ""
	}
	for _, existing := range targetBefore.Tracks {
		if existing.Kind != trackKind {
			continue
		}
		if strings.EqualFold(existing.Label, desiredLabel) || ((trackKind == "rss" || targetBefore.Archetype == events.ArchetypeRollingDigest) && isGenericRSSLabel(existing.Label) && isGenericRSSLabel(desiredLabel)) {
			return existing.ID
		}
	}
	return ""
}

func resolveTargetTrackIDAndKind(
	savedID string,
	targetBefore *BriefingItem,
	pkt DigestPacket,
	corr CorrelationResult,
	desiredLabel string,
) (trackID, trackTrace, trackKind string) {
	trackTrace = cmp.Or(pkt.TraceKey, pkt.Subject, "digest:"+pkt.ID)
	trackKind = cmp.Or(corr.TrackKind, "other")
	if corr.MatchedTrack != nil && corr.MatchedTrack.BriefingID == savedID {
		switch {
		case strings.EqualFold(corr.MatchedTrack.TraceKey, trackTrace):
			trackID = corr.MatchedTrack.ID
			trackTrace = corr.MatchedTrack.TraceKey
		case corr.MatchedTrack.Kind == "pr" && trackKind == "ci":
			trackID = corr.MatchedTrack.ID
			trackTrace = corr.MatchedTrack.TraceKey
			trackKind = "pr"
		case corr.MatchedTrack.Kind == "ci" && trackKind == "pr":
			trackID = corr.MatchedTrack.ID
		}
	}
	if trackID == "" {
		trackID = matchExistingTrackByTrace(targetBefore, trackTrace)
	}
	if trackID == "" {
		trackID = matchReusableFYITrack(targetBefore, trackKind, desiredLabel)
	}
	return trackID, trackTrace, trackKind
}

func collectPeerTrackKinds(targetBefore *BriefingItem, currentTrackID string) []string {
	if targetBefore == nil {
		return nil
	}
	var peerKinds []string
	for _, pt := range targetBefore.Tracks {
		if pt.ID != currentTrackID {
			peerKinds = appendUniqueString(peerKinds, pt.Kind)
		}
	}
	return peerKinds
}

func collectExclusionSourceKeys(entityKeys []EntityKeyEntry, savedBrief BriefingItem, targetBefore *BriefingItem) []string {
	keys := keyStringSet(entityKeys)
	appendBriefKeys := func(b BriefingItem) {
		if b.TraceKey != "" {
			keys = appendUniqueString(keys, b.TraceKey)
		}
		for _, k := range b.EntityKeys {
			keys = appendUniqueString(keys, k)
		}
		for _, tr := range b.Tracks {
			if tr.TraceKey != "" {
				keys = appendUniqueString(keys, tr.TraceKey)
			}
		}
	}
	appendBriefKeys(savedBrief)
	if targetBefore != nil {
		appendBriefKeys(*targetBefore)
	}
	return keys
}

func (e *Engine) absorbBriefingsForSync(
	untrustedSuggestOnly bool,
	savedBrief BriefingItem,
	targetBefore *BriefingItem,
	trID, trKind, repo, linkSrc, nowISO string,
	pkt DigestPacket,
	dec triageDecisionItem,
	corr CorrelationResult,
	peerKinds []string,
) BriefingItem {
	srcKeys := collectExclusionSourceKeys(corr.EntityKeys, savedBrief, targetBefore)
	for _, absorbID := range dec.AbsorbBriefingIDs {
		cleanAbsorb := strings.TrimSpace(absorbID)
		if cleanAbsorb == "" || cleanAbsorb == savedBrief.ID {
			continue
		}
		absorbBrief := e.getLiveBriefingByID(cleanAbsorb)
		if absorbBrief == nil {
			continue
		}
		if isBriefingExcludedForPacket(e.store, *absorbBrief, srcKeys, pkt.TraceKey, corr.NeverGroupKinds, 0) {
			continue
		}
		if untrustedSuggestOnly && ((!pkt.Trusted && absorbBrief.Trusted) || (!savedBrief.Trusted && absorbBrief.Trusted) || (savedBrief.Trusted && !absorbBrief.Trusted && linkSrc != LinkSourceDeterministic)) {
			continue
		}
		if linkSrc != LinkSourceDeterministic && e.hasCompetingPRKey(*absorbBrief, trKind, corr.EntityKeys) {
			continue
		}
		merged, mErr := e.store.MergeBriefings(cleanAbsorb, savedBrief.ID, linkSrc, cmp.Or(dec.Reason, "triage consolidation"))
		if mErr != nil {
			continue
		}
		savedBrief = merged
		_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
			EventKind:        "auto_attached",
			BriefingID:       savedBrief.ID,
			TargetBriefingID: cleanAbsorb,
			TrackID:          trID,
			DigestID:         pkt.ID,
			TrackKind:        trKind,
			PeerTrackKinds:   peerKinds,
			LinkSource:       linkSrc,
			JevProb:          corr.Confidence,
			JevMargin:        corr.Margin,
			MatchedKeys:      corr.MatchedKeys,
			Repo:             repo,
			ChannelID:        savedBrief.ChannelID,
			Reason:           cmp.Or(dec.Reason, "consolidated briefing"),
			CreatedAt:        nowISO,
		})
		e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "merged", "id": savedBrief.ID, "absorbed_id": cleanAbsorb, "item": savedBrief}})
	}
	return savedBrief
}

func (e *Engine) recordSuggestedLinkForSync(
	savedBrief BriefingItem,
	trID, trKind, repo, nowISO string,
	dec triageDecisionItem,
	corr CorrelationResult,
	pktID string,
) {
	if dec.LinkDecision != "suggest" || dec.SuggestBriefingID == "" || dec.SuggestBriefingID == savedBrief.ID {
		return
	}
	sug, err := e.store.CreateBriefingLinkSuggestion(BriefingLinkSuggestion{
		SourceBriefingID: savedBrief.ID,
		TargetBriefingID: dec.SuggestBriefingID,
		SourceTrackID:    trID,
		Confidence:       cmp.Or(corr.Confidence, 0.70),
		Reason:           cmp.Or(dec.SuggestReason, dec.Reason, "Related item"),
	})
	if err != nil {
		return
	}
	_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind:        "suggested",
		BriefingID:       savedBrief.ID,
		TargetBriefingID: dec.SuggestBriefingID,
		TrackID:          trID,
		DigestID:         pktID,
		TrackKind:        trKind,
		LinkSource:       cmp.Or(corr.LinkSource, LinkSourceJev),
		JevProb:          corr.Confidence,
		JevMargin:        corr.Margin,
		Repo:             repo,
		ChannelID:        savedBrief.ChannelID,
		Reason:           sug.Reason,
		CreatedAt:        nowISO,
	})
}

func (e *Engine) refreshBriefingDomainGroupAfterSync(savedBrief BriefingItem, repo string) BriefingItem {
	refreshed, err := e.store.GetBriefingItem(savedBrief.ID)
	if err != nil || refreshed == nil {
		return savedBrief
	}
	gk, gl := computePrimaryDomainGroup(refreshed.Tracks, refreshed.Category, repo, refreshed.Subject, refreshed.GroupKey, refreshed.GroupLabel)
	if gk == "" || (gk == refreshed.GroupKey && gl == refreshed.GroupLabel) {
		return *refreshed
	}
	patched, uErr := e.store.UpdateBriefingFromTriage(refreshed.ID, BriefingUpdatePatch{
		ChannelID:  refreshed.ChannelID,
		GroupKey:   gk,
		GroupLabel: gl,
	}, "", "")
	if uErr != nil {
		return *refreshed
	}
	patched.Tracks = refreshed.Tracks
	patched.SuggestedLinks = refreshed.SuggestedLinks
	patched.EntityKeys = refreshed.EntityKeys
	patched.LinkedTopics = refreshed.LinkedTopics
	return patched
}

func (e *Engine) syncBriefingTrackAndConsolidation(
	tCfg EventTriageConfig,
	savedBrief BriefingItem,
	targetBefore *BriefingItem,
	pkt DigestPacket,
	dec triageDecisionItem,
	corr CorrelationResult,
	role, nowISO string,
) BriefingItem {
	if e == nil || e.store == nil || savedBrief.ID == "" {
		return savedBrief
	}
	gCfg := normalizeBriefingGroupingConfig(tCfg.Grouping)
	untrustedSuggestOnly := gCfg.UntrustedSemanticMode == UntrustedSemanticSuggestOnly
	repo, branch := extractPacketCanonicalRepoAndBranch(pkt, corr.EntityKeys)
	trackStatus, statusLine := deriveTrackStatusAndLine(pkt, dec, corr.TrackKind)
	linkSrc, linkConf := resolveTrackLinkProvenance(corr, dec, targetBefore)
	desiredLabel := cmp.Or(strings.TrimSpace(dec.TrackLabel), corr.TrackLabel, savedBrief.Headline)
	trackID, trackTrace, trackKind := resolveTargetTrackIDAndKind(savedBrief.ID, targetBefore, pkt, corr, desiredLabel)

	tr, err := e.store.UpsertBriefingTrack(BriefingTrack{
		ID:             trackID,
		BriefingID:     savedBrief.ID,
		TraceKey:       trackTrace,
		Kind:           trackKind,
		Label:          desiredLabel,
		Status:         trackStatus,
		StatusLine:     statusLine,
		SessionID:      cmp.Or(pkt.SessionID, corr.RelatedSessionID),
		Repo:           repo,
		Branch:         branch,
		Trusted:        pkt.Trusted,
		LinkSource:     linkSrc,
		LinkConfidence: linkConf,
		ExternalLinks:  pkt.ExternalLinks,
		UpdatedAt:      nowISO,
	})
	if err == nil && tr.ID != "" {
		_ = e.store.LinkBriefingDigestWithTrack(savedBrief.ID, tr.ID, pkt.ID, role, nowISO)
		_ = e.store.UpsertBriefingKeys(savedBrief.ID, tr.ID, corr.EntityKeys)
	}

	peerKinds := collectPeerTrackKinds(targetBefore, tr.ID)
	savedBrief = e.absorbBriefingsForSync(untrustedSuggestOnly, savedBrief, targetBefore, tr.ID, tr.Kind, repo, linkSrc, nowISO, pkt, dec, corr, peerKinds)
	e.recordSuggestedLinkForSync(savedBrief, tr.ID, tr.Kind, repo, nowISO, dec, corr, pkt.ID)
	savedBrief = e.refreshBriefingDomainGroupAfterSync(savedBrief, repo)

	eventKind := "new_briefing"
	if targetBefore != nil && (corr.MatchedTrack == nil || corr.MatchedTrack.BriefingID != targetBefore.ID || len(targetBefore.Tracks) > 1) {
		eventKind = "auto_attached"
	}
	if eventKind == "auto_attached" || targetBefore == nil {
		_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
			EventKind:      eventKind,
			BriefingID:     savedBrief.ID,
			TrackID:        tr.ID,
			DigestID:       pkt.ID,
			TrackKind:      tr.Kind,
			PeerTrackKinds: peerKinds,
			LinkSource:     linkSrc,
			JevProb:        corr.Confidence,
			JevMargin:      corr.Margin,
			MatchedKeys:    corr.MatchedKeys,
			Repo:           repo,
			ChannelID:      savedBrief.ChannelID,
			Reason:         dec.Reason,
			CreatedAt:      nowISO,
		})
	}
	return savedBrief
}

func (e *Engine) publishBriefingTrackMutation(action, briefingID string, data map[string]any) {
	if e == nil {
		return
	}
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: data})
	e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": action, "briefing_id": briefingID}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": action, "id": briefingID}})
}

// MergeBriefingsAction handles user-initiated merge of sourceID into targetID and records feedback.
func (e *Engine) MergeBriefingsAction(_ context.Context, targetID, sourceID, reason string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	srcBefore, _ := e.store.GetBriefingItem(sourceID)
	dstBefore, _ := e.store.GetBriefingItem(targetID)
	merged, err := e.store.MergeBriefings(sourceID, targetID, LinkSourceUser, reason)
	if err != nil {
		return nil, err
	}
	var srcKind, repo string
	if srcBefore != nil && len(srcBefore.Tracks) > 0 {
		srcKind = srcBefore.Tracks[0].Kind
		repo = srcBefore.Tracks[0].Repo
	}
	var peerKinds []string
	if dstBefore != nil {
		peerKinds = trackKindList(dstBefore.Tracks)
	}
	_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind:        "user_merged",
		BriefingID:       merged.ID,
		TargetBriefingID: sourceID,
		TrackKind:        srcKind,
		PeerTrackKinds:   peerKinds,
		LinkSource:       LinkSourceUser,
		Repo:             repo,
		ChannelID:        merged.ChannelID,
		Reason:           cmp.Or(strings.TrimSpace(reason), "Merged by user"),
	})
	e.publishBriefingTrackMutation("merged", merged.ID, map[string]any{"action": "merged", "id": merged.ID, "absorbed_id": sourceID, "item": merged})
	return map[string]any{"ok": true, "item": merged, "merged_from": sourceID}, nil
}

// SplitBriefingTrackAction detaches one Track into its own Briefing and records negative feedback.
func (e *Engine) SplitBriefingTrackAction(_ context.Context, briefingID, trackID, reason string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	origBefore, _ := e.store.GetBriefingItem(briefingID)
	orig, detached, err := e.store.SplitBriefingTrack(briefingID, trackID, reason)
	if err != nil {
		return nil, err
	}
	var splitTr BriefingTrack
	var peerKinds []string
	if origBefore != nil {
		for _, tr := range origBefore.Tracks {
			if tr.ID == trackID {
				splitTr = tr
			} else {
				peerKinds = appendUniqueString(peerKinds, tr.Kind)
			}
		}
	}
	_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind:        "user_split",
		BriefingID:       orig.ID,
		TargetBriefingID: detached.ID,
		TrackID:          trackID,
		TrackKind:        splitTr.Kind,
		PeerTrackKinds:   peerKinds,
		LinkSource:       splitTr.LinkSource,
		JevProb:          splitTr.LinkConfidence,
		Repo:             splitTr.Repo,
		ChannelID:        orig.ChannelID,
		Reason:           cmp.Or(strings.TrimSpace(reason), fmt.Sprintf("Split track %s", splitTr.Label)),
	})
	e.publishBriefingTrackMutation("split", orig.ID, map[string]any{"action": "split", "id": orig.ID, "detached_id": detached.ID, "item": orig})
	return map[string]any{"ok": true, "original": orig, "detached": detached}, nil
}

// AcceptBriefingLinkSuggestionAction merges a suggested related Briefing into target and records positive feedback.
func (e *Engine) AcceptBriefingLinkSuggestionAction(_ context.Context, briefingID, sugID string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	sug, err := e.store.GetBriefingLinkSuggestion(sugID)
	if err != nil || sug == nil || sug.SourceBriefingID != strings.TrimSpace(briefingID) {
		return nil, newErr("suggestion not found", http.StatusNotFound)
	}
	srcBefore, _ := e.store.GetBriefingItem(sug.SourceBriefingID)
	dstBefore, _ := e.store.GetBriefingItem(sug.TargetBriefingID)
	merged, mErr := e.store.MergeBriefings(sug.SourceBriefingID, sug.TargetBriefingID, LinkSourceUser, "accepted_link_suggestion")
	if mErr != nil {
		return nil, mErr
	}
	_, _ = e.store.UpdateBriefingLinkSuggestionStatus(sug.ID, "accepted")
	var srcKind, repo string
	if srcBefore != nil && len(srcBefore.Tracks) > 0 {
		srcKind = srcBefore.Tracks[0].Kind
		repo = srcBefore.Tracks[0].Repo
	}
	var peerKinds []string
	if dstBefore != nil {
		peerKinds = trackKindList(dstBefore.Tracks)
	}
	_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind:        "user_accepted_link",
		BriefingID:       merged.ID,
		TargetBriefingID: sug.SourceBriefingID,
		TrackID:          sug.SourceTrackID,
		TrackKind:        srcKind,
		PeerTrackKinds:   peerKinds,
		LinkSource:       LinkSourceJev,
		JevProb:          sug.Confidence,
		Repo:             repo,
		ChannelID:        merged.ChannelID,
		Reason:           sug.Reason,
	})
	e.publishBriefingTrackMutation("suggestion_accepted", merged.ID, map[string]any{"action": "merged", "id": merged.ID, "item": merged})
	return map[string]any{"ok": true, "item": merged, "suggestion_id": sug.ID}, nil
}

// DismissBriefingLinkSuggestionAction dismisses a link suggestion chip and records a negative exclusion pair.
func (e *Engine) DismissBriefingLinkSuggestionAction(_ context.Context, briefingID, sugID string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	sug, err := e.store.GetBriefingLinkSuggestion(sugID)
	if err != nil || sug == nil || sug.SourceBriefingID != strings.TrimSpace(briefingID) {
		return nil, newErr("suggestion not found", http.StatusNotFound)
	}
	updated, uErr := e.store.UpdateBriefingLinkSuggestionStatus(sug.ID, "dismissed")
	if uErr != nil {
		return nil, uErr
	}
	src, _ := e.store.GetBriefingItem(sug.SourceBriefingID)
	dst, _ := e.store.GetBriefingItem(sug.TargetBriefingID)
	if src != nil && dst != nil {
		_ = e.store.RecordBriefingExclusion(src.TraceKey, dst.TraceKey, "dismissed_link_suggestion")
	}
	var srcKind, repo string
	if src != nil && len(src.Tracks) > 0 {
		srcKind = src.Tracks[0].Kind
		repo = src.Tracks[0].Repo
	}
	var peerKinds []string
	if dst != nil {
		peerKinds = trackKindList(dst.Tracks)
	}
	_ = e.store.RecordBriefingLinkEvent(BriefingLinkEvent{
		EventKind:        "user_rejected_link",
		BriefingID:       sug.SourceBriefingID,
		TargetBriefingID: sug.TargetBriefingID,
		TrackID:          sug.SourceTrackID,
		TrackKind:        srcKind,
		PeerTrackKinds:   peerKinds,
		LinkSource:       LinkSourceJev,
		JevProb:          sug.Confidence,
		Repo:             repo,
		Reason:           sug.Reason,
	})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "suggestion_dismissed", "id": sug.SourceBriefingID}})
	return map[string]any{"ok": true, "suggestion": updated}, nil
}
