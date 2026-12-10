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
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const maxSlackTimestampSkew = 5 * time.Minute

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

func verifyWebhookSignature(source string, rawBody []byte, headers map[string]string, srcCfg InboxSourceConfig, secret string, now time.Time) error {
	cleanSecret := strings.TrimSpace(secret)
	if cleanSecret == "" {
		if srcCfg.AllowUnsigned {
			return nil
		}
		return errors.New("unsigned webhook rejected (configure webhook_secret_op_ref or allow_unsigned)")
	}
	switch source {
	case "github":
		sig := strings.TrimSpace(headers["x-hub-signature-256"])
		if !strings.HasPrefix(strings.ToLower(sig), "sha256=") {
			return errors.New("missing or invalid x-hub-signature-256")
		}
		want := hmacSHA256Hex(cleanSecret, rawBody)
		if !constantTimeHexEqual(sig[len("sha256="):], want) {
			return errors.New("github webhook signature mismatch")
		}
		return nil
	case "slack":
		tsStr := strings.TrimSpace(headers["x-slack-request-timestamp"])
		sig := strings.TrimSpace(headers["x-slack-signature"])
		tsSec, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil {
			return errors.New("missing or invalid x-slack-request-timestamp")
		}
		diff := now.Sub(time.Unix(tsSec, 0))
		if math.Abs(diff.Seconds()) > maxSlackTimestampSkew.Seconds() {
			return errors.New("slack webhook timestamp outside replay window")
		}
		if !strings.HasPrefix(sig, "v0=") {
			return errors.New("missing or invalid x-slack-signature")
		}
		base := "v0:" + tsStr + ":" + string(rawBody)
		want := hmacSHA256Hex(cleanSecret, []byte(base))
		if !constantTimeHexEqual(strings.TrimPrefix(sig, "v0="), want) {
			return errors.New("slack webhook signature mismatch")
		}
		return nil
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
	case "github":
		return normalizeGitHubWebhook(rawBody, headers, defaultChannel)
	case "slack":
		return normalizeSlackWebhook(rawBody, headers, defaultChannel)
	case "generic":
		return normalizeGenericWebhook(rawBody, headers, defaultChannel)
	default:
		return events.Event{}, false, fmt.Errorf("unsupported webhook source %q", source)
	}
}

func normalizeGitHubWebhook(rawBody []byte, headers map[string]string, defaultChannel string) (events.Event, bool, error) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return events.Event{}, false, fmt.Errorf("decode github payload: %w", err)
	}
	ghEvent := strings.ToLower(cmp.Or(headers["x-github-event"], strVal(body["event"]), "webhook"))
	delivery := strings.TrimSpace(headers["x-github-delivery"])
	repo := mapStr(body["repository"], "full_name")
	actor := cmp.Or(mapStr(body["sender"], "login"), mapStr(body["pusher"], "name"))
	action := strings.ToLower(strVal(body["action"]))

	payload := map[string]any{
		"github_event": ghEvent,
		"action":       action,
		"repo":         repo,
	}
	if repoPrivate, hasPriv := mapBool(body["repository"], "private"); hasPriv {
		payload["repo_private"] = repoPrivate
	}

	ev := events.Event{
		Type:        "github." + ghEvent,
		Severity:    "info",
		Source:      "github:webhook",
		Actor:       actor,
		ChannelHint: defaultChannel,
		Payload:     payload,
	}
	if delivery != "" {
		ev.DedupeKey = "gh:" + delivery
	} else {
		ev.DedupeKey = "gh:" + ghEvent + ":" + sha256Hex(rawBody)[:24]
	}

	switch ghEvent {
	case "ping":
		ev.Type = "github.ping"
		ev.Title = fmt.Sprintf("GitHub webhook verified (%s)", cmp.Or(repo, "repo"))
		ev.Summary = truncateText(strVal(body["zen"]), 240)
	case "pull_request":
		populateGitHubPREvent(&ev, body, repo, action)
	case "pull_request_review":
		populateGitHubReviewEvent(&ev, body, repo, action)
	case "pull_request_review_comment", "issue_comment":
		populateGitHubCommentEvent(&ev, body, repo, ghEvent, action)
	case "issues":
		populateGitHubIssueEvent(&ev, body, repo, action)
	case "workflow_run", "check_run", "check_suite":
		populateGitHubCIEvent(&ev, body, repo, ghEvent, action)
	case "push":
		ref := strings.TrimPrefix(strVal(body["ref"]), "refs/heads/")
		ev.Type = "github.push"
		ev.Subject = githubRepoSubject(repo, ref)
		ev.Title = fmt.Sprintf("Push to %s@%s", cmp.Or(repo, "repo"), cmp.Or(ref, "branch"))
		ev.Summary = truncateText(mapStr(body["head_commit"], "message"), 240)
		ev.Payload["branch"] = ref
		ev.Payload["after"] = truncateText(strVal(body["after"]), 12)
		if u := strVal(body["compare"]); u != "" {
			ev.Payload["url"] = u
		}
	case "release":
		populateGitHubReleaseEvent(&ev, body, repo, action)
	default:
		ev.Subject = githubRepoSubject(repo, "")
		ev.Title = fmt.Sprintf("GitHub %s%s on %s", ghEvent, suffixAction(action), cmp.Or(repo, "repo"))
		ev.Summary = truncateText(cmp.Or(mapStr(body["release"], "name"), strVal(body["ref"])), 240)
	}
	if ev.Title == "" {
		ev.Title = ev.Type
	}
	return ev, true, nil
}

