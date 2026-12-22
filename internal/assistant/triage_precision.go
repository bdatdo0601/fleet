package assistant

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	defaultPrecisionWindowDays = 30
	maxPrecisionWindowDays     = 365
)

// SourceSignalStats summarizes historical briefing engagement and noise metrics for one source key.
type SourceSignalStats struct {
	SourceKey       string  `json:"source_key"`
	Category        string  `json:"category"`
	Surfaced        int     `json:"surfaced"`
	DigestsTotal    int     `json:"digests_total"`
	DigestsWithheld int     `json:"digests_withheld"`
	DigestsDropped  int     `json:"digests_dropped"`
	Opened          int     `json:"opened"`
	Investigated    int     `json:"investigated"`
	Done            int     `json:"done"`
	Snoozed         int     `json:"snoozed"`
	RuleCreated     int     `json:"rule_created"`
	RankedLower     int     `json:"ranked_lower"`
	RankedHigher    int     `json:"ranked_higher"`
	UserNoise       int     `json:"user_noise"`
	EngagementRate  float64 `json:"engagement_rate"`
	DismissRate     float64 `json:"dismiss_rate"`
	SignalLabel     string  `json:"signal_label"`
	SampleTraceKey  string  `json:"sample_trace_key,omitempty"`
	LastUpdatedAt   string  `json:"last_updated_at,omitempty"`
}

type precisionDigestRef struct {
	Category string
	TraceKey string
	Subject  string
}

// ComputeSourceSignalStats aggregates per-source surfacing, drop, and user feedback metrics over windowDays.
func (s *Store) ComputeSourceSignalStats(windowDays int) ([]SourceSignalStats, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if windowDays <= 0 {
		windowDays = defaultPrecisionWindowDays
	}
	if windowDays > maxPrecisionWindowDays {
		windowDays = maxPrecisionWindowDays
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().UTC().AddDate(0, 0, -windowDays).Format(time.RFC3339)

	bySource := make(map[string]*SourceSignalStats)
	byBriefingID := make(map[string]string)
	byDigestID := make(map[string]precisionDigestRef)

	ensureEntry := func(srcKey, cat, traceKey, updatedAt string) *SourceSignalStats {
		if entry, ok := bySource[srcKey]; ok {
			if entry.Category == "" && cat != "" {
				entry.Category = cat
			}
			if entry.SampleTraceKey == "" && traceKey != "" {
				entry.SampleTraceKey = traceKey
			}
			if updatedAt > entry.LastUpdatedAt {
				entry.LastUpdatedAt = updatedAt
			}
			return entry
		}
		entry := &SourceSignalStats{
			SourceKey:      srcKey,
			Category:       strings.TrimSpace(strings.ToLower(cat)),
			SampleTraceKey: strings.TrimSpace(traceKey),
			LastUpdatedAt:  updatedAt,
		}
		bySource[srcKey] = entry
		return entry
	}

	if err := s.accumulateDigestPrecision(cutoff, ensureEntry, byDigestID); err != nil {
		return nil, err
	}
	if err := s.accumulateBriefingPrecision(cutoff, ensureEntry, byBriefingID); err != nil {
		return nil, err
	}
	if err := s.accumulateDecisionPrecision(cutoff, ensureEntry, byBriefingID, byDigestID); err != nil {
		return nil, err
	}

	out := make([]SourceSignalStats, 0, len(bySource))
	for _, entry := range bySource {
		finalizeSourceSignalStats(entry)
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Surfaced != out[j].Surfaced {
			return out[i].Surfaced > out[j].Surfaced
		}
		engI := out[i].Opened + out[i].Investigated
		engJ := out[j].Opened + out[j].Investigated
		if engI != engJ {
			return engI > engJ
		}
		if out[i].DigestsTotal != out[j].DigestsTotal {
			return out[i].DigestsTotal > out[j].DigestsTotal
		}
		return out[i].SourceKey < out[j].SourceKey
	})
	return out, nil
}

