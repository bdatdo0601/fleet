package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	pluginWebhookBatchSize   = 100
	pluginWebhookTimeout     = 5 * time.Second
	pluginWebhookRetryTick   = 5 * time.Second
	pluginWebhookMaxBackoff  = 60 * time.Second
	pluginWebhookMaxAttempts = 3
	pluginStreamReplayLimit  = 5000
)

// StreamWebhookPayload is sent to a plugin's events.webhook when the plugin declares a filter stream.
type StreamWebhookPayload struct {
	Op         string                      `json:"op"` // "upsert" | "delete"
	Plugin     string                      `json:"plugin"`
	ItemID     string                      `json:"item_id,omitempty"`
	StreamItem *events.ProjectedStreamItem `json:"stream_item,omitempty"`
}

// PluginStreamReplaySummary summarizes a dry-run preview or live replay of a plugin's filter stream.
type PluginStreamReplaySummary struct {
	Evaluated int                          `json:"evaluated"`
	Projected int                          `json:"projected"`
	Upserted  int                          `json:"upserted"`
	Deleted   int                          `json:"deleted"`
	Items     []events.ProjectedStreamItem `json:"items"`
}

// PluginStreamPreviewSummary summarizes a non-mutating dry-run of a plugin's filter stream.
type PluginStreamPreviewSummary struct {
	Evaluated int                          `json:"evaluated"`
	Projected int                          `json:"projected"`
	Items     []events.ProjectedStreamItem `json:"items"`
}

type webhookRetryState struct {
	failedEventID int64
	failures      int
	nextRetryAt   time.Time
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
		streamCfg, _, _ := d.EffectivePluginStreamConfig(p)
		if len(p.Manifest.Events.Subscribes) == 0 && streamCfg == nil {
			continue
		}
		d.dispatchPlugin(ctx, p, streamCfg)
	}
}

// EffectivePluginStreamConfig resolves the persisted stream override in events.db or falls back to manifest defaults.
func (d *PluginWebhookDispatcher) EffectivePluginStreamConfig(p plugins.InstalledPlugin) (*events.PluginStreamConfig, bool, error) {
	name := strings.ToLower(strings.TrimSpace(p.Manifest.Name))
	if d != nil && d.bus != nil && name != "" {
		if override, ok, err := d.bus.GetPluginStreamConfig(name); err != nil {
			return nil, false, err
		} else if ok && override != nil {
			return override, true, nil
		}
	}
	if p.Manifest.Events != nil && p.Manifest.Events.Stream != nil {
		norm := events.NormalizePluginStreamConfig(*p.Manifest.Events.Stream)
		return &norm, false, nil
	}
	return nil, false, nil
}

func (d *PluginWebhookDispatcher) dispatchPlugin(ctx context.Context, p plugins.InstalledPlugin, streamCfg *events.PluginStreamConfig) {
	name := strings.ToLower(strings.TrimSpace(p.Manifest.Name))
	webhookURL := strings.TrimSpace(p.Manifest.Events.Webhook)
	if !isLoopbackWebhookURL(webhookURL) {
		return
	}
	now := d.nowFn()
	if st, ok := d.failState[name]; ok && now.Before(st.nextRetryAt) {
		return
	}

	var (
		compiledStream *events.CompiledPluginStream
		existingItems  []events.ProjectedStreamItem
	)
	if streamCfg != nil {
		var cErr error
		compiledStream, cErr = events.CompilePluginStream(*streamCfg)
		if cErr != nil {
			return
		}
		existingItems, _ = d.bus.ListPluginStreamItems(name)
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
			var handled bool
			handled, existingItems, err = d.dispatchSinglePluginEvent(ctx, name, webhookURL, p.Manifest.Events.Subscribes, compiledStream, existingItems, ev, now)
			if err != nil {
				if d.recordPluginFailure(name, ev, err, now) {
					cursor = ev.ID
					_ = d.bus.SetWebhookCursor(name, cursor)
					delete(d.failState, name)
					continue
				}
				return
			}
			if handled {
				delete(d.failState, name)
			}
			cursor = ev.ID
			_ = d.bus.SetWebhookCursor(name, cursor)
		}
		if len(batch) < pluginWebhookBatchSize {
			return
		}
	}
}

