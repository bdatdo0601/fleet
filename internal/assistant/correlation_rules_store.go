package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

const correlationRuleSelectCols = `
	id, position, name, enabled, origin, match_expr, action, key_prefix,
	extract_regex, target_kind, reason, hit_count, last_hit_at, created_at, updated_at`

func validCorrelationRuleAction(action string) bool {
	switch action {
	case CorrelationActionExtractKey, CorrelationActionGroupByKey, CorrelationActionNeverGroup:
		return true
	default:
		return false
	}
}

func scanCorrelationRule(scanner rowScanner) (CorrelationRule, error) {
	var r CorrelationRule
	var enabledInt int
	if err := scanner.Scan(
		&r.ID, &r.Position, &r.Name, &enabledInt, &r.Origin, &r.MatchExpr,
		&r.Action, &r.KeyPrefix, &r.ExtractRegex, &r.TargetKind, &r.Reason,
		&r.HitCount, &r.LastHitAt, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return CorrelationRule{}, err
	}
	r.Enabled = enabledInt != 0
	r.Origin = cmp.Or(strings.TrimSpace(r.Origin), TriageRuleOriginUser)
	return r, nil
}

func queryAllCorrelationRulesLocked(db *sql.DB) ([]CorrelationRule, error) {
	rows, err := db.Query(`SELECT ` + correlationRuleSelectCols + ` FROM assistant_correlation_rules ORDER BY position ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]CorrelationRule, 0)
	for rows.Next() {
		r, sErr := scanCorrelationRule(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListCorrelationRules returns ordered opt-in correlation rules from SQLite.
func (s *Store) ListCorrelationRules() ([]CorrelationRule, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return queryAllCorrelationRulesLocked(s.db)
}

// GetCorrelationRule loads one correlation rule by ID.
func (s *Store) GetCorrelationRule(id string) (*CorrelationRule, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := scanCorrelationRule(s.db.QueryRow(`SELECT `+correlationRuleSelectCols+` FROM assistant_correlation_rules WHERE id = ?`, cleanID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &r, nil
}

func validateCorrelationRuleFields(rule *CorrelationRule) error {
	rule.ID = strings.TrimSpace(rule.ID)
	rule.Name = strings.TrimSpace(rule.Name)
	rule.MatchExpr = strings.TrimSpace(rule.MatchExpr)
	rule.Action = strings.ToLower(strings.TrimSpace(rule.Action))
	rule.KeyPrefix = strings.ToLower(strings.Trim(strings.TrimSpace(rule.KeyPrefix), ":"))
	rule.ExtractRegex = strings.TrimSpace(rule.ExtractRegex)
	rule.TargetKind = strings.ToLower(strings.TrimSpace(rule.TargetKind))
	rule.Reason = strings.TrimSpace(rule.Reason)
	if rule.Name == "" {
		return newErr("correlation rule name is required", http.StatusBadRequest)
	}
	if rule.MatchExpr == "" {
		return newErr("match_expr is required", http.StatusBadRequest)
	}
	if _, err := CompileTriageRuleExpr(rule.MatchExpr); err != nil {
		return newErr(fmt.Sprintf("invalid match_expr: %v", err), http.StatusBadRequest)
	}
	if !validCorrelationRuleAction(rule.Action) {
		return newErr(fmt.Sprintf("unsupported correlation action %q", rule.Action), http.StatusBadRequest)
	}
	if rule.Action == CorrelationActionExtractKey || rule.Action == CorrelationActionGroupByKey {
		if rule.ExtractRegex == "" {
			return newErr("extract_regex is required for extract_key/group_by_key rules", http.StatusBadRequest)
		}
		if _, err := regexp.Compile(rule.ExtractRegex); err != nil {
			return newErr(fmt.Sprintf("invalid extract_regex: %v", err), http.StatusBadRequest)
		}
	}
	if rule.Action == CorrelationActionNeverGroup && rule.TargetKind == "" {
		return newErr("target_kind is required for never_group rules", http.StatusBadRequest)
	}
	if rule.Origin != TriageRuleOriginAgent {
		rule.Origin = TriageRuleOriginUser
	}
	return nil
}

// UpsertCorrelationRule validates and persists one correlation rule.
func (s *Store) UpsertCorrelationRule(rule CorrelationRule) (CorrelationRule, error) {
	if s == nil || s.db == nil {
		return CorrelationRule{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if err := validateCorrelationRuleFields(&rule); err != nil {
		return CorrelationRule{}, err
	}
	if rule.ID == "" {
		rule.ID = "crule-" + uuid.NewString()[:8]
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := scanCorrelationRule(s.db.QueryRow(`SELECT `+correlationRuleSelectCols+` FROM assistant_correlation_rules WHERE id = ?`, rule.ID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return CorrelationRule{}, err
	}
	if err == nil {
		rule.Origin = existing.Origin
		rule.CreatedAt = existing.CreatedAt
		rule.HitCount = existing.HitCount
		rule.LastHitAt = existing.LastHitAt
		if rule.Position <= 0 {
			rule.Position = existing.Position
		}
	} else {
		rule.CreatedAt = now
		if rule.Position <= 0 {
			var maxPos int
			_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM assistant_correlation_rules`).Scan(&maxPos)
			rule.Position = maxPos + 10
		}
	}
	rule.UpdatedAt = now
	if _, err := s.db.Exec(
		`INSERT INTO assistant_correlation_rules(
			id, position, name, enabled, origin, match_expr, action, key_prefix,
			extract_regex, target_kind, reason, hit_count, last_hit_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			position = excluded.position,
			name = excluded.name,
			enabled = excluded.enabled,
			match_expr = excluded.match_expr,
			action = excluded.action,
			key_prefix = excluded.key_prefix,
			extract_regex = excluded.extract_regex,
			target_kind = excluded.target_kind,
			reason = excluded.reason,
			updated_at = excluded.updated_at`,
		rule.ID, rule.Position, rule.Name, boolToSQLInt(rule.Enabled), rule.Origin,
		rule.MatchExpr, rule.Action, rule.KeyPrefix, rule.ExtractRegex, rule.TargetKind,
		rule.Reason, rule.HitCount, rule.LastHitAt, rule.CreatedAt, rule.UpdatedAt,
	); err != nil {
		return CorrelationRule{}, err
	}
	return rule, nil
}

