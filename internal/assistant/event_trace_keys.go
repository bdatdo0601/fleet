package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

var (
	ghPRURLRE         = regexp.MustCompile(`/pull/(\d+)\b`)
	ghIssueURLRE      = regexp.MustCompile(`/issues/(\d+)\b`)
	ghPRTitleRE       = regexp.MustCompile(`(?i)\bPR\b[^#]*#(\d+)\b`)
	ghIssueTitleRE    = regexp.MustCompile(`(?i)\bissue\b[^#]*#(\d+)\b`)
	ghMergeParenPRRE  = regexp.MustCompile(`\(\s*#(\d+)\s*\)`)
	ghRepoPathURLRE   = regexp.MustCompile(`^/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)(?:/|$)`)
	ghSubjectNumRE    = regexp.MustCompile(`#(\d+)\b`)
	ghReleaseTagSHARe = regexp.MustCompile(`(?i)\b(?:release|main)-\d{14}-([0-9a-f]{7,40})\b`)
	ghReleaseTagURLRE = regexp.MustCompile(`(?i)/releases/tag/([^/?#\s]+)`)
	ghHexSHARe        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	vaultTrailingIDRE = regexp.MustCompile(`\|\d+$`)
)

type evidenceFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mimetype"`
	Text string `json:"ocr_text,omitempty"`
}

type messageEvidence struct {
	MessageID string         `json:"message_id"`
	Mention   bool           `json:"mentions_user,omitempty"`
	Self      bool           `json:"from_user,omitempty"`
	Files     []evidenceFile `json:"attachments,omitempty"`
}

func evidenceForEvent(ev events.Event) *messageEvidence {
	conv, ok := extractConversationPayload(ev)
	if !ok {
		return nil
	}
	v := &messageEvidence{
		MessageID: conv.MessageID,
		Mention:   conv.IsMention && !boolVal(ev.Payload["bot_mention"]),
		Self:      conv.IsSelf,
	}
	if raw := ev.Payload["attachments"]; raw != nil {
		b, _ := json.Marshal(raw)
		if json.Unmarshal(b, &v.Files) != nil {
			v.Files = nil
		}
		v.Files = v.Files[:min(len(v.Files), 4)]
		for i, f := range v.Files {
			v.Files[i] = evidenceFile{
				ID:   truncateText(f.ID, 80),
				Name: truncateText(f.Name, 120),
				MIME: truncateText(f.MIME, 80),
			}
		}
	}
	return v
}

func encodeEvidence(v *messageEvidence) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func boolToSQLInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func higherSeverity(a, b string) string {
	if severityRank(b) > severityRank(a) {
		return strings.ToLower(strings.TrimSpace(b))
	}
	return cmp.Or(strings.ToLower(strings.TrimSpace(a)), "info")
}

func normalizeDigestChannel(ch string) string {
	return cmp.Or(normalizeChannelIDValue(ch), "general")
}

func parseStoreTimestampUTC(raw string, fallback time.Time) time.Time {
	clean := strings.TrimSpace(raw)
	if clean != "" {
		if ts, err := time.Parse(time.RFC3339Nano, clean); err == nil {
			return ts.UTC()
		}
		if ts, err := time.Parse(time.RFC3339, clean); err == nil {
			return ts.UTC()
		}
	}
	return fallback.UTC()
}

func computeSettleUntilISO(firstEventISO, nowISO string, debounceSec, maxWaitSec int) string {
	now := parseStoreTimestampUTC(nowISO, time.Now().UTC())
	if debounceSec <= 0 {
		return formatTimerUTC(now)
	}
	firstAt := parseStoreTimestampUTC(firstEventISO, now)
	deadline := now.Add(time.Duration(debounceSec) * time.Second)
	if maxWaitSec > 0 {
		capAt := firstAt.Add(time.Duration(maxWaitSec) * time.Second)
		if capAt.Before(deadline) {
			deadline = capAt
		}
	}
	return formatTimerUTC(deadline)
}

func sharedSubject(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "generic:") || s == "gsuite" || s == "gsuite:email" || s == "gsuite:calendar"
}

func hasHistoryKey(key string) bool {
	if key == "" || len(key) >= 200 {
		return false
	}
	if strings.HasPrefix(key, "conv:") {
		p := strings.SplitN(key, ":", 5)
		return len(p) == 5 && p[1] != "" && p[2] != "" && p[3] != "" && p[4] != ""
	}
	return isScopedTrace(key) || strings.HasPrefix(key, "gh:pr:") || strings.HasPrefix(key, "gh:issue:") || strings.HasPrefix(key, "agent:")
}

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

