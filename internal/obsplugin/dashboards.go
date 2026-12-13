package obsplugin

func buildMachinesDashboard() map[string]any {
	vars := []dashVarSpec{
		{Name: "device", DisplayName: "Device", LabelName: "device", Matcher: "fleet_machine_cpu_pct"},
	}
	return assembleDashboard("machines", "Fleet Machines", "6h", vars, []dashPanelSpec{
		// Row 1: KPI summary stats (y=0, h=4)
		{Key: "kpi_fleet_rss", Title: "Fleet RSS", Kind: panelStat, Query: `sum(fleet_machine_fleet_rss_bytes{device=~"$device"})`, Unit: unitBytes, X: 0, Y: 0, W: 4, H: 4},
		{Key: "kpi_browser_rss", Title: "Browser RSS", Kind: panelStat, Query: `sum(fleet_browser_rss_bytes{device=~"$device"})`, Unit: unitBytes, X: 4, Y: 0, W: 4, H: 4},
		{Key: "kpi_fleet_procs", Title: "Fleet Processes", Kind: panelStat, Query: `sum(fleet_machine_fleet_process_count{device=~"$device"})`, X: 8, Y: 0, W: 4, H: 4},
		{Key: "kpi_orphans", Title: "Orphan Processes", Kind: panelStat, Query: `sum(fleet_machine_orphan_count{device=~"$device"})`, X: 12, Y: 0, W: 4, H: 4},
		{Key: "kpi_binaries", Title: "Fleet Binaries", Kind: panelStat, Query: `sum(fleet_machine_fleet_binary_count{device=~"$device"})`, X: 16, Y: 0, W: 4, H: 4},
		{Key: "kpi_uptime", Title: "Host Uptime", Kind: panelStat, Query: `min(fleet_machine_uptime_seconds{device=~"$device"})`, Unit: unitSeconds, X: 20, Y: 0, W: 4, H: 4},

		// Row 2: CPU & Load (y=4, h=7)
		{
			Key: "cpu_split", Title: "Host vs Fleet & Browser CPU %", Kind: panelTimeSeries, Unit: unitPercent, X: 0, Y: 4, W: 14, H: 7,
			Queries: []dashQuerySpec{
				{Query: `fleet_machine_cpu_pct{device=~"$device"}`, SeriesNameFormat: "{{device}} host cpu%"},
				{Query: `fleet_machine_fleet_cpu_host_pct{device=~"$device"}`, SeriesNameFormat: "{{device}} fleet cpu%"},
				{Query: `fleet_browser_cpu_pct{device=~"$device"}`, SeriesNameFormat: "{{device}} browser cpu%"},
			},
		},
		{
			Key: "load_avg", Title: "Load Averages (1m / 5m / 15m)", Kind: panelTimeSeries, X: 14, Y: 4, W: 10, H: 7,
			Queries: []dashQuerySpec{
				{Query: `fleet_machine_load1{device=~"$device"}`, SeriesNameFormat: "{{device}} load1"},
				{Query: `fleet_machine_load5{device=~"$device"}`, SeriesNameFormat: "{{device}} load5"},
				{Query: `fleet_machine_load15{device=~"$device"}`, SeriesNameFormat: "{{device}} load15"},
			},
		},

		// Row 3: Memory & Swap (y=11, h=7)
		{
			Key: "mem_pct", Title: "Host vs Fleet Memory %", Kind: panelTimeSeries, Unit: unitPercent, X: 0, Y: 11, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: `fleet_machine_mem_used_pct{device=~"$device"}`, SeriesNameFormat: "{{device}} host mem%"},
				{Query: `fleet_machine_fleet_mem_pct{device=~"$device"}`, SeriesNameFormat: "{{device}} fleet mem%"},
			},
		},
		{
			Key: "mem_bytes", Title: "Memory Footprint & Swap (Bytes)", Kind: panelTimeSeries, Unit: unitBytes, X: 12, Y: 11, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: `fleet_machine_mem_used_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}} host used"},
				{Query: `fleet_machine_fleet_rss_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}} fleet rss"},
				{Query: `fleet_browser_rss_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}} browser rss"},
				{Query: `fleet_machine_swap_used_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}} swap used"},
			},
		},

		// Row 4: Fleet Processes & Top Host Processes (y=18, h=7)
		{Key: "proc_rss", Title: "Fleet Process RSS by Role", Kind: panelTimeSeries, Query: `fleet_process_rss_bytes{device=~"$device"}`, Unit: unitBytes, X: 0, Y: 18, W: 8, H: 7},
		{Key: "proc_cpu", Title: "Fleet Process CPU % by Role", Kind: panelTimeSeries, Query: `fleet_process_cpu_pct{device=~"$device"}`, Unit: unitPercent, X: 8, Y: 18, W: 8, H: 7},
		{Key: "proc_cnt", Title: "Fleet Process Count by Role", Kind: panelTimeSeries, Query: `fleet_process_count{device=~"$device"}`, X: 16, Y: 18, W: 8, H: 7},

		// Row 5: Top Non-Fleet Host Processes & Go Runtime (y=25, h=7)
		{Key: "top_host_rss", Title: "Top Non-Fleet Host Processes (RSS)", Kind: panelBar, Query: `fleet_host_top_process_rss_bytes{device=~"$device"}`, Unit: unitBytes, X: 0, Y: 25, W: 8, H: 7},
		{Key: "go_goroutines", Title: "Go Runtime Goroutines", Kind: panelTimeSeries, Query: `fleet_go_goroutines{device=~"$device"}`, X: 8, Y: 25, W: 8, H: 7},
		{
			Key: "go_mem", Title: "Go Runtime Heap & Sys (Bytes)", Kind: panelTimeSeries, Unit: unitBytes, X: 16, Y: 25, W: 8, H: 7,
			Queries: []dashQuerySpec{
				{Query: `fleet_go_heap_alloc_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}}/{{daemon}} heap alloc"},
				{Query: `fleet_go_heap_inuse_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}}/{{daemon}} heap inuse"},
				{Query: `fleet_go_sys_bytes{device=~"$device"}`, SeriesNameFormat: "{{device}}/{{daemon}} sys"},
			},
		},

		// Row 6: Disk & Network (y=32, h=6)
		{Key: "disk", Title: "Disk Used %", Kind: panelTimeSeries, Query: `fleet_machine_disk_used_pct{device=~"$device"}`, Unit: unitPercent, X: 0, Y: 32, W: 12, H: 6},
		{
			Key: "net", Title: "Host Network Rx vs Tx Bytes/s", Kind: panelTimeSeries, Unit: unitBytesPerSec, X: 12, Y: 32, W: 12, H: 6,
			Queries: []dashQuerySpec{
				{Query: `rate(fleet_machine_net_rx_bytes_total{device=~"$device"}[5m])`, SeriesNameFormat: "{{device}} rx"},
				{Query: `rate(fleet_machine_net_tx_bytes_total{device=~"$device"}[5m])`, SeriesNameFormat: "{{device}} tx"},
			},
		},

		// Row 7: Orphan Process Alerts (y=38, h=7)
		{Key: "orphan_logs", Title: "Orphan Process Alerts", LogsQL: "source:machine_orphan", X: 0, Y: 38, W: 24, H: 7},
	})
}