func (d *PluginWebhookDispatcher) dispatchSinglePluginEvent(
	ctx context.Context,
	pluginName string,
	webhookURL string,
	subscribes []string,
	compiledStream *events.CompiledPluginStream,
	existingItems []events.ProjectedStreamItem,
	ev events.Event,
	now time.Time,
) (bool, []events.ProjectedStreamItem, error) {
	if len(subscribes) > 0 && !matchesEventPatterns(ev.Type, subscribes) {
		return false, existingItems, nil
	}
	if compiledStream == nil {
		if IsSelfEchoForPlugin(pluginName, ev) {
			return false, existingItems, nil
		}
		return true, existingItems, d.postWebhook(ctx, pluginName, webhookURL, ev)
	}
	item, keep, matchedRule := compiledStream.Evaluate(ev, now)
	if !keep || matchedRule == nil {
		return false, existingItems, nil
	}
	merged, replaceID := compiledStream.CoalesceStreamItem(existingItems, item, *matchedRule, now)
	if replaceID != "" {
		if err := d.postStreamWebhook(ctx, webhookURL, ev.ID, ev.Type, StreamWebhookPayload{
			Op:     "delete",
			Plugin: pluginName,
			ItemID: replaceID,
		}); err != nil {
			return false, existingItems, err
		}
		_ = d.bus.DeletePluginStreamItem(pluginName, replaceID)
		existingItems = removeStreamItemByID(existingItems, replaceID)
	}
	if err := d.postStreamWebhook(ctx, webhookURL, ev.ID, ev.Type, StreamWebhookPayload{
		Op:         "upsert",
		Plugin:     pluginName,
		ItemID:     merged.ID,
		StreamItem: &merged,
	}); err != nil {
		return false, existingItems, err
	}
	_ = d.bus.UpsertPluginStreamItem(pluginName, merged)
	return true, upsertStreamItemSlice(existingItems, merged), nil
}

// PreviewPluginStream evaluates candidate stream configuration against stored events without dispatching webhooks.
func (d *PluginWebhookDispatcher) PreviewPluginStream(_ string, cfg events.PluginStreamConfig) (PluginStreamPreviewSummary, error) {
	if d == nil || d.bus == nil {
		return PluginStreamPreviewSummary{}, errors.New("event bus unavailable")
	}
	compiled, err := events.CompilePluginStream(cfg)
	if err != nil {
		return PluginStreamPreviewSummary{}, err
	}
	evts, err := d.listRecentEventsForStream()
	if err != nil {
		return PluginStreamPreviewSummary{}, err
	}
	items := compiled.ProjectBatch(evts, d.nowFn().UTC())
	return PluginStreamPreviewSummary{
		Evaluated: len(evts),
		Projected: len(items),
		Items:     items,
	}, nil
}

// ReplayPluginStream recomputes projected items from events.db and syncs upserts/deletes to the plugin webhook.
func (d *PluginWebhookDispatcher) ReplayPluginStream(ctx context.Context, pluginName string, cfgOverride *events.PluginStreamConfig) (PluginStreamReplaySummary, error) {
	if d == nil || d.bus == nil {
		return PluginStreamReplaySummary{}, errors.New("event bus unavailable")
	}
	d.dispatchMu.Lock()
	defer d.dispatchMu.Unlock()

	p, err := plugins.LoadOne(d.stateDir, pluginName)
	if err != nil {
		return PluginStreamReplaySummary{}, err
	}
	name := strings.ToLower(strings.TrimSpace(p.Manifest.Name))
	webhookURL := ""
	if p.Manifest.Events != nil {
		webhookURL = strings.TrimSpace(p.Manifest.Events.Webhook)
	}

	var cfg *events.PluginStreamConfig
	if cfgOverride != nil {
		norm := events.NormalizePluginStreamConfig(*cfgOverride)
		cfg = &norm
	} else {
		cfg, _, err = d.EffectivePluginStreamConfig(p)
		if err != nil {
			return PluginStreamReplaySummary{}, err
		}
	}

	evts, err := d.listRecentEventsForStream()
	if err != nil {
		return PluginStreamReplaySummary{}, err
	}
	var nextItems []events.ProjectedStreamItem
	if cfg != nil {
		compiled, cErr := events.CompilePluginStream(*cfg)
		if cErr != nil {
			return PluginStreamReplaySummary{}, cErr
		}
		nextItems = compiled.ProjectBatch(evts, d.nowFn().UTC())
	} else {
		nextItems = []events.ProjectedStreamItem{}
	}

	prevItems, err := d.bus.ListPluginStreamItems(name)
	if err != nil {
		return PluginStreamReplaySummary{}, err
	}
	return d.syncPluginStreamDiff(ctx, name, webhookURL, evts, prevItems, nextItems)
}

