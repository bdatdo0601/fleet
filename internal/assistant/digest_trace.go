package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

var (
	ghPRURLRE         = regexp.MustCompile(`/pull/(\d+)\b`)
	ghIssueURLRE      = regexp.MustCompile(`/issues/(\d+)\b`)
	ghPRTitleRE       = regexp.MustCompile(`(?i)\bPR\b[^#]*#(\d+)\b`)
	ghIssueTitleRE    = regexp.MustCompile(`(?i)\bissue\b[^#]*#(\d+)\b`)
	ghSubjectNumRE    = regexp.MustCompile(`#(\d+)\b`)
	ghReleaseTagSHARe = regexp.MustCompile(`(?i)\b(?:release|main)-\d{14}-([0-9a-f]{7,40})\b`)
	ghHexSHARe        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	vaultTrailingIDRE = regexp.MustCompile(`\|\d+$`)
)

func eventEntityString(ev events.Event, key string) string {
	if ev.Entity == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "provider":
		return strings.TrimSpace(ev.Entity.Provider)
	case "account":
		return strings.TrimSpace(ev.Entity.Account)
	case "repo":
		return strings.TrimSpace(ev.Entity.Repo)
	case "branch":
		return strings.TrimSpace(ev.Entity.Branch)
	case "pr_number":
		return strings.TrimSpace(ev.Entity.PRNumber)
	case "session_id":
		return strings.TrimSpace(ev.Entity.SessionID)
	case "device":
		return strings.TrimSpace(ev.Entity.Device)
	case "harness":
		return strings.TrimSpace(ev.Entity.Harness)
	case "state":
		return strings.TrimSpace(ev.Entity.State)
	case "old_state":
		return strings.TrimSpace(ev.Entity.OldState)
	case "channel_id":
		return strings.TrimSpace(ev.Entity.ChannelID)
	case "thread_id":
		return strings.TrimSpace(ev.Entity.ThreadID)
	default:
		return ""
	}
}

func firstNonEmptyPayloadIntStr(payload map[string]any, keys ...string) string {
	for _, k := range keys {
		if len(payload) == 0 {
			break
		}
		v, ok := payload[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case float64:
			if t > 0 {
				return strconv.FormatInt(int64(t), 10)
			}
		case int64:
			if t > 0 {
				return strconv.FormatInt(t, 10)
			}
		case int:
			if t > 0 {
				return strconv.Itoa(t)
			}
		}
	}
	return ""
}

func extractGitHubRepo(ev events.Event) string {
	repo := strings.ToLower(strings.TrimSpace(cmp.Or(
		strVal(ev.Payload["repo"]),
		eventEntityString(ev, "repo"),
	)))
	if repo == "" && strings.Contains(ev.Subject, "/") {
		subj := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(ev.Subject, "github:")))
		if idx := strings.IndexAny(subj, "#@"); idx >= 0 {
			subj = subj[:idx]
		}
		return subj
	}
	return repo
}