func populateGitHubPREvent(ev *events.Event, body map[string]any, repo, action string) {
	pr, _ := body["pull_request"].(map[string]any)
	num := intVal(pr["number"])
	if num == 0 {
		num = intVal(body["number"])
	}
	title := strVal(pr["title"])
	url := strVal(pr["html_url"])
	merged, _ := pr["merged"].(bool)
	ev.Subject = githubNumSubject(repo, num)
	ev.Payload["number"] = num
	ev.Payload["url"] = url
	if title != "" {
		ev.Payload["pr_title"] = title
	}

	verb := cmp.Or(action, "updated")
	switch action {
	case "review_requested":
		ev.Type = "github.pr.review_requested"
		ev.Severity = "warn"
	case "closed":
		if merged {
			ev.Type = "github.pr.merged"
			verb = "merged"
		} else {
			ev.Type = "github.pr.closed"
		}
	case "opened", "reopened", "ready_for_review":
		ev.Type = "github.pr." + action
		ev.Severity = "info"
	default:
		ev.Type = "github.pr." + cmp.Or(action, "updated")
	}
	ev.Title = fmt.Sprintf("PR #%d %s (%s)", num, verb, cmp.Or(repo, "repo"))
	ev.Summary = truncateText(title, 260)
}

func populateGitHubReviewEvent(ev *events.Event, body map[string]any, repo, action string) {
	pr, _ := body["pull_request"].(map[string]any)
	rev, _ := body["review"].(map[string]any)
	num := intVal(pr["number"])
	state := strings.ToLower(strVal(rev["state"]))
	ev.Subject = githubNumSubject(repo, num)
	ev.Payload["number"] = num
	ev.Payload["url"] = cmp.Or(strVal(rev["html_url"]), strVal(pr["html_url"]))
	ev.Payload["review_state"] = state
	if state == "changes_requested" {
		ev.Type = "github.pr.changes_requested"
		ev.Severity = "warn"
	} else {
		ev.Type = "github.pr.review_" + cmp.Or(action, "submitted")
	}
	ev.Title = fmt.Sprintf("PR #%d review (%s) by %s", num, cmp.Or(state, action), cmp.Or(ev.Actor, "reviewer"))
	ev.Summary = truncateText(cmp.Or(strVal(rev["body"]), strVal(pr["title"])), 260)
}

func populateGitHubCommentEvent(ev *events.Event, body map[string]any, repo, ghEvent, action string) {
	comment, _ := body["comment"].(map[string]any)
	pr, _ := body["pull_request"].(map[string]any)
	issue, _ := body["issue"].(map[string]any)
	num := cmp.Or(intVal(pr["number"]), intVal(issue["number"]))
	ev.Subject = githubNumSubject(repo, num)
	ev.Payload["number"] = num
	ev.Payload["url"] = strVal(comment["html_url"])
	if ghEvent == "pull_request_review_comment" || (issue != nil && issue["pull_request"] != nil) {
		ev.Type = "github.pr.comment"
	} else {
		ev.Type = "github.issue.comment"
	}
	ev.Title = fmt.Sprintf("#%d comment%s on %s by %s", num, suffixAction(action), cmp.Or(repo, "repo"), cmp.Or(ev.Actor, "user"))
	ev.Summary = truncateText(strVal(comment["body"]), 260)
}

