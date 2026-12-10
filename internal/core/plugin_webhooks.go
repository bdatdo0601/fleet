package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	pluginWebhookBatchSize  = 100
	pluginWebhookTimeout    = 5 * time.Second
	pluginWebhookRetryTick  = 5 * time.Second
	pluginWebhookMaxBackoff = 60 * time.Second
)

type webhookRetryState struct {
	failures    int
	nextRetryAt time.Time
}

// PluginWebhookDispatcher delivers subscribed events.db rows to installed plugin webhook endpoints
// with persisted per-plugin cursors and self-echo loop prevention.
type PluginWebhookDispatcher struct {
	bus        *events.Bus
	stateDir   string
	httpClient *http.Client
	nowFn      func() time.Time

	mu         sync.Mutex
	started    bool
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	dispatchMu sync.Mutex
	failState  map[string]webhookRetryState
}

// NewPluginWebhookDispatcher constructs a cursor-backed plugin webhook dispatcher.
func NewPluginWebhookDispatcher(bus *events.Bus, stateDir string, httpClient *http.Client) *PluginWebhookDispatcher {
	if httpClient == nil {
		httpClient = newLoopbackWebhookClient()
	}
	return &PluginWebhookDispatcher{
		bus:        bus,
		stateDir:   stateDir,
		httpClient: httpClient,
		nowFn:      time.Now,
		failState:  make(map[string]webhookRetryState),
	}
}

func newLoopbackWebhookClient() *http.Client {
	return &http.Client{
		Timeout: pluginWebhookTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("redirects are disallowed for plugin webhooks")
		},
	}
}

// Start launches the background subscription and retry loop for plugin webhooks.
func (d *PluginWebhookDispatcher) Start(parent context.Context) {
	if d == nil || d.bus == nil {
		return
	}
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.started = true
	d.wg.Add(1)
	d.mu.Unlock()

	go d.run(ctx)
}

// Stop stops the background webhook dispatcher and waits for it to exit.
func (d *PluginWebhookDispatcher) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return
	}
	cancel := d.cancel
	d.cancel = nil
	d.started = false
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	d.wg.Wait()
}

func (d *PluginWebhookDispatcher) run(ctx context.Context) {
	defer d.wg.Done()
	sub := d.bus.Subscribe()
	defer d.bus.Unsubscribe(sub)

	d.DispatchPending(ctx)

	ticker := time.NewTicker(pluginWebhookRetryTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-sub:
			if !ok {
				return
			}
			// Drain coalesced burst notifications before running a cursor sweep.
			for len(sub) > 0 {
				select {
				case _, stillOpen := <-sub:
					if !stillOpen {
						return
					}
				default:
				}
			}
			d.DispatchPending(ctx)
		case <-ticker.C:
			d.DispatchPending(ctx)
		}
	}
}

// DispatchPending catches up all installed plugins with declared events.webhook endpoints.
func (d *PluginWebhookDispatcher) DispatchPending(ctx context.Context) {
	if d == nil || d.bus == nil || ctx.Err() != nil {
		return
	}
	d.dispatchMu.Lock()
	defer d.dispatchMu.Unlock()

	installed, err := plugins.LoadAll(d.stateDir)
	if err != nil || len(installed) == 0 {
		return
	}
	for _, p := range installed {
		if ctx.Err() != nil {
			return
		}
		if p.Manifest.Events == nil || strings.TrimSpace(p.Manifest.Events.Webhook) == "" {
			continue
		}
		if len(p.Manifest.Events.Subscribes) == 0 {
			continue
		}
		d.dispatchPlugin(ctx, p)
	}
}

func (d *PluginWebhookDispatcher) dispatchPlugin(ctx context.Context, p plugins.InstalledPlugin) {
	name := strings.ToLower(strings.TrimSpace(p.Manifest.Name))
	webhookURL := strings.TrimSpace(p.Manifest.Events.Webhook)
	if !isLoopbackWebhookURL(webhookURL) {
		return
	}
	now := d.nowFn()
	if st, ok := d.failState[name]; ok && now.Before(st.nextRetryAt) {
		return
	}

	cursor, _, err := d.bus.GetWebhookCursor(name)
	if err != nil {
		return
	}

	for {
		if ctx.Err() != nil {
			return
		}
		batch, listErr := d.bus.List(events.Filter{
			SinceID:  cursor,
			OrderAsc: true,
			Limit:    pluginWebhookBatchSize,
		})
		if listErr != nil || len(batch) == 0 {
			return
		}
		for _, ev := range batch {
			if ctx.Err() != nil {
				return
			}
			if !matchesEventPatterns(ev.Type, p.Manifest.Events.Subscribes) || IsSelfEchoForPlugin(name, ev) {
				cursor = ev.ID
				_ = d.bus.SetWebhookCursor(name, cursor)
				continue
			}
			if err := d.postWebhook(ctx, name, webhookURL, ev); err != nil {
				d.recordPluginFailure(name, now)
				return
			}
			delete(d.failState, name)
			cursor = ev.ID
			_ = d.bus.SetWebhookCursor(name, cursor)
		}
		if len(batch) < pluginWebhookBatchSize {
			return
		}
	}
}

func (d *PluginWebhookDispatcher) recordPluginFailure(name string, now time.Time) {
	st := d.failState[name]
	st.failures++
	shift := min(st.failures-1, 5)
	backoff := min((2*time.Second)<<shift, pluginWebhookMaxBackoff)
	st.nextRetryAt = now.Add(backoff)
	d.failState[name] = st
}

func (d *PluginWebhookDispatcher) postWebhook(ctx context.Context, pluginName, webhookURL string, ev events.Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, pluginWebhookTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Fleet-Plugin", pluginName)
	req.Header.Set("X-Fleet-Event-ID", strconv.FormatInt(ev.ID, 10))
	req.Header.Set("X-Fleet-Event-Type", ev.Type)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("plugin %s webhook HTTP %d", pluginName, resp.StatusCode)
	}
	return nil
}

// IsSelfEchoForPlugin reports whether ev originated from pluginName so webhook dispatch skips self-echoes.
func IsSelfEchoForPlugin(pluginName string, ev events.Event) bool {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return false
	}
	src := strings.ToLower(strings.TrimSpace(ev.Source))
	if src == clean || strings.HasPrefix(src, clean+":") ||
		src == "plugin:"+clean || strings.HasPrefix(src, "plugin:"+clean+":") ||
		src == "plugin_webhook:"+clean || strings.HasPrefix(src, "plugin_webhook:"+clean+":") {
		return true
	}
	if actor := strings.ToLower(strings.TrimSpace(ev.Actor)); actor == "plugin:"+clean {
		return true
	}
	if ev.Payload != nil {
		if raw, ok := ev.Payload["origin_plugin"].(string); ok && strings.EqualFold(strings.TrimSpace(raw), clean) {
			return true
		}
	}
	return false
}

func matchesEventPatterns(evType string, patterns []string) bool {
	normType := strings.ToLower(strings.TrimSpace(evType))
	if normType == "" {
		return false
	}
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if pat == "*" {
			return true
		}
		if prefix, hasStar := strings.CutSuffix(pat, "*"); hasStar {
			if strings.HasPrefix(normType, prefix) {
				return true
			}
			continue
		}
		if normType == pat {
			return true
		}
	}
	return false
}

func isLoopbackWebhookURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}
