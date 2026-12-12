package plugins

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultScrapeInterval = 30 * time.Second
	minScrapeInterval     = 5 * time.Second
	maxScrapeInterval     = time.Hour
)

// ObservabilityConfig declares optional Prometheus scrape, interval, and Perses dashboard assets for a plugin.
type ObservabilityConfig struct {
	MetricsPath    string   `json:"metrics_path,omitempty"`
	ScrapeInterval string   `json:"scrape_interval,omitempty"`
	Dashboards     []string `json:"dashboards,omitempty"`
}

func normalizeObservabilityConfig(obs *ObservabilityConfig) *ObservabilityConfig {
	if obs == nil {
		return nil
	}
	out := *obs
	out.MetricsPath = strings.TrimSpace(out.MetricsPath)
	if out.MetricsPath != "" && !strings.HasPrefix(out.MetricsPath, "/") {
		out.MetricsPath = "/" + out.MetricsPath
	}
	out.ScrapeInterval = strings.TrimSpace(out.ScrapeInterval)
	if len(out.Dashboards) > 0 {
		cleaned := make([]string, 0, len(out.Dashboards))
		seen := make(map[string]struct{}, len(out.Dashboards))
		for _, raw := range out.Dashboards {
			rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(raw)))
			if rel == "" || rel == "." {
				continue
			}
			if _, ok := seen[rel]; ok {
				continue
			}
			seen[rel] = struct{}{}
			cleaned = append(cleaned, rel)
		}
		out.Dashboards = cleaned
	}
	return &out
}

func validateObservabilityConfig(obs *ObservabilityConfig, hasServiceUpstream bool) error {
	if obs == nil {
		return nil
	}
	mp := strings.TrimSpace(obs.MetricsPath)
	if mp != "" {
		if !strings.HasPrefix(mp, "/") {
			return fmt.Errorf("invalid observability.metrics_path %q (must start with /)", obs.MetricsPath)
		}
		if strings.ContainsAny(mp, " \t\r\n") {
			return fmt.Errorf("invalid observability.metrics_path %q", obs.MetricsPath)
		}
		if !hasServiceUpstream {
			return errors.New("observability.metrics_path requires service.upstream to be set")
		}
	}
	if rawInt := strings.TrimSpace(obs.ScrapeInterval); rawInt != "" {
		d, err := time.ParseDuration(rawInt)
		if err != nil {
			return fmt.Errorf("invalid observability.scrape_interval %q: %w", obs.ScrapeInterval, err)
		}
		if d < minScrapeInterval || d > maxScrapeInterval {
			return fmt.Errorf("observability.scrape_interval %q must be between %s and %s", obs.ScrapeInterval, minScrapeInterval, maxScrapeInterval)
		}
	}
	for i, raw := range obs.Dashboards {
		trimmed := strings.TrimSpace(raw)
		clean := filepath.ToSlash(filepath.Clean(trimmed))
		if trimmed == "" || filepath.IsAbs(trimmed) || clean == "." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") || !strings.HasSuffix(strings.ToLower(clean), ".json") {
			return fmt.Errorf("invalid observability.dashboards[%d] %q (expected relative .json path)", i, raw)
		}
	}
	return nil
}

// ParseScrapeInterval returns the validated scrape interval or defaultScrapeInterval (30s).
func ParseScrapeInterval(obs *ObservabilityConfig) time.Duration {
	if obs == nil || strings.TrimSpace(obs.ScrapeInterval) == "" {
		return defaultScrapeInterval
	}
	if d, err := time.ParseDuration(strings.TrimSpace(obs.ScrapeInterval)); err == nil && d >= minScrapeInterval && d <= maxScrapeInterval {
		return d
	}
	return defaultScrapeInterval
}

// ResolveObservabilityEndpoints returns the base HTTP URL for builtin:observability when installed in stateDir.
func ResolveObservabilityEndpoints(stateDir string) (string, bool) {
	inst, err := LoadOne(stateDir, ObservabilityPluginName)
	if err != nil || inst.Manifest.Service == nil {
		return "", false
	}
	upstream := strings.TrimRight(strings.TrimSpace(inst.Manifest.Service.Upstream), "/")
	if upstream == "" {
		upstream = "http://127.0.0.1:18429"
	}
	return cmp.Or(upstream, "http://127.0.0.1:18429"), true
}