func populateGitHubIssueEvent(ev *events.Event, body map[string]any, repo, action string) {
	issue, _ := body["issue"].(map[string]any)
	num := intVal(issue["number"])
	ev.Subject = githubNumSubject(repo, num)
	ev.Type = "github.issue." + cmp.Or(action, "updated")
	ev.Payload["number"] = num
	ev.Payload["url"] = strVal(issue["html_url"])
	ev.Title = fmt.Sprintf("Issue #%d %s (%s)", num, cmp.Or(action, "updated"), cmp.Or(repo, "repo"))
	ev.Summary = truncateText(strVal(issue["title"]), 260)
}

func populateGitHubCIEvent(ev *events.Event, body map[string]any, repo, ghEvent, action string) {
	obj, _ := body[ghEvent].(map[string]any)
	name := cmp.Or(strVal(obj["name"]), ghEvent)
	conclusion := strings.ToLower(strVal(obj["conclusion"]))
	status := strings.ToLower(strVal(obj["status"]))
	branch := cmp.Or(strVal(obj["head_branch"]), mapStr(obj["check_suite"], "head_branch"))
	var prNum int
	if prs, ok := obj["pull_requests"].([]any); ok && len(prs) > 0 {
		if first, ok := prs[0].(map[string]any); ok {
			prNum = intVal(first["number"])
		}
	}
	if prNum > 0 {
		ev.Subject = githubNumSubject(repo, prNum)
		ev.Payload["number"] = prNum
	} else {
		ev.Subject = githubRepoSubject(repo, branch)
	}
	ev.Payload["url"] = strVal(obj["html_url"])
	ev.Payload["conclusion"] = conclusion
	ev.Payload["status"] = status
	ev.Payload["branch"] = branch

	switch conclusion {
	case "failure", "timed_out", "action_required":
		ev.Type = "github.ci.failed"
		ev.Severity = "error"
	case "success":
		ev.Type = "github.ci.succeeded"
	default:
		ev.Type = "github." + ghEvent + "." + cmp.Or(action, status, "updated")
	}
	ev.Title = fmt.Sprintf("CI %s: %s (%s)", cmp.Or(conclusion, status, action), name, cmp.Or(repo, "repo"))
	ev.Summary = truncateText(fmt.Sprintf("%s on %s", name, cmp.Or(branch, "default")), 240)
}

func populateGitHubReleaseEvent(ev *events.Event, body map[string]any, repo, action string) {
	rel, _ := body["release"].(map[string]any)
	tag := strVal(rel["tag_name"])
	name := cmp.Or(strVal(rel["name"]), tag)
	htmlURL := strVal(rel["html_url"])
	relBody := strVal(rel["body"])
	draft, _ := rel["draft"].(bool)
	prerelease, _ := rel["prerelease"].(bool)
	if action != "" {
		ev.Type = "github.release." + action
	} else {
		ev.Type = "github.release"
	}
	ev.Subject = githubRepoSubject(repo, tag)
	ev.Payload["url"] = htmlURL
	ev.Payload["tag_name"] = tag
	ev.Payload["release_name"] = name
	ev.Payload["draft"] = draft
	ev.Payload["prerelease"] = prerelease
	if relBody != "" {
		ev.Payload["body"] = truncateText(relBody, 1000)
	}
	label := cmp.Or(name, tag, "release")
	ev.Title = fmt.Sprintf("Release %s%s (%s)", label, suffixAction(action), cmp.Or(repo, "repo"))
	ev.Summary = truncateText(cmp.Or(relBody, name, tag), 260)
}

