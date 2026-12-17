package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// AssistantFile represents an uploaded or sandbox-generated file attached to a channel.
type AssistantFile struct {
	ID          string `json:"id"`
	ChannelID   string `json:"channel_id"`
	MessageID   int64  `json:"message_id,omitempty"`
	Direction   string `json:"direction"`
	Name        string `json:"name"`
	MimeType    string `json:"mime_type"`
	SizeBytes   int64  `json:"size_bytes"`
	StoragePath string `json:"-"`
	URL         string `json:"url,omitempty"`
	IsImage     bool   `json:"is_image,omitempty"`
	CreatedAt   string `json:"created_at"`
}

func decorateAssistantFile(f AssistantFile) AssistantFile {
	f.URL = "/v1/assistant/files/" + f.ID
	f.IsImage = isSafeInlineImageMIME(f.MimeType)
	return f
}

func scanAssistantFile(scanner interface{ Scan(...any) error }) (AssistantFile, error) {
	var f AssistantFile
	err := scanner.Scan(&f.ID, &f.ChannelID, &f.MessageID, &f.Direction, &f.Name, &f.MimeType, &f.SizeBytes, &f.StoragePath, &f.CreatedAt)
	if err != nil {
		return AssistantFile{}, err
	}
	return decorateAssistantFile(f), nil
}