// DeleteCorrelationRule removes a correlation rule by ID.
func (s *Store) DeleteCorrelationRule(id string) error {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_correlation_rules WHERE id = ?`, cleanID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr("correlation rule not found", http.StatusNotFound)
	}
	return nil
}

// RecordCorrelationRuleHit increments hit_count and last_hit_at on one rule.
func (s *Store) RecordCorrelationRuleHit(id, nowISO string) error {
	if s == nil || s.db == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_correlation_rules SET hit_count = hit_count + 1, last_hit_at = ? WHERE id = ?`,
		cmp.Or(strings.TrimSpace(nowISO), registry.NowISO()), strings.TrimSpace(id),
	)
	return err
}

func extractKeysByRegex(re *regexp.Regexp, prefix string, pkt DigestPacket, rawEvs []DigestRawEvent) []EntityKeyEntry {
	if re == nil {
		return nil
	}
	cleanPrefix := cmp.Or(strings.ToLower(strings.Trim(strings.TrimSpace(prefix), ":")), "custom")
	var texts []string
	texts = append(texts, pkt.Title, pkt.Summary, pkt.Subject, pkt.TraceKey)
	for _, l := range pkt.ExternalLinks {
		texts = append(texts, l.URL, l.Label)
	}
	for _, raw := range rawEvs {
		texts = append(texts, raw.Title, raw.Summary, raw.URL)
	}
	var out []EntityKeyEntry
	seen := make(map[string]bool)
	for _, txt := range texts {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(txt, 8) {
			val := ""
			if len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
				val = m[1]
			} else if len(m) >= 1 {
				val = m[0]
			}
			val = strings.ToLower(strings.TrimSpace(val))
			if val == "" {
				continue
			}
			fullKey := val
			if !strings.HasPrefix(fullKey, cleanPrefix+":") {
				fullKey = cleanPrefix + ":" + val
			}
			if seen[fullKey] {
				continue
			}
			seen[fullKey] = true
			out = append(out, EntityKeyEntry{
				Key:    fullKey,
				Kind:   "custom",
				Source: "correlation_rule",
			})
		}
	}
	return out
}

func buildPacketRuleEnvs(pkt DigestPacket, rawEvs []DigestRawEvent, busMap map[int64]events.Event) ([]events.Event, []TriageRuleEnv) {
	if len(rawEvs) == 0 {
		fallbackEv := events.Event{
			ID:          pkt.LatestEventID,
			Kind:        events.EventKindCustom,
			Type:        pkt.Subject,
			Source:      pkt.Category,
			Subject:     pkt.Subject,
			ChannelHint: pkt.SuggestedChannel,
			Title:       pkt.Title,
			Summary:     pkt.Summary,
			Severity:    pkt.Severity,
			CreatedAt:   pkt.FirstEventAt,
		}
		return []events.Event{fallbackEv}, []TriageRuleEnv{buildTriageRuleEnv(fallbackEv, pkt, nil)}
	}
	evs := make([]events.Event, 0, len(rawEvs))
	envs := make([]TriageRuleEnv, 0, len(rawEvs))
	for _, re := range rawEvs {
		ev, ok := busMap[re.RawEventID]
		if !ok {
			ev = busEventFromDigestRaw(pkt, re)
		}
		evs = append(evs, ev)
		envs = append(envs, buildTriageRuleEnv(ev, pkt, nil))
	}
	return evs, envs
}

