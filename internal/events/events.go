// Package events implements the authoritative Fleet event log and pub/sub bus (events.db).
package events

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	// RetentionDays is the age after which historical events are pruned from events.db.
	RetentionDays = 14
	pruneInterval = time.Hour
)

var (
	validSeverities = []string{"info", "warn", "error", "critical"}
	errBusClosed    = errors.New("events bus is closed")
)

// Event represents one authoritative Fleet lifecycle, ops, or external event in fleet.event.v1 envelope format.
type Event struct {
	SchemaVersion string            `json:"schema_version"`
	ID            int64             `json:"id"`
	Type          string            `json:"type"`
	Kind          string            `json:"kind"`
	Severity      string            `json:"severity"`
	Source        string            `json:"source"`
	Actor         string            `json:"actor,omitempty"`
	Subject       string            `json:"subject,omitempty"`
	ChannelHint   string            `json:"channel_hint,omitempty"`
	DedupeKey     string            `json:"dedupe_key"`
	Title         string            `json:"title"`
	Summary       string            `json:"summary,omitempty"`
	URL           string            `json:"url,omitempty"`
	Links         []EventLink       `json:"links,omitempty"`
	Items         []EventItem       `json:"items,omitempty"`
	TriageHints   *EventTriageHints `json:"triage_hints,omitempty"`
	Tags          []string          `json:"tags,omitempty"`
	Visibility    string            `json:"visibility,omitempty"`
	OccurredAt    string            `json:"occurred_at"`
	Trust         *EventTrustStamp  `json:"trust,omitempty"`
	Entity        *EventEntity      `json:"entity,omitempty"`
	PayloadJSON   string            `json:"-"`
	Payload       map[string]any    `json:"payload,omitempty"`
	CreatedAt     string            `json:"created_at"`
}

// Filter scopes Bus.List queries.
type Filter struct {
	ID         int64
	TypePrefix string
	Kind       string
	Severity   string
	Visibility string
	Source     string
	Subject    string
	SinceID    int64
	BeforeID   int64
	OrderAsc   bool
	Limit      int
}

// ObservedEventCategory summarizes one distinct (source, type) pair stored in events.db.
type ObservedEventCategory struct {
	Source      string `json:"source"`
	Type        string `json:"type"`
	Count       int    `json:"count"`
	LastSeen    string `json:"last_seen"`
	SampleTitle string `json:"sample_title,omitempty"`
	SampleActor string `json:"sample_actor,omitempty"`
}

// Bus persists authoritative events in SQLite and fans out new events to live subscribers.
type Bus struct {
	Path      string
	mu        sync.Mutex
	db        *sql.DB
	lastPrune time.Time

	subMu       sync.Mutex
	subscribers map[chan Event]struct{}
}

// Open initializes events.db at path with WAL mode and 0600 file permissions.
func Open(path string) (*Bus, error) {
	db, err := registry.OpenSQLite(path, schema, "", nil)
	if err != nil {
		return nil, err
	}
	if err := migrateEventsSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return &Bus{
		Path:        path,
		db:          db,
		subscribers: make(map[chan Event]struct{}),
	}, nil
}

// Close closes the event database and drops subscriber registrations.
func (b *Bus) Close() error {
	b.mu.Lock()
	if b.db == nil {
		b.mu.Unlock()
		return nil
	}
	err := b.db.Close()
	b.db = nil
	b.mu.Unlock()

	b.subMu.Lock()
	clear(b.subscribers)
	b.subMu.Unlock()
	return err
}

func randomDedupeKey() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return "ev-" + hex.EncodeToString(buf[:])
}

// NormalizeSeverity maps raw severity strings into info|warn|error|critical.
func NormalizeSeverity(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if slices.Contains(validSeverities, s) {
		return s
	}
	if s == "warning" {
		return "warn"
	}
	return "info"
}

