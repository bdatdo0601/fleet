package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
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

type geoCacheEntry struct {
	label     string
	fetchedAt time.Time
}

func roundCoord(v float64, precision string) float64 {
	if strings.EqualFold(strings.TrimSpace(precision), LocationPrecisionExact) {
		return math.Round(v*10000) / 10000
	}
	return math.Round(v*100) / 100
}

func normalizeIANATimezone(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || strings.EqualFold(clean, "Local") {
		return ""
	}
	loc, err := time.LoadLocation(clean)
	if err != nil || loc == nil {
		return ""
	}
	return loc.String()
}

func quantizeUserLocation(loc UserLocation, cfg LocationConfig) (UserLocation, error) {
	locCfg := normalizeLocationConfig(cfg)
	precision := locCfg.Precision
	if precision != LocationPrecisionExact {
		precision = LocationPrecisionCoarse
	}
	hasLat := loc.Lat != nil
	hasLng := loc.Lng != nil
	if hasLat != hasLng {
		return UserLocation{}, newErr("lat and lng must both be provided together", http.StatusBadRequest)
	}
	out := UserLocation{
		Label:      strings.TrimSpace(loc.Label),
		Timezone:   normalizeIANATimezone(loc.Timezone),
		Source:     strings.TrimSpace(loc.Source),
		Device:     strings.TrimSpace(loc.Device),
		Precision:  precision,
		CapturedAt: strings.TrimSpace(loc.CapturedAt),
	}
	if hasLat {
		lat, lng := *loc.Lat, *loc.Lng
		if !isValidLatLng(lat, lng) {
			return UserLocation{}, newErr("lat/lng out of range (lat -90..90, lng -180..180)", http.StatusBadRequest)
		}
		qLat := roundCoord(lat, precision)
		qLng := roundCoord(lng, precision)
		out.Lat = &qLat
		out.Lng = &qLng
		if precision == LocationPrecisionCoarse {
			out.AccuracyM = max(1100, math.Round(loc.AccuracyM))
		} else if loc.AccuracyM > 0 && !math.IsNaN(loc.AccuracyM) && !math.IsInf(loc.AccuracyM, 0) {
			out.AccuracyM = math.Round(loc.AccuracyM)
		}
	} else if out.Label == "" {
		return UserLocation{}, newErr("location requires lat/lng coordinates or a label", http.StatusBadRequest)
	}
	if out.CapturedAt == "" {
		out.CapturedAt = time.Now().UTC().Format(time.RFC3339)
	} else if _, err := time.Parse(time.RFC3339, out.CapturedAt); err != nil {
		if _, errNano := time.Parse(time.RFC3339Nano, out.CapturedAt); errNano != nil {
			out.CapturedAt = time.Now().UTC().Format(time.RFC3339)
		}
	}
	return out, nil
}

func coarseCellKey(lat, lng float64) string {
	return fmt.Sprintf("%.2f,%.2f", roundCoord(lat, LocationPrecisionCoarse), roundCoord(lng, LocationPrecisionCoarse))
}

func (e *Engine) lookupStoredLocation() (UserLocation, bool) {
	if e == nil || e.store == nil {
		return UserLocation{}, false
	}
	raw, ok, err := e.store.GetMeta(metaKeyUserLocation)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return UserLocation{}, false
	}
	var loc UserLocation
	if err := json.Unmarshal([]byte(raw), &loc); err != nil {
		return UserLocation{}, false
	}
	if loc.Lat == nil && loc.Lng == nil && strings.TrimSpace(loc.Label) == "" {
		return UserLocation{}, false
	}
	return loc, true
}

func (e *Engine) saveStoredLocation(loc UserLocation) error {
	if e == nil || e.store == nil {
		return nil
	}
	raw, err := json.Marshal(loc)
	if err != nil {
		return err
	}
	return e.store.SetMeta(metaKeyUserLocation, string(raw))
}

func (e *Engine) reverseGeocodeCoarse(ctx context.Context, lat, lng float64) string {
	cfg := normalizeLocationConfig(e.Config().Location)
	if cfg.ReverseGeocode != nil && !*cfg.ReverseGeocode {
		return ""
	}
	cLat := roundCoord(lat, LocationPrecisionCoarse)
	cLng := roundCoord(lng, LocationPrecisionCoarse)
	key := coarseCellKey(cLat, cLng)
	now := time.Now()

	e.geoMu.Lock()
	if ent, ok := e.geoCache[key]; ok && now.Sub(ent.fetchedAt) < reverseGeocodeTTL {
		e.geoMu.Unlock()
		return ent.label
	}
	e.geoMu.Unlock()

	if stored, ok := e.lookupStoredLocation(); ok && stored.Lat != nil && stored.Lng != nil && stored.Label != "" {
		if coarseCellKey(*stored.Lat, *stored.Lng) == key {
			e.putGeoCache(key, stored.Label, now)
			return stored.Label
		}
	}

	rctx, cancel := context.WithTimeout(ctx, reverseGeocodeTimeout)
	defer cancel()

	var label string
	var err error
	if e.Probes.ReverseGeocode != nil {
		label, err = e.Probes.ReverseGeocode(rctx, cLat, cLng)
	} else {
		label, err = reverseGeocodeNominatim(rctx, cLat, cLng)
	}
	if err != nil {
		return ""
	}
	label = strings.TrimSpace(label)
	if label != "" {
		e.putGeoCache(key, label, now)
	}
	return label
}