func buildInferenceDashboard() map[string]any {
	vars := []dashVarSpec{
		{Name: "lane", DisplayName: "Lane", LabelName: "lane", Matcher: "fleet_inference_calls_total"},
		{Name: "module", DisplayName: "Module", LabelName: "module", Matcher: "fleet_inference_calls_total"},
		{Name: "model", DisplayName: "Model", LabelName: "model", Matcher: "fleet_inference_calls_total"},
	}
	f := `lane=~"$lane",module=~"$module",model=~"$model"`
	return assembleDashboard("inference", "Fleet Inference & Cost", "24h", vars, []dashPanelSpec{
		// Row 1: 24h KPI Summary Stats (y=0, h=4)
		{Key: "kpi_spend", Title: "24h Total Spend", Kind: panelStat, Query: `sum(increase(fleet_inference_cost_usd_total{` + f + `}[24h]))`, Unit: unitUSD, X: 0, Y: 0, W: 4, H: 4},
		{Key: "kpi_calls", Title: "24h Total Calls", Kind: panelStat, Query: `sum(increase(fleet_inference_calls_total{` + f + `}[24h]))`, X: 4, Y: 0, W: 4, H: 4},
		{Key: "kpi_err_pct", Title: "24h Error Rate %", Kind: panelStat, Query: `100 * sum(increase(fleet_inference_errors_total{` + f + `}[24h])) / clamp_min(sum(increase(fleet_inference_calls_total{` + f + `}[24h])), 1)`, Unit: unitPercent, X: 8, Y: 0, W: 4, H: 4},
		{Key: "kpi_cache_pct", Title: "24h Prompt Cache Hit %", Kind: panelStat, Query: `100 * sum(increase(fleet_inference_tokens_total{` + f + `,token_type="cached"}[24h])) / clamp_min(sum(increase(fleet_inference_tokens_total{` + f + `,token_type="prompt"}[24h])), 1)`, Unit: unitPercent, X: 12, Y: 0, W: 4, H: 4},
		{Key: "kpi_local_pct", Title: "24h Local Call Share %", Kind: panelStat, Query: `100 * sum(increase(fleet_inference_calls_total{` + f + `,is_local="true"}[24h])) / clamp_min(sum(increase(fleet_inference_calls_total{` + f + `}[24h])), 1)`, Unit: unitPercent, X: 16, Y: 0, W: 4, H: 4},
		{Key: "kpi_fallbacks", Title: "24h Fallback Calls", Kind: panelStat, Query: `sum(increase(fleet_inference_calls_total{` + f + `,is_fallback="true"}[24h]))`, X: 20, Y: 0, W: 4, H: 4},

		// Row 2: Spend Breakdowns (y=4, h=7)
		{Key: "spend_model", Title: "24h Spend by Model (USD)", Kind: panelBar, Query: `sum by (model) (increase(fleet_inference_cost_usd_total{` + f + `}[24h]))`, Unit: unitUSD, X: 0, Y: 4, W: 8, H: 7},
		{Key: "spend_lane", Title: "24h Spend by Lane & Module (USD)", Kind: panelBar, Query: `sum by (lane, module) (increase(fleet_inference_cost_usd_total{` + f + `}[24h]))`, Unit: unitUSD, X: 8, Y: 4, W: 8, H: 7},
		{Key: "spend_stream", Title: "24h Spend by Stream (USD)", Kind: panelBar, Query: `sum by (module, stream) (increase(fleet_inference_cost_usd_total{` + f + `}[24h]))`, Unit: unitUSD, X: 16, Y: 4, W: 8, H: 7},

		// Row 3: Call Volume & Reliability (y=11, h=7)
		{Key: "calls", Title: "Call Rate by Lane & Stream", Kind: panelTimeSeries, Query: `sum by (lane, stream) (rate(fleet_inference_calls_total{` + f + `}[5m]))`, X: 0, Y: 11, W: 8, H: 7},
		{Key: "locality", Title: "Local vs Cloud & Fallback Calls/s", Kind: panelTimeSeries, Query: `sum by (is_local, is_fallback) (rate(fleet_inference_calls_total{` + f + `}[5m]))`, X: 8, Y: 11, W: 8, H: 7},
		{Key: "errors", Title: "Errors & Timeouts/s by Module & Status", Kind: panelTimeSeries, Query: `sum by (module, status) (rate(fleet_inference_errors_total{` + f + `}[5m]))`, X: 16, Y: 11, W: 8, H: 7},

		// Row 4: Latency & TTFT Percentiles (y=18, h=7)
		{
			Key: "latency_pcts", Title: "Call Latency P50 / P95 / P99 (ms)", Kind: panelTimeSeries, Unit: unitMilliseconds, X: 0, Y: 18, W: 8, H: 7,
			Queries: []dashQuerySpec{
				{Query: `histogram_quantile(0.50, sum by (le) (rate(fleet_inference_duration_ms_bucket{` + f + `}[5m])))`, SeriesNameFormat: "p50"},
				{Query: `histogram_quantile(0.95, sum by (le) (rate(fleet_inference_duration_ms_bucket{` + f + `}[5m])))`, SeriesNameFormat: "p95"},
				{Query: `histogram_quantile(0.99, sum by (le) (rate(fleet_inference_duration_ms_bucket{` + f + `}[5m])))`, SeriesNameFormat: "p99"},
			},
		},
		{
			Key: "ttft_pcts", Title: "TTFT P50 / P95 (ms)", Kind: panelTimeSeries, Unit: unitMilliseconds, X: 8, Y: 18, W: 8, H: 7,
			Queries: []dashQuerySpec{
				{Query: `histogram_quantile(0.50, sum by (le) (rate(fleet_inference_ttft_ms_bucket{` + f + `}[5m])))`, SeriesNameFormat: "ttft p50"},
				{Query: `histogram_quantile(0.95, sum by (le) (rate(fleet_inference_ttft_ms_bucket{` + f + `}[5m])))`, SeriesNameFormat: "ttft p95"},
			},
		},
		{Key: "p95_model", Title: "P95 Latency by Model (ms)", Kind: panelBar, Query: `histogram_quantile(0.95, sum by (model, le) (rate(fleet_inference_duration_ms_bucket{` + f + `}[1h])))`, Unit: unitMilliseconds, X: 16, Y: 18, W: 8, H: 7},

		// Row 5: Tokens, Cache Efficiency & Output Throughput (y=25, h=7)
		{Key: "tokens", Title: "Tokens/s by Type", Kind: panelTimeSeries, Query: `sum by (token_type) (rate(fleet_inference_tokens_total{` + f + `}[5m]))`, X: 0, Y: 25, W: 8, H: 7},
		{Key: "cache_module", Title: "Prompt Cache Hit % by Module (24h)", Kind: panelBar, Query: `100 * sum by (module) (increase(fleet_inference_tokens_total{` + f + `,token_type="cached"}[24h])) / clamp_min(sum by (module) (increase(fleet_inference_tokens_total{` + f + `,token_type="prompt"}[24h])), 1)`, Unit: unitPercent, X: 8, Y: 25, W: 8, H: 7},
		{Key: "tok_per_sec", Title: "Output Throughput by Model (tok/s)", Kind: panelBar, Query: `1000 * sum by (model) (rate(fleet_inference_tokens_total{` + f + `,token_type="completion"}[1h])) / clamp_min(sum by (model) (rate(fleet_inference_duration_ms_sum{` + f + `}[1h])), 1)`, X: 16, Y: 25, W: 8, H: 7},
	})
}

