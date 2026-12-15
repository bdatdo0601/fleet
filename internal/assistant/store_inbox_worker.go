package assistant

import (
	"database/sql"
	"errors"
)

// GetInboxEvent fetches a single assistant_inbox row by id.
func (s *Store) GetInboxEvent(id int64) (*InboxEvent, error) {
	if s == nil || s.db == nil || id <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ev, err := scanInboxEvent(s.db.QueryRow(`SELECT `+inboxSelectCols+` FROM assistant_inbox WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ev, nil
}

func (s *Store) nextQueuedInboxLocked(busyKeys map[string]struct{}, allowBackground bool) (*InboxEvent, error) {
	rows, err := s.db.Query(
		`SELECT ` + inboxSelectCols + `
		 FROM assistant_inbox
		 WHERE status = 'queued'
		 ORDER BY CASE
		   WHEN lower(coalesce(json_extract(payload_json, '$.lane'), '')) = 'foreground' THEN 0
		   WHEN lower(coalesce(json_extract(payload_json, '$.lane'), '')) = 'background' THEN 1
		   WHEN source IN ('chat', 'approval') THEN 0
		   ELSE 1
		 END ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		ev, scanErr := scanInboxEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		spec := ParseInboxWorkerSpec(ev, nil)
		if !allowBackground && spec.Lane != WorkerLaneForeground {
			continue
		}
		if _, busy := busyKeys[InboxEventRunKey(ev, spec)]; busy {
			continue
		}
		return &ev, nil
	}
	return nil, rows.Err()
}
