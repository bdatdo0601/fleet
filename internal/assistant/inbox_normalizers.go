package assistant

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func extractPrefixedAttr(attrs map[string]sqsMessageAttr, key string) string {
	for k, v := range attrs {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			val := strings.TrimSpace(v.StringValue)
			if after, ok := strings.CutPrefix(val, "v:"); ok {
				return strings.TrimSpace(after)
			}
			return val
		}
	}
	return ""
}

func extractWebhookHeaders(attrs map[string]sqsMessageAttr) map[string]string {
	out := make(map[string]string, len(attrs))
	for k := range attrs {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" {
			continue
		}
		if v := extractPrefixedAttr(attrs, k); v != "" {
			out[lk] = v
		}
	}
	return out
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256Hex(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func constantTimeHexEqual(got, want string) bool {
	if len(got) == 0 || len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(strings.ToLower(want))) == 1
}

func verifyWebhookSignature(source string, rawBody []byte, headers map[string]string, srcCfg InboxSourceConfig, secret string, _ time.Time) error {
	cleanSecret := strings.TrimSpace(secret)
	if cleanSecret == "" {
		if srcCfg.AllowUnsigned {
			return nil
		}
		return errors.New("unsigned webhook rejected (configure webhook_secret_op_ref or allow_unsigned)")
	}
	switch source {
	case "generic", "plugin_webhook":
		sig := cmp.Or(strings.TrimSpace(headers["x-fleet-signature"]), strings.TrimSpace(headers["x-hub-signature-256"]))
		if sig == "" {
			return errors.New("missing x-fleet-signature")
		}
		sigHex := strings.TrimPrefix(strings.ToLower(sig), "sha256=")
		want := hmacSHA256Hex(cleanSecret, rawBody)
		if !constantTimeHexEqual(sigHex, want) {
			return errors.New("webhook signature mismatch")
		}
		return nil
	default:
		return fmt.Errorf("unsupported webhook source %q", source)
	}
}

func normalizeInboxWebhook(source string, rawBody []byte, headers map[string]string, defaultChannel string) (events.Event, bool, error) {
	switch source {
	case "generic":
		ev, keep, err := normalizeGenericWebhook(rawBody, headers, defaultChannel)
		if err != nil || !keep {
			return ev, keep, err
		}
		ev.Links = events.StripAppURLs(ev.Links)
		return ev, true, nil
	default:
		return events.Event{}, false, fmt.Errorf("unsupported webhook source %q", source)
	}
}

func sanitizeExternalEventType(raw, requiredPrefix, fallback string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return fallback
	}
	if requiredPrefix != "" {
		if clean == requiredPrefix || strings.HasPrefix(clean, requiredPrefix+".") {
			return clean
		}
		return requiredPrefix + "." + strings.TrimPrefix(clean, ".")
	}
	for _, reserved := range []string{"agent", "infra", "memory", "usage", "github", "schedule", "slacker", "mcp"} {
		if clean == reserved || strings.HasPrefix(clean, reserved+".") {
			return "external." + clean
		}
	}
	return clean
}

func capExternalSeverity(raw string) string {
	sev := events.NormalizeSeverity(raw)
	if sev == "critical" {
		return "warn"
	}
	return sev
}

func parseWebhookLinks(raw any) []events.EventLink {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var links []events.EventLink
	if json.Unmarshal(b, &links) != nil || len(links) == 0 {
		return nil
	}
	return links
}

func normalizeGenericWebhook(rawBody []byte, headers map[string]string, defaultChannel string) (events.Event, bool, error) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return events.Event{}, false, fmt.Errorf("decode generic webhook payload: %w", err)
	}
	evType := sanitizeExternalEventType(cmp.Or(headers["x-fleet-event"], strVal(body["type"]), strVal(body["event_type"]), strVal(body["event"])), "", "external.event")
	rawSrc := strings.ToLower(cmp.Or(headers["x-fleet-source"], strVal(body["source"])))
	src := "generic:webhook"
	if rawSrc != "" && rawSrc != "generic" {
		if strings.HasPrefix(rawSrc, "generic:") {
			src = rawSrc
		} else {
			src = "generic:" + rawSrc
		}
	}
	delivery := cmp.Or(headers["x-fleet-delivery"], strVal(body["dedupe_key"]), strVal(body["external_id"]), strVal(body["id"]))
	sev := capExternalSeverity(strVal(body["severity"]))
	subj := cmp.Or(strVal(body["subject"]), strVal(body["entity"]), strVal(body["repo"]), src)
	title := cmp.Or(strVal(body["title"]), strVal(body["name"]), evType)
	summary := cmp.Or(strVal(body["summary"]), strVal(body["message"]), strVal(body["text"]), strVal(body["body"]))
	if summary == "" {
		summary = truncateText(string(rawBody), 280)
	}
	dedupe := "gen:" + cmp.Or(delivery, sha256Hex(rawBody)[:24])

	var payload map[string]any
	if p, ok := body["payload"].(map[string]any); ok {
		payload = maps.Clone(p)
		delete(payload, "origin_plugin")
		delete(payload, "stream_source")
		delete(payload, "pull_plugin")
		delete(payload, "conversation")
		delete(payload, "origin_trusted")
	} else {
		payload = compactGenericPayload(body)
	}
	return events.Event{
		Type:        evType,
		Severity:    sev,
		Source:      src,
		Actor:       strVal(body["actor"]),
		Subject:     subj,
		ChannelHint: defaultChannel,
		DedupeKey:   dedupe,
		Title:       truncateText(title, 180),
		Summary:     truncateText(summary, 300),
		URL:         cmp.Or(strVal(body["url"]), strVal(body["html_url"])),
		Links:       parseWebhookLinks(body["links"]),
		Payload:     payload,
	}, true, nil
}

func normalizePluginWebhook(sourceKey string, srcCfg InboxSourceConfig, rawBody []byte, headers map[string]string) (events.Event, bool, error) {
	ev, keep, err := normalizeGenericWebhook(rawBody, headers, srcCfg.DefaultChannel)
	if err != nil || !keep {
		return ev, keep, err
	}
	if pluginName := strings.ToLower(strings.TrimSpace(srcCfg.PluginName)); pluginName != "" {
		ev.Source = "plugin:" + pluginName
		if ev.Payload == nil {
			ev.Payload = make(map[string]any)
		}
		ev.Payload["origin_plugin"] = pluginName
		ev.Payload["push_source"] = sourceKey
	} else {
		ev.Source = "plugin_webhook:" + strings.ToLower(strings.TrimSpace(sourceKey))
		ev.Links = events.StripAppURLs(ev.Links)
	}
	return ev, true, nil
}

func compactGenericPayload(body map[string]any) map[string]any {
	out := make(map[string]any)
	for _, key := range []string{"url", "html_url", "status", "repo", "branch", "project", "env", "id"} {
		if v, ok := body[key]; ok && v != nil && v != "" {
			out[key] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
