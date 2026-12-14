package telemetry

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
)

// QueryOpts configures windowing and dimension filtering for BuildDashboard.
type QueryOpts struct {
	Window    string
	Now       time.Time
	Lane      string
	Module    string
	Stream    string
	Model     string
	Status    string
	Truncated bool
}

// MetricGroup holds aggregated spend, volume, token, cache, latency, and reliability stats.
type MetricGroup struct {
	Calls            int     `json:"calls"`
	OKCalls          int     `json:"ok_calls"`
	ErrorCalls       int     `json:"error_calls"`
	TimeoutCalls     int     `json:"timeout_calls"`
	CanceledCalls    int     `json:"canceled_calls"`
	FallbackCalls    int     `json:"fallback_calls"`
	LocalCalls       int     `json:"local_calls"`
	ErrorRatePct     float64 `json:"error_rate_pct"`
	CostUSD          float64 `json:"cost_usd"`
	CostSharePct     float64 `json:"cost_share_pct"`
	AvgCostUSD       float64 `json:"avg_cost_usd"`
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens"`
	CacheHitPct      float64 `json:"cache_hit_pct"`
	AvgDurationMS    int64   `json:"avg_duration_ms"`
	P50MS            int64   `json:"p50_ms"`
	P95MS            int64   `json:"p95_ms"`
	P99MS            int64   `json:"p99_ms"`
	MaxMS            int64   `json:"max_ms"`
	TTFTP50MS        int64   `json:"ttft_p50_ms"`
	TTFTP95MS        int64   `json:"ttft_p95_ms"`
	TokensPerSec     float64 `json:"tokens_per_sec"`
}

// LaneProfile summarizes inference metrics for one lane ("foreground", "background", "probe").
type LaneProfile struct {
	Lane string `json:"lane"`
	MetricGroup
}

// ModuleProfile summarizes inference metrics for one logical module.
type ModuleProfile struct {
	Module      string `json:"module"`
	StreamCount int    `json:"stream_count"`
	TopModel    string `json:"top_model"`
	LastCallAt  string `json:"last_call_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	MetricGroup
}

// StreamProfile summarizes inference metrics for one module/stream pair.
type StreamProfile struct {
	Module     string `json:"module"`
	Stream     string `json:"stream"`
	Lane       string `json:"lane"`
	CallKind   string `json:"call_kind"`
	TopModel   string `json:"top_model"`
	LastCallAt string `json:"last_call_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	MetricGroup
}

// ModelProfile summarizes inference metrics for one model.
type ModelProfile struct {
	Model             string   `json:"model"`
	Provider          string   `json:"provider"`
	UpstreamProviders []string `json:"upstream_providers"`
	IsLocal           bool     `json:"is_local"`
	LastCallAt        string   `json:"last_call_at,omitempty"`
	LastError         string   `json:"last_error,omitempty"`
	MetricGroup
}

// TimelineBucket represents one fixed-duration time slice in the dashboard chart.
type TimelineBucket struct {
	Timestamp         string  `json:"timestamp"`
	Calls             int     `json:"calls"`
	ForegroundCalls   int     `json:"foreground_calls"`
	BackgroundCalls   int     `json:"background_calls"`
	ProbeCalls        int     `json:"probe_calls"`
	Errors            int     `json:"errors"`
	CostUSD           float64 `json:"cost_usd"`
	ForegroundCostUSD float64 `json:"foreground_cost_usd"`
	BackgroundCostUSD float64 `json:"background_cost_usd"`
	PromptTokens      int     `json:"prompt_tokens"`
	CachedTokens      int     `json:"cached_tokens"`
	CompletionTokens  int     `json:"completion_tokens"`
	ReasoningTokens   int     `json:"reasoning_tokens"`
	P50MS             int64   `json:"p50_ms"`
	P95MS             int64   `json:"p95_ms"`
}

// Insight highlights an actionable cost, latency, cache, or reliability optimization finding.
type Insight struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Module   string `json:"module,omitempty"`
	Stream   string `json:"stream,omitempty"`
	Model    string `json:"model,omitempty"`
}

// SubsystemHealth describes the operational health of one inference-related subsystem.
type SubsystemHealth struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Metric string `json:"metric,omitempty"`
}

