package memory

import (
	"cmp"
	"database/sql"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// Observation represents one Mastra-style append-only dated observation compressed from
// either an Assistant topic or a coding-agent session.
type Observation struct {
	ID           int64   `json:"id"`
	Scope        string  `json:"scope"`
	SourceKind   string  `json:"source_kind"` // assistant_topic | agent_session
	SourceID     string  `json:"source_id"`
	Priority     string  `json:"priority"` // high | med | low
	ObservedAt   string  `json:"observed_at"`
	ReferencedAt string  `json:"referenced_at,omitempty"`
	Body         string  `json:"body"`
	TokenEst     int     `json:"token_est"`
	AfterSeq     int64   `json:"after_seq"`
	ThroughSeq   int64   `json:"through_seq"`
	ReflectedAt  string  `json:"reflected_at,omitempty"`
	CreatedAt    string  `json:"created_at"`
	Score        float64 `json:"score,omitempty"`
}

// ObservationParams describes a new observation row to append idempotently.
type ObservationParams struct {
	Scope        string `json:"scope"`
	SourceKind   string `json:"source_kind"`
	SourceID     string `json:"source_id"`
	Priority     string `json:"priority,omitempty"`
	ObservedAt   string `json:"observed_at,omitempty"`
	ReferencedAt string `json:"referenced_at,omitempty"`
	Body         string `json:"body"`
	TokenEst     int    `json:"token_est,omitempty"`
	AfterSeq     int64  `json:"after_seq"`
	ThroughSeq   int64  `json:"through_seq"`
}

// ObservationFilter filters ListObservations queries.
type ObservationFilter struct {
	Scope       string
	Scopes      []string
	SourceKind  string
	SourceID    string
	Unreflected *bool
	Query       string
	Limit       int
}

// MemoryJob tracks one durable background job in memory_jobs.
type MemoryJob struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"` // observe_topic | observe_session | reflect_scope | compile_wiki
	Scope     string `json:"scope"`
	TargetID  string `json:"target_id"`
	Status    string `json:"status"` // pending | running | done | failed
	Attempts  int    `json:"attempts"`
	ClaimGen  int64  `json:"claim_gen"`
	LastError string `json:"last_error,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

const obsSelectCols = `id, scope, source_kind, source_id, priority, observed_at, referenced_at, body, token_est, after_seq, through_seq, reflected_at, created_at`

func scanObservation(scanner interface{ Scan(...any) error }, withScore bool) (Observation, error) {
	var o Observation
	dest := []any{
		&o.ID, &o.Scope, &o.SourceKind, &o.SourceID, &o.Priority,
		&o.ObservedAt, &o.ReferencedAt, &o.Body, &o.TokenEst,
		&o.AfterSeq, &o.ThroughSeq, &o.ReflectedAt, &o.CreatedAt,
	}
	if withScore {
		dest = append(dest, &o.Score)
	}
	err := scanner.Scan(dest...)
	return o, err
}

func estimateTokens(text string) int {
	n := len(strings.TrimSpace(text))
	if n == 0 {
		return 0
	}
	return max(1, (n+3)/4)
}

func normalizeObservationSourceKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "assistant_topic", "agent_session":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", newMemoryErr("source_kind must be assistant_topic or agent_session", 400)
	}
}

// AddObservation idempotently appends a dated observation row and enqueues a reflect_scope job if needed.
func (s *Store) AddObservation(p ObservationParams) (Observation, bool, error) {
	ns, err := NormalizeScope(cmp.Or(p.Scope, "assistant"))
	if err != nil {
		return Observation{}, false, err
	}
	sk, err := normalizeObservationSourceKind(cmp.Or(p.SourceKind, "assistant_topic"))
	if err != nil {
		return Observation{}, false, err
	}
	srcID := strings.TrimSpace(p.SourceID)
	if srcID == "" {
		return Observation{}, false, newMemoryErr("source_id is required", 400)
	}
	body := strings.TrimSpace(p.Body)
	if body == "" {
		return Observation{}, false, newMemoryErr("observation body is required", 400)
	}
	if len(body) > MaxBodyBytes {
		body = truncateUTF8Bytes(body, MaxBodyBytes)
	}
	now := registry.NowISO()
	obsAt := cmp.Or(strings.TrimSpace(p.ObservedAt), now)
	pri := NormalizeObservationPriority(p.Priority)
	tokEst := p.TokenEst
	if tokEst <= 0 {
		tokEst = estimateTokens(body)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Observation{}, false, err
	}
	if !getPolicyLocked(db).Enabled {
		return Observation{}, false, nil
	}

	res, err := db.Exec(
		`INSERT OR IGNORE INTO observations
		 (scope, source_kind, source_id, priority, observed_at, referenced_at, body, token_est, after_seq, through_seq, reflected_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
		ns, sk, srcID, pri, obsAt, strings.TrimSpace(p.ReferencedAt), body, tokEst, p.AfterSeq, p.ThroughSeq, now,
	)
	if err != nil {
		return Observation{}, false, err
	}
	inserted := false
	if n, _ := res.RowsAffected(); n > 0 {
		inserted = true
	}
	obs, err := scanObservation(db.QueryRow(
		`SELECT `+obsSelectCols+` FROM observations
		 WHERE source_kind = ? AND source_id = ? AND after_seq = ? AND through_seq = ?`,
		sk, srcID, p.AfterSeq, p.ThroughSeq,
	), false)
	if err != nil {
		return Observation{}, false, err
	}
	if inserted {
		_, _ = db.Exec(
			`INSERT INTO memory_jobs(kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at)
			 VALUES ('reflect_scope', ?, ?, 'pending', 0, 0, '', ?, ?)
			 ON CONFLICT(kind, scope, target_id) DO UPDATE SET status = 'pending', updated_at = excluded.updated_at`,
			ns, ns, now, now,
		)
	}
	return obs, inserted, nil
}

