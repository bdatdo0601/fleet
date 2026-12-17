package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type actionVecRow struct {
	id         string
	searchText string
	vec        []float32
}

type actionNeedEmbedRow struct {
	id         string
	searchText string
}

func marshalJSONString(v any, def string) string {
	b, err := jsonMarshalCompact(v)
	if err != nil || len(b) == 0 || string(b) == "null" {
		return def
	}
	return string(b)
}

func normalizeComposerAction(act ComposerAction) ComposerAction {
	act.ID = strings.ToLower(strings.TrimSpace(act.ID))
	act.Source = cmp.Or(strings.ToLower(strings.TrimSpace(act.Source)), ActionSourceCustom)
	act.PluginName = strings.ToLower(strings.TrimSpace(act.PluginName))
	act.Label = strings.TrimSpace(act.Label)
	act.Description = strings.TrimSpace(act.Description)
	act.Trigger = strings.TrimSpace(act.Trigger)
	act.UIDSL = strings.TrimSpace(act.UIDSL)
	act.TargetKind = cmp.Or(strings.ToLower(strings.TrimSpace(act.TargetKind)), ActionTargetMCP)
	act.TargetRef = strings.TrimSpace(act.TargetRef)
	act.ExecutionPolicy = cmp.Or(strings.ToLower(strings.TrimSpace(act.ExecutionPolicy)), ActionPolicyConfirm)
	act.TranscriptMode = cmp.Or(strings.ToLower(strings.TrimSpace(act.TranscriptMode)), ActionTranscriptCompactLog)
	if len(act.Examples) > 0 {
		clean := make([]string, 0, len(act.Examples))
		for _, ex := range act.Examples {
			if t := strings.TrimSpace(ex); t != "" {
				clean = append(clean, t)
			}
		}
		act.Examples = clean
	}
	if act.ContentSHA256 == "" {
		act.ContentSHA256 = ComputeActionHash(act)
	}
	return act
}

func scanActionRow(scan func(dest ...any) error) (ComposerAction, error) {
	var act ComposerAction
	var enabledInt int
	var examplesJSON, whenJSON, schemaJSON, extractJSON string
	err := scan(
		&act.ID,
		&act.Source,
		&act.PluginName,
		&enabledInt,
		&act.Label,
		&act.Description,
		&act.Trigger,
		&examplesJSON,
		&whenJSON,
		&schemaJSON,
		&extractJSON,
		&act.UIDSL,
		&act.TargetKind,
		&act.TargetRef,
		&act.ExecutionPolicy,
		&act.TranscriptMode,
		&act.ContentSHA256,
		&act.ApprovedBy,
		&act.CreatedAt,
		&act.UpdatedAt,
	)
	if err != nil {
		return ComposerAction{}, err
	}
	act.Enabled = enabledInt != 0
	unmarshalJSONDefault(examplesJSON, &act.Examples)
	unmarshalJSONDefault(whenJSON, &act.When)
	unmarshalJSONDefault(schemaJSON, &act.InputSchema)
	unmarshalJSONDefault(extractJSON, &act.ExtractFields)
	return act, nil
}

