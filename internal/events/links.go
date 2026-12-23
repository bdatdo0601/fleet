package events

import (
	"cmp"
	"maps"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// MaxEventLinks caps the number of external links attached to one event envelope.
const MaxEventLinks = 8

// EventLink represents a canonical external web/app navigation link attached to a Fleet event, digest, briefing, or session.
type EventLink struct {
	Rel      string            `json:"rel,omitempty"`      // source | thread | web | related
	Provider string            `json:"provider,omitempty"` // slack | github | gmail | mail | imessage | signal | gmessages | obsidian | bluesky | x | linear | calendar | web
	Label    string            `json:"label,omitempty"`
	URL      string            `json:"url,omitempty"`
	AppURLs  map[string]string `json:"app_urls,omitempty"`
}

var (
	ghRepoSlugRe       = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	digitsOnlyRe       = regexp.MustCompile(`^\d+$`)
	ghPRPathRe         = regexp.MustCompile(`^/[^/]+/[^/]+/pull/(\d+)(?:/.*)?$`)
	ghIssuePathRe      = regexp.MustCompile(`^/[^/]+/[^/]+/issues/(\d+)(?:/.*)?$`)
	ghActionsPathRe    = regexp.MustCompile(`^/[^/]+/[^/]+/actions(?:/.*)?$`)
	ghActionsJobPathRe = regexp.MustCompile(`^/([^/]+/[^/]+)/actions/runs/(\d+)/job/\d+/?$`)
)

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// SanitizeExternalWebURL validates and returns an https:// URL with a non-empty host, or "".
func SanitizeExternalWebURL(raw string) string {
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" || len([]rune(trimmed)) > 2048 || hasControlOrSpace(trimmed) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return ""
	}
	return u.String()
}

// SanitizeExternalAppURL validates an allowlisted native deep-link URI scheme, or returns "".
func SanitizeExternalAppURL(raw string) string {
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" || len([]rune(trimmed)) > 2048 || hasControlOrSpace(trimmed) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "message:") {
		rest := strings.TrimPrefix(trimmed[len("message:"):], "//")
		if rest == "" || strings.HasPrefix(rest, "/") {
			return ""
		}
		return "message:" + trimmed[len("message:"):]
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return validateParsedAppURL(u)
}

func validateParsedAppURL(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	switch scheme {
	case "slack":
		if host != "channel" && host != "open" && host != "user" {
			return ""
		}
		return u.String()
	case "obsidian", "rexpocket":
		if host != "open" {
			return ""
		}
		return u.String()
	case "rex":
		return u.String()
	case "sms", "imessage":
		return validateMessagingAppURL(u)
	case "message":
		if u.Host == "" && strings.TrimSpace(u.Opaque) == "" && strings.TrimSpace(u.Path) == "" {
			return ""
		}
		return u.String()
	case "sgnl":
		if u.Host == "" {
			return ""
		}
		return u.String()
	case "googlegmail":
		if u.Host == "" && strings.TrimSpace(u.Path) == "" && u.RawQuery == "" {
			return ""
		}
		return u.String()
	case "intent":
		return validateGmailAndroidIntentURL(u)
	default:
		return ""
	}
}

func isValidGmailIntentFallback(enc string) bool {
	if enc == "" || strings.Contains(enc, "+") {
		return false
	}
	decoded, err := url.PathUnescape(enc)
	if err != nil {
		return false
	}
	safeFB := SanitizeExternalWebURL(decoded)
	if safeFB == "" {
		return false
	}
	fb, err := url.Parse(safeFB)
	return err == nil && strings.EqualFold(fb.Hostname(), "mail.google.com")
}

func validateGmailAndroidIntentURL(u *url.URL) string {
	if !strings.EqualFold(u.Scheme, "intent") || u.User != nil || u.Port() != "" {
		return ""
	}
	if !strings.EqualFold(u.Hostname(), "mail.google.com") || !strings.HasPrefix(u.Path, "/mail") {
		return ""
	}
	frag := strings.TrimSuffix(u.Fragment, ";")
	if !strings.HasPrefix(frag, "Intent;") || !strings.HasSuffix(frag, ";end") {
		return ""
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(frag, "Intent;"), ";end")
	if inner == "" {
		return ""
	}
	var hasHTTPS, hasGmailPkg, hasFallback bool
	for tok := range strings.SplitSeq(inner, ";") {
		switch {
		case tok == "scheme=https":
			hasHTTPS = true
		case tok == "package=com.google.android.gm":
			hasGmailPkg = true
		case strings.HasPrefix(tok, "S.browser_fallback_url=") && !hasFallback:
			if !isValidGmailIntentFallback(strings.TrimPrefix(tok, "S.browser_fallback_url=")) {
				return ""
			}
			hasFallback = true
		default:
			return ""
		}
	}
	if !hasHTTPS || !hasGmailPkg {
		return ""
	}
	return u.String()
}