func isDefaultGitBranch(branch string) bool {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "", "main", "master", "head":
		return true
	default:
		return false
	}
}

func cleanGitBranchName(raw string) string {
	b := strings.TrimSpace(raw)
	b = strings.TrimPrefix(b, "refs/heads/")
	b = strings.TrimPrefix(b, "refs/tags/")
	return strings.TrimSpace(b)
}

func extractEventBranch(ev events.Event) string {
	if b := cleanGitBranchName(eventEntityString(ev, "branch")); b != "" {
		return b
	}
	for _, k := range []string{"head_branch", "branch", "head_ref"} {
		if b := cleanGitBranchName(strVal(ev.Payload[k])); b != "" {
			return b
		}
	}
	if ref := strVal(ev.Payload["ref"]); strings.HasPrefix(ref, "refs/heads/") {
		return cleanGitBranchName(ref)
	}
	for _, nested := range []string{"workflow_job", "workflow_run", "check_run", "pull_request"} {
		sub, ok := ev.Payload[nested].(map[string]any)
		if !ok {
			continue
		}
		if b := cleanGitBranchName(strVal(sub["head_branch"])); b != "" {
			return b
		}
		if head, ok := sub["head"].(map[string]any); ok {
			if b := cleanGitBranchName(strVal(head["ref"])); b != "" {
				return b
			}
		}
		if cs, ok := sub["check_suite"].(map[string]any); ok {
			if b := cleanGitBranchName(strVal(cs["head_branch"])); b != "" {
				return b
			}
		}
	}
	return ""
}

func extractCanonicalRepoFromGitHubURL(rawURL string) string {
	clean := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(clean), "https://github.com/") {
		return ""
	}
	rest := strings.TrimPrefix(clean, "https://github.com")
	if m := ghRepoPathURLRE.FindStringSubmatch("/" + strings.TrimPrefix(rest, "/")); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func normalizeRepoCandidate(raw string) string {
	if canon := events.CanonicalRepoFromRemoteURL(raw); canon != "" {
		return canon
	}
	clean := strings.ToLower(strings.TrimSpace(raw))
	clean = strings.TrimSuffix(strings.Trim(clean, "/"), ".git")
	if before, _, ok := strings.Cut(clean, ":"); ok {
		clean = before
	}
	parts := strings.Split(clean, "/")
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.ContainsAny(clean, " \t#@") {
		return clean
	}
	return ""
}

func extractCanonicalEventRepo(ev events.Event) string {
	for _, cand := range []string{
		eventEntityString(ev, "repo"),
		strVal(ev.Payload["repo"]),
		extractGitHubRepo(ev),
	} {
		if norm := normalizeRepoCandidate(cand); norm != "" {
			return norm
		}
	}
	if remote := strVal(ev.Payload["git_remote_url"]); remote != "" {
		if canon := events.CanonicalRepoFromRemoteURL(remote); canon != "" {
			return canon
		}
	}
	for _, u := range []string{ev.URL, strVal(ev.Payload["url"])} {
		if canon := extractCanonicalRepoFromGitHubURL(u); canon != "" {
			return canon
		}
	}
	for _, l := range ev.Links {
		if canon := extractCanonicalRepoFromGitHubURL(l.URL); canon != "" {
			return canon
		}
	}
	return ""
}

func isReleaseGitHubEvent(evType string, ev events.Event) bool {
	if strings.HasPrefix(evType, "github.release") {
		return true
	}
	if strings.HasPrefix(evType, "github.workflow_") {
		lowTitle := strings.ToLower(strings.TrimSpace(ev.Title))
		wfName := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["workflow_name"])))
		return strings.Contains(lowTitle, "release") || strings.Contains(wfName, "release")
	}
	return false
}

func isCIGitHubEvent(evType string) bool {
	return strings.HasPrefix(evType, "github.ci.") ||
		strings.HasPrefix(evType, "github.workflow_") ||
		strings.HasPrefix(evType, "github.check_")
}

