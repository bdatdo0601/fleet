package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

var syntheticDigestEventSeq atomic.Int64

const digestPacketSelectCols = `
	id, trace_key, category, archetype, card_kind, workstream_key, workstream_label, goal_title, due_at,
	rolling_key, subject, suggested_channel, title, summary, severity,
	session_id, repo, event_count, latest_event_id, trusted, untrusted_events_json,
	bindings_json, external_links_json, settle_tier, first_event_at, settle_until,
	packet_state, sealed_at, packet_summary_json, triage_outcome, triage_rule_id,
	triage_actor, triage_reason, defer_until, defer_count, defer_wait_for,
	defer_on_timeout, triaged_at, worker_status, worker_run_id, worker_step, created_at, updated_at`

// AppendDigestEventInput holds normalized event attributes appended to a collecting Digest packet.
type AppendDigestEventInput struct {
	TargetDigestID               string
	TraceKey                     string
	Category                     string
	Archetype                    string
	CardKind                     string
	WorkstreamKey                string
	WorkstreamLabel              string
	GoalTitle                    string
	DueAt                        string
	RollingKey                   string
	Subject                      string
	SuggestedChannel             string
	Title                        string
	Summary                      string
	Severity                     string
	SessionID                    string
	Repo                         string
	Trusted                      bool
	PreserveVerifiedSlackAppURLs bool
	PreserveVerifiedGmailAppURLs bool
	UntrustedEvents              []UntrustedEventRef
	Bindings                     []TopicBinding
	ExternalLinks                []events.EventLink
	SettleTier                   SettleTierConfig
	RawEvent                     DigestRawEvent
	Now                          time.Time
}

func scanDigestPacket(scanner rowScanner) (DigestPacket, error) {
	var p DigestPacket
	var trustedInt int
	var untrustedJSON, bindingsJSON, linksJSON, summaryJSON string
	err := scanner.Scan(
		&p.ID, &p.TraceKey, &p.Category, &p.Archetype, &p.CardKind, &p.WorkstreamKey, &p.WorkstreamLabel, &p.GoalTitle, &p.DueAt,
		&p.RollingKey, &p.Subject, &p.SuggestedChannel,
		&p.Title, &p.Summary, &p.Severity, &p.SessionID, &p.Repo,
		&p.EventCount, &p.LatestEventID, &trustedInt, &untrustedJSON,
		&bindingsJSON, &linksJSON, &p.SettleTier, &p.FirstEventAt, &p.SettleUntil,
		&p.PacketState, &p.SealedAt, &summaryJSON, &p.TriageOutcome, &p.TriageRuleID,
		&p.TriageActor, &p.TriageReason, &p.DeferUntil, &p.DeferCount, &p.DeferWaitFor,
		&p.DeferOnTimeout, &p.TriagedAt, &p.WorkerStatus, &p.WorkerRunID, &p.WorkerStep, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return DigestPacket{}, err
	}
	p.Trusted = trustedInt != 0
	p.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedJSON)
	if strings.TrimSpace(bindingsJSON) != "" && strings.TrimSpace(bindingsJSON) != "[]" {
		_ = json.Unmarshal([]byte(bindingsJSON), &p.Bindings)
	}
	p.ExternalLinks = unmarshalExternalLinksJSON(linksJSON)
	if strings.TrimSpace(summaryJSON) != "" {
		var ps PacketSummary
		if json.Unmarshal([]byte(summaryJSON), &ps) == nil && ps.Headline != "" {
			p.PacketSummary = &ps
		}
	}
	return p, nil
}

