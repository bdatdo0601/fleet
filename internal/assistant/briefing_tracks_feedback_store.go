package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

// CreateBriefingLinkSuggestion inserts or updates a pending medium-confidence link suggestion chip.
func (s *Store) CreateBriefingLinkSuggestion(sug BriefingLinkSuggestion) (BriefingLinkSuggestion, error) {
	if s == nil || s.db == nil {
		return BriefingLinkSuggestion{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	srcID := strings.TrimSpace(sug.SourceBriefingID)
	dstID := strings.TrimSpace(sug.TargetBriefingID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return BriefingLinkSuggestion{}, newErr("distinct source and target briefing IDs are required", http.StatusBadRequest)
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	var existingID string
	_ = s.db.QueryRow(
		`SELECT id FROM assistant_briefing_link_suggestions WHERE source_briefing_id = ? AND target_briefing_id = ? AND status = 'pending' LIMIT 1`,
		srcID, dstID,
	).Scan(&existingID)
	if existingID != "" {
		_, _ = s.db.Exec(
			`UPDATE assistant_briefing_link_suggestions SET confidence = ?, reason = ?, updated_at = ? WHERE id = ?`,
			sug.Confidence, truncateText(strings.TrimSpace(sug.Reason), 240), nowISO, existingID,
		)
		sug.ID = existingID
		sug.Status = "pending"
		sug.UpdatedAt = nowISO
		return sug, nil
	}
	sug.ID = cmp.Or(strings.TrimSpace(sug.ID), "bsug-"+uuid.NewString()[:8])
	sug.Status = "pending"
	sug.CreatedAt = nowISO
	sug.UpdatedAt = nowISO
	_, err := s.db.Exec(
		`INSERT INTO assistant_briefing_link_suggestions(id, source_briefing_id, target_briefing_id, source_track_id, confidence, reason, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
		sug.ID, srcID, dstID, strings.TrimSpace(sug.SourceTrackID), sug.Confidence, truncateText(strings.TrimSpace(sug.Reason), 240), sug.CreatedAt, sug.UpdatedAt,
	)
	return sug, err
}

// ListPendingSuggestionsForBriefings loads pending link chips targeting live Briefings.
func (s *Store) ListPendingSuggestionsForBriefings(briefingIDs []string) (map[string][]BriefingLinkSuggestion, error) {
	out := make(map[string][]BriefingLinkSuggestion)
	if s == nil || s.db == nil || len(briefingIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(briefingIDs))
	for i, id := range briefingIDs {
		args[i] = id
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT s.id, s.source_briefing_id, s.target_briefing_id, s.source_track_id,
		        s.confidence, s.reason, s.status, s.created_at, s.updated_at,
		        COALESCE(b.headline, ''), COALESCE(b.group_label, '')
		 FROM assistant_briefing_link_suggestions s
		 JOIN assistant_briefing_items b ON b.id = s.target_briefing_id
		 WHERE s.source_briefing_id IN (`+sqlPlaceholders(len(briefingIDs))+`)
		   AND s.status = 'pending'
		   AND b.state IN ('active', 'needs_input', 'watching', 'snoozed')
		 ORDER BY s.confidence DESC, s.created_at DESC`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sug BriefingLinkSuggestion
		if sErr := rows.Scan(
			&sug.ID, &sug.SourceBriefingID, &sug.TargetBriefingID, &sug.SourceTrackID,
			&sug.Confidence, &sug.Reason, &sug.Status, &sug.CreatedAt, &sug.UpdatedAt,
			&sug.TargetHeadline, &sug.TargetGroupLabel,
		); sErr == nil {
			out[sug.SourceBriefingID] = append(out[sug.SourceBriefingID], sug)
		}
	}
	return out, rows.Err()
}

// GetBriefingLinkSuggestion loads one link suggestion by ID.
func (s *Store) GetBriefingLinkSuggestion(id string) (*BriefingLinkSuggestion, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var sug BriefingLinkSuggestion
	err := s.db.QueryRow(
		`SELECT id, source_briefing_id, target_briefing_id, source_track_id, confidence, reason, status, created_at, updated_at
		 FROM assistant_briefing_link_suggestions WHERE id = ?`,
		cleanID,
	).Scan(
		&sug.ID, &sug.SourceBriefingID, &sug.TargetBriefingID, &sug.SourceTrackID,
		&sug.Confidence, &sug.Reason, &sug.Status, &sug.CreatedAt, &sug.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &sug, err
}

// UpdateBriefingLinkSuggestionStatus updates the status of a BriefingLinkSuggestion.
func (s *Store) UpdateBriefingLinkSuggestionStatus(id, status string) (BriefingLinkSuggestion, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return BriefingLinkSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_link_suggestions SET status = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(status), nowISO, cleanID,
	)
	s.mu.Unlock()
	if err != nil {
		return BriefingLinkSuggestion{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BriefingLinkSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	loaded, lErr := s.GetBriefingLinkSuggestion(cleanID)
	if lErr != nil || loaded == nil {
		return BriefingLinkSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	return *loaded, nil
}

// RecordBriefingLinkEvent persists an auditable grouping decision or user correction event.
func (s *Store) RecordBriefingLinkEvent(ev BriefingLinkEvent) error {
	if s == nil || s.db == nil {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(ev.CreatedAt), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_briefing_link_events(
			event_kind, briefing_id, target_briefing_id, track_id, digest_id,
			track_kind, peer_track_kinds, link_source, jev_prob, jev_margin,
			matched_keys_json, repo, channel_id, reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.EventKind, ev.BriefingID, ev.TargetBriefingID, ev.TrackID, ev.DigestID,
		ev.TrackKind, marshalDigestJSON(ev.PeerTrackKinds, "[]"), ev.LinkSource, ev.JevProb, ev.JevMargin,
		marshalDigestJSON(ev.MatchedKeys, "[]"), strings.ToLower(strings.TrimSpace(ev.Repo)),
		ev.ChannelID, truncateText(strings.TrimSpace(ev.Reason), 240), ts,
	)
	return err
}

// ListRecentBriefingLinkEvents returns the most recent grouping/feedback ledger rows.
func (s *Store) ListRecentBriefingLinkEvents(limit int) ([]BriefingLinkEvent, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, event_kind, briefing_id, target_briefing_id, track_id, digest_id,
		        track_kind, peer_track_kinds, link_source, jev_prob, jev_margin,
		        matched_keys_json, repo, channel_id, reason, created_at
		 FROM assistant_briefing_link_events ORDER BY id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BriefingLinkEvent
	for rows.Next() {
		ev, sErr := scanBriefingLinkEvent(rows)
		if sErr == nil {
			out = append(out, ev)
		}
	}
	return out, rows.Err()
}

func scanBriefingLinkEvent(rows rowScanner) (BriefingLinkEvent, error) {
	var ev BriefingLinkEvent
	var peersJSON, keysJSON string
	if sErr := rows.Scan(
		&ev.ID, &ev.EventKind, &ev.BriefingID, &ev.TargetBriefingID, &ev.TrackID, &ev.DigestID,
		&ev.TrackKind, &peersJSON, &ev.LinkSource, &ev.JevProb, &ev.JevMargin,
		&keysJSON, &ev.Repo, &ev.ChannelID, &ev.Reason, &ev.CreatedAt,
	); sErr != nil {
		return BriefingLinkEvent{}, sErr
	}
	_ = json.Unmarshal([]byte(peersJSON), &ev.PeerTrackKinds)
	_ = json.Unmarshal([]byte(keysJSON), &ev.MatchedKeys)
	return ev, nil
}

// ListRecentGroupingLessons formats bounded user split/merge feedback lessons for prompt visibility.
func (s *Store) ListRecentGroupingLessons(limit int) ([]string, error) {
	if limit <= 0 {
		limit = 6
	}
	evs, err := s.ListRecentBriefingLinkEvents(80)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := make(map[string]bool)
	for _, ev := range evs {
		var line string
		peers := strings.Join(ev.PeerTrackKinds, ",")
		ctx := cmp.Or(ev.Repo, ev.ChannelID, "general")
		switch ev.EventKind {
		case "user_split":
			line = fmt.Sprintf("Avoid auto-grouping %s track with [%s] in %s (%s)", cmp.Or(ev.TrackKind, "item"), cmp.Or(peers, "other"), ctx, cmp.Or(ev.Reason, "split by user"))
		case "user_merged", "user_accepted_link":
			line = fmt.Sprintf("Prefer grouping %s track with [%s] in %s (%s)", cmp.Or(ev.TrackKind, "item"), cmp.Or(peers, "other"), ctx, cmp.Or(ev.Reason, "merged by user"))
		default:
			continue
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