func normalizeSlackWebhook(rawBody []byte, headers map[string]string, defaultChannel string) (events.Event, bool, error) {
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return events.Event{}, false, fmt.Errorf("decode slack payload: %w", err)
	}
	if strVal(body["type"]) == "url_verification" {
		return events.Event{}, false, nil
	}
	if strVal(body["type"]) == "event_callback" {
		evMap, _ := body["event"].(map[string]any)
		evSubtype := strings.ToLower(cmp.Or(strVal(evMap["type"]), "event"))
		chID := strVal(evMap["channel"])
		user := cmp.Or(strVal(evMap["user"]), strVal(evMap["bot_id"]))
		text := strVal(evMap["text"])
		ts := cmp.Or(strVal(evMap["thread_ts"]), strVal(evMap["ts"]))
		evID := cmp.Or(strVal(body["event_id"]), strVal(evMap["client_msg_id"]), ts)

		evType := "slack." + evSubtype
		sev := "info"
		if evSubtype == "app_mention" || strVal(evMap["channel_type"]) == "im" {
			evType = "slack.mention"
			sev = "warn"
		}
		subj := "slack:" + cmp.Or(chID, "workspace")
		if ts != "" {
			subj += ":" + ts
		}
		return events.Event{
			Type:        evType,
			Severity:    sev,
			Source:      "slack:webhook",
			Actor:       user,
			Subject:     subj,
			ChannelHint: defaultChannel,
			DedupeKey:   "slack:" + cmp.Or(evID, sha256Hex(rawBody)[:24]),
			Title:       fmt.Sprintf("Slack %s in %s", evSubtype, cmp.Or(chID, "channel")),
			Summary:     truncateText(text, 280),
			Payload: map[string]any{
				"channel":   chID,
				"user":      user,
				"ts":        strVal(evMap["ts"]),
				"thread_ts": strVal(evMap["thread_ts"]),
				"retry":     headers["x-slack-retry-num"],
			},
		}, true, nil
	}

	// Slack Workflow / custom Slack webhook JSON payload
	chName := cmp.Or(strVal(body["channel"]), strVal(body["channel_id"]), strVal(body["channel_name"]))
	user := cmp.Or(strVal(body["user"]), strVal(body["user_name"]), strVal(body["actor"]))
	text := cmp.Or(strVal(body["text"]), strVal(body["summary"]), strVal(body["message"]))
	title := cmp.Or(strVal(body["title"]), fmt.Sprintf("Slack workflow message%s", suffixInChannel(chName)))
	ts := cmp.Or(strVal(body["thread_ts"]), strVal(body["ts"]))
	subj := "slack:" + cmp.Or(chName, "workflow")
	if ts != "" {
		subj += ":" + ts
	}
	sev := capExternalSeverity(cmp.Or(strVal(body["severity"]), "info"))
	return events.Event{
		Type:        sanitizeExternalEventType(strVal(body["type"]), "slack.workflow", "slack.workflow"),
		Severity:    sev,
		Source:      "slack:webhook",
		Actor:       user,
		Subject:     subj,
		ChannelHint: defaultChannel,
		DedupeKey:   "slack:" + cmp.Or(strVal(body["dedupe_key"]), sha256Hex(rawBody)[:24]),
		Title:       truncateText(title, 180),
		Summary:     truncateText(text, 280),
		Payload: map[string]any{
			"channel":   chName,
			"user":      user,
			"thread_ts": ts,
		},
	}, true, nil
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
	for _, reserved := range []string{"agent", "infra", "memory", "usage", "github", "slack"} {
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
		payload = p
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

func githubNumSubject(repo string, num int) string {
	if repo == "" && num == 0 {
		return ""
	}
	if num > 0 {
		return fmt.Sprintf("github:%s#%d", cmp.Or(repo, "repo"), num)
	}
	return "github:" + repo
}

func githubRepoSubject(repo, branch string) string {
	if repo == "" {
		return ""
	}
	if branch != "" {
		return fmt.Sprintf("github:%s@%s", repo, branch)
	}
	return "github:" + repo
}

func mapStr(raw any, key string) string {
	m, _ := raw.(map[string]any)
	if m == nil {
		return ""
	}
	return strVal(m[key])
}

func mapBool(raw any, key string) (bool, bool) {
	m, _ := raw.(map[string]any)
	if m == nil {
		return false, false
	}
	v, ok := m[key].(bool)
	return v, ok
}

func intVal(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	default:
		return 0
	}
}

func suffixAction(action string) string {
	if action == "" {
		return ""
	}
	return " " + action
}

func suffixInChannel(ch string) string {
	if ch == "" {
		return ""
	}
	return " in " + ch
}