func insertPacketRawEventTx(tx *sql.Tx, digestID string, re DigestRawEvent) (int, error) {
	if re.RawEventID == 0 {
		return 0, nil
	}
	itemsJSON := marshalDigestJSON(re.Items, "[]")
	hintsJSON := "{}"
	if re.TriageHints != nil {
		hintsJSON = marshalDigestJSON(re.TriageHints, "{}")
	}
	res, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_digest_events(
			digest_id, raw_event_id, event_type, source, actor, title, summary, url,
			severity, trusted, trust_source, evidence_json, payload_excerpt, items_json, triage_hints_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		digestID, re.RawEventID, re.EventType, re.Source, re.Actor,
		truncateText(re.Title, 200), truncateText(re.Summary, 1600),
		events.SanitizeExternalWebURL(re.URL), cmp.Or(re.Severity, "info"),
		boolToSQLInt(re.Trusted), truncateText(re.TrustSource, 160),
		encodeEvidence(re.Evidence), re.PayloadExcerpt, itemsJSON, hintsJSON,
		cmp.Or(re.CreatedAt, registry.NowISO()),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func findOpenCollectingPacketTx(tx *sql.Tx, traceKey, category, subject string, maxEvents int) (DigestPacket, bool, error) {
	if traceKey != "" {
		pkt, err := scanDigestPacket(tx.QueryRow(
			`SELECT `+digestPacketSelectCols+` FROM assistant_digests
			 WHERE packet_state IN (?, ?) AND trace_key = ?
			 ORDER BY CASE WHEN packet_state = ? THEN 0 ELSE 1 END ASC, updated_at DESC, id DESC LIMIT 1`,
			PacketStateCollecting, PacketStateDeferred, traceKey, PacketStateCollecting,
		))
		if err == nil {
			if maxEvents <= 0 || pkt.EventCount < maxEvents {
				return pkt, true, nil
			}
			return DigestPacket{}, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return DigestPacket{}, false, err
		}
	}
	if subject != "" && !sharedSubject(subject) && !hasHistoryKey(traceKey) {
		pkt, err := scanDigestPacket(tx.QueryRow(
			`SELECT `+digestPacketSelectCols+` FROM assistant_digests
			 WHERE packet_state = ? AND category = ? AND subject = ?
			 ORDER BY updated_at DESC, id DESC LIMIT 1`,
			PacketStateCollecting, category, subject,
		))
		if err == nil {
			if maxEvents <= 0 || pkt.EventCount < maxEvents {
				return pkt, true, nil
			}
			return DigestPacket{}, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return DigestPacket{}, false, err
		}
	}
	return DigestPacket{}, false, nil
}

// AppendEventToDigestPacket appends one event into an open collecting Digest packet (or creates a new one).
// It returns the updated packet, whether a new packet was created, and any persistence error.
func (s *Store) AppendEventToDigestPacket(in AppendDigestEventInput) (DigestPacket, bool, error) {
	if s == nil || s.db == nil {
		return DigestPacket{}, false, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowISO := formatTimerUTC(now)
	maxEvents := max(in.SettleTier.MaxEventsPerPacket, 1)
	if in.SettleTier.MaxEventsPerPacket <= 0 {
		maxEvents = 25
	}
	if in.RawEvent.RawEventID == 0 && strings.TrimSpace(in.RawEvent.EventType) != "" {
		in.RawEvent.RawEventID = -(now.UTC().UnixNano() + syntheticDigestEventSeq.Add(1))
	}

	category := cmp.Or(strings.ToLower(strings.TrimSpace(in.Category)), "other")
	subject := truncateText(strings.TrimSpace(in.Subject), 240)
	traceKey := truncateText(strings.ToLower(strings.TrimSpace(in.TraceKey)), 200)

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestPacket{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, found, err := findTargetOrMatchingOpenPacketTx(tx, in.TargetDigestID, traceKey, category, subject, maxEvents)
	if err != nil {
		return DigestPacket{}, false, err
	}
	if !found {
		return createNewDigestPacketTx(tx, in, traceKey, category, subject, nowISO)
	}
	return appendToExistingDigestPacketTx(tx, existing, in, maxEvents, nowISO)
}

func findTargetOrMatchingOpenPacketTx(tx *sql.Tx, targetID, traceKey, category, subject string, maxEvents int) (DigestPacket, bool, error) {
	if cleanID := strings.TrimSpace(targetID); cleanID != "" {
		pkt, err := scanDigestPacket(tx.QueryRow(
			`SELECT `+digestPacketSelectCols+` FROM assistant_digests
			 WHERE id = ? AND packet_state = ?`,
			cleanID, PacketStateCollecting,
		))
		if err == nil {
			if maxEvents <= 0 || pkt.EventCount < maxEvents {
				return pkt, true, nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return DigestPacket{}, false, err
		}
	}
	return findOpenCollectingPacketTx(tx, traceKey, category, subject, maxEvents)
}

// HasOpenCollectingPacketMatch reports whether deterministic keys match an open collecting Digest packet.
func (s *Store) HasOpenCollectingPacketMatch(traceKey, category, subject string, maxEvents int) bool {
	if s == nil || s.db == nil {
		return false
	}
	cat := cmp.Or(strings.ToLower(strings.TrimSpace(category)), "other")
	subj := truncateText(strings.TrimSpace(subject), 240)
	tk := truncateText(strings.ToLower(strings.TrimSpace(traceKey)), 200)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()
	_, found, err := findOpenCollectingPacketTx(tx, tk, cat, subj, maxEvents)
	return err == nil && found
}

// ListOpenCollectingPackets returns up to limit recent open collecting Digest packets in category.
func (s *Store) ListOpenCollectingPackets(category string, limit int) ([]DigestPacket, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 6
	}
	cleanCat := strings.ToLower(strings.TrimSpace(category))
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT `+digestPacketSelectCols+` FROM assistant_digests
		 WHERE packet_state = ? AND category = ?
		 ORDER BY updated_at DESC, id DESC LIMIT ?`,
		PacketStateCollecting, cleanCat, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DigestPacket
	for rows.Next() {
		pkt, sErr := scanDigestPacket(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, pkt)
	}
	return out, rows.Err()
}

func createNewDigestPacketTx(tx *sql.Tx, in AppendDigestEventInput, traceKey, category, subject, nowISO string) (DigestPacket, bool, error) {
	suggestedCh := normalizeDigestChannel(in.SuggestedChannel)
	sev := cmp.Or(strings.ToLower(strings.TrimSpace(in.Severity)), "info")
	tierID := cmp.Or(strings.TrimSpace(in.SettleTier.ID), "default")
	settleUntil := computeSettleUntilISO(nowISO, nowISO, in.SettleTier.DebounceSeconds, in.SettleTier.MaxWaitSeconds)
	pkt := DigestPacket{
		ID:               "dg-" + uuid.NewString()[:8],
		TraceKey:         traceKey,
		Category:         category,
		Archetype:        cmp.Or(events.NormalizeArchetype(in.Archetype), MatchStreamProfileByCategory(category, nil).Archetype),
		CardKind:         truncateText(strings.ToLower(strings.TrimSpace(in.CardKind)), 48),
		WorkstreamKey:    normalizeWorkstreamKey(in.WorkstreamKey),
		WorkstreamLabel:  truncateText(strings.TrimSpace(in.WorkstreamLabel), 80),
		GoalTitle:        truncateText(strings.TrimSpace(in.GoalTitle), 120),
		DueAt:            truncateText(strings.TrimSpace(in.DueAt), 64),
		RollingKey:       strings.ToLower(strings.TrimSpace(in.RollingKey)),
		Subject:          subject,
		SuggestedChannel: suggestedCh,
		Title:            truncateText(cmp.Or(strings.TrimSpace(in.Title), in.RawEvent.Title, "Event Packet"), 160),
		Summary:          truncateText(cmp.Or(strings.TrimSpace(in.Summary), in.RawEvent.Summary), 1200),
		Severity:         sev,
		SessionID:        strings.TrimSpace(in.SessionID),
		Repo:             strings.TrimSpace(in.Repo),
		EventCount:       1,
		LatestEventID:    in.RawEvent.RawEventID,
		Trusted:          in.Trusted && (in.RawEvent.RawEventID == 0 || in.RawEvent.Trusted),
		UntrustedEvents:  NormalizeUntrustedEventRefs(in.UntrustedEvents),
		Bindings:         in.Bindings,
		ExternalLinks:    events.MergeLinks(maxDigestExternalLinks, in.ExternalLinks),
		SettleTier:       tierID,
		FirstEventAt:     nowISO,
		SettleUntil:      settleUntil,
		PacketState:      PacketStateCollecting,
		CreatedAt:        nowISO,
		UpdatedAt:        nowISO,
	}
	if _, err := tx.Exec(
		`INSERT INTO assistant_digests(
			id, trace_key, category, archetype, card_kind, workstream_key, workstream_label, goal_title, due_at,
			rolling_key, subject, suggested_channel, title, summary, severity,
			session_id, repo, event_count, latest_event_id, trusted, untrusted_events_json,
			bindings_json, external_links_json, settle_tier, first_event_at, settle_until,
			packet_state, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		pkt.ID, pkt.TraceKey, pkt.Category, pkt.Archetype, pkt.CardKind, pkt.WorkstreamKey, pkt.WorkstreamLabel, pkt.GoalTitle, pkt.DueAt,
		pkt.RollingKey, pkt.Subject, pkt.SuggestedChannel,
		pkt.Title, pkt.Summary, pkt.Severity, pkt.SessionID, pkt.Repo,
		pkt.EventCount, pkt.LatestEventID, boolToSQLInt(pkt.Trusted),
		marshalUntrustedEventsJSON(pkt.UntrustedEvents),
		marshalDigestJSON(pkt.Bindings, "[]"),
		marshalExternalLinksJSON(pkt.ExternalLinks),
		pkt.SettleTier, pkt.FirstEventAt, pkt.SettleUntil,
		pkt.PacketState, pkt.CreatedAt, pkt.UpdatedAt,
	); err != nil {
		return DigestPacket{}, false, err
	}
	if _, err := insertPacketRawEventTx(tx, pkt.ID, in.RawEvent); err != nil {
		return DigestPacket{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return DigestPacket{}, false, err
	}
	if in.RawEvent.RawEventID != 0 {
		pkt.RawEvents = []DigestRawEvent{in.RawEvent}
	}
	return pkt, true, nil
}

func applyExistingDigestV9Fields(existing *DigestPacket, in AppendDigestEventInput) {
	if arch := events.NormalizeArchetype(in.Archetype); arch != "" && existing.Archetype == "" {
		existing.Archetype = arch
	}
	if rk := strings.ToLower(strings.TrimSpace(in.RollingKey)); rk != "" && existing.RollingKey == "" {
		existing.RollingKey = rk
	}
	if existing.CardKind == "" && strings.TrimSpace(in.CardKind) != "" {
		existing.CardKind = truncateText(strings.ToLower(strings.TrimSpace(in.CardKind)), 48)
	}
	if existing.WorkstreamKey == "" && strings.TrimSpace(in.WorkstreamKey) != "" {
		existing.WorkstreamKey = normalizeWorkstreamKey(in.WorkstreamKey)
		existing.WorkstreamLabel = truncateText(strings.TrimSpace(in.WorkstreamLabel), 80)
	}
	if existing.GoalTitle == "" && strings.TrimSpace(in.GoalTitle) != "" {
		existing.GoalTitle = truncateText(strings.TrimSpace(in.GoalTitle), 120)
	}
	if strings.TrimSpace(in.DueAt) != "" {
		existing.DueAt = truncateText(strings.TrimSpace(in.DueAt), 64)
	}
}

func appendToExistingDigestPacketTx(tx *sql.Tx, existing DigestPacket, in AppendDigestEventInput, maxEvents int, nowISO string) (DigestPacket, bool, error) {
	sev := cmp.Or(strings.ToLower(strings.TrimSpace(in.Severity)), "info")
	tierID := cmp.Or(strings.TrimSpace(in.SettleTier.ID), "default")
	inserted, err := insertPacketRawEventTx(tx, existing.ID, in.RawEvent)
	if err != nil {
		return DigestPacket{}, false, err
	}
	existing.EventCount = max(existing.EventCount+inserted, 1)
	if in.RawEvent.RawEventID > existing.LatestEventID {
		existing.LatestEventID = in.RawEvent.RawEventID
	}
	if !in.Trusted || (in.RawEvent.RawEventID > 0 && !in.RawEvent.Trusted) {
		existing.Trusted = false
	}
	existing.UntrustedEvents = NormalizeUntrustedEventRefs(append(existing.UntrustedEvents, in.UntrustedEvents...))
	existing.Bindings = mergeDigestBindings(existing.Bindings, in.Bindings)
	existing.ExternalLinks = events.MergeLinks(maxDigestExternalLinks, append(existing.ExternalLinks, in.ExternalLinks...))
	if !existing.Trusted {
		existing.ExternalLinks = stripUntrustedAppURLs(existing.ExternalLinks, verifiedAppURLPolicy{
			allowSlack: in.PreserveVerifiedSlackAppURLs,
			allowGmail: in.PreserveVerifiedGmailAppURLs,
		})
	}
	existing.Severity = higherSeverity(existing.Severity, sev)
	existing.SessionID = cmp.Or(existing.SessionID, strings.TrimSpace(in.SessionID))
	existing.Repo = cmp.Or(existing.Repo, strings.TrimSpace(in.Repo))
	applyExistingDigestV9Fields(&existing, in)
	if in.Title != "" && len(in.Title) >= len(existing.Title) {
		existing.Title = truncateText(strings.TrimSpace(in.Title), 160)
	}
	if in.Summary != "" {
		existing.Summary = truncateText(strings.TrimSpace(in.Summary), 1200)
	}
	wokeFromDeferred := existing.PacketState == PacketStateDeferred
	if wokeFromDeferred {
		existing.PacketState = PacketStateCollecting
		existing.DeferUntil = ""
		existing.SettleUntil = nowISO
	} else {
		updateDigestSettleWindow(&existing, in, maxEvents, tierID, nowISO)
	}
	existing.UpdatedAt = nowISO

	if _, err := tx.Exec(
		`UPDATE assistant_digests
		 SET archetype = ?, card_kind = ?, workstream_key = ?, workstream_label = ?, goal_title = ?, due_at = ?,
		     rolling_key = ?, title = ?, summary = ?, severity = ?, session_id = ?, repo = ?,
		     event_count = ?, latest_event_id = ?, trusted = ?, untrusted_events_json = ?,
		     bindings_json = ?, external_links_json = ?, settle_tier = ?, settle_until = ?,
		     packet_state = ?, defer_until = ?, updated_at = ?
		 WHERE id = ?`,
		existing.Archetype, existing.CardKind, existing.WorkstreamKey, existing.WorkstreamLabel, existing.GoalTitle, existing.DueAt,
		existing.RollingKey, existing.Title, existing.Summary, existing.Severity, existing.SessionID, existing.Repo,
		existing.EventCount, existing.LatestEventID, boolToSQLInt(existing.Trusted),
		marshalUntrustedEventsJSON(existing.UntrustedEvents),
		marshalDigestJSON(existing.Bindings, "[]"),
		marshalExternalLinksJSON(existing.ExternalLinks),
		existing.SettleTier, existing.SettleUntil,
		existing.PacketState, existing.DeferUntil, existing.UpdatedAt, existing.ID,
	); err != nil {
		return DigestPacket{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return DigestPacket{}, false, err
	}
	return existing, false, nil
}

func updateDigestSettleWindow(existing *DigestPacket, in AppendDigestEventInput, maxEvents int, tierID, nowISO string) {
	if in.SettleTier.DebounceSeconds == 0 || tierID == "immediate" {
		existing.SettleTier = tierID
		existing.SettleUntil = nowISO
		return
	}
	candSettle := computeSettleUntilISO(existing.FirstEventAt, nowISO, in.SettleTier.DebounceSeconds, in.SettleTier.MaxWaitSeconds)
	if existing.EventCount >= maxEvents {
		candSettle = nowISO
	}
	if existing.SettleUntil == "" || candSettle < existing.SettleUntil || existing.SettleTier != "immediate" {
		existing.SettleUntil = candSettle
	}
	if existing.SettleTier == "default" && tierID != "default" {
		existing.SettleTier = tierID
	}
}

func (s *Store) reclaimStuckDigests(now time.Time, maxAge time.Duration, state, tsCol string, clearWorker bool) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	cutoffISO := formatTimerUTC(now.UTC().Add(-maxAge))
	nowISO := formatTimerUTC(now.UTC())
	setWorker := ""
	if clearWorker {
		setWorker = "worker_status = '', worker_step = '', worker_run_id = '', "
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_digests
		 SET packet_state = ?, settle_until = ?, `+setWorker+`updated_at = ?
		 WHERE packet_state = ? AND `+tsCol+` != '' AND `+tsCol+` <= ?`,
		PacketStateCollecting, nowISO, nowISO, state, cutoffISO,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ReclaimStuckTriagingDigests returns packets stuck in 'triaging' past maxAge back to 'collecting'.
func (s *Store) ReclaimStuckTriagingDigests(now time.Time, maxAge time.Duration) (int, error) {
	return s.reclaimStuckDigests(now, maxAge, PacketStateTriaging, "sealed_at", false)
}

// ClaimDueDigestPackets atomically transitions due collecting/deferred packets to 'triaging' and stamps sealed_at.
func (s *Store) ClaimDueDigestPackets(now time.Time, maxPendingPackets, limit int, force bool) ([]DigestPacket, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if limit <= 0 {
		limit = 20
	}
	nowISO := formatTimerUTC(now.UTC())

	s.mu.Lock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var collectingCount int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateCollecting).Scan(&collectingCount)
	backlogDue := force || (maxPendingPackets > 0 && collectingCount >= maxPendingPackets)

	var rows *sql.Rows
	if backlogDue {
		rows, err = tx.Query(
			`SELECT `+digestPacketSelectCols+` FROM assistant_digests
			 WHERE packet_state IN (?, ?)
			 ORDER BY first_event_at ASC, id ASC LIMIT ?`,
			PacketStateCollecting, PacketStateDeferred, limit,
		)
	} else {
		rows, err = tx.Query(
			`SELECT `+digestPacketSelectCols+` FROM assistant_digests
			 WHERE (packet_state = ? AND (settle_until = '' OR settle_until <= ?))
			    OR (packet_state = ? AND (defer_until = '' OR defer_until <= ?))
			 ORDER BY first_event_at ASC, id ASC LIMIT ?`,
			PacketStateCollecting, nowISO, PacketStateDeferred, nowISO, limit,
		)
	}
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	claimed := make([]DigestPacket, 0, limit)
	for rows.Next() {
		pkt, sErr := scanDigestPacket(rows)
		if sErr != nil {
			_ = rows.Close()
			s.mu.Unlock()
			return nil, sErr
		}
		claimed = append(claimed, pkt)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}

	for i := range claimed {
		claimed[i].PacketState = PacketStateTriaging
		claimed[i].SealedAt = nowISO
		claimed[i].UpdatedAt = nowISO
		if _, err := tx.Exec(
			`UPDATE assistant_digests SET packet_state = ?, sealed_at = ?, updated_at = ? WHERE id = ?`,
			PacketStateTriaging, nowISO, nowISO, claimed[i].ID,
		); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()

	if len(claimed) > 0 {
		ids := make([]string, len(claimed))
		for i := range claimed {
			ids[i] = claimed[i].ID
		}
		if rawMap, rErr := s.ListDigestRawEventsByDigestIDs(ids); rErr == nil {
			for i := range claimed {
				claimed[i].RawEvents = rawMap[claimed[i].ID]
			}
		}
	}
	return claimed, nil
}

// ClaimSingleDigestPacket atomically claims and seals one collecting/deferred Digest packet into 'triaging'.
func (s *Store) ClaimSingleDigestPacket(digestID string, now time.Time) (DigestPacket, bool, error) {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanID == "" {
		return DigestPacket{}, false, nil
	}
	nowISO := formatTimerUTC(now.UTC())
	s.mu.Lock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return DigestPacket{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE assistant_digests SET packet_state = ?, sealed_at = ?, updated_at = ?
		 WHERE id = ? AND packet_state IN (?, ?, ?)`,
		PacketStateTriaging, nowISO, nowISO, cleanID, PacketStateCollecting, PacketStateDeferred, PacketStateEnriching,
	)
	if err != nil {
		s.mu.Unlock()
		return DigestPacket{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		s.mu.Unlock()
		return DigestPacket{}, false, nil
	}
	pkt, sErr := scanDigestPacket(tx.QueryRow(
		`SELECT `+digestPacketSelectCols+` FROM assistant_digests WHERE id = ? LIMIT 1`,
		cleanID,
	))
	if sErr != nil {
		s.mu.Unlock()
		return DigestPacket{}, false, sErr
	}
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		return DigestPacket{}, false, err
	}
	s.mu.Unlock()

	if raws, rErr := s.ListDigestRawEvents(cleanID); rErr == nil {
		pkt.RawEvents = raws
	}
	return pkt, true, nil
}

// SaveDigestPacketSummary persists the Stage 1 compacted PacketSummary onto a sealed Digest packet.
func (s *Store) SaveDigestPacketSummary(digestID string, summary PacketSummary) error {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.Exec(
		`UPDATE assistant_digests SET packet_summary_json = ?, updated_at = ? WHERE id = ?`,
		string(raw), registry.NowISO(), cleanID,
	)
	return err
}

// CommitDigestTriageOutcome stamps the final Stage 0/Stage 2 Triage outcome onto a Digest packet.
func (s *Store) CommitDigestTriageOutcome(digestID, outcome, ruleID, actor, reason, triagedAtISO string) error {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(triagedAtISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_digests
		 SET packet_state = ?, triage_outcome = ?, triage_rule_id = ?, triage_actor = ?, triage_reason = ?, triaged_at = ?, worker_status = '', worker_run_id = '', worker_step = '', updated_at = ?
		 WHERE id = ?`,
		PacketStateTriaged, outcome, strings.TrimSpace(ruleID), strings.TrimSpace(actor),
		truncateText(strings.TrimSpace(reason), 400), ts, ts, cleanID,
	)
	return err
}

// MarkDigestDeferred transitions a sealed Digest packet to deferred until deferUntilISO.
func (s *Store) MarkDigestDeferred(digestID, deferUntilISO, waitFor, onTimeout, actor, reason, nowISO string) error {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_digests
		 SET packet_state = ?, triage_outcome = ?, triage_actor = ?, triage_reason = ?,
		     defer_until = ?, defer_count = defer_count + 1, defer_wait_for = ?, defer_on_timeout = ?, updated_at = ?
		 WHERE id = ?`,
		PacketStateDeferred, TriageOutcomeDeferred, strings.TrimSpace(actor),
		truncateText(strings.TrimSpace(reason), 400), deferUntilISO,
		truncateText(strings.TrimSpace(waitFor), 160), strings.TrimSpace(onTimeout), ts, cleanID,
	)
	return err
}

// ResetDigestForRetriage returns a triaged or deferred packet to 'collecting' with immediate settle_until for re-triage.
func (s *Store) ResetDigestForRetriage(digestID string) (DigestPacket, error) {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil {
		return DigestPacket{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	res, err := s.db.Exec(
		`UPDATE assistant_digests
		 SET packet_state = ?, settle_until = ?, triage_outcome = '', triage_rule_id = '', triage_actor = '',
		     triage_reason = '', defer_until = '', triaged_at = '', updated_at = ?
		 WHERE id = ?`,
		PacketStateCollecting, nowISO, nowISO, cleanID,
	)
	s.mu.Unlock()
	if err != nil {
		return DigestPacket{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return DigestPacket{}, newErr(fmt.Sprintf("digest %q not found", cleanID), http.StatusNotFound)
	}
	pkt, err := s.GetDigestPacket(cleanID)
	if err != nil || pkt == nil {
		return DigestPacket{}, newErr(fmt.Sprintf("digest %q not found", cleanID), http.StatusNotFound)
	}
	return *pkt, nil
}

// GetDigestPacket loads one DigestPacket by ID along with its raw events and any linked briefing ID.
func (s *Store) GetDigestPacket(id string) (*DigestPacket, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	pkt, err := scanDigestPacket(s.db.QueryRow(`SELECT `+digestPacketSelectCols+` FROM assistant_digests WHERE id = ?`, cleanID))
	var briefingID string
	if err == nil {
		_ = s.db.QueryRow(
			`SELECT briefing_id FROM assistant_briefing_digests WHERE digest_id = ? ORDER BY linked_at DESC LIMIT 1`,
			cleanID,
		).Scan(&briefingID)
	}
	s.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pkt.BriefingID = briefingID
	if raws, rErr := s.ListDigestRawEvents(cleanID); rErr == nil {
		pkt.RawEvents = raws
	}
	return &pkt, nil
}

// ListDigestRawEventsByDigestIDs loads raw events for multiple digest IDs in chronological order.
func (s *Store) ListDigestRawEventsByDigestIDs(digestIDs []string) (map[string][]DigestRawEvent, error) {
	out := make(map[string][]DigestRawEvent, len(digestIDs))
	if s == nil || s.db == nil || len(digestIDs) == 0 {
		return out, nil
	}
	for _, did := range digestIDs {
		clean := strings.TrimSpace(did)
		if clean == "" {
			continue
		}
		if _, exists := out[clean]; exists {
			continue
		}
		if raws, err := s.ListDigestRawEvents(clean); err == nil && len(raws) > 0 {
			out[clean] = raws
		}
	}
	return out, nil
}

func buildDigestPacketListWhere(opts DigestListOptions) (string, []any) {
	where := make([]string, 0, 5)
	args := make([]any, 0, 7)
	if ps := strings.ToLower(strings.TrimSpace(opts.PacketState)); ps != "" && ps != "all" {
		where = append(where, "packet_state = ?")
		args = append(args, ps)
	}
	if oc := strings.ToLower(strings.TrimSpace(opts.Outcome)); oc != "" && oc != "all" {
		where = append(where, "triage_outcome = ?")
		args = append(args, oc)
	}
	if cat := strings.ToLower(strings.TrimSpace(opts.Category)); cat != "" && cat != "all" {
		where = append(where, "LOWER(category) = ?")
		args = append(args, cat)
	}
	if ch := strings.ToLower(strings.TrimSpace(opts.Channel)); ch != "" && ch != "all" {
		where = append(where, "LOWER(suggested_channel) = ?")
		args = append(args, ch)
	}
	if curTs, curID, ok := strings.Cut(strings.TrimSpace(opts.Before), "|"); ok && curTs != "" && curID != "" {
		where = append(where, "(updated_at < ? OR (updated_at = ? AND id < ?))")
		args = append(args, curTs, curTs, curID)
	}
	if len(where) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

func (s *Store) queryDigestPacketsPageLocked(whereSQL string, queryArgs []any, limit int) ([]DigestPacket, error) {
	rows, err := s.db.Query(
		`SELECT `+digestPacketSelectCols+` FROM assistant_digests`+whereSQL+` ORDER BY updated_at DESC, id DESC LIMIT ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]DigestPacket, 0, limit)
	for rows.Next() {
		pkt, sErr := scanDigestPacket(rows)
		if sErr != nil {
			return nil, sErr
		}
		items = append(items, pkt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// ListDigestPacketsPage returns cursor-paginated Digest packets plus packet-state counts.
func (s *Store) ListDigestPacketsPage(opts DigestListOptions) (DigestPage, error) {
	if s == nil || s.db == nil {
		return DigestPage{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 40
	}
	limit = min(limit, 200)

	whereSQL, args := buildDigestPacketListWhere(opts)
	queryArgs := append(slicesCloneAny(args), limit+1)

	s.mu.Lock()
	var collecting, triaging, enriching, deferred, triaged, digestOnly int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateCollecting).Scan(&collecting)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateTriaging).Scan(&triaging)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateEnriching).Scan(&enriching)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateDeferred).Scan(&deferred)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state = ?`, PacketStateTriaged).Scan(&triaged)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE triage_outcome = ?`, TriageOutcomeDigestOnly).Scan(&digestOnly)

	items, err := s.queryDigestPacketsPageLocked(whereSQL, queryArgs, limit)
	if err != nil {
		s.mu.Unlock()
		return DigestPage{}, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	nextCursor := ""
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		nextCursor = last.UpdatedAt + "|" + last.ID
	}
	for i := range items {
		_ = s.db.QueryRow(
			`SELECT briefing_id FROM assistant_briefing_digests WHERE digest_id = ? ORDER BY linked_at DESC LIMIT 1`,
			items[i].ID,
		).Scan(&items[i].BriefingID)
	}
	s.mu.Unlock()

	if len(items) > 0 {
		ids := make([]string, len(items))
		for i := range items {
			ids[i] = items[i].ID
		}
		if rawMap, rErr := s.ListDigestRawEventsByDigestIDs(ids); rErr == nil {
			for i := range items {
				items[i].RawEvents = rawMap[items[i].ID]
			}
		}
	}

	return DigestPage{
		Items:           items,
		NextCursor:      nextCursor,
		HasMore:         hasMore,
		CollectingCount: collecting,
		TriagingCount:   triaging,
		EnrichingCount:  enriching,
		DeferredCount:   deferred,
		TriagedCount:    triaged,
		DigestOnlyCount: digestOnly,
		NoiseCount:      0,
	}, nil
}

// CountPendingDigests returns the number of collecting or deferred Digest packets awaiting Triage.
func (s *Store) CountPendingDigests() int {
	if s == nil || s.db == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state IN (?, ?)`, PacketStateCollecting, PacketStateDeferred).Scan(&n)
	return n
}

// PruneOldDigests removes triaged Digest packets older than retainDays and unlinked events.
func (s *Store) PruneOldDigests(now time.Time, retainDays int) (int64, error) {
	if s == nil || s.db == nil || retainDays <= 0 {
		return 0, nil
	}
	cutoffISO := formatTimerUTC(now.UTC().AddDate(0, 0, -retainDays))
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`DELETE FROM assistant_digests WHERE packet_state = ? AND updated_at < ?`,
		PacketStateTriaged, cutoffISO,
	)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	_, _ = s.db.Exec(`DELETE FROM assistant_digest_events WHERE digest_id NOT IN (SELECT id FROM assistant_digests)`)
	return deleted, nil
}

func slicesCloneAny(src []any) []any {
	out := make([]any, len(src))
	copy(out, src)
	return out
}