// OperationalHealth captures the live operational state of inference and background workers.
type OperationalHealth struct {
	Status             string            `json:"status"`
	Summary            string            `json:"summary"`
	AssistantReachable bool              `json:"assistant_reachable"`
	AssistantError     string            `json:"assistant_error,omitempty"`
	DailySpendUSD      float64           `json:"daily_spend_usd"`
	DailySoftCapUSD    float64           `json:"daily_soft_cap_usd"`
	ActiveRuns         int               `json:"active_runs"`
	Subsystems         []SubsystemHealth `json:"subsystems"`
}

// FilterOptions lists available filter values present in the selected time window.
type FilterOptions struct {
	Modules []string `json:"modules"`
	Streams []string `json:"streams"`
	Models  []string `json:"models"`
}

// Dashboard is the full response payload for GET /v1/telemetry/inference.
type Dashboard struct {
	Window        string            `json:"window"`
	Since         string            `json:"since"`
	GeneratedAt   string            `json:"generated_at"`
	Truncated     bool              `json:"truncated"`
	TotalScanned  int               `json:"total_scanned"`
	Totals        MetricGroup       `json:"totals"`
	Lanes         []LaneProfile     `json:"lanes"`
	Modules       []ModuleProfile   `json:"modules"`
	Streams       []StreamProfile   `json:"streams"`
	Models        []ModelProfile    `json:"models"`
	Timeline      []TimelineBucket  `json:"timeline"`
	Insights      []Insight         `json:"insights"`
	Health        OperationalHealth `json:"health"`
	Filters       FilterOptions     `json:"filters"`
	RecentCalls   []InferenceCall   `json:"recent_calls"`
	SlowestCalls  []InferenceCall   `json:"slowest_calls"`
	FailedCalls   []InferenceCall   `json:"failed_calls"`
	FallbackCalls []InferenceCall   `json:"fallback_calls"`
}

// ParseWindow resolves a window string into a canonical label, total duration, and chart bucket duration.
func ParseWindow(raw string) (string, time.Duration, time.Duration) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h":
		return "1h", time.Hour, 5 * time.Minute
	case "6h":
		return "6h", 6 * time.Hour, 30 * time.Minute
	case "7d":
		return "7d", 7 * 24 * time.Hour, 6 * time.Hour
	case "30d":
		return "30d", 30 * 24 * time.Hour, 24 * time.Hour
	default:
		return "24h", 24 * time.Hour, time.Hour
	}
}

func roundUSD(v float64) float64 {
	return math.Round(v*1_000_000) / 1_000_000
}

func sanitizeCallRecord(c InferenceCall) InferenceCall {
	c.Source = cmp.Or(strings.TrimSpace(c.Source), "assistant")
	c.Lane = cmp.Or(strings.ToLower(strings.TrimSpace(c.Lane)), "background")
	c.Module = cmp.Or(strings.TrimSpace(c.Module), "assistant")
	c.Stream = cmp.Or(strings.TrimSpace(c.Stream), c.Module+".call")
	c.CallKind = cmp.Or(strings.TrimSpace(c.CallKind), "complete_text")
	c.Provider = cmp.Or(strings.TrimSpace(c.Provider), "openrouter")
	c.UpstreamProvider = strings.TrimSpace(c.UpstreamProvider)
	c.Model = cmp.Or(strings.TrimSpace(c.Model), "unknown")
	c.Status = cmp.Or(strings.ToLower(strings.TrimSpace(c.Status)), "ok")
	c.ErrorText = strings.TrimSpace(c.ErrorText)
	c.DurationMS = max(c.DurationMS, 0)
	c.TTFTMS = max(c.TTFTMS, 0)
	c.PromptTokens = max(c.PromptTokens, 0)
	c.CachedTokens = max(c.CachedTokens, 0)
	c.CompletionTokens = max(c.CompletionTokens, 0)
	c.ReasoningTokens = max(c.ReasoningTokens, 0)
	c.CostUSD = max(c.CostUSD, 0.0)
	return c
}

type metricAcc struct {
	calls            int
	okCalls          int
	errorCalls       int
	timeoutCalls     int
	canceledCalls    int
	fallbackCalls    int
	localCalls       int
	costUSD          float64
	promptTokens     int
	cachedTokens     int
	completionTokens int
	reasoningTokens  int
	totalDurationMS  int64
	maxMS            int64
	durations        []int64
	ttfts            []int64
	streamCompTokens int
	streamGenMS      int64
	lastCallAt       string
	lastErrorAt      string
	lastError        string
	modelCounts      map[string]int
}

