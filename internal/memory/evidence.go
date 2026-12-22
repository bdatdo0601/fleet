package memory

import (
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	metaKeyMemoryEnabled    = "memory_enabled"
	metaKeyAgentReadEnabled = "agent_read_enabled"
	maxEvidenceExcerptBytes = 1000
	maxBulkItems            = 100
)

// ConflictError reports an optimistic concurrency (revision CAS) mismatch (HTTP 409).
type ConflictError struct {
	Scope           string `json:"scope"`
	Key             string `json:"key"`
	ExpectedRev     int    `json:"expected_revision"`
	CurrentRevision int    `json:"current_revision"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("revision conflict for %s/%s: expected %d, current is %d", e.Scope, e.Key, e.ExpectedRev, e.CurrentRevision)
}

// HTTPStatus returns 409 Conflict.
func (e *ConflictError) HTTPStatus() int { return 409 }

// ErrorPayload returns the structured JSON body for HTTP 409 conflict responses.
func (e *ConflictError) ErrorPayload() map[string]any {
	return map[string]any{
		"error":             e.Error(),
		"code":              "revision_conflict",
		"scope":             e.Scope,
		"key":               e.Key,
		"expected_revision": e.ExpectedRev,
		"current_revision":  e.CurrentRevision,
		"updated_at":        e.UpdatedAt,
	}
}

func newConflictErr(scope, key string, expected, current int, updatedAt string) *ConflictError {
	return &ConflictError{
		Scope:           scope,
		Key:             key,
		ExpectedRev:     expected,
		CurrentRevision: current,
		UpdatedAt:       updatedAt,
	}
}

// Policy controls whether long-term memory is active and readable by agents/assistants.
type Policy struct {
	Enabled          bool `json:"enabled"`
	AgentReadEnabled bool `json:"agent_read_enabled"`
}

// Evidence binds a memory revision to a verified source span.
type Evidence struct {
	ID            int64  `json:"id"`
	MemoryID      int64  `json:"memory_id"`
	Revision      int    `json:"revision"`
	SourceKind    string `json:"source_kind"` // assistant_topic | agent_session | vault_file | manual
	ChannelID     string `json:"channel_id,omitempty"`
	TopicID       string `json:"topic_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	AfterSeq      int64  `json:"after_seq,omitempty"`
	ThroughSeq    int64  `json:"through_seq,omitempty"`
	Excerpt       string `json:"excerpt,omitempty"`
	ExcerptSHA256 string `json:"excerpt_sha256,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// AddEvidenceParams specifies a source span to attach to a memory entry.
type AddEvidenceParams struct {
	Revision   int    `json:"revision,omitempty"`
	SourceKind string `json:"source_kind"`
	ChannelID  string `json:"channel_id,omitempty"`
	TopicID    string `json:"topic_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	AfterSeq   int64  `json:"after_seq,omitempty"`
	ThroughSeq int64  `json:"through_seq,omitempty"`
	Excerpt    string `json:"excerpt,omitempty"`
}

// ScopeKey identifies one memory entry by (scope, key).
type ScopeKey struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
}

// BulkActionResult summarizes a bulk memory mutation.
type BulkActionResult struct {
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors,omitempty"`
}

// ReconcileWrite describes one extracted memory upsert plus optional verified evidence spans.
type ReconcileWrite struct {
	Scope            string              `json:"scope"`
	Key              string              `json:"key"`
	Kind             string              `json:"kind"`
	Tier             string              `json:"tier,omitempty"`
	Status           string              `json:"status,omitempty"`
	Summary          string              `json:"summary"`
	Body             string              `json:"body"`
	Source           string              `json:"source,omitempty"`
	Reason           string              `json:"reason,omitempty"`
	ExpectedRevision *int                `json:"expected_revision,omitempty"`
	Evidence         []AddEvidenceParams `json:"evidence,omitempty"`
}

// ReconcileItemResult reports the outcome of one reconciled write.
type ReconcileItemResult struct {
	Scope    string `json:"scope"`
	Key      string `json:"key"`
	Action   string `json:"action"`
	Revision int    `json:"revision,omitempty"`
	Queued   bool   `json:"queued,omitempty"`
	Error    string `json:"error,omitempty"`
}

func parseBoolMeta(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return def
	}
}