func extractReleaseIDOrTag(ev events.Event, evURL string) string {
	for _, k := range []string{"tag_name", "release_tag", "tag"} {
		if v := strings.TrimSpace(strVal(ev.Payload[k])); v != "" {
			return strings.ToLower(v)
		}
	}
	for _, txt := range []string{ev.Title, evURL} {
		if m := ghReleaseTagSHARe.FindStringSubmatch(txt); len(m) == 2 {
			return strings.ToLower(m[0])
		}
		if m := ghReleaseTagURLRE.FindStringSubmatch(txt); len(m) == 2 {
			return strings.ToLower(m[1])
		}
	}
	if sha := extractGitHubCommitSHA(ev, evURL); sha != "" {
		return sha
	}
	if runID := firstNonEmptyPayloadIntStr(ev.Payload, "run_id", "workflow_run_id"); runID != "" {
		return "run-" + runID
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
	if strings.Contains(strings.ToLower(ev.Subject), "#") && (strings.HasPrefix(evType, "github.pr") || strings.Contains(strings.ToLower(ev.Title), "pr")) {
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
	repo := cmp.Or(extractCanonicalEventRepo(ev), extractGitHubRepo(ev))
	evURL := cmp.Or(strings.TrimSpace(ev.URL), strings.TrimSpace(strVal(ev.Payload["url"])))
	evType := normalizeGitHubEventType(ev.Type)
	if isReleaseGitHubEvent(evType, ev) && repo != "" {
		if relID := extractReleaseIDOrTag(ev, evURL); relID != "" {
			return truncateText("gh:release:"+repo+":"+relID, 200)
		}
	}
	if prNum := cmp.Or(eventEntityString(ev, "pr_number"), extractGitHubPRNumber(ev, evURL, evType)); prNum != "" && repo != "" {
		return truncateText("gh:pr:"+repo+"#"+prNum, 200)
	}
	if issueNum := extractGitHubIssueNumber(ev, evURL, evType); issueNum != "" && repo != "" {
		return truncateText("gh:issue:"+repo+"#"+issueNum, 200)
	}
	if isCIGitHubEvent(evType) && repo != "" {
		if branch := extractEventBranch(ev); !isDefaultGitBranch(branch) {
			return truncateText("gh:branch:"+repo+":"+strings.ToLower(branch), 200)
		}
	}
	if sha := extractGitHubCommitSHA(ev, evURL); sha != "" {
		if repo != "" {
			return truncateText("gh:commit:"+repo+"@"+sha, 200)
		}
		return "gh:commit:" + sha
	}
	if m := ghSubjectNumRE.FindStringSubmatch(ev.Subject); len(m) == 2 && repo != "" {
		return truncateText("gh:pr:"+repo+"#"+m[1], 200)
	}
	if repo != "" {
		return truncateText("gh:repo:"+repo, 200)
	}
	return ""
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
	if key := deriveInfraEventTraceKey(ev, evType); key != "" {
		return key
	}
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	if subj == "" || sharedSubject(subj) {
		return ""
	}
	return truncateText(evType+":"+subj, 200)
}

func deriveInfraEventTraceKey(ev events.Event, evType string) string {
	switch evType {
	case "infra.device_degraded", "infra.device_recovered":
		if dev := extractInfraDeviceName(ev); dev != "" {
			return truncateText("device:"+dev, 200)
		}
	}
	return ""
}

func extractInfraDeviceName(ev events.Event) string {
	raw := cmp.Or(
		strings.TrimSpace(strVal(ev.Payload["device"])),
		strings.TrimSpace(eventEntityString(ev, "device")),
		strings.TrimSpace(ev.Subject),
	)
	low := strings.ToLower(raw)
	low = strings.TrimPrefix(low, "device:")
	low = strings.TrimPrefix(low, "node:")
	return strings.TrimSpace(low)
}

func conversationDigestSubject(conv conversationPayload, ev events.Event) string {
	threadOrContact := cmp.Or(conv.RootID, conv.ThreadID, conv.ChannelID, ev.Subject, ev.Actor)
	prov := strings.ToLower(strings.TrimSpace(conv.Provider))
	if prov == "signal" || prov == "imessage" ||
		(conv.ThreadID == "" && (conv.IsDM || conv.ChannelType == "im" || conv.ChannelType == "mpim")) {
		threadOrContact = cmp.Or(conv.ChannelID, ev.Subject, ev.Actor)
	}
	raw := "conv:" + cmp.Or(prov, "external") + ":" +
		cmp.Or(strings.ToLower(strings.TrimSpace(conv.Account)), "default") + ":" +
		strings.ToLower(strings.TrimSpace(conv.ChannelID)) + ":" +
		strings.ToLower(strings.TrimSpace(threadOrContact))
	return truncateText(raw, 240)
}

func inferDigestCategoryFromEvent(evType, current string, ev events.Event) string {
	if ev.TriageHints != nil && strings.TrimSpace(ev.TriageHints.Category) != "" {
		return strings.ToLower(strings.TrimSpace(ev.TriageHints.Category))
	}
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
		return "mail"
	case strings.Contains(evType, "calendar") || strings.HasPrefix(evType, "gcal."):
		return "calendar"
	case strings.HasPrefix(evType, "bigboi.vault.") || strings.HasPrefix(evType, "vault."):
		return "vault"
	case strings.HasPrefix(evType, "rss.") || strings.Contains(evType, "interest.") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Subject)), "interest:") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Subject)), "rss:"):
		return "rss"
	default:
		if conv, ok := extractConversationPayload(ev); ok && conv.Provider != "" {
			return conv.Provider
		}
		return current
	}
}