// UpsertAction inserts or updates a composer action in assistant_actions, invalidating stale embeddings when search text changes.
func (s *Store) UpsertAction(act ComposerAction) (ComposerAction, error) {
	norm := normalizeComposerAction(act)
	if !composerActionIDRE.MatchString(norm.ID) {
		return ComposerAction{}, newErr(fmt.Sprintf("invalid action id %q", norm.ID), http.StatusBadRequest)
	}
	if norm.Label == "" || norm.Trigger == "" || norm.TargetRef == "" {
		return ComposerAction{}, newErr("action label, trigger, and target_ref are required", http.StatusBadRequest)
	}
	now := registry.NowISO()
	createdAt := cmp.Or(strings.TrimSpace(norm.CreatedAt), now)
	examplesText := strings.Join(norm.Examples, "\n")
	examplesJSON := marshalJSONString(norm.Examples, "[]")
	whenJSON := marshalJSONString(norm.When, "{}")
	schemaJSON := marshalJSONString(norm.InputSchema, "{}")
	extractJSON := marshalJSONString(norm.ExtractFields, "{}")

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec(
		`INSERT INTO assistant_actions(
			id, source, plugin_name, enabled, label, description, trigger_text, examples_json, examples_text,
			when_json, input_schema_json, extract_fields_json, ui_dsl, target_kind, target_ref,
			execution_policy, transcript_mode, content_sha256, approved_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			source = excluded.source,
			plugin_name = excluded.plugin_name,
			enabled = excluded.enabled,
			label = excluded.label,
			description = excluded.description,
			trigger_text = excluded.trigger_text,
			examples_json = excluded.examples_json,
			examples_text = excluded.examples_text,
			when_json = excluded.when_json,
			input_schema_json = excluded.input_schema_json,
			extract_fields_json = excluded.extract_fields_json,
			ui_dsl = excluded.ui_dsl,
			target_kind = excluded.target_kind,
			target_ref = excluded.target_ref,
			execution_policy = excluded.execution_policy,
			transcript_mode = excluded.transcript_mode,
			content_sha256 = excluded.content_sha256,
			approved_by = excluded.approved_by,
			embedding = CASE
				WHEN assistant_actions.label = excluded.label
				 AND assistant_actions.description = excluded.description
				 AND assistant_actions.trigger_text = excluded.trigger_text
				 AND assistant_actions.examples_text = excluded.examples_text
				THEN assistant_actions.embedding
				ELSE NULL
			END,
			embedding_model = CASE
				WHEN assistant_actions.label = excluded.label
				 AND assistant_actions.description = excluded.description
				 AND assistant_actions.trigger_text = excluded.trigger_text
				 AND assistant_actions.examples_text = excluded.examples_text
				THEN assistant_actions.embedding_model
				ELSE ''
			END,
			updated_at = excluded.updated_at`,
		norm.ID, norm.Source, norm.PluginName, boolToInt(norm.Enabled), norm.Label, norm.Description, norm.Trigger,
		examplesJSON, examplesText, whenJSON, schemaJSON, extractJSON, norm.UIDSL, norm.TargetKind, norm.TargetRef,
		norm.ExecutionPolicy, norm.TranscriptMode, norm.ContentSHA256, norm.ApprovedBy, createdAt, now,
	)
	if err != nil {
		return ComposerAction{}, err
	}
	return s.getActionLocked(norm.ID)
}

func (s *Store) getActionLocked(id string) (ComposerAction, error) {
	row := s.db.QueryRow(
		`SELECT id, source, plugin_name, enabled, label, description, trigger_text, examples_json,
		        when_json, input_schema_json, extract_fields_json, ui_dsl, target_kind, target_ref,
		        execution_policy, transcript_mode, content_sha256, approved_by, created_at, updated_at
		 FROM assistant_actions WHERE id = ?`,
		strings.ToLower(strings.TrimSpace(id)),
	)
	act, err := scanActionRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ComposerAction{}, newErr(fmt.Sprintf("action %q not found", id), http.StatusNotFound)
	}
	return act, err
}

// GetAction returns one composer action by ID.
func (s *Store) GetAction(id string) (ComposerAction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getActionLocked(id)
}

// ListActions returns registered composer actions, optionally filtering to enabled actions only.
func (s *Store) ListActions(enabledOnly bool) ([]ComposerAction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT id, source, plugin_name, enabled, label, description, trigger_text, examples_json,
	             when_json, input_schema_json, extract_fields_json, ui_dsl, target_kind, target_ref,
	             execution_policy, transcript_mode, content_sha256, approved_by, created_at, updated_at
	      FROM assistant_actions`
	if enabledOnly {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY CASE source WHEN 'builtin' THEN 0 WHEN 'plugin' THEN 1 ELSE 2 END, id ASC`
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ComposerAction
	for rows.Next() {
		act, sErr := scanActionRow(rows.Scan)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, act)
	}
	return out, rows.Err()
}

