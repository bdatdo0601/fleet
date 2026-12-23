package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// Supported composable briefing block kinds.
const (
	BlockKindStatusStrip  = "status_strip"
	BlockKindSchedule     = "schedule"
	BlockKindEntityList   = "entity_list"
	BlockKindMetrics      = "metrics"
	BlockKindConversation = "conversation"
	BlockKindVaultNotes   = "vault_notes"
	BlockKindChecklist    = "checklist"
	BlockKindKeyValues    = "key_values"
	BlockKindCallout      = "callout"

	maxBriefingBlocks = 12
)

var validBlockKinds = map[string]bool{
	BlockKindStatusStrip:  true,
	BlockKindSchedule:     true,
	BlockKindEntityList:   true,
	BlockKindMetrics:      true,
	BlockKindConversation: true,
	BlockKindVaultNotes:   true,
	BlockKindChecklist:    true,
	BlockKindKeyValues:    true,
	BlockKindCallout:      true,
}

var validBlockTones = map[string]bool{
	"neutral": true,
	"info":    true,
	"ok":      true,
	"warn":    true,
	"danger":  true,
}

// BriefingBlock is one composable, domain-agnostic UI primitive inside BriefingItem.CardBlocks.
type BriefingBlock struct {
	Kind  string         `json:"kind"`
	Title string         `json:"title,omitempty"`
	Tone  string         `json:"tone,omitempty"`
	Data  map[string]any `json:"data"`
}

// NormalizeAttentionKind maps any raw attention kind string to a canonical value (or empty if unrecognized).
func NormalizeAttentionKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AttentionNeedsYou, "action", "needs_input":
		return AttentionNeedsYou
	case AttentionUpcoming, "scheduled", "meeting":
		return AttentionUpcoming
	case AttentionInProgress, "working", "active":
		return AttentionInProgress
	case AttentionWaitingOther, "waiting", "waiting_on_other":
		return AttentionWaitingOther
	case AttentionFYI:
		return AttentionFYI
	case AttentionLow:
		return AttentionLow
	default:
		return ""
	}
}

// NormalizeBlockTone returns a valid semantic tone or empty string.
func NormalizeBlockTone(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if validBlockTones[clean] {
		return clean
	}
	return ""
}

// DeriveAttentionKind computes a deterministic attention_kind from legacy BriefingItem fields when missing.
func DeriveAttentionKind(item BriefingItem) string {
	if ak := NormalizeAttentionKind(item.AttentionKind); ak != "" {
		return ak
	}
	st := strings.ToLower(strings.TrimSpace(item.State))
	urg := strings.ToLower(strings.TrimSpace(item.Urgency))
	cat := strings.ToLower(strings.TrimSpace(item.Category))
	ck := strings.ToLower(strings.TrimSpace(item.CardKind))
	switch {
	case st == BriefingStateNeedsInput:
		return AttentionNeedsYou
	case urg == "low":
		return AttentionLow
	case urg == "action":
		return AttentionNeedsYou
	case st == BriefingStateWatching && strings.Contains(strings.ToLower(item.LiveStatus), "replied"):
		return AttentionWaitingOther
	case cat == "calendar" || ck == "meeting":
		return AttentionUpcoming
	case cat == "agent" || ck == "agent_work":
		return AttentionInProgress
	case item.PriorityScore > 0 && item.PriorityScore < 30:
		return AttentionLow
	default:
		return AttentionFYI
	}
}

// DeriveCardKind computes an open card_kind string from category/archetype when unset.
func DeriveCardKind(category, archetype, rollingKey string) string {
	cat := strings.ToLower(strings.TrimSpace(category))
	rk := strings.ToLower(strings.TrimSpace(rollingKey))
	switch {
	case strings.HasPrefix(rk, "pr_batch:"):
		return "pr_rollup"
	case cat == "calendar":
		return "meeting"
	case cat == "agent":
		return "agent_work"
	case cat == "signal" || cat == "slack" || cat == "imessage" || cat == "discord" || cat == "mail":
		return "message_thread"
	case cat == "github":
		return "pr_rollup"
	case archetype == "rolling_digest" || cat == "rss":
		return "digest_bundle"
	default:
		return cmp.Or(cat, "generic")
	}
}

