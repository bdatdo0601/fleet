package memory

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"
	"time"
)

const metaKeyDecayConfig = "decay_config"

// DecayConfig controls exponential activation decay, spaced reinforcement, and lifecycle thresholds.
type DecayConfig struct {
	ActiveThreshold    float64            `json:"active_threshold"`
	DormantThreshold   float64            `json:"dormant_threshold"`
	ReinforceStep      float64            `json:"reinforce_step"`
	StabilityGrowth    float64            `json:"stability_growth"`
	MaxStabilityDays   float64            `json:"max_stability_days"`
	FaultStrengthMult  float64            `json:"fault_strength_mult"`
	FaultStabilityMult float64            `json:"fault_stability_mult"`
	KindStabilityDays  map[string]float64 `json:"kind_stability_days"`
}

// UsageRecord captures a memory recall injection or explicit feedback receipt (Neptune prov:used / MeaCulpa).
type UsageRecord struct {
	ID        int64  `json:"id"`
	MemoryID  int64  `json:"memory_id"`
	SessionID string `json:"session_id,omitempty"`
	TopicID   string `json:"topic_id,omitempty"`
	Mode      string `json:"mode"`    // prefix | search | graph_hop | manual
	Outcome   string `json:"outcome"` // neutral | helpful | corrected
	Note      string `json:"note,omitempty"`
	CreatedAt string `json:"created_at"`
}

// UsageParams describes a usage or feedback event to record against a node.
type UsageParams struct {
	MemoryID  int64  `json:"memory_id,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Key       string `json:"key,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	TopicID   string `json:"topic_id,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	Note      string `json:"note,omitempty"`
}

// DecayReport summarizes one pure-Go activation decay sweep.
type DecayReport struct {
	Evaluated      int    `json:"evaluated"`
	DemotedDormant int    `json:"demoted_dormant"`
	Archived       int    `json:"archived"`
	Reactivated    int    `json:"reactivated"`
	SkippedPinned  int    `json:"skipped_pinned"`
	RanAt          string `json:"ran_at"`
}

// DefaultDecayConfig returns calibrated ACT-R / Ebbinghaus defaults for Fleet Memory v3.
func DefaultDecayConfig() DecayConfig {
	return DecayConfig{
		ActiveThreshold:    0.35,
		DormantThreshold:   0.10,
		ReinforceStep:      0.15,
		StabilityGrowth:    1.4,
		MaxStabilityDays:   730,
		FaultStrengthMult:  0.45,
		FaultStabilityMult: 0.50,
		KindStabilityDays: map[string]float64{
			"preference": 180,
			"constraint": 180,
			"decision":   90,
			"procedure":  90,
			"person":     60,
			"project":    30,
			"commitment": 14,
			"resource":   365,
		},
	}
}

// DefaultStabilityDays returns the initial half-life stability (in days) for kind.
func DefaultStabilityDays(kind string) float64 {
	cfg := DefaultDecayConfig()
	if d, ok := cfg.KindStabilityDays[strings.ToLower(strings.TrimSpace(kind))]; ok && d > 0 {
		return d
	}
	return 60
}

func normalizeDecayConfig(cfg DecayConfig) DecayConfig {
	def := DefaultDecayConfig()
	if cfg.ActiveThreshold <= 0 || cfg.ActiveThreshold >= 1 {
		cfg.ActiveThreshold = def.ActiveThreshold
	}
	if cfg.DormantThreshold <= 0 || cfg.DormantThreshold >= cfg.ActiveThreshold {
		cfg.DormantThreshold = min(def.DormantThreshold, cfg.ActiveThreshold*0.5)
	}
	if cfg.ReinforceStep <= 0 || cfg.ReinforceStep > 1 {
		cfg.ReinforceStep = def.ReinforceStep
	}
	if cfg.StabilityGrowth < 1.0 || cfg.StabilityGrowth > 5.0 {
		cfg.StabilityGrowth = def.StabilityGrowth
	}
	if cfg.MaxStabilityDays < 7 {
		cfg.MaxStabilityDays = def.MaxStabilityDays
	}
	if cfg.FaultStrengthMult <= 0 || cfg.FaultStrengthMult >= 1 {
		cfg.FaultStrengthMult = def.FaultStrengthMult
	}
	if cfg.FaultStabilityMult <= 0 || cfg.FaultStabilityMult >= 1 {
		cfg.FaultStabilityMult = def.FaultStabilityMult
	}
	merged := make(map[string]float64, len(def.KindStabilityDays))
	maps.Copy(merged, def.KindStabilityDays)
	for k, v := range cfg.KindStabilityDays {
		if nk, err := NormalizeKind(k); err == nil && v >= 1 && v <= 3650 {
			merged[nk] = v
		}
	}
	cfg.KindStabilityDays = merged
	return cfg
}

func getDecayConfigLocked(db *sql.DB) DecayConfig {
	var raw string
	if err := db.QueryRow(`SELECT value FROM memory_meta WHERE key = ?`, metaKeyDecayConfig).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return DefaultDecayConfig()
	}
	var cfg DecayConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultDecayConfig()
	}
	return normalizeDecayConfig(cfg)
}

