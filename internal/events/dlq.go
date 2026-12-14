package events

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// Dead event stages.
const (
	DeadEventStageIngestion = "ingestion"
	DeadEventStageConsumer  = "consumer"
	DeadEventStageTriage    = "triage"
	DeadEventStageInbox     = "inbox"
)

// Dead event statuses.
const (
	DeadEventStatusDead      = "dead"
	DeadEventStatusReplayed  = "replayed"
	DeadEventStatusDiscarded = "discarded"
)

// Dead event canonical error codes.
const (
	DeadEventErrInvalidSignature = "invalid_signature"
	DeadEventErrSchemaInvalid    = "schema_invalid"
	DeadEventErrNormalizer       = "normalizer_error"
	DeadEventErrDeliveryFailed   = "delivery_failed"
	DeadEventErrHandlerError     = "handler_error"
	DeadEventErrMaxAttempts      = "max_attempts"

	deadEventRetentionDays = 30
	deadEventMaxRows       = 2000
	deadEventAlertType     = "infra.dead_event"
)

// DeadEvent records a failed ingestion, consumer delivery, triage, or inbox item isolated in the DLQ.
type DeadEvent struct {
	ID             int64  `json:"id"`
	Stage          string `json:"stage"`
	Consumer       string `json:"consumer"`
	RawEventID     int64  `json:"raw_event_id,omitempty"`
	DigestID       string `json:"digest_id,omitempty"`
	InboxID        int64  `json:"inbox_id,omitempty"`
	Source         string `json:"source,omitempty"`
	EventType      string `json:"event_type,omitempty"`
	RawPayloadJSON string `json:"raw_payload_json,omitempty"`
	HeadersJSON    string `json:"headers_json,omitempty"`
	ErrorCode      string `json:"error_code"`
	ErrorMessage   string `json:"error_message"`
	Attempts       int    `json:"attempts"`
	Status         string `json:"status"`
	Note           string `json:"note,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	ReplayedAt     string `json:"replayed_at,omitempty"`
}

// DeadEventFilter scopes queries against dead_events.
type DeadEventFilter struct {
	Stage    string
	Consumer string
	Status   string
	BeforeID int64
	Limit    int
}

const deadEventSelectCols = `id, stage, consumer, raw_event_id, digest_id, inbox_id, source, event_type,
	raw_payload_json, headers_json, error_code, error_message, attempts, status, note, created_at, updated_at, replayed_at`

func scanDeadEvent(scanner interface{ Scan(...any) error }) (DeadEvent, error) {
	var d DeadEvent
	if err := scanner.Scan(
		&d.ID, &d.Stage, &d.Consumer, &d.RawEventID, &d.DigestID, &d.InboxID,
		&d.Source, &d.EventType, &d.RawPayloadJSON, &d.HeadersJSON,
		&d.ErrorCode, &d.ErrorMessage, &d.Attempts, &d.Status, &d.Note,
		&d.CreatedAt, &d.UpdatedAt, &d.ReplayedAt,
	); err != nil {
		return DeadEvent{}, err
	}
	return d, nil
}

func normalizeDeadEventStage(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeadEventStageIngestion, DeadEventStageConsumer, DeadEventStageTriage, DeadEventStageInbox:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return DeadEventStageConsumer
	}
}

func normalizeDeadEventStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeadEventStatusDead, DeadEventStatusReplayed, DeadEventStatusDiscarded:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return DeadEventStatusDead
	}
}

func normalizeDeadEventErrorCode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeadEventErrInvalidSignature, DeadEventErrSchemaInvalid, DeadEventErrNormalizer,
		DeadEventErrDeliveryFailed, DeadEventErrHandlerError, DeadEventErrMaxAttempts:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return DeadEventErrHandlerError
	}
}

// RecordDeadEvent persists a dead event in events.db and enforces retention/row caps.
func (b *Bus) RecordDeadEvent(in DeadEvent) (DeadEvent, error) {
	if strings.EqualFold(strings.TrimSpace(in.EventType), deadEventAlertType) {
		return DeadEvent{}, nil
	}
	nowISO := registry.NowISO()
	in.Stage = normalizeDeadEventStage(in.Stage)
	in.Consumer = cmp.Or(strings.ToLower(strings.TrimSpace(in.Consumer)), in.Stage)
	in.Source = strings.TrimSpace(in.Source)
	in.EventType = strings.TrimSpace(in.EventType)
	in.DigestID = strings.TrimSpace(in.DigestID)
	in.ErrorCode = normalizeDeadEventErrorCode(in.ErrorCode)
	in.ErrorMessage = truncateEventRunes(in.ErrorMessage, 1000)
	if in.Attempts <= 0 {
		in.Attempts = 1
	}
	in.Status = DeadEventStatusDead
	in.RawPayloadJSON = cmp.Or(strings.TrimSpace(in.RawPayloadJSON), "{}")
	if len(in.RawPayloadJSON) > MaxPayloadBytes {
		in.RawPayloadJSON = in.RawPayloadJSON[:MaxPayloadBytes]
	}
	in.HeadersJSON = cmp.Or(strings.TrimSpace(in.HeadersJSON), "{}")
	in.CreatedAt = cmp.Or(strings.TrimSpace(in.CreatedAt), nowISO)
	in.UpdatedAt = nowISO

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return DeadEvent{}, errBusClosed
	}
	b.pruneDeadEventsLocked(time.Now().UTC())
	res, err := b.db.Exec(
		`INSERT INTO dead_events(
			stage, consumer, raw_event_id, digest_id, inbox_id, source, event_type,
			raw_payload_json, headers_json, error_code, error_message, attempts, status, note,
			created_at, updated_at, replayed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		in.Stage, in.Consumer, in.RawEventID, in.DigestID, in.InboxID, in.Source, in.EventType,
		in.RawPayloadJSON, in.HeadersJSON, in.ErrorCode, in.ErrorMessage, in.Attempts, in.Status, in.Note,
		in.CreatedAt, in.UpdatedAt,
	)
	if err != nil {
		return DeadEvent{}, err
	}
	id, _ := res.LastInsertId()
	in.ID = id
	return in, nil
}

