package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	defaultGitHubNotificationsURL = "https://api.github.com/notifications"
	metaPrefixPullCursor          = "pull_cursor:"
)

type pullSourceCursor struct {
	ETag          string `json:"etag,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
	LastSyncAt    string `json:"last_sync_at,omitempty"`
	LastItemCount int    `json:"last_item_count,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

func (e *Engine) loadPullCursor(name string) pullSourceCursor {
	if e == nil || e.store == nil {
		return pullSourceCursor{}
	}
	raw, ok, err := e.store.GetMeta(metaPrefixPullCursor + strings.ToLower(name))
	if err != nil || !ok || raw == "" {
		return pullSourceCursor{}
	}
	var cur pullSourceCursor
	_ = json.Unmarshal([]byte(raw), &cur)
	return cur
}

func (e *Engine) savePullCursor(name string, cur pullSourceCursor) {
	if e == nil || e.store == nil {
		return
	}
	if b, err := json.Marshal(cur); err == nil {
		_ = e.store.SetMeta(metaPrefixPullCursor+strings.ToLower(name), string(b))
	}
}

func (e *Engine) runPullSources(ctx context.Context, cfg EventInboxConfig, now time.Time) {
	if e == nil || e.deps == nil || len(cfg.PullSources) == 0 {
		return
	}
	for _, ps := range cfg.PullSources {
		if ps.Enabled != nil && !*ps.Enabled {
			continue
		}
		interval := time.Duration(max(ps.IntervalMinutes, 1)) * time.Minute
		key := strings.ToLower(ps.Name)
		e.pullMu.Lock()
		last := e.pullLastRun[key]
		if last.IsZero() {
			if cur := e.loadPullCursor(ps.Name); cur.LastSyncAt != "" {
				if parsed, err := time.Parse(time.RFC3339, cur.LastSyncAt); err == nil {
					last = parsed
				}
			}
		}
		if !last.IsZero() && now.Sub(last) < interval {
			e.pullMu.Unlock()
			continue
		}
		e.pullLastRun[key] = now
		e.pullMu.Unlock()

		if err := e.pollSinglePullSource(ctx, ps, now); err != nil {
			e.recordPullFailure(ps.Name, ps.Kind, now, err)
		}
	}
}

func (e *Engine) recordPullFailure(name, kind string, now time.Time, err error) {
	if e == nil || err == nil {
		return
	}
	msg := truncateText(err.Error(), 240)
	e.log().Warn("pull source failed", "source", name, "kind", kind, "err", err)
	cur := e.loadPullCursor(name)
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	cur.LastError = msg
	e.savePullCursor(name, cur)
	e.setInboxState(func(st *InboxStatus) {
		st.LastError = truncateText(fmt.Sprintf("pull %s: %s", name, msg), 240)
	})
}

// PullSourceStatuses returns persisted cursor and last error/count status for enabled pull sources.
func (e *Engine) PullSourceStatuses(cfg EventInboxConfig) []PullSourceStatus {
	if len(cfg.PullSources) == 0 {
		return nil
	}
	out := make([]PullSourceStatus, 0, len(cfg.PullSources))
	for _, ps := range cfg.PullSources {
		if ps.Enabled != nil && !*ps.Enabled {
			continue
		}
		cur := e.loadPullCursor(ps.Name)
		out = append(out, PullSourceStatus{
			Name:            ps.Name,
			Kind:            ps.Kind,
			PluginName:      ps.PluginName,
			IntervalMinutes: max(ps.IntervalMinutes, 1),
			LastSyncAt:      cur.LastSyncAt,
			LastItemCount:   cur.LastItemCount,
			Cursor:          cur.Cursor,
			LastError:       cur.LastError,
		})
	}
	return out
}

// TriggerPullSource immediately executes a named pull source regardless of its interval timer.
func (e *Engine) TriggerPullSource(ctx context.Context, name string) (PullSourceStatus, error) {
	if e == nil || e.deps == nil {
		return PullSourceStatus{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" {
		return PullSourceStatus{}, newErr("pull source name is required", http.StatusBadRequest)
	}
	cfg := e.EffectiveInboxConfig()
	var target *PullSourceConfig
	for i := range cfg.PullSources {
		if strings.EqualFold(strings.TrimSpace(cfg.PullSources[i].Name), clean) {
			target = &cfg.PullSources[i]
			break
		}
	}
	if target == nil {
		return PullSourceStatus{}, newErr(fmt.Sprintf("pull source %q not found", name), http.StatusNotFound)
	}
	now := time.Now().UTC()
	e.pullMu.Lock()
	e.pullLastRun[clean] = now
	e.pullMu.Unlock()

	pollErr := e.pollSinglePullSource(ctx, *target, now)
	if pollErr != nil {
		e.recordPullFailure(target.Name, target.Kind, now, pollErr)
	}
	cur := e.loadPullCursor(target.Name)
	st := PullSourceStatus{
		Name:            target.Name,
		Kind:            target.Kind,
		PluginName:      target.PluginName,
		IntervalMinutes: max(target.IntervalMinutes, 1),
		LastSyncAt:      cur.LastSyncAt,
		LastItemCount:   cur.LastItemCount,
		Cursor:          cur.Cursor,
		LastError:       cur.LastError,
	}
	return st, pollErr
}

func (e *Engine) pollSinglePullSource(ctx context.Context, ps PullSourceConfig, now time.Time) error {
	var token string
	if ps.TokenOPRef != "" {
		val, err := e.readOPSecretCached(ctx, ps.TokenOPRef)
		if err != nil {
			e.setInboxState(func(st *InboxStatus) {
				st.LastError = truncateText(fmt.Sprintf("pull %s token: %v", ps.Name, err), 240)
			})
			return err
		}
		token = val
	}
	switch ps.Kind {
	case "github_notifications":
		return e.pollGitHubNotifications(ctx, ps, token, now)
	case "http_json":
		return e.pollHTTPJSON(ctx, ps, token, now)
	case "plugin_pull":
		return e.pollPluginPull(ctx, ps, token, now)
	case "rss":
		return e.pollRSS(ctx, ps, token, now)
	case "assistant":
		return e.pollAssistantPull(ps, now)
	default:
		return nil
	}
}

type ghNotification struct {
	ID         string `json:"id"`
	Unread     bool   `json:"unread"`
	Reason     string `json:"reason"`
	UpdatedAt  string `json:"updated_at"`
	Repository struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"repository"`
	Subject struct {
		Title string `json:"title"`
		Type  string `json:"type"`
		URL   string `json:"url"`
	} `json:"subject"`
}

func (e *Engine) pullHTTPClient() *http.Client {
	if e != nil && e.inboxHTTP != nil {
		return e.inboxHTTP
	}
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
		tr.DialContext = safeCredentialDialContext
	} else {
		tr = &http.Transport{DialContext: safeCredentialDialContext}
	}
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if req.URL.Scheme != "https" {
				return newErr("pull source redirect to non-https scheme blocked", http.StatusForbidden)
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
				return newErr("pull source cross-domain redirect blocked", http.StatusForbidden)
			}
			return nil
		},
	}
}

func (e *Engine) validatePullURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return newErr("invalid pull source URL", http.StatusBadRequest)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && e != nil && e.inboxHTTP != nil && isLoopbackURL(rawURL) {
		return nil
	}
	return newErr("pull source requires https:// URL", http.StatusForbidden)
}

func (e *Engine) pollGitHubNotifications(ctx context.Context, ps PullSourceConfig, token string, now time.Time) error {
	endpoint := cmp.Or(strings.TrimSpace(ps.URL), defaultGitHubNotificationsURL)
	if err := e.validatePullURL(endpoint); err != nil {
		return err
	}
	cur := e.loadPullCursor(ps.Name)
	pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "fleet-assistant")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cur.ETag != "" {
		req.Header.Set("If-None-Match", cur.ETag)
	}

	resp, err := e.pullHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		cur.LastSyncAt = now.UTC().Format(time.RFC3339)
		cur.LastError = ""
		e.savePullCursor(ps.Name, cur)
		return nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github notifications HTTP %d: %s", resp.StatusCode, truncateText(string(body), 200))
	}
	var items []ghNotification
	if err := json.Unmarshal(body, &items); err != nil {
		return err
	}
	published := 0
	for _, n := range items {
		if !n.Unread {
			continue
		}
		ev := normalizeGitHubNotification(n, ps.DefaultChannel)
		_, _, _ = e.deps.PublishEvent(ev)
		published++
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		cur.ETag = etag
	}
	cur.LastItemCount = published
	cur.LastError = ""
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	e.savePullCursor(ps.Name, cur)
	return nil
}

func (e *Engine) pollPluginPull(ctx context.Context, ps PullSourceConfig, token string, now time.Time) error {
	if !isLoopbackURL(ps.URL) {
		return newErr("plugin_pull requires a loopback URL", http.StatusForbidden)
	}
	cur := e.loadPullCursor(ps.Name)
	targetURL := ps.URL
	if cur.Cursor != "" {
		if u, err := url.Parse(ps.URL); err == nil {
			q := u.Query()
			q.Set("cursor", cur.Cursor)
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
	}
	pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cur.ETag != "" {
		req.Header.Set("If-None-Match", cur.ETag)
	}
	resp, err := e.pluginLoopbackHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		cur.LastSyncAt = now.UTC().Format(time.RFC3339)
		cur.LastError = ""
		e.savePullCursor(ps.Name, cur)
		return nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("plugin_pull %s HTTP %d: %s", ps.Name, resp.StatusCode, truncateText(string(body), 200))
	}

	items, nextCursor, err := decodePluginPullResponse(body)
	if err != nil {
		return err
	}
	fallbackSource := "pull:" + strings.ToLower(ps.Name)
	headers := map[string]string{"x-fleet-source": ps.Name}
	published := 0
	for _, raw := range items {
		ev, keep, nErr := normalizeGenericWebhook(raw, headers, ps.DefaultChannel)
		if nErr != nil || !keep {
			continue
		}
		var meta struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(raw, &meta)
		ev.Source = cmp.Or(strings.TrimSpace(meta.Source), fallbackSource)
		if cleanPlugin := strings.ToLower(strings.TrimSpace(ps.PluginName)); cleanPlugin != "" {
			if ev.Payload == nil {
				ev.Payload = make(map[string]any)
			}
			ev.Payload["pull_plugin"] = cleanPlugin
			ev.Payload["pull_source"] = ps.Name
		}
		_, _, _ = e.deps.PublishEvent(ev)
		published++
	}
	if nextCursor != "" {
		cur.Cursor = nextCursor
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		cur.ETag = etag
	}
	cur.LastItemCount = published
	cur.LastError = ""
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	e.savePullCursor(ps.Name, cur)
	return nil
}

func decodePluginPullResponse(body []byte) ([]json.RawMessage, string, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, "", nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
			return nil, "", err
		}
		return arr, "", nil
	}
	var env struct {
		Events []json.RawMessage `json:"events"`
		Items  []json.RawMessage `json:"items"`
		Cursor string            `json:"cursor"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil {
		if env.Events != nil {
			return env.Events, strings.TrimSpace(env.Cursor), nil
		}
		if env.Items != nil {
			return env.Items, strings.TrimSpace(env.Cursor), nil
		}
	}
	return []json.RawMessage{json.RawMessage(trimmed)}, "", nil
}

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)

type rssDocument struct {
	Channel struct {
		Title string `xml:"title"`
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			GUID        string `xml:"guid"`
			Description string `xml:"description"`
			PubDate     string `xml:"pubDate"`
			Author      string `xml:"author"`
		} `xml:"item"`
	} `xml:"channel"`
	Entries []struct {
		ID      string `xml:"id"`
		Title   string `xml:"title"`
		Updated string `xml:"updated"`
		Summary string `xml:"summary"`
		Content string `xml:"content"`
		Author  struct {
			Name string `xml:"name"`
		} `xml:"author"`
		Links []struct {
			Href string `xml:"href,attr"`
			Rel  string `xml:"rel,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

func (e *Engine) pollRSS(ctx context.Context, ps PullSourceConfig, token string, now time.Time) error {
	if err := e.validatePullURL(ps.URL); err != nil {
		return err
	}
	cur := e.loadPullCursor(ps.Name)
	pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, ps.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml")
	req.Header.Set("User-Agent", "fleet-assistant")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cur.ETag != "" {
		req.Header.Set("If-None-Match", cur.ETag)
	}
	resp, err := e.pullHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		cur.LastSyncAt = now.UTC().Format(time.RFC3339)
		e.savePullCursor(ps.Name, cur)
		return nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("rss %s HTTP %d: %s", ps.Name, resp.StatusCode, truncateText(string(body), 200))
	}

	var doc rssDocument
	if err := xml.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("decode rss %s: %w", ps.Name, err)
	}
	source := "pull:" + strings.ToLower(ps.Name)
	const maxItemsPerPoll = 25
	published := 0
	for _, it := range doc.Channel.Items {
		if published >= maxItemsPerPoll {
			break
		}
		ev, ok := buildRSSEvent(ps, source, it.GUID, it.Link, it.Title, it.Description, it.PubDate, it.Author)
		if !ok {
			continue
		}
		_, _, _ = e.deps.PublishEvent(ev)
		published++
	}
	for _, ent := range doc.Entries {
		if published >= maxItemsPerPoll {
			break
		}
		link := ""
		for _, l := range ent.Links {
			if l.Href != "" && (l.Rel == "" || l.Rel == "alternate") {
				link = l.Href
				break
			}
		}
		desc := cmp.Or(strings.TrimSpace(ent.Summary), strings.TrimSpace(ent.Content))
		ev, ok := buildRSSEvent(ps, source, ent.ID, link, ent.Title, desc, ent.Updated, ent.Author.Name)
		if !ok {
			continue
		}
		_, _, _ = e.deps.PublishEvent(ev)
		published++
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		cur.ETag = etag
	}
	cur.LastItemCount = published
	cur.LastError = ""
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	e.savePullCursor(ps.Name, cur)
	return nil
}

func buildRSSEvent(ps PullSourceConfig, source, guid, link, title, desc, pubDate, author string) (events.Event, bool) {
	cleanTitle := strings.TrimSpace(title)
	cleanLink := strings.TrimSpace(link)
	idKey := cmp.Or(strings.TrimSpace(guid), cleanLink, cleanTitle)
	if idKey == "" {
		return events.Event{}, false
	}
	cleanDesc := strings.TrimSpace(htmlTagRe.ReplaceAllString(desc, " "))
	cleanDesc = strings.Join(strings.Fields(cleanDesc), " ")
	return events.Event{
		Type:        "rss.item",
		Severity:    "info",
		Source:      source,
		Actor:       strings.TrimSpace(author),
		Subject:     "rss:" + strings.ToLower(ps.Name),
		ChannelHint: ps.DefaultChannel,
		DedupeKey:   fmt.Sprintf("rss:%s:%s", strings.ToLower(ps.Name), sha256Hex([]byte(idKey))[:24]),
		Title:       truncateText(cmp.Or(cleanTitle, cleanLink), 180),
		Summary:     truncateText(cleanDesc, 300),
		Payload: map[string]any{
			"url":          cleanLink,
			"feed_url":     ps.URL,
			"published_at": strings.TrimSpace(pubDate),
		},
	}, true
}

func (e *Engine) pollAssistantPull(ps PullSourceConfig, now time.Time) error {
	if e == nil || e.store == nil || strings.TrimSpace(ps.Prompt) == "" {
		return nil
	}
	chID := cmp.Or(strings.TrimSpace(ps.DefaultChannel), "general")
	if chID == "events" {
		chID = "general"
	}
	bucket := now.UTC().Unix() / int64(max(ps.IntervalMinutes, 1)*60)
	dedupe := fmt.Sprintf("pull_assistant:%s:%d", strings.ToLower(ps.Name), bucket)
	payload := map[string]any{
		"pull_source": ps.Name,
		"plugin":      ps.PluginName,
		"prompt":      ps.Prompt,
	}
	if _, ins, err := e.store.EnqueueInbox(chID, "timer", dedupe, payload, ""); err != nil {
		return err
	} else if ins {
		e.notify()
	}
	cur := e.loadPullCursor(ps.Name)
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	e.savePullCursor(ps.Name, cur)
	return nil
}

func normalizeGitHubNotification(n ghNotification, defaultChannel string) events.Event {
	reason := strings.ToLower(cmp.Or(strings.TrimSpace(n.Reason), "subscribed"))
	sev := "info"
	if reason == "review_requested" || reason == "mention" || reason == "assign" || reason == "ci_activity" {
		sev = "warn"
	}
	subj := githubNotificationSubject(n.Repository.FullName, n.Subject.URL)
	return events.Event{
		Type:        "github.notification." + reason,
		Severity:    sev,
		Source:      "github:pull",
		Subject:     subj,
		ChannelHint: defaultChannel,
		DedupeKey:   fmt.Sprintf("ghnotif:%s:%s", n.ID, n.UpdatedAt),
		Title:       fmt.Sprintf("GitHub %s (%s)", reason, cmp.Or(n.Repository.FullName, "repo")),
		Summary:     truncateText(n.Subject.Title, 280),
		Payload: map[string]any{
			"repo":         n.Repository.FullName,
			"repo_private": n.Repository.Private,
			"reason":       reason,
			"subject_type": n.Subject.Type,
			"url":          n.Subject.URL,
		},
	}
}

func githubNotificationSubject(repo, apiURL string) string {
	if repo == "" {
		return ""
	}
	parts := strings.Split(strings.TrimRight(apiURL, "/"), "/")
	if len(parts) >= 2 {
		kind := parts[len(parts)-2]
		last := parts[len(parts)-1]
		if (kind == "pulls" || kind == "issues") && last != "" {
			return fmt.Sprintf("github:%s#%s", repo, last)
		}
	}
	return "github:" + repo
}

func (e *Engine) pollHTTPJSON(ctx context.Context, ps PullSourceConfig, token string, now time.Time) error {
	if err := e.validatePullURL(ps.URL); err != nil {
		return err
	}
	cur := e.loadPullCursor(ps.Name)
	pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, ps.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cur.ETag != "" {
		req.Header.Set("If-None-Match", cur.ETag)
	}
	resp, err := e.pullHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		cur.LastSyncAt = now.UTC().Format(time.RFC3339)
		e.savePullCursor(ps.Name, cur)
		return nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if rErr != nil {
		return rErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("pull %s HTTP %d: %s", ps.Name, resp.StatusCode, truncateText(string(body), 200))
	}

	headers := map[string]string{"x-fleet-source": ps.Name}
	pullSource := "pull:" + strings.ToLower(ps.Name)
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
			return err
		}
		for _, raw := range arr {
			if ev, keep, nErr := normalizeGenericWebhook(raw, headers, ps.DefaultChannel); nErr == nil && keep {
				ev.Source = pullSource
				_, _, _ = e.deps.PublishEvent(ev)
			}
		}
	} else if ev, keep, nErr := normalizeGenericWebhook([]byte(trimmed), headers, ps.DefaultChannel); nErr == nil && keep {
		ev.Source = pullSource
		_, _, _ = e.deps.PublishEvent(ev)
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		cur.ETag = etag
	}
	cur.LastSyncAt = now.UTC().Format(time.RFC3339)
	e.savePullCursor(ps.Name, cur)
	return nil
}
