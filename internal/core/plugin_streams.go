package core

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	pluginStreamMinBackoff  = time.Second
	pluginStreamMaxBackoff  = 30 * time.Second
	pluginStreamMaxLineSize = 2 << 20
)

// PluginStreamIngester subscribes to installed plugins' loopback SSE event streams,
// enforces manifest emits_prefix & capabilities, persists cursors, and feeds Fleet's Event Bus.
type PluginStreamIngester struct {
	fleet      *Fleet
	httpClient *http.Client

	lifecycleMu sync.Mutex
	mu          sync.Mutex
	started     bool
	parentCtx   context.Context
	runCancel   context.CancelFunc
	workersWg   sync.WaitGroup
}

// NewPluginStreamIngester constructs a loopback SSE event stream ingester for installed plugins.
func NewPluginStreamIngester(fleet *Fleet) *PluginStreamIngester {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &PluginStreamIngester{
		fleet: fleet,
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("redirects are disallowed for plugin streams")
			},
		},
	}
}

// Start begins supervising SSE streams for all installed plugins declaring events.stream_sources.
func (s *PluginStreamIngester) Start(parent context.Context) {
	if s == nil || s.fleet == nil {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.parentCtx = parent
	s.startWorkersLocked(parent)
	s.mu.Unlock()
}

// Stop cancels all active stream subscriptions and waits for goroutines to exit.
func (s *PluginStreamIngester) Stop() {
	if s == nil {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.started = false
	cancel := s.runCancel
	s.runCancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.workersWg.Wait()
}

// Reload reconciles stream workers against currently installed plugin manifests.
func (s *PluginStreamIngester) Reload() {
	if s == nil || s.fleet == nil {
		return
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	cancel := s.runCancel
	s.runCancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.workersWg.Wait()

	s.mu.Lock()
	if s.started {
		s.startWorkersLocked(s.parentCtx)
	}
	s.mu.Unlock()
}

func (s *PluginStreamIngester) startWorkersLocked(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	s.runCancel = cancel

	installed, err := plugins.LoadAll(s.fleet.Root)
	if err != nil || len(installed) == 0 {
		return
	}
	for _, inst := range installed {
		if inst.Manifest.Events == nil || len(inst.Manifest.Events.StreamSources) == 0 {
			continue
		}
		for _, src := range inst.Manifest.Events.StreamSources {
			if src.Enabled != nil && !*src.Enabled {
				continue
			}
			if !plugins.SupportsCurrentOS(src.OS) {
				continue
			}
			if !isLoopbackWebhookURL(src.URL) {
				continue
			}
			instCopy := inst
			srcCopy := src
			s.workersWg.Go(func() {
				s.runStreamWorker(ctx, instCopy, srcCopy)
			})
		}
	}
}

func (s *PluginStreamIngester) runStreamWorker(ctx context.Context, inst plugins.InstalledPlugin, src plugins.PluginStreamSourceConfig) {
	backoff := pluginStreamMinBackoff
	for ctx.Err() == nil {
		received, err := s.consumeStreamOnce(ctx, inst, src)
		if ctx.Err() != nil {
			return
		}
		if received || err == nil {
			backoff = pluginStreamMinBackoff
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if !received {
			backoff = min(backoff*2, pluginStreamMaxBackoff)
		}
	}
}

func (s *PluginStreamIngester) consumeStreamOnce(ctx context.Context, inst plugins.InstalledPlugin, src plugins.PluginStreamSourceConfig) (bool, error) {
	cursor := ""
	if s.fleet.Events != nil {
		if c, ok, err := s.fleet.Events.GetPluginStreamCursor(inst.Manifest.Name, src.Name); err == nil && ok {
			cursor = c
		}
	}

	targetURL := src.URL
	if cursor != "" {
		if u, err := url.Parse(src.URL); err == nil {
			q := u.Query()
			q.Set("cursor", cursor)
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Fleet-Plugin", inst.Manifest.Name)
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, errors.New("plugin stream returned non-2xx status")
	}

	return s.readSSEStream(ctx, resp.Body, inst, src)
}

func (s *PluginStreamIngester) readSSEStream(
	ctx context.Context,
	body io.Reader,
	inst plugins.InstalledPlugin,
	src plugins.PluginStreamSourceConfig,
) (bool, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), pluginStreamMaxLineSize)

	var (
		frameID   string
		frameEv   string
		dataLines []string
		gotAny    bool
	)
	flushFrame := func() {
		if len(dataLines) == 0 {
			frameID = ""
			frameEv = ""
			return
		}
		rawData := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = nil
		curID := strings.TrimSpace(frameID)
		curEv := strings.TrimSpace(frameEv)
		frameID = ""
		frameEv = ""
		if rawData == "" {
			return
		}
		gotAny = true
		s.handleStreamPayload(ctx, inst, src, curEv, rawData)
		if curID != "" && s.fleet.Events != nil {
			_ = s.fleet.Events.SetPluginStreamCursor(inst.Manifest.Name, src.Name, curID)
		}
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return gotAny, ctx.Err()
		}
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			flushFrame()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon {
			val = strings.TrimPrefix(val, " ")
		}
		switch field {
		case "id":
			frameID = val
		case "event":
			frameEv = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}
	if len(dataLines) > 0 && scanner.Err() == nil {
		flushFrame()
	}
	return gotAny, scanner.Err()
}

func (s *PluginStreamIngester) handleStreamPayload(
	ctx context.Context,
	inst plugins.InstalledPlugin,
	src plugins.PluginStreamSourceConfig,
	frameEvent string,
	rawJSON string,
) {
	var ev events.Event
	if err := json.Unmarshal([]byte(rawJSON), &ev); err != nil {
		if s.fleet.Events != nil {
			_, _ = s.fleet.Events.RecordDeadEvent(events.DeadEvent{
				Stage:          events.DeadEventStageIngestion,
				Consumer:       "plugin_stream:" + inst.Manifest.Name + ":" + src.Name,
				Source:         "plugin:" + inst.Manifest.Name,
				EventType:      strings.TrimSpace(frameEvent),
				RawPayloadJSON: rawJSON,
				ErrorCode:      events.DeadEventErrNormalizer,
				ErrorMessage:   err.Error(),
				Attempts:       1,
			})
		}
		return
	}
	ev.Type = cmp.Or(strings.TrimSpace(ev.Type), strings.TrimSpace(frameEvent))
	if ev.Type == "" {
		return
	}

	switch strings.ToLower(ev.Type) {
	case pluginActionSpawn:
		if !inst.Manifest.HasCapability(plugins.CapabilitySpawn) {
			return
		}
		s.fleet.handlePluginSpawnAction(ctx, inst, ev)
		return
	case pluginActionTrackedPaths:
		if !inst.Manifest.HasCapability(plugins.CapabilityTrackedPaths) {
			return
		}
		s.fleet.handlePluginTrackedPathsAction(inst, ev)
		return
	}

	if inst.Manifest.Events != nil && strings.TrimSpace(inst.Manifest.Events.EmitsPrefix) != "" {
		prefix := strings.ToLower(strings.TrimSpace(inst.Manifest.Events.EmitsPrefix))
		if !strings.HasPrefix(strings.ToLower(ev.Type), prefix) {
			return
		}
	}
	if s.fleet.Events == nil {
		return
	}

	ev.Severity = events.NormalizeSeverity(ev.Severity)
	ev.ChannelHint = cmp.Or(strings.TrimSpace(ev.ChannelHint), strings.TrimSpace(src.DefaultChannel))
	ev.Source = cmp.Or(strings.TrimSpace(ev.Source), "plugin:"+inst.Manifest.Name+":"+src.Name)
	ev.Actor = cmp.Or(strings.TrimSpace(ev.Actor), "plugin:"+inst.Manifest.Name)
	ev.Title = cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Summary), ev.Type)
	if ev.Payload == nil {
		ev.Payload = make(map[string]any)
	} else {
		ev.Payload = maps.Clone(ev.Payload)
	}
	if !inst.Manifest.HasCapability(plugins.CapabilityConversation) {
		delete(ev.Payload, "conversation")
	}
	ev.Payload["origin_plugin"] = inst.Manifest.Name
	ev.Payload["stream_source"] = src.Name

	if _, _, err := s.fleet.Events.Publish(ev); err != nil {
		_, _ = s.fleet.Events.RecordDeadEvent(events.DeadEvent{
			Stage:          events.DeadEventStageIngestion,
			Consumer:       "plugin_stream:" + inst.Manifest.Name + ":" + src.Name,
			Source:         ev.Source,
			EventType:      ev.Type,
			RawPayloadJSON: rawJSON,
			ErrorCode:      events.DeadEventErrSchemaInvalid,
			ErrorMessage:   err.Error(),
			Attempts:       1,
		})
	}
}
