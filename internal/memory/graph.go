package memory

import (
	"cmp"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// GraphFilter filters GetSubgraph queries for the interactive Graph UI and MCP tools.
type GraphFilter struct {
	Scope          string
	Kind           string
	Rel            string
	IncludeDormant bool
	CenterScope    string
	CenterKey      string
	MaxHops        int
	Limit          int
}

// ContradictionView describes an active contradiction targeting a pinned memory node.
type ContradictionView struct {
	EdgeID          int64  `json:"edge_id"`
	Reason          string `json:"reason,omitempty"`
	CreatedAt       string `json:"created_at"`
	ChallengerID    int64  `json:"challenger_id"`
	ChallengerScope string `json:"challenger_scope"`
	ChallengerKey   string `json:"challenger_key"`
	ChallengerKind  string `json:"challenger_kind"`
	ChallengerSum   string `json:"challenger_summary"`
	PinnedID        int64  `json:"pinned_id"`
	PinnedScope     string `json:"pinned_scope"`
	PinnedKey       string `json:"pinned_key"`
	PinnedKind      string `json:"pinned_kind"`
	PinnedSummary   string `json:"pinned_summary"`
}

// SubgraphResult returns nodes, directed edges, and pinned contradictions for graph visualization.
type SubgraphResult struct {
	Nodes          []Item              `json:"nodes"`
	Edges          []EdgeView          `json:"edges"`
	Contradictions []ContradictionView `json:"contradictions"`
}

// WikiResourceParams describes a deterministic sync of one wiki/*.md file into memory_nodes + memory_edges.
type WikiResourceParams struct {
	WikiID      string
	RelPath     string
	Title       string
	Summary     string
	Links       []string // normalized relative paths from [[wikilinks]]
	Sources     []string // raw/* source paths from YAML frontmatter
	SourceMtime string
}

func upsertEdgeTx(tx *sql.Tx, srcID int64, rel string, dstID int64, weight float64, reason, source, sessionID, now string) (Edge, error) {
	normRel, err := NormalizeEdgeRel(rel)
	if err != nil {
		return Edge{}, err
	}
	if srcID <= 0 || dstID <= 0 || srcID == dstID {
		return Edge{}, newMemoryErr("edge requires two distinct memory nodes", 400)
	}
	if weight <= 0 {
		weight = 1.0
	}
	src := cmp.Or(strings.TrimSpace(source), "fleet")
	if _, err := tx.Exec(
		`INSERT INTO memory_edges(src_id, rel, dst_id, weight, reason, source, session_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(src_id, rel, dst_id) DO UPDATE SET
		   weight = excluded.weight,
		   reason = CASE WHEN excluded.reason != '' THEN excluded.reason ELSE memory_edges.reason END,
		   source = excluded.source`,
		srcID, normRel, dstID, weight, TruncateRunes(strings.TrimSpace(reason), 240), src, strings.TrimSpace(sessionID), now,
	); err != nil {
		return Edge{}, err
	}
	var e Edge
	err = tx.QueryRow(
		`SELECT id, src_id, rel, dst_id, weight, reason, source, session_id, created_at
		 FROM memory_edges WHERE src_id = ? AND rel = ? AND dst_id = ?`,
		srcID, normRel, dstID,
	).Scan(&e.ID, &e.SrcID, &e.Rel, &e.DstID, &e.Weight, &e.Reason, &e.Source, &e.SessionID, &e.CreatedAt)
	return e, err
}

// AddEdge creates or updates a typed directed edge between two nodes addressed by (scope, key).
func (s *Store) AddEdge(srcScope, srcKey, rel, dstScope, dstKey string, weight float64, reason, source, sessionID string) (EdgeView, error) {
	ss, err := NormalizeScope(srcScope)
	if err != nil {
		return EdgeView{}, err
	}
	sk, err := NormalizeKey(srcKey)
	if err != nil {
		return EdgeView{}, err
	}
	ds, err := NormalizeScope(cmp.Or(dstScope, ss))
	if err != nil {
		return EdgeView{}, err
	}
	dk, err := NormalizeKey(dstKey)
	if err != nil {
		return EdgeView{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return EdgeView{}, err
	}
	tx, err := db.Begin()
	if err != nil {
		return EdgeView{}, err
	}
	defer func() { _ = tx.Rollback() }()

	srcNode, err := getByScopeKey(tx, ss, sk)
	if err != nil {
		return EdgeView{}, err
	}
	if srcNode == nil {
		return EdgeView{}, newMemoryErr(fmt.Sprintf("source memory %s/%s not found", ss, sk), 404)
	}
	dstNode, err := getByScopeKey(tx, ds, dk)
	if err != nil {
		return EdgeView{}, err
	}
	if dstNode == nil {
		return EdgeView{}, newMemoryErr(fmt.Sprintf("target memory %s/%s not found", ds, dk), 404)
	}
	e, err := upsertEdgeTx(tx, srcNode.ID, rel, dstNode.ID, weight, reason, source, sessionID, registry.NowISO())
	if err != nil {
		return EdgeView{}, err
	}
	if err := tx.Commit(); err != nil {
		return EdgeView{}, err
	}
	return EdgeView{
		Edge:            e,
		Direction:       "out",
		SrcScope:        srcNode.Scope,
		SrcKey:          srcNode.Key,
		SrcKind:         srcNode.Kind,
		SrcSummary:      srcNode.Summary,
		SrcOriginPath:   srcNode.OriginPath,
		DstScope:        dstNode.Scope,
		DstKey:          dstNode.Key,
		DstKind:         dstNode.Kind,
		DstSummary:      dstNode.Summary,
		DstOriginPath:   dstNode.OriginPath,
		NeighborScope:   dstNode.Scope,
		NeighborKey:     dstNode.Key,
		NeighborKind:    dstNode.Kind,
		NeighborSummary: dstNode.Summary,
		NeighborOrigin:  dstNode.OriginPath,
	}, nil
}

// DeleteEdge removes a directed edge by ID.
func (s *Store) DeleteEdge(edgeID int64) error {
	if edgeID <= 0 {
		return newMemoryErr("invalid edge id", 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	res, err := db.Exec(`DELETE FROM memory_edges WHERE id = ?`, edgeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newMemoryErr(fmt.Sprintf("edge %d not found", edgeID), 404)
	}
	return nil
}

func listEdgesForNodeLocked(db *sql.DB, nodeID int64) ([]EdgeView, error) {
	rows, err := db.Query(`
		SELECT e.id, e.src_id, e.rel, e.dst_id, e.weight, e.reason, e.source, e.session_id, e.created_at,
		       s.scope, s.key, s.kind, s.summary, s.origin_path,
		       d.scope, d.key, d.kind, d.summary, d.origin_path
		FROM memory_edges e
		JOIN memory_nodes s ON s.id = e.src_id
		JOIN memory_nodes d ON d.id = e.dst_id
		WHERE e.src_id = ? OR e.dst_id = ?
		ORDER BY e.id DESC`,
		nodeID, nodeID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EdgeView{}
	for rows.Next() {
		var ev EdgeView
		if err := rows.Scan(
			&ev.ID, &ev.SrcID, &ev.Rel, &ev.DstID, &ev.Weight, &ev.Reason, &ev.Source, &ev.SessionID, &ev.CreatedAt,
			&ev.SrcScope, &ev.SrcKey, &ev.SrcKind, &ev.SrcSummary, &ev.SrcOriginPath,
			&ev.DstScope, &ev.DstKey, &ev.DstKind, &ev.DstSummary, &ev.DstOriginPath,
		); err != nil {
			return nil, err
		}
		if ev.SrcID == nodeID {
			ev.Direction = "out"
			ev.NeighborScope, ev.NeighborKey, ev.NeighborKind, ev.NeighborSummary, ev.NeighborOrigin =
				ev.DstScope, ev.DstKey, ev.DstKind, ev.DstSummary, ev.DstOriginPath
		} else {
			ev.Direction = "in"
			ev.NeighborScope, ev.NeighborKey, ev.NeighborKind, ev.NeighborSummary, ev.NeighborOrigin =
				ev.SrcScope, ev.SrcKey, ev.SrcKind, ev.SrcSummary, ev.SrcOriginPath
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func listPinnedContradictionsLocked(db *sql.DB) ([]ContradictionView, error) {
	rows, err := db.Query(`
		SELECT e.id, e.reason, e.created_at,
		       s.id, s.scope, s.key, s.kind, s.summary,
		       d.id, d.scope, d.key, d.kind, d.summary
		FROM memory_edges e
		JOIN memory_nodes s ON s.id = e.src_id
		JOIN memory_nodes d ON d.id = e.dst_id
		WHERE e.rel = 'contradicts'
		  AND d.pinned != 0
		  AND d.status IN ('active', 'dormant')
		  AND s.status IN ('active', 'dormant')
		ORDER BY e.id DESC
		LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ContradictionView{}
	for rows.Next() {
		var c ContradictionView
		if err := rows.Scan(
			&c.EdgeID, &c.Reason, &c.CreatedAt,
			&c.ChallengerID, &c.ChallengerScope, &c.ChallengerKey, &c.ChallengerKind, &c.ChallengerSum,
			&c.PinnedID, &c.PinnedScope, &c.PinnedKey, &c.PinnedKind, &c.PinnedSummary,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResolveContradiction resolves a pinned contradiction edge with either "keep_pinned" or "accept_new".
func (s *Store) ResolveContradiction(edgeID int64, resolution, actor string) error {
	resMode := strings.ToLower(strings.TrimSpace(resolution))
	if resMode != "keep_pinned" && resMode != "accept_new" {
		return newMemoryErr("resolution must be keep_pinned or accept_new", 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var srcID, dstID int64
	var rel string
	err = tx.QueryRow(`SELECT src_id, dst_id, rel FROM memory_edges WHERE id = ?`, edgeID).Scan(&srcID, &dstID, &rel)
	if isErrNoRows(err) {
		return newMemoryErr(fmt.Sprintf("contradiction edge %d not found", edgeID), 404)
	}
	if err != nil {
		return err
	}
	if rel != "contradicts" {
		return newMemoryErr("edge is not a contradiction", 400)
	}
	srcNode, err := getByID(tx, srcID)
	if err != nil {
		return err
	}
	if srcNode == nil {
		return newMemoryErr("challenger node not found", 404)
	}
	dstNode, err := getByID(tx, dstID)
	if err != nil {
		return err
	}
	if dstNode == nil {
		return newMemoryErr("pinned node not found", 404)
	}
	now := registry.NowISO()
	srcActor := cmp.Or(strings.TrimSpace(actor), "human")

	if resMode == "keep_pinned" {
		if _, err := tx.Exec(`UPDATE memory_nodes SET status = 'archived', revision = revision + 1, updated_at = ? WHERE id = ?`, now, srcNode.ID); err != nil {
			return err
		}
		_ = insertRevisionTx(tx, srcNode.ID, srcNode.Scope, srcNode.Key, srcNode.Revision+1, srcNode.Kind, "archived", srcNode.Pinned, srcNode.Summary, srcNode.Body, srcActor, "", "", "", "contradiction_keep_pinned", now)
		if _, err := tx.Exec(`DELETE FROM memory_edges WHERE id = ?`, edgeID); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`UPDATE memory_nodes SET pinned = 0, status = 'superseded', revision = revision + 1, updated_at = ? WHERE id = ?`, now, dstNode.ID); err != nil {
			return err
		}
		_ = insertRevisionTx(tx, dstNode.ID, dstNode.Scope, dstNode.Key, dstNode.Revision+1, dstNode.Kind, "superseded", false, dstNode.Summary, dstNode.Body, srcActor, "", "", "", "contradiction_accept_new", now)
		if _, err := tx.Exec(`UPDATE memory_nodes SET pinned = 1, status = 'active', strength = 1.0, revision = revision + 1, updated_at = ? WHERE id = ?`, now, srcNode.ID); err != nil {
			return err
		}
		_ = insertRevisionTx(tx, srcNode.ID, srcNode.Scope, srcNode.Key, srcNode.Revision+1, srcNode.Kind, "active", true, srcNode.Summary, srcNode.Body, srcActor, "", "", "", "contradiction_promoted", now)
		if _, err := tx.Exec(`DELETE FROM memory_edges WHERE id = ?`, edgeID); err != nil {
			return err
		}
		if _, err := upsertEdgeTx(tx, srcNode.ID, "supersedes", dstNode.ID, 1.0, "contradiction_accept_new", srcActor, "", now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateVectorCache()
	return nil
}

// expandNeighborhoodLocked traverses 1..maxHops edges from seedIDs using a cycle-safe SQLite recursive CTE.
func (s *Store) expandNeighborhoodLocked(db *sql.DB, seedIDs []int64, maxHops int, limit int) (map[int64]int, error) {
	if len(seedIDs) == 0 || maxHops <= 0 {
		return nil, nil
	}
	if maxHops > 3 {
		maxHops = 3
	}
	if limit <= 0 {
		limit = 32
	}
	ph := strings.Repeat(",?", len(seedIDs))[1:]
	args := make([]any, 0, len(seedIDs)+2)
	for _, id := range seedIDs {
		args = append(args, id)
	}
	args = append(args, maxHops, limit)

	q := `
	WITH RECURSIVE walk(node_id, hop, path) AS (
		SELECT id, 0, ',' || id || ',' FROM memory_nodes WHERE id IN (` + ph + `)
		UNION ALL
		SELECT
			CASE WHEN e.src_id = w.node_id THEN e.dst_id ELSE e.src_id END AS next_id,
			w.hop + 1,
			w.path || (CASE WHEN e.src_id = w.node_id THEN e.dst_id ELSE e.src_id END) || ','
		FROM walk w
		JOIN memory_edges e ON e.src_id = w.node_id OR e.dst_id = w.node_id
		WHERE w.hop < ?
		  AND instr(w.path, ',' || (CASE WHEN e.src_id = w.node_id THEN e.dst_id ELSE e.src_id END) || ',') = 0
	)
	SELECT node_id, MIN(hop) AS min_hop
	FROM walk
	WHERE hop > 0
	GROUP BY node_id
	ORDER BY min_hop ASC, node_id ASC
	LIMIT ?`

	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]int)
	for rows.Next() {
		var id int64
		var hop int
		if err := rows.Scan(&id, &hop); err != nil {
			return nil, err
		}
		out[id] = hop
	}
	return out, rows.Err()
}

func (s *Store) fetchCenteredSubgraphNodesLocked(db *sql.DB, f GraphFilter, limit int, now time.Time) ([]Item, error) {
	ns, err := NormalizeScope(f.CenterScope)
	if err != nil {
		return nil, err
	}
	nk, err := NormalizeKey(f.CenterKey)
	if err != nil {
		return nil, err
	}
	center, err := getByScopeKey(db, ns, nk)
	if err != nil {
		return nil, err
	}
	if center == nil {
		return nil, newMemoryErr(fmt.Sprintf("memory %s/%s not found", ns, nk), 404)
	}
	center.Activation = ComputeActivation(center.Strength, center.StabilityDays, center.LastAccessedAt, center.ValidUntil, center.Pinned, center.Kind, now)
	hops := f.MaxHops
	if hops <= 0 {
		hops = 2
	}
	nbrHops, err := s.expandNeighborhoodLocked(db, []int64{center.ID}, hops, limit)
	if err != nil {
		return nil, err
	}
	nodes := []Item{*center}
	if len(nbrHops) == 0 {
		return nodes, nil
	}
	ids := make([]int64, 0, len(nbrHops))
	for id := range nbrHops {
		ids = append(ids, id)
	}
	fetched, err := fetchNodesByIDsLocked(db, ids, now)
	if err != nil {
		return nil, err
	}
	for _, it := range fetched {
		it.Hop = nbrHops[it.ID]
		nodes = append(nodes, it)
	}
	return nodes, nil
}

func fetchFilteredSubgraphNodesLocked(db *sql.DB, f GraphFilter, limit int, now time.Time) ([]Item, error) {
	clauses := []string{"m.status = 'active'"}
	if f.IncludeDormant {
		clauses = []string{"m.status IN ('active', 'dormant')"}
	}
	args := []any{}
	if strings.TrimSpace(f.Scope) != "" {
		ns, err := NormalizeScope(f.Scope)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, "m.scope = ?")
		args = append(args, ns)
	}
	if strings.TrimSpace(f.Kind) != "" {
		nk, err := NormalizeKind(f.Kind)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, "m.kind = ?")
		args = append(args, nk)
	}
	args = append(args, limit)
	q := "SELECT " + itemSelectCols + " FROM memory_nodes m WHERE " + strings.Join(clauses, " AND ") +
		" ORDER BY m.pinned DESC, m.strength DESC, m.updated_at DESC LIMIT ?"
	return queryItems(db, q, args, false, now)
}

func fetchSubgraphEdgesLocked(db *sql.DB, nodes []Item, relFilter string) ([]EdgeView, error) {
	if len(nodes) == 0 {
		return []EdgeView{}, nil
	}
	ph := make([]string, 0, len(nodes))
	args := make([]any, 0, len(nodes)*2+1)
	for _, n := range nodes {
		ph = append(ph, "?")
		args = append(args, n.ID)
	}
	for _, n := range nodes {
		args = append(args, n.ID)
	}
	inClause := strings.Join(ph, ",")
	relClause := ""
	if strings.TrimSpace(relFilter) != "" {
		nr, err := NormalizeEdgeRel(relFilter)
		if err != nil {
			return nil, err
		}
		relClause = " AND e.rel = ?"
		args = append(args, nr)
	}
	rows, err := db.Query(
		`SELECT e.id, e.src_id, e.rel, e.dst_id, e.weight, e.reason, e.source, e.session_id, e.created_at,
		        s.scope, s.key, s.kind, s.summary, s.origin_path,
		        d.scope, d.key, d.kind, d.summary, d.origin_path
		 FROM memory_edges e
		 JOIN memory_nodes s ON s.id = e.src_id
		 JOIN memory_nodes d ON d.id = e.dst_id
		 WHERE e.src_id IN (`+inClause+`) AND e.dst_id IN (`+inClause+`)`+relClause+`
		 ORDER BY e.id DESC`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	edges := []EdgeView{}
	for rows.Next() {
		var ev EdgeView
		if sErr := rows.Scan(
			&ev.ID, &ev.SrcID, &ev.Rel, &ev.DstID, &ev.Weight, &ev.Reason, &ev.Source, &ev.SessionID, &ev.CreatedAt,
			&ev.SrcScope, &ev.SrcKey, &ev.SrcKind, &ev.SrcSummary, &ev.SrcOriginPath,
			&ev.DstScope, &ev.DstKey, &ev.DstKind, &ev.DstSummary, &ev.DstOriginPath,
		); sErr != nil {
			return nil, sErr
		}
		edges = append(edges, ev)
	}
	return edges, rows.Err()
}

// GetSubgraph returns nodes, edges, and pinned contradictions matching filter for graph UI or MCP traversal.
func (s *Store) GetSubgraph(f GraphFilter) (SubgraphResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return SubgraphResult{}, err
	}
	now := s.now()
	limit := clampLimit(f.Limit, 120)

	var nodes []Item
	if strings.TrimSpace(f.CenterScope) != "" && strings.TrimSpace(f.CenterKey) != "" {
		nodes, err = s.fetchCenteredSubgraphNodesLocked(db, f, limit, now)
	} else {
		nodes, err = fetchFilteredSubgraphNodesLocked(db, f, limit, now)
	}
	if err != nil {
		return SubgraphResult{}, err
	}
	edges, err := fetchSubgraphEdgesLocked(db, nodes, f.Rel)
	if err != nil {
		return SubgraphResult{}, err
	}
	contradictions, err := listPinnedContradictionsLocked(db)
	if err != nil {
		return SubgraphResult{}, err
	}
	return SubgraphResult{
		Nodes:          nodes,
		Edges:          edges,
		Contradictions: contradictions,
	}, nil
}

func fetchNodesByIDsLocked(db *sql.DB, ids []int64, now ...any) ([]Item, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := strings.Repeat(",?", len(ids))[1:]
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	return queryItems(db, "SELECT "+itemSelectCols+" FROM memory_nodes m WHERE m.id IN ("+ph+")", args, false, extractNow(now...))
}

// WikiResourceKey converts a vault-relative markdown path into a stable memory node key.
func WikiResourceKey(relPath string) string {
	clean := strings.Trim(strings.TrimSpace(relPath), "/")
	clean = strings.TrimPrefix(clean, "wiki/")
	clean = strings.TrimSuffix(clean, ".md")
	return NormalizeSlug(clean, 80)
}

// SyncWikiResource deterministically mirrors one wiki/*.md page as a resource node and syncs its [[wikilink]] edges.
func (s *Store) SyncWikiResource(p WikiResourceParams) (Item, error) {
	wikiID := cmp.Or(NormalizeSlug(p.WikiID, 40), "agent")
	scope := "wiki:" + wikiID
	key := WikiResourceKey(p.RelPath)
	if key == "" {
		return Item{}, newMemoryErr("invalid wiki resource path", 400)
	}
	title := cmp.Or(strings.TrimSpace(p.Title), key)
	summary := DeriveSummary(cmp.Or(p.Summary, title), title)
	body := summary
	if p.RelPath != "" {
		body = fmt.Sprintf("%s\n\nWiki page: `%s`", summary, strings.TrimSpace(p.RelPath))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Item{}, err
	}
	tx, err := db.Begin()
	if err != nil {
		return Item{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ur, err := upsertTx(tx, UpsertParams{
		Scope:       scope,
		Key:         key,
		Kind:        "resource",
		Status:      "active",
		Summary:     summary,
		Body:        body,
		Source:      "wiki_sync",
		OriginPath:  strings.TrimSpace(p.RelPath),
		SourceMtime: p.SourceMtime,
		Reason:      "wiki_sync",
	}, s.now())
	if err != nil {
		return Item{}, err
	}

	// Replace deterministic wiki_sync outgoing edges for this resource node.
	if _, err := tx.Exec(`DELETE FROM memory_edges WHERE src_id = ? AND source = 'wiki_sync'`, ur.Item.ID); err != nil {
		return Item{}, err
	}
	now := registry.NowISO()
	for _, targetPath := range p.Links {
		tKey := WikiResourceKey(targetPath)
		if tKey == "" || tKey == key {
			continue
		}
		dst, _ := getByScopeKey(tx, scope, tKey)
		if dst == nil {
			// Ensure placeholder resource node exists so forward [[wikilinks]] connect cleanly.
			placeholder, pErr := upsertTx(tx, UpsertParams{
				Scope:      scope,
				Key:        tKey,
				Kind:       "resource",
				Status:     "active",
				Summary:    tKey,
				Body:       fmt.Sprintf("Wiki page: `%s`", strings.TrimSpace(targetPath)),
				Source:     "wiki_sync",
				OriginPath: strings.TrimSpace(targetPath),
				Reason:     "wiki_link_placeholder",
			}, s.now())
			if pErr != nil {
				continue
			}
			dst = &placeholder.Item
		}
		_, _ = upsertEdgeTx(tx, ur.Item.ID, "references", dst.ID, 1.0, "wikilink", "wiki_sync", "", now)
	}
	for _, srcPath := range p.Sources {
		tKey := WikiResourceKey(srcPath)
		if tKey == "" || tKey == key {
			continue
		}
		dst, _ := getByScopeKey(tx, scope, tKey)
		if dst == nil {
			continue
		}
		_, _ = upsertEdgeTx(tx, ur.Item.ID, "derived_from", dst.ID, 1.0, "frontmatter_source", "wiki_sync", "", now)
	}

	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	if ur.Action == "created" || ur.Action == "updated" {
		s.invalidateVectorCache()
	}
	return ur.Item, nil
}

func findMissingWikiIDsLocked(db *sql.DB, scope string, presentKeys map[string]bool) ([]int64, error) {
	rows, err := db.Query(`SELECT id, key FROM memory_nodes WHERE scope = ? AND kind = 'resource' AND source = 'wiki_sync' AND status = 'active'`, scope)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var missing []int64
	for rows.Next() {
		var id int64
		var k string
		if err := rows.Scan(&id, &k); err != nil {
			return nil, err
		}
		if !presentKeys[k] {
			missing = append(missing, id)
		}
	}
	return missing, rows.Err()
}

// ArchiveMissingWikiResources archives wiki_sync resource nodes in wikiScope whose keys are no longer on disk.
func (s *Store) ArchiveMissingWikiResources(wikiID string, presentKeys map[string]bool) (int, error) {
	scope := "wiki:" + cmp.Or(NormalizeSlug(wikiID, 40), "agent")
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return 0, err
	}
	missing, err := findMissingWikiIDsLocked(db, scope, presentKeys)
	if err != nil {
		return 0, err
	}
	if len(missing) == 0 {
		return 0, nil
	}
	now := registry.NowISO()
	for _, id := range missing {
		_, _ = db.Exec(`UPDATE memory_nodes SET status = 'archived', revision = revision + 1, updated_at = ? WHERE id = ?`, now, id)
	}
	s.invalidateVectorCache()
	return len(missing), nil
}
