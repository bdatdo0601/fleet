package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

const briefingTrackSelectCols = `
	id, briefing_id, trace_key, kind, label, status, status_line,
	session_id, repo, branch, trusted, link_source, link_confidence,
	external_links_json, created_at, updated_at`

func isDisallowedBriefingKey(clean string) bool {
	if clean == "" || strings.Contains(clean, "*") {
		return true
	}
	for _, p := range []string{"gh:repo:", "repo:", "trace:", "vault:", "llm:"} {
		if strings.HasPrefix(clean, p) {
			return true
		}
	}
	return false
}

func normalizeBriefingGitHubKey(clean string) (entityKey, kind string, ok bool) {
	switch {
	case strings.HasPrefix(clean, "gh:pr:"):
		rest := strings.TrimPrefix(clean, "gh:pr:")
		repo, num, has := strings.Cut(rest, "#")
		if has && strings.Contains(repo, "/") && num != "" {
			return "gh:pr:" + repo + "#" + num, "gh_pr", true
		}
	case strings.HasPrefix(clean, "gh:issue:"):
		rest := strings.TrimPrefix(clean, "gh:issue:")
		repo, num, has := strings.Cut(rest, "#")
		if has && strings.Contains(repo, "/") && num != "" {
			return "gh:issue:" + repo + "#" + num, "gh_issue", true
		}
	case strings.HasPrefix(clean, "gh:branch:"):
		rest := strings.TrimPrefix(clean, "gh:branch:")
		repo, branch, has := strings.Cut(rest, ":")
		if has && strings.Contains(repo, "/") && !isDefaultGitBranch(branch) {
			return "gh:branch:" + repo + ":" + branch, "gh_branch", true
		}
	case strings.HasPrefix(clean, "gh:commit:"):
		rest := strings.TrimPrefix(clean, "gh:commit:")
		repo, sha, has := strings.Cut(rest, "@")
		if has && strings.Contains(repo, "/") && sha != "" {
			return "gh:commit:" + repo + "@" + sha, "gh_commit", true
		}
	case strings.HasPrefix(clean, "gh:release:"):
		rest := strings.TrimPrefix(clean, "gh:release:")
		repo, rel, has := strings.Cut(rest, ":")
		if has && strings.Contains(repo, "/") && rel != "" {
			return "gh:release:" + repo + ":" + rel, "gh_release", true
		}
	}
	return "", "", false
}

func normalizeBriefingEntityKey(raw, explicitKind string) (entityKey, kind string, ok bool) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if isDisallowedBriefingKey(clean) {
		return "", "", false
	}
	if rest, has := strings.CutPrefix(clean, "agent:"); has {
		if sid := strings.TrimSpace(rest); sid != "" {
			return "agent:" + sid, "session", true
		}
		return "", "", false
	}
	if strings.HasPrefix(clean, "gh:") {
		return normalizeBriefingGitHubKey(clean)
	}
	if strings.HasPrefix(clean, "conv:") {
		parts := strings.SplitN(clean, ":", 5)
		if len(parts) == 5 && parts[1] != "" && parts[3] != "" && parts[4] != "" {
			return clean, "conv", true
		}
		return "", "", false
	}
	for _, pref := range []struct {
		p string
		k string
	}{
		{"email:", "email"},
		{"calendar:", "calendar"},
		{"topic:", "topic"},
		{"device:", "device"},
	} {
		if rest, has := strings.CutPrefix(clean, pref.p); has && strings.TrimSpace(rest) != "" {
			return clean, pref.k, true
		}
	}
	if explicitKind == "custom" || strings.HasPrefix(clean, "custom:") || strings.HasPrefix(clean, "issue:") || strings.HasPrefix(clean, "ticket:") || strings.HasPrefix(clean, "deploy:") {
		if prefix, val, has := strings.Cut(clean, ":"); has && prefix != "" && strings.TrimSpace(val) != "" {
			return clean, "custom", true
		}
	}
	return "", "", false
}

func entityKeyPriority(kind string) int {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "gh_pr":
		return 100
	case "session":
		return 90
	case "topic", "device":
		return 85
	case "custom":
		return 80
	case "gh_branch":
		return 70
	case "gh_commit":
		return 60
	case "conv", "email", "calendar":
		return 50
	case "gh_issue":
		return 45
	case "gh_release":
		return 40
	default:
		return 10
	}
}