func (d *PluginWebhookDispatcher) syncPluginStreamDiff(
	ctx context.Context,
	name string,
	webhookURL string,
	evts []events.Event,
	prevItems []events.ProjectedStreamItem,
	nextItems []events.ProjectedStreamItem,
) (PluginStreamReplaySummary, error) {
	prevByID := make(map[string]events.ProjectedStreamItem, len(prevItems))
	for _, it := range prevItems {
		prevByID[it.ID] = it
	}
	nextByID := make(map[string]bool, len(nextItems))
	for _, it := range nextItems {
		nextByID[it.ID] = true
	}

	summary := PluginStreamReplaySummary{
		Evaluated: len(evts),
		Projected: len(nextItems),
		Items:     nextItems,
	}
	canPost := isLoopbackWebhookURL(webhookURL)
	for _, prev := range prevItems {
		if nextByID[prev.ID] {
			continue
		}
		if canPost {
			if err := d.postStreamWebhook(ctx, webhookURL, prev.FleetEventID, prev.RawType, StreamWebhookPayload{
				Op:     "delete",
				Plugin: name,
				ItemID: prev.ID,
			}); err != nil {
				return summary, err
			}
		}
		if err := d.bus.DeletePluginStreamItem(name, prev.ID); err != nil {
			return summary, err
		}
		summary.Deleted++
	}

	for _, next := range nextItems {
		prev, existed := prevByID[next.ID]
		if existed && streamItemsEqual(prev, next) {
			continue
		}
		if canPost {
			itemCopy := next
			if err := d.postStreamWebhook(ctx, webhookURL, next.FleetEventID, next.RawType, StreamWebhookPayload{
				Op:         "upsert",
				Plugin:     name,
				ItemID:     next.ID,
				StreamItem: &itemCopy,
			}); err != nil {
				return summary, err
			}
		}
		if err := d.bus.UpsertPluginStreamItem(name, next); err != nil {
			return summary, err
		}
		summary.Upserted++
	}
	return summary, nil
}

func (d *PluginWebhookDispatcher) listRecentEventsForStream() ([]events.Event, error) {
	return d.bus.ListRecent(pluginStreamReplayLimit)
}

func streamItemsEqual(a, b events.ProjectedStreamItem) bool {
	return a.Kind == b.Kind &&
		a.RawType == b.RawType &&
		a.DisplayLabel == b.DisplayLabel &&
		a.DisplaySource == b.DisplaySource &&
		a.Title == b.Title &&
		a.Summary == b.Summary &&
		a.URL == b.URL &&
		a.RuleID == b.RuleID &&
		a.Count == b.Count &&
		a.Timestamp == b.Timestamp &&
		slices.Equal(a.Bullets, b.Bullets) &&
		slices.Equal(a.Tags, b.Tags) &&
		slices.Equal(a.EventIDs, b.EventIDs)
}

func removeStreamItemByID(items []events.ProjectedStreamItem, id string) []events.ProjectedStreamItem {
	out := make([]events.ProjectedStreamItem, 0, len(items))
	for _, it := range items {
		if it.ID != id {
			out = append(out, it)
		}
	}
	return out
}

func upsertStreamItemSlice(items []events.ProjectedStreamItem, item events.ProjectedStreamItem) []events.ProjectedStreamItem {
	for i := range items {
		if items[i].ID == item.ID {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func (d *PluginWebhookDispatcher) recordPluginFailure(name string, ev events.Event, err error, now time.Time) (deadLettered bool) {
	st := d.failState[name]
	if st.failedEventID != ev.ID {
		st.failedEventID = ev.ID
		st.failures = 0
	}
	st.failures++
	if st.failures >= pluginWebhookMaxAttempts {
		rawJSON, _ := json.Marshal(ev)
		_, _ = d.bus.RecordDeadEvent(events.DeadEvent{
			Stage:          events.DeadEventStageConsumer,
			Consumer:       "plugin:" + name,
			RawEventID:     ev.ID,
			Source:         ev.Source,
			EventType:      ev.Type,
			RawPayloadJSON: string(rawJSON),
			ErrorCode:      events.DeadEventErrDeliveryFailed,
			ErrorMessage:   err.Error(),
			Attempts:       st.failures,
		})
		return true
	}
	shift := min(st.failures-1, 5)
	backoff := min((2*time.Second)<<shift, pluginWebhookMaxBackoff)
	st.nextRetryAt = now.Add(backoff)
	d.failState[name] = st
	return false
}

func (d *PluginWebhookDispatcher) postWebhook(ctx context.Context, pluginName, webhookURL string, ev events.Event) error {
	return d.postWebhookBody(ctx, pluginName, webhookURL, ev.ID, ev.Type, ev)
}

func (d *PluginWebhookDispatcher) postStreamWebhook(ctx context.Context, webhookURL string, eventID int64, evType string, payload StreamWebhookPayload) error {
	return d.postWebhookBody(ctx, payload.Plugin, webhookURL, eventID, cmp.Or(evType, "stream."+payload.Op), payload)
}

func (d *PluginWebhookDispatcher) postWebhookBody(ctx context.Context, pluginName, webhookURL string, eventID int64, evType string, payload any) error {
	body, err := json.Marshal(payload)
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
	req.Header.Set("X-Fleet-Event-ID", strconv.FormatInt(eventID, 10))
	req.Header.Set("X-Fleet-Event-Type", evType)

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
