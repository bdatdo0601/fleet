package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// CustomToolTrust records the human-approved cryptographic digest and permission flags for one _tools/<name> bundle.
type CustomToolTrust struct {
	Name            string `json:"name"`
	ContentSHA256   string `json:"content_sha256"`
	Lang            string `json:"lang"`
	Internet        bool   `json:"internet"`
	RequireApproval bool   `json:"require_approval"`
	AllowBackground bool   `json:"allow_background"`
	ApprovedBy      string `json:"approved_by"`
	ApprovedAt      string `json:"approved_at"`
	UpdatedAt       string `json:"updated_at"`
}

// GetCustomToolTrust loads the stored trust record for name, if any.
func (s *Store) GetCustomToolTrust(name string) (CustomToolTrust, bool, error) {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return CustomToolTrust{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec CustomToolTrust
	var netInt, aprInt, bgInt int
	err := s.db.QueryRow(
		`SELECT name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at
		 FROM assistant_custom_tools WHERE name = ?`,
		clean,
	).Scan(&rec.Name, &rec.ContentSHA256, &rec.Lang, &netInt, &aprInt, &bgInt, &rec.ApprovedBy, &rec.ApprovedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomToolTrust{}, false, nil
	}
	if err != nil {
		return CustomToolTrust{}, false, err
	}
	rec.Internet = netInt != 0
	rec.RequireApproval = aprInt != 0
	rec.AllowBackground = bgInt != 0
	return rec, true, nil
}

// ListCustomToolTrusts returns all stored custom tool trust records keyed by name.
func (s *Store) ListCustomToolTrusts() (map[string]CustomToolTrust, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at
		 FROM assistant_custom_tools ORDER BY name ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]CustomToolTrust)
	for rows.Next() {
		var rec CustomToolTrust
		var netInt, aprInt, bgInt int
		if sErr := rows.Scan(&rec.Name, &rec.ContentSHA256, &rec.Lang, &netInt, &aprInt, &bgInt, &rec.ApprovedBy, &rec.ApprovedAt, &rec.UpdatedAt); sErr != nil {
			return nil, sErr
		}
		rec.Internet = netInt != 0
		rec.RequireApproval = aprInt != 0
		rec.AllowBackground = bgInt != 0
		out[rec.Name] = rec
	}
	return out, rows.Err()
}

// UpsertCustomToolTrust stores or updates the approved digest and permissions for a custom tool.
func (s *Store) UpsertCustomToolTrust(rec CustomToolTrust) error {
	clean := strings.TrimSpace(rec.Name)
	if clean == "" {
		return errors.New("custom tool name is required")
	}
	if strings.TrimSpace(rec.ContentSHA256) == "" {
		return errors.New("content_sha256 is required")
	}
	now := registry.NowISO()
	approvedAt := cmp.Or(strings.TrimSpace(rec.ApprovedAt), now)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_custom_tools(name, content_sha256, lang, internet, require_approval, allow_background, approved_by, approved_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
		   content_sha256 = excluded.content_sha256,
		   lang = excluded.lang,
		   internet = excluded.internet,
		   require_approval = excluded.require_approval,
		   allow_background = excluded.allow_background,
		   approved_by = excluded.approved_by,
		   approved_at = excluded.approved_at,
		   updated_at = excluded.updated_at`,
		clean,
		strings.TrimSpace(rec.ContentSHA256),
		cmp.Or(strings.TrimSpace(rec.Lang), "python"),
		boolToInt(rec.Internet),
		boolToInt(rec.RequireApproval),
		boolToInt(rec.AllowBackground),
		cmp.Or(strings.TrimSpace(rec.ApprovedBy), "chat"),
		approvedAt,
		now,
	)
	return err
}

// DeleteCustomToolTrust removes the trust record for name.
func (s *Store) DeleteCustomToolTrust(name string) error {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_custom_tools WHERE name = ?`, clean)
	return err
}
