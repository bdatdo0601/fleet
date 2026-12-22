package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	SessionOwnerKindTopic    = "topic"
	SessionOwnerKindBriefing = "briefing"
)

// TopicKey represents a normalized narrow entity key bound to a topic in assistant_topic_keys.
type TopicKey struct {
	TopicID   string `json:"topic_id"`
	EntityKey string `json:"entity_key"`
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// SessionOwner represents the exclusive 0-or-1 direct owner (topic or briefing) of a live Fleet session.
type SessionOwner struct {
	SessionID       string `json:"session_id"`
	OwnerKind       string `json:"owner_kind"`
	OwnerID         string `json:"owner_id"`
	ExplicitWatch   bool   `json:"explicit_watch"`
	AttachedBy      string `json:"attached_by,omitempty"`
	AppliedRoleJSON string `json:"applied_role_json,omitempty"`
	CreatedAt       string `json:"created_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

// AttachedSessionSummary describes a session attached directly to a Briefing/Topic or transitively via a linked ongoing Topic.
type AttachedSessionSummary struct {
	SessionID     string `json:"session_id"`
	OwnerKind     string `json:"owner_kind"`
	OwnerID       string `json:"owner_id"`
	Source        string `json:"source"` // direct | topic
	TopicID       string `json:"topic_id,omitempty"`
	TopicSlug     string `json:"topic_slug,omitempty"`
	ExplicitWatch bool   `json:"explicit_watch,omitempty"`
	AttachedBy    string `json:"attached_by,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// TopicLinkedBriefing summarizes an active/cleared Briefing linked to a Topic.
type TopicLinkedBriefing struct {
	BriefingID string `json:"briefing_id"`
	Headline   string `json:"headline"`
	State      string `json:"state"`
	Urgency    string `json:"urgency"`
	LiveStatus string `json:"live_status,omitempty"`
	ChannelID  string `json:"channel_id,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
}

// SessionOwnerSummary enriches SessionOwner with human-readable Topic/Briefing labels for the UI.
type SessionOwnerSummary struct {
	SessionID        string `json:"session_id"`
	OwnerKind        string `json:"owner_kind"`
	OwnerID          string `json:"owner_id"`
	ChannelID        string `json:"channel_id,omitempty"`
	TopicSlug        string `json:"topic_slug,omitempty"`
	TopicTitle       string `json:"topic_title,omitempty"`
	BriefingHeadline string `json:"briefing_headline,omitempty"`
	ExplicitWatch    bool   `json:"explicit_watch,omitempty"`
	AttachedBy       string `json:"attached_by,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

func hasDisallowedNarrowPrefix(clean string) bool {
	for _, p := range []string{"repo:", "llm:", "trace:", "vault:", "gh:"} {
		if strings.HasPrefix(clean, p) {
			return true
		}
	}
	return false
}

func normalizeColonPairKey(rest, outPrefix, kind string) (entityKey, outKind string, ok bool) {
	first, second, hasSep := strings.Cut(rest, ":")
	if !hasSep || first == "" || second == "" || strings.Contains(second, ":") {
		return "", "", false
	}
	return outPrefix + first + ":" + second, kind, true
}

func normalizeChatThreadNarrowKey(rest, prov string) (entityKey, kind string, ok bool) {
	acct, rem, hasSep := strings.Cut(rest, ":")
	if !hasSep {
		return "", "", false
	}
	ch, thr, hasThr := strings.Cut(rem, ":")
	if acct == "" || ch == "" || !hasThr || thr == "" || thr == ch {
		return "", "", false
	}
	return prov + ":" + acct + ":" + ch + ":" + thr, prov, true
}

func normalizeFamilyNarrowKey(clean string) (entityKey, kind string, ok bool) {
	for _, fam := range []struct {
		prefixes  []string
		outPrefix string
		kind      string
	}{
		{prefixes: []string{"mail:", "gmail:", "email:"}, outPrefix: "", kind: ""},
		{prefixes: []string{"calendar:", "gcal:"}, outPrefix: "calendar:", kind: "calendar"},
		{prefixes: []string{"infra:"}, outPrefix: "infra:", kind: "infra"},
	} {
		for _, p := range fam.prefixes {
			if rest, has := strings.CutPrefix(clean, p); has {
				k := fam.kind
				op := fam.outPrefix
				if k == "" {
					k = strings.TrimSuffix(p, ":")
					if k == "email" {
						k = "mail"
					}
					op = k + ":"
				}
				return normalizeColonPairKey(rest, op, k)
			}
		}
	}
	for _, dmProv := range []string{"imessage", "whatsapp", "telegram", "signal"} {
		if rest, has := strings.CutPrefix(clean, dmProv+":"); has {
			return normalizeColonPairKey(rest, dmProv+":", dmProv)
		}
	}
	return "", "", false
}

func normalizeNarrowTopicKey(raw string) (entityKey, kind string, ok bool) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return "", "", false
	}
	if rest, has := strings.CutPrefix(clean, "agent:"); has {
		if trimmed := strings.TrimSpace(rest); trimmed != "" {
			return "agent:" + trimmed, "agent", true
		}
		return "", "", false
	}
	for _, ghPrefix := range []string{"gh:pr:", "gh:issue:", "github:"} {
		if rest, has := strings.CutPrefix(clean, ghPrefix); has {
			return normalizeNarrowGitHubKey(rest)
		}
	}
	if hasDisallowedNarrowPrefix(clean) {
		return "", "", false
	}
	if rest, has := strings.CutPrefix(clean, "conv:"); has {
		return normalizeNarrowConvKey(rest)
	}
	if rest, has := strings.CutPrefix(clean, "dm:"); has {
		parts := strings.SplitN(rest, ":", 3)
		if len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "" {
			return "dm:" + parts[0] + ":" + parts[1] + ":" + parts[2], "dm", true
		}
		return "", "", false
	}
	for _, chatProv := range []string{"slack", "discord"} {
		if rest, has := strings.CutPrefix(clean, chatProv+":"); has {
			return normalizeChatThreadNarrowKey(rest, chatProv)
		}
	}
	return normalizeFamilyNarrowKey(clean)
}

func normalizeNarrowGitHubKey(rest string) (string, string, bool) {
	rest = strings.TrimSpace(rest)
	if idx := strings.IndexAny(rest, "#@"); idx > 0 && idx < len(rest)-1 {
		repo := rest[:idx]
		ref := rest[idx+1:]
		if strings.Contains(repo, "/") && ref != "" {
			return "github:" + rest, "github", true
		}
	}
	return "", "", false
}

func normalizeNarrowConvKey(rest string) (string, string, bool) {
	parts := strings.SplitN(rest, ":", 4)
	if len(parts) != 4 {
		return "", "", false
	}
	prov, acct, ch, threadOrContact := parts[0], parts[1], parts[2], parts[3]
	if prov == "" || ch == "" {
		return "", "", false
	}
	acct = cmp.Or(acct, "default")
	switch prov {
	case "slack", "discord":
		if threadOrContact == "" || threadOrContact == ch {
			return "", "", false
		}
		return prov + ":" + acct + ":" + ch + ":" + threadOrContact, prov, true
	case "imessage", "whatsapp", "telegram", "signal":
		return prov + ":" + acct + ":" + ch, prov, true
	case "mail", "gmail", "email":
		id := cmp.Or(threadOrContact, ch)
		kind := prov
		if kind == "email" {
			kind = "mail"
		}
		return kind + ":" + acct + ":" + id, kind, true
	case "calendar", "gcal":
		return "calendar:" + acct + ":" + cmp.Or(threadOrContact, ch), "calendar", true
	default:
		return "", "", false
	}
}

func chatBindingToNarrowKey(prov, acct, ch, ct, thr string) (entityKey, kind string, ok bool) {
	if ch == "" {
		return "", "", false
	}
	if thr != "" {
		return normalizeNarrowTopicKey(fmt.Sprintf("%s:%s:%s:%s", prov, acct, ch, thr))
	}
	if ct == "im" || ct == "mpim" || ct == "dm" {
		return normalizeNarrowTopicKey(fmt.Sprintf("dm:%s:%s:%s", prov, acct, ch))
	}
	return "", "", false
}

func prefixedBindingToNarrowKey(prefix, id string) (entityKey, kind string, ok bool) {
	if id == "" {
		return "", "", false
	}
	if strings.HasPrefix(id, prefix) || (prefix == "github:" && strings.HasPrefix(id, "gh:")) {
		return normalizeNarrowTopicKey(id)
	}
	return normalizeNarrowTopicKey(prefix + id)
}

func topicBindingToNarrowKey(b TopicBinding) (entityKey, kind string, ok bool) {
	prov := strings.ToLower(strings.TrimSpace(b.Provider))
	acct := cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
	ch := strings.ToLower(strings.TrimSpace(b.ChannelID))
	ct := strings.ToLower(strings.TrimSpace(b.ChannelType))
	thr := cmp.Or(strings.ToLower(strings.TrimSpace(b.ThreadTS)), strings.ToLower(strings.TrimSpace(b.RootTS)))
	subj := strings.ToLower(strings.TrimSpace(b.Subject))
	itemID := cmp.Or(thr, subj, ch)

	switch prov {
	case "slack", "discord":
		return chatBindingToNarrowKey(prov, acct, ch, ct, thr)
	case "imessage", "whatsapp", "telegram", "signal":
		return prefixedBindingToNarrowKey(fmt.Sprintf("%s:%s:", prov, acct), ch)
	case "mail", "gmail", "email":
		return prefixedBindingToNarrowKey(fmt.Sprintf("%s:%s:", prov, acct), itemID)
	case "calendar", "gcal":
		return prefixedBindingToNarrowKey(fmt.Sprintf("calendar:%s:", acct), itemID)
	case "github":
		return prefixedBindingToNarrowKey("github:", subj)
	case "agent":
		return prefixedBindingToNarrowKey("agent:", cmp.Or(subj, ch))
	case "infra":
		return prefixedBindingToNarrowKey("infra:", cmp.Or(subj, ch))
	default:
		return "", "", false
	}
}

// UpsertTopicKey binds a narrow entity key to a topic when normalizeNarrowTopicKey accepts it.
func (s *Store) UpsertTopicKey(topicID, entityKey string) error {
	cleanTop := strings.TrimSpace(topicID)
	normKey, kind, ok := normalizeNarrowTopicKey(entityKey)
	if s == nil || s.db == nil || cleanTop == "" || !ok {
		return nil
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(topic_id, entity_key) DO UPDATE SET kind = excluded.kind, updated_at = excluded.updated_at`,
		cleanTop, normKey, kind, now, now,
	)
	return err
}

// ListTopicKeys returns narrow entity keys bound to topicID.
func (s *Store) ListTopicKeys(topicID string) ([]TopicKey, error) {
	cleanTop := strings.TrimSpace(topicID)
	if s == nil || s.db == nil || cleanTop == "" {
		return nil, nil
	}
	return queryStoreRows(s, scanTopicKey,
		`SELECT topic_id, entity_key, kind, created_at, updated_at
		 FROM assistant_topic_keys WHERE topic_id = ? ORDER BY updated_at DESC, entity_key ASC`,
		cleanTop,
	)
}

func scanTopicKey(scanner interface{ Scan(...any) error }) (TopicKey, error) {
	var k TopicKey
	err := scanner.Scan(&k.TopicID, &k.EntityKey, &k.Kind, &k.CreatedAt, &k.UpdatedAt)
	return k, err
}

func normalizeKeyCandidates(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, raw := range keys {
		norm, _, ok := normalizeNarrowTopicKey(raw)
		if !ok || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// FindOngoingTopicByEntityKey searches globally across writable channels for an ongoing topic matching any normalized narrow key.
func (s *Store) FindOngoingTopicByEntityKey(keys []string) (*Topic, string, error) {
	cands := normalizeKeyCandidates(keys)
	if s == nil || s.db == nil || len(cands) == 0 {
		return nil, "", nil
	}
	placeholders := strings.Repeat("?,", len(cands))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(cands))
	for _, k := range cands {
		args = append(args, k)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matchedKey string
	var t Topic
	var pinned, incog, refined, locked, needsUser int
	var activeMCPJSON string
	row := s.db.QueryRow(
		`SELECT tk.entity_key, t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topic_keys tk
		 JOIN assistant_topics t ON t.id = tk.topic_id
		 WHERE tk.entity_key IN (`+placeholders+`)
		   AND t.status = 'ongoing'
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY tk.updated_at DESC, t.updated_at DESC, t.rowid DESC
		 LIMIT 1`,
		args...,
	)
	err := row.Scan(
		&matchedKey,
		&t.ID, &t.ChannelID, &t.ContextEpoch, &t.Slug, &t.Title, &t.Status, &t.Origin, &t.ContinuedFromTopicID, &t.ClosingSummary, &t.Summary, &t.Model,
		&pinned, &incog, &refined, &t.TitleMsgCount, &locked, &needsUser, &t.ApprovalPolicy, &t.DeferredUntil, &t.ArchiveCheckCount, &t.NextArchiveCheckAt, &activeMCPJSON, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	t.Incognito = incog != 0
	hydrateScannedTopicFlags(&t, pinned, refined, locked, needsUser, activeMCPJSON)
	s.hydrateTopicSessionsLocked(&t)
	return &t, matchedKey, nil
}

// FindRecentClosedTopicByEntityKey looks up the most recent closed (done/archived) topic matching a narrow key,
// strictly for read-only continuation provenance (never for reopening).
func (s *Store) FindRecentClosedTopicByEntityKey(keys []string, sinceISO string) (*Topic, string, error) {
	cands := normalizeKeyCandidates(keys)
	if s == nil || s.db == nil || len(cands) == 0 {
		return nil, "", nil
	}
	placeholders := strings.Repeat("?,", len(cands))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(cands)+1)
	for _, k := range cands {
		args = append(args, k)
	}
	sinceClause := ""
	if cleanSince := normalizeUTCISO(sinceISO); cleanSince != "" {
		sinceClause = " AND COALESCE(NULLIF(t.closed_at, ''), t.updated_at) >= ?"
		args = append(args, cleanSince)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matchedKey string
	var t Topic
	var pinned, incog, refined, locked, needsUser int
	var activeMCPJSON string
	row := s.db.QueryRow(
		`SELECT tk.entity_key, t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topic_keys tk
		 JOIN assistant_topics t ON t.id = tk.topic_id
		 WHERE tk.entity_key IN (`+placeholders+`)
		   AND t.status IN ('done', 'archived')
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)`+
			sinceClause+`
		 ORDER BY COALESCE(NULLIF(t.closed_at, ''), t.updated_at) DESC, t.rowid DESC
		 LIMIT 1`,
		args...,
	)
	err := row.Scan(
		&matchedKey,
		&t.ID, &t.ChannelID, &t.ContextEpoch, &t.Slug, &t.Title, &t.Status, &t.Origin, &t.ContinuedFromTopicID, &t.ClosingSummary, &t.Summary, &t.Model,
		&pinned, &incog, &refined, &t.TitleMsgCount, &locked, &needsUser, &t.ApprovalPolicy, &t.DeferredUntil, &t.ArchiveCheckCount, &t.NextArchiveCheckAt, &activeMCPJSON, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	t.Incognito = incog != 0
	hydrateScannedTopicFlags(&t, pinned, refined, locked, needsUser, activeMCPJSON)
	s.hydrateTopicSessionsLocked(&t)
	return &t, matchedKey, nil
}

// SetSessionOwner upserts the exclusive direct owner (topic or briefing) for sessionID.
// When ownerKind is "topic", it also ensures `agent:<session_id>` is indexed in assistant_topic_keys.
func (s *Store) SetSessionOwner(sessionID, ownerKind, ownerID string, explicitWatch bool, attachedBy string) (SessionOwner, error) {
	cleanSID := strings.TrimSpace(sessionID)
	cleanKind := strings.ToLower(strings.TrimSpace(ownerKind))
	cleanOID := strings.TrimSpace(ownerID)
	if s == nil || s.db == nil || cleanSID == "" || cleanOID == "" {
		return SessionOwner{}, nil
	}
	if cleanKind != SessionOwnerKindTopic && cleanKind != SessionOwnerKindBriefing {
		return SessionOwner{}, fmt.Errorf("invalid session owner kind %q", ownerKind)
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return SessionOwner{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(
		`INSERT INTO assistant_session_owners(session_id, owner_kind, owner_id, explicit_watch, attached_by, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
		   owner_kind = excluded.owner_kind,
		   owner_id = excluded.owner_id,
		   explicit_watch = CASE WHEN excluded.explicit_watch != 0 THEN 1 ELSE assistant_session_owners.explicit_watch END,
		   attached_by = CASE WHEN excluded.attached_by != '' THEN excluded.attached_by ELSE assistant_session_owners.attached_by END,
		   updated_at = excluded.updated_at`,
		cleanSID, cleanKind, cleanOID, boolToInt(explicitWatch), strings.TrimSpace(attachedBy), now, now,
	); err != nil {
		return SessionOwner{}, err
	}
	if cleanKind == SessionOwnerKindTopic {
		if normKey, kind, ok := normalizeNarrowTopicKey("agent:" + cleanSID); ok {
			if _, err := tx.Exec(
				`INSERT INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
				 VALUES (?, ?, ?, ?, ?)
				 ON CONFLICT(topic_id, entity_key) DO UPDATE SET updated_at = excluded.updated_at`,
				cleanOID, normKey, kind, now, now,
			); err != nil {
				return SessionOwner{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return SessionOwner{}, err
	}
	return SessionOwner{
		SessionID:     cleanSID,
		OwnerKind:     cleanKind,
		OwnerID:       cleanOID,
		ExplicitWatch: explicitWatch,
		AttachedBy:    strings.TrimSpace(attachedBy),
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

// GetSessionOwner returns the current direct owner of sessionID, or nil if standalone/unowned.
func (s *Store) GetSessionOwner(sessionID string) (*SessionOwner, error) {
	cleanSID := strings.TrimSpace(sessionID)
	if s == nil || s.db == nil || cleanSID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := scanSessionOwner(s.db.QueryRow(
		`SELECT session_id, owner_kind, owner_id, explicit_watch, attached_by, applied_role_json, created_at, updated_at
		 FROM assistant_session_owners WHERE LOWER(session_id) = LOWER(?)`,
		cleanSID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// DeleteSessionOwner detaches sessionID from any direct owner, returning it to standalone state.
func (s *Store) DeleteSessionOwner(sessionID string) error {
	cleanSID := strings.TrimSpace(sessionID)
	if s == nil || s.db == nil || cleanSID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_session_owners WHERE LOWER(session_id) = LOWER(?)`, cleanSID)
	return err
}

// ListSessionsOwnedBy returns all direct SessionOwner rows owned by (ownerKind, ownerID).
func (s *Store) ListSessionsOwnedBy(ownerKind, ownerID string) ([]SessionOwner, error) {
	cleanKind := strings.ToLower(strings.TrimSpace(ownerKind))
	cleanOID := strings.TrimSpace(ownerID)
	if s == nil || s.db == nil || cleanKind == "" || cleanOID == "" {
		return nil, nil
	}
	return queryStoreRows(s, scanSessionOwner,
		`SELECT session_id, owner_kind, owner_id, explicit_watch, attached_by, applied_role_json, created_at, updated_at
		 FROM assistant_session_owners
		 WHERE owner_kind = ? AND owner_id = ?
		 ORDER BY updated_at DESC, session_id ASC`,
		cleanKind, cleanOID,
	)
}

// ListSessionOwnersByIDs loads direct SessionOwner rows for all given ownerIDs of ownerKind.
func (s *Store) ListSessionOwnersByIDs(ownerKind string, ownerIDs []string) ([]SessionOwner, error) {
	cleanKind := strings.ToLower(strings.TrimSpace(ownerKind))
	if s == nil || s.db == nil || cleanKind == "" || len(ownerIDs) == 0 {
		return nil, nil
	}
	clean := make([]string, 0, len(ownerIDs))
	seen := make(map[string]bool, len(ownerIDs))
	for _, id := range ownerIDs {
		cid := strings.TrimSpace(id)
		if cid != "" && !seen[cid] {
			seen[cid] = true
			clean = append(clean, cid)
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat(",?", len(clean))[1:]
	args := make([]any, 0, 1+len(clean))
	args = append(args, cleanKind)
	for _, cid := range clean {
		args = append(args, cid)
	}
	return queryStoreRows(s, scanSessionOwner,
		`SELECT session_id, owner_kind, owner_id, explicit_watch, attached_by, applied_role_json, created_at, updated_at
		 FROM assistant_session_owners
		 WHERE owner_kind = ? AND owner_id IN (`+placeholders+`)
		 ORDER BY created_at ASC, session_id ASC`,
		args...,
	)
}

// ListAllSessionOwners returns all session ownership rows mapped with owner details for the UI.
func (s *Store) ListAllSessionOwners() ([]SessionOwnerSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	return queryStoreRows(s, func(scanner interface{ Scan(...any) error }) (SessionOwnerSummary, error) {
		var out SessionOwnerSummary
		var ew int
		err := scanner.Scan(
			&out.SessionID, &out.OwnerKind, &out.OwnerID,
			&ew, &out.AttachedBy, &out.UpdatedAt,
			&out.ChannelID, &out.TopicSlug, &out.TopicTitle, &out.BriefingHeadline,
		)
		out.ExplicitWatch = ew != 0
		return out, err
	},
		`SELECT o.session_id, o.owner_kind, o.owner_id, o.explicit_watch, o.attached_by, o.updated_at,
		        COALESCE(NULLIF(t.channel_id, ''), b.channel_id, ''),
		        COALESCE(t.slug, ''), COALESCE(t.title, ''), COALESCE(b.headline, '')
		 FROM assistant_session_owners o
		 LEFT JOIN assistant_topics t ON o.owner_kind = 'topic' AND t.id = o.owner_id
		 LEFT JOIN assistant_briefing_items b ON o.owner_kind = 'briefing' AND b.id = o.owner_id
		 ORDER BY o.updated_at DESC, o.session_id ASC`,
	)
}

func scanSessionOwner(scanner interface{ Scan(...any) error }) (SessionOwner, error) {
	var o SessionOwner
	var ew int
	err := scanner.Scan(&o.SessionID, &o.OwnerKind, &o.OwnerID, &ew, &o.AttachedBy, &o.AppliedRoleJSON, &o.CreatedAt, &o.UpdatedAt)
	o.ExplicitWatch = ew != 0
	return o, err
}

// SetSessionOwnerAppliedRole writes applied_role_json once when empty so the role snapshot stays frozen.
func (s *Store) SetSessionOwnerAppliedRole(sessionID, snapshotJSON string) error {
	cleanSID := strings.TrimSpace(sessionID)
	snap := strings.TrimSpace(snapshotJSON)
	if s == nil || cleanSID == "" || snap == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_session_owners
		 SET applied_role_json = ?, updated_at = ?
		 WHERE LOWER(session_id) = LOWER(?) AND (applied_role_json = '' OR applied_role_json IS NULL)`,
		snap, registry.NowISO(), cleanSID,
	)
	return err
}

// MergeTopicKeysAndSessionOwnersTx transfers topic keys and session ownership rows from srcID to dstID inside tx.
func MergeTopicKeysAndSessionOwnersTx(tx *sql.Tx, srcID, dstID string) error {
	if tx == nil || srcID == "" || dstID == "" {
		return nil
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
		 SELECT ?, entity_key, kind, created_at, updated_at
		 FROM assistant_topic_keys WHERE topic_id = ?`,
		dstID, srcID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_keys WHERE topic_id = ?`, srcID); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_session_owners SET owner_id = ?, updated_at = ?
		 WHERE owner_kind = 'topic' AND owner_id = ?`,
		dstID, registry.NowISO(), srcID,
	); err != nil {
		return err
	}
	return nil
}

func (s *Store) hydrateTopicSessionsLocked(t *Topic) {
	if s == nil || s.db == nil || t == nil || t.ID == "" {
		return
	}
	rows, err := s.db.Query(
		`SELECT session_id FROM assistant_session_owners
		 WHERE owner_kind = 'topic' AND owner_id = ?
		 ORDER BY created_at ASC, session_id ASC`,
		t.ID,
	)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	var sessions []string
	for rows.Next() {
		var sid string
		if rows.Scan(&sid) == nil && strings.TrimSpace(sid) != "" {
			sessions = append(sessions, sid)
		}
	}
	if rows.Err() != nil {
		return
	}
	if len(sessions) > 0 {
		t.ActiveSessions = sessions
	} else {
		t.ActiveSessions = nil
	}
}

func (s *Store) hydrateTopicsSessionsLocked(topics []Topic) {
	if s == nil || s.db == nil || len(topics) == 0 {
		return
	}
	idxByID := make(map[string]int, len(topics))
	args := make([]any, 0, len(topics))
	for i := range topics {
		topics[i].ActiveSessions = nil
		idxByID[topics[i].ID] = i
		args = append(args, topics[i].ID)
	}
	placeholders := strings.Repeat("?,", len(args))
	placeholders = placeholders[:len(placeholders)-1]
	rows, err := s.db.Query(
		`SELECT owner_id, session_id FROM assistant_session_owners
		 WHERE owner_kind = 'topic' AND owner_id IN (`+placeholders+`)
		 ORDER BY created_at ASC, session_id ASC`,
		args...,
	)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var oid, sid string
		if rows.Scan(&oid, &sid) == nil && strings.TrimSpace(sid) != "" {
			if idx, ok := idxByID[oid]; ok {
				topics[idx].ActiveSessions = append(topics[idx].ActiveSessions, sid)
			}
		}
	}
	_ = rows.Err()
}

// ReplaceOwnedSessionID updates session_id key in assistant_session_owners when promoting a placeholder target to a resolved session ID.
func (s *Store) ReplaceOwnedSessionID(oldRef, newSessionID string) {
	oldClean := strings.TrimSpace(oldRef)
	newClean := strings.TrimSpace(newSessionID)
	if s == nil || s.db == nil || oldClean == "" || newClean == "" || strings.EqualFold(oldClean, newClean) {
		return
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldOwner SessionOwner
	err := s.db.QueryRow(
		`SELECT session_id, owner_kind, owner_id, explicit_watch, attached_by, applied_role_json, created_at, updated_at
		 FROM assistant_session_owners WHERE LOWER(session_id) = LOWER(?)`,
		oldClean,
	).Scan(&oldOwner.SessionID, &oldOwner.OwnerKind, &oldOwner.OwnerID, &oldOwner.ExplicitWatch, &oldOwner.AttachedBy, &oldOwner.AppliedRoleJSON, &oldOwner.CreatedAt, &oldOwner.UpdatedAt)
	if err != nil {
		return
	}
	_, _ = s.db.Exec(
		`INSERT OR IGNORE INTO assistant_session_owners(session_id, owner_kind, owner_id, explicit_watch, attached_by, applied_role_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		newClean, oldOwner.OwnerKind, oldOwner.OwnerID, boolToInt(oldOwner.ExplicitWatch), oldOwner.AttachedBy, oldOwner.AppliedRoleJSON, oldOwner.CreatedAt, now,
	)
	_, _ = s.db.Exec(`DELETE FROM assistant_session_owners WHERE LOWER(session_id) = LOWER(?)`, oldClean)
	if oldOwner.OwnerKind == SessionOwnerKindTopic {
		if normKey, kind, ok := normalizeNarrowTopicKey("agent:" + newClean); ok {
			_, _ = s.db.Exec(
				`INSERT INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
				 VALUES (?, ?, ?, ?, ?)
				 ON CONFLICT(topic_id, entity_key) DO UPDATE SET updated_at = excluded.updated_at`,
				oldOwner.OwnerID, normKey, kind, now, now,
			)
		}
	}
}

func appendUniqueNarrowKeys(keys []string, candidates ...string) []string {
	for _, c := range candidates {
		if norm, _, ok := normalizeNarrowTopicKey(c); ok && !slices.Contains(keys, norm) {
			keys = append(keys, norm)
		}
	}
	return keys
}