// DeleteAction removes an action from assistant_actions by ID.
func (s *Store) DeleteAction(id string) error {
	clean := strings.ToLower(strings.TrimSpace(id))
	if clean == "" {
		return newErr("action id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_actions WHERE id = ?`, clean)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return newErr(fmt.Sprintf("action %q not found", id), http.StatusNotFound)
	}
	return nil
}

// SetActionEnabled updates the enabled flag for an action in assistant_actions.
func (s *Store) SetActionEnabled(id string, enabled bool) (ComposerAction, error) {
	clean := strings.ToLower(strings.TrimSpace(id))
	if clean == "" {
		return ComposerAction{}, newErr("action id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_actions SET enabled = ?, updated_at = ? WHERE id = ?`,
		boolToInt(enabled), registry.NowISO(), clean,
	)
	if err != nil {
		return ComposerAction{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ComposerAction{}, newErr(fmt.Sprintf("action %q not found", id), http.StatusNotFound)
	}
	return s.getActionLocked(clean)
}

func (s *Store) listSourceActionEnabledLocked(src, plug string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT id, enabled FROM assistant_actions WHERE source = ? AND plugin_name = ?`, src, plug)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	states := map[string]bool{}
	for rows.Next() {
		var id string
		var enabledInt int
		if err := rows.Scan(&id, &enabledInt); err != nil {
			return nil, err
		}
		states[id] = enabledInt != 0
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return states, nil
}

// SyncSourceActions reconciles all actions belonging to a given source/pluginName, deleting removed IDs while preserving user enabled toggles.
func (s *Store) SyncSourceActions(source, pluginName string, actions []ComposerAction) error {
	src := strings.ToLower(strings.TrimSpace(source))
	plug := strings.ToLower(strings.TrimSpace(pluginName))

	s.mu.Lock()
	existingEnabled, err := s.listSourceActionEnabledLocked(src, plug)
	s.mu.Unlock()
	if err != nil {
		return err
	}

	keep := make(map[string]bool, len(actions))
	for _, act := range actions {
		act.Source = src
		act.PluginName = plug
		if prevEnabled, exists := existingEnabled[strings.ToLower(strings.TrimSpace(act.ID))]; exists {
			act.Enabled = prevEnabled
		}
		saved, uErr := s.UpsertAction(act)
		if uErr != nil {
			return uErr
		}
		keep[saved.ID] = true
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range existingEnabled {
		if !keep[id] {
			if _, dErr := s.db.Exec(`DELETE FROM assistant_actions WHERE id = ? AND source = ? AND plugin_name = ?`, id, src, plug); dErr != nil {
				return dErr
			}
		}
	}
	return nil
}

// SearchActionsFTS returns matching action IDs ordered by FTS5 BM25 rank.
func (s *Store) SearchActionsFTS(matchExpr string, limit int) ([]string, error) {
	if strings.TrimSpace(matchExpr) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 24
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT a.id
		 FROM assistant_actions_fts
		 JOIN assistant_actions a ON a.seq = assistant_actions_fts.rowid
		 WHERE assistant_actions_fts MATCH ? AND a.enabled = 1
		 ORDER BY bm25(assistant_actions_fts, 0.5, 2.0, 1.5, 2.5, 1.5) ASC
		 LIMIT ?`,
		matchExpr, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr != nil {
			return nil, sErr
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) listActionsNeedingEmbedding(model string, limit int) ([]actionNeedEmbedRow, error) {
	if limit <= 0 || limit > 128 {
		limit = 32
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, label, description, trigger_text, examples_text
		 FROM assistant_actions
		 WHERE enabled = 1 AND (embedding IS NULL OR embedding_model != ?)
		 ORDER BY seq ASC LIMIT ?`,
		model, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []actionNeedEmbedRow
	for rows.Next() {
		var id, lbl, desc, trig, ex string
		if sErr := rows.Scan(&id, &lbl, &desc, &trig, &ex); sErr != nil {
			return nil, sErr
		}
		text := strings.TrimSpace(strings.Join([]string{lbl, desc, trig, ex}, "\n"))
		out = append(out, actionNeedEmbedRow{id: id, searchText: text})
	}
	return out, rows.Err()
}

func (s *Store) setActionEmbedding(id, model string, blob []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_actions SET embedding = ?, embedding_model = ? WHERE id = ?`, blob, model, id)
	return err
}

func (s *Store) listActionVectors(model string) ([]actionVecRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, label, description, trigger_text, examples_text, embedding
		 FROM assistant_actions
		 WHERE enabled = 1 AND embedding IS NOT NULL AND embedding_model = ?`,
		model,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []actionVecRow
	for rows.Next() {
		var id, lbl, desc, trig, ex string
		var blob []byte
		if sErr := rows.Scan(&id, &lbl, &desc, &trig, &ex, &blob); sErr != nil {
			return nil, sErr
		}
		if vec := memory.DecodeVector(blob); len(vec) > 0 {
			out = append(out, actionVecRow{
				id:         id,
				searchText: strings.TrimSpace(strings.Join([]string{lbl, desc, trig, ex}, "\n")),
				vec:        vec,
			})
		}
	}
	return out, rows.Err()
}

func jsonMarshalCompact(v any) ([]byte, error) {
	return jsonMarshalRaw(v)
}
