package assistant

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

// A stream is one literal event type. Never reconstruct it from a subject,
// a provider prefix, a model response or a mixed batch.
var streamTypeName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,159}$`)

func confirmedStream(r EventIngressRule) bool {
	return streamTypeName.MatchString(r.ConfirmedStream) && r.MatchQuery == "type:"+r.ConfirmedStream
}

func sharedSubject(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "generic:") || s == "gsuite" || s == "gsuite:email" || s == "gsuite:calendar"
}

// Keep old shared-subject rules visible for inspection, but inactive.
func sharedMuteQuery(query string) bool {
	terms, err := parseLegacyStreamTokens(query)
	return err == nil && len(terms) == 1 && terms[0].Field == "subject" && !terms[0].Negate && len(terms[0].Values) == 1 && sharedSubject(terms[0].Values[0])
}

// Digest subjects are event data. Do not turn a wildcard, a comma-separated
// list, or an incomplete identifier into a persistent filter.
func safeMuteSubject(s string) bool {
	if s == "" || strings.HasPrefix(s, "event:") || sharedSubject(s) || strings.ContainsAny(s, "*,\r\n") || strings.HasSuffix(s, ":") || strings.Contains(s, "::") {
		return false
	}
	parts := strings.Split(strings.ToLower(s), ":")
	switch parts[0] {
	case "gsuite", "slack":
		if len(parts) < 4 {
			return false
		}
	case "email", "calendar":
		if len(parts) < 3 {
			return false
		}
	case "conv":
		if len(parts) < 5 {
			return false
		}
	}
	query := buildMuteMatchQuery("", s, "")
	if isExplicitExprStreamQuery(query) {
		return false
	}
	terms, err := parseLegacyStreamTokens(query)
	return err == nil && len(terms) == 1 && terms[0].Field == "subject" && !terms[0].Negate && len(terms[0].Values) == 1 && strings.EqualFold(terms[0].Values[0], s)
}

func isScopedTrace(key string) bool {
	return strings.HasPrefix(key, "email:") || strings.HasPrefix(key, "calendar:") || strings.HasPrefix(key, "conv:")
}

// Alias only exact canonical subjects. A saved wildcard must never gain new matches.
func matchesSubjectAlias(term streamQueryTerm, ev events.Event) bool {
	return term.Field == "subject" && len(term.Values) == 1 && matchesScopedTrace(ev, term.Values[0])
}

func matchesScopedTrace(ev events.Event, target string) bool {
	return isScopedTrace(target) && !strings.Contains(target, "*") && strings.EqualFold(target, deriveEventTraceKey(ev))
}

func incompatibleTraces(a, b string) bool {
	return a != b && (isScopedTrace(a) || isScopedTrace(b) || hasHistoryKey(a) || hasHistoryKey(b))
}

func workspaceTrace(ev events.Event) string {
	kind := strings.ToLower(ev.Type)
	switch {
	case strings.Contains(kind, "gsuite.email"):
		if key := deriveEmailTraceKey(ev); key != "" {
			return key
		}
	case strings.Contains(kind, "calendar."):
		id := strings.TrimSpace(cmp.Or(strVal(ev.Payload["eventId"]), strVal(ev.Payload["event_id"]), eventEntityString(ev, "thread_id")))
		if id != "" {
			acct := cmp.Or(eventEntityString(ev, "account"), strVal(ev.Payload["account"]), strVal(ev.Payload["email"]), "default")
			return strings.ToLower("calendar:" + acct + ":" + id)
		}
	default:
		return ""
	}
	if sharedSubject(ev.Subject) && ev.ID > 0 {
		return fmt.Sprintf("event:%d", ev.ID)
	}
	return ""
}

func protectedMailTitle(title string) bool {
	title = strings.ToLower(title)
	for _, signal := range []string{"sign-in", "sign in", "signed in", "login", "log in", "password", "passkey", "security alert", "verification code", "access token", "oauth", "action required", "approval required", "verify your", "account recovery", "payment failed", "payment declined", "payment overdue", "failed payment", "past due", "payment due", "approval request", "new device", "suspicious activity"} {
		if strings.Contains(title, signal) {
			return true
		}
	}
	return false
}

// Noise filters may suppress sensitive notices only when scoped to an
// individual conversation or calendar event. This also covers saved rules.
func allowMute(ev events.Event, terms []streamQueryTerm) bool {
	kind := strings.ToLower(ev.Type)
	mailNotice := (strings.Contains(kind, "email") || strings.HasPrefix(kind, "gmail.")) && protectedMailTitle(ev.Title)
	if !sharedSubject(ev.Subject) && !strings.Contains(kind, "calendar.") && !mailNotice {
		return true
	}
	for _, term := range terms {
		if term.Field != "subject" || term.Negate || len(term.Values) != 1 {
			continue
		}
		val := term.Values[0]
		if !safeMuteSubject(val) {
			continue
		}
		if strings.EqualFold(val, ev.Subject) || (isScopedTrace(val) && strings.EqualFold(val, deriveEventTraceKey(ev))) {
			return true
		}
	}
	return false
}
