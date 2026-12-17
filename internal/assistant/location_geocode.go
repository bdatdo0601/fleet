package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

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
