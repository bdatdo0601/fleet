package observability

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func escapePromLabelVal(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return strings.ReplaceAll(v, `"`, `\"`)
}

func formatPromLabels(pairs ...string) string {
	if len(pairs) < 2 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	wrote := false
	for i := 0; i+1 < len(pairs); i += 2 {
		k := strings.TrimSpace(pairs[i])
		if k == "" {
			continue
		}
		if wrote {
			b.WriteByte(',')
		}
		wrote = true
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(escapePromLabelVal(pairs[i+1]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	if !wrote {
		return ""
	}
	return b.String()
}

func appendPromFloat(lines []string, metric string, val float64, tsMS int64, labels ...string) []string {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		val = 0
	}
	return append(lines, fmt.Sprintf("%s%s %s %d", metric, formatPromLabels(labels...), strconv.FormatFloat(val, 'f', -1, 64), tsMS))
}

func (h *Hose) nextCounterTSMS(seriesKey string, nowMS int64) int64 {
	if h.lastCounterTS == nil {
		h.lastCounterTS = map[string]int64{}
	}
	if prev := h.lastCounterTS[seriesKey]; nowMS <= prev {
		nowMS = prev + 1
	}
	h.lastCounterTS[seriesKey] = nowMS
	return nowMS
}

func appendPromInt(lines []string, metric string, val int64, tsMS int64, labels ...string) []string {
	return append(lines, fmt.Sprintf("%s%s %d %d", metric, formatPromLabels(labels...), val, tsMS))
}

type procRoleBucket struct {
	role     string
	category string
	cpuPct   float64
	rssBytes int64
	count    int64
}

func aggregateProcRoles(procs []telemetry.FleetProcessInfo) []procRoleBucket {
	idx := make(map[string]int, len(procs))
	out := make([]procRoleBucket, 0, len(procs))
	for _, p := range procs {
		role := cmp.Or(strings.TrimSpace(p.Role), strings.TrimSpace(p.Binary), "unknown")
		cat := cmp.Or(strings.TrimSpace(p.Category), "other")
		key := role + "\x00" + cat
		pos, ok := idx[key]
		if !ok {
			pos = len(out)
			idx[key] = pos
			out = append(out, procRoleBucket{role: role, category: cat})
		}
		out[pos].cpuPct += p.CPUPct
		out[pos].rssBytes += p.RSSBytes
		out[pos].count++
	}
	return out
}

// RecordMachineSample pushes host CPU, RAM, disk, network ingress/egress, and process metrics.
func (h *Hose) RecordMachineSample(sample telemetry.MachineSample) {
	if h == nil || h.noop {
		return
	}
	dev := cmp.Or(strings.TrimSpace(sample.Device), "unknown")
	osName := cmp.Or(strings.TrimSpace(sample.OS), "unknown")
	archName := cmp.Or(strings.TrimSpace(sample.Arch), "unknown")
	tsMS := h.nowFn().UTC().UnixMilli()
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(sample.SampledAt)); err == nil {
		tsMS = parsed.UTC().UnixMilli()
	}

	lines := make([]string, 0, 56)
	hostLabels := []string{"device", dev, "os", osName, "arch", archName}
	lines = appendPromInt(lines, "fleet_machine_info", 1, tsMS,
		"device", dev,
		"os", osName,
		"arch", archName,
		"model", strings.TrimSpace(sample.Model),
		"collector", cmp.Or(strings.TrimSpace(sample.Collector), "node"),
	)
	lines = appendPromFloat(lines, "fleet_machine_cpu_pct", sample.HostCPUPct, tsMS, hostLabels...)
	lines = appendPromInt(lines, "fleet_machine_cpu_cores", int64(max(sample.CPUCores, 0)), tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_load1", sample.Load1, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_load5", sample.Load5, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_load15", sample.Load15, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mem_total_bytes", sample.MemTotalBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mem_used_bytes", sample.MemUsedBytes, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_mem_used_pct", sample.MemUsedPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_swap_used_bytes", sample.SwapUsedBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_disk_total_bytes", sample.DiskTotalBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_disk_used_bytes", sample.DiskUsedBytes, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_disk_used_pct", sample.DiskUsedPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_uptime_seconds", sample.UptimeSeconds, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_total_processes", int64(max(sample.TotalProcesses, 0)), tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_net_rx_bytes_total", sample.NetRxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_net_tx_bytes_total", sample.NetTxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mesh_net_rx_bytes_total", sample.MeshNetRxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mesh_net_tx_bytes_total", sample.MeshNetTxBytes, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_fleet_cpu_pct", sample.FleetCPUPct, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_fleet_cpu_host_pct", sample.FleetCPUHostPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_fleet_rss_bytes", sample.FleetRSSBytes, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_machine_fleet_mem_pct", sample.FleetMemPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_fleet_binary_count", int64(max(sample.FleetBinaryCount, 0)), tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_fleet_process_count", int64(max(sample.FleetProcessCount, 0)), tsMS, "device", dev)
	browserCPUHostPct := sample.BrowserCPUPct / float64(max(sample.CPUCores, 1))
	lines = appendPromFloat(lines, "fleet_browser_cpu_pct", sample.BrowserCPUPct, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_browser_cpu_host_pct", browserCPUHostPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_browser_rss_bytes", sample.BrowserRSSBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_browser_process_count", int64(max(sample.BrowserProcessCount, 0)), tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_orphan_count", int64(max(sample.OrphanCount, 0)), tsMS, "device", dev)

	for _, b := range aggregateProcRoles(sample.FleetProcesses) {
		lines = appendPromFloat(lines, "fleet_process_cpu_pct", b.cpuPct, tsMS, "device", dev, "role", b.role, "category", b.category)
		lines = appendPromInt(lines, "fleet_process_rss_bytes", b.rssBytes, tsMS, "device", dev, "role", b.role, "category", b.category)
		lines = appendPromInt(lines, "fleet_process_count", b.count, tsMS, "device", dev, "role", b.role, "category", b.category)
	}
	lines = appendTopHostProcessLines(lines, dev, tsMS, sample.TopHostProcesses)
	if sample.GoRuntime != nil {
		daemon := cmp.Or(strings.TrimSpace(sample.GoRuntime.Daemon), "fleet")
		lines = appendPromInt(lines, "fleet_go_runtime_info", 1, tsMS,
			"device", dev,
			"daemon", daemon,
			"pid", strconv.Itoa(sample.GoRuntime.PID),
		)
		lines = appendPromInt(lines, "fleet_go_goroutines", int64(sample.GoRuntime.Goroutines), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_heap_alloc_bytes", int64(sample.GoRuntime.HeapAllocBytes), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_heap_inuse_bytes", int64(sample.GoRuntime.HeapInuseBytes), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_sys_bytes", int64(sample.GoRuntime.SysBytes), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_gc_cycles_total", int64(sample.GoRuntime.NumGC), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_uptime_seconds", sample.GoRuntime.UptimeSeconds, tsMS, "device", dev, "daemon", daemon)
	}
	h.PushMetricLine(strings.Join(lines, "\n"))
	h.emitOrphanProcessLogs(dev, tsMS, sample.FleetProcesses)
}

func appendTopHostProcessLines(lines []string, dev string, tsMS int64, procs []telemetry.HostProcessInfo) []string {
	type hostProcBucket struct {
		name     string
		rssBytes int64
		cpuPct   float64
	}
	idx := make(map[string]int, len(procs))
	buckets := make([]hostProcBucket, 0, len(procs))
	for _, p := range procs {
		name := cmp.Or(strings.TrimSpace(p.Name), "unknown")
		pos, ok := idx[name]
		if !ok {
			pos = len(buckets)
			idx[name] = pos
			buckets = append(buckets, hostProcBucket{name: name})
		}
		buckets[pos].rssBytes += p.RSSBytes
		buckets[pos].cpuPct += p.CPUPct
	}
	for _, b := range buckets {
		lines = appendPromInt(lines, "fleet_host_top_process_rss_bytes", b.rssBytes, tsMS, "device", dev, "name", b.name)
		lines = appendPromFloat(lines, "fleet_host_top_process_cpu_pct", b.cpuPct, tsMS, "device", dev, "name", b.name)
	}
	return lines
}

func (h *Hose) emitOrphanProcessLogs(dev string, tsMS int64, procs []telemetry.FleetProcessInfo) {
	ts := time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano)
	for _, p := range procs {
		if p.Expected {
			continue
		}
		role := cmp.Or(strings.TrimSpace(p.Role), strings.TrimSpace(p.Binary), "orphan")
		summary := strings.TrimSpace(p.Summary)
		msg := fmt.Sprintf("orphan process on %s pid=%d role=%s rss=%d cpu=%.1f%%", dev, p.PID, role, p.RSSBytes, p.CPUPct)
		if summary != "" {
			msg += ": " + summary
		}
		h.EmitLog(LogEntry{
			Time:    ts,
			Msg:     msg,
			Service: "machine-profiler",
			Source:  "machine_orphan",
			Level:   "warn",
			Stream:  dev,
			Status:  "orphan",
		})
	}
}

func boolLabel(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// DeviceOnlineSample captures per-device online status for observability gauges.
type DeviceOnlineSample struct {
	Device string
	Kind   string
	Online bool
}

// OpsHealthSample captures live operational readiness across assistant, curator, embedder, nodes, and agents.
type OpsHealthSample struct {
	AssistantReachable  bool
	AssistantError      string
	AssistantActiveRuns int
	DailySpendUSD       float64
	DailySoftCapUSD     float64
	LocalLLMEnabled     bool
	CuratorEnabled      bool
	CuratorConfigured   bool
	CuratorModel        string
	CuratorPendingJobs  int
	CuratorFailedJobs   int
	CuratorLastError    string
	EmbedderEnabled     bool
	EmbedderModel       string
	EmbedderEmbedded    int
	EmbedderPending     int
	EmbedderTotal       int
	EmbedderLastError   string
	NodesOnline         int
	NodesTotal          int
	AgentsLive          int
	AgentsWaiting       int
	Devices             []DeviceOnlineSample
}

// RecordOpsHealth pushes subsystem availability, queue depth, and spend cap gauges.
func (h *Hose) RecordOpsHealth(sample OpsHealthSample) {
	if h == nil || h.noop {
		return
	}
	tsMS := h.nowFn().UTC().UnixMilli()
	lines := make([]string, 0, 18+len(sample.Devices))
	lines = appendPromInt(lines, "fleet_assistant_reachable", boolInt(sample.AssistantReachable), tsMS)
	lines = appendPromInt(lines, "fleet_assistant_active_runs", int64(max(sample.AssistantActiveRuns, 0)), tsMS)
	lines = appendPromFloat(lines, "fleet_assistant_daily_spend_usd", max(sample.DailySpendUSD, 0), tsMS)
	lines = appendPromFloat(lines, "fleet_assistant_daily_cap_usd", max(sample.DailySoftCapUSD, 0), tsMS)
	lines = appendPromInt(lines, "fleet_local_llm_enabled", boolInt(sample.LocalLLMEnabled), tsMS)
	lines = appendPromInt(lines, "fleet_curator_enabled", boolInt(sample.CuratorEnabled), tsMS)
	lines = appendPromInt(lines, "fleet_curator_configured", boolInt(sample.CuratorConfigured), tsMS)
	lines = appendPromInt(lines, "fleet_curator_pending_jobs", int64(max(sample.CuratorPendingJobs, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_curator_failed_jobs", int64(max(sample.CuratorFailedJobs, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_embedder_enabled", boolInt(sample.EmbedderEnabled), tsMS)
	lines = appendPromInt(lines, "fleet_embedder_embedded_count", int64(max(sample.EmbedderEmbedded, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_embedder_pending_count", int64(max(sample.EmbedderPending, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_embedder_total_count", int64(max(sample.EmbedderTotal, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_nodes_online", int64(max(sample.NodesOnline, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_nodes_total", int64(max(sample.NodesTotal, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_agents_live", int64(max(sample.AgentsLive, 0)), tsMS)
	lines = appendPromInt(lines, "fleet_agents_waiting", int64(max(sample.AgentsWaiting, 0)), tsMS)
	for _, dev := range sample.Devices {
		name := strings.TrimSpace(dev.Device)
		if name == "" {
			continue
		}
		lines = appendPromInt(lines, "fleet_machine_online", boolInt(dev.Online), tsMS,
			"device", name,
			"kind", cmp.Or(strings.TrimSpace(dev.Kind), "mac"),
		)
	}
	h.PushMetricLine(strings.Join(lines, "\n"))
	h.emitOpsHealthErrorLogs(tsMS, sample)
}

func (h *Hose) emitOpsHealthErrorLogs(tsMS int64, sample OpsHealthSample) {
	ts := time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano)
	if errMsg := strings.TrimSpace(sample.AssistantError); errMsg != "" {
		h.EmitLog(LogEntry{
			Time:      ts,
			Msg:       "assistant health check failed: " + errMsg,
			Service:   "assistant",
			Source:    "ops_health",
			Level:     "error",
			Module:    "assistant",
			ErrorText: errMsg,
		})
	}
	if errMsg := strings.TrimSpace(sample.CuratorLastError); errMsg != "" {
		h.EmitLog(LogEntry{
			Time:      ts,
			Msg:       "memory curator error: " + errMsg,
			Service:   "memory",
			Source:    "ops_health",
			Level:     "warn",
			Module:    "memory_curator",
			Model:     strings.TrimSpace(sample.CuratorModel),
			ErrorText: errMsg,
		})
	}
	if errMsg := strings.TrimSpace(sample.EmbedderLastError); errMsg != "" {
		h.EmitLog(LogEntry{
			Time:      ts,
			Msg:       "memory embedder error: " + errMsg,
			Service:   "memory",
			Source:    "ops_health",
			Level:     "warn",
			Module:    "memory_embeddings",
			Model:     strings.TrimSpace(sample.EmbedderModel),
			ErrorText: errMsg,
		})
	}
}

var (
	inferenceDurBoundsMS  = []int64{100, 250, 500, 1000, 2000, 5000, 10000, 30000, 60000}
	inferenceTTFTBoundsMS = []int64{50, 150, 300, 600, 1000, 2000, 5000, 10000}
)

// RecordInferenceCall updates cumulative cost/token/call counters, histograms, gauges, and logs every call trace.
func (h *Hose) RecordInferenceCall(rec telemetry.InferenceCall) {
	if h == nil || h.noop {
		return
	}
	lane := cmp.Or(strings.TrimSpace(rec.Lane), "background")
	module := cmp.Or(strings.TrimSpace(rec.Module), "assistant")
	stream := cmp.Or(strings.TrimSpace(rec.Stream), module+".call")
	callKind := cmp.Or(strings.TrimSpace(rec.CallKind), "complete_text")
	model := cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	provider := cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	upstreamProvider := cmp.Or(strings.TrimSpace(rec.UpstreamProvider), "direct")
	status := cmp.Or(strings.TrimSpace(rec.Status), "ok")
	localStr := boolLabel(rec.IsLocal)
	fallbackStr := boolLabel(rec.IsFallback)

	logTSMS := h.nowFn().UTC().UnixMilli()
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.CreatedAt)); err == nil {
		logTSMS = parsed.UTC().UnixMilli()
	}

	key := strings.Join([]string{lane, module, stream, callKind, model, provider, upstreamProvider, status, localStr, fallbackStr}, "\x00")
	histKey := strings.Join([]string{lane, module, stream, model, provider}, "\x00")
	durMS := max(rec.DurationMS, 0)
	isErr := status != "ok"

	h.counterMu.Lock()
	metricTSMS := h.nextCounterTSMS("inf\x00"+key, logTSMS)
	histTSMS := h.nextCounterTSMS("infhist\x00"+histKey, logTSMS)
	h.infCalls[key]++
	callsTotal := h.infCalls[key]
	h.infCostUSD[key] += max(rec.CostUSD, 0.0)
	costTotal := h.infCostUSD[key]
	var errTotal int64
	if isErr {
		h.infErrors[key]++
		errTotal = h.infErrors[key]
	}
	promptTotal := h.addTokenCounter(key, "prompt", rec.PromptTokens)
	cachedTotal := h.addTokenCounter(key, "cached", rec.CachedTokens)
	completionTotal := h.addTokenCounter(key, "completion", rec.CompletionTokens)
	reasoningTotal := h.addTokenCounter(key, "reasoning", rec.ReasoningTokens)
	durBuckets, durSum, durCount := observeHistogram(h.infDurBuckets, h.infDurSum, h.infDurCount, histKey, inferenceDurBoundsMS, durMS)
	var ttftBuckets []int64
	var ttftSum, ttftCount int64
	if rec.TTFTMS > 0 {
		ttftBuckets, ttftSum, ttftCount = observeHistogram(h.infTTFTBuckets, h.infTTFTSum, h.infTTFTCount, histKey, inferenceTTFTBoundsMS, rec.TTFTMS)
	}
	h.counterMu.Unlock()

	labels := []string{
		"lane", lane,
		"module", module,
		"stream", stream,
		"call_kind", callKind,
		"model", model,
		"provider", provider,
		"upstream_provider", upstreamProvider,
		"status", status,
		"is_local", localStr,
		"is_fallback", fallbackStr,
	}
	lines := make([]string, 0, 32)
	lines = appendPromInt(lines, "fleet_inference_calls_total", callsTotal, metricTSMS, labels...)
	lines = appendPromFloat(lines, "fleet_inference_cost_usd_total", costTotal, metricTSMS, labels...)
	lines = appendPromFloat(lines, "fleet_inference_call_cost_usd", max(rec.CostUSD, 0.0), metricTSMS, labels...)
	lines = appendPromInt(lines, "fleet_inference_call_duration_ms", durMS, metricTSMS, labels...)
	lines = appendPromInt(lines, "fleet_inference_last_duration_ms", durMS, metricTSMS, labels...)
	if rec.TTFTMS > 0 {
		lines = appendPromInt(lines, "fleet_inference_last_ttft_ms", rec.TTFTMS, metricTSMS, labels...)
	}
	if isErr {
		lines = appendPromInt(lines, "fleet_inference_errors_total", errTotal, metricTSMS, labels...)
	}
	lines = appendPromInt(lines, "fleet_inference_tokens_total", promptTotal, metricTSMS, appendExtraLabel(labels, "token_type", "prompt")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", cachedTotal, metricTSMS, appendExtraLabel(labels, "token_type", "cached")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", completionTotal, metricTSMS, appendExtraLabel(labels, "token_type", "completion")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", reasoningTotal, metricTSMS, appendExtraLabel(labels, "token_type", "reasoning")...)

	histLabels := []string{"lane", lane, "module", module, "stream", stream, "model", model, "provider", provider}
	lines = appendHistogramLines(lines, "fleet_inference_duration_ms", inferenceDurBoundsMS, durBuckets, durSum, durCount, histTSMS, histLabels...)
	if rec.TTFTMS > 0 {
		lines = appendHistogramLines(lines, "fleet_inference_ttft_ms", inferenceTTFTBoundsMS, ttftBuckets, ttftSum, ttftCount, histTSMS, histLabels...)
	}
	h.PushMetricLine(strings.Join(lines, "\n"))

	h.emitInferenceCallLog(logTSMS, lane, module, stream, callKind, provider, model, status, rec)
}

func observeHistogram(
	bucketsMap map[string][]int64,
	sumMap, countMap map[string]int64,
	key string,
	bounds []int64,
	val int64,
) (buckets []int64, sum, count int64) {
	b := bucketsMap[key]
	if len(b) != len(bounds) {
		b = make([]int64, len(bounds))
		bucketsMap[key] = b
	}
	for i, bound := range bounds {
		if val <= bound {
			b[i]++
		}
	}
	sumMap[key] += val
	countMap[key]++
	snap := make([]int64, len(b))
	copy(snap, b)
	return snap, sumMap[key], countMap[key]
}

func appendHistogramLines(
	lines []string,
	metricPrefix string,
	bounds, buckets []int64,
	sum, count, tsMS int64,
	labels ...string,
) []string {
	bucketMetric := metricPrefix + "_bucket"
	for i, bound := range bounds {
		lines = appendPromInt(lines, bucketMetric, buckets[i], tsMS, appendExtraLabel(labels, "le", strconv.FormatInt(bound, 10))...)
	}
	lines = appendPromInt(lines, bucketMetric, count, tsMS, appendExtraLabel(labels, "le", "+Inf")...)
	lines = appendPromInt(lines, metricPrefix+"_sum", sum, tsMS, labels...)
	lines = appendPromInt(lines, metricPrefix+"_count", count, tsMS, labels...)
	return lines
}

func (h *Hose) emitInferenceCallLog(
	tsMS int64,
	lane, module, stream, callKind, provider, model, status string,
	rec telemetry.InferenceCall,
) {
	level := "info"
	if status != "ok" {
		level = "error"
	}
	msg := strings.TrimSpace(rec.ErrorText)
	if msg == "" {
		msg = fmt.Sprintf("%s %s (%s) %s %dms $%.4f", stream, callKind, model, status, max(rec.DurationMS, 0), max(rec.CostUSD, 0.0))
	}
	h.EmitLog(LogEntry{
		Time:             time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano),
		Msg:              msg,
		Service:          cmp.Or(strings.TrimSpace(rec.Source), module),
		Source:           "inference_call",
		Level:            level,
		Lane:             lane,
		Module:           module,
		Stream:           stream,
		CallKind:         callKind,
		Provider:         provider,
		UpstreamProvider: strings.TrimSpace(rec.UpstreamProvider),
		Model:            model,
		Status:           status,
		HTTPStatus:       rec.HTTPStatus,
		DurationMS:       max(rec.DurationMS, 0),
		TTFTMS:           max(rec.TTFTMS, 0),
		PromptTokens:     max(rec.PromptTokens, 0),
		CachedTokens:     max(rec.CachedTokens, 0),
		CompletionTokens: max(rec.CompletionTokens, 0),
		ReasoningTokens:  max(rec.ReasoningTokens, 0),
		CostUSD:          max(rec.CostUSD, 0.0),
		IsLocal:          rec.IsLocal,
		IsFallback:       rec.IsFallback,
		ChannelID:        strings.TrimSpace(rec.ChannelID),
		TopicID:          strings.TrimSpace(rec.TopicID),
		RoundNum:         rec.RoundNum,
		FinishReason:     strings.TrimSpace(rec.FinishReason),
		ErrorText:        strings.TrimSpace(rec.ErrorText),
	})
}

func (h *Hose) addTokenCounter(baseKey, tokenType string, delta int) int64 {
	fullKey := baseKey + "\x00" + tokenType
	if delta > 0 {
		h.infTokens[fullKey] += int64(delta)
	}
	return h.infTokens[fullKey]
}

func appendExtraLabel(base []string, key, val string) []string {
	out := make([]string, len(base)+2)
	copy(out, base)
	out[len(base)] = key
	out[len(base)+1] = val
	return out
}

// RecordHTTPRequest updates cumulative HTTP request, duration, and ingress/egress byte counters.
func (h *Hose) RecordHTTPRequest(ev HTTPMetricEvent) {
	if h == nil || h.noop {
		return
	}
	service := cmp.Or(strings.TrimSpace(ev.Service), "serve")
	subdomain := cmp.Or(strings.TrimSpace(ev.Subdomain), "root")
	method := cmp.Or(strings.ToUpper(strings.TrimSpace(ev.Method)), "GET")
	statusClass := fmt.Sprintf("%dxx", max(ev.StatusCode, 200)/100)
	key := strings.Join([]string{service, subdomain, method, statusClass}, "\x00")
	h.counterMu.Lock()
	tsMS := h.nextCounterTSMS("http\x00"+key, h.nowFn().UTC().UnixMilli())
	h.httpReqs[key]++
	reqs := h.httpReqs[key]
	h.httpDurSec[key] += max(ev.Duration.Seconds(), 0.0)
	durSum := h.httpDurSec[key]
	h.httpIngress[key] += max(ev.IngressBytes, 0)
	ingress := h.httpIngress[key]
	h.httpEgress[key] += max(ev.EgressBytes, 0)
	egress := h.httpEgress[key]
	h.counterMu.Unlock()

	labels := []string{"service", service, "subdomain", subdomain, "method", method, "status_class", statusClass}
	lines := make([]string, 0, 4)
	lines = appendPromInt(lines, "fleet_http_requests_total", reqs, tsMS, labels...)
	lines = appendPromFloat(lines, "fleet_http_request_duration_seconds_sum", durSum, tsMS, labels...)
	lines = appendPromInt(lines, "fleet_http_ingress_bytes_total", ingress, tsMS, labels...)
	lines = appendPromInt(lines, "fleet_http_egress_bytes_total", egress, tsMS, labels...)
	h.PushMetricLine(strings.Join(lines, "\n"))
}

// RecordPluginStoreOp records Plugin Store mutation counters/duration and emits structured logs on changes or errors.
func (h *Hose) RecordPluginStoreOp(ev PluginStoreOpEvent) {
	if h == nil || h.noop {
		return
	}
	plugin := cmp.Or(strings.TrimSpace(ev.Plugin), "unknown")
	collection := cmp.Or(strings.TrimSpace(ev.Collection), "unknown")
	cleanID := strings.TrimSpace(ev.RecordID)
	action := cmp.Or(strings.ToLower(strings.TrimSpace(ev.Action)), "upserted")
	changedStr := "false"
	if ev.Changed {
		changedStr = "true"
	}
	errMsg := strings.TrimSpace(ev.Err)
	status := "ok"
	if errMsg != "" {
		status = "error"
	}
	nowMS := h.nowFn().UTC().UnixMilli()

	opsKey := strings.Join([]string{plugin, collection, action, changedStr, status}, "\x00")
	durKey := strings.Join([]string{plugin, collection, action, status}, "\x00")
	h.counterMu.Lock()
	opsTS := h.nextCounterTSMS("store\x00"+opsKey, nowMS)
	durTS := h.nextCounterTSMS("storedur\x00"+durKey, nowMS)
	h.storeOps[opsKey]++
	opsTotal := h.storeOps[opsKey]
	h.storeDurSec[durKey] += max(ev.Duration.Seconds(), 0.0)
	durSum := h.storeDurSec[durKey]
	h.counterMu.Unlock()

	lines := make([]string, 0, 2)
	lines = appendPromInt(
		lines,
		"fleet_plugin_store_ops_total",
		opsTotal,
		opsTS,
		"plugin", plugin, "collection", collection, "action", action, "changed", changedStr, "status", status,
	)
	lines = appendPromFloat(
		lines,
		"fleet_plugin_store_op_duration_seconds_sum",
		durSum,
		durTS,
		"plugin", plugin, "collection", collection, "action", action, "status", status,
	)
	h.PushMetricLine(strings.Join(lines, "\n"))

	subject := collection
	if cleanID != "" {
		subject = collection + "/" + cleanID
	}
	if status == "error" {
		h.EmitLog(LogEntry{
			Time:    time.UnixMilli(nowMS).UTC().Format(time.RFC3339Nano),
			Msg:     fmt.Sprintf("plugin store %s %s failed: %s", action, subject, errMsg),
			Service: "plugin-store",
			Source:  "plugin_store",
			Plugin:  plugin,
			Level:   "error",
			Stream:  collection,
			Status:  action,
		})
	} else if ev.Changed {
		h.EmitLog(LogEntry{
			Time:    time.UnixMilli(nowMS).UTC().Format(time.RFC3339Nano),
			Msg:     fmt.Sprintf("plugin store %s %s", action, subject),
			Service: "plugin-store",
			Source:  "plugin_store",
			Plugin:  plugin,
			Level:   "info",
			Stream:  collection,
			Status:  action,
		})
	}
}

// EmitLog encodes a structured log entry as a VictoriaLogs JSON line and pushes it to the hose.
func (h *Hose) EmitLog(entry LogEntry) {
	if h == nil || h.noop || strings.TrimSpace(entry.Msg) == "" {
		return
	}
	if strings.TrimSpace(entry.Time) == "" {
		entry.Time = h.nowFn().UTC().Format(time.RFC3339Nano)
	}
	entry.Service = cmp.Or(strings.TrimSpace(entry.Service), "fleet")
	entry.Level = cmp.Or(strings.TrimSpace(entry.Level), "info")
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	h.PushLogLine(string(raw))
}