// SanitizeBriefingBlocks validates block kinds, tones, bounds sizes, and drops malformed blocks.
func SanitizeBriefingBlocks(blocks []BriefingBlock) []BriefingBlock {
	if len(blocks) == 0 {
		return nil
	}
	out := make([]BriefingBlock, 0, min(len(blocks), maxBriefingBlocks))
	for _, b := range blocks {
		kind := strings.ToLower(strings.TrimSpace(b.Kind))
		if !validBlockKinds[kind] || len(b.Data) == 0 {
			continue
		}
		cleanData := maps.Clone(b.Data)
		if kind == BlockKindEntityList || kind == BlockKindMetrics || kind == BlockKindChecklist || kind == BlockKindKeyValues {
			if arr, ok := cleanData["items"].([]any); ok && len(arr) > 20 {
				cleanData["items"] = arr[:20]
			}
		}
		if kind == BlockKindVaultNotes {
			if arr, ok := cleanData["notes"].([]any); ok && len(arr) > 6 {
				cleanData["notes"] = arr[:6]
			}
		}
		out = append(out, BriefingBlock{
			Kind:  kind,
			Title: truncateText(strings.TrimSpace(b.Title), 80),
			Tone:  NormalizeBlockTone(b.Tone),
			Data:  cleanData,
		})
		if len(out) >= maxBriefingBlocks {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// UpsertBriefingBlock replaces an existing block matching kind (and title when entity_list/metrics) or appends it.
func UpsertBriefingBlock(existing []BriefingBlock, next BriefingBlock) []BriefingBlock {
	cleanList := SanitizeBriefingBlocks([]BriefingBlock{next})
	if len(cleanList) == 0 {
		return existing
	}
	clean := cleanList[0]
	out := slices.Clone(existing)
	for i := range out {
		if out[i].Kind == clean.Kind && (clean.Kind != BlockKindEntityList || strings.EqualFold(out[i].Title, clean.Title)) {
			out[i] = clean
			return SanitizeBriefingBlocks(out)
		}
	}
	out = append(out, clean)
	return SanitizeBriefingBlocks(out)
}

// MergeBriefingBlocks merges incoming blocks into existing blocks by kind while preserving vault_notes when incoming omits them.
func MergeBriefingBlocks(existing, incoming []BriefingBlock, replaceAll bool) []BriefingBlock {
	if replaceAll {
		san := SanitizeBriefingBlocks(incoming)
		// Preserve deterministic vault_notes if the caller did not explicitly supply vault_notes.
		hasVaultNotes := slices.ContainsFunc(san, func(b BriefingBlock) bool { return b.Kind == BlockKindVaultNotes })
		if !hasVaultNotes {
			for _, old := range existing {
				if old.Kind == BlockKindVaultNotes {
					san = append(san, old)
					break
				}
			}
		}
		return SanitizeBriefingBlocks(san)
	}
	out := slices.Clone(existing)
	for _, nb := range incoming {
		out = UpsertBriefingBlock(out, nb)
	}
	return out
}

func briefingHasPinnedField(pinned []string, field string) bool {
	target := strings.ToLower(strings.TrimSpace(field))
	for _, f := range pinned {
		if strings.ToLower(strings.TrimSpace(f)) == target {
			return true
		}
	}
	return false
}

func addPinnedField(pinned []string, field string) []string {
	clean := strings.ToLower(strings.TrimSpace(field))
	if clean == "" || briefingHasPinnedField(pinned, clean) {
		return pinned
	}
	return append(slices.Clone(pinned), clean)
}

func unmarshalCardBlocksJSON(raw string) []BriefingBlock {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	var out []BriefingBlock
	if json.Unmarshal([]byte(trimmed), &out) != nil {
		return nil
	}
	return SanitizeBriefingBlocks(out)
}

func unmarshalUISurfaceJSON(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	var out map[string]any
	if json.Unmarshal([]byte(trimmed), &out) != nil || len(out) == 0 {
		return nil
	}
	return out
}

func marshalUISurfaceJSON(surface map[string]any) string {
	if len(surface) == 0 {
		return ""
	}
	b, err := json.Marshal(surface)
	if err != nil {
		return ""
	}
	return string(b)
}

func applyBriefingIdentityPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	overrideWS := patch.ForcePinnedOverride || !briefingHasPinnedField(cur.PinnedFields, "workstream")
	if overrideWS && strings.TrimSpace(patch.WorkstreamKey) != "" {
		cur.WorkstreamKey = normalizeWorkstreamKey(patch.WorkstreamKey)
		if strings.TrimSpace(patch.WorkstreamLabel) != "" {
			cur.WorkstreamLabel = truncateText(strings.TrimSpace(patch.WorkstreamLabel), 80)
		}
	}
	overrideGoal := patch.ForcePinnedOverride || (cur.GoalTitle == "" && !briefingHasPinnedField(cur.PinnedFields, "goal_title"))
	if overrideGoal && strings.TrimSpace(patch.GoalTitle) != "" {
		cur.GoalTitle = truncateText(strings.TrimSpace(patch.GoalTitle), 120)
	}
	if cur.GoalTitle != "" && !patch.ForcePinnedOverride {
		if briefingHasPinnedField(cur.PinnedFields, "goal_title") || cur.CardKind == "agent_work" {
			cur.Headline = cur.GoalTitle
		}
	}
}

func applyBriefingV9Patch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if ck := strings.ToLower(strings.TrimSpace(patch.CardKind)); ck != "" {
		cur.CardKind = truncateText(ck, 48)
	}
	if ak := NormalizeAttentionKind(patch.AttentionKind); ak != "" {
		cur.AttentionKind = ak
	}
	applyBriefingIdentityPatch(cur, patch)
	if strings.TrimSpace(patch.DueAt) != "" {
		cur.DueAt = truncateText(strings.TrimSpace(patch.DueAt), 64)
	}
	if len(patch.CardBlocks) > 0 || patch.ReplaceCardBlocks {
		cur.CardBlocks = MergeBriefingBlocks(cur.CardBlocks, patch.CardBlocks, patch.ReplaceCardBlocks)
	}
	overrideSurface := patch.ForcePinnedOverride || !briefingHasPinnedField(cur.PinnedFields, "ui_surface")
	if overrideSurface && len(patch.UISurface) > 0 {
		cur.UISurface = patch.UISurface
		cur.UISurfaceRev = patch.UISurfaceRev
	}
	for _, pf := range patch.PinFields {
		cur.PinnedFields = addPinnedField(cur.PinnedFields, pf)
	}
	if cur.CardKind == "" {
		cur.CardKind = DeriveCardKind(cur.Category, cur.Archetype, cur.RollingKey)
	}
	if cur.AttentionKind == "" {
		cur.AttentionKind = DeriveAttentionKind(*cur)
	}
}

// AcknowledgeBriefingItem marks a BriefingItem caught up without closing linked topics or penalizing ranking.
func (s *Store) AcknowledgeBriefingItem(id, reason, nowISO string) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, acknowledged_at = ?, resolved_by = 'user_ack', resolution_reason = ?, resolved_at = ?, snoozed_until = '', updated_at = ?
		 WHERE id = ?`,
		BriefingStateAcknowledged, ts, truncateText(cmp.Or(strings.TrimSpace(reason), "Caught up"), 240), ts, ts, cleanID,
	)
	if err != nil {
		return BriefingItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	return scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
}

// ReopenBriefingItem restores an acknowledged or recently cleared BriefingItem back to active state.
func (s *Store) ReopenBriefingItem(id, nowISO string) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, acknowledged_at = '', resolved_by = '', resolution_reason = '', resolved_at = '', snoozed_until = '', updated_at = ?
		 WHERE id = ?`,
		BriefingStateActive, ts, cleanID,
	)
	if err != nil {
		return BriefingItem{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	return scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
}

// SetBriefingUISurface persists a compiled cached A2UI v0.9 surface onto a BriefingItem.
func (s *Store) SetBriefingUISurface(id string, surface map[string]any, rev string, pin bool) (BriefingItem, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := scanBriefingItem(s.db.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, err
	}
	cur.UISurface = surface
	cur.UISurfaceRev = rev
	if pin {
		cur.PinnedFields = addPinnedField(cur.PinnedFields, "ui_surface")
	}
	cur.UpdatedAt = registry.NowISO()
	if _, err := s.db.Exec(
		`UPDATE assistant_briefing_items SET ui_surface_json = ?, ui_surface_rev = ?, pinned_fields_json = ?, updated_at = ? WHERE id = ?`,
		marshalUISurfaceJSON(cur.UISurface), cur.UISurfaceRev, marshalDigestJSON(cur.PinnedFields, "[]"), cur.UpdatedAt, cleanID,
	); err != nil {
		return BriefingItem{}, err
	}
	return cur, nil
}

func mergeOpenLoops(existing, added []PacketOpenLoop) []PacketOpenLoop {
	if len(added) == 0 {
		return dedupeOpenLoops(existing)
	}
	combined := make([]PacketOpenLoop, 0, len(existing)+len(added))
	combined = append(combined, existing...)
	combined = append(combined, added...)
	return dedupeOpenLoops(combined)
}

func applyBriefingTextAndPriorityPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if patch.ChannelID != "" {
		cur.ChannelID = normalizeDigestChannel(patch.ChannelID)
	}
	if arch := events.NormalizeArchetype(patch.Archetype); arch != "" {
		cur.Archetype = arch
	}
	if rk := strings.ToLower(strings.TrimSpace(patch.RollingKey)); rk != "" {
		cur.RollingKey = rk
	}
	if patch.Urgency != "" {
		switch strings.ToLower(strings.TrimSpace(patch.Urgency)) {
		case "action":
			cur.Urgency = "action"
		case "low":
			cur.Urgency = "low"
		default:
			cur.Urgency = "fyi"
		}
	}
	if patch.State != "" {
		cur.State = strings.ToLower(strings.TrimSpace(patch.State))
	}
	if patch.PriorityScore > 0 {
		cur.PriorityScore = patch.PriorityScore
	}
	if patch.PriorityReason != "" {
		cur.PriorityReason = polishBriefingPriorityReason(patch.PriorityReason)
	}
	if patch.Headline != "" {
		cur.Headline = polishBriefingHeadline(patch.Headline)
	}
	if patch.Summary != "" {
		cur.Summary = polishBriefingSummary(patch.Summary, cur.Headline)
	}
	if patch.LiveStatus != "" {
		cur.LiveStatus = polishBriefingLiveStatus(patch.LiveStatus)
	}
	if patch.SuggestedAction != "" {
		cur.SuggestedAction = polishBriefingSuggestedAction(patch.SuggestedAction)
	}
	if patch.Severity != "" {
		cur.Severity = higherSeverity(cur.Severity, patch.Severity)
	}
	if patch.GroupKey != "" {
		cur.GroupKey = patch.GroupKey
	}
	if patch.GroupLabel != "" {
		cur.GroupLabel = patch.GroupLabel
	}
}