func extractGitHubPRNumber(ev events.Event, evURL, evType string) string {
	if prNum := firstNonEmptyPayloadIntStr(ev.Payload, "pr_number"); prNum != "" {
		return prNum
	}
	if strings.HasPrefix(evType, "github.pr.") {
		if prNum := firstNonEmptyPayloadIntStr(ev.Payload, "number"); prNum != "" {
			return prNum
		}
	}
	if m := ghPRURLRE.FindStringSubmatch(evURL); len(m) == 2 {
		return m[1]
	}
	if m := ghPRTitleRE.FindStringSubmatch(ev.Title); len(m) == 2 {
		return m[1]
	}
	subjLow := strings.ToLower(ev.Subject)
	if strings.Contains(subjLow, "#") && (strings.HasPrefix(evType, "github.pr") || strings.Contains(strings.ToLower(ev.Title), "pr")) {
		if m := ghSubjectNumRE.FindStringSubmatch(ev.Subject); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

func extractGitHubIssueNumber(ev events.Event, evURL, evType string) string {
	if issueNum := firstNonEmptyPayloadIntStr(ev.Payload, "issue_number"); issueNum != "" {
		return issueNum
	}
	if strings.HasPrefix(evType, "github.issue.") {
		if issueNum := firstNonEmptyPayloadIntStr(ev.Payload, "number"); issueNum != "" {
			return issueNum
		}
	}
	if m := ghIssueURLRE.FindStringSubmatch(evURL); len(m) == 2 {
		return m[1]
	}
	if m := ghIssueTitleRE.FindStringSubmatch(ev.Title); len(m) == 2 {
		return m[1]
	}
	return ""
}

func extractGitHubCommitSHA(ev events.Event, evURL string) string {
	for _, cand := range []string{
		strVal(ev.Payload["sha"]),
		strVal(ev.Payload["head_sha"]),
		strVal(ev.Payload["commit"]),
	} {
		clean := strings.ToLower(strings.TrimSpace(cand))
		if ghHexSHARe.MatchString(clean) {
			return clean[:min(len(clean), 7)]
		}
	}
	for _, txt := range []string{ev.Title, evURL} {
		if m := ghReleaseTagSHARe.FindStringSubmatch(txt); len(m) == 2 {
			sha := strings.ToLower(m[1])
			return sha[:min(len(sha), 7)]
		}
	}
	return ""
}

func deriveGitHubTraceKey(ev events.Event) string {
	repo := extractGitHubRepo(ev)
	evURL := cmp.Or(strings.TrimSpace(ev.URL), strings.TrimSpace(strVal(ev.Payload["url"])))
	evType := normalizeGitHubEventType(ev.Type)

	if prNum := extractGitHubPRNumber(ev, evURL, evType); prNum != "" && repo != "" {
		return truncateText("gh:pr:"+repo+"#"+prNum, 200)
	}
	if issueNum := extractGitHubIssueNumber(ev, evURL, evType); issueNum != "" && repo != "" {
		return truncateText("gh:issue:"+repo+"#"+issueNum, 200)
	}
	if sha := extractGitHubCommitSHA(ev, evURL); sha != "" {
		return "gh:commit:" + sha
	}
	if repo != "" {
		return truncateText("gh:repo:"+repo, 200)
	}
	return ""
}

func inferDigestCategoryFromEvent(evType, current string, ev events.Event) string {
	switch {
	case strings.HasPrefix(evType, "agent."):
		return "agent"
	case current != "other":
		return current
	case strings.HasPrefix(normalizeGitHubEventType(evType), "github."):
		return "github"
	case strings.HasPrefix(evType, "infra."):
		return "infra"
	case strings.Contains(evType, "gsuite.email") || strings.HasPrefix(evType, "email.") || strings.HasPrefix(evType, "gmail."):
		return "email"
	case strings.HasPrefix(evType, "bigboi.vault.") || strings.HasPrefix(evType, "vault."):
		return "vault"
	default:
		if conv, ok := extractConversationPayload(ev); ok && conv.Provider != "" {
			return conv.Provider
		}
		return current
	}
}

func resolveDigestBatchSubjectAndTrace(cleanSubj string, evs []events.Event) (string, string) {
	var traceKey string
	for _, ev := range evs {
		if k := deriveEventTraceKey(ev); k != "" {
			traceKey = k
			break
		}
	}
	if len(evs) > 0 {
		last := evs[len(evs)-1]
		if k := deriveEventTraceKey(last); k != "" {
			traceKey = k
		}
		if conv, ok := extractConversationPayload(last); ok && (cleanSubj == "" || cleanSubj == strings.TrimSpace(last.Subject) || cleanSubj == strings.TrimSpace(last.Type)) {
			cleanSubj = conversationDigestSubject(conv, last)
		}
	}
	if (cleanSubj == "" || sharedSubject(cleanSubj)) && traceKey != "" {
		cleanSubj = traceKey
	}
	return cleanSubj, traceKey
}

func deriveEmailTraceKey(ev events.Event) string {
	acct := strings.ToLower(strings.TrimSpace(cmp.Or(
		eventEntityString(ev, "account"),
		strVal(ev.Payload["account"]),
		"default",
	)))
	threadID := strings.TrimSpace(cmp.Or(
		strVal(ev.Payload["threadId"]),
		strVal(ev.Payload["thread_id"]),
		eventEntityString(ev, "thread_id"),
	))
	if threadID != "" {
		return truncateText("email:"+acct+":"+strings.ToLower(threadID), 200)
	}
	msgID := strings.TrimSpace(cmp.Or(
		strVal(ev.Payload["messageId"]),
		strVal(ev.Payload["message_id"]),
	))
	if msgID != "" {
		return truncateText("email:"+acct+":msg:"+strings.ToLower(msgID), 200)
	}
	return ""
}

func deriveEventTraceKey(ev events.Event) string {
	if key := workspaceTrace(ev); key != "" {
		return key
	}
	if tid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["trace_id"]), strVal(ev.Payload["correlation_id"]))); tid != "" {
		return truncateText("trace:"+strings.ToLower(tid), 200)
	}
	if conv, ok := extractConversationPayload(ev); ok {
		return truncateText(conversationDigestSubject(conv, ev), 200)
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	ghType := normalizeGitHubEventType(evType)
	if strings.HasPrefix(evType, "agent.") {
		if sid := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), eventEntityString(ev, "session_id"), ev.Subject))); sid != "" {
			return truncateText("agent:"+sid, 200)
		}
	}
	if strings.HasPrefix(ghType, "github.") {
		if k := deriveGitHubTraceKey(ev); k != "" {
			return k
		}
	}
	if strings.Contains(evType, "email") || strings.Contains(evType, "gsuite.email") || strings.HasPrefix(evType, "gmail.") {
		if k := deriveEmailTraceKey(ev); k != "" {
			return k
		}
	}
	if evType == "bigboi.vault.wiki.handoff" || evType == "vault.wiki.handoff" {
		if subj := strings.ToLower(strings.TrimSpace(ev.Subject)); subj != "" {
			prefix := vaultTrailingIDRE.ReplaceAllString(subj, "")
			return truncateText("vault:wiki_handoff:"+prefix, 200)
		}
	}
	if strings.HasPrefix(evType, "bigboi.vault.inbox.") || strings.HasPrefix(evType, "vault.inbox.") {
		if subj := strings.ToLower(strings.TrimSpace(ev.Subject)); subj != "" {
			return truncateText("vault:inbox:"+subj, 200)
		}
	}
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	if subj == "" || sharedSubject(subj) {
		return ""
	}
	return truncateText(evType+":"+subj, 200)
}