func linkSourcePrecedence(src string) int {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case LinkSourceUser:
		return 4
	case LinkSourceDeterministic:
		return 3
	case LinkSourceJev:
		return 2
	case LinkSourceLLM:
		return 1
	default:
		return 0
	}
}

func scanBriefingTrack(scanner rowScanner) (BriefingTrack, error) {
	var t BriefingTrack
	var trustedInt int
	var linksJSON string
	err := scanner.Scan(
		&t.ID, &t.BriefingID, &t.TraceKey, &t.Kind, &t.Label, &t.Status, &t.StatusLine,
		&t.SessionID, &t.Repo, &t.Branch, &trustedInt, &t.LinkSource, &t.LinkConfidence,
		&linksJSON, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return BriefingTrack{}, err
	}
	t.Trusted = trustedInt != 0
	t.ExternalLinks = unmarshalExternalLinksJSON(linksJSON)
	return t, nil
}

// UpsertBriefingTrack creates or updates one Track inside a BriefingItem.
func (s *Store) UpsertBriefingTrack(track BriefingTrack) (BriefingTrack, error) {
	if s == nil || s.db == nil {
		return BriefingTrack{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanBID := strings.TrimSpace(track.BriefingID)
	if cleanBID == "" {
		return BriefingTrack{}, newErr("briefing_id is required for track", http.StatusBadRequest)
	}
	nowISO := cmp.Or(strings.TrimSpace(track.UpdatedAt), registry.NowISO())
	traceKey := truncateText(strings.TrimSpace(track.TraceKey), 240)
	kind := cmp.Or(strings.ToLower(strings.TrimSpace(track.Kind)), "other")
	status := cmp.Or(strings.ToLower(strings.TrimSpace(track.Status)), TrackStatusActive)
	label := truncateText(cmp.Or(strings.TrimSpace(track.Label), traceKey, kind), 120)
	statusLine := truncateText(strings.TrimSpace(track.StatusLine), 160)
	linkSrc := cmp.Or(strings.ToLower(strings.TrimSpace(track.LinkSource)), LinkSourceDeterministic)
	conf := track.LinkConfidence
	if conf <= 0 {
		conf = 1.0
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return BriefingTrack{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var cur BriefingTrack
	var found bool
	if strings.TrimSpace(track.ID) != "" {
		c, qErr := scanBriefingTrack(tx.QueryRow(`SELECT `+briefingTrackSelectCols+` FROM assistant_briefing_tracks WHERE id = ?`, strings.TrimSpace(track.ID)))
		if qErr == nil {
			cur, found = c, true
		} else if !errors.Is(qErr, sql.ErrNoRows) {
			return BriefingTrack{}, qErr
		}
	}
	if !found && traceKey != "" {
		c, qErr := scanBriefingTrack(tx.QueryRow(
			`SELECT `+briefingTrackSelectCols+` FROM assistant_briefing_tracks WHERE briefing_id = ? AND LOWER(trace_key) = LOWER(?) LIMIT 1`,
			cleanBID, traceKey,
		))
		if qErr == nil {
			cur, found = c, true
		} else if !errors.Is(qErr, sql.ErrNoRows) {
			return BriefingTrack{}, qErr
		}
	}

	if !found {
		id := cmp.Or(strings.TrimSpace(track.ID), "trk-"+uuid.NewString()[:8])
		createdAt := cmp.Or(strings.TrimSpace(track.CreatedAt), nowISO)
		links := events.MergeLinks(maxDigestExternalLinks, track.ExternalLinks)
		out := BriefingTrack{
			ID:             id,
			BriefingID:     cleanBID,
			TraceKey:       traceKey,
			Kind:           kind,
			Label:          label,
			Status:         status,
			StatusLine:     statusLine,
			SessionID:      strings.TrimSpace(track.SessionID),
			Repo:           strings.ToLower(strings.TrimSpace(track.Repo)),
			Branch:         strings.TrimSpace(track.Branch),
			Trusted:        track.Trusted,
			LinkSource:     linkSrc,
			LinkConfidence: conf,
			ExternalLinks:  links,
			CreatedAt:      createdAt,
			UpdatedAt:      nowISO,
		}
		if _, err := tx.Exec(
			`INSERT INTO assistant_briefing_tracks(
				id, briefing_id, trace_key, kind, label, status, status_line,
				session_id, repo, branch, trusted, link_source, link_confidence,
				external_links_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			out.ID, out.BriefingID, out.TraceKey, out.Kind, out.Label, out.Status, out.StatusLine,
			out.SessionID, out.Repo, out.Branch, boolToSQLInt(out.Trusted), out.LinkSource, out.LinkConfidence,
			marshalExternalLinksJSON(out.ExternalLinks), out.CreatedAt, out.UpdatedAt,
		); err != nil {
			return BriefingTrack{}, err
		}
		if err := tx.Commit(); err != nil {
			return BriefingTrack{}, err
		}
		return out, nil
	}

	cur.Kind = cmp.Or(kind, cur.Kind)
	cur.Label = cmp.Or(strings.TrimSpace(track.Label), cur.Label)
	cur.Status = cmp.Or(status, cur.Status)
	cur.StatusLine = cmp.Or(statusLine, cur.StatusLine)
	cur.SessionID = cmp.Or(strings.TrimSpace(track.SessionID), cur.SessionID)
	cur.Repo = cmp.Or(strings.ToLower(strings.TrimSpace(track.Repo)), cur.Repo)
	cur.Branch = cmp.Or(strings.TrimSpace(track.Branch), cur.Branch)
	cur.Trusted = cur.Trusted && track.Trusted
	if linkSourcePrecedence(linkSrc) >= linkSourcePrecedence(cur.LinkSource) {
		cur.LinkSource = linkSrc
		cur.LinkConfidence = conf
	}
	cur.ExternalLinks = events.MergeLinks(maxDigestExternalLinks, append(cur.ExternalLinks, track.ExternalLinks...))
	cur.UpdatedAt = nowISO

	if _, err := tx.Exec(
		`UPDATE assistant_briefing_tracks
		 SET kind = ?, label = ?, status = ?, status_line = ?,
		     session_id = ?, repo = ?, branch = ?, trusted = ?,
		     link_source = ?, link_confidence = ?, external_links_json = ?, updated_at = ?
		 WHERE id = ?`,
		cur.Kind, cur.Label, cur.Status, cur.StatusLine,
		cur.SessionID, cur.Repo, cur.Branch, boolToSQLInt(cur.Trusted),
		cur.LinkSource, cur.LinkConfidence, marshalExternalLinksJSON(cur.ExternalLinks), cur.UpdatedAt, cur.ID,
	); err != nil {
		return BriefingTrack{}, err
	}
	if err := tx.Commit(); err != nil {
		return BriefingTrack{}, err
	}
	return cur, nil
}

// LinkBriefingDigestWithTrack ensures assistant_briefing_digests records track_id for (briefing_id, digest_id).
func (s *Store) LinkBriefingDigestWithTrack(briefingID, trackID, digestID, role, nowISO string) error {
	cleanBID := strings.TrimSpace(briefingID)
	cleanTID := strings.TrimSpace(trackID)
	cleanDID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanBID == "" || cleanDID == "" || cleanTID == "" {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	linkRole := cmp.Or(strings.TrimSpace(role), BriefingDigestRoleUpdated)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_briefing_digests SET track_id = ? WHERE briefing_id = ? AND digest_id = ? AND (track_id = '' OR track_id != ?)`,
		cleanTID, cleanBID, cleanDID, cleanTID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.Exec(
			`INSERT OR IGNORE INTO assistant_briefing_digests(briefing_id, digest_id, role, linked_at, track_id) VALUES (?, ?, ?, ?, ?)`,
			cleanBID, cleanDID, linkRole, ts, cleanTID,
		)
		return err
	}
	return nil
}

// UpsertBriefingKeys inserts narrow correlation keys for a Briefing/Track, ignoring broad keys.
func (s *Store) UpsertBriefingKeys(briefingID, trackID string, keys []EntityKeyEntry) error {
	cleanBID := strings.TrimSpace(briefingID)
	if s == nil || s.db == nil || cleanBID == "" || len(keys) == 0 {
		return nil
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		ek, eKind, ok := normalizeBriefingEntityKey(k.Key, k.Kind)
		if !ok {
			continue
		}
		if _, err := s.db.Exec(
			`INSERT INTO assistant_briefing_keys(briefing_id, track_id, entity_key, kind, source, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(briefing_id, entity_key) DO UPDATE SET
			   track_id = CASE WHEN excluded.track_id != '' THEN excluded.track_id ELSE assistant_briefing_keys.track_id END,
			   source = excluded.source,
			   updated_at = excluded.updated_at`,
			cleanBID, strings.TrimSpace(trackID), ek, eKind, cmp.Or(strings.TrimSpace(k.Source), LinkSourceDeterministic), nowISO, nowISO,
		); err != nil {
			return err
		}
	}
	return nil
}

func sqlPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// ListTracksForBriefings loads all Tracks keyed by briefing_id with digest counts and keys.
func (s *Store) ListTracksForBriefings(briefingIDs []string) (map[string][]BriefingTrack, error) {
	out := make(map[string][]BriefingTrack)
	if s == nil || s.db == nil || len(briefingIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(briefingIDs))
	for i, id := range briefingIDs {
		args[i] = id
	}
	ph := sqlPlaceholders(len(briefingIDs))

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := queryBriefingTracksLocked(s.db, ph, args, out); err != nil {
		return out, err
	}
	digestCounts, err := queryTrackDigestCountsLocked(s.db, ph, args)
	if err != nil {
		return out, err
	}
	trackKeys, err := queryTrackEntityKeysLocked(s.db, ph, args)
	if err != nil {
		return out, err
	}
	for bid := range out {
		for i := range out[bid] {
			tid := out[bid][i].ID
			out[bid][i].DigestCount = digestCounts[tid]
			out[bid][i].EntityKeys = trackKeys[tid]
		}
	}
	return out, nil
}

func queryBriefingTracksLocked(db *sql.DB, ph string, args []any, out map[string][]BriefingTrack) error {
	rows, err := db.Query(
		`SELECT `+briefingTrackSelectCols+` FROM assistant_briefing_tracks WHERE briefing_id IN (`+ph+`) ORDER BY created_at ASC, id ASC`,
		args...,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		tr, sErr := scanBriefingTrack(rows)
		if sErr != nil {
			return sErr
		}
		out[tr.BriefingID] = append(out[tr.BriefingID], tr)
	}
	return rows.Err()
}

func queryTrackDigestCountsLocked(db *sql.DB, ph string, args []any) (map[string]int, error) {
	digestCounts := make(map[string]int)
	rows, err := db.Query(
		`SELECT track_id, COUNT(*) FROM assistant_briefing_digests WHERE briefing_id IN (`+ph+`) AND track_id != '' GROUP BY track_id`,
		args...,
	)
	if err != nil {
		return digestCounts, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid string
		var cnt int
		if sErr := rows.Scan(&tid, &cnt); sErr != nil {
			return digestCounts, sErr
		}
		digestCounts[tid] = cnt
	}
	return digestCounts, rows.Err()
}

func queryTrackEntityKeysLocked(db *sql.DB, ph string, args []any) (map[string][]string, error) {
	trackKeys := make(map[string][]string)
	rows, err := db.Query(
		`SELECT track_id, entity_key FROM assistant_briefing_keys WHERE briefing_id IN (`+ph+`) AND track_id != '' ORDER BY updated_at DESC`,
		args...,
	)
	if err != nil {
		return trackKeys, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid, ek string
		if sErr := rows.Scan(&tid, &ek); sErr != nil {
			return trackKeys, sErr
		}
		trackKeys[tid] = appendUniqueString(trackKeys[tid], ek)
	}
	return trackKeys, rows.Err()
}

// ListKeysForBriefings returns stored narrow entity keys grouped by briefing_id.
func (s *Store) ListKeysForBriefings(briefingIDs []string) (map[string][]string, error) {
	out := make(map[string][]string)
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
		`SELECT briefing_id, entity_key FROM assistant_briefing_keys WHERE briefing_id IN (`+sqlPlaceholders(len(briefingIDs))+`) ORDER BY updated_at DESC`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var bid, ek string
		if rows.Scan(&bid, &ek) == nil {
			out[bid] = appendUniqueString(out[bid], ek)
		}
	}
	return out, rows.Err()
}

// hydrateBriefingTrackFields attaches Tracks, pending link suggestions, and narrow keys onto BriefingItem slices.
func (s *Store) hydrateBriefingTrackFields(items []BriefingItem) {
	if s == nil || s.db == nil || len(items) == 0 {
		return
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if it.ID != "" {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	tracksMap, _ := s.ListTracksForBriefings(ids)
	keysMap, _ := s.ListKeysForBriefings(ids)
	sugMap, _ := s.ListPendingSuggestionsForBriefings(ids)
	for i := range items {
		id := items[i].ID
		tracks := tracksMap[id]
		for j := range tracks {
			if strings.TrimSpace(tracks[j].KindLabel) == "" {
				tracks[j].KindLabel = TrackKindBadgeLabel(tracks[j].Kind, nil)
			}
		}
		items[i].Tracks = tracks
		items[i].EntityKeys = keysMap[id]
		items[i].SuggestedLinks = sugMap[id]
	}
}

func prefixTrackCols(alias string) string {
	cols := []string{
		"id", "briefing_id", "trace_key", "kind", "label", "status", "status_line",
		"session_id", "repo", "branch", "trusted", "link_source", "link_confidence",
		"external_links_json", "created_at", "updated_at",
	}
	prefixed := make([]string, len(cols))
	for i, c := range cols {
		prefixed[i] = alias + "." + c
	}
	return strings.Join(prefixed, ", ")
}

// FindLiveBriefingTrackByTraceKey finds an active Briefing and Track matching an exact stream trace_key.
func (s *Store) FindLiveBriefingTrackByTraceKey(traceKey string) (*BriefingItem, *BriefingTrack, error) {
	cleanTrace := strings.TrimSpace(traceKey)
	if s == nil || s.db == nil || cleanTrace == "" {
		return nil, nil, nil
	}
	s.mu.Lock()
	tr, err := scanBriefingTrack(s.db.QueryRow(
		`SELECT `+prefixTrackCols("t")+`
		 FROM assistant_briefing_tracks t
		 JOIN assistant_briefing_items b ON b.id = t.briefing_id
		 WHERE b.state IN ('active', 'needs_input', 'watching', 'investigating', 'snoozed')
		   AND LOWER(t.trace_key) = LOWER(?)
		 ORDER BY t.updated_at DESC, t.id DESC LIMIT 1`,
		cleanTrace,
	))
	s.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	brief, bErr := s.GetBriefingItem(tr.BriefingID)
	if bErr != nil || brief == nil {
		return nil, nil, bErr
	}
	return brief, &tr, nil
}

func canonicalExclusionPair(a, b string) (string, string) {
	la := strings.ToLower(strings.TrimSpace(a))
	lb := strings.ToLower(strings.TrimSpace(b))
	if la <= lb {
		return la, lb
	}
	return lb, la
}

// RecordBriefingExclusion stores a symmetric negative exclusion pair so two keys are not auto-linked again.
func (s *Store) RecordBriefingExclusion(keyA, keyB, reason string) error {
	if s == nil || s.db == nil {
		return nil
	}
	a, b := canonicalExclusionPair(keyA, keyB)
	if a == "" || b == "" || a == b {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO assistant_briefing_exclusions(key_a, key_b, reason, created_at) VALUES (?, ?, ?, ?)`,
		a, b, truncateText(strings.TrimSpace(reason), 160), registry.NowISO(),
	)
	return err
}

// IsBriefingPairExcluded reports whether any key in keysA is negatively excluded from any key in keysB.
func (s *Store) IsBriefingPairExcluded(keysA, keysB []string) bool {
	if s == nil || s.db == nil || len(keysA) == 0 || len(keysB) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ka := range keysA {
		for _, kb := range keysB {
			a, b := canonicalExclusionPair(ka, kb)
			if a == "" || b == "" || a == b {
				continue
			}
			var found int
			if s.db.QueryRow(`SELECT 1 FROM assistant_briefing_exclusions WHERE key_a = ? AND key_b = ? LIMIT 1`, a, b).Scan(&found) == nil && found == 1 {
				return true
			}
		}
	}
	return false
}

type entityKeyCandMatch struct {
	briefingID string
	trackID    string
	entityKey  string
	kind       string
	updatedAt  string
	priority   int
}

func (s *Store) queryEntityKeyCandMatches(normKeys []string, excludedBriefings map[string]bool) ([]entityKeyCandMatch, error) {
	args := make([]any, len(normKeys))
	for i, ek := range normKeys {
		args[i] = ek
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT k.briefing_id, k.track_id, k.entity_key, k.kind, k.updated_at
		 FROM assistant_briefing_keys k
		 JOIN assistant_briefing_items b ON b.id = k.briefing_id
		 WHERE b.state IN ('active', 'needs_input', 'watching', 'investigating', 'snoozed')
		   AND LOWER(k.entity_key) IN (`+sqlPlaceholders(len(normKeys))+`)`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cands []entityKeyCandMatch
	for rows.Next() {
		var c entityKeyCandMatch
		if sErr := rows.Scan(&c.briefingID, &c.trackID, &c.entityKey, &c.kind, &c.updatedAt); sErr == nil {
			if excludedBriefings == nil || !excludedBriefings[c.briefingID] {
				c.priority = entityKeyPriority(c.kind)
				cands = append(cands, c)
			}
		}
	}
	return cands, rows.Err()
}

func findMatchedTrackOnBriefing(brief *BriefingItem, trackID string) *BriefingTrack {
	for i := range brief.Tracks {
		if trackID != "" && brief.Tracks[i].ID == trackID {
			cp := brief.Tracks[i]
			return &cp
		}
	}
	if len(brief.Tracks) > 0 {
		cp := brief.Tracks[0]
		return &cp
	}
	return nil
}

// FindLiveBriefingByEntityKeys looks up the best live Briefing matching any narrow key in keys.
func (s *Store) FindLiveBriefingByEntityKeys(keys []EntityKeyEntry, sourceTraceKey string, excludedBriefings map[string]bool) (*BriefingItem, *BriefingTrack, string, error) {
	if s == nil || s.db == nil || len(keys) == 0 {
		return nil, nil, "", nil
	}
	normKeys := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if ek, _, ok := normalizeBriefingEntityKey(k.Key, k.Kind); ok && !seen[ek] {
			seen[ek] = true
			normKeys = append(normKeys, ek)
		}
	}
	if len(normKeys) == 0 {
		return nil, nil, "", nil
	}

	cands, err := s.queryEntityKeyCandMatches(normKeys, excludedBriefings)
	if err != nil {
		return nil, nil, "", err
	}
	if len(cands) == 0 {
		return nil, nil, "", nil
	}
	slices.SortStableFunc(cands, func(a, b entityKeyCandMatch) int {
		if a.priority != b.priority {
			return b.priority - a.priority
		}
		return strings.Compare(b.updatedAt, a.updatedAt)
	})

	sourceCheckKeys := append([]string(nil), normKeys...)
	if cleanST := strings.TrimSpace(sourceTraceKey); cleanST != "" {
		sourceCheckKeys = appendUniqueString(sourceCheckKeys, cleanST)
	}
	for _, c := range cands {
		brief, err := s.GetBriefingItem(c.briefingID)
		if err != nil || brief == nil || !isLiveBriefingState(brief.State) {
			continue
		}
		candKeys := append([]string{brief.TraceKey}, brief.EntityKeys...)
		for _, tr := range brief.Tracks {
			candKeys = appendUniqueString(candKeys, tr.TraceKey)
		}
		if !s.IsBriefingPairExcluded(sourceCheckKeys, candKeys) {
			return brief, findMatchedTrackOnBriefing(brief, c.trackID), c.entityKey, nil
		}
	}
	return nil, nil, "", nil
}

// CountBriefingExclusions returns the count of active negative split/exclusion pairs.
func (s *Store) CountBriefingExclusions() int {
	if s == nil || s.db == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_briefing_exclusions`).Scan(&n)
	return n
}
