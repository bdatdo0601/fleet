package assistant

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// DefaultLocationConfig returns safe privacy-first location sharing defaults.
func DefaultLocationConfig() LocationConfig {
	on := true
	return LocationConfig{
		Precision:      LocationPrecisionCoarse,
		ReverseGeocode: &on,
		TTLMinutes:     DefaultLocationTTLMinutes,
	}
}

func normalizeLocationConfig(l LocationConfig) LocationConfig {
	l.Precision = cmp.Or(strings.ToLower(strings.TrimSpace(l.Precision)), LocationPrecisionCoarse)
	if l.ReverseGeocode == nil {
		on := true
		l.ReverseGeocode = &on
	} else {
		v := *l.ReverseGeocode
		l.ReverseGeocode = &v
	}
	if l.TTLMinutes <= 0 {
		l.TTLMinutes = DefaultLocationTTLMinutes
	} else if l.TTLMinutes > MaxLocationTTLMinutes {
		l.TTLMinutes = MaxLocationTTLMinutes
	}
	l.HomeLabel = strings.TrimSpace(l.HomeLabel)
	l.DefaultTimezone = strings.TrimSpace(l.DefaultTimezone)
	if len(l.HomeAirports) > 0 {
		seen := make(map[string]struct{}, len(l.HomeAirports))
		out := make([]string, 0, len(l.HomeAirports))
		for _, raw := range l.HomeAirports {
			code := strings.ToUpper(strings.TrimSpace(raw))
			if code == "" {
				continue
			}
			if _, ok := seen[code]; ok {
				continue
			}
			seen[code] = struct{}{}
			out = append(out, code)
		}
		l.HomeAirports = out
	}
	return l
}

func copyLocationConfig(l LocationConfig) LocationConfig {
	cp := normalizeLocationConfig(l)
	if l.HomeLat != nil {
		v := *l.HomeLat
		cp.HomeLat = &v
	}
	if l.HomeLng != nil {
		v := *l.HomeLng
		cp.HomeLng = &v
	}
	if len(cp.HomeAirports) > 0 {
		cp.HomeAirports = append([]string(nil), cp.HomeAirports...)
	}
	return cp
}

func isValidLatLng(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180
}

// ValidateLocationConfig validates user location settings, home coordinates, airports, and timezone.
func ValidateLocationConfig(l LocationConfig) error {
	l = normalizeLocationConfig(l)
	if l.Precision != LocationPrecisionCoarse && l.Precision != LocationPrecisionExact {
		return newErr(fmt.Sprintf("invalid location.precision %q (expected %s or %s)", l.Precision, LocationPrecisionCoarse, LocationPrecisionExact), http.StatusBadRequest)
	}
	if (l.HomeLat == nil) != (l.HomeLng == nil) {
		return newErr("location.home_lat and location.home_lng must both be set together", http.StatusBadRequest)
	}
	if l.HomeLat != nil && !isValidLatLng(*l.HomeLat, *l.HomeLng) {
		return newErr("location.home_lat/home_lng out of range (lat -90..90, lng -180..180)", http.StatusBadRequest)
	}
	if len(l.HomeAirports) > 8 {
		return newErr("location.home_airports cannot exceed 8 entries", http.StatusBadRequest)
	}
	for _, code := range l.HomeAirports {
		if !airportCodeRE.MatchString(code) {
			return newErr(fmt.Sprintf("invalid location.home_airports code %q (expected 3-4 alphanumeric IATA/ICAO chars)", code), http.StatusBadRequest)
		}
	}
	if l.DefaultTimezone != "" && !strings.EqualFold(l.DefaultTimezone, "Local") {
		if _, err := time.LoadLocation(l.DefaultTimezone); err != nil {
			return newErr(fmt.Sprintf("invalid location.default_timezone %q: %v", l.DefaultTimezone, err), http.StatusBadRequest)
		}
	}
	return nil
}