func getPolicyLocked(db *sql.DB) Policy {
	pol := Policy{Enabled: true, AgentReadEnabled: true}
	rows, err := db.Query(`SELECT key, value FROM memory_meta WHERE key IN (?, ?)`, metaKeyMemoryEnabled, metaKeyAgentReadEnabled)
	if err != nil {
		return pol
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) != nil {
			continue
		}
		switch k {
		case metaKeyMemoryEnabled:
			pol.Enabled = parseBoolMeta(v, true)
		case metaKeyAgentReadEnabled:
			pol.AgentReadEnabled = parseBoolMeta(v, true)
		}
	}
	if err := rows.Err(); err != nil {
		return pol
	}
	return pol
}

// GetPolicy returns the current memory policy flags.
func (s *Store) GetPolicy() (Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Policy{}, err
	}
	return getPolicyLocked(db), nil
}

// SetPolicy updates memory_enabled and agent_read_enabled flags.
func (s *Store) SetPolicy(enabled, agentReadEnabled bool) (Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Policy{}, err
	}
	ev := "false"
	if enabled {
		ev = "true"
	}
	av := "false"
	if agentReadEnabled {
		av = "true"
	}
	tx, err := db.Begin()
	if err != nil {
		return Policy{}, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, pair := range [][2]string{{metaKeyMemoryEnabled, ev}, {metaKeyAgentReadEnabled, av}} {
		if _, err := tx.Exec(
			`INSERT INTO memory_meta(key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			pair[0], pair[1],
		); err != nil {
			return Policy{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Policy{}, err
	}
	return Policy{Enabled: enabled, AgentReadEnabled: agentReadEnabled}, nil
}

func normalizeEvidenceSourceKind(raw string) (string, error) {
	sk := strings.ToLower(strings.TrimSpace(raw))
	switch sk {
	case "assistant_topic", "agent_session", "vault_file", "manual":
		return sk, nil
	default:
		return "", newMemoryErr("source_kind must be assistant_topic, agent_session, vault_file, or manual", 400)
	}
}

func insertEvidenceTx(tx *sql.Tx, memID int64, rev int, p AddEvidenceParams, now string) (Evidence, error) {
	sk, err := normalizeEvidenceSourceKind(cmp.Or(p.SourceKind, "manual"))
	if err != nil {
		return Evidence{}, err
	}
	excerpt := strings.TrimSpace(p.Excerpt)
	if len(excerpt) > maxEvidenceExcerptBytes {
		excerpt = truncateUTF8Bytes(excerpt, maxEvidenceExcerptBytes)
	}
	hash := ""
	if excerpt != "" {
		sum := sha256.Sum256([]byte(excerpt))
		hash = hex.EncodeToString(sum[:])
	}
	res, err := tx.Exec(
		`INSERT OR IGNORE INTO memory_evidence
		 (memory_id, revision, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		memID, rev, sk, strings.TrimSpace(p.ChannelID), strings.TrimSpace(p.TopicID),
		strings.TrimSpace(p.SessionID), p.AfterSeq, p.ThroughSeq, excerpt, hash, now,
	)
	if err != nil {
		return Evidence{}, err
	}
	id, _ := res.LastInsertId()
	return Evidence{
		ID:            id,
		MemoryID:      memID,
		Revision:      rev,
		SourceKind:    sk,
		ChannelID:     strings.TrimSpace(p.ChannelID),
		TopicID:       strings.TrimSpace(p.TopicID),
		SessionID:     strings.TrimSpace(p.SessionID),
		AfterSeq:      p.AfterSeq,
		ThroughSeq:    p.ThroughSeq,
		Excerpt:       excerpt,
		ExcerptSHA256: hash,
		CreatedAt:     now,
	}, nil
}

// AddEvidence attaches a verified source span to an existing memory entry.
func (s *Store) AddEvidence(scope, key string, p AddEvidenceParams) (Evidence, error) {
	ns, err := NormalizeScope(scope)
	if err != nil {
		return Evidence{}, err
	}
	nk, err := NormalizeKey(key)
	if err != nil {
		return Evidence{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Evidence{}, err
	}
	tx, err := db.Begin()
	if err != nil {
		return Evidence{}, err
	}
	defer func() { _ = tx.Rollback() }()
	it, err := getByScopeKey(tx, ns, nk)
	if err != nil {
		return Evidence{}, err
	}
	if it == nil {
		return Evidence{}, newMemoryErr(fmt.Sprintf("memory %s/%s not found", ns, nk), 404)
	}
	rev := it.Revision
	if p.Revision > 0 {
		rev = p.Revision
	}
	ev, err := insertEvidenceTx(tx, it.ID, rev, p, registry.NowISO())
	if err != nil {
		return Evidence{}, err
	}
	if err := tx.Commit(); err != nil {
		return Evidence{}, err
	}
	return ev, nil
}

// ListEvidence returns source evidence spans attached to scope/key (optionally filtered by revision).
func (s *Store) ListEvidence(scope, key string, revision, limit int) ([]Evidence, error) {
	ns, err := NormalizeScope(scope)
	if err != nil {
		return nil, err
	}
	nk, err := NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit, 50)
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	it, err := getByScopeKey(db, ns, nk)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, newMemoryErr(fmt.Sprintf("memory %s/%s not found", ns, nk), 404)
	}
	var rows *sql.Rows
	if revision > 0 {
		rows, err = db.Query(
			`SELECT id, memory_id, revision, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at
			 FROM memory_evidence WHERE memory_id = ? AND revision = ? ORDER BY id DESC LIMIT ?`,
			it.ID, revision, limit,
		)
	} else {
		rows, err = db.Query(
			`SELECT id, memory_id, revision, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at
			 FROM memory_evidence WHERE memory_id = ? ORDER BY revision DESC, id DESC LIMIT ?`,
			it.ID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Evidence{}
	for rows.Next() {
		var ev Evidence
		if err := rows.Scan(
			&ev.ID, &ev.MemoryID, &ev.Revision, &ev.SourceKind, &ev.ChannelID, &ev.TopicID,
			&ev.SessionID, &ev.AfterSeq, &ev.ThroughSeq, &ev.Excerpt, &ev.ExcerptSHA256, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) setStatusCAS(scope, key, targetStatus string, expectedRev *int, reason, actor string) (Item, error) {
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
	if expectedRev != nil && existing.Revision != *expectedRev {
		return Item{}, newConflictErr(ns, nk, *expectedRev, existing.Revision, existing.UpdatedAt)
	}
	if existing.Status == targetStatus {
		return *existing, nil
	}
	now := registry.NowISO()
	rev := existing.Revision + 1
	res, err := tx.Exec(
		`UPDATE memories SET status = ?, revision = ?, updated_at = ? WHERE id = ? AND revision = ?`,
		targetStatus, rev, now, existing.ID, existing.Revision,
	)
	if err != nil {
		return Item{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Item{}, newConflictErr(ns, nk, existing.Revision, existing.Revision, existing.UpdatedAt)
	}
	if targetStatus != "active" {
		if _, err := tx.Exec(`DELETE FROM curation_jobs WHERE memory_id = ?`, existing.ID); err != nil {
			return Item{}, err
		}
	}
	src := cmp.Or(strings.TrimSpace(actor), "human")
	if err := insertRevisionTx(tx, existing.ID, ns, nk, rev, existing.Kind, existing.Tier, targetStatus, existing.Summary, existing.Body, src, "", "", "", cmp.Or(strings.TrimSpace(reason), targetStatus), now); err != nil {
		return Item{}, err
	}
	saved, err := getByID(tx, existing.ID)
	if err != nil {
		return Item{}, err
	}
	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	s.invalidateVectorCache()
	return *saved, nil
}

// Suppress hides a memory from normal reads and prompts while keeping its audit trail.
func (s *Store) Suppress(scope, key string, expectedRev *int, reason, actor string) (Item, error) {
	return s.setStatusCAS(scope, key, "suppressed", expectedRev, cmp.Or(reason, "suppressed"), actor)
}

// Unsuppress restores a suppressed or archived memory back to active status.
func (s *Store) Unsuppress(scope, key string, expectedRev *int, reason, actor string) (Item, error) {
	return s.setStatusCAS(scope, key, "active", expectedRev, cmp.Or(reason, "unsuppressed"), actor)
}

// BulkAction applies suppress, archive, promote_always, or move_scope to multiple entries.
func (s *Store) BulkAction(items []ScopeKey, action, targetScope, reason, actor string) (BulkActionResult, error) {
	if len(items) == 0 {
		return BulkActionResult{}, newMemoryErr("items are required", 400)
	}
	if len(items) > maxBulkItems {
		return BulkActionResult{}, newMemoryErr(fmt.Sprintf("bulk action limited to %d items", maxBulkItems), 400)
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if !slices.Contains([]string{"suppress", "archive", "promote_always", "move_scope"}, act) {
		return BulkActionResult{}, newMemoryErr("action must be suppress, archive, promote_always, or move_scope", 400)
	}
	var normTarget string
	if act == "move_scope" {
		var err error
		if normTarget, err = NormalizeScope(targetScope); err != nil {
			return BulkActionResult{}, err
		}
	}
	var out BulkActionResult
	for _, ref := range items {
		var err error
		switch act {
		case "suppress":
			_, err = s.Suppress(ref.Scope, ref.Key, nil, cmp.Or(reason, "bulk_suppress"), actor)
		case "archive":
			err = s.Delete(ref.Scope, ref.Key, false, cmp.Or(actor, "admin"), "cli", "", cmp.Or(reason, "bulk_archive"))
		case "promote_always":
			_, err = s.Promote(ref.Scope, ref.Key, ref.Scope, ref.Key, "always", "", cmp.Or(actor, "admin"), false)
		case "move_scope":
			_, err = s.Promote(ref.Scope, ref.Key, normTarget, ref.Key, "", "", cmp.Or(actor, "admin"), false)
			if err == nil && ref.Scope != normTarget {
				_ = s.Delete(ref.Scope, ref.Key, false, cmp.Or(actor, "admin"), "cli", "", "moved_to_"+normTarget)
			}
		}
		if err != nil {
			out.Failed++
			out.Errors = append(out.Errors, fmt.Sprintf("%s/%s: %v", ref.Scope, ref.Key, err))
		} else {
			out.Succeeded++
		}
	}
	return out, nil
}

// Reconcile atomically applies extracted memory writes with CAS checks and attaches verified evidence spans.
func (s *Store) Reconcile(writes []ReconcileWrite, device, harness string) ([]ReconcileItemResult, bool, error) {
	if len(writes) == 0 {
		return nil, false, nil
	}
	if len(writes) > MaxSyncBatch {
		return nil, false, newMemoryErr(fmt.Sprintf("reconcile batch exceeds %d items", MaxSyncBatch), 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, false, err
	}
	if !getPolicyLocked(db).Enabled {
		return nil, false, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := registry.NowISO()
	results := make([]ReconcileItemResult, 0, len(writes))
	anyQueued := false
	anyMutated := false
	for _, w := range writes {
		ur, uErr := upsertTx(tx, UpsertParams{
			Scope:            w.Scope,
			Key:              w.Key,
			Kind:             cmp.Or(w.Kind, "reference"),
			Tier:             w.Tier,
			Status:           cmp.Or(w.Status, "active"),
			Summary:          w.Summary,
			Body:             w.Body,
			Source:           cmp.Or(w.Source, "assistant_extract"),
			Device:           device,
			Harness:          harness,
			Reason:           cmp.Or(w.Reason, "extracted"),
			ExpectedRevision: w.ExpectedRevision,
		})
		if uErr != nil {
			if ce, ok := errors.AsType[*ConflictError](uErr); ok {
				results = append(results, ReconcileItemResult{
					Scope: w.Scope, Key: w.Key, Action: "conflict", Revision: ce.CurrentRevision, Error: ce.Error(),
				})
				continue
			}
			results = append(results, ReconcileItemResult{
				Scope: w.Scope, Key: w.Key, Action: "error", Error: uErr.Error(),
			})
			continue
		}
		if ur.Action == "created" || ur.Action == "updated" {
			anyMutated = true
		}
		if ur.Queued {
			anyQueued = true
		}
		for _, ev := range w.Evidence {
			ev.Revision = ur.Item.Revision
			if _, evErr := insertEvidenceTx(tx, ur.Item.ID, ur.Item.Revision, ev, now); evErr != nil {
				return nil, false, evErr
			}
		}
		results = append(results, ReconcileItemResult{
			Scope:    ur.Item.Scope,
			Key:      ur.Item.Key,
			Action:   ur.Action,
			Revision: ur.Item.Revision,
			Queued:   ur.Queued,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	if anyMutated {
		s.invalidateVectorCache()
	}
	return results, anyQueued, nil
}
