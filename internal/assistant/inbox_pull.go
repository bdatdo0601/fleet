package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	defaultGitHubNotificationsURL = "https://api.github.com/notifications"
	metaPrefixPullCursor          = "pull_cursor:"
)

type pullSourceCursor struct {
	ETag       string `json:"etag,omitempty"`
	LastSyncAt string `json:"last_sync_at,omitempty"`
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
		if !last.IsZero() && now.Sub(last) < interval {
			e.pullMu.Unlock()
			continue
		}
		e.pullLastRun[key] = now
		e.pullMu.Unlock()

		_ = e.pollSinglePullSource(ctx, ps, now)
	}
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
	for _, n := range items {
		if !n.Unread {
			continue
		}
		ev := normalizeGitHubNotification(n, ps.DefaultChannel)
		_, _, _ = e.deps.PublishEvent(ev)
	}
	if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
		cur.ETag = etag
	}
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