func validateMessagingAppURL(u *url.URL) string {
	if u.Host == "" && strings.TrimSpace(u.Opaque) == "" {
		return ""
	}
	for k := range u.Query() {
		if strings.EqualFold(strings.TrimSpace(k), "body") {
			return ""
		}
	}
	return u.String()
}

func normalizeLinkRel(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "source", "thread", "web", "related":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return cmp.Or(fallback, "source")
	}
}

func linkRelRank(rel string) int {
	switch strings.ToLower(strings.TrimSpace(rel)) {
	case "source":
		return 0
	case "thread":
		return 1
	case "web":
		return 2
	default:
		return 3
	}
}

func sanitizeAppURLMap(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, platform := range []string{"default", "macos", "ios", "android"} {
		if val, ok := raw[platform]; ok {
			if clean := SanitizeExternalAppURL(val); clean != "" {
				out[platform] = clean
			}
			continue
		}
		for k, v := range raw {
			if strings.EqualFold(strings.TrimSpace(k), platform) {
				if clean := SanitizeExternalAppURL(v); clean != "" {
					out[platform] = clean
				}
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var exactHostProviders = map[string]string{
	"github.com":          "github",
	"slack.com":           "slack",
	"mail.google.com":     "gmail",
	"bsky.app":            "bluesky",
	"x.com":               "x",
	"twitter.com":         "x",
	"signal.me":           "signal",
	"messages.google.com": "gmessages",
	"linear.app":          "linear",
	"calendar.google.com": "calendar",
}

var suffixHostProviders = []struct {
	suffix   string
	provider string
}{
	{".github.com", "github"},
	{".slack.com", "slack"},
	{".bsky.app", "bluesky"},
	{".x.com", "x"},
}

var appSchemeProviders = map[string]string{
	"slack":       "slack",
	"googlegmail": "gmail",
	"message":     "mail",
	"imessage":    "imessage",
	"sms":         "imessage",
	"sgnl":        "signal",
	"obsidian":    "obsidian",
}

var providerDisplayLabels = map[string]string{
	"slack":     "Slack",
	"github":    "GitHub",
	"gmail":     "Gmail",
	"mail":      "Mail",
	"imessage":  "iMessage",
	"signal":    "Signal",
	"gmessages": "Messages",
	"obsidian":  "Obsidian",
	"bluesky":   "Bluesky",
	"x":         "X",
	"linear":    "Linear",
	"calendar":  "Calendar",
}

func inferProviderFromWebURL(webURL string) string {
	if webURL == "" {
		return ""
	}
	u, err := url.Parse(webURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if prov, ok := exactHostProviders[host]; ok {
		return prov
	}
	for _, entry := range suffixHostProviders {
		if strings.HasSuffix(host, entry.suffix) {
			return entry.provider
		}
	}
	return ""
}

// InferProviderFromURL guesses a canonical provider slug from a web URL or native app URLs.
func InferProviderFromURL(webURL string, appURLs map[string]string) string {
	if prov := inferProviderFromWebURL(webURL); prov != "" {
		return prov
	}
	for _, rawApp := range appURLs {
		scheme, _, hasColon := strings.Cut(rawApp, ":")
		if !hasColon {
			continue
		}
		if prov, ok := appSchemeProviders[strings.ToLower(strings.TrimSpace(scheme))]; ok {
			return prov
		}
		if strings.HasPrefix(strings.ToLower(rawApp), "intent://mail.google.com/") {
			return "gmail"
		}
	}
	return "web"
}

func inferGitHubLabel(u *url.URL) string {
	if m := ghPRPathRe.FindStringSubmatch(u.Path); len(m) == 2 {
		return truncateEventRunes("PR #"+m[1], 40)
	}
	if m := ghIssuePathRe.FindStringSubmatch(u.Path); len(m) == 2 {
		return truncateEventRunes("Issue #"+m[1], 40)
	}
	if ghActionsPathRe.MatchString(u.Path) {
		return "CI Run"
	}
	return "GitHub"
}

// InferLinkLabel derives a concise chip label (<= 40 runes) when a link omits label.
func InferLinkLabel(provider, webURL string) string {
	if webURL != "" {
		if u, err := url.Parse(webURL); err == nil {
			if strings.EqualFold(provider, "github") || strings.EqualFold(u.Hostname(), "github.com") {
				return inferGitHubLabel(u)
			}
		}
	}
	if label, ok := providerDisplayLabels[strings.ToLower(strings.TrimSpace(provider))]; ok {
		return label
	}
	if webURL != "" {
		if u, err := url.Parse(webURL); err == nil && u.Hostname() != "" {
			return truncateEventRunes(strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), 40)
		}
	}
	return "Open"
}

func sanitizeSingleEventLink(link EventLink, fallbackRel string) (EventLink, bool) {
	webURL := SanitizeExternalWebURL(link.URL)
	appURLs := sanitizeAppURLMap(link.AppURLs)
	if webURL == "" && len(appURLs) == 0 {
		return EventLink{}, false
	}
	prov := strings.ToLower(truncateEventRunes(link.Provider, 64))
	if prov == "" {
		prov = InferProviderFromURL(webURL, appURLs)
	}
	label := truncateEventRunes(link.Label, 40)
	if label == "" {
		label = InferLinkLabel(prov, webURL)
	}
	if webURL != "" && isGenericLinkLabel(label) {
		if u, err := url.Parse(webURL); err == nil && (strings.EqualFold(prov, "github") || strings.EqualFold(u.Hostname(), "github.com")) {
			if m := ghActionsJobPathRe.FindStringSubmatch(u.Path); len(m) == 3 {
				webURL = "https://github.com/" + m[1] + "/actions/runs/" + m[2]
				label = "CI Run"
			}
		}
	}
	return EventLink{
		Rel:      normalizeLinkRel(link.Rel, fallbackRel),
		Provider: prov,
		Label:    label,
		URL:      webURL,
		AppURLs:  appURLs,
	}, true
}

func linkDedupKey(link EventLink) string {
	if link.URL != "" {
		return "url:" + link.URL
	}
	for _, platform := range []string{"default", "macos", "ios", "android"} {
		if v := link.AppURLs[platform]; v != "" {
			return "app:" + platform + ":" + v
		}
	}
	return ""
}

func isGenericLinkLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "", "open", "web", "ci", "ci run", "github", "slack", "gmail", "mail", "imessage", "signal", "messages", "obsidian", "bluesky", "x", "linear", "calendar":
		return true
	default:
		return false
	}
}

func mergeTwoEventLinks(cur, next EventLink) EventLink {
	if linkRelRank(next.Rel) < linkRelRank(cur.Rel) {
		cur.Rel = next.Rel
	}
	if cur.Provider == "" || (cur.Provider == "web" && next.Provider != "" && next.Provider != "web") {
		cur.Provider = next.Provider
	}
	if cur.Label == "" || (isGenericLinkLabel(cur.Label) && next.Label != "" && !isGenericLinkLabel(next.Label)) {
		cur.Label = next.Label
	}
	if cur.URL == "" && next.URL != "" {
		cur.URL = next.URL
	}
	if len(next.AppURLs) > 0 {
		if cur.AppURLs == nil {
			cur.AppURLs = make(map[string]string, len(next.AppURLs))
		}
		for k, v := range next.AppURLs {
			if cur.AppURLs[k] == "" {
				cur.AppURLs[k] = v
			}
		}
	}
	return cur
}

// MergeLinks merges, deduplicates, orders (source > thread > web > related), and caps EventLink slices.
func MergeLinks(limit int, lists ...[]EventLink) []EventLink {
	if limit <= 0 {
		limit = MaxEventLinks
	}
	byKey := make(map[string]EventLink)
	order := make([]string, 0)
	for _, list := range lists {
		for _, raw := range list {
			clean, ok := sanitizeSingleEventLink(raw, "source")
			if !ok {
				continue
			}
			key := linkDedupKey(clean)
			if key == "" {
				continue
			}
			if cur, exists := byKey[key]; exists {
				byKey[key] = mergeTwoEventLinks(cur, clean)
				continue
			}
			byKey[key] = clean
			order = append(order, key)
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]EventLink, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		return linkRelRank(out[i].Rel) < linkRelRank(out[j].Rel)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// StripAppURLs removes native app_urls from every link and drops links that have no https:// web URL.
func StripAppURLs(links []EventLink) []EventLink {
	if len(links) == 0 {
		return nil
	}
	out := make([]EventLink, 0, len(links))
	for _, l := range links {
		webURL := SanitizeExternalWebURL(l.URL)
		if webURL == "" {
			continue
		}
		cp := l
		cp.URL = webURL
		cp.AppURLs = nil
		out = append(out, cp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PrimaryWebURL returns the first sanitized https:// URL in links (preferring rel: "source").
func PrimaryWebURL(links []EventLink) string {
	bestRank := 99
	bestURL := ""
	for _, l := range links {
		u := SanitizeExternalWebURL(l.URL)
		if u == "" {
			continue
		}
		rank := linkRelRank(l.Rel)
		if rank < bestRank {
			bestRank = rank
			bestURL = u
			if rank == 0 {
				break
			}
		}
	}
	return bestURL
}

func appendFallbackWebLinks(dst []EventLink, rawURLs []string, rel string) []EventLink {
	for _, raw := range rawURLs {
		if u := SanitizeExternalWebURL(raw); u != "" {
			dst = append(dst, EventLink{
				Rel: rel,
				URL: u,
			})
		}
	}
	return dst
}

// NormalizeEventLinks normalizes, synthesizes fallback URLs, deduplicates, and caps ev.Links.
func NormalizeEventLinks(ev *Event) []EventLink {
	if ev == nil {
		return nil
	}
	var raw []EventLink
	for _, l := range ev.Links {
		raw = append(raw, EventLink{
			Rel:      l.Rel,
			Provider: l.Provider,
			Label:    l.Label,
			URL:      l.URL,
			AppURLs:  maps.Clone(l.AppURLs),
		})
	}
	var fallbacks []string
	fallbacks = append(fallbacks, ev.URL)
	if ev.Payload != nil {
		fallbacks = append(fallbacks,
			payloadStr(ev.Payload, "url"),
			payloadStr(ev.Payload, "html_url"),
			payloadStr(ev.Payload, "permalink"),
		)
		if conv, ok := ev.Payload["conversation"].(map[string]any); ok {
			convPermalink := payloadStr(conv, "permalink")
			fallbacks = append(fallbacks, convPermalink)
			if convPermalink == "" && payloadStr(ev.Payload, "permalink") == "" && strings.TrimSpace(ev.URL) == "" {
				fallbacks = append(fallbacks, payloadStr(conv, "channel_url"))
			}
		}
	}
	raw = appendFallbackWebLinks(raw, fallbacks, "source")

	if ev.Entity != nil && ghRepoSlugRe.MatchString(ev.Entity.Repo) && digitsOnlyRe.MatchString(ev.Entity.PRNumber) {
		prov := strings.ToLower(strings.TrimSpace(ev.Entity.Provider))
		if prov == "" || prov == "github" {
			prURL := "https://github.com/" + ev.Entity.Repo + "/pull/" + ev.Entity.PRNumber
			raw = append(raw, EventLink{
				Rel:      "related",
				Provider: "github",
				Label:    truncateEventRunes("PR #"+ev.Entity.PRNumber, 40),
				URL:      prURL,
			})
		}
	}

	return MergeLinks(MaxEventLinks, raw)
}

// NormalizeGitRemoteWebURL converts SSH or HTTPS git remote URLs (without leaking credentials)
// into a canonical https://<host>/<owner>/<repo> URL, or returns "" if unsupported.
func NormalizeGitRemoteWebURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return ""
	}
	var host, cleanPath string
	if !strings.Contains(trimmed, "://") {
		atIdx := strings.Index(trimmed, "@")
		colonIdx := strings.Index(trimmed, ":")
		if atIdx <= 0 || colonIdx <= atIdx+1 {
			return ""
		}
		if slashIdx := strings.Index(trimmed, "/"); slashIdx >= 0 && slashIdx < colonIdx {
			return ""
		}
		host = strings.TrimSpace(trimmed[atIdx+1 : colonIdx])
		cleanPath = trimmed[colonIdx+1:]
	} else {
		u, err := url.Parse(trimmed)
		if err != nil {
			return ""
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			host = u.Host
		case "ssh":
			host = u.Hostname()
			if port := u.Port(); port != "" && port != "22" {
				host = host + ":" + port
			}
		default:
			return ""
		}
		cleanPath = u.Path
	}

	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	cleanPath = strings.Trim(cleanPath, "/")
	cleanPath = strings.TrimSuffix(cleanPath, ".git")
	cleanPath = strings.Trim(cleanPath, "/")
	if cleanPath == "" || !strings.Contains(cleanPath, "/") {
		return ""
	}
	return SanitizeExternalWebURL("https://" + host + "/" + cleanPath)
}

// CanonicalRepoFromRemoteURL extracts lowercase "owner/repo" from a git remote URL, or returns "".
func CanonicalRepoFromRemoteURL(raw string) string {
	webURL := NormalizeGitRemoteWebURL(raw)
	if webURL == "" {
		return ""
	}
	u, err := url.Parse(webURL)
	if err != nil {
		return ""
	}
	cleanPath := strings.ToLower(strings.Trim(u.Path, "/"))
	parts := strings.Split(cleanPath, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	if len(parts) == 2 {
		return parts[0] + "/" + parts[1]
	}
	return strings.Join(parts, "/")
}