func (a *metricAcc) add(c InferenceCall) {
	a.calls++
	switch c.Status {
	case "ok":
		a.okCalls++
	case "timeout":
		a.timeoutCalls++
	case "canceled":
		a.canceledCalls++
	default:
		a.errorCalls++
	}
	if c.Status != "ok" && c.Status != "canceled" && c.CreatedAt >= a.lastErrorAt {
		a.lastErrorAt = c.CreatedAt
		a.lastError = cmp.Or(c.ErrorText, c.Status)
	}
	if c.IsFallback {
		a.fallbackCalls++
	}
	if c.IsLocal {
		a.localCalls++
	}
	a.costUSD += c.CostUSD
	a.promptTokens += c.PromptTokens
	a.cachedTokens += c.CachedTokens
	a.completionTokens += c.CompletionTokens
	a.reasoningTokens += c.ReasoningTokens
	a.totalDurationMS += c.DurationMS
	if c.DurationMS > a.maxMS {
		a.maxMS = c.DurationMS
	}
	a.durations = append(a.durations, c.DurationMS)
	if c.TTFTMS > 0 {
		a.ttfts = append(a.ttfts, c.TTFTMS)
	}
	if c.CallKind == "stream_chat" && c.Status == "ok" && c.CompletionTokens > 0 && c.DurationMS > c.TTFTMS {
		a.streamCompTokens += c.CompletionTokens
		a.streamGenMS += c.DurationMS - c.TTFTMS
	}
	if c.CreatedAt > a.lastCallAt {
		a.lastCallAt = c.CreatedAt
	}
	if a.modelCounts == nil {
		a.modelCounts = make(map[string]int)
	}
	a.modelCounts[c.Model]++
}

func (a *metricAcc) finalize(totalCost float64) MetricGroup {
	g := MetricGroup{
		Calls:            a.calls,
		OKCalls:          a.okCalls,
		ErrorCalls:       a.errorCalls,
		TimeoutCalls:     a.timeoutCalls,
		CanceledCalls:    a.canceledCalls,
		FallbackCalls:    a.fallbackCalls,
		LocalCalls:       a.localCalls,
		CostUSD:          roundUSD(a.costUSD),
		PromptTokens:     a.promptTokens,
		CachedTokens:     a.cachedTokens,
		CompletionTokens: a.completionTokens,
		ReasoningTokens:  a.reasoningTokens,
		MaxMS:            a.maxMS,
	}
	if a.calls > 0 {
		failures := a.errorCalls + a.timeoutCalls
		g.ErrorRatePct = roundPct(float64(failures) * 100 / float64(a.calls))
		g.AvgCostUSD = roundUSD(a.costUSD / float64(a.calls))
		g.AvgDurationMS = a.totalDurationMS / int64(a.calls)
	}
	if totalCost > 0 {
		g.CostSharePct = roundPct(a.costUSD * 100 / totalCost)
	}
	if a.promptTokens > 0 {
		g.CacheHitPct = roundPct(min(float64(a.cachedTokens)*100/float64(a.promptTokens), 100))
	}
	if len(a.durations) > 0 {
		sorted := slices.Clone(a.durations)
		slices.Sort(sorted)
		g.P50MS = percentileSorted(sorted, 0.50)
		g.P95MS = percentileSorted(sorted, 0.95)
		g.P99MS = percentileSorted(sorted, 0.99)
	}
	if len(a.ttfts) > 0 {
		sorted := slices.Clone(a.ttfts)
		slices.Sort(sorted)
		g.TTFTP50MS = percentileSorted(sorted, 0.50)
		g.TTFTP95MS = percentileSorted(sorted, 0.95)
	}
	if a.streamGenMS > 0 && a.streamCompTokens > 0 {
		g.TokensPerSec = math.Round(float64(a.streamCompTokens)*1000/float64(a.streamGenMS)*10) / 10
	}
	return g
}

func (a *metricAcc) topModel() string {
	best := ""
	bestCount := -1
	for m, cnt := range a.modelCounts {
		if cnt > bestCount || (cnt == bestCount && m < best) {
			best = m
			bestCount = cnt
		}
	}
	return best
}

