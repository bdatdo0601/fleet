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
	"time"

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

// Evidence binds a memory revision to a verified source span or observation.
type Evidence struct {
	ID            int64  `json:"id"`
	MemoryID      int64  `json:"memory_id"`
	Revision      int    `json:"revision"`
	ObservationID int64  `json:"observation_id,omitempty"`
	SourceKind    string `json:"source_kind"` // assistant_topic | agent_session | observation | vault_file | manual
	ChannelID     string `json:"channel_id,omitempty"`
	TopicID       string `json:"topic_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	AfterSeq      int64  `json:"after_seq,omitempty"`
	ThroughSeq    int64  `json:"through_seq,omitempty"`
	Excerpt       string `json:"excerpt,omitempty"`
	ExcerptSHA256 string `json:"excerpt_sha256,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// AddEvidenceParams specifies a source span to attach to a memory node.
type AddEvidenceParams struct {
	Revision      int    `json:"revision,omitempty"`
	ObservationID int64  `json:"observation_id,omitempty"`
	SourceKind    string `json:"source_kind"`
	ChannelID     string `json:"channel_id,omitempty"`
	TopicID       string `json:"topic_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	AfterSeq      int64  `json:"after_seq,omitempty"`
	ThroughSeq    int64  `json:"through_seq,omitempty"`
	Excerpt       string `json:"excerpt,omitempty"`
}

// ScopeKey identifies one memory node by (scope, key).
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

// ReconcileWrite describes one extracted/reflected memory upsert plus optional edges and evidence spans.
type ReconcileWrite struct {
	Scope            string              `json:"scope"`
	Key              string              `json:"key"`
	Kind             string              `json:"kind"`
	Status           string              `json:"status,omitempty"`
	Pinned           *bool               `json:"pinned,omitempty"`
	ValidUntil       string              `json:"valid_until,omitempty"`
	Summary          string              `json:"summary"`
	Body             string              `json:"body"`
	Source           string              `json:"source,omitempty"`
	Reason           string              `json:"reason,omitempty"`
	Links            []EdgeInput         `json:"links,omitempty"`
	ExpectedRevision *int                `json:"expected_revision,omitempty"`
	Evidence         []AddEvidenceParams `json:"evidence,omitempty"`
}

// ReconcileItemResult reports the outcome of one reconciled write.
type ReconcileItemResult struct {
	Scope    string `json:"scope"`
	Key      string `json:"key"`
	Action   string `json:"action"`
	Revision int    `json:"revision,omitempty"`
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
	_ = rows.Err()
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
	case "assistant_topic", "agent_session", "observation", "vault_file", "manual":
		return sk, nil
	default:
		return "", newMemoryErr("source_kind must be assistant_topic, agent_session, observation, vault_file, or manual", 400)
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
		 (memory_id, revision, observation_id, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		memID, rev, p.ObservationID, sk, strings.TrimSpace(p.ChannelID), strings.TrimSpace(p.TopicID),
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
		ObservationID: p.ObservationID,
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

// AddEvidence attaches a verified source span to an existing memory node.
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

func listEvidenceByMemoryIDLocked(db *sql.DB, memID int64, revision, limit int) ([]Evidence, error) {
	limit = clampLimit(limit, 50)
	var (
		rows *sql.Rows
		err  error
	)
	if revision > 0 {
		rows, err = db.Query(
			`SELECT id, memory_id, revision, observation_id, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at
			 FROM memory_evidence WHERE memory_id = ? AND revision = ? ORDER BY id DESC LIMIT ?`,
			memID, revision, limit,
		)
	} else {
		rows, err = db.Query(
			`SELECT id, memory_id, revision, observation_id, source_kind, channel_id, topic_id, session_id, after_seq, through_seq, excerpt, excerpt_sha256, created_at
			 FROM memory_evidence WHERE memory_id = ? ORDER BY revision DESC, id DESC LIMIT ?`,
			memID, limit,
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
			&ev.ID, &ev.MemoryID, &ev.Revision, &ev.ObservationID, &ev.SourceKind, &ev.ChannelID, &ev.TopicID,
			&ev.SessionID, &ev.AfterSeq, &ev.ThroughSeq, &ev.Excerpt, &ev.ExcerptSHA256, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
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
	return listEvidenceByMemoryIDLocked(db, it.ID, revision, limit)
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
	nextPinned := existing.Pinned
	if targetStatus == "suppressed" || targetStatus == "archived" {
		nextPinned = false
	}
	res, err := tx.Exec(
		`UPDATE memory_nodes SET status = ?, pinned = ?, revision = ?, updated_at = ? WHERE id = ? AND revision = ?`,
		targetStatus, boolToInt(nextPinned), rev, now, existing.ID, existing.Revision,
	)
	if err != nil {
		return Item{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Item{}, newConflictErr(ns, nk, existing.Revision, existing.Revision, existing.UpdatedAt)
	}
	src := cmp.Or(strings.TrimSpace(actor), "human")
	if err := insertRevisionTx(tx, existing.ID, ns, nk, rev, existing.Kind, targetStatus, nextPinned, existing.Summary, existing.Body, src, "", "", "", cmp.Or(strings.TrimSpace(reason), targetStatus), now); err != nil {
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

// Suppress marks a memory node as a forgotten tombstone so Reflector will not re-extract it.
func (s *Store) Suppress(scope, key string, expectedRev *int, reason, actor string) (Item, error) {
	return s.setStatusCAS(scope, key, "suppressed", expectedRev, cmp.Or(reason, "suppressed"), actor)
}

// Unsuppress restores a suppressed or archived memory node back to active status.
func (s *Store) Unsuppress(scope, key string, expectedRev *int, reason, actor string) (Item, error) {
	return s.setStatusCAS(scope, key, "active", expectedRev, cmp.Or(reason, "unsuppressed"), actor)
}

// BulkAction applies pin, unpin, suppress, archive, or move_scope to multiple nodes.
func (s *Store) BulkAction(items []ScopeKey, action, targetScope, reason, actor string) (BulkActionResult, error) {
	if len(items) == 0 {
		return BulkActionResult{}, newMemoryErr("items are required", 400)
	}
	if len(items) > maxBulkItems {
		return BulkActionResult{}, newMemoryErr(fmt.Sprintf("bulk action limited to %d items", maxBulkItems), 400)
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if !slices.Contains([]string{"pin", "unpin", "suppress", "archive", "move_scope"}, act) {
		return BulkActionResult{}, newMemoryErr("action must be pin, unpin, suppress, archive, or move_scope", 400)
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
		case "pin":
			_, err = s.SetPinned(ref.Scope, ref.Key, true, cmp.Or(actor, "human"), cmp.Or(reason, "bulk_pin"))
		case "unpin":
			_, err = s.SetPinned(ref.Scope, ref.Key, false, cmp.Or(actor, "human"), cmp.Or(reason, "bulk_unpin"))
		case "suppress":
			_, err = s.Suppress(ref.Scope, ref.Key, nil, cmp.Or(reason, "bulk_suppress"), actor)
		case "archive":
			err = s.Delete(ref.Scope, ref.Key, false, cmp.Or(actor, "human"), "cli", "", cmp.Or(reason, "bulk_archive"))
		case "move_scope":
			_, err = s.MoveScope(ref.Scope, ref.Key, normTarget, ref.Key, cmp.Or(actor, "human"))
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

func createPinnedChallengerTx(tx *sql.Tx, existing *Item, ns, nk, src, device, harness string, w ReconcileWrite, nowTime time.Time, nowISO string) (ReconcileItemResult, bool) {
	challengerKey := NormalizeSlug(nk+"-alt-"+fmt.Sprintf("%d", existing.Revision+1), 80)
	challenger, cErr := upsertTx(tx, UpsertParams{
		Scope:      ns,
		Key:        challengerKey,
		Kind:       cmp.Or(w.Kind, existing.Kind),
		Status:     "active",
		Summary:    w.Summary,
		Body:       w.Body,
		ValidUntil: w.ValidUntil,
		Source:     src,
		Device:     device,
		Harness:    harness,
		Reason:     cmp.Or(w.Reason, "contradicts_pinned"),
		Links:      w.Links,
	}, nowTime)
	if cErr != nil {
		return ReconcileItemResult{Scope: ns, Key: nk, Action: "error", Error: cErr.Error()}, false
	}
	_, _ = upsertEdgeTx(tx, challenger.Item.ID, "contradicts", existing.ID, 1.0, cmp.Or(w.Reason, "conflicts with pinned memory"), src, "", nowISO)
	for _, ev := range w.Evidence {
		ev.Revision = challenger.Item.Revision
		_, _ = insertEvidenceTx(tx, challenger.Item.ID, challenger.Item.Revision, ev, nowISO)
	}
	return ReconcileItemResult{
		Scope: ns, Key: challenger.Item.Key, Action: "contradiction", Revision: challenger.Item.Revision,
	}, true
}

func reconcileSingleWriteTx(tx *sql.Tx, w ReconcileWrite, device, harness string, nowTime time.Time, nowISO string) (ReconcileItemResult, bool, error) {
	ns, sErr := NormalizeScope(w.Scope)
	nk, kErr := NormalizeKey(w.Key)
	if sErr != nil || kErr != nil {
		return ReconcileItemResult{Scope: w.Scope, Key: w.Key, Action: "error", Error: cmp.Or(sErr, kErr).Error()}, false, nil
	}
	existing, _ := getByScopeKey(tx, ns, nk)
	src := cmp.Or(strings.TrimSpace(w.Source), "reflector")

	if existing != nil && existing.Status == "suppressed" && src != "human" {
		return ReconcileItemResult{Scope: ns, Key: nk, Action: "suppressed_skip", Revision: existing.Revision}, false, nil
	}
	if existing != nil && existing.Pinned && src != "human" && existing.ContentHash != ContentHash(w.Summary, w.Body) {
		res, mutated := createPinnedChallengerTx(tx, existing, ns, nk, src, device, harness, w, nowTime, nowISO)
		return res, mutated, nil
	}

	ur, uErr := upsertTx(tx, UpsertParams{
		Scope:            ns,
		Key:              nk,
		Kind:             cmp.Or(w.Kind, "project"),
		Status:           cmp.Or(w.Status, "active"),
		Pinned:           w.Pinned,
		ValidUntil:       w.ValidUntil,
		Summary:          w.Summary,
		Body:             w.Body,
		Source:           src,
		Device:           device,
		Harness:          harness,
		Reason:           cmp.Or(w.Reason, "reflected"),
		Links:            w.Links,
		ExpectedRevision: w.ExpectedRevision,
	}, nowTime)
	if uErr != nil {
		if ce, ok := errors.AsType[*ConflictError](uErr); ok {
			return ReconcileItemResult{Scope: ns, Key: nk, Action: "conflict", Revision: ce.CurrentRevision, Error: ce.Error()}, false, nil
		}
		return ReconcileItemResult{Scope: ns, Key: nk, Action: "error", Error: uErr.Error()}, false, nil
	}
	for _, ev := range w.Evidence {
		ev.Revision = ur.Item.Revision
		if _, evErr := insertEvidenceTx(tx, ur.Item.ID, ur.Item.Revision, ev, nowISO); evErr != nil {
			return ReconcileItemResult{}, false, evErr
		}
	}
	return ReconcileItemResult{
		Scope: ur.Item.Scope, Key: ur.Item.Key, Action: ur.Action, Revision: ur.Item.Revision,
	}, ur.Action == "created" || ur.Action == "updated", nil
}

// Reconcile atomically applies reflected/extracted writes with CAS checks, pinned-conflict safety, links, and evidence.
func (s *Store) Reconcile(writes []ReconcileWrite, device, harness string) ([]ReconcileItemResult, error) {
	if len(writes) == 0 {
		return nil, nil
	}
	if len(writes) > MaxSyncBatch {
		return nil, newMemoryErr(fmt.Sprintf("reconcile batch exceeds %d items", MaxSyncBatch), 400)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	if !getPolicyLocked(db).Enabled {
		return nil, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	nowTime := s.now()
	nowISO := nowTime.Format(time.RFC3339)
	results := make([]ReconcileItemResult, 0, len(writes))
	anyMutated := false

	for _, w := range writes {
		res, mutated, wErr := reconcileSingleWriteTx(tx, w, device, harness, nowTime, nowISO)
		if wErr != nil {
			return nil, wErr
		}
		results = append(results, res)
		if mutated {
			anyMutated = true
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if anyMutated {
		s.invalidateVectorCache()
	}
	return results, nil
}
