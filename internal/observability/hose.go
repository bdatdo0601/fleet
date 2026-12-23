// Package observability implements Fleet's core non-blocking telemetry hose and 1-day debug spool.
package observability

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
)

const (
	defaultPluginUpstream = "http://127.0.0.1:18429"
	observabilityPlugName = "observability"
	hoseChannelCap        = 2048
	hoseBatchSize         = 128
	defaultFlushInterval  = 2 * time.Second
	manifestCacheTTL      = 5 * time.Second
	spoolRetention        = 24 * time.Hour
	maxSpoolBytesPerDay   = 16 << 20
	spoolFilePrefix       = "hose-"
	spoolFileExt          = ".jsonl"
)

// HTTPMetricEvent captures one completed HTTP request's traffic metadata and byte counts.
type HTTPMetricEvent struct {
	Service      string
	Subdomain    string
	Method       string
	StatusCode   int
	Duration     time.Duration
	IngressBytes int64
	EgressBytes  int64
}

// PluginStoreOpEvent captures one Plugin Store mutation for metrics and structured audit logs.
type PluginStoreOpEvent struct {
	Plugin     string
	Collection string
	RecordID   string
	Action     string // "upserted" | "deleted"
	Changed    bool
	Duration   time.Duration
	Err        string
}

// LogEntry represents one structured log event shaped for VictoriaLogs JSON line ingestion.
type LogEntry struct {
	Time             string  `json:"_time"`
	Msg              string  `json:"_msg"`
	Service          string  `json:"service"`
	Source           string  `json:"source,omitempty"`
	Plugin           string  `json:"plugin,omitempty"`
	Level            string  `json:"level,omitempty"`
	Lane             string  `json:"lane,omitempty"`
	Module           string  `json:"module,omitempty"`
	Stream           string  `json:"stream,omitempty"`
	CallKind         string  `json:"call_kind,omitempty"`
	Provider         string  `json:"provider,omitempty"`
	UpstreamProvider string  `json:"upstream_provider,omitempty"`
	Model            string  `json:"model,omitempty"`
	Status           string  `json:"status,omitempty"`
	HTTPStatus       int     `json:"http_status,omitempty"`
	DurationMS       int64   `json:"duration_ms,omitempty"`
	TTFTMS           int64   `json:"ttft_ms,omitempty"`
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CachedTokens     int     `json:"cached_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	ReasoningTokens  int     `json:"reasoning_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	IsLocal          bool    `json:"is_local,omitempty"`
	IsFallback       bool    `json:"is_fallback,omitempty"`
	ChannelID        string  `json:"channel_id,omitempty"`
	TopicID          string  `json:"topic_id,omitempty"`
	RoundNum         int     `json:"round_num,omitempty"`
	FinishReason     string  `json:"finish_reason,omitempty"`
	ErrorText        string  `json:"error_text,omitempty"`
}

// SpoolStatus summarizes the fallback 1-day debug spool directory for a state directory.
type SpoolStatus struct {
	Dir       string `json:"spool_dir"`
	Path      string `json:"spool_path"`
	SizeBytes int64  `json:"spool_bytes"`
	FileCount int    `json:"spool_files"`
}

// HoseOpts configures a Hose instance and exposes test hooks.
type HoseOpts struct {
	StateDir      string
	Disabled      bool
	HTTPClient    *http.Client
	FlushInterval time.Duration
	MaxSpoolBytes int64
	NowFn         func() time.Time
}

type spoolRecord struct {
	TS      string `json:"ts"`
	Kind    string `json:"kind"`
	Payload string `json:"payload"`
}

type partialManifest struct {
	Service *struct {
		Upstream string `json:"upstream"`
	} `json:"service"`
}