func normalizeEvent(ev Event) (Event, error) {
	ev.Type = strings.TrimSpace(ev.Type)
	if ev.Type == "" {
		return Event{}, errors.New("event type is required")
	}
	ev.SchemaVersion = SchemaVersionV1
	ev.Severity = NormalizeSeverity(ev.Severity)
	ev.Source = cmp.Or(strings.TrimSpace(ev.Source), "fleet")
	ev.Actor = truncateEventRunes(ev.Actor, 200)
	ev.Subject = truncateEventRunes(ev.Subject, 300)
	ev.ChannelHint = truncateEventRunes(ev.ChannelHint, 64)
	ev.DedupeKey = truncateEventRunes(cmp.Or(strings.TrimSpace(ev.DedupeKey), randomDedupeKey()), 256)
	ev.Title = truncateEventRunes(cmp.Or(strings.TrimSpace(ev.Title), ev.Type), 512)
	ev.Summary = truncateEventRunes(ev.Summary, 4000)
	ev.CreatedAt = cmp.Or(strings.TrimSpace(ev.CreatedAt), registry.NowISO())
	ev.OccurredAt = cmp.Or(strings.TrimSpace(ev.OccurredAt), ev.CreatedAt)
	switch {
	case ev.Payload != nil:
		raw, err := json.Marshal(ev.Payload)
		if err != nil {
			return Event{}, fmt.Errorf("marshal event payload: %w", err)
		}
		ev.PayloadJSON = string(raw)
	case strings.TrimSpace(ev.PayloadJSON) == "":
		ev.PayloadJSON = "{}"
	default:
		var m map[string]any
		if json.Unmarshal([]byte(ev.PayloadJSON), &m) == nil {
			ev.Payload = m
		}
	}
	ev.Kind = NormalizeEventKind(ev.Kind, ev.Type, ev.Payload)
	ev.Tags = normalizeEventTags(ev.Tags, ev.Payload)
	ev.Visibility = normalizeEventVisibility(ev.Visibility, ev.Payload)
	ev.Entity = normalizeEventEntity(&ev)
	ev.Links = NormalizeEventLinks(&ev)
	ev.Items = NormalizeEventItems(ev.Items, ev.Payload)
	ev.TriageHints = NormalizeEventTriageHints(ev.TriageHints)
	ev.URL = cmp.Or(SanitizeExternalWebURL(ev.URL), PrimaryWebURL(ev.Links))
	if ev.Trust != nil {
		verdict := strings.ToLower(strings.TrimSpace(ev.Trust.Verdict))
		if verdict != TrustVerdictTrusted {
			verdict = TrustVerdictUntrusted
		}
		ev.Trust = &EventTrustStamp{
			Verdict: verdict,
			Source:  cmp.Or(strings.TrimSpace(ev.Trust.Source), "unknown"),
		}
	}
	if err := ValidateEvent(ev); err != nil {
		return Event{}, err
	}
	return ev, nil
}

func (b *Bus) pruneOldLocked(now time.Time) {
	if !b.lastPrune.IsZero() && now.Sub(b.lastPrune) < pruneInterval {
		return
	}
	b.lastPrune = now
	cutoff := now.UTC().Add(-RetentionDays * 24 * time.Hour).Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
	_, _ = b.db.Exec(`DELETE FROM fleet_events WHERE created_at < ?`, cutoff)
}