// GetDecayConfig returns the active decay and reinforcement configuration.
func (s *Store) GetDecayConfig() (DecayConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return DecayConfig{}, err
	}
	return getDecayConfigLocked(db), nil
}

// SetDecayConfig validates and persists the decay configuration.
func (s *Store) SetDecayConfig(cfg DecayConfig) (DecayConfig, error) {
	norm := normalizeDecayConfig(cfg)
	raw, err := json.Marshal(norm)
	if err != nil {
		return DecayConfig{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return DecayConfig{}, err
	}
	_, err = db.Exec(
		`INSERT INTO memory_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeyDecayConfig, string(raw),
	)
	return norm, err
}

// ComputeActivation computes effective memory activation in [0, 1] at time now.
func ComputeActivation(strength, stabilityDays float64, lastAccessedAt, validUntil string, pinned bool, kind string, now time.Time) float64 {
	if pinned || kind == "resource" {
		return 1.0
	}
	s := max(0.0, min(1.0, strength))
	if s <= 0 {
		return 0
	}
	stab := stabilityDays
	if stab <= 0 {
		stab = DefaultStabilityDays(kind)
	}
	days := 0.0
	if ts, err := parseFlexTime(lastAccessedAt); err == nil && now.After(ts) {
		days = now.Sub(ts).Hours() / 24.0
	}
	act := s * math.Exp(-days/stab)

	// Expired commitments/projects decay rapidly past valid_until.
	if strings.TrimSpace(validUntil) != "" {
		if exp, err := parseFlexTime(validUntil); err == nil && now.After(exp) {
			overdueDays := now.Sub(exp).Hours() / 24.0
			act *= math.Exp(-overdueDays / 3.0)
		}
	}
	return math.Round(max(0.0, min(1.0, act))*1000) / 1000
}

func normalizeUsageMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "prefix", "search", "graph_hop", "manual":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "search"
	}
}

func normalizeUsageOutcome(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "neutral":
		return "neutral", nil
	case "helpful", "corrected":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", newMemoryErr("outcome must be neutral, helpful, or corrected", 400)
	}
}

func lookupUsageTargetTx(tx *sql.Tx, p UsageParams) (*Item, error) {
	if p.MemoryID > 0 {
		return getByID(tx, p.MemoryID)
	}
	ns, err := NormalizeScope(p.Scope)
	if err != nil {
		return nil, err
	}
	nk, err := NormalizeKey(p.Key)
	if err != nil {
		return nil, err
	}
	return getByScopeKey(tx, ns, nk)
}

func computeUsageUpdate(it *Item, cfg DecayConfig, mode, outcome, nowISO string) (float64, float64, string, string) {
	nextStrength := it.Strength
	nextStab := it.StabilityDays
	if nextStab <= 0 {
		nextStab = DefaultStabilityDays(it.Kind)
	}
	nextStatus := it.Status
	nextLastAccessed := nowISO

	switch outcome {
	case "helpful":
		nextStrength = min(1.0, max(it.Strength, 0.3)+cfg.ReinforceStep)
		nextStab = min(cfg.MaxStabilityDays, nextStab*cfg.StabilityGrowth)
		if nextStatus == "dormant" {
			nextStatus = "active"
		}
	case "corrected":
		nextStrength = max(0.05, it.Strength*cfg.FaultStrengthMult)
		nextStab = max(3.0, nextStab*cfg.FaultStabilityMult)
		if !it.Pinned && it.Kind != "resource" && nextStrength < cfg.ActiveThreshold && nextStatus == "active" {
			nextStatus = "dormant"
		}
	default:
		if mode == "search" || mode == "graph_hop" {
			nextStrength = min(1.0, it.Strength+cfg.ReinforceStep*0.5)
			nextStab = min(cfg.MaxStabilityDays, nextStab*(1.0+(cfg.StabilityGrowth-1.0)*0.4))
			if nextStatus == "dormant" && nextStrength >= cfg.ActiveThreshold {
				nextStatus = "active"
			}
		} else {
			nextLastAccessed = cmp.Or(it.LastAccessedAt, nowISO)
		}
	}
	return nextStrength, nextStab, nextStatus, nextLastAccessed
}

// RecordUsage logs a usage/feedback receipt and applies spaced reinforcement or MeaCulpa fault penalty.
func (s *Store) RecordUsage(p UsageParams) (Item, error) {
	outcome, err := normalizeUsageOutcome(p.Outcome)
	if err != nil {
		return Item{}, err
	}
	mode := normalizeUsageMode(p.Mode)

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Item{}, err
	}
	cfg := getDecayConfigLocked(db)
	tx, err := db.Begin()
	if err != nil {
		return Item{}, err
	}
	defer func() { _ = tx.Rollback() }()

	it, err := lookupUsageTargetTx(tx, p)
	if err != nil {
		return Item{}, err
	}
	if it == nil {
		return Item{}, newMemoryErr("memory node not found", 404)
	}

	nowTime := s.now()
	nowISO := nowTime.Format(time.RFC3339)
	note := TruncateRunes(strings.TrimSpace(p.Note), 400)
	if _, err := tx.Exec(
		`INSERT INTO memory_usage(memory_id, session_id, topic_id, mode, outcome, note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		it.ID, strings.TrimSpace(p.SessionID), strings.TrimSpace(p.TopicID), mode, outcome, note, nowISO,
	); err != nil {
		return Item{}, err
	}

	nextStrength, nextStab, nextStatus, nextLastAccessed := computeUsageUpdate(it, cfg, mode, outcome, nowISO)
	if _, err := tx.Exec(
		`UPDATE memory_nodes
		 SET strength = ?, stability_days = ?, access_count = ?, last_accessed_at = ?, status = ?, updated_at = CASE WHEN status != ? THEN ? ELSE updated_at END
		 WHERE id = ?`,
		nextStrength, nextStab, it.AccessCount+1, nextLastAccessed, nextStatus, nextStatus, nowISO, it.ID,
	); err != nil {
		return Item{}, err
	}

	if outcome == "corrected" || nextStatus != it.Status {
		rev := it.Revision + 1
		_, _ = tx.Exec(`UPDATE memory_nodes SET revision = ? WHERE id = ?`, rev, it.ID)
		reason := fmt.Sprintf("feedback_%s", outcome)
		if note != "" {
			reason = TruncateRunes(reason+": "+note, 160)
		}
		_ = insertRevisionTx(tx, it.ID, it.Scope, it.Key, rev, it.Kind, nextStatus, it.Pinned, it.Summary, it.Body, "feedback", "", "", strings.TrimSpace(p.SessionID), reason, nowISO)
	}

	saved, err := getByID(tx, it.ID)
	if err != nil {
		return Item{}, err
	}
	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	saved.Activation = ComputeActivation(saved.Strength, saved.StabilityDays, saved.LastAccessedAt, saved.ValidUntil, saved.Pinned, saved.Kind, nowTime)
	return *saved, nil
}

// ListUsage returns recent recall/feedback receipts for memoryID.
func (s *Store) ListUsage(memoryID int64, limit int) ([]UsageRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	return listUsageLocked(db, memoryID, limit)
}

func listUsageLocked(db *sql.DB, memoryID int64, limit int) ([]UsageRecord, error) {
	limit = clampLimit(limit, 20)
	rows, err := db.Query(
		`SELECT id, memory_id, session_id, topic_id, mode, outcome, note, created_at
		 FROM memory_usage WHERE memory_id = ? ORDER BY id DESC LIMIT ?`,
		memoryID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []UsageRecord{}
	for rows.Next() {
		var u UsageRecord
		if err := rows.Scan(&u.ID, &u.MemoryID, &u.SessionID, &u.TopicID, &u.Mode, &u.Outcome, &u.Note, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RunDecaySweep evaluates all active and dormant memory nodes and applies automatic lifecycle transitions.
func (s *Store) RunDecaySweep(now time.Time) (DecayReport, error) {
	if now.IsZero() {
		now = s.now()
	}
	now = now.UTC()
	nowISO := now.Format(time.RFC3339)

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return DecayReport{}, err
	}
	cfg := getDecayConfigLocked(db)
	nodes, err := queryItems(db, `SELECT `+itemSelectCols+` FROM memory_nodes m WHERE m.status IN ('active', 'dormant')`, nil, false, now)
	if err != nil {
		return DecayReport{}, err
	}

	report := DecayReport{RanAt: nowISO}
	tx, err := db.Begin()
	if err != nil {
		return DecayReport{}, err
	}
	defer func() { _ = tx.Rollback() }()

	mutated := false
	for _, it := range nodes {
		if it.Pinned || it.Kind == "resource" {
			report.SkippedPinned++
			continue
		}
		report.Evaluated++
		act := ComputeActivation(it.Strength, it.StabilityDays, it.LastAccessedAt, it.ValidUntil, it.Pinned, it.Kind, now)
		targetStatus := "active"
		switch {
		case act < cfg.DormantThreshold:
			targetStatus = "archived"
		case act < cfg.ActiveThreshold:
			targetStatus = "dormant"
		}
		if targetStatus == it.Status {
			continue
		}
		rev := it.Revision + 1
		if _, err := tx.Exec(
			`UPDATE memory_nodes SET status = ?, revision = ?, updated_at = ? WHERE id = ?`,
			targetStatus, rev, nowISO, it.ID,
		); err != nil {
			return DecayReport{}, err
		}
		reason := fmt.Sprintf("decay_%s_to_%s (activation=%.2f)", it.Status, targetStatus, act)
		if err := insertRevisionTx(tx, it.ID, it.Scope, it.Key, rev, it.Kind, targetStatus, it.Pinned, it.Summary, it.Body, "decay", "", "", "", reason, nowISO); err != nil {
			return DecayReport{}, err
		}
		mutated = true
		switch targetStatus {
		case "dormant":
			report.DemotedDormant++
		case "archived":
			report.Archived++
		case "active":
			report.Reactivated++
		}
	}
	if err := tx.Commit(); err != nil {
		return DecayReport{}, err
	}
	if mutated {
		s.invalidateVectorCache()
	}
	return report, nil
}