func buildCallsDashboard() map[string]any {
	return assembleDashboard("calls", "Inference Call Log", "24h", nil, []dashPanelSpec{
		{Key: "recent_calls", Title: "Recent Inference Calls", LogsQL: "source:inference_call", X: 0, Y: 0, W: 24, H: 10},
		{Key: "error_calls", Title: "Errors & Timeouts", LogsQL: "source:inference_call AND (status:error OR status:timeout OR status:canceled)", X: 0, Y: 10, W: 24, H: 7},
		{Key: "slow_calls", Title: "Slow Calls (>= 3000ms)", LogsQL: "source:inference_call AND duration_ms:>=3000", X: 0, Y: 17, W: 24, H: 7},
		{Key: "fallback_calls", Title: "Fallback Calls", LogsQL: "source:inference_call AND is_fallback:true", X: 0, Y: 24, W: 24, H: 6},
	})
}

func buildOpsDashboard() map[string]any {
	return assembleDashboard("ops", "Ops & Health", "6h", nil, []dashPanelSpec{
		// Row 1: Live KPI Stats (y=0, h=4)
		{Key: "asst_up", Title: "Assistant Reachable (1=up)", Kind: panelStat, Query: "fleet_assistant_reachable", X: 0, Y: 0, W: 6, H: 4},
		{Key: "asst_runs", Title: "Assistant Active Runs", Kind: panelStat, Query: "fleet_assistant_active_runs", X: 6, Y: 0, W: 6, H: 4},
		{Key: "nodes_online", Title: "Connected Nodes", Kind: panelStat, Query: "fleet_nodes_online", X: 12, Y: 0, W: 6, H: 4},
		{Key: "agents_wait", Title: "Waiting Agents", Kind: panelStat, Query: "fleet_agents_waiting", X: 18, Y: 0, W: 6, H: 4},

		// Row 2: Daily Spend Cap & Agent/Node Fleet (y=4, h=6)
		{
			Key: "spend_cap", Title: "Daily Spend vs Soft Cap (USD)", Kind: panelTimeSeries, Unit: unitUSD, X: 0, Y: 4, W: 12, H: 6,
			Queries: []dashQuerySpec{
				{Query: "fleet_assistant_daily_spend_usd", SeriesNameFormat: "daily spend"},
				{Query: "fleet_assistant_daily_cap_usd", SeriesNameFormat: "daily soft cap"},
			},
		},
		{
			Key: "agents_nodes", Title: "Live Agents & Connected Nodes", Kind: panelTimeSeries, X: 12, Y: 4, W: 12, H: 6,
			Queries: []dashQuerySpec{
				{Query: "fleet_agents_live", SeriesNameFormat: "agents live"},
				{Query: "fleet_agents_waiting", SeriesNameFormat: "agents waiting"},
				{Query: "fleet_nodes_online", SeriesNameFormat: "nodes online"},
				{Query: "fleet_nodes_total", SeriesNameFormat: "nodes total"},
			},
		},

		// Row 3: Memory Curator & Embedder (y=10, h=7)
		{
			Key: "curator", Title: "Memory Curator Queue & Failures", Kind: panelTimeSeries, X: 0, Y: 10, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: "fleet_curator_pending_jobs", SeriesNameFormat: "pending jobs"},
				{Query: "fleet_curator_failed_jobs", SeriesNameFormat: "failed jobs"},
			},
		},
		{
			Key: "embedder", Title: "Memory Embedder Embedded vs Pending", Kind: panelTimeSeries, X: 12, Y: 10, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: "fleet_embedder_embedded_count", SeriesNameFormat: "embedded"},
				{Query: "fleet_embedder_pending_count", SeriesNameFormat: "pending"},
				{Query: "fleet_embedder_total_count", SeriesNameFormat: "total"},
			},
		},

		// Row 4: Errors & Plugin Store Ops (y=17, h=6)
		{Key: "inf_err_rate", Title: "Inference Errors / sec", Kind: panelTimeSeries, Query: "sum by (module, status) (rate(fleet_inference_errors_total[5m]))", X: 0, Y: 17, W: 12, H: 6},
		{Key: "store_ops", Title: "Plugin Store Ops / sec", Kind: panelTimeSeries, Query: "sum by (plugin, action, status) (rate(fleet_plugin_store_ops_total[5m]))", X: 12, Y: 17, W: 12, H: 6},
	})
}