// CreateFile persists an uploaded or generated file record in assistant_files.
func (s *Store) CreateFile(f AssistantFile) (AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.ID == "" {
		f.ID = randomHexID("file")
	}
	f.ChannelID = cmp.Or(strings.TrimSpace(f.ChannelID), "general")
	f.Direction = cmp.Or(strings.TrimSpace(f.Direction), "upload")
	f.MimeType = cmp.Or(strings.TrimSpace(f.MimeType), "application/octet-stream")
	if f.CreatedAt == "" {
		f.CreatedAt = registry.NowISO()
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_files(id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.ChannelID, f.MessageID, f.Direction, f.Name, f.MimeType, f.SizeBytes, f.StoragePath, f.CreatedAt,
	)
	if err != nil {
		return AssistantFile{}, err
	}
	return decorateAssistantFile(f), nil
}

// GetFile returns one AssistantFile by ID.
func (s *Store) GetFile(id string) (*AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := scanAssistantFile(s.db.QueryRow(
		`SELECT id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at
		 FROM assistant_files WHERE id = ?`, strings.TrimSpace(id),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("file %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// ListChannelFiles returns recent files associated with channelID.
func (s *Store) ListChannelFiles(channelID string, limit int) ([]AssistantFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, channel_id, message_id, direction, name, mime_type, size_bytes, storage_path, created_at
		 FROM assistant_files WHERE channel_id = ? ORDER BY created_at DESC LIMIT ?`,
		cmp.Or(strings.TrimSpace(channelID), "general"), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AssistantFile
	for rows.Next() {
		f, scanErr := scanAssistantFile(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AttachFilesToMessage links pending uploaded file IDs to msgID.
func (s *Store) AttachFilesToMessage(channelID string, msgID int64, fileIDs []string) error {
	if msgID <= 0 || len(fileIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range fileIDs {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE assistant_files SET message_id = ? WHERE id = ? AND channel_id = ? AND message_id = 0`,
			msgID, cleanID, cleanCh,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SandboxFileMeta stores topic and provenance metadata for a file inside a channel's sandbox /work workspace.
type SandboxFileMeta struct {
	ChannelID   string
	RelPath     string
	TopicID     string
	TopicSlug   string
	TopicTitle  string
	TopicStatus string
	Source      string
	FileID      string
	Label       string
	UpdatedAt   string
}

func normalizeSandboxMetaRelPath(relPath string) string {
	trimmed := strings.TrimSpace(relPath)
	trimmed = strings.ReplaceAll(trimmed, `\`, "/")
	trimmed = strings.TrimPrefix(trimmed, "/work/")
	if trimmed == "/work" || trimmed == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}

// UpsertSandboxFileMeta records or updates topic and source metadata for a sandbox workspace file.
func (s *Store) UpsertSandboxFileMeta(channelID, relPath, topicID, source, fileID, label string) error {
	cleanRel := normalizeSandboxMetaRelPath(relPath)
	if cleanRel == "" {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTopic := strings.TrimSpace(topicID)
	cleanSource := strings.TrimSpace(source)
	cleanFileID := strings.TrimSpace(fileID)
	cleanLabel := strings.TrimSpace(label)
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_sandbox_files(channel_id, rel_path, topic_id, source, file_id, label, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(channel_id, rel_path) DO UPDATE SET
		   topic_id = CASE WHEN excluded.topic_id != '' THEN excluded.topic_id ELSE assistant_sandbox_files.topic_id END,
		   source = CASE WHEN excluded.source != '' THEN excluded.source ELSE assistant_sandbox_files.source END,
		   file_id = CASE WHEN excluded.file_id != '' THEN excluded.file_id ELSE assistant_sandbox_files.file_id END,
		   label = CASE WHEN excluded.label != '' THEN excluded.label ELSE assistant_sandbox_files.label END,
		   updated_at = excluded.updated_at`,
		cleanCh, cleanRel, cleanTopic, cleanSource, cleanFileID, cleanLabel, now,
	)
	return err
}

// AssignSandboxFilesTopicByFileIDs associates staged sandbox files matching fileIDs with topicID.
func (s *Store) AssignSandboxFilesTopicByFileIDs(channelID string, fileIDs []string, topicID string) error {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" || len(fileIDs) == 0 {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range fileIDs {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE assistant_sandbox_files SET topic_id = ?, updated_at = ? WHERE channel_id = ? AND file_id = ?`,
			cleanTopic, now, cleanCh, cleanID,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListSandboxFileMeta returns recorded sandbox file metadata keyed by /work-relative path for channelID.
func (s *Store) ListSandboxFileMeta(channelID string) (map[string]SandboxFileMeta, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT f.channel_id, f.rel_path, f.topic_id, COALESCE(t.slug, ''), COALESCE(t.title, ''), COALESCE(t.status, ''), f.source, f.file_id, f.label, f.updated_at
		 FROM assistant_sandbox_files f
		 LEFT JOIN assistant_topics t ON t.id = f.topic_id
		 WHERE f.channel_id = ?`,
		cleanCh,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]SandboxFileMeta)
	for rows.Next() {
		var m SandboxFileMeta
		if err := rows.Scan(&m.ChannelID, &m.RelPath, &m.TopicID, &m.TopicSlug, &m.TopicTitle, &m.TopicStatus, &m.Source, &m.FileID, &m.Label, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out[m.RelPath] = m
	}
	return out, rows.Err()
}

// DeleteSandboxFileMeta removes metadata rows for specific relPaths inside channelID.
func (s *Store) DeleteSandboxFileMeta(channelID string, relPaths ...string) error {
	if len(relPaths) == 0 {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, rel := range relPaths {
		cleanRel := normalizeSandboxMetaRelPath(rel)
		if cleanRel == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path = ?`, cleanCh, cleanRel); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteSandboxFileMetaByPrefix removes metadata rows in channelID matching rel_path prefix (e.g. "in/" or "out/").
func (s *Store) DeleteSandboxFileMetaByPrefix(channelID, prefix string) error {
	cleanPrefix := strings.TrimPrefix(strings.TrimSpace(prefix), "/work/")
	if cleanPrefix == "" {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path LIKE ? ESCAPE '\'`, cleanCh, escapeLikePattern(cleanPrefix)+"%")
	return err
}

func (s *Store) listSandboxFileRelPathsLocked(cleanCh string) ([]string, error) {
	rows, err := s.db.Query(`SELECT rel_path FROM assistant_sandbox_files WHERE channel_id = ?`, cleanCh)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var rels []string
	for rows.Next() {
		var rel string
		if scanErr := rows.Scan(&rel); scanErr != nil {
			return nil, scanErr
		}
		rels = append(rels, rel)
	}
	return rels, rows.Err()
}

// PruneSandboxFileMetaMissing deletes metadata rows in channelID whose rel_path no longer exists on disk.
func (s *Store) PruneSandboxFileMetaMissing(channelID string, existingPaths map[string]struct{}) error {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	s.mu.Lock()
	defer s.mu.Unlock()
	recorded, err := s.listSandboxFileRelPathsLocked(cleanCh)
	if err != nil {
		return err
	}
	var stale []string
	for _, rel := range recorded {
		if _, ok := existingPaths[rel]; !ok {
			stale = append(stale, rel)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, rel := range stale {
		if _, err := tx.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = ? AND rel_path = ?`, cleanCh, rel); err != nil {
			return err
		}
	}
	return tx.Commit()
}
