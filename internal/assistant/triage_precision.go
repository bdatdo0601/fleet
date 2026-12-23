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
	demotedPassive := make(map[string]int)
	if err := s.accumulateDecisionPrecision(cutoff, ensureEntry, byBriefingID, byDigestID, demotedPassive); err != nil {
		return nil, err
	}

	out := make([]SourceSignalStats, 0, len(bySource))
	for _, entry := range bySource {
		finalizeSourceSignalStats(entry, demotedPassive[entry.SourceKey])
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

type briefingFeedbackState struct {
	srcKey          string
	passiveCount    int
	explicitVerdict string
}

func (s *Store) accumulateDecisionPrecision(
	cutoff string,
	ensureEntry func(srcKey, cat, traceKey, updatedAt string) *SourceSignalStats,
	byBriefingID map[string]string,
	byDigestID map[string]precisionDigestRef,
	demotedPassive map[string]int,
) error {
	rows, err := s.db.Query(
		`SELECT briefing_id, digest_id, outcome, created_at
		 FROM assistant_event_decisions
		 WHERE stage = 'user' AND created_at >= ?
		 ORDER BY created_at ASC, id ASC`,
		cutoff,
	)
	if err != nil {
		return fmt.Errorf("assistant store: query user decisions for precision: %w", err)
	}
	defer func() { _ = rows.Close() }()

	perBriefing := make(map[string]*briefingFeedbackState)
	getBriefingState := func(srcKey, briefingID string) *briefingFeedbackState {
		if briefingID == "" {
			return nil
		}
		key := srcKey + "\x00" + briefingID
		st := perBriefing[key]
		if st == nil {
			st = &briefingFeedbackState{srcKey: srcKey}
			perBriefing[key] = st
		}
		return st
	}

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
		applyDecisionToPrecision(entry, getBriefingState(srcKey, briefingID), outcome)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("assistant store: iterate user decisions for precision: %w", err)
	}
	for _, st := range perBriefing {
		if st.explicitVerdict == "neg" && st.passiveCount > 0 {
			demotedPassive[st.srcKey] += st.passiveCount
		}
	}
	return nil
}

func applyDecisionToPrecision(entry *SourceSignalStats, bState *briefingFeedbackState, outcome string) {
	switch strings.TrimSpace(strings.ToLower(outcome)) {
	case "open_thread":
		entry.Opened++
		if bState != nil {
			bState.passiveCount++
		}
	case "investigate":
		entry.Investigated++
		if bState != nil {
			bState.passiveCount++
		}
	case "done", "resolved":
		entry.Done++
	case "snoozed":
		entry.Snoozed++
	case "rule_created":
		entry.RuleCreated++
		if bState != nil {
			bState.explicitVerdict = "neg"
		}
	case "rank_higher":
		entry.RankedHigher++
		if bState != nil {
			bState.explicitVerdict = "pos"
		}
	case "rank_lower", "user_noise", "item_dropped":
		entry.RankedLower++
		entry.UserNoise++
		if bState != nil {
			bState.explicitVerdict = "neg"
		}
	}
}

func finalizeSourceSignalStats(entry *SourceSignalStats, demotedPassive int) {
	if entry == nil {
		return
	}
	explicitNeg := max(entry.RankedLower, entry.UserNoise) + entry.RuleCreated
	dismissed := entry.Snoozed + explicitNeg
	rawPositive := entry.Opened + entry.Investigated + entry.RankedHigher
	effectivePositive := max(0, rawPositive-demotedPassive)
	if entry.Surfaced > 0 {
		entry.EngagementRate = min(1.0, float64(effectivePositive)/float64(entry.Surfaced))
		entry.DismissRate = min(1.0, float64(dismissed)/float64(entry.Surfaced))
	}
	switch {
	case entry.Surfaced == 0 && entry.DigestsDropped > 0:
		entry.SignalLabel = "filtered_only"
	case entry.Surfaced == 0:
		entry.SignalLabel = "new"
	case explicitNeg > entry.RankedHigher && (effectivePositive == 0 || entry.DismissRate >= 0.30):
		entry.SignalLabel = "low_signal"
	case entry.Surfaced >= 2 && effectivePositive == 0 && dismissed > 0:
		entry.SignalLabel = "low_signal"
	case entry.DismissRate >= 0.50 && entry.DismissRate >= entry.EngagementRate && entry.RankedHigher <= explicitNeg:
		entry.SignalLabel = "low_signal"
	case effectivePositive > 0 && entry.EngagementRate >= 0.35 &&
		(entry.RankedHigher > explicitNeg || (entry.DismissRate < 0.20 && (explicitNeg == 0 || entry.EngagementRate >= 3*entry.DismissRate))):
		entry.SignalLabel = "high_signal"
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