// Publish persists ev (deduplicating on dedupe_key) and notifies subscribers when newly inserted.
func (b *Bus) Publish(ev Event) (Event, bool, error) {
	norm, err := normalizeEvent(ev)
	if err != nil {
		return Event{}, false, err
	}

	tagsJSON := "[]"
	if len(norm.Tags) > 0 {
		if raw, mErr := json.Marshal(norm.Tags); mErr == nil {
			tagsJSON = string(raw)
		}
	}
	linksJSON := "[]"
	if len(norm.Links) > 0 {
		if raw, mErr := json.Marshal(norm.Links); mErr == nil {
			linksJSON = string(raw)
		}
	}
	entityJSON := "{}"
	if norm.Entity != nil {
		if raw, mErr := json.Marshal(norm.Entity); mErr == nil {
			entityJSON = string(raw)
		}
	}
	trustJSON := "{}"
	if norm.Trust != nil {
		if raw, mErr := json.Marshal(norm.Trust); mErr == nil {
			trustJSON = string(raw)
		}
	}
	itemsJSON := "[]"
	if len(norm.Items) > 0 {
		if raw, mErr := json.Marshal(norm.Items); mErr == nil {
			itemsJSON = string(raw)
		}
	}
	hintsJSON := "{}"
	if norm.TriageHints != nil {
		if raw, mErr := json.Marshal(norm.TriageHints); mErr == nil {
			hintsJSON = string(raw)
		}
	}

	b.mu.Lock()
	if b.db == nil {
		b.mu.Unlock()
		return Event{}, false, errBusClosed
	}
	b.pruneOldLocked(time.Now())
	res, err := b.db.Exec(
		`INSERT OR IGNORE INTO fleet_events(
			schema_version, type, kind, severity, source, actor, subject, channel_hint,
			dedupe_key, title, summary, url, links_json, items_json, triage_hints_json, tags_json, visibility, occurred_at,
			entity_json, trust_json, payload_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		norm.SchemaVersion, norm.Type, norm.Kind, norm.Severity, norm.Source, norm.Actor, norm.Subject, norm.ChannelHint,
		norm.DedupeKey, norm.Title, norm.Summary, norm.URL, linksJSON, itemsJSON, hintsJSON, tagsJSON, norm.Visibility, norm.OccurredAt,
		entityJSON, trustJSON, norm.PayloadJSON, norm.CreatedAt,
	)
	if err != nil {
		b.mu.Unlock()
		return Event{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		b.mu.Unlock()
		return Event{}, false, nil
	}
	id, _ := res.LastInsertId()
	norm.ID = id
	b.mu.Unlock()

	b.broadcast(norm)
	return norm, true, nil
}

func (b *Bus) broadcast(ev Event) {
	b.subMu.Lock()
	defer b.subMu.Unlock()
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe registers a buffered channel that receives newly published events.
func (b *Bus) Subscribe() chan Event {
	ch := make(chan Event, 128)
	b.subMu.Lock()
	b.subscribers[ch] = struct{}{}
	b.subMu.Unlock()
	return ch
}

// Unsubscribe removes a subscriber channel registered via Subscribe.
func (b *Bus) Unsubscribe(ch chan Event) {
	if ch == nil {
		return
	}
	b.subMu.Lock()
	delete(b.subscribers, ch)
	b.subMu.Unlock()
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

const eventSelectCols = `id, schema_version, type, kind, severity, source, actor, subject,
	channel_hint, dedupe_key, title, summary, url, links_json, items_json, triage_hints_json, tags_json, visibility, occurred_at,
	entity_json, trust_json, payload_json, created_at`

func scanEvent(scanner interface{ Scan(...any) error }) (Event, error) {
	var ev Event
	var linksJSON, itemsJSON, hintsJSON, tagsJSON, entityJSON, trustJSON string
	if err := scanner.Scan(
		&ev.ID, &ev.SchemaVersion, &ev.Type, &ev.Kind, &ev.Severity, &ev.Source, &ev.Actor, &ev.Subject,
		&ev.ChannelHint, &ev.DedupeKey, &ev.Title, &ev.Summary, &ev.URL, &linksJSON, &itemsJSON, &hintsJSON, &tagsJSON, &ev.Visibility, &ev.OccurredAt,
		&entityJSON, &trustJSON, &ev.PayloadJSON, &ev.CreatedAt,
	); err != nil {
		return Event{}, err
	}
	ev.SchemaVersion = cmp.Or(ev.SchemaVersion, SchemaVersionV1)
	decodeEventJSONFields(&ev, linksJSON, itemsJSON, hintsJSON, tagsJSON, entityJSON, trustJSON)
	if ev.OccurredAt == "" {
		ev.OccurredAt = ev.CreatedAt
	}
	if ev.Kind == "" || ev.Kind == EventKindCustom {
		ev.Kind = NormalizeEventKind(ev.Kind, ev.Type, ev.Payload)
	}
	return ev, nil
}

func unmarshalNonEmptyJSON(raw, empty string, dst any) bool {
	if strings.TrimSpace(raw) == "" || raw == empty {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

func decodeEventJSONFields(ev *Event, linksJSON, itemsJSON, hintsJSON, tagsJSON, entityJSON, trustJSON string) {
	var m map[string]any
	if unmarshalNonEmptyJSON(ev.PayloadJSON, "{}", &m) && len(m) > 0 {
		ev.Payload = m
	}
	_ = unmarshalNonEmptyJSON(linksJSON, "[]", &ev.Links)
	_ = unmarshalNonEmptyJSON(itemsJSON, "[]", &ev.Items)
	var h EventTriageHints
	if unmarshalNonEmptyJSON(hintsJSON, "{}", &h) && !h.isEmpty() {
		ev.TriageHints = &h
	}
	_ = unmarshalNonEmptyJSON(tagsJSON, "[]", &ev.Tags)
	var ent EventEntity
	if unmarshalNonEmptyJSON(entityJSON, "{}", &ent) && !ent.isEmpty() {
		ev.Entity = &ent
	}
	var tr EventTrustStamp
	if unmarshalNonEmptyJSON(trustJSON, "{}", &tr) && tr.Verdict != "" {
		ev.Trust = &tr
	}
}

// List returns stored events matching f. When SinceID > 0, events are returned oldest-first; otherwise newest-first.
func (b *Bus) List(f Filter) ([]Event, error) {
	out, _, err := b.ListPage(f)
	return out, err
}

// ListPage returns stored events matching f plus whether older/newer items remain beyond Limit.
// When SinceID > 0, events are returned oldest-first; otherwise newest-first (optionally older than BeforeID).
func (b *Bus) ListPage(f Filter) ([]Event, bool, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)

	var clauses []string
	var args []any
	if f.ID > 0 {
		clauses = append(clauses, "id = ?")
		args = append(args, f.ID)
	}
	if tp := strings.TrimSpace(f.TypePrefix); tp != "" {
		clauses = append(clauses, `type LIKE ? ESCAPE '\'`)
		args = append(args, escapeLikePattern(tp)+"%")
	}
	if k := strings.ToLower(strings.TrimSpace(f.Kind)); k != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, k)
	}
	if sev := strings.TrimSpace(f.Severity); sev != "" {
		clauses = append(clauses, "severity = ?")
		args = append(args, NormalizeSeverity(sev))
	}
	if vis := strings.ToLower(strings.TrimSpace(f.Visibility)); vis != "" {
		clauses = append(clauses, "visibility = ?")
		args = append(args, vis)
	}
	if src := strings.TrimSpace(f.Source); src != "" {
		clauses = append(clauses, `(source = ? OR source LIKE ? ESCAPE '\')`)
		args = append(args, src, escapeLikePattern(src)+":%")
	}
	if sub := strings.TrimSpace(f.Subject); sub != "" {
		clauses = append(clauses, "subject = ?")
		args = append(args, sub)
	}
	order := "DESC"
	switch {
	case f.SinceID > 0:
		clauses = append(clauses, "id > ?")
		args = append(args, f.SinceID)
		order = "ASC"
	case f.BeforeID > 0:
		clauses = append(clauses, "id < ?")
		args = append(args, f.BeforeID)
	case f.OrderAsc:
		order = "ASC"
	}
	query := `SELECT ` + eventSelectCols + ` FROM fleet_events`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY id " + order + " LIMIT ?"
	args = append(args, limit+1)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, false, errBusClosed
	}
	rows, err := b.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Event, 0, min(limit, 64))
	for rows.Next() {
		ev, sErr := scanEvent(rows)
		if sErr != nil {
			return nil, false, sErr
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// ListRecent returns up to limit most recent events in ascending chronological order.
func (b *Bus) ListRecent(limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 5000)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, errBusClosed
	}
	rows, err := b.db.Query(
		`SELECT `+eventSelectCols+` FROM fleet_events ORDER BY id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]Event, 0, min(limit, 256))
	for rows.Next() {
		ev, sErr := scanEvent(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// ObservedEventCategories returns distinct (source, type) event categories seen in events.db, newest first.
func (b *Bus) ObservedEventCategories(limit int) ([]ObservedEventCategory, error) {
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 500)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, errBusClosed
	}
	rows, err := b.db.Query(
		`SELECT
			e.source,
			e.type,
			COUNT(*) AS cnt,
			MAX(e.created_at) AS last_seen,
			COALESCE((
				SELECT s.title FROM fleet_events s
				WHERE s.source = e.source AND s.type = e.type
				ORDER BY s.id DESC LIMIT 1
			), '') AS sample_title,
			COALESCE((
				SELECT s.actor FROM fleet_events s
				WHERE s.source = e.source AND s.type = e.type AND s.actor != ''
				ORDER BY s.id DESC LIMIT 1
			), '') AS sample_actor
		 FROM fleet_events e
		 WHERE e.source NOT IN ('github:webhook', 'github:notifications')
		 GROUP BY e.source, e.type
		 ORDER BY last_seen DESC, cnt DESC
		 LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ObservedEventCategory{}
	for rows.Next() {
		var cat ObservedEventCategory
		if err := rows.Scan(&cat.Source, &cat.Type, &cat.Count, &cat.LastSeen, &cat.SampleTitle, &cat.SampleActor); err != nil {
			return nil, err
		}
		out = append(out, cat)
	}
	return out, rows.Err()
}

// CanonicalEventType strips a single leading plugin namespace prefix (e.g.
// "myplugin.github.pr.merged" -> "github.pr.merged") when the remainder starts
// with a known canonical domain or event name.
func CanonicalEventType(evType string) string {
	lower := strings.ToLower(strings.TrimSpace(evType))
	ns, rest, ok := strings.Cut(lower, ".")
	if !ok || ns == "" || rest == "" || isCoreEventNamespace(ns) {
		return lower
	}
	if isCanonicalPluginDomain(rest) {
		return rest
	}
	return lower
}

func isCoreEventNamespace(ns string) bool {
	switch ns {
	case "agent", "github", "slack", "slacker", "infra", "mcp", "usage",
		"memory", "hitl", "topic", "schedule", "conversation", "vault",
		"rss", "email", "gmail", "calendar", "gcal", "external", "fleet",
		"blog", "thought", "doc", "portfolio", "reference", "bluesky", "x":
		return true
	default:
		return false
	}
}

func isCanonicalPluginDomain(rest string) bool {
	for _, pref := range []string{
		"github.",
		"imessage.", "signal.", "gmessages.",
		"vault.", "interest.", "gsuite.", "doordash.",
	} {
		if strings.HasPrefix(rest, pref) {
			return true
		}
	}
	switch rest {
	case "post.published", "thought.posted", "bluesky.posted", "x.posted",
		"doc.published", "portfolio.updated", "reference.published":
		return true
	default:
		return false
	}
}

func canonicalGitHubStreamType(evType string) string {
	return CanonicalEventType(evType)
}

// GetWebhookCursor returns the persisted last dispatched event ID for pluginName.
func (b *Bus) GetWebhookCursor(pluginName string) (int64, bool, error) {
	return b.getNamedCursor(`SELECT last_event_id FROM webhook_cursors WHERE plugin_name = ?`, pluginName, "plugin name is required")
}

// SetWebhookCursor persists the last dispatched event ID for pluginName.
func (b *Bus) SetWebhookCursor(pluginName string, lastEventID int64) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return errors.New("plugin name is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(
		`INSERT INTO webhook_cursors (plugin_name, last_event_id, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(plugin_name) DO UPDATE SET
		   last_event_id = excluded.last_event_id,
		   updated_at    = excluded.updated_at`,
		clean, lastEventID, registry.NowISO(),
	)
	return err
}

