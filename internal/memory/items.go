package memory

import (
	"cmp"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const itemSelectCols = `m.id, m.scope, m.key, m.kind, m.status, m.summary, m.body,
  m.content_hash, m.pinned, m.strength, m.stability_days, m.access_count, m.last_accessed_at,
  m.valid_until, m.source, m.device, m.harness, m.session_id, m.origin_path,
  m.revision, m.created_at, m.updated_at, m.source_mtime,
  (SELECT COUNT(*) FROM memory_evidence e WHERE e.memory_id = m.id),
  (SELECT COUNT(*) FROM memory_edges ed WHERE ed.src_id = m.id OR ed.dst_id = m.id)`

func extractNow(args ...any) time.Time {
	for _, a := range args {
		if t, ok := a.(time.Time); ok && !t.IsZero() {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func scanItem(scanner interface{ Scan(...any) error }, withScore bool, now ...any) (*Item, error) {
	var it Item
	var pinnedInt int
	dest := []any{
		&it.ID, &it.Scope, &it.Key, &it.Kind, &it.Status, &it.Summary, &it.Body,
		&it.ContentHash, &pinnedInt, &it.Strength, &it.StabilityDays, &it.AccessCount, &it.LastAccessedAt,
		&it.ValidUntil, &it.Source, &it.Device, &it.Harness, &it.SessionID, &it.OriginPath,
		&it.Revision, &it.CreatedAt, &it.UpdatedAt, &it.SourceMtime,
		&it.EvidenceCount, &it.EdgeCount,
	}
	if withScore {
		dest = append(dest, &it.Score)
	}
	if err := scanner.Scan(dest...); err != nil {
		if isErrNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	it.Pinned = pinnedInt != 0
	it.Activation = ComputeActivation(it.Strength, it.StabilityDays, it.LastAccessedAt, it.ValidUntil, it.Pinned, it.Kind, extractNow(now...))
	return &it, nil
}

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func getByScopeKey(qr queryRower, scope, key string) (*Item, error) {
	return scanItem(qr.QueryRow(
		"SELECT "+itemSelectCols+" FROM memory_nodes m WHERE m.scope = ? AND m.key = ?",
		scope, key,
	), false)
}

func getByID(qr queryRower, id int64) (*Item, error) {
	return scanItem(qr.QueryRow(
		"SELECT "+itemSelectCols+" FROM memory_nodes m WHERE m.id = ?",
		id,
	), false)
}

func isBackupSource(src string) bool {
	return src == "claude_backup" || src == "codex_backup" || src == "harvest"
}

func parseFlexTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func isOlderMtime(incoming, existing string) bool {
	if incoming == "" || existing == "" {
		return false
	}
	t1, err1 := parseFlexTime(incoming)
	t2, err2 := parseFlexTime(existing)
	if err1 == nil && err2 == nil {
		return t1.Before(t2)
	}
	return incoming < existing
}

func insertRevisionTx(tx *sql.Tx, memID int64, scope, key string, rev int, kind, status string, pinned bool, summary, body, source, device, harness, sessionID, reason, now string) error {
	_, err := tx.Exec(
		`INSERT INTO memory_revisions
		 (memory_id, scope, key, revision, kind, status, pinned, summary, body, source, device, harness, session_id, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		memID, scope, key, rev, kind, status, boolToInt(pinned), summary, body, source, device, harness, sessionID, reason, now,
	)
	return err
}

func normalizeUpsert(p UpsertParams, existing *Item) (UpsertParams, error) {
	scope, err := NormalizeScope(p.Scope)
	if err != nil {
		return p, err
	}
	key, err := NormalizeKey(p.Key)
	if err != nil {
		return p, err
	}
	rawKind := p.Kind
	if rawKind == "" && existing != nil {
		rawKind = existing.Kind
	}
	kind, err := NormalizeKind(rawKind)
	if err != nil {
		return p, err
	}
	status, err := NormalizeStatus(p.Status)
	if err != nil {
		return p, err
	}
	body := strings.TrimSpace(p.Body)
	if body == "" {
		return p, newMemoryErr("body is required", 400)
	}
	if len(body) > MaxBodyBytes {
		return p, newMemoryErr(fmt.Sprintf("body exceeds %d bytes", MaxBodyBytes), 400)
	}
	p.Scope = scope
	p.Key = key
	p.Kind = kind
	p.Status = status
	p.Body = body
	p.Summary = DeriveSummary(p.Summary, body)
	p.Source = cmp.Or(strings.TrimSpace(p.Source), "fleet")
	p.ValidUntil = strings.TrimSpace(p.ValidUntil)
	return p, nil
}

func checkExpectedRevision(scope, key string, expected *int, existing *Item) error {
	if expected == nil {
		return nil
	}
	if existing == nil && *expected > 0 {
		return newConflictErr(scope, key, *expected, 0, "")
	}
	if existing != nil && existing.Revision != *expected {
		return newConflictErr(scope, key, *expected, existing.Revision, existing.UpdatedAt)
	}
	return nil
}

func attachLinksTx(tx *sql.Tx, srcID int64, defaultScope string, links []EdgeInput, source, sessionID, now string) error {
	for _, lk := range links {
		if strings.TrimSpace(lk.TargetKey) == "" || strings.TrimSpace(lk.Rel) == "" {
			continue
		}
		ts, err := NormalizeScope(cmp.Or(lk.TargetScope, defaultScope))
		if err != nil {
			return err
		}
		tk, err := NormalizeKey(lk.TargetKey)
		if err != nil {
			return err
		}
		dst, err := getByScopeKey(tx, ts, tk)
		if err != nil {
			return err
		}
		if dst == nil || dst.ID == srcID {
			continue
		}
		if _, err := upsertEdgeTx(tx, srcID, lk.Rel, dst.ID, lk.Weight, lk.Reason, source, sessionID, now); err != nil {
			return err
		}
	}
	return nil
}

func backupSkipAction(existing *Item, p UpsertParams, hash string) (string, bool) {
	if existing == nil || !isBackupSource(p.Source) {
		return "", false
	}
	if existing.Pinned || existing.ContentHash == hash {
		return "unchanged", true
	}
	if isOlderMtime(p.SourceMtime, existing.SourceMtime) {
		return "stale", true
	}
	return "", false
}

func isUnchangedUpsert(existing *Item, p UpsertParams, pinned bool, validUntil string) bool {
	if existing == nil {
		return false
	}
	return existing.Kind == p.Kind && existing.Status == p.Status &&
		existing.Summary == p.Summary && existing.Body == p.Body &&
		existing.Pinned == pinned && existing.ValidUntil == validUntil &&
		cmp.Or(p.OriginPath, existing.OriginPath) == existing.OriginPath
}

func insertMemoryNodeTx(tx *sql.Tx, p UpsertParams, hash string, pinned bool, validUntil, nowISO string) (int64, error) {
	stab := DefaultStabilityDays(p.Kind)
	res, err := tx.Exec(
		`INSERT INTO memory_nodes
		 (scope, key, kind, status, summary, body, content_hash, pinned, strength, stability_days,
		  access_count, last_accessed_at, valid_until, source, device, harness, session_id, origin_path,
		  revision, created_at, updated_at, source_mtime)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1.0, ?, 0, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		p.Scope, p.Key, p.Kind, p.Status, p.Summary, p.Body, hash, boolToInt(pinned),
		stab, nowISO, validUntil, p.Source, p.Device, p.Harness, p.SessionID, p.OriginPath,
		nowISO, nowISO, p.SourceMtime,
	)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, nil
}

func updateMemoryNodeTx(tx *sql.Tx, existing *Item, p UpsertParams, hash string, pinned bool, validUntil, nowISO string) (int, error) {
	rev := existing.Revision + 1
	nextStab := existing.StabilityDays
	if nextStab <= 0 || existing.Kind != p.Kind {
		nextStab = max(nextStab, DefaultStabilityDays(p.Kind))
	}
	nextStrength := max(existing.Strength, 0.85)
	if p.Status == "active" {
		nextStrength = 1.0
	}
	res, err := tx.Exec(
		`UPDATE memory_nodes
		 SET kind = ?, status = ?, summary = ?, body = ?, content_hash = ?,
		     pinned = ?, strength = ?, stability_days = ?, last_accessed_at = ?, valid_until = ?,
		     source = ?, device = ?, harness = ?, session_id = ?, origin_path = ?,
		     revision = ?, updated_at = ?, source_mtime = ?,
		     embedding = NULL, embedding_model = ''
		 WHERE id = ? AND revision = ?`,
		p.Kind, p.Status, p.Summary, p.Body, hash,
		boolToInt(pinned), nextStrength, nextStab, nowISO, validUntil,
		p.Source, p.Device, p.Harness, p.SessionID, cmp.Or(p.OriginPath, existing.OriginPath),
		rev, nowISO, cmp.Or(p.SourceMtime, existing.SourceMtime), existing.ID, existing.Revision,
	)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, newConflictErr(p.Scope, p.Key, 0, existing.Revision, existing.UpdatedAt)
	}
	return rev, nil
}

func upsertTx(tx *sql.Tx, p UpsertParams, nowTime time.Time) (UpsertResult, error) {
	scope, err := NormalizeScope(p.Scope)
	if err != nil {
		return UpsertResult{}, err
	}
	key, err := NormalizeKey(p.Key)
	if err != nil {
		return UpsertResult{}, err
	}
	existing, err := getByScopeKey(tx, scope, key)
	if err != nil {
		return UpsertResult{}, err
	}
	p, err = normalizeUpsert(p, existing)
	if err != nil {
		return UpsertResult{}, err
	}
	hash := ContentHash(p.Summary, p.Body)
	if act, skip := backupSkipAction(existing, p, hash); skip {
		return UpsertResult{Item: *existing, Action: act}, nil
	}
	if err := checkExpectedRevision(scope, key, p.ExpectedRevision, existing); err != nil {
		return UpsertResult{}, err
	}

	pinned := existing != nil && existing.Pinned
	if p.Pinned != nil {
		pinned = *p.Pinned
	}
	validUntil := p.ValidUntil
	if validUntil == "" && existing != nil {
		validUntil = existing.ValidUntil
	}

	nowISO := nowTime.UTC().Format(time.RFC3339)
	if isUnchangedUpsert(existing, p, pinned, validUntil) {
		if err := attachLinksTx(tx, existing.ID, p.Scope, p.Links, p.Source, p.SessionID, nowISO); err != nil {
			return UpsertResult{}, err
		}
		if saved, _ := getByID(tx, existing.ID); saved != nil {
			return UpsertResult{Item: *saved, Action: "unchanged"}, nil
		}
		return UpsertResult{Item: *existing, Action: "unchanged"}, nil
	}

	action := "created"
	rev := 1
	var memID int64
	if existing == nil {
		memID, err = insertMemoryNodeTx(tx, p, hash, pinned, validUntil, nowISO)
	} else {
		action = "updated"
		memID = existing.ID
		rev, err = updateMemoryNodeTx(tx, existing, p, hash, pinned, validUntil, nowISO)
	}
	if err != nil {
		return UpsertResult{}, err
	}

	reason := cmp.Or(p.Reason, action)
	if err := insertRevisionTx(tx, memID, p.Scope, p.Key, rev, p.Kind, p.Status, pinned, p.Summary, p.Body, p.Source, p.Device, p.Harness, p.SessionID, reason, nowISO); err != nil {
		return UpsertResult{}, err
	}
	if err := attachLinksTx(tx, memID, p.Scope, p.Links, p.Source, p.SessionID, nowISO); err != nil {
		return UpsertResult{}, err
	}

	saved, err := getByID(tx, memID)
	if err != nil {
		return UpsertResult{}, err
	}
	if saved == nil {
		return UpsertResult{}, newMemoryErr("memory missing after upsert", 500)
	}
	saved.Activation = ComputeActivation(saved.Strength, saved.StabilityDays, saved.LastAccessedAt, saved.ValidUntil, saved.Pinned, saved.Kind, nowTime)
	return UpsertResult{Item: *saved, Action: action}, nil
}

func (s *Store) upsertLocked(db *sql.DB, p UpsertParams) (UpsertResult, error) {
	tx, err := db.Begin()
	if err != nil {
		return UpsertResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := upsertTx(tx, p, s.now())
	if err != nil {
		return UpsertResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return UpsertResult{}, err
	}
	if res.Action == "created" || res.Action == "updated" {
		s.invalidateVectorCache()
	}
	return res, nil
}

// Upsert creates or updates a memory node directly (zero approval gates) and records a revision snapshot.
func (s *Store) Upsert(p UpsertParams) (UpsertResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return UpsertResult{}, err
	}
	return s.upsertLocked(db, p)
}

// SyncBatch applies a batch of harvested/synced upserts up to MaxSyncBatch items in one transaction.
func (s *Store) SyncBatch(device string, items []UpsertParams) (SyncBatchResult, error) {
	if len(items) > MaxSyncBatch {
		return SyncBatchResult{}, newMemoryErr(fmt.Sprintf("batch exceeds %d items", MaxSyncBatch), 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return SyncBatchResult{}, err
	}
	tx, err := db.Begin()
	if err != nil {
		return SyncBatchResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	nowTime := s.now()
	var res SyncBatchResult
	for _, it := range items {
		if device != "" {
			it.Device = device
		}
		if it.Source == "" {
			it.Source = "harvest"
		}
		ur, uErr := upsertTx(tx, it, nowTime)
		if uErr != nil {
			return SyncBatchResult{}, uErr
		}
		switch ur.Action {
		case "created":
			res.Created++
		case "updated":
			res.Updated++
		case "unchanged":
			res.Unchanged++
		case "stale":
			res.Stale++
		}
	}
	if err := tx.Commit(); err != nil {
		return SyncBatchResult{}, err
	}
	if res.Created > 0 || res.Updated > 0 {
		s.invalidateVectorCache()
	}
	return res, nil
}

// Get retrieves a memory node with its graph edges, evidence spans, recent usage, and optional revision history.
func (s *Store) Get(scope, key string, includeHistory bool) (ItemDetail, error) {
	normScope, err := NormalizeScope(scope)
	if err != nil {
		return ItemDetail{}, err
	}
	normKey, err := NormalizeKey(key)
	if err != nil {
		return ItemDetail{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return ItemDetail{}, err
	}
	it, err := getByScopeKey(db, normScope, normKey)
	if err != nil {
		return ItemDetail{}, err
	}
	if it == nil {
		return ItemDetail{}, newMemoryErr(fmt.Sprintf("memory %s/%s not found", normScope, normKey), 404)
	}
	it.Activation = ComputeActivation(it.Strength, it.StabilityDays, it.LastAccessedAt, it.ValidUntil, it.Pinned, it.Kind, s.now())
	edges, err := listEdgesForNodeLocked(db, it.ID)
	if err != nil {
		return ItemDetail{}, err
	}
	ev, err := listEvidenceByMemoryIDLocked(db, it.ID, 0, 20)
	if err != nil {
		return ItemDetail{}, err
	}
	usage, err := listUsageLocked(db, it.ID, 15)
	if err != nil {
		return ItemDetail{}, err
	}
	detail := ItemDetail{
		Item:        *it,
		Edges:       edges,
		Evidence:    ev,
		RecentUsage: usage,
	}
	if includeHistory {
		hist, err := s.historyLocked(db, normScope, normKey, 20)
		if err != nil {
			return ItemDetail{}, err
		}
		detail.History = hist
	}
	return detail, nil
}

// GetByID retrieves a memory node by numeric ID, or nil if missing.
func (s *Store) GetByID(id int64) (*Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	return getByID(db, id)
}

// Delete soft-archives (or hard-deletes) a memory node by scope and key.
func (s *Store) Delete(scope, key string, hard bool, device, harness, sessionID, reason string) error {
	normScope, err := NormalizeScope(scope)
	if err != nil {
		return err
	}
	normKey, err := NormalizeKey(key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	existing, err := getByScopeKey(db, normScope, normKey)
	if err != nil {
		return err
	}
	if existing == nil {
		return newMemoryErr(fmt.Sprintf("memory %s/%s not found", normScope, normKey), 404)
	}
	now := registry.NowISO()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if hard {
		if err := insertRevisionTx(tx, existing.ID, existing.Scope, existing.Key, existing.Revision+1, existing.Kind, "deleted", existing.Pinned, existing.Summary, existing.Body, "human", device, harness, sessionID, cmp.Or(reason, "hard_delete"), now); err != nil {
			return err
		}
		_, _ = tx.Exec("DELETE FROM memory_evidence WHERE memory_id = ?", existing.ID)
		if _, err := tx.Exec("DELETE FROM memory_nodes WHERE id = ?", existing.ID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.invalidateVectorCache()
		return nil
	}

	rev := existing.Revision + 1
	src := "fleet"
	if harness == "" || harness == "cli" {
		src = "human"
	}
	if _, err := tx.Exec(
		"UPDATE memory_nodes SET status = 'archived', pinned = 0, revision = ?, updated_at = ? WHERE id = ?",
		rev, now, existing.ID,
	); err != nil {
		return err
	}
	if err := insertRevisionTx(tx, existing.ID, existing.Scope, existing.Key, rev, existing.Kind, "archived", false, existing.Summary, existing.Body, src, device, harness, sessionID, cmp.Or(reason, "archived"), now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateVectorCache()
	return nil
}

// SetPinned toggles the pinned guardrail on a memory node.
func (s *Store) SetPinned(scope, key string, pinned bool, device, reason string) (Item, error) {
	ns, err := NormalizeScope(scope)
	if err != nil {
		return Item{}, err
	}
	nk, err := NormalizeKey(key)
	if err != nil {
		return Item{}, err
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

	existing, err := getByScopeKey(tx, ns, nk)
	if err != nil {
		return Item{}, err
	}
	if existing == nil {
		return Item{}, newMemoryErr(fmt.Sprintf("memory %s/%s not found", ns, nk), 404)
	}
	now := registry.NowISO()
	rev := existing.Revision + 1
	nextStatus := existing.Status
	if pinned && nextStatus == "dormant" {
		nextStatus = "active"
	}
	if _, err := tx.Exec(
		`UPDATE memory_nodes SET pinned = ?, status = ?, strength = CASE WHEN ? != 0 THEN 1.0 ELSE strength END, revision = ?, updated_at = ? WHERE id = ?`,
		boolToInt(pinned), nextStatus, boolToInt(pinned), rev, now, existing.ID,
	); err != nil {
		return Item{}, err
	}
	defaultReason := "unpinned"
	if pinned {
		defaultReason = "pinned"
	}
	if err := insertRevisionTx(tx, existing.ID, ns, nk, rev, existing.Kind, nextStatus, pinned, existing.Summary, existing.Body, "human", device, "", "", cmp.Or(reason, defaultReason), now); err != nil {
		return Item{}, err
	}
	saved, err := getByID(tx, existing.ID)
	if err != nil {
		return Item{}, err
	}
	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	return *saved, nil
}

// MoveScope moves a memory node to a new scope (copy + archive old + supersedes edge).
func (s *Store) MoveScope(fromScope, fromKey, toScope, toKey, device string) (Item, error) {
	fs, err := NormalizeScope(fromScope)
	if err != nil {
		return Item{}, err
	}
	fk, err := NormalizeKey(fromKey)
	if err != nil {
		return Item{}, err
	}
	ts, err := NormalizeScope(toScope)
	if err != nil {
		return Item{}, err
	}
	tk, err := NormalizeKey(cmp.Or(toKey, fk))
	if err != nil {
		return Item{}, err
	}
	if fs == ts && fk == tk {
		det, gErr := s.Get(fs, fk, false)
		return det.Item, gErr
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

	src, err := getByScopeKey(tx, fs, fk)
	if err != nil {
		return Item{}, err
	}
	if src == nil {
		return Item{}, newMemoryErr(fmt.Sprintf("memory %s/%s not found", fs, fk), 404)
	}
	nowTime := s.now()
	nowISO := nowTime.Format(time.RFC3339)
	pin := src.Pinned
	ur, err := upsertTx(tx, UpsertParams{
		Scope:      ts,
		Key:        tk,
		Kind:       src.Kind,
		Status:     "active",
		Summary:    src.Summary,
		Body:       src.Body,
		Pinned:     &pin,
		ValidUntil: src.ValidUntil,
		Source:     "human",
		Device:     device,
		OriginPath: src.OriginPath,
		Reason:     fmt.Sprintf("moved_from_%s/%s", fs, fk),
	}, nowTime)
	if err != nil {
		return Item{}, err
	}
	if _, err := tx.Exec(`UPDATE memory_nodes SET status = 'superseded', pinned = 0, revision = revision + 1, updated_at = ? WHERE id = ?`, nowISO, src.ID); err != nil {
		return Item{}, err
	}
	_ = insertRevisionTx(tx, src.ID, fs, fk, src.Revision+1, src.Kind, "superseded", false, src.Summary, src.Body, "human", device, "", "", fmt.Sprintf("moved_to_%s/%s", ts, tk), nowISO)
	_, _ = upsertEdgeTx(tx, ur.Item.ID, "supersedes", src.ID, 1.0, "scope_move", "human", "", nowISO)
	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	s.invalidateVectorCache()
	return ur.Item, nil
}

func (s *Store) historyLocked(db *sql.DB, scope, key string, limit int) ([]Revision, error) {
	limit = clampLimit(limit, 30)
	var rows *sql.Rows
	var err error
	if scope != "" && key != "" {
		rows, err = db.Query(
			`SELECT id, memory_id, scope, key, revision, kind, status, pinned, summary, body, source, device, harness, session_id, reason, created_at
			 FROM memory_revisions WHERE scope = ? AND key = ? ORDER BY revision DESC, id DESC LIMIT ?`,
			scope, key, limit,
		)
	} else {
		rows, err = db.Query(
			`SELECT id, memory_id, scope, key, revision, kind, status, pinned, summary, body, source, device, harness, session_id, reason, created_at
			 FROM memory_revisions ORDER BY id DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Revision{}
	for rows.Next() {
		var r Revision
		var pinnedInt int
		if err := rows.Scan(
			&r.ID, &r.MemoryID, &r.Scope, &r.Key, &r.Revision, &r.Kind, &r.Status, &pinnedInt,
			&r.Summary, &r.Body, &r.Source, &r.Device, &r.Harness, &r.SessionID, &r.Reason, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		r.Pinned = pinnedInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// History returns revision entries for one key or recent revisions across the store.
func (s *Store) History(scope, key string, limit int) ([]Revision, error) {
	var ns, nk string
	if scope != "" || key != "" {
		var err error
		if ns, err = NormalizeScope(scope); err != nil {
			return nil, err
		}
		if nk, err = NormalizeKey(key); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	return s.historyLocked(db, ns, nk, limit)
}

// Revert restores a memory node from a historical revision (1-click undo safety net).
func (s *Store) Revert(scope, key string, revision int, device string) (Item, error) {
	ns, err := NormalizeScope(scope)
	if err != nil {
		return Item{}, err
	}
	nk, err := NormalizeKey(key)
	if err != nil {
		return Item{}, err
	}
	if revision <= 0 {
		return Item{}, newMemoryErr("revision must be positive", 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Item{}, err
	}

	var rev Revision
	var pinnedInt int
	err = db.QueryRow(
		`SELECT id, memory_id, scope, key, revision, kind, status, pinned, summary, body
		 FROM memory_revisions WHERE scope = ? AND key = ? AND revision = ? ORDER BY id DESC LIMIT 1`,
		ns, nk, revision,
	).Scan(&rev.ID, &rev.MemoryID, &rev.Scope, &rev.Key, &rev.Revision, &rev.Kind, &rev.Status, &pinnedInt, &rev.Summary, &rev.Body)
	if isErrNoRows(err) {
		return Item{}, newMemoryErr(fmt.Sprintf("revision %d of %s/%s not found", revision, ns, nk), 404)
	}
	if err != nil {
		return Item{}, err
	}
	status := rev.Status
	if status == "deleted" {
		status = "active"
	}
	pin := pinnedInt != 0
	ur, err := s.upsertLocked(db, UpsertParams{
		Scope:   ns,
		Key:     nk,
		Kind:    rev.Kind,
		Status:  status,
		Pinned:  &pin,
		Summary: rev.Summary,
		Body:    rev.Body,
		Source:  "human",
		Device:  device,
		Reason:  fmt.Sprintf("revert_to_r%d", revision),
	})
	if err != nil {
		return Item{}, err
	}
	return ur.Item, nil
}

// SetEmbedding stores an L2-normalized embedding blob and model tag for memory id.
func (s *Store) SetEmbedding(id int64, model string, blob []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE memory_nodes SET embedding = ?, embedding_model = ? WHERE id = ?`, blob, model, id); err != nil {
		return err
	}
	s.invalidateVectorCache()
	return nil
}

// ListNeedingEmbedding returns up to limit active/dormant nodes missing an embedding for model.
func (s *Store) ListNeedingEmbedding(model string, limit int) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit, 32)
	q := `SELECT ` + itemSelectCols + ` FROM memory_nodes m
		WHERE m.status IN ('active', 'dormant') AND (m.embedding IS NULL OR m.embedding_model != ?)
		ORDER BY m.pinned DESC, m.updated_at DESC, m.id DESC LIMIT ?`
	return queryItems(db, q, []any{model, limit}, false, s.now())
}

// EmbeddingCounts returns (embeddedForModel, pendingForModel, totalSearchable) across active+dormant nodes.
func (s *Store) EmbeddingCounts(model string) (embedded, pending, total int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return 0, 0, 0, err
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM memory_nodes WHERE status IN ('active', 'dormant')`).Scan(&total); err != nil {
		return 0, 0, 0, err
	}
	if strings.TrimSpace(model) == "" {
		return 0, total, total, nil
	}
	if err = db.QueryRow(
		`SELECT COUNT(*) FROM memory_nodes WHERE status IN ('active', 'dormant') AND embedding IS NOT NULL AND embedding_model = ?`,
		model,
	).Scan(&embedded); err != nil {
		return 0, 0, 0, err
	}
	pending = max(total-embedded, 0)
	return embedded, pending, total, nil
}
