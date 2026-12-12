package observability

import (
	"cmp"
	"encoding/json"
	"fmt"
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
	return append(lines, fmt.Sprintf("%s%s %s %d", metric, formatPromLabels(labels...), strconv.FormatFloat(val, 'f', -1, 64), tsMS))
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

	lines := make([]string, 0, 32)
	hostLabels := []string{"device", dev, "os", osName, "arch", archName}
	lines = appendPromFloat(lines, "fleet_machine_cpu_pct", sample.HostCPUPct, tsMS, hostLabels...)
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
	lines = appendPromInt(lines, "fleet_machine_net_rx_bytes_total", sample.NetRxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_net_tx_bytes_total", sample.NetTxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mesh_net_rx_bytes_total", sample.MeshNetRxBytes, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_machine_mesh_net_tx_bytes_total", sample.MeshNetTxBytes, tsMS, "device", dev)
	lines = appendPromFloat(lines, "fleet_browser_cpu_pct", sample.BrowserCPUPct, tsMS, "device", dev)
	lines = appendPromInt(lines, "fleet_browser_rss_bytes", sample.BrowserRSSBytes, tsMS, "device", dev)

	for _, b := range aggregateProcRoles(sample.FleetProcesses) {
		lines = appendPromFloat(lines, "fleet_process_cpu_pct", b.cpuPct, tsMS, "device", dev, "role", b.role, "category", b.category)
		lines = appendPromInt(lines, "fleet_process_rss_bytes", b.rssBytes, tsMS, "device", dev, "role", b.role, "category", b.category)
		lines = appendPromInt(lines, "fleet_process_count", b.count, tsMS, "device", dev, "role", b.role, "category", b.category)
	}
	if sample.GoRuntime != nil {
		daemon := cmp.Or(strings.TrimSpace(sample.GoRuntime.Daemon), "fleet")
		lines = appendPromInt(lines, "fleet_go_goroutines", int64(sample.GoRuntime.Goroutines), tsMS, "device", dev, "daemon", daemon)
		lines = appendPromInt(lines, "fleet_go_heap_alloc_bytes", int64(sample.GoRuntime.HeapAllocBytes), tsMS, "device", dev, "daemon", daemon)
	}
	h.PushMetricLine(strings.Join(lines, "\n"))
}

// RecordInferenceCall updates cumulative cost/token/call counters and pushes inference gauges.
func (h *Hose) RecordInferenceCall(rec telemetry.InferenceCall) {
	if h == nil || h.noop {
		return
	}
	lane := cmp.Or(strings.TrimSpace(rec.Lane), "background")
	module := cmp.Or(strings.TrimSpace(rec.Module), "assistant")
	stream := cmp.Or(strings.TrimSpace(rec.Stream), module+".call")
	model := cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	provider := cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	status := cmp.Or(strings.TrimSpace(rec.Status), "ok")

	tsMS := h.nowFn().UTC().UnixMilli()
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.CreatedAt)); err == nil {
		tsMS = parsed.UTC().UnixMilli()
	}

	key := strings.Join([]string{lane, module, stream, model, provider, status}, "\x00")
	h.counterMu.Lock()
	h.infCalls[key]++
	callsTotal := h.infCalls[key]
	h.infCostUSD[key] += max(rec.CostUSD, 0.0)
	costTotal := h.infCostUSD[key]
	isErr := status != "ok"
	var errTotal int64
	if isErr {
		h.infErrors[key]++
		errTotal = h.infErrors[key]
	}
	promptTotal := h.addTokenCounter(key, "prompt", rec.PromptTokens)
	cachedTotal := h.addTokenCounter(key, "cached", rec.CachedTokens)
	completionTotal := h.addTokenCounter(key, "completion", rec.CompletionTokens)
	reasoningTotal := h.addTokenCounter(key, "reasoning", rec.ReasoningTokens)
	h.counterMu.Unlock()

	labels := []string{"lane", lane, "module", module, "stream", stream, "model", model, "provider", provider, "status", status}
	lines := make([]string, 0, 11)
	lines = appendPromInt(lines, "fleet_inference_calls_total", callsTotal, tsMS, labels...)
	lines = appendPromFloat(lines, "fleet_inference_cost_usd_total", costTotal, tsMS, labels...)
	lines = appendPromFloat(lines, "fleet_inference_call_cost_usd", max(rec.CostUSD, 0.0), tsMS, labels...)
	lines = appendPromInt(lines, "fleet_inference_call_duration_ms", max(rec.DurationMS, 0), tsMS, labels...)
	lines = appendPromInt(lines, "fleet_inference_last_duration_ms", max(rec.DurationMS, 0), tsMS, labels...)
	if rec.TTFTMS > 0 {
		lines = appendPromInt(lines, "fleet_inference_last_ttft_ms", rec.TTFTMS, tsMS, labels...)
	}
	if isErr {
		lines = appendPromInt(lines, "fleet_inference_errors_total", errTotal, tsMS, labels...)
	}
	lines = appendPromInt(lines, "fleet_inference_tokens_total", promptTotal, tsMS, appendTokenLabel(labels, "prompt")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", cachedTotal, tsMS, appendTokenLabel(labels, "cached")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", completionTotal, tsMS, appendTokenLabel(labels, "completion")...)
	lines = appendPromInt(lines, "fleet_inference_tokens_total", reasoningTotal, tsMS, appendTokenLabel(labels, "reasoning")...)
	h.PushMetricLine(strings.Join(lines, "\n"))

	if isErr {
		msg := cmp.Or(strings.TrimSpace(rec.ErrorText), fmt.Sprintf("inference call finished with status %s", status))
		h.EmitLog(LogEntry{
			Time:    time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano),
			Msg:     msg,
			Service: module,
			Source:  "inference",
			Level:   "error",
			Stream:  stream,
			Model:   model,
			Status:  status,
		})
	}
}

func (h *Hose) addTokenCounter(baseKey, tokenType string, delta int) int64 {
	fullKey := baseKey + "\x00" + tokenType
	if delta > 0 {
		h.infTokens[fullKey] += int64(delta)
	}
	return h.infTokens[fullKey]
}

func appendTokenLabel(base []string, tokenType string) []string {
	out := make([]string, len(base)+2)
	copy(out, base)
	out[len(base)] = "token_type"
	out[len(base)+1] = tokenType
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
	tsMS := h.nowFn().UTC().UnixMilli()

	key := strings.Join([]string{service, subdomain, method, statusClass}, "\x00")
	h.counterMu.Lock()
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
	tsMS := h.nowFn().UTC().UnixMilli()

	opsKey := strings.Join([]string{plugin, collection, action, changedStr, status}, "\x00")
	durKey := strings.Join([]string{plugin, collection, action, status}, "\x00")
	h.counterMu.Lock()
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
		tsMS,
		"plugin", plugin, "collection", collection, "action", action, "changed", changedStr, "status", status,
	)
	lines = appendPromFloat(
		lines,
		"fleet_plugin_store_op_duration_seconds_sum",
		durSum,
		tsMS,
		"plugin", plugin, "collection", collection, "action", action, "status", status,
	)
	h.PushMetricLine(strings.Join(lines, "\n"))

	subject := collection
	if cleanID != "" {
		subject = collection + "/" + cleanID
	}
	if status == "error" {
		h.EmitLog(LogEntry{
			Time:    time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano),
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
			Time:    time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano),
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