// Hose buffers metrics and structured logs asynchronously, forwarding to the observability
// plugin when installed or writing a 1-day capped debug spool otherwise.
type Hose struct {
	noop          bool
	stateDir      string
	httpClient    *http.Client
	flushInterval time.Duration
	maxSpoolBytes int64
	nowFn         func() time.Time

	metricsCh chan string
	logsCh    chan string
	flushCh   chan chan struct{}
	stopOnce  sync.Once
	doneCh    chan struct{}
	wg        sync.WaitGroup

	manifestMu        sync.Mutex
	manifestCheckedAt time.Time
	pluginUpstream    string

	identityMu        sync.Mutex
	identityCheckedAt time.Time
	identityPriv      ed25519.PrivateKey

	deliveryMu          sync.Mutex
	closing             bool
	lastPushOK          bool
	lastPushAt          time.Time
	lastPushStatus      int
	lastPushError       string
	consecutiveFailures int
	replaying           bool
	replayedRecords     int64
	lastReplayAttempt   time.Time

	counterMu      sync.Mutex
	infCalls       map[string]int64
	infCostUSD     map[string]float64
	infTokens      map[string]int64
	infErrors      map[string]int64
	infDurBuckets  map[string][]int64
	infDurSum      map[string]int64
	infDurCount    map[string]int64
	infTTFTBuckets map[string][]int64
	infTTFTSum     map[string]int64
	infTTFTCount   map[string]int64
	httpReqs       map[string]int64
	httpDurSec     map[string]float64
	httpIngress    map[string]int64
	httpEgress     map[string]int64
	storeOps       map[string]int64
	storeDurSec    map[string]float64
	lastCounterTS  map[string]int64
}

type httpPostResult struct {
	ok         bool
	statusCode int
	errText    string
}

type httpPostReq struct {
	client        *http.Client
	endpoint      string
	contentType   string
	identityToken string
	body          string
	resultCh      chan httpPostResult
}

var (
	defaultHoseMu sync.Mutex
	defaultHoses  = map[string]*Hose{}
	noopHose      = &Hose{noop: true}
	httpPostCh    = make(chan httpPostReq, 256)
)

func init() {
	go func() {
		for item := range httpPostCh {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, item.endpoint, bytes.NewBufferString(item.body))
			res := httpPostResult{}
			if err != nil {
				res.errText = err.Error()
			} else {
				req.Header.Set("Content-Type", item.contentType)
				if item.identityToken != "" {
					req.Header.Set(auth.HeaderIdentity, item.identityToken)
				}
				resp, dErr := item.client.Do(req)
				if dErr != nil {
					res.errText = dErr.Error()
				} else {
					res.statusCode = resp.StatusCode
					res.ok = resp.StatusCode >= 200 && resp.StatusCode < 300
					if !res.ok {
						snippet := readHTTPErrorSnippet(resp.Body)
						if snippet != "" {
							res.errText = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, snippet)
						} else {
							res.errText = fmt.Sprintf("HTTP %d", resp.StatusCode)
						}
					}
					_ = resp.Body.Close()
				}
			}
			cancel()
			item.resultCh <- res
		}
	}()
}

// DefaultHose returns a cached telemetry hose for stateDir, or a no-op hose if disabled or empty.
func DefaultHose(stateDir string) *Hose {
	clean := strings.TrimSpace(stateDir)
	if clean == "" || os.Getenv("FLEET_OBSERVABILITY_DISABLED") == "1" {
		return noopHose
	}
	clean = filepath.Clean(clean)

	defaultHoseMu.Lock()
	defer defaultHoseMu.Unlock()
	if h, ok := defaultHoses[clean]; ok {
		return h
	}
	h := NewHose(HoseOpts{StateDir: clean})
	defaultHoses[clean] = h
	return h
}

// StateDirFromDBPath derives the Fleet state directory from a SQLite file path,
// returning "" for empty or in-memory/URI databases so tests stay isolated.
func StateDirFromDBPath(dbPath string) string {
	clean := strings.TrimSpace(dbPath)
	if clean == "" || clean == ":memory:" || strings.HasPrefix(clean, "file:") {
		return ""
	}
	return filepath.Dir(filepath.Clean(clean))
}