// EvaluateCorrelationRulesForPacket runs enabled CorrelationRules on a packet and returns extracted keys, never_group kinds, and matched rule IDs.
func EvaluateCorrelationRulesForPacket(
	rules []CorrelationRule,
	pkt DigestPacket,
	rawEvs []DigestRawEvent,
	busMap map[int64]events.Event,
) (extraKeys []EntityKeyEntry, neverGroupKinds map[string]bool, hitRuleIDs []string) {
	if len(rules) == 0 {
		return nil, nil, nil
	}
	evs, envs := buildPacketRuleEnvs(pkt, rawEvs, busMap)
	seenKeys := make(map[string]bool)
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		matcher, err := CompileTriageRuleExpr(rule.MatchExpr)
		if err != nil {
			continue
		}
		matched := false
		for i := range envs {
			if matcher.Match(envs[i], &evs[i]) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		hitRuleIDs = appendUniqueString(hitRuleIDs, rule.ID)
		switch rule.Action {
		case CorrelationActionExtractKey, CorrelationActionGroupByKey:
			re, rErr := regexp.Compile(rule.ExtractRegex)
			if rErr != nil {
				continue
			}
			for _, ek := range extractKeysByRegex(re, rule.KeyPrefix, pkt, rawEvs) {
				if !seenKeys[ek.Key] {
					seenKeys[ek.Key] = true
					extraKeys = append(extraKeys, ek)
				}
			}
		case CorrelationActionNeverGroup:
			if rule.TargetKind != "" {
				if neverGroupKinds == nil {
					neverGroupKinds = make(map[string]bool)
				}
				neverGroupKinds[rule.TargetKind] = true
			}
		}
	}
	return extraKeys, neverGroupKinds, hitRuleIDs
}

