package assistant

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	metaKeyUserLocation    = "user_location_latest"
	reverseGeocodeTTL      = 7 * 24 * time.Hour
	reverseGeocodeMaxCache = 128
	reverseGeocodeTimeout  = 2500 * time.Millisecond
	nominatimReverseURL    = "https://nominatim.openstreetmap.org/reverse"
)

// UserLocation represents an opt-in approximate or exact user location fix.
type UserLocation struct {
	Lat        *float64 `json:"lat,omitempty"`
	Lng        *float64 `json:"lng,omitempty"`
	AccuracyM  float64  `json:"accuracy_m,omitempty"`
	Label      string   `json:"label,omitempty"`
	Timezone   string   `json:"timezone,omitempty"`
	Source     string   `json:"source,omitempty"`
	Device     string   `json:"device,omitempty"`
	Precision  string   `json:"precision,omitempty"`
	CapturedAt string   `json:"captured_at,omitempty"`
}

const (
	ClientModalityText  = "text"
	ClientModalityVoice = "voice"
	ClientModalityWatch = "watch"
)

// EmbedContext carries sanitized view context sent by an embedded iframe host.
type EmbedContext struct {
	Plugin   string         `json:"plugin,omitempty"`
	View     string         `json:"view,omitempty"`
	Title    string         `json:"title,omitempty"`
	URL      string         `json:"url,omitempty"`
	EntityID string         `json:"entity_id,omitempty"`
	Summary  string         `json:"summary,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ClientContext carries per-request caller context (device, timezone, modality, optional opt-in location, embed).
type ClientContext struct {
	Device   string        `json:"device,omitempty"`
	Timezone string        `json:"timezone,omitempty"`
	Modality string        `json:"modality,omitempty"`
	Location *UserLocation `json:"location,omitempty"`
	Embed    *EmbedContext `json:"embed,omitempty"`
}

func normalizeClientModality(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ClientModalityVoice:
		return ClientModalityVoice
	case ClientModalityWatch:
		return ClientModalityWatch
	case ClientModalityText:
		return ClientModalityText
	default:
		return ""
	}
}

// ResolvedLocation is the normalized, 3-tier location view returned to prompts, APIs, and personal MCP tools.
type ResolvedLocation struct {
	Available    bool          `json:"available"`
	Status       string        `json:"status"`
	Stale        bool          `json:"stale"`
	AgeMinutes   int           `json:"age_minutes,omitempty"`
	Precision    string        `json:"precision"`
	Timezone     string        `json:"timezone"`
	LocalTime    string        `json:"local_time"`
	Location     *UserLocation `json:"location,omitempty"`
	HomeLabel    string        `json:"home_label,omitempty"`
	HomeAirports []string      `json:"home_airports,omitempty"`
	OptInHint    string        `json:"opt_in_hint,omitempty"`
}

// SetUserLocation validates, quantizes, optionally reverse-geocodes, and persists the user's opt-in location.
func (e *Engine) SetUserLocation(ctx context.Context, loc UserLocation) (ResolvedLocation, error) {
	cfg := e.Config()
	q, err := quantizeUserLocation(loc, cfg.Location)
	if err != nil {
		return ResolvedLocation{}, err
	}
	if q.Label == "" && q.Lat != nil && q.Lng != nil {
		q.Label = e.reverseGeocodeCoarse(ctx, *q.Lat, *q.Lng)
	}
	if err := e.saveStoredLocation(q); err != nil {
		return ResolvedLocation{}, err
	}
	resolved := e.ResolveUserLocation(&ClientContext{
		Device:   q.Device,
		Timezone: q.Timezone,
		Location: &q,
	})
	e.publishEvent(StreamEvent{Type: "location_updated", Data: resolved})
	return resolved, nil
}

// ClearUserLocation removes any stored last-known user location from the lighthouse.
func (e *Engine) ClearUserLocation() (ResolvedLocation, error) {
	if e != nil && e.store != nil {
		if err := e.store.DeleteMeta(metaKeyUserLocation); err != nil {
			return ResolvedLocation{}, err
		}
	}
	resolved := e.ResolveUserLocation(nil)
	e.publishEvent(StreamEvent{Type: "location_updated", Data: resolved})
	return resolved, nil
}

func (e *Engine) enrichClientContext(ctx context.Context, cc *ClientContext) *ClientContext {
	if cc == nil {
		return nil
	}
	cp := *cc
	cp.Device = strings.TrimSpace(cp.Device)
	cp.Timezone = normalizeIANATimezone(cp.Timezone)
	cp.Modality = normalizeClientModality(cp.Modality)
	cp.Embed = sanitizeEmbedContext(cp.Embed)
	if cp.Location == nil {
		return &cp
	}
	loc := *cp.Location
	if loc.Device == "" {
		loc.Device = cp.Device
	}
	if loc.Timezone == "" {
		loc.Timezone = cp.Timezone
	}
	q, err := quantizeUserLocation(loc, e.Config().Location)
	if err != nil {
		cp.Location = nil
		return &cp
	}
	if q.Label == "" && q.Lat != nil && q.Lng != nil {
		q.Label = e.reverseGeocodeCoarse(ctx, *q.Lat, *q.Lng)
	}
	if err := e.saveStoredLocation(q); err == nil {
		resolved := e.ResolveUserLocation(&ClientContext{
			Device:   cp.Device,
			Timezone: cp.Timezone,
			Location: &q,
		})
		e.publishEvent(StreamEvent{Type: "location_updated", Data: resolved})
	}
	cp.Location = &q
	return &cp
}

func resolveEffectiveTimezone(cfg Config, turnCtx *ClientContext, stored *UserLocation) string {
	if turnCtx != nil {
		if tz := normalizeIANATimezone(turnCtx.Timezone); tz != "" {
			return tz
		}
		if turnCtx.Location != nil {
			if tz := normalizeIANATimezone(turnCtx.Location.Timezone); tz != "" {
				return tz
			}
		}
	}
	if stored != nil {
		if tz := normalizeIANATimezone(stored.Timezone); tz != "" {
			return tz
		}
	}
	if tz := normalizeIANATimezone(cfg.Location.DefaultTimezone); tz != "" {
		return tz
	}
	if tz := normalizeIANATimezone(cfg.Events.Timezone); tz != "" {
		return tz
	}
	return "UTC"
}

func formatLocalTimeInTZ(now time.Time, tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	return now.In(loc).Format("2006-01-02 15:04 MST")
}

func computeLocationAgeMinutes(now time.Time, capturedAt string) int {
	if strings.TrimSpace(capturedAt) == "" {
		return 0
	}
	ts, err := time.Parse(time.RFC3339, capturedAt)
	if err != nil {
		ts, err = time.Parse(time.RFC3339Nano, capturedAt)
		if err != nil {
			return 0
		}
	}
	mins := int(now.Sub(ts).Minutes())
	if mins < 0 {
		return 0
	}
	return mins
}

// ResolveUserLocation resolves the effective 3-tier location (live -> cached -> home_default -> stale/unset).
func (e *Engine) ResolveUserLocation(turnCtx *ClientContext) ResolvedLocation {
	return e.resolveUserLocationAt(turnCtx, time.Now().UTC())
}

func (e *Engine) resolveUserLocationAt(turnCtx *ClientContext, now time.Time) ResolvedLocation {
	cfg := e.Config()
	locCfg := normalizeLocationConfig(cfg.Location)
	stored, hasStored := e.lookupStoredLocation()
	var storedPtr *UserLocation
	if hasStored {
		storedPtr = &stored
	}
	tz := resolveEffectiveTimezone(cfg, turnCtx, storedPtr)
	out := ResolvedLocation{
		Precision:    locCfg.Precision,
		Timezone:     tz,
		LocalTime:    formatLocalTimeInTZ(now, tz),
		HomeLabel:    locCfg.HomeLabel,
		HomeAirports: append([]string(nil), locCfg.HomeAirports...),
	}
	const optInHint = "Location sharing is opt-in and not active. Tap the pin button in Fleet Console #chat or use /loc <city> in Discord to share an approximate location."

	if turnCtx != nil && turnCtx.Location != nil {
		if q, err := quantizeUserLocation(*turnCtx.Location, locCfg); err == nil {
			if q.Device == "" {
				q.Device = strings.TrimSpace(turnCtx.Device)
			}
			out.Available = true
			out.Status = "live"
			out.Location = &q
			return out
		}
	}

	var storedExpired bool
	var storedAge int
	if hasStored {
		storedAge = computeLocationAgeMinutes(now, stored.CapturedAt)
		if storedAge <= locCfg.TTLMinutes {
			out.Available = true
			out.Status = "cached"
			out.AgeMinutes = storedAge
			out.Location = &stored
			return out
		}
		storedExpired = true
	}

	if locCfg.HomeLabel != "" || (locCfg.HomeLat != nil && locCfg.HomeLng != nil) {
		homeLoc := UserLocation{
			Label:     locCfg.HomeLabel,
			Timezone:  tz,
			Source:    "home_default",
			Precision: locCfg.Precision,
		}
		if locCfg.HomeLat != nil && locCfg.HomeLng != nil {
			qLat := roundCoord(*locCfg.HomeLat, locCfg.Precision)
			qLng := roundCoord(*locCfg.HomeLng, locCfg.Precision)
			homeLoc.Lat = &qLat
			homeLoc.Lng = &qLng
		}
		out.Available = true
		out.Status = "home_default"
		out.Stale = storedExpired
		out.Location = &homeLoc
		out.OptInHint = optInHint
		return out
	}

	if storedExpired {
		out.Status = "stale"
		out.Stale = true
		out.AgeMinutes = storedAge
		out.Location = &stored
		out.OptInHint = optInHint
		return out
	}

	out.Status = "unset"
	out.OptInHint = optInHint
	return out
}

func formatLocationSummary(resolved ResolvedLocation) string {
	loc := resolved.Location
	if loc == nil {
		return ""
	}
	var coordPart string
	if loc.Lat != nil && loc.Lng != nil {
		if resolved.Precision == LocationPrecisionExact {
			coordPart = fmt.Sprintf("%.4f,%.4f, exact", *loc.Lat, *loc.Lng)
		} else {
			coordPart = fmt.Sprintf("%.2f,%.2f, coarse ~1km", *loc.Lat, *loc.Lng)
		}
	} else if resolved.Precision != "" {
		coordPart = resolved.Precision
	}

	var meta []string
	if coordPart != "" {
		meta = append(meta, coordPart)
	}
	switch resolved.Status {
	case "live":
		meta = append(meta, "live")
	case "cached":
		age := fmt.Sprintf("cached %dm ago", resolved.AgeMinutes)
		if loc.Device != "" {
			age += " from " + loc.Device
		}
		meta = append(meta, age)
	case "home_default":
		meta = append(meta, "home_default")
	case "stale":
		meta = append(meta, fmt.Sprintf("stale %dm ago", resolved.AgeMinutes))
	}
	if loc.Label != "" && len(meta) > 0 {
		return fmt.Sprintf("%s (%s)", loc.Label, strings.Join(meta, ", "))
	}
	if loc.Label != "" {
		return loc.Label
	}
	return strings.Join(meta, ", ")
}

func formatClientContextLine(resolved ResolvedLocation, device, modality string, speechHints ...string) string {
	cleanModality := normalizeClientModality(modality)
	audioFirst := cleanModality == ClientModalityVoice || cleanModality == ClientModalityWatch
	parts := []string{
		fmt.Sprintf("local_time=%s (%s)", resolved.LocalTime, resolved.Timezone),
	}
	if cleanDev := strings.TrimSpace(device); cleanDev != "" {
		parts = append(parts, "device="+cleanDev)
	}
	if cleanModality != "" {
		parts = append(parts, "modality="+cleanModality)
	}
	switch resolved.Status {
	case "live", "cached", "home_default":
		parts = append(parts, "location="+formatLocationSummary(resolved))
	case "stale":
		if audioFirst {
			parts = append(parts, fmt.Sprintf("location=stale (%s — expired; ask the user for a fresh location if needed)", formatLocationSummary(resolved)))
		} else {
			parts = append(parts, fmt.Sprintf("location=stale (%s — expired; ask user & call render_card kind=location_opt_in if fresh location needed)", formatLocationSummary(resolved)))
		}
	default:
		if audioFirst {
			parts = append(parts, "location=unset (not enabled — ask the user for their location if needed for maps, local search, or flights)")
		} else {
			parts = append(parts, `location=unset (not enabled — if needed for maps, local search, or flights, ask the user and call render_card with kind=location_opt_in)`)
		}
	}
	if len(resolved.HomeAirports) > 0 {
		parts = append(parts, "home_airports="+strings.Join(resolved.HomeAirports, ","))
	}
	line := "[Client context: " + strings.Join(parts, "; ") + "]"
	switch cleanModality {
	case ClientModalityVoice:
		line += "\n[Voice mode: respond in concise, natural spoken prose for text-to-speech. Use short sentences. Do not use bullet points, numbered lists, Markdown formatting, tables, raw URLs, code blocks, or visual UI tools (render_card, render_a2ui, render_table, render_dashboard, render_ui, render_widget, ask_form).]"
	case ClientModalityWatch:
		line += "\n[Watch mode: user is on a smartwatch with both screen and voice output. Put a concise 1-2 sentence natural spoken summary inside <speak>...</speak> first when giving details, followed by short readable watch-screen text (or omit <speak> if the full reply is already 1-2 short spoken sentences). Avoid wide tables, huge code blocks, and desktop UI tools (render_card, render_a2ui, render_table, render_dashboard, render_ui, render_widget, ask_form). Interpret minor ASR mishearings using context and call speech_vocabulary_add when the user teaches or corrects domain terms or names.]"
	}
	if audioFirst {
		if hints := normalizeVocabulary(speechHints, 40); len(hints) > 0 {
			line += "\n[Speech vocabulary: " + strings.Join(hints, ", ") + "]"
		}
	}
	return line
}

// ParseLocationString parses either "lat,lng" coordinates or a free-form place label.
func ParseLocationString(raw string) (UserLocation, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return UserLocation{}, newErr("location is required", http.StatusBadRequest)
	}
	if parts := strings.Split(clean, ","); len(parts) == 2 {
		lat, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		lng, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 == nil && err2 == nil {
			if !isValidLatLng(lat, lng) {
				return UserLocation{}, newErr("coordinates out of range (lat -90..90, lng -180..180)", http.StatusBadRequest)
			}
			return UserLocation{Lat: &lat, Lng: &lng}, nil
		}
	}
	return UserLocation{Label: clean}, nil
}