func (b *Bus) pruneDeadEventsLocked(now time.Time) {
	cutoff := now.Add(-deadEventRetentionDays * 24 * time.Hour).Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
	_, _ = b.db.Exec(`DELETE FROM dead_events WHERE created_at < ?`, cutoff)
	_, _ = b.db.Exec(
		`DELETE FROM dead_events WHERE id NOT IN (SELECT id FROM dead_events ORDER BY id DESC LIMIT ?)`,
		deadEventMaxRows,
	)
}

// ListDeadEvents lists dead_events rows matching f, newest first.
func (b *Bus) ListDeadEvents(f DeadEventFilter) ([]DeadEvent, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)

	var where []string
	var args []any
	if st := strings.ToLower(strings.TrimSpace(f.Status)); st != "" && st != "all" {
		where = append(where, "status = ?")
		args = append(args, normalizeDeadEventStatus(st))
	}
	if sg := strings.ToLower(strings.TrimSpace(f.Stage)); sg != "" && sg != "all" {
		where = append(where, "stage = ?")
		args = append(args, normalizeDeadEventStage(sg))
	}
	if cs := strings.ToLower(strings.TrimSpace(f.Consumer)); cs != "" {
		where = append(where, "consumer = ?")
		args = append(args, cs)
	}
	if f.BeforeID > 0 {
		where = append(where, "id < ?")
		args = append(args, f.BeforeID)
	}
	q := `SELECT ` + deadEventSelectCols + ` FROM dead_events`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, errBusClosed
	}
	rows, err := b.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DeadEvent{}
	for rows.Next() {
		d, sErr := scanDeadEvent(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDeadEvent loads one dead_events row by ID.
func (b *Bus) GetDeadEvent(id int64) (*DeadEvent, error) {
	if id <= 0 {
		return nil, errors.New("dead event id is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, errBusClosed
	}
	d, err := scanDeadEvent(b.db.QueryRow(`SELECT `+deadEventSelectCols+` FROM dead_events WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// MarkDeadEventStatus transitions a dead_events row to replayed or discarded.
func (b *Bus) MarkDeadEventStatus(id int64, status, note string) (DeadEvent, error) {
	if id <= 0 {
		return DeadEvent{}, errors.New("dead event id is required")
	}
	normStatus := normalizeDeadEventStatus(status)
	nowISO := registry.NowISO()
	replayedAt := ""
	if normStatus == DeadEventStatusReplayed {
		replayedAt = nowISO
	}
	cleanNote := truncateEventRunes(note, 240)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return DeadEvent{}, errBusClosed
	}
	res, err := b.db.Exec(
		`UPDATE dead_events SET status = ?, note = CASE WHEN ? != '' THEN ? ELSE note END, updated_at = ?, replayed_at = CASE WHEN ? != '' THEN ? ELSE replayed_at END WHERE id = ?`,
		normStatus, cleanNote, cleanNote, nowISO, replayedAt, replayedAt, id,
	)
	if err != nil {
		return DeadEvent{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return DeadEvent{}, sql.ErrNoRows
	}
	return scanDeadEvent(b.db.QueryRow(`SELECT `+deadEventSelectCols+` FROM dead_events WHERE id = ?`, id))
}

// CountDeadEvents returns the number of dead_events rows matching status (defaults to "dead").
func (b *Bus) CountDeadEvents(status string) (int, error) {
	st := normalizeDeadEventStatus(cmp.Or(status, DeadEventStatusDead))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return 0, errBusClosed
	}
	var count int
	err := b.db.QueryRow(`SELECT COUNT(*) FROM dead_events WHERE status = ?`, st).Scan(&count)
	return count, err
}

func (b *Bus) getNamedCursor(query, key, emptyErr string) (int64, bool, error) {
	clean := strings.ToLower(strings.TrimSpace(key))
	if clean == "" {
		return 0, false, errors.New(emptyErr)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return 0, false, errBusClosed
	}
	var lastID int64
	err := b.db.QueryRow(query, clean).Scan(&lastID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return lastID, true, nil
}

// GetConsumerCursor returns the persisted last processed event ID for consumerName.
func (b *Bus) GetConsumerCursor(consumerName string) (int64, bool, error) {
	return b.getNamedCursor(`SELECT last_event_id FROM event_consumer_cursors WHERE consumer_name = ?`, consumerName, "consumer name is required")
}

// SetConsumerCursor persists the last processed event ID for consumerName.
func (b *Bus) SetConsumerCursor(consumerName string, lastEventID int64) error {
	clean := strings.ToLower(strings.TrimSpace(consumerName))
	if clean == "" {
		return errors.New("consumer name is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(
		`INSERT INTO event_consumer_cursors (consumer_name, last_event_id, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(consumer_name) DO UPDATE SET
		   last_event_id = MAX(event_consumer_cursors.last_event_id, excluded.last_event_id),
		   updated_at    = excluded.updated_at`,
		clean, lastEventID, registry.NowISO(),
	)
	return err
}