func inferDigestCategoryAndMeta(evs []events.Event) (category, repo, sessionID, sev string) {
	category = "other"
	sev = "info"
	for _, ev := range evs {
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		sev = higherSeverity(sev, ev.Severity)
		if repo == "" {
			if r := strings.TrimSpace(strVal(ev.Payload["repo"])); r != "" {
				repo = r
			} else if cands := extractEventRepoCandidates(ev); len(cands) > 0 {
				repo = cands[0]
			}
		}
		if sessionID == "" {
			if sid := strings.TrimSpace(strVal(ev.Payload["session_id"])); sid != "" {
				sessionID = sid
			} else if strings.HasPrefix(evType, "agent.") {
				sessionID = strings.TrimSpace(ev.Subject)
			}
		}
		category = inferDigestCategoryFromEvent(evType, category, ev)
	}
	return category, repo, sessionID, sev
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

func mergeDigestBindings(existing, added []TopicBinding) []TopicBinding {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	byKey := make(map[string]TopicBinding, len(existing)+len(added))
	var order []string
	for _, list := range [][]TopicBinding{existing, added} {
		for _, b := range list {
			prov := strings.ToLower(strings.TrimSpace(b.Provider))
			acct := strings.ToLower(strings.TrimSpace(b.Account))
			ch := strings.TrimSpace(b.ChannelID)
			th := strings.TrimSpace(b.ThreadTS)
			if prov == "" && ch == "" {
				continue
			}
			k := prov + "|" + acct + "|" + strings.ToLower(ch) + "|" + th
			if cur, ok := byKey[k]; ok {
				cur.ChannelName = cmp.Or(b.ChannelName, cur.ChannelName)
				cur.ChannelType = cmp.Or(b.ChannelType, cur.ChannelType)
				cur.RootTS = cmp.Or(b.RootTS, cur.RootTS)
				cur.LastTS = cmp.Or(b.LastTS, cur.LastTS)
				cur.Subject = cmp.Or(b.Subject, cur.Subject)
				cur.ReadTool = cmp.Or(b.ReadTool, cur.ReadTool)
				byKey[k] = cur
				continue
			}
			byKey[k] = b
			order = append(order, k)
		}
	}
	out := make([]TopicBinding, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

func buildDeterministicDigestSummary(evs []events.Event, fallbackTitle, fallbackSummary string) (title, summary string) {
	title = cleanEventText(fallbackTitle)
	summary = cleanEventText(fallbackSummary)
	if title == "" && len(evs) > 0 {
		title = cleanEventText(cmp.Or(evs[len(evs)-1].Title, evs[len(evs)-1].Type))
	}
	if summary == "" && len(evs) > 0 {
		summary = cleanEventText(cmp.Or(evs[len(evs)-1].Summary, evs[len(evs)-1].Title))
	}
	return truncateText(title, 160), truncateText(summary, 1200)
}

func marshalPayloadExcerpt(payload map[string]any) string {
	if len(payload) == 0 {
		return ""
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	if len(b) <= 2000 {
		return string(b)
	}
	return string(b[:2000])
}

func marshalDigestJSON[T any](v T, fallback string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return fallback
	}
	return string(b)
}

func isScopedTrace(key string) bool {
	return strings.HasPrefix(key, "email:") || strings.HasPrefix(key, "calendar:") || strings.HasPrefix(key, "conv:")
}

func matchesSubjectAlias(term streamQueryTerm, ev events.Event) bool {
	return term.Field == "subject" && len(term.Values) == 1 && matchesScopedTrace(ev, term.Values[0])
}

func matchesScopedTrace(ev events.Event, target string) bool {
	return isScopedTrace(target) && !strings.Contains(target, "*") && strings.EqualFold(target, deriveEventTraceKey(ev))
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