func buildTrafficDashboard() map[string]any {
	return assembleDashboard("traffic", "Fleet Ingress & Egress", "6h", nil, []dashPanelSpec{
		{Key: "http_reqs", Title: "HTTP Requests/s by Service & Status", Kind: panelTimeSeries, Query: "sum by (service, status_class) (rate(fleet_http_requests_total[5m]))", Unit: unitReqsPerSec, X: 0, Y: 0, W: 12, H: 7},
		{Key: "http_lat", Title: "HTTP Avg Request Latency (ms)", Kind: panelTimeSeries, Query: "1000 * sum by (service) (rate(fleet_http_request_duration_seconds_sum[5m])) / clamp_min(sum by (service) (rate(fleet_http_requests_total[5m])), 0.0001)", Unit: unitMilliseconds, X: 12, Y: 0, W: 12, H: 7},
		{
			Key: "http_io", Title: "HTTP Ingress vs Egress Bytes/s", Kind: panelTimeSeries, Unit: unitBytesPerSec, X: 0, Y: 7, W: 24, H: 7,
			Queries: []dashQuerySpec{
				{Query: "sum by (service) (rate(fleet_http_ingress_bytes_total[5m]))", SeriesNameFormat: "{{service}} ingress"},
				{Query: "sum by (service) (rate(fleet_http_egress_bytes_total[5m]))", SeriesNameFormat: "{{service}} egress"},
			},
		},
		{
			Key: "mesh_net", Title: "Nebula Mesh Rx vs Tx Bytes/s", Kind: panelTimeSeries, Unit: unitBytesPerSec, X: 0, Y: 14, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: "rate(fleet_machine_mesh_net_rx_bytes_total[5m])", SeriesNameFormat: "{{device}} mesh rx"},
				{Query: "rate(fleet_machine_mesh_net_tx_bytes_total[5m])", SeriesNameFormat: "{{device}} mesh tx"},
			},
		},
		{
			Key: "host_net", Title: "Host Rx vs Tx Bytes/s", Kind: panelTimeSeries, Unit: unitBytesPerSec, X: 12, Y: 14, W: 12, H: 7,
			Queries: []dashQuerySpec{
				{Query: "rate(fleet_machine_net_rx_bytes_total[5m])", SeriesNameFormat: "{{device}} host rx"},
				{Query: "rate(fleet_machine_net_tx_bytes_total[5m])", SeriesNameFormat: "{{device}} host tx"},
			},
		},
	})
}

func buildLogsDashboard() map[string]any {
	return assembleDashboard("logs", "Fleet Logs Explorer", "1h", nil, []dashPanelSpec{
		{Key: "all_logs", Title: "All Service & Plugin Logs", LogsQL: "*", X: 0, Y: 0, W: 24, H: 10},
		{Key: "error_logs", Title: "Errors & Warnings", LogsQL: "level:error OR level:warn", X: 0, Y: 10, W: 24, H: 7},
		{Key: "store_logs", Title: "Plugin Store Audit & Errors", LogsQL: "source:plugin_store", X: 0, Y: 17, W: 24, H: 6},
	})
}
