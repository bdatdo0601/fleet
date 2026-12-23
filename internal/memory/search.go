package memory

import (
	"database/sql"
	"maps"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	maxQueryLimit       = 200
	minCosineSimilarity = 0.25
	hybridRRFK          = 60.0
)

type vecScoreHit struct {
	id    int64
	score float64
}

func clampLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	return min(limit, maxQueryLimit)
}

func buildFilterWhere(f SearchFilter) (string, []any, error) {
	clauses := []string{}
	args := []any{}
	if f.Scope != "" {
		ns, err := NormalizeScope(f.Scope)
		if err != nil {
			return "", nil, err
		}
		clauses = append(clauses, "m.scope = ?")
		args = append(args, ns)
	} else if len(f.Scopes) > 0 {
		ph := make([]string, 0, len(f.Scopes))
		for _, raw := range f.Scopes {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			ns, err := NormalizeScope(raw)
			if err != nil {
				return "", nil, err
			}
			ph = append(ph, "?")
			args = append(args, ns)
		}
		if len(ph) > 0 {
			clauses = append(clauses, "m.scope IN ("+strings.Join(ph, ",")+")")
		}
	}
	if f.Kind != "" {
		nk, err := NormalizeKind(f.Kind)
		if err != nil {
			return "", nil, err
		}
		clauses = append(clauses, "m.kind = ?")
		args = append(args, nk)
	}
	if f.PinnedOnly {
		clauses = append(clauses, "m.pinned != 0")
	}
	switch {
	case f.Status != "":
		ns, err := NormalizeStatus(f.Status)
		if err != nil {
			return "", nil, err
		}
		clauses = append(clauses, "m.status = ?")
		args = append(args, ns)
	case f.IncludeArchived && f.IncludeSuppressed:
		// All statuses.
	case f.IncludeArchived && !f.IncludeSuppressed:
		clauses = append(clauses, "m.status != 'suppressed'")
	case f.IncludeDormant:
		clauses = append(clauses, "m.status IN ('active', 'dormant')")
	default:
		clauses = append(clauses, "m.status = 'active'")
	}
	if len(clauses) == 0 {
		return "1=1", args, nil
	}
	return strings.Join(clauses, " AND "), args, nil
}

func queryItems(db *sql.DB, q string, args []any, withScore bool, now ...any) ([]Item, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	nowTime := extractNow(now...)
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows, withScore, nowTime)
		if err != nil {
			return nil, err
		}
		if it != nil {
			out = append(out, *it)
		}
	}
	return out, rows.Err()
}

func tokenizeFTS(raw string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, `"`+cur.String()+`"*`)
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func (s *Store) listLocked(db *sql.DB, f SearchFilter) ([]Item, error) {
	where, args, err := buildFilterWhere(f)
	if err != nil {
		return nil, err
	}
	limit := clampLimit(f.Limit, 40)
	args = append(args, limit)
	q := "SELECT " + itemSelectCols + " FROM memory_nodes m WHERE " + where +
		" ORDER BY m.pinned DESC, m.strength DESC, m.updated_at DESC, m.id DESC LIMIT ?"
	return queryItems(db, q, args, false, s.now())
}

// List returns matching memory nodes ordered by pinned, strength, and recency.
func (s *Store) List(f SearchFilter) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	return s.listLocked(db, f)
}

func (s *Store) searchFTSLocked(db *sql.DB, f SearchFilter, matchExpr string, limit int, now time.Time) ([]Item, error) {
	where, filterArgs, err := buildFilterWhere(f)
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(filterArgs)+2)
	args = append(args, matchExpr)
	args = append(args, filterArgs...)
	args = append(args, limit)
	q := `SELECT ` + itemSelectCols + `, -bm25(memory_nodes_fts, 1.0, 4.0, 1.5, 3.0, 1.0) AS score
		FROM memory_nodes_fts
		JOIN memory_nodes m ON m.id = memory_nodes_fts.rowid
		WHERE memory_nodes_fts MATCH ? AND ` + where + `
		ORDER BY bm25(memory_nodes_fts, 1.0, 4.0, 1.5, 3.0, 1.0) ASC, m.updated_at DESC
		LIMIT ?`
	return queryItems(db, q, args, true, now)
}

func (s *Store) searchFTSWithFallbackLocked(db *sql.DB, f SearchFilter, tokens []string, limit int, now time.Time) ([]Item, error) {
	items, err := s.searchFTSLocked(db, f, strings.Join(tokens, " "), limit, now)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && len(tokens) > 1 {
		return s.searchFTSLocked(db, f, strings.Join(tokens, " OR "), limit, now)
	}
	return items, nil
}

