package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

func (s *Store) mergeBriefingsTx(sourceID, targetID, actor, reason string) (BriefingItem, error) {
	nowISO := registry.NowISO()
	cleanActor := cmp.Or(strings.TrimSpace(actor), LinkSourceUser)

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	src, err := scanBriefingItem(tx.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, sourceID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, newErr(fmt.Sprintf("source briefing %q not found", sourceID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, err
	}
	dst, err := scanBriefingItem(tx.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, targetID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, newErr(fmt.Sprintf("target briefing %q not found", targetID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, err
	}
	if !isLiveBriefingState(dst.State) {
		return BriefingItem{}, newErr(fmt.Sprintf("target briefing %q is %s; cannot merge", dst.ID, dst.State), http.StatusConflict)
	}

	if err := reparentBriefingTracksTx(tx, src.ID, dst.ID, cleanActor, nowISO); err != nil {
		return BriefingItem{}, err
	}
	if err := reparentMergedTablesTx(tx, src.ID, dst.ID, nowISO); err != nil {
		return BriefingItem{}, err
	}
	mergeIntoDstFields(&dst, src, nowISO)

	if tracks, tErr := queryTracksTx(tx, dst.ID); tErr == nil && len(tracks) > 0 {
		gk, gl := computePrimaryDomainGroup(tracks, dst.Category, "", dst.Subject, dst.GroupKey, dst.GroupLabel)
		dst.GroupKey = cmp.Or(gk, dst.GroupKey)
		dst.GroupLabel = cmp.Or(gl, dst.GroupLabel)
	}
	if err := saveMergedAndTombstoneTx(tx, dst, src.ID, cleanActor, reason, nowISO); err != nil {
		return BriefingItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return BriefingItem{}, err
	}
	return dst, nil
}

func reparentMergedTablesTx(tx *sql.Tx, srcID, dstID, nowISO string) error {
	for _, stmt := range []string{
		`INSERT OR IGNORE INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at, track_id)
		 SELECT ?, digest_id, role, linked_at, track_id FROM assistant_briefing_digests WHERE briefing_id = ?`,
		`DELETE FROM assistant_briefing_digests WHERE briefing_id = ?`,
		`INSERT OR IGNORE INTO assistant_briefing_topics(briefing_id, topic_id, created_at)
		 SELECT ?, topic_id, created_at FROM assistant_briefing_topics WHERE briefing_id = ?`,
		`DELETE FROM assistant_briefing_topics WHERE briefing_id = ?`,
		`INSERT OR IGNORE INTO assistant_briefing_keys(briefing_id, track_id, entity_key, kind, source, created_at, updated_at)
		 SELECT ?, track_id, entity_key, kind, source, created_at, updated_at FROM assistant_briefing_keys WHERE briefing_id = ?`,
		`DELETE FROM assistant_briefing_keys WHERE briefing_id = ?`,
	} {
		var execErr error
		if strings.HasPrefix(stmt, "INSERT") {
			_, execErr = tx.Exec(stmt, dstID, srcID)
		} else {
			_, execErr = tx.Exec(stmt, srcID)
		}
		if execErr != nil {
			return execErr
		}
	}
	_, err := tx.Exec(
		`UPDATE assistant_session_owners SET owner_id = ?, updated_at = ? WHERE owner_kind = ? AND owner_id = ?`,
		dstID, nowISO, SessionOwnerKindBriefing, srcID,
	)
	return err
}

func mergeIntoDstFields(dst *BriefingItem, src BriefingItem, nowISO string) {
	dst.Trusted = dst.Trusted && src.Trusted
	dst.Severity = higherSeverity(dst.Severity, src.Severity)
	dst.PriorityScore = max(dst.PriorityScore, src.PriorityScore)
	if src.Urgency == "action" {
		dst.Urgency = "action"
	}
	if src.State == BriefingStateNeedsInput && dst.State != BriefingStateInvestigating {
		dst.State = BriefingStateNeedsInput
	}
	for _, f := range src.Facts {
		dst.Facts = appendUniqueString(dst.Facts, f)
	}
	if len(dst.Facts) > 12 {
		dst.Facts = dst.Facts[len(dst.Facts)-12:]
	}
	dst.OpenLoops = mergeOpenLoops(dst.OpenLoops, src.OpenLoops)
	dst.ExternalLinks = events.MergeLinks(maxDigestExternalLinks, append(dst.ExternalLinks, src.ExternalLinks...))
	dst.Bindings = mergeDigestBindings(dst.Bindings, src.Bindings)
	dst.UntrustedEvents = NormalizeUntrustedEventRefs(append(dst.UntrustedEvents, src.UntrustedEvents...))
	dst.UpdatedAt = nowISO
}

func saveMergedAndTombstoneTx(tx *sql.Tx, dst BriefingItem, srcID, actor, reason, nowISO string) error {
	if _, err := tx.Exec(
		`UPDATE assistant_briefing_items
		 SET severity = ?, trusted = ?, urgency = ?, priority_score = ?, state = ?,
		     group_key = ?, group_label = ?, facts_json = ?, open_loops_json = ?,
		     external_links_json = ?, bindings_json = ?, untrusted_events_json = ?, updated_at = ?
		 WHERE id = ?`,
		dst.Severity, boolToSQLInt(dst.Trusted), dst.Urgency, dst.PriorityScore, dst.State,
		dst.GroupKey, dst.GroupLabel, marshalDigestJSON(dst.Facts, "[]"), marshalDigestJSON(dst.OpenLoops, "[]"),
		marshalExternalLinksJSON(dst.ExternalLinks), marshalDigestJSON(dst.Bindings, "[]"),
		marshalUntrustedEventsJSON(dst.UntrustedEvents), dst.UpdatedAt, dst.ID,
	); err != nil {
		return err
	}
	resReason := "merged_into:" + dst.ID
	if strings.TrimSpace(reason) != "" {
		resReason = truncateText(resReason+" ("+strings.TrimSpace(reason)+")", 240)
	}
	if _, err := tx.Exec(
		`UPDATE assistant_briefing_items
		 SET state = ?, resolved_by = ?, resolution_reason = ?, resolved_at = ?, next_check_at = '', updated_at = ?
		 WHERE id = ?`,
		BriefingStateResolved, actor, resReason, nowISO, nowISO, srcID,
	); err != nil {
		return err
	}
	_, _ = tx.Exec(
		`UPDATE assistant_briefing_link_suggestions
		 SET status = 'resolved', updated_at = ?
		 WHERE status = 'pending' AND ((source_briefing_id = ? AND target_briefing_id = ?) OR (source_briefing_id = ? AND target_briefing_id = ?))`,
		nowISO, srcID, dst.ID, dst.ID, srcID,
	)
	return nil
}

// MergeBriefings atomically folds sourceID into targetID inside one transaction.
func (s *Store) MergeBriefings(sourceID, targetID, actor, reason string) (BriefingItem, error) {
	cleanSrc := strings.TrimSpace(sourceID)
	cleanDst := strings.TrimSpace(targetID)
	if s == nil || s.db == nil {
		return BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanSrc == "" || cleanDst == "" || cleanSrc == cleanDst {
		return BriefingItem{}, newErr("distinct source and target briefing IDs are required", http.StatusBadRequest)
	}
	dst, err := s.mergeBriefingsTx(cleanSrc, cleanDst, actor, reason)
	if err != nil {
		return BriefingItem{}, err
	}
	if hydrated, gErr := s.GetBriefingItem(dst.ID); gErr == nil && hydrated != nil {
		return *hydrated, nil
	}
	return dst, nil
}

func queryTracksTx(tx *sql.Tx, briefingID string) ([]BriefingTrack, error) {
	rows, err := tx.Query(`SELECT `+briefingTrackSelectCols+` FROM assistant_briefing_tracks WHERE briefing_id = ? ORDER BY created_at ASC, id ASC`, briefingID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BriefingTrack
	for rows.Next() {
		tr, sErr := scanBriefingTrack(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

func reparentBriefingTracksTx(tx *sql.Tx, srcID, dstID, actor, nowISO string) error {
	srcTracks, err := queryTracksTx(tx, srcID)
	if err != nil {
		return err
	}
	dstTracks, err := queryTracksTx(tx, dstID)
	if err != nil {
		return err
	}
	dstByTrace := make(map[string]BriefingTrack, len(dstTracks))
	for _, dt := range dstTracks {
		if dt.TraceKey != "" {
			dstByTrace[strings.ToLower(dt.TraceKey)] = dt
		}
	}
	for _, st := range srcTracks {
		if existing, ok := dstByTrace[strings.ToLower(st.TraceKey)]; ok && st.TraceKey != "" {
			mergedLinks := events.MergeLinks(maxDigestExternalLinks, append(existing.ExternalLinks, st.ExternalLinks...))
			_, err := tx.Exec(
				`UPDATE assistant_briefing_tracks
				 SET status = ?, status_line = ?, session_id = ?, repo = ?, branch = ?,
				     trusted = ?, external_links_json = ?, updated_at = ?
				 WHERE id = ?`,
				cmp.Or(st.Status, existing.Status), cmp.Or(st.StatusLine, existing.StatusLine),
				cmp.Or(existing.SessionID, st.SessionID), cmp.Or(existing.Repo, st.Repo), cmp.Or(existing.Branch, st.Branch),
				boolToSQLInt(existing.Trusted && st.Trusted), marshalExternalLinksJSON(mergedLinks), nowISO, existing.ID,
			)
			if err != nil {
				return err
			}
			_, _ = tx.Exec(`UPDATE assistant_briefing_digests SET track_id = ? WHERE track_id = ?`, existing.ID, st.ID)
			_, _ = tx.Exec(`UPDATE assistant_briefing_keys SET track_id = ? WHERE track_id = ?`, existing.ID, st.ID)
			_, _ = tx.Exec(`DELETE FROM assistant_briefing_tracks WHERE id = ?`, st.ID)
			continue
		}
		linkSrc := st.LinkSource
		if actor == LinkSourceUser {
			linkSrc = LinkSourceUser
		}
		if _, err := tx.Exec(
			`UPDATE assistant_briefing_tracks SET briefing_id = ?, link_source = ?, updated_at = ? WHERE id = ?`,
			dstID, linkSrc, nowISO, st.ID,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) splitBriefingTrackTx(briefingID, trackID, reason string) (BriefingItem, BriefingItem, error) {
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	orig, err := scanBriefingItem(tx.QueryRow(`SELECT `+briefingItemSelectCols+` FROM assistant_briefing_items WHERE id = ?`, briefingID))
	if errors.Is(err, sql.ErrNoRows) {
		return BriefingItem{}, BriefingItem{}, newErr(fmt.Sprintf("briefing %q not found", briefingID), http.StatusNotFound)
	}
	if err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	tracks, err := queryTracksTx(tx, orig.ID)
	if err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	if len(tracks) < 2 {
		return BriefingItem{}, BriefingItem{}, newErr("cannot split a briefing with fewer than 2 tracks", http.StatusBadRequest)
	}
	var splitTr *BriefingTrack
	var remaining []BriefingTrack
	for i := range tracks {
		if tracks[i].ID == trackID {
			cp := tracks[i]
			splitTr = &cp
		} else {
			remaining = append(remaining, tracks[i])
		}
	}
	if splitTr == nil {
		return BriefingItem{}, BriefingItem{}, newErr(fmt.Sprintf("track %q not found on briefing %q", trackID, briefingID), http.StatusNotFound)
	}

	det, err := insertDetachedSplitBriefingTx(tx, orig, *splitTr, nowISO)
	if err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	if err := reparentSplitTrackTx(tx, orig.ID, det.ID, *splitTr, nowISO); err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	if err := finalizeOrigAfterSplitTx(tx, &orig, *splitTr, remaining, reason, nowISO); err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	return orig, det, nil
}

func insertDetachedSplitBriefingTx(tx *sql.Tx, orig BriefingItem, splitTr BriefingTrack, nowISO string) (BriefingItem, error) {
	detCat := trackKindToCategory(splitTr.Kind, orig.Category)
	gk, gl := computePrimaryDomainGroup([]BriefingTrack{splitTr}, detCat, splitTr.Repo, splitTr.TraceKey, "", "")
	detState := BriefingStateActive
	detUrg := orig.Urgency
	switch splitTr.Status {
	case TrackStatusWaiting, TrackStatusBlocked:
		detState = BriefingStateNeedsInput
		detUrg = "action"
	case TrackStatusFailed:
		detUrg = "action"
	}
	det := BriefingItem{
		ID:             "br-" + uuid.NewString()[:8],
		ChannelID:      orig.ChannelID,
		TraceKey:       splitTr.TraceKey,
		Category:       detCat,
		Subject:        splitTr.TraceKey,
		Severity:       orig.Severity,
		Trusted:        splitTr.Trusted,
		GroupKey:       cmp.Or(gk, detCat),
		GroupLabel:     cmp.Or(gl, detCat),
		State:          detState,
		Urgency:        cmp.Or(detUrg, "fyi"),
		PriorityScore:  orig.PriorityScore,
		Headline:       truncateText(cmp.Or(splitTr.Label, splitTr.TraceKey, orig.Headline), 200),
		Summary:        cmp.Or(splitTr.StatusLine, orig.Summary),
		LiveStatus:     splitTr.StatusLine,
		ExternalLinks:  splitTr.ExternalLinks,
		WatchMaxChecks: orig.WatchMaxChecks,
		CreatedAt:      nowISO,
		UpdatedAt:      nowISO,
	}
	if _, err := tx.Exec(
		`INSERT INTO assistant_briefing_items(
			id, channel_id, trace_key, category, subject, severity, trusted,
			group_key, group_label, state, urgency, priority_score, priority_reason,
			headline, summary, live_status, suggested_action, facts_json, open_loops_json,
			external_links_json, bindings_json, untrusted_events_json, watch_condition,
			next_check_at, check_count, watch_max_checks, snoozed_until, expires_at,
			expiry_reason, resolved_by, resolution_reason, resolved_at, briefing_message_id,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, '', '[]', '[]', ?, '[]', '[]', '', '', 0, ?, '', ?, '', '', '', '', 0, ?, ?)`,
		det.ID, det.ChannelID, det.TraceKey, det.Category, det.Subject, det.Severity, boolToSQLInt(det.Trusted),
		det.GroupKey, det.GroupLabel, det.State, det.Urgency, det.PriorityScore,
		det.Headline, det.Summary, det.LiveStatus,
		marshalExternalLinksJSON(det.ExternalLinks), det.WatchMaxChecks, orig.ExpiresAt,
		det.CreatedAt, det.UpdatedAt,
	); err != nil {
		return BriefingItem{}, err
	}
	return det, nil
}

func reparentSplitTrackTx(tx *sql.Tx, origID, detID string, splitTr BriefingTrack, nowISO string) error {
	if _, err := tx.Exec(
		`UPDATE assistant_briefing_tracks SET briefing_id = ?, link_source = ?, link_confidence = 1.0, updated_at = ? WHERE id = ?`,
		detID, LinkSourceUser, nowISO, splitTr.ID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_briefing_digests SET briefing_id = ? WHERE briefing_id = ? AND track_id = ?`,
		detID, origID, splitTr.ID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_briefing_keys SET briefing_id = ?, updated_at = ? WHERE briefing_id = ? AND track_id = ?`,
		detID, nowISO, origID, splitTr.ID,
	); err != nil {
		return err
	}
	if splitTr.SessionID != "" {
		_, _ = tx.Exec(
			`UPDATE assistant_session_owners SET owner_id = ?, updated_at = ? WHERE session_id = ? AND owner_kind = ? AND owner_id = ?`,
			detID, nowISO, splitTr.SessionID, SessionOwnerKindBriefing, origID,
		)
	}
	return nil
}

func finalizeOrigAfterSplitTx(tx *sql.Tx, orig *BriefingItem, splitTr BriefingTrack, remaining []BriefingTrack, reason, nowISO string) error {
	origTrusted := true
	var origLinks []events.EventLink
	for _, rt := range remaining {
		origTrusted = origTrusted && rt.Trusted
		origLinks = append(origLinks, rt.ExternalLinks...)
		if splitTr.TraceKey != "" && rt.TraceKey != "" {
			a, b := canonicalExclusionPair(splitTr.TraceKey, rt.TraceKey)
			if a != "" && b != "" && a != b {
				_, _ = tx.Exec(
					`INSERT OR REPLACE INTO assistant_briefing_exclusions(key_a, key_b, reason, created_at) VALUES (?, ?, ?, ?)`,
					a, b, cmp.Or(strings.TrimSpace(reason), "user_split"), nowISO,
				)
			}
		}
	}
	orig.Trusted = origTrusted
	orig.ExternalLinks = events.MergeLinks(maxDigestExternalLinks, origLinks)
	ogk, ogl := computePrimaryDomainGroup(remaining, orig.Category, "", orig.Subject, orig.GroupKey, orig.GroupLabel)
	orig.GroupKey = cmp.Or(ogk, orig.GroupKey)
	orig.GroupLabel = cmp.Or(ogl, orig.GroupLabel)
	orig.UpdatedAt = nowISO

	_, err := tx.Exec(
		`UPDATE assistant_briefing_items SET trusted = ?, external_links_json = ?, group_key = ?, group_label = ?, updated_at = ? WHERE id = ?`,
		boolToSQLInt(orig.Trusted), marshalExternalLinksJSON(orig.ExternalLinks), orig.GroupKey, orig.GroupLabel, orig.UpdatedAt, orig.ID,
	)
	return err
}

// SplitBriefingTrack detaches trackID into a new standalone BriefingItem and records negative exclusions.
func (s *Store) SplitBriefingTrack(briefingID, trackID, reason string) (original BriefingItem, detached BriefingItem, err error) {
	cleanBID := strings.TrimSpace(briefingID)
	cleanTID := strings.TrimSpace(trackID)
	if s == nil || s.db == nil {
		return BriefingItem{}, BriefingItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanBID == "" || cleanTID == "" {
		return BriefingItem{}, BriefingItem{}, newErr("briefing_id and track_id are required", http.StatusBadRequest)
	}
	orig, det, err := s.splitBriefingTrackTx(cleanBID, cleanTID, reason)
	if err != nil {
		return BriefingItem{}, BriefingItem{}, err
	}
	if hOrig, gErr := s.GetBriefingItem(orig.ID); gErr == nil && hOrig != nil {
		orig = *hOrig
	}
	if hDet, gErr := s.GetBriefingItem(det.ID); gErr == nil && hDet != nil {
		det = *hDet
	}
	return orig, det, nil
}

func trackKindToCategory(kind, fallback string) string {
	switch kind {
	case "pr", "ci", "release":
		return "github"
	case "agent":
		return "agent"
	case "slack", "mail", "calendar", "rss", "vault":
		return kind
	case "incident":
		return "infra"
	default:
		return cmp.Or(fallback, "other")
	}
}