func (s *Store) accumulateDigestPrecision(
	cutoff string,
	ensureEntry func(srcKey, cat, traceKey, updatedAt string) *SourceSignalStats,
	byDigestID map[string]precisionDigestRef,
) error {
	rows, err := s.db.Query(
		`SELECT id, category, trace_key, subject, triage_outcome, updated_at
		 FROM assistant_digests
		 WHERE created_at >= ?`,
		cutoff,
	)
	if err != nil {
		return fmt.Errorf("assistant store: query digests for precision: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id, cat, tk, subj, outcome, updatedAt string
		if err := rows.Scan(&id, &cat, &tk, &subj, &outcome, &updatedAt); err != nil {
			return fmt.Errorf("assistant store: scan digest for precision: %w", err)
		}
		byDigestID[id] = precisionDigestRef{Category: cat, TraceKey: tk, Subject: subj}
		srcKey := normalizePrecisionSourceKey(cat, tk, subj)
		entry := ensureEntry(srcKey, cat, tk, updatedAt)
		entry.DigestsTotal++
		switch lowerOutcome := strings.TrimSpace(strings.ToLower(outcome)); lowerOutcome {
		case TriageOutcomeDigestOnly:
			entry.DigestsWithheld++
		case TriageOutcomeNoise, "drop", "filtered":
			entry.DigestsDropped++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("assistant store: iterate digests for precision: %w", err)
	}
	return nil
}

func (s *Store) accumulateBriefingPrecision(
	cutoff string,
	ensureEntry func(srcKey, cat, traceKey, updatedAt string) *SourceSignalStats,
	byBriefingID map[string]string,
) error {
	rows, err := s.db.Query(
		`SELECT id, category, trace_key, subject, updated_at
		 FROM assistant_briefing_items
		 WHERE created_at >= ?`,
		cutoff,
	)
	if err != nil {
		return fmt.Errorf("assistant store: query briefings for precision: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id, cat, tk, subj, updatedAt string
		if err := rows.Scan(&id, &cat, &tk, &subj, &updatedAt); err != nil {
			return fmt.Errorf("assistant store: scan briefing for precision: %w", err)
		}
		srcKey := normalizePrecisionSourceKey(cat, tk, subj)
		byBriefingID[id] = srcKey
		entry := ensureEntry(srcKey, cat, tk, updatedAt)
		entry.Surfaced++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("assistant store: iterate briefings for precision: %w", err)
	}
	return nil
}

func (s *Store) accumulateDecisionPrecision(
	cutoff string,
	ensureEntry func(srcKey, cat, traceKey, updatedAt string) *SourceSignalStats,
	byBriefingID map[string]string,
	byDigestID map[string]precisionDigestRef,
) error {
	rows, err := s.db.Query(
		`SELECT briefing_id, digest_id, outcome, created_at
		 FROM assistant_event_decisions
		 WHERE stage = 'user' AND created_at >= ?`,
		cutoff,
	)
	if err != nil {
		return fmt.Errorf("assistant store: query user decisions for precision: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var briefingID, digestID, outcome, createdAt string
		if err := rows.Scan(&briefingID, &digestID, &outcome, &createdAt); err != nil {
			return fmt.Errorf("assistant store: scan user decision for precision: %w", err)
		}
		srcKey := byBriefingID[briefingID]
		var cat, tk string
		if ref, ok := byDigestID[digestID]; ok {
			cat = ref.Category
			tk = ref.TraceKey
			if srcKey == "" {
				srcKey = normalizePrecisionSourceKey(ref.Category, ref.TraceKey, ref.Subject)
			}
		}
		if srcKey == "" {
			continue
		}
		entry := ensureEntry(srcKey, cat, tk, createdAt)
		switch strings.TrimSpace(strings.ToLower(outcome)) {
		case "open_thread":
			entry.Opened++
		case "investigate":
			entry.Investigated++
		case "done", "resolved":
			entry.Done++
		case "snoozed":
			entry.Snoozed++
		case "rule_created":
			entry.RuleCreated++
		case "rank_higher":
			entry.RankedHigher++
		case "rank_lower":
			entry.RankedLower++
			entry.UserNoise++
		case "user_noise", "item_dropped":
			entry.RankedLower++
			entry.UserNoise++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("assistant store: iterate user decisions for precision: %w", err)
	}
	return nil
}

func finalizeSourceSignalStats(entry *SourceSignalStats) {
	if entry == nil {
		return
	}
	positive := entry.Opened + entry.Investigated + entry.RankedHigher
	dismissed := entry.Snoozed + entry.RuleCreated + entry.RankedLower
	if entry.Surfaced > 0 {
		entry.EngagementRate = float64(positive) / float64(entry.Surfaced)
		entry.DismissRate = float64(dismissed) / float64(entry.Surfaced)
	}
	switch {
	case entry.Surfaced == 0 && entry.DigestsDropped > 0:
		entry.SignalLabel = "filtered_only"
	case entry.Surfaced == 0:
		entry.SignalLabel = "new"
	case positive > 0 && entry.EngagementRate >= 0.35:
		entry.SignalLabel = "high_signal"
	case entry.Surfaced >= 2 && positive == 0 && (entry.UserNoise > 0 || entry.RuleCreated > 0 || entry.Snoozed > 0):
		entry.SignalLabel = "low_signal"
	default:
		entry.SignalLabel = "neutral"
	}
}

func normalizePrecisionSourceKey(cat, traceKey, subj string) string {
	cat = strings.TrimSpace(strings.ToLower(cat))
	tk := strings.TrimSpace(strings.ToLower(traceKey))
	if tk != "" {
		if base, _, ok := strings.Cut(tk, "#"); ok && base != "" {
			return ensureCategoryPrefix(cat, base)
		}
		if before, _, ok := strings.Cut(tk, "://"); ok {
			urlStart := strings.LastIndex(before, ":") + 1
			prefix := strings.TrimSuffix(tk[:urlStart], ":")
			rawURL := tk[urlStart:]
			if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
				label := cmpNonEmpty(cat, prefix, "source")
				return label + ":" + strings.ToLower(u.Host)
			}
		}
		parts := strings.Split(tk, ":")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parts[0] + ":" + parts[1]
		}
		return ensureCategoryPrefix(cat, tk)
	}
	if cat != "" {
		return cat
	}
	slug := strings.TrimSpace(strings.ToLower(subj))
	if slug == "" {
		return "unknown"
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	return "subject:" + slug
}

func ensureCategoryPrefix(cat, val string) string {
	if cat == "" || strings.HasPrefix(val, cat+":") {
		return val
	}
	if strings.Contains(val, ":") {
		return val
	}
	return cat + ":" + val
}

func cmpNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func lookupPacketSourceSignal(pkt DigestPacket, stats []SourceSignalStats) *SourceSignalStats {
	if len(stats) == 0 {
		return nil
	}
	wantKey := normalizePrecisionSourceKey(pkt.Category, pkt.TraceKey, pkt.Subject)
	for i := range stats {
		if stats[i].SourceKey == wantKey {
			cp := stats[i]
			return &cp
		}
	}
	return nil
}

// CountRecentUserDecisions returns the number of recorded user feedback decisions in windowDays.
func (s *Store) CountRecentUserDecisions(windowDays int) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	if windowDays <= 0 {
		windowDays = defaultPrecisionWindowDays
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -windowDays).Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	var cnt int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_event_decisions
		 WHERE stage = 'user'
		   AND outcome NOT IN ('done', 'resolved')
		   AND created_at >= ?`,
		cutoff,
	).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("assistant store: count recent user decisions: %w", err)
	}
	return cnt, nil
}

// LookupDigestSourceSignal resolves historical source signal stats for one DigestPacket.
func (e *Engine) LookupDigestSourceSignal(pkt DigestPacket) *SourceSignalStats {
	if e == nil || e.store == nil {
		return nil
	}
	stats, err := e.store.ComputeSourceSignalStats(defaultPrecisionWindowDays)
	if err != nil {
		return nil
	}
	return lookupPacketSourceSignal(pkt, stats)
}