// SimulateCorrelationRule dry-runs a candidate CorrelationRule over recent Digest packets.
func (e *Engine) SimulateCorrelationRule(rule CorrelationRule, limit int) (CorrelationRuleTestResponse, error) {
	if e == nil || e.store == nil {
		return CorrelationRuleTestResponse{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	tmp := rule
	if tmp.ID == "" {
		tmp.ID = "sim-rule"
	}
	if tmp.Name == "" {
		tmp.Name = "Dry run"
	}
	tmp.Enabled = true
	if err := validateCorrelationRuleFields(&tmp); err != nil {
		return CorrelationRuleTestResponse{}, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	page, err := e.store.ListDigestPacketsPage(DigestListOptions{Limit: limit})
	if err != nil {
		return CorrelationRuleTestResponse{}, err
	}
	resp := CorrelationRuleTestResponse{
		OK:           true,
		TotalChecked: len(page.Items),
		Samples:      []CorrelationRuleSample{},
	}
	for _, pkt := range page.Items {
		rawEvs, _ := e.store.ListDigestRawEvents(pkt.ID)
		busMap := e.loadBusEventsForRaw(rawEvs)
		keys, neverKinds, hits := EvaluateCorrelationRulesForPacket([]CorrelationRule{tmp}, pkt, rawEvs, busMap)
		if len(hits) == 0 {
			continue
		}
		resp.MatchedCount++
		if len(resp.Samples) < 12 {
			extracted := make([]string, 0, len(keys))
			for _, k := range keys {
				extracted = append(extracted, k.Key)
			}
			var tgtKind string
			for k := range neverKinds {
				tgtKind = k
				break
			}
			resp.Samples = append(resp.Samples, CorrelationRuleSample{
				DigestID:      pkt.ID,
				Category:      pkt.Category,
				Title:         pkt.Title,
				ExtractedKeys: extracted,
				TargetKind:    tgtKind,
				CreatedAt:     pkt.CreatedAt,
			})
		}
	}
	return resp, nil
}

func jevProbBucketName(p float64) string {
	switch {
	case p < 0.55:
		return "<0.55"
	case p < 0.75:
		return "0.55-0.75"
	case p < 0.85:
		return "0.75-0.85"
	case p < 0.90:
		return "0.85-0.90"
	default:
		return ">=0.90"
	}
}

// BuildGroupingCalibrationSummary aggregates link decisions and user split/merge feedback into actionable suggestions.
func (s *Store) BuildGroupingCalibrationSummary(limit int) (GroupingCalibrationSummary, error) {
	if s == nil || s.db == nil {
		return GroupingCalibrationSummary{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	evs, err := s.ListRecentBriefingLinkEvents(limit)
	if err != nil {
		return GroupingCalibrationSummary{}, err
	}
	rules, _ := s.ListCorrelationRules()
	lessons, _ := s.ListRecentGroupingLessons(6)
	if lessons == nil {
		lessons = []string{}
	}
	recentEvs := evs[:min(len(evs), 25)]
	if recentEvs == nil {
		recentEvs = []BriefingLinkEvent{}
	}

	sum := GroupingCalibrationSummary{
		TotalEvents:      len(evs),
		BySource:         map[string]int{},
		Recommendations:  []string{},
		RecentLessons:    lessons,
		RecentEvents:     recentEvs,
		ActiveRulesCount: len(rules),
		ExclusionsCount:  s.CountBriefingExclusions(),
	}

	bucketOrder := []string{"<0.55", "0.55-0.75", "0.75-0.85", "0.85-0.90", ">=0.90"}
	buckets := make(map[string]*GroupingBucketStats, len(bucketOrder))
	for _, name := range bucketOrder {
		buckets[name] = &GroupingBucketStats{Bucket: name}
	}
	mergePairCounts := make(map[string]int)
	splitBucketCounts := make(map[string]int)

	for _, ev := range evs {
		accumulateCalibrationEvent(&sum, ev, buckets, mergePairCounts, splitBucketCounts)
	}
	for _, name := range bucketOrder {
		b := buckets[name]
		if b.Total > 0 || b.Splits > 0 || b.Accepted > 0 || b.Rejected > 0 {
			sum.JevBuckets = append(sum.JevBuckets, *b)
		}
	}
	if sum.JevBuckets == nil {
		sum.JevBuckets = []GroupingBucketStats{}
	}
	appendCalibrationRecommendations(&sum, mergePairCounts, splitBucketCounts)
	return sum, nil
}

func accumulateCalibrationEvent(
	sum *GroupingCalibrationSummary,
	ev BriefingLinkEvent,
	buckets map[string]*GroupingBucketStats,
	mergePairCounts map[string]int,
	splitBucketCounts map[string]int,
) {
	if ev.LinkSource != "" {
		sum.BySource[ev.LinkSource]++
	}
	switch ev.EventKind {
	case "auto_attached":
		sum.AutoAttached++
	case "suggested":
		sum.Suggested++
	case "user_merged":
		sum.UserMerged++
		if len(ev.PeerTrackKinds) > 0 && ev.TrackKind != "" {
			pair := ev.TrackKind + "+" + ev.PeerTrackKinds[0]
			if ev.Repo != "" {
				pair += " (" + ev.Repo + ")"
			}
			mergePairCounts[pair]++
		}
	case "user_split":
		sum.UserSplit++
	case "user_accepted_link":
		sum.UserAccepted++
	case "user_rejected_link":
		sum.UserRejected++
	}
	if ev.JevProb <= 0 {
		return
	}
	bName := jevProbBucketName(ev.JevProb)
	st := buckets[bName]
	st.Total++
	switch ev.EventKind {
	case "user_split":
		st.Splits++
		splitBucketCounts[bName]++
	case "user_accepted_link":
		st.Accepted++
	case "user_rejected_link":
		st.Rejected++
	}
}

func appendCalibrationRecommendations(sum *GroupingCalibrationSummary, mergePairCounts, splitBucketCounts map[string]int) {
	if splitBucketCounts["0.85-0.90"] >= 2 {
		sum.Recommendations = append(sum.Recommendations,
			"2+ user splits occurred for Jev 0.85-0.90 links; consider raising jev_auto_attach_threshold to 0.90.")
	}
	if sum.UserAccepted >= 3 && sum.UserRejected == 0 {
		sum.Recommendations = append(sum.Recommendations,
			"Suggested link chips have 100% acceptance; consider slightly lowering jev_auto_attach_threshold.")
	}
	pairs := make([]string, 0, len(mergePairCounts))
	for p, cnt := range mergePairCounts {
		if cnt >= 2 {
			pairs = append(pairs, fmt.Sprintf("Repeated manual merges for %s (%dx); add a deterministic extract_key correlation rule.", p, cnt))
		}
	}
	slices.Sort(pairs)
	sum.Recommendations = append(sum.Recommendations, pairs...)
}