func percentileSorted(sorted []int64, q float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	idx = max(0, min(idx, len(sorted)-1))
	return sorted[idx]
}

// BuildDashboard aggregates raw InferenceCall records into profiling tables, timeline, insights, and call lists.
func BuildDashboard(allCalls []InferenceCall, opts QueryOpts) Dashboard {
	now := opts.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	winLabel, winDur, bucketDur := ParseWindow(opts.Window)
	sinceTime := now.Add(-winDur)

	normalized := make([]InferenceCall, 0, len(allCalls))
	for _, c := range allCalls {
		normalized = append(normalized, sanitizeCallRecord(c))
	}

	filters := collectFilterOptions(normalized)
	filtered := filterCalls(normalized, opts)

	var totalAcc metricAcc
	for _, c := range filtered {
		totalAcc.add(c)
	}
	totals := totalAcc.finalize(totalAcc.costUSD)
	if totalAcc.costUSD > 0 {
		totals.CostSharePct = 100
	}

	lanes := buildLaneProfiles(filtered, totalAcc.costUSD)
	modules := buildModuleProfiles(filtered, totalAcc.costUSD)
	streams := buildStreamProfiles(filtered, totalAcc.costUSD)
	models := buildModelProfiles(filtered, totalAcc.costUSD)
	timeline := buildTimeline(filtered, sinceTime, now, bucketDur)
	recentCalls, slowestCalls, failedCalls, fallbackCalls := buildCallLists(filtered)
	insights := buildInsights(totals, lanes, streams, models, filtered)

	return Dashboard{
		Window:       winLabel,
		Since:        sinceTime.Format(time.RFC3339),
		GeneratedAt:  now.Format(time.RFC3339),
		Truncated:    opts.Truncated,
		TotalScanned: len(normalized),
		Totals:       totals,
		Lanes:        lanes,
		Modules:      modules,
		Streams:      streams,
		Models:       models,
		Timeline:     timeline,
		Insights:     insights,
		Health: OperationalHealth{
			Status:     "healthy",
			Subsystems: []SubsystemHealth{},
		},
		Filters:       filters,
		RecentCalls:   recentCalls,
		SlowestCalls:  slowestCalls,
		FailedCalls:   failedCalls,
		FallbackCalls: fallbackCalls,
	}
}