func loadMergeDigest(tx *sql.Tx, id, label string) (DigestItem, error) {
	item, err := scanDigestItem(tx.QueryRow(`SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return DigestItem{}, newErr(fmt.Sprintf("%s digest %q not found", label, id), http.StatusNotFound)
	}
	return item, err
}

// MergeDigestItems coalesces sourceID into targetID inside one transaction, transferring raw events and briefing links.
func (s *Store) MergeDigestItems(sourceID, targetID, nowISO string) (DigestItem, error) {
	cleanSrc := strings.TrimSpace(sourceID)
	cleanDst := strings.TrimSpace(targetID)
	if cleanSrc == "" || cleanDst == "" || cleanSrc == cleanDst {
		return DigestItem{}, newErr("distinct source and target digest IDs are required", http.StatusBadRequest)
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DigestItem{}, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	src, err := loadMergeDigest(tx, cleanSrc, "source")
	if err != nil {
		return DigestItem{}, err
	}
	dst, err := loadMergeDigest(tx, cleanDst, "target")
	if err != nil {
		return DigestItem{}, err
	}

	if incompatibleTraces(src.TraceKey, dst.TraceKey) {
		return DigestItem{}, newErr("Cannot merge unrelated conversations or tasks", http.StatusBadRequest)
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_digest_events(
			digest_id, raw_event_id, event_type, source, actor, title, summary, url, severity, trusted, trust_source, created_at, evidence_json
		)
		SELECT ?, raw_event_id, event_type, source, actor, title, summary, url, severity, trusted, trust_source, created_at, evidence_json
		FROM assistant_digest_events WHERE digest_id = ?`,
		dst.ID, src.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_digest_events WHERE digest_id = ?`, src.ID); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_briefing_topics(digest_id, topic_id, created_at)
		SELECT ?, topic_id, created_at FROM assistant_briefing_topics WHERE digest_id = ?`,
		dst.ID, src.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_briefing_topics WHERE digest_id = ?`, src.ID); err != nil {
		return DigestItem{}, err
	}

	dst.Bullets = mergeDigestBullets(dst.Bullets, src.Bullets)
	dst.EventIDs = mergeDigestEventIDs(dst.EventIDs, src.EventIDs)
	dst.Bindings = mergeDigestBindings(dst.Bindings, src.Bindings)
	dst.UntrustedEvents = NormalizeUntrustedEventRefs(append(dst.UntrustedEvents, src.UntrustedEvents...))
	dst.Severity = higherSeverity(dst.Severity, src.Severity)
	dst.SessionID = cmp.Or(dst.SessionID, src.SessionID)
	dst.Repo = cmp.Or(dst.Repo, src.Repo)
	dst.TraceKey = cmp.Or(dst.TraceKey, src.TraceKey)
	mergedTrusted := dst.IsTrusted() && src.IsTrusted()
	dst.Trusted = &mergedTrusted
	dst.ExternalLinks = mergeDigestExternalLinks(dst.ExternalLinks, src.ExternalLinks, mergedTrusted)
	dst.Revision++
	var joinCount int
	if qErr := tx.QueryRow(`SELECT COUNT(*) FROM assistant_digest_events WHERE digest_id = ?`, dst.ID).Scan(&joinCount); qErr == nil && joinCount > 0 {
		dst.EventCount = joinCount
	} else {
		dst.EventCount += max(src.EventCount, 1)
	}
	if dst.Status == DigestStatusNotified {
		dst.BriefingNextCheckAt = ts
		bumpCoalescedWatchBudget(&dst)
	}
	dst.UpdatedAt = ts

	bulletsB, _ := json.Marshal(dst.Bullets)
	idsB, _ := json.Marshal(dst.EventIDs)
	bindingsB, _ := json.Marshal(dst.Bindings)
	if len(dst.Bindings) == 0 {
		bindingsB = []byte("[]")
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items
		 SET bullets_json = ?, event_ids_json = ?, event_count = ?, revision = ?,
		     severity = ?, session_id = ?, repo = ?, trace_key = ?, trusted = ?,
		     bindings_json = ?, untrusted_events_json = ?, external_links_json = ?, briefing_next_check_at = ?, watch_max_checks = ?, updated_at = ?
		 WHERE id = ?`,
		string(bulletsB), string(idsB), dst.EventCount, dst.Revision,
		dst.Severity, dst.SessionID, dst.Repo, dst.TraceKey, boolToSQLInt(mergedTrusted),
		string(bindingsB), marshalUntrustedEventsJSON(dst.UntrustedEvents), marshalExternalLinksJSON(dst.ExternalLinks), dst.BriefingNextCheckAt, dst.WatchMaxChecks, dst.UpdatedAt, dst.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items
		 SET status = 'handled',
		     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
		     read_source = 'merged',
		     disposition_reason = ?,
		     updated_at = ?
		 WHERE id = ?`,
		ts, truncateText("merged_into:"+dst.ID, 120), ts, src.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return dst, nil
}

func livingDigestCoalesceSinceISO(nowISO string) string {
	now := parseStoreTimestampUTC(nowISO, time.Now().UTC())
	return formatTimerUTC(now.Add(-24 * time.Hour))
}