// LatestSourceSeq returns the highest observed through_seq watermark for (sourceKind, sourceID).
func (s *Store) LatestSourceSeq(sourceKind, sourceID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return 0, err
	}
	var seq sql.NullInt64
	err = db.QueryRow(
		`SELECT MAX(through_seq) FROM observations WHERE source_kind = ? AND source_id = ?`,
		strings.TrimSpace(sourceKind), strings.TrimSpace(sourceID),
	).Scan(&seq)
	if err != nil {
		return 0, err
	}
	if seq.Valid {
		return seq.Int64, nil
	}
	return 0, nil
}

// ListObservations lists or searches observations with optional filters.
func (s *Store) ListObservations(f ObservationFilter) ([]Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	limit := clampLimit(f.Limit, 50)
	clauses := []string{}
	args := []any{}
	if strings.TrimSpace(f.Scope) != "" {
		ns, sErr := NormalizeScope(f.Scope)
		if sErr != nil {
			return nil, sErr
		}
		clauses = append(clauses, "o.scope = ?")
		args = append(args, ns)
	} else if len(f.Scopes) > 0 {
		ph := make([]string, 0, len(f.Scopes))
		for _, raw := range f.Scopes {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			ns, sErr := NormalizeScope(raw)
			if sErr != nil {
				return nil, sErr
			}
			ph = append(ph, "?")
			args = append(args, ns)
		}
		if len(ph) > 0 {
			clauses = append(clauses, "o.scope IN ("+strings.Join(ph, ",")+")")
		}
	}
	if strings.TrimSpace(f.SourceKind) != "" {
		sk, sErr := normalizeObservationSourceKind(f.SourceKind)
		if sErr != nil {
			return nil, sErr
		}
		clauses = append(clauses, "o.source_kind = ?")
		args = append(args, sk)
	}
	if strings.TrimSpace(f.SourceID) != "" {
		clauses = append(clauses, "o.source_id = ?")
		args = append(args, strings.TrimSpace(f.SourceID))
	}
	if f.Unreflected != nil {
		if *f.Unreflected {
			clauses = append(clauses, "o.reflected_at = ''")
		} else {
			clauses = append(clauses, "o.reflected_at != ''")
		}
	}
	where := "1=1"
	if len(clauses) > 0 {
		where = strings.Join(clauses, " AND ")
	}

	if tokens := tokenizeFTS(f.Query); len(tokens) > 0 {
		matchExpr := strings.Join(tokens, " OR ")
		qArgs := append([]any{matchExpr}, args...)
		qArgs = append(qArgs, limit)
		rows, qErr := db.Query(
			`SELECT o.id, o.scope, o.source_kind, o.source_id, o.priority, o.observed_at, o.referenced_at,
			        o.body, o.token_est, o.after_seq, o.through_seq, o.reflected_at, o.created_at,
			        -bm25(observations_fts, 1.0, 2.0) AS score
			 FROM observations_fts
			 JOIN observations o ON o.id = observations_fts.rowid
			 WHERE observations_fts MATCH ? AND `+where+`
			 ORDER BY bm25(observations_fts, 1.0, 2.0) ASC, o.observed_at DESC
			 LIMIT ?`,
			qArgs...,
		)
		if qErr != nil {
			return nil, qErr
		}
		defer func() { _ = rows.Close() }()
		out := []Observation{}
		for rows.Next() {
			o, sErr := scanObservation(rows, true)
			if sErr != nil {
				return nil, sErr
			}
			out = append(out, o)
		}
		return out, rows.Err()
	}

	args = append(args, limit)
	rows, err := db.Query(
		`SELECT o.id, o.scope, o.source_kind, o.source_id, o.priority, o.observed_at, o.referenced_at,
		        o.body, o.token_est, o.after_seq, o.through_seq, o.reflected_at, o.created_at
		 FROM observations o WHERE `+where+` ORDER BY o.observed_at DESC, o.id DESC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Observation{}
	for rows.Next() {
		o, sErr := scanObservation(rows, false)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// UnreflectedScopes returns scopes that have unreflected observations along with counts and token estimates.
type ScopeObservationStats struct {
	Scope    string `json:"scope"`
	Count    int    `json:"count"`
	TokenEst int    `json:"token_est"`
	OldestAt string `json:"oldest_at"`
	LatestAt string `json:"latest_at"`
}

// UnreflectedScopes lists scopes with pending unreflected observations.
func (s *Store) UnreflectedScopes() ([]ScopeObservationStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`
		SELECT scope, COUNT(*), COALESCE(SUM(token_est), 0), MIN(observed_at), MAX(observed_at)
		FROM observations
		WHERE reflected_at = ''
		GROUP BY scope
		ORDER BY SUM(token_est) DESC, MIN(observed_at) ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ScopeObservationStats{}
	for rows.Next() {
		var st ScopeObservationStats
		if err := rows.Scan(&st.Scope, &st.Count, &st.TokenEst, &st.OldestAt, &st.LatestAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// MarkObservationsReflected stamps reflected_at on the given observation IDs.
func (s *Store) MarkObservationsReflected(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	now := registry.NowISO()
	ph := strings.Repeat(",?", len(ids))[1:]
	args := make([]any, 0, len(ids)+1)
	args = append(args, now)
	for _, id := range ids {
		args = append(args, id)
	}
	_, err = db.Exec(`UPDATE observations SET reflected_at = ? WHERE id IN (`+ph+`) AND reflected_at = ''`, args...)
	return err
}

// PruneReflectedObservations deletes low-priority reflected observations older than maxAgeDays.
func (s *Store) PruneReflectedObservations(maxAgeDays int) (int64, error) {
	if maxAgeDays <= 0 {
		maxAgeDays = 30
	}
	cutoff := s.now().Add(-time.Duration(maxAgeDays) * 24 * time.Hour).Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return 0, err
	}
	res, err := db.Exec(
		`DELETE FROM observations WHERE reflected_at != '' AND reflected_at < ? AND priority != 'high'`,
		cutoff,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// EnqueueJob idempotently inserts or re-queues a background job in memory_jobs.
func (s *Store) EnqueueJob(kind, scope, targetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	now := registry.NowISO()
	_, err = db.Exec(
		`INSERT INTO memory_jobs(kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at)
		 VALUES (?, ?, ?, 'pending', 0, 0, '', ?, ?)
		 ON CONFLICT(kind, scope, target_id) DO UPDATE SET status = 'pending', updated_at = excluded.updated_at`,
		strings.TrimSpace(kind), strings.TrimSpace(scope), strings.TrimSpace(targetID), now, now,
	)
	return err
}

// ClaimNextJob atomically claims the oldest pending job in memory_jobs.
func (s *Store) ClaimNextJob(kind string) (*MemoryJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var j MemoryJob
	var q string
	var args []any
	if strings.TrimSpace(kind) != "" {
		q = `SELECT id, kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at
		     FROM memory_jobs WHERE status = 'pending' AND kind = ? ORDER BY updated_at ASC, id ASC LIMIT 1`
		args = []any{strings.TrimSpace(kind)}
	} else {
		q = `SELECT id, kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at
		     FROM memory_jobs WHERE status = 'pending' ORDER BY updated_at ASC, id ASC LIMIT 1`
	}
	err = tx.QueryRow(q, args...).Scan(
		&j.ID, &j.Kind, &j.Scope, &j.TargetID, &j.Status, &j.Attempts, &j.ClaimGen, &j.LastError, &j.CreatedAt, &j.UpdatedAt,
	)
	if isErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := registry.NowISO()
	j.Status = "running"
	j.Attempts++
	j.ClaimGen++
	j.UpdatedAt = now
	if _, err := tx.Exec(
		`UPDATE memory_jobs SET status = 'running', attempts = ?, claim_gen = ?, updated_at = ? WHERE id = ?`,
		j.Attempts, j.ClaimGen, now, j.ID,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

// FinishJob updates a claimed memory_jobs row to done or failed.
func (s *Store) FinishJob(id int64, claimGen int64, jobErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	now := registry.NowISO()
	if jobErr == nil {
		_, err = db.Exec(
			`UPDATE memory_jobs SET status = 'done', last_error = '', updated_at = ? WHERE id = ? AND claim_gen = ?`,
			now, id, claimGen,
		)
		return err
	}
	_, err = db.Exec(
		`UPDATE memory_jobs SET status = 'failed', last_error = ?, updated_at = ? WHERE id = ? AND claim_gen = ?`,
		TruncateRunes(jobErr.Error(), 300), now, id, claimGen,
	)
	return err
}

// ListJobs lists recent jobs in memory_jobs.
func (s *Store) ListJobs(status string, limit int) ([]MemoryJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit, 50)
	var rows *sql.Rows
	if st := strings.TrimSpace(status); st != "" {
		rows, err = db.Query(
			`SELECT id, kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at
			 FROM memory_jobs WHERE status = ? ORDER BY updated_at DESC, id DESC LIMIT ?`,
			st, limit,
		)
	} else {
		rows, err = db.Query(
			`SELECT id, kind, scope, target_id, status, attempts, claim_gen, last_error, created_at, updated_at
			 FROM memory_jobs ORDER BY updated_at DESC, id DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []MemoryJob{}
	for rows.Next() {
		var j MemoryJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.Scope, &j.TargetID, &j.Status, &j.Attempts, &j.ClaimGen, &j.LastError, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// RetryFailedJobs resets failed memory_jobs rows back to pending.
func (s *Store) RetryFailedJobs() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return 0, err
	}
	res, err := db.Exec(`UPDATE memory_jobs SET status = 'pending', last_error = '', updated_at = ? WHERE status = 'failed'`, registry.NowISO())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