func collectFilterOptions(calls []InferenceCall) FilterOptions {
	modSet := make(map[string]struct{})
	strSet := make(map[string]struct{})
	modelSet := make(map[string]struct{})
	for _, c := range calls {
		modSet[c.Module] = struct{}{}
		strSet[c.Stream] = struct{}{}
		modelSet[c.Model] = struct{}{}
	}
	return FilterOptions{
		Modules: sortedKeys(modSet),
		Streams: sortedKeys(strSet),
		Models:  sortedKeys(modelSet),
	}
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		if k != "" {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func filterCalls(calls []InferenceCall, opts QueryOpts) []InferenceCall {
	lane := strings.ToLower(strings.TrimSpace(opts.Lane))
	mod := strings.TrimSpace(opts.Module)
	stream := strings.TrimSpace(opts.Stream)
	model := strings.TrimSpace(opts.Model)
	status := strings.ToLower(strings.TrimSpace(opts.Status))
	if lane == "all" {
		lane = ""
	}
	if status == "all" {
		status = ""
	}

	out := make([]InferenceCall, 0, len(calls))
	for _, c := range calls {
		if lane != "" && c.Lane != lane {
			continue
		}
		if mod != "" && c.Module != mod {
			continue
		}
		if stream != "" && c.Stream != stream {
			continue
		}
		if model != "" && c.Model != model {
			continue
		}
		if status != "" && !matchesStatusFilter(c.Status, status) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func matchesStatusFilter(actual, filter string) bool {
	if filter == "failed" || filter == "errors" {
		return actual != "ok"
	}
	return actual == filter
}

func buildLaneProfiles(calls []InferenceCall, totalCost float64) []LaneProfile {
	accs := map[string]*metricAcc{
		"foreground": {},
		"background": {},
		"probe":      {},
	}
	for _, c := range calls {
		acc, ok := accs[c.Lane]
		if !ok {
			acc = &metricAcc{}
			accs[c.Lane] = acc
		}
		acc.add(c)
	}
	order := []string{"foreground", "background", "probe"}
	out := make([]LaneProfile, 0, len(order))
	for _, lane := range order {
		out = append(out, LaneProfile{
			Lane:        lane,
			MetricGroup: accs[lane].finalize(totalCost),
		})
	}
	return out
}

func buildModuleProfiles(calls []InferenceCall, totalCost float64) []ModuleProfile {
	type modEntry struct {
		acc     metricAcc
		streams map[string]struct{}
	}
	byMod := make(map[string]*modEntry)
	for _, c := range calls {
		entry, ok := byMod[c.Module]
		if !ok {
			entry = &modEntry{streams: make(map[string]struct{})}
			byMod[c.Module] = entry
		}
		entry.acc.add(c)
		entry.streams[c.Stream] = struct{}{}
	}
	out := make([]ModuleProfile, 0, len(byMod))
	for mod, entry := range byMod {
		out = append(out, ModuleProfile{
			Module:      mod,
			StreamCount: len(entry.streams),
			TopModel:    entry.acc.topModel(),
			LastCallAt:  entry.acc.lastCallAt,
			LastError:   entry.acc.lastError,
			MetricGroup: entry.acc.finalize(totalCost),
		})
	}
	slices.SortFunc(out, func(a, b ModuleProfile) int {
		if d := cmp.Compare(b.CostUSD, a.CostUSD); d != 0 {
			return d
		}
		if d := cmp.Compare(b.Calls, a.Calls); d != 0 {
			return d
		}
		return cmp.Compare(a.Module, b.Module)
	})
	return out
}

func buildStreamProfiles(calls []InferenceCall, totalCost float64) []StreamProfile {
	type streamKey struct {
		module string
		stream string
	}
	type streamEntry struct {
		acc        metricAcc
		laneCounts map[string]int
		kindCounts map[string]int
	}
	byStream := make(map[streamKey]*streamEntry)
	for _, c := range calls {
		k := streamKey{module: c.Module, stream: c.Stream}
		entry, ok := byStream[k]
		if !ok {
			entry = &streamEntry{
				laneCounts: make(map[string]int),
				kindCounts: make(map[string]int),
			}
			byStream[k] = entry
		}
		entry.acc.add(c)
		entry.laneCounts[c.Lane]++
		entry.kindCounts[c.CallKind]++
	}
	out := make([]StreamProfile, 0, len(byStream))
	for k, entry := range byStream {
		out = append(out, StreamProfile{
			Module:      k.module,
			Stream:      k.stream,
			Lane:        dominantMapKey(entry.laneCounts),
			CallKind:    dominantMapKey(entry.kindCounts),
			TopModel:    entry.acc.topModel(),
			LastCallAt:  entry.acc.lastCallAt,
			LastError:   entry.acc.lastError,
			MetricGroup: entry.acc.finalize(totalCost),
		})
	}
	slices.SortFunc(out, func(a, b StreamProfile) int {
		if d := cmp.Compare(b.CostUSD, a.CostUSD); d != 0 {
			return d
		}
		if d := cmp.Compare(b.Calls, a.Calls); d != 0 {
			return d
		}
		return cmp.Compare(a.Stream, b.Stream)
	})
	return out
}

func buildModelProfiles(calls []InferenceCall, totalCost float64) []ModelProfile {
	type modelEntry struct {
		acc       metricAcc
		providers map[string]int
		upstreams map[string]struct{}
		isLocal   bool
	}
	byModel := make(map[string]*modelEntry)
	for _, c := range calls {
		entry, ok := byModel[c.Model]
		if !ok {
			entry = &modelEntry{
				providers: make(map[string]int),
				upstreams: make(map[string]struct{}),
			}
			byModel[c.Model] = entry
		}
		entry.acc.add(c)
		entry.providers[c.Provider]++
		if c.UpstreamProvider != "" {
			entry.upstreams[c.UpstreamProvider] = struct{}{}
		}
		if c.IsLocal {
			entry.isLocal = true
		}
	}
	out := make([]ModelProfile, 0, len(byModel))
	for model, entry := range byModel {
		out = append(out, ModelProfile{
			Model:             model,
			Provider:          dominantMapKey(entry.providers),
			UpstreamProviders: sortedKeys(entry.upstreams),
			IsLocal:           entry.isLocal,
			LastCallAt:        entry.acc.lastCallAt,
			LastError:         entry.acc.lastError,
			MetricGroup:       entry.acc.finalize(totalCost),
		})
	}
	slices.SortFunc(out, func(a, b ModelProfile) int {
		if d := cmp.Compare(b.CostUSD, a.CostUSD); d != 0 {
			return d
		}
		if d := cmp.Compare(b.Calls, a.Calls); d != 0 {
			return d
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return out
}

func dominantMapKey(counts map[string]int) string {
	best := ""
	bestN := -1
	for k, n := range counts {
		if n > bestN || (n == bestN && k < best) {
			best = k
			bestN = n
		}
	}
	return best
}

func buildTimeline(calls []InferenceCall, sinceTime, now time.Time, bucketDur time.Duration) []TimelineBucket {
	alignedStart := sinceTime.Truncate(bucketDur)
	alignedEnd := now.Truncate(bucketDur)
	count := min(max(int(alignedEnd.Sub(alignedStart)/bucketDur)+1, 1), 120)

	buckets := make([]TimelineBucket, count)
	durs := make([][]int64, count)
	for i := range count {
		buckets[i].Timestamp = alignedStart.Add(time.Duration(i) * bucketDur).UTC().Format(time.RFC3339)
	}

	for _, c := range calls {
		ts, err := time.Parse(time.RFC3339Nano, c.CreatedAt)
		if err != nil {
			continue
		}
		idx := int(ts.UTC().Sub(alignedStart) / bucketDur)
		if idx < 0 || idx >= count {
			continue
		}
		b := &buckets[idx]
		b.Calls++
		b.CostUSD += c.CostUSD
		b.PromptTokens += c.PromptTokens
		b.CachedTokens += c.CachedTokens
		b.CompletionTokens += c.CompletionTokens
		b.ReasoningTokens += c.ReasoningTokens
		switch c.Lane {
		case "foreground":
			b.ForegroundCalls++
			b.ForegroundCostUSD += c.CostUSD
		case "probe":
			b.ProbeCalls++
		default:
			b.BackgroundCalls++
			b.BackgroundCostUSD += c.CostUSD
		}
		if c.Status != "ok" && c.Status != "canceled" {
			b.Errors++
		}
		durs[idx] = append(durs[idx], c.DurationMS)
	}

	for i := range buckets {
		buckets[i].CostUSD = roundUSD(buckets[i].CostUSD)
		buckets[i].ForegroundCostUSD = roundUSD(buckets[i].ForegroundCostUSD)
		buckets[i].BackgroundCostUSD = roundUSD(buckets[i].BackgroundCostUSD)
		if len(durs[i]) > 0 {
			slices.Sort(durs[i])
			buckets[i].P50MS = percentileSorted(durs[i], 0.50)
			buckets[i].P95MS = percentileSorted(durs[i], 0.95)
		}
	}
	return buckets
}

func buildCallLists(calls []InferenceCall) (recent, slowest, failed, fallbacks []InferenceCall) {
	byRecent := slices.Clone(calls)
	slices.SortFunc(byRecent, func(a, b InferenceCall) int {
		if d := cmp.Compare(b.CreatedAt, a.CreatedAt); d != 0 {
			return d
		}
		return cmp.Compare(b.ID, a.ID)
	})

	recentLimit := min(len(byRecent), 60)
	recent = slices.Clone(byRecent[:recentLimit])

	failed = make([]InferenceCall, 0, 30)
	fallbacks = make([]InferenceCall, 0, 30)
	for _, c := range byRecent {
		if c.Status != "ok" && len(failed) < 30 {
			failed = append(failed, c)
		}
		if c.IsFallback && len(fallbacks) < 30 {
			fallbacks = append(fallbacks, c)
		}
	}

	bySlow := slices.Clone(calls)
	slices.SortFunc(bySlow, func(a, b InferenceCall) int {
		if d := cmp.Compare(b.DurationMS, a.DurationMS); d != 0 {
			return d
		}
		return cmp.Compare(b.CreatedAt, a.CreatedAt)
	})
	slowLimit := min(len(bySlow), 20)
	slowest = slices.Clone(bySlow[:slowLimit])
	return recent, slowest, failed, fallbacks
}