// NewHose starts a buffered telemetry hose for opts.StateDir.
func NewHose(opts HoseOpts) *Hose {
	clean := strings.TrimSpace(opts.StateDir)
	if opts.Disabled || clean == "" {
		return &Hose{noop: true}
	}
	flushEvery := opts.FlushInterval
	if flushEvery <= 0 {
		flushEvery = defaultFlushInterval
	}
	maxSpool := opts.MaxSpoolBytes
	if maxSpool <= 0 {
		maxSpool = maxSpoolBytesPerDay
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	h := &Hose{
		stateDir:       filepath.Clean(clean),
		httpClient:     client,
		flushInterval:  flushEvery,
		maxSpoolBytes:  maxSpool,
		nowFn:          nowFn,
		metricsCh:      make(chan string, hoseChannelCap),
		logsCh:         make(chan string, hoseChannelCap),
		flushCh:        make(chan chan struct{}, 16),
		doneCh:         make(chan struct{}),
		infCalls:       map[string]int64{},
		infCostUSD:     map[string]float64{},
		infTokens:      map[string]int64{},
		infErrors:      map[string]int64{},
		infDurBuckets:  map[string][]int64{},
		infDurSum:      map[string]int64{},
		infDurCount:    map[string]int64{},
		infTTFTBuckets: map[string][]int64{},
		infTTFTSum:     map[string]int64{},
		infTTFTCount:   map[string]int64{},
		httpReqs:       map[string]int64{},
		httpDurSec:     map[string]float64{},
		httpIngress:    map[string]int64{},
		httpEgress:     map[string]int64{},
		storeOps:       map[string]int64{},
		storeDurSec:    map[string]float64{},
		lastCounterTS:  map[string]int64{},
	}
	h.wg.Go(h.runLoop)
	return h
}

// PushMetricLine enqueues Prometheus exposition line(s) without blocking callers.
func (h *Hose) PushMetricLine(line string) {
	if h == nil || h.noop || strings.TrimSpace(line) == "" {
		return
	}
	select {
	case <-h.doneCh:
		return
	default:
	}
	select {
	case h.metricsCh <- line:
	default:
	}
}

// PushLogLine enqueues one JSON log line without blocking callers.
func (h *Hose) PushLogLine(line string) {
	if h == nil || h.noop || strings.TrimSpace(line) == "" {
		return
	}
	select {
	case <-h.doneCh:
		return
	default:
	}
	select {
	case h.logsCh <- line:
	default:
	}
}

// Flush drains currently queued metrics and logs before returning or ctx cancellation.
func (h *Hose) Flush(ctx context.Context) error {
	if h == nil || h.noop {
		return nil
	}
	ack := make(chan struct{})
	select {
	case <-h.doneCh:
		return nil
	case h.flushCh <- ack:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ack:
		return nil
	case <-h.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close flushes buffered telemetry items, stops background workers, and waits for them to exit.
func (h *Hose) Close() {
	if h == nil || h.noop {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = h.Flush(ctx)
	h.deliveryMu.Lock()
	h.closing = true
	h.deliveryMu.Unlock()
	h.stopOnce.Do(func() {
		close(h.doneCh)
	})
	h.wg.Wait()
	defaultHoseMu.Lock()
	if defaultHoses[h.stateDir] == h {
		delete(defaultHoses, h.stateDir)
	}
	defaultHoseMu.Unlock()
}

func (h *Hose) runLoop() {
	ticker := time.NewTicker(h.flushInterval)
	defer ticker.Stop()

	metricsBuf := make([]string, 0, hoseBatchSize)
	logsBuf := make([]string, 0, hoseBatchSize)

	flushAll := func() {
		if len(metricsBuf) > 0 {
			h.shipBatch("metric", metricsBuf)
			metricsBuf = metricsBuf[:0]
		}
		if len(logsBuf) > 0 {
			h.shipBatch("log", logsBuf)
			logsBuf = logsBuf[:0]
		}
	}

	drainQueues := func() {
		for {
			select {
			case m := <-h.metricsCh:
				metricsBuf = append(metricsBuf, m)
				if len(metricsBuf) >= hoseBatchSize {
					flushAll()
				}
			case l := <-h.logsCh:
				logsBuf = append(logsBuf, l)
				if len(logsBuf) >= hoseBatchSize {
					flushAll()
				}
			default:
				flushAll()
				return
			}
		}
	}

	for {
		select {
		case m := <-h.metricsCh:
			metricsBuf = append(metricsBuf, m)
			if len(metricsBuf) >= hoseBatchSize {
				flushAll()
			}
		case l := <-h.logsCh:
			logsBuf = append(logsBuf, l)
			if len(logsBuf) >= hoseBatchSize {
				flushAll()
			}
		case <-ticker.C:
			flushAll()
		case ack := <-h.flushCh:
			drainQueues()
			close(ack)
		case <-h.doneCh:
			drainQueues()
			return
		}
	}
}

func (h *Hose) resolvePluginUpstream() string {
	now := h.nowFn()
	h.manifestMu.Lock()
	if now.Sub(h.manifestCheckedAt) < manifestCacheTTL {
		up := h.pluginUpstream
		h.manifestMu.Unlock()
		return up
	}
	h.manifestMu.Unlock()

	manifestPath := filepath.Join(h.stateDir, "plugins", observabilityPlugName, "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	up := ""
	if err == nil {
		up = defaultPluginUpstream
		var pm partialManifest
		if uErr := json.Unmarshal(raw, &pm); uErr == nil && pm.Service != nil {
			if candidate := strings.TrimSpace(pm.Service.Upstream); candidate != "" {
				up = strings.TrimRight(candidate, "/")
			}
		}
	}

	h.manifestMu.Lock()
	h.manifestCheckedAt = now
	h.pluginUpstream = up
	h.manifestMu.Unlock()
	return up
}

func (h *Hose) shipBatch(kind string, items []string) {
	if len(items) == 0 {
		return
	}
	if upstream := h.resolvePluginUpstream(); upstream != "" {
		if h.postToPlugin(upstream, kind, items) {
			return
		}
	}
	h.writeToSpool(kind, items)
}

func (h *Hose) serviceIdentityToken() string {
	if h == nil || strings.TrimSpace(h.stateDir) == "" {
		return ""
	}
	now := h.nowFn()
	h.identityMu.Lock()
	priv := h.identityPriv
	fresh := now.Sub(h.identityCheckedAt) < manifestCacheTTL
	h.identityMu.Unlock()

	if !fresh {
		loaded, _, err := auth.LoadIdentityKey(h.stateDir)
		if err != nil {
			loaded = nil
		}
		h.identityMu.Lock()
		h.identityCheckedAt = now
		h.identityPriv = loaded
		priv = loaded
		h.identityMu.Unlock()
	}
	if len(priv) == 0 {
		return ""
	}
	tok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "machine",
		Sub:       "fleet-hose",
		Device: auth.DeviceClaims{
			Name:  "lighthouse",
			Group: "lighthouse",
		},
	}, now)
	if err != nil {
		return ""
	}
	return tok
}

func (h *Hose) postToPlugin(upstream, kind string, items []string) bool {
	ok := h.postToPluginRaw(upstream, kind, items)
	if ok {
		h.maybeTriggerAutoReplay(upstream)
	}
	return ok
}

func (h *Hose) postToPluginRaw(upstream, kind string, items []string) bool {
	endpoint := upstream + "/api/v1/import/prometheus"
	contentType := "text/plain; charset=utf-8"
	if kind == "log" {
		endpoint = upstream + "/insert/jsonline"
		contentType = "application/x-ndjson"
	}
	resCh := make(chan httpPostResult, 1)
	httpPostCh <- httpPostReq{
		client:        h.httpClient,
		endpoint:      endpoint,
		contentType:   contentType,
		identityToken: h.serviceIdentityToken(),
		body:          strings.Join(items, "\n") + "\n",
		resultCh:      resCh,
	}
	res := <-resCh
	h.recordPushResult(res)
	return res.ok
}

func (h *Hose) writeToSpool(kind string, items []string) {
	spoolDir := filepath.Join(h.stateDir, "telemetry")
	if err := os.MkdirAll(spoolDir, 0o750); err != nil {
		return
	}
	chownPathToDirOwner(h.stateDir, spoolDir)
	now := h.nowFn().UTC()
	pruneOldSpoolFiles(spoolDir, now)

	spoolPath := filepath.Join(spoolDir, spoolFilePrefix+now.Format("2006-01-02")+spoolFileExt)
	var currentSize int64
	if info, err := os.Stat(spoolPath); err == nil {
		currentSize = info.Size()
	}
	if currentSize >= h.maxSpoolBytes {
		chownPathToDirOwner(h.stateDir, spoolPath)
		return
	}

	var buf bytes.Buffer
	ts := now.Format(time.RFC3339Nano)
	for _, item := range items {
		lineBytes, err := json.Marshal(spoolRecord{
			TS:      ts,
			Kind:    kind,
			Payload: item,
		})
		if err != nil {
			continue
		}
		if currentSize+int64(buf.Len())+int64(len(lineBytes))+1 > h.maxSpoolBytes {
			break
		}
		buf.Write(lineBytes)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return
	}
	f, err := os.OpenFile(spoolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(buf.Bytes())
	_ = f.Close()
	chownPathToDirOwner(h.stateDir, spoolPath)
}

func pruneOldSpoolFiles(spoolDir string, now time.Time) {
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		return
	}
	cutoff := now.Add(-spoolRetention)
	cutoffDay := now.UTC().Format("2006-01-02")
	prevDay := now.UTC().Add(-24 * time.Hour).Format("2006-01-02")
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, spoolFilePrefix) && strings.Contains(name, spoolFileExt+spoolDrainingSuffix) {
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime().UTC()) > staleDrainingMaxAge {
				_ = os.Remove(filepath.Join(spoolDir, name))
			}
			continue
		}
		if !strings.HasPrefix(name, spoolFilePrefix) || !strings.HasSuffix(name, spoolFileExt) {
			continue
		}
		dayPart := strings.TrimSuffix(strings.TrimPrefix(name, spoolFilePrefix), spoolFileExt)
		if dayPart == cutoffDay || dayPart == prevDay {
			info, err := entry.Info()
			if err == nil && !info.ModTime().UTC().Before(cutoff) {
				continue
			}
			if dayPart == cutoffDay {
				continue
			}
		}
		_ = os.Remove(filepath.Join(spoolDir, name))
	}
}

// InspectSpool returns the current 1-day fallback spool path, byte size, and active file count.
func InspectSpool(stateDir string) SpoolStatus {
	clean := strings.TrimSpace(stateDir)
	if clean == "" {
		return SpoolStatus{}
	}
	spoolDir := filepath.Join(filepath.Clean(clean), "telemetry")
	todayPath := filepath.Join(spoolDir, spoolFilePrefix+time.Now().UTC().Format("2006-01-02")+spoolFileExt)
	status := SpoolStatus{
		Dir:  spoolDir,
		Path: todayPath,
	}
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		return status
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, spoolFilePrefix) || !strings.HasSuffix(name, spoolFileExt) {
			continue
		}
		status.FileCount++
		if info, sErr := entry.Info(); sErr == nil {
			status.SizeBytes += info.Size()
		}
	}
	status.Dir = cmp.Or(status.Dir, spoolDir)
	return status
}