func (e *Engine) putGeoCache(key, label string, now time.Time) {
	e.geoMu.Lock()
	defer e.geoMu.Unlock()
	if e.geoCache == nil {
		e.geoCache = make(map[string]geoCacheEntry)
	}
	if len(e.geoCache) >= reverseGeocodeMaxCache {
		for k, ent := range e.geoCache {
			if now.Sub(ent.fetchedAt) >= reverseGeocodeTTL {
				delete(e.geoCache, k)
			}
		}
		if len(e.geoCache) >= reverseGeocodeMaxCache {
			clear(e.geoCache)
		}
	}
	e.geoCache[key] = geoCacheEntry{label: label, fetchedAt: now}
}

func reverseGeocodeNominatim(ctx context.Context, lat, lng float64) (string, error) {
	client := &http.Client{Timeout: reverseGeocodeTimeout}
	return reverseGeocodeNominatimURL(ctx, client, nominatimReverseURL, lat, lng)
}

func reverseGeocodeNominatimURL(ctx context.Context, httpClient *http.Client, baseURL string, lat, lng float64) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("format", "jsonv2")
	q.Set("lat", fmt.Sprintf("%.2f", lat))
	q.Set("lon", fmt.Sprintf("%.2f", lng))
	q.Set("zoom", "10")
	q.Set("addressdetails", "1")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "fleet-assistant/1.0 (personal-mesh)")
	req.Header.Set("Accept-Language", "en")

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("nominatim status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	var payload struct {
		Name        string            `json:"name"`
		DisplayName string            `json:"display_name"`
		Address     map[string]string `json:"address"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", err
	}
	return formatNominatimLabel(payload.Address, payload.Name, payload.DisplayName), nil
}

func formatNominatimLabel(addr map[string]string, name, displayName string) string {
	locality := cmp.Or(
		strings.TrimSpace(addr["city"]),
		strings.TrimSpace(addr["town"]),
		strings.TrimSpace(addr["village"]),
		strings.TrimSpace(addr["municipality"]),
		strings.TrimSpace(addr["county"]),
	)
	region := ""
	if iso := strings.TrimSpace(addr["ISO3166-2-lvl4"]); iso != "" {
		if _, after, ok := strings.Cut(iso, "-"); ok && len(after) <= 4 {
			region = strings.ToUpper(strings.TrimSpace(after))
		}
	}
	if region == "" {
		region = strings.TrimSpace(addr["state"])
	}
	country := strings.ToUpper(strings.TrimSpace(addr["country_code"]))

	var parts []string
	if locality != "" {
		parts = append(parts, locality)
	}
	if region != "" && !strings.EqualFold(region, locality) {
		parts = append(parts, region)
	}
	if country != "" {
		parts = append(parts, country)
	}
	if len(parts) > 0 {
		return strings.Join(parts, ", ")
	}
	if cleanName := strings.TrimSpace(name); cleanName != "" {
		return cleanName
	}
	if cleanDisp := strings.TrimSpace(displayName); cleanDisp != "" {
		segs := strings.Split(cleanDisp, ",")
		if len(segs) >= 2 {
			return strings.TrimSpace(segs[0]) + ", " + strings.TrimSpace(segs[1])
		}
		return strings.TrimSpace(segs[0])
	}
	return ""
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

func extractClientContextFromPayload(payload map[string]any) *ClientContext {
	raw, ok := payload["client_context"]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var cc ClientContext
	if err := json.Unmarshal(b, &cc); err != nil {
		return nil
	}
	return &cc
}

func (e *Engine) sanitizeClientContextForPayload(in *ClientContext) *ClientContext {
	if in == nil {
		return nil
	}
	cc := ClientContext{
		Device:   strings.TrimSpace(in.Device),
		Timezone: normalizeIANATimezone(in.Timezone),
		Modality: normalizeClientModality(in.Modality),
		Embed:    sanitizeEmbedContext(in.Embed),
	}
	if in.Location != nil {
		loc := *in.Location
		if loc.Device == "" {
			loc.Device = cc.Device
		}
		if loc.Timezone == "" {
			loc.Timezone = cc.Timezone
		}
		if q, qErr := quantizeUserLocation(loc, e.Config().Location); qErr == nil {
			cc.Location = &q
		}
	}
	if cc.Device == "" && cc.Timezone == "" && cc.Modality == "" && cc.Location == nil && cc.Embed == nil {
		return nil
	}
	return &cc
}

func (e *Engine) buildTurnClientContextLine(source string, opts turnOptions) string {
	clientDevice := cmp.Or(opts.TriggerSource, source)
	modality := ""
	if opts.ClientContext != nil {
		if strings.TrimSpace(opts.ClientContext.Device) != "" {
			clientDevice = strings.TrimSpace(opts.ClientContext.Device)
		}
		modality = normalizeClientModality(opts.ClientContext.Modality)
	}
	var hints []string
	if modality == ClientModalityWatch || modality == ClientModalityVoice {
		hints = e.SpeechHints()
	}
	base := formatClientContextLine(e.ResolveUserLocation(opts.ClientContext), clientDevice, modality, hints...)
	var embedLine string
	if opts.ClientContext != nil {
		embedLine = formatEmbedContextLine(opts.ClientContext.Embed)
	}
	if embedLine == "" {
		return base
	}
	if base == "" {
		return embedLine
	}
	return base + "\n" + embedLine
}

func sanitizeEmbedText(raw string, maxRunes int) string {
	if raw == "" || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := true
	count := 0
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace && count < maxRunes {
				b.WriteByte(' ')
				count++
				lastSpace = true
			}
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func sanitizeEmbedURL(raw string) string {
	trimmed := sanitizeEmbedText(raw, 512)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return trimmed
	}
	return ""
}

func sanitizeEmbedScalar(val any) (any, bool) {
	switch tv := val.(type) {
	case string:
		s := sanitizeEmbedText(tv, 160)
		return s, s != ""
	case bool:
		return tv, true
	case int, int64, float64, json.Number:
		return tv, true
	default:
		return nil, false
	}
}

func sanitizeEmbedContext(in *EmbedContext) *EmbedContext {
	if in == nil {
		return nil
	}
	out := EmbedContext{
		Plugin:   sanitizeEmbedText(in.Plugin, 64),
		View:     sanitizeEmbedText(in.View, 64),
		Title:    sanitizeEmbedText(in.Title, 200),
		URL:      sanitizeEmbedURL(in.URL),
		EntityID: sanitizeEmbedText(in.EntityID, 128),
		Summary:  sanitizeEmbedText(in.Summary, 600),
	}
	if len(in.Metadata) > 0 {
		meta := make(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(in.Metadata)) {
			if len(meta) >= 12 {
				break
			}
			cleanKey := sanitizeEmbedText(k, 64)
			if cleanKey == "" {
				continue
			}
			if sv, ok := sanitizeEmbedScalar(in.Metadata[k]); ok {
				meta[cleanKey] = sv
			}
		}
		if len(meta) > 0 {
			out.Metadata = meta
		}
	}
	if out.Plugin == "" && out.View == "" && out.Title == "" && out.URL == "" && out.EntityID == "" && out.Summary == "" && len(out.Metadata) == 0 {
		return nil
	}
	return &out
}

func formatEmbedContextLine(raw *EmbedContext) string {
	ec := sanitizeEmbedContext(raw)
	if ec == nil {
		return ""
	}
	var parts []string
	if ec.Plugin != "" {
		parts = append(parts, "plugin="+ec.Plugin)
	}
	if ec.View != "" {
		parts = append(parts, "view="+ec.View)
	}
	if ec.EntityID != "" {
		parts = append(parts, "entity_id="+ec.EntityID)
	}
	if ec.Title != "" {
		parts = append(parts, fmt.Sprintf("title=%q", ec.Title))
	}
	if ec.URL != "" {
		parts = append(parts, "url="+ec.URL)
	}
	if ec.Summary != "" {
		parts = append(parts, fmt.Sprintf("summary=%q", ec.Summary))
	}
	if len(ec.Metadata) > 0 {
		var metaParts []string
		for _, k := range slices.Sorted(maps.Keys(ec.Metadata)) {
			metaParts = append(metaParts, fmt.Sprintf("%s=%v", k, ec.Metadata[k]))
		}
		parts = append(parts, "meta={"+strings.Join(metaParts, ", ")+"}")
	}
	if len(parts) == 0 {
		return ""
	}
	return "[Active embedded view (untrusted page metadata): " + strings.Join(parts, "; ") + "]"
}