// DeleteWebhookCursor removes any persisted webhook cursor for pluginName.
func (b *Bus) DeleteWebhookCursor(pluginName string) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(`DELETE FROM webhook_cursors WHERE plugin_name = ?`, clean)
	return err
}

// GetPluginStreamCursor returns the persisted SSE stream cursor for pluginName/sourceName.
func (b *Bus) GetPluginStreamCursor(pluginName, sourceName string) (string, bool, error) {
	p := strings.ToLower(strings.TrimSpace(pluginName))
	s := strings.ToLower(strings.TrimSpace(sourceName))
	if p == "" || s == "" {
		return "", false, errors.New("plugin and source names are required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return "", false, errBusClosed
	}
	var cursor string
	err := b.db.QueryRow(`SELECT cursor FROM plugin_stream_cursors WHERE plugin_name = ? AND source_name = ?`, p, s).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return cursor, true, nil
}

// SetPluginStreamCursor persists the latest SSE stream cursor for pluginName/sourceName.
func (b *Bus) SetPluginStreamCursor(pluginName, sourceName, cursor string) error {
	p := strings.ToLower(strings.TrimSpace(pluginName))
	s := strings.ToLower(strings.TrimSpace(sourceName))
	if p == "" || s == "" {
		return errors.New("plugin and source names are required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(
		`INSERT INTO plugin_stream_cursors (plugin_name, source_name, cursor, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(plugin_name, source_name) DO UPDATE SET
		   cursor     = excluded.cursor,
		   updated_at = excluded.updated_at`,
		p, s, strings.TrimSpace(cursor), registry.NowISO(),
	)
	return err
}

// DeletePluginStreamCursors removes all persisted SSE stream cursors for pluginName.
func (b *Bus) DeletePluginStreamCursors(pluginName string) error {
	p := strings.ToLower(strings.TrimSpace(pluginName))
	if p == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(`DELETE FROM plugin_stream_cursors WHERE plugin_name = ?`, p)
	return err
}

// GetPluginStreamConfig fetches a persisted plugin stream override configuration from events.db.
func (b *Bus) GetPluginStreamConfig(pluginName string) (*PluginStreamConfig, bool, error) {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return nil, false, errors.New("plugin name is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, false, errBusClosed
	}
	var raw string
	err := b.db.QueryRow(`SELECT config_json FROM plugin_stream_configs WHERE plugin_name = ?`, clean).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var cfg PluginStreamConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, false, err
	}
	norm := NormalizePluginStreamConfig(cfg)
	return &norm, true, nil
}

// SetPluginStreamConfig persists a validated plugin stream configuration override in events.db.
func (b *Bus) SetPluginStreamConfig(pluginName string, cfg PluginStreamConfig) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return errors.New("plugin name is required")
	}
	compiled, err := CompilePluginStream(cfg)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(compiled.Config())
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err = b.db.Exec(
		`INSERT INTO plugin_stream_configs (plugin_name, config_json, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(plugin_name) DO UPDATE SET
		   config_json = excluded.config_json,
		   updated_at  = excluded.updated_at`,
		clean, string(raw), registry.NowISO(),
	)
	return err
}