func (s *Store) ensureVectorCacheLocked(db *sql.DB, model string) (map[int64][]float32, error) {
	s.embedMu.RLock()
	valid := s.vecCacheValid && s.vecCacheModel == model
	cache := s.vecCache
	s.embedMu.RUnlock()
	if valid {
		return cache, nil
	}

	rows, err := db.Query(
		`SELECT id, embedding FROM memory_nodes WHERE status IN ('active', 'dormant') AND embedding IS NOT NULL AND embedding_model = ?`,
		model,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	next := make(map[int64][]float32)
	for rows.Next() {
		var id int64
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, err
		}
		if vec := DecodeVector(blob); len(vec) > 0 {
			next[id] = vec
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	s.embedMu.Lock()
	s.vecCache = next
	s.vecCacheModel = model
	s.vecCacheValid = true
	s.embedMu.Unlock()
	return next, nil
}

func (s *Store) vectorCandidatesLocked(db *sql.DB, f SearchFilter, qVec []float32, model string, limit int) ([]vecScoreHit, error) {
	cache, err := s.ensureVectorCacheLocked(db, model)
	if err != nil || len(cache) == 0 {
		return nil, err
	}
	where, args, err := buildFilterWhere(f)
	if err != nil {
		return nil, err
	}
	args = append(args, model)
	rows, err := db.Query(
		`SELECT m.id FROM memory_nodes m WHERE `+where+` AND m.embedding IS NOT NULL AND m.embedding_model = ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var hits []vecScoreHit
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if vec, ok := cache[id]; ok {
			if sim := DotProduct(qVec, vec); sim >= minCosineSimilarity {
				hits = append(hits, vecScoreHit{id: id, score: sim})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].id < hits[j].id
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (s *Store) mergeHybridCandidatesLocked(db *sql.DB, ftsItems []Item, vecHits []vecScoreHit, now time.Time) (map[int64]Item, map[int64]float64, error) {
	byID := make(map[int64]Item, len(ftsItems)+len(vecHits))
	rrfScores := make(map[int64]float64, len(ftsItems)+len(vecHits))
	for rank, it := range ftsItems {
		byID[it.ID] = it
		rrfScores[it.ID] += 1.0 / (hybridRRFK + float64(rank+1))
	}
	var missingVecIDs []int64
	for rank, hit := range vecHits {
		rrfScores[hit.id] += 1.0 / (hybridRRFK + float64(rank+1))
		if _, ok := byID[hit.id]; !ok {
			missingVecIDs = append(missingVecIDs, hit.id)
		}
	}
	if len(missingVecIDs) > 0 {
		fetched, err := fetchNodesByIDsLocked(db, missingVecIDs, now)
		if err != nil {
			return nil, nil, err
		}
		for _, it := range fetched {
			byID[it.ID] = it
		}
	}
	return byID, rrfScores, nil
}

func (s *Store) expandSearchGraphHopsLocked(db *sql.DB, f SearchFilter, limit int, now time.Time, byID map[int64]Item, rrfScores map[int64]float64) {
	if !f.IncludeGraphHops || len(byID) == 0 {
		return
	}
	rankedSeeds := make([]int64, 0, len(byID))
	for id := range byID {
		rankedSeeds = append(rankedSeeds, id)
	}
	sort.Slice(rankedSeeds, func(i, j int) bool { return rrfScores[rankedSeeds[i]] > rrfScores[rankedSeeds[j]] })
	if len(rankedSeeds) > 8 {
		rankedSeeds = rankedSeeds[:8]
	}
	hops := f.MaxHops
	if hops <= 0 {
		hops = 1
	}
	nbrHops, err := s.expandNeighborhoodLocked(db, rankedSeeds, hops, limit)
	if err != nil || len(nbrHops) == 0 {
		return
	}
	var missingNbrIDs []int64
	for id := range nbrHops {
		if _, ok := byID[id]; !ok {
			missingNbrIDs = append(missingNbrIDs, id)
		}
	}
	fetched, err := fetchNodesByIDsLocked(db, missingNbrIDs, now)
	if err != nil {
		return
	}
	topRRF := 1.0 / (hybridRRFK + 1.0)
	for _, it := range fetched {
		if it.Status == "archived" || it.Status == "suppressed" {
			continue
		}
		hop := nbrHops[it.ID]
		it.Hop = hop
		byID[it.ID] = it
		rrfScores[it.ID] = topRRF * (0.55 / float64(max(hop, 1)))
	}
}

func rankSearchResults(byID map[int64]Item, rrfScores map[int64]float64, limit int) []Item {
	maxRRF := 0.0
	for _, sc := range rrfScores {
		if sc > maxRRF {
			maxRRF = sc
		}
	}
	out := make([]Item, 0, len(byID))
	for it := range maps.Values(byID) {
		normRRF := 0.0
		if maxRRF > 0 {
			normRRF = rrfScores[it.ID] / maxRRF
		}
		blended := 0.70*normRRF + 0.30*it.Activation
		if it.Status == "superseded" {
			blended *= 0.25
		}
		if it.Pinned {
			blended += 0.05
		}
		it.Score = blended
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Search executes hybrid FTS5 BM25 + vector cosine RRF + optional 1-2 hop graph expansion + activation reranking.
func (s *Store) Search(f SearchFilter) ([]Item, error) {
	query := strings.TrimSpace(f.Query)
	if query == "" {
		return s.List(f)
	}
	if f.Status == "" && !f.IncludeArchived {
		f.IncludeDormant = true
	}

	var (
		qVec   []float32
		qModel string
	)
	if embedFn := s.getQueryEmbedder(); embedFn != nil {
		if vec, model, err := embedFn(query); err == nil && len(vec) > 0 && model != "" {
			qVec = vec
			qModel = model
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	now := s.now()
	limit := clampLimit(f.Limit, 20)
	candLimit := min(max(limit*3, 30), maxQueryLimit)

	var ftsItems []Item
	if tokens := tokenizeFTS(query); len(tokens) > 0 {
		ftsItems, err = s.searchFTSWithFallbackLocked(db, f, tokens, candLimit, now)
		if err != nil {
			return nil, err
		}
	}
	var vecHits []vecScoreHit
	if len(qVec) > 0 && qModel != "" {
		vecHits, err = s.vectorCandidatesLocked(db, f, qVec, qModel, candLimit)
		if err != nil {
			return nil, err
		}
	}

	byID, rrfScores, err := s.mergeHybridCandidatesLocked(db, ftsItems, vecHits, now)
	if err != nil {
		return nil, err
	}
	s.expandSearchGraphHopsLocked(db, f, limit, now, byID, rrfScores)
	if len(byID) == 0 {
		return []Item{}, nil
	}
	return rankSearchResults(byID, rrfScores, limit), nil
}
