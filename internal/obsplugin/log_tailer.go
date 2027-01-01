package obsplugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	logPollInterval        = 2 * time.Second
	initialTailLookback    = 64 * 1024
	maxTailReadChunk       = 512 * 1024
	defaultSystemEdgeLog   = paths.EdgeLogPath
	defaultSystemSyncLog   = paths.SyncLogPath
	defaultSystemNebulaLog = paths.NebulaLogPath
)

type logTarget struct {
	service string
	source  string
	plugin  string
	path    string
}

type tailCursor struct {
	info   os.FileInfo
	offset int64
	rem    string
}

type vlLogRecord struct {
	Time    string `json:"_time"`
	Msg     string `json:"_msg"`
	Service string `json:"service"`
	Source  string `json:"source"`
	Plugin  string `json:"plugin,omitempty"`
	Level   string `json:"level"`
}

// LogTailer tails Fleet core service logs and installed plugin logs into VictoriaLogs.
type LogTailer struct {
	stateDir  string
	vlBaseURL string
	client    *http.Client
	nowFn     func() time.Time
	extra     []logTarget

	mu      sync.Mutex
	cursors map[string]*tailCursor
	targets []string
}

// NewLogTailer creates an incremental log tailer targeting vlBaseURL/insert/jsonline.
func NewLogTailer(stateDir, vlBaseURL string) *LogTailer {
	return &LogTailer{
		stateDir:  strings.TrimSpace(stateDir),
		vlBaseURL: strings.TrimRight(strings.TrimSpace(vlBaseURL), "/"),
		client:    &http.Client{Timeout: 3 * time.Second},
		nowFn:     func() time.Time { return time.Now().UTC() },
		cursors:   map[string]*tailCursor{},
	}
}

// Run polls all known log files until ctx is canceled.
func (t *LogTailer) Run(ctx context.Context) {
	t.PollOnce(ctx)
	ticker := time.NewTicker(logPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.PollOnce(ctx)
		}
	}
}

// Targets returns the currently discovered log service identifiers.
func (t *LogTailer) Targets() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.targets...)
}

// PollOnce reads newly appended lines from all discoverable log files and pushes them to VictoriaLogs.
func (t *LogTailer) PollOnce(ctx context.Context) {
	if t == nil || t.vlBaseURL == "" {
		return
	}
	targets := t.discoverTargets()
	names := make([]string, 0, len(targets))
	var batch bytes.Buffer
	for _, tgt := range targets {
		records, err := t.readTarget(tgt)
		if err != nil {
			continue
		}
		names = append(names, tgt.service)
		for _, rec := range records {
			if raw, mErr := json.Marshal(rec); mErr == nil {
				batch.Write(raw)
				batch.WriteByte('\n')
			}
		}
	}
	slices.Sort(names)
	t.mu.Lock()
	t.targets = names
	t.mu.Unlock()

	if batch.Len() > 0 {
		t.postJSONLines(ctx, batch.Bytes())
	}
}

func (t *LogTailer) discoverTargets() []logTarget {
	var out []logTarget
	if t.stateDir != "" {
		for _, svc := range []string{"serve", "ddns", "slacker", "proxy"} {
			out = append(out, logTarget{
				service: svc,
				source:  "core",
				path:    filepath.Join(t.stateDir, svc+".log"),
			})
		}
		out = append(out,
			logTarget{service: "assistant", source: "core", path: paths.AssistantLogPath()},
			logTarget{service: "edge", source: "core", path: defaultSystemEdgeLog},
			logTarget{service: "sync", source: "core", path: defaultSystemSyncLog},
			logTarget{service: "nebula", source: "core", path: defaultSystemNebulaLog},
		)
		if list, err := plugins.LoadAll(t.stateDir); err == nil {
			for _, p := range list {
				name := p.Manifest.Name
				out = append(out, logTarget{
					service: "plugin:" + name,
					source:  "plugin",
					plugin:  name,
					path:    paths.PluginLogPath(t.stateDir, name),
				})
			}
		}
	}
	return append(out, t.extra...)
}

func (t *LogTailer) readTarget(tgt logTarget) ([]vlLogRecord, error) {
	info, err := os.Stat(tgt.path)
	if err != nil || info.IsDir() {
		return nil, err
	}
	t.mu.Lock()
	cur, known := t.cursors[tgt.path]
	if !known {
		startOff := max(info.Size()-initialTailLookback, 0)
		cur = &tailCursor{info: info, offset: startOff}
		t.cursors[tgt.path] = cur
	} else if !os.SameFile(cur.info, info) || info.Size() < cur.offset {
		cur.info = info
		cur.offset = 0
		cur.rem = ""
	}
	offset := cur.offset
	rem := cur.rem
	skipPartial := !known && offset > 0
	t.mu.Unlock()

	if info.Size() == offset {
		return nil, nil
	}
	f, err := os.Open(tgt.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTailReadChunk))
	if err != nil || len(data) == 0 {
		return nil, err
	}
	newOffset := offset + int64(len(data))
	chunk := rem + string(data)
	if skipPartial {
		if idx := strings.IndexByte(chunk, '\n'); idx >= 0 {
			chunk = chunk[idx+1:]
		} else {
			chunk = ""
		}
	}

	var nextRem string
	if !strings.HasSuffix(chunk, "\n") {
		if lastNL := strings.LastIndexByte(chunk, '\n'); lastNL >= 0 {
			nextRem = chunk[lastNL+1:]
			chunk = chunk[:lastNL+1]
		} else {
			nextRem = chunk
			chunk = ""
		}
	}

	t.mu.Lock()
	cur.info = info
	cur.offset = newOffset
	cur.rem = nextRem
	t.mu.Unlock()

	if chunk == "" {
		return nil, nil
	}
	fallbackTime := t.nowFn().UTC().Format(time.RFC3339Nano)
	var out []vlLogRecord
	for rawLine := range strings.SplitSeq(strings.TrimSuffix(chunk, "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		ts, msg := extractLogTimestamp(line, fallbackTime)
		out = append(out, vlLogRecord{
			Time:    ts,
			Msg:     msg,
			Service: tgt.service,
			Source:  tgt.source,
			Plugin:  tgt.plugin,
			Level:   inferLogLevel(line),
		})
	}
	return out, nil
}

func (t *LogTailer) postJSONLines(ctx context.Context, payload []byte) {
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.vlBaseURL+"/insert/jsonline", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := t.client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

func extractLogTimestamp(line, fallback string) (ts, msg string) {
	first, rest, hasSpace := strings.Cut(line, " ")
	if hasSpace {
		if parsed, err := time.Parse(time.RFC3339Nano, first); err == nil {
			trimmed := strings.TrimSpace(rest)
			return parsed.UTC().Format(time.RFC3339Nano), cmp.Or(trimmed, line)
		}
	}
	return fallback, line
}

func inferLogLevel(line string) string {
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "error") || strings.Contains(low, "fatal") || strings.Contains(low, "panic"):
		return "error"
	case strings.Contains(low, "warn"):
		return "warn"
	case strings.Contains(low, "debug"):
		return "debug"
	default:
		return "info"
	}
}