// DeletePluginStreamConfig removes any persisted plugin stream override from events.db.
func (b *Bus) DeletePluginStreamConfig(pluginName string) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(`DELETE FROM plugin_stream_configs WHERE plugin_name = ?`, clean)
	return err
}

// ListPluginStreamItems returns projected stream items previously delivered for pluginName.
func (b *Bus) ListPluginStreamItems(pluginName string) ([]ProjectedStreamItem, error) {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return nil, errors.New("plugin name is required")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return nil, errBusClosed
	}
	rows, err := b.db.Query(`SELECT item_json FROM plugin_stream_items WHERE plugin_name = ?`, clean)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]ProjectedStreamItem, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item ProjectedStreamItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b ProjectedStreamItem) int {
		if a.Timestamp != b.Timestamp {
			return strings.Compare(b.Timestamp, a.Timestamp)
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// UpsertPluginStreamItem saves or updates a projected stream item for pluginName.
func (b *Bus) UpsertPluginStreamItem(pluginName string, item ProjectedStreamItem) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" || strings.TrimSpace(item.ID) == "" {
		return errors.New("plugin name and item id are required")
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err = b.db.Exec(
		`INSERT INTO plugin_stream_items (plugin_name, item_id, item_json, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(plugin_name, item_id) DO UPDATE SET
		   item_json  = excluded.item_json,
		   updated_at = excluded.updated_at`,
		clean, item.ID, string(raw), registry.NowISO(),
	)
	return err
}

// DeletePluginStreamItem deletes one projected stream item for pluginName.
func (b *Bus) DeletePluginStreamItem(pluginName, itemID string) error {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	cleanID := strings.TrimSpace(itemID)
	if clean == "" || cleanID == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.db == nil {
		return errBusClosed
	}
	_, err := b.db.Exec(`DELETE FROM plugin_stream_items WHERE plugin_name = ? AND item_id = ?`, clean, cleanID)
	return err
}