func applyBriefingRollingContextPatch(cur *BriefingItem, patch BriefingUpdatePatch) {
	if patch.ReplaceFacts {
		cur.Facts = append([]string(nil), patch.Facts...)
	} else if len(patch.Facts) > 0 {
		for _, f := range patch.Facts {
			cur.Facts = appendUniqueBriefingFact(cur.Facts, f)
		}
		if len(cur.Facts) > 12 {
			cur.Facts = cur.Facts[len(cur.Facts)-12:]
		}
	}
	if patch.ReplaceLoops {
		cur.OpenLoops = dedupeOpenLoops(patch.OpenLoops)
	} else if len(patch.OpenLoops) > 0 {
		cur.OpenLoops = mergeOpenLoops(cur.OpenLoops, patch.OpenLoops)
	}
	switch {
	case patch.WatchCondition != "":
		cur.WatchCondition = polishBriefingWatchCondition(patch.WatchCondition)
	case cur.State != BriefingStateWatching:
		cur.WatchCondition = ""
	case cur.WatchCondition != "":
		cur.WatchCondition = polishBriefingWatchCondition(cur.WatchCondition)
	}
	applyBriefingWorkerAndActionPatch(cur, patch)
	applyBriefingV9Patch(cur, patch)
	if patch.NextCheckAt != "" {
		cur.NextCheckAt = patch.NextCheckAt
	}
	if patch.WatchMaxChecks > 0 {
		cur.WatchMaxChecks = patch.WatchMaxChecks
	}
	if patch.ExpiresAt != "" {
		cur.ExpiresAt = patch.ExpiresAt
	}
	if len(patch.ExternalLinks) > 0 {
		cur.ExternalLinks = dedupeBriefingExternalLinks(append(cur.ExternalLinks, patch.ExternalLinks...), maxDigestExternalLinks)
	}
	if len(patch.Bindings) > 0 {
		cur.Bindings = mergeDigestBindings(cur.Bindings, patch.Bindings)
	}
	if patch.Trusted != nil && !*patch.Trusted {
		cur.Trusted = false
	}
	if len(patch.UntrustedEvents) > 0 {
		cur.UntrustedEvents = NormalizeUntrustedEventRefs(append(cur.UntrustedEvents, patch.UntrustedEvents...))
	}
}
