---
name: fleet-observability
description: >-
  Query Fleet host metrics, inference costs, HTTP/mesh ingress & egress, and
  centralized service/plugin logs via builtin:observability (VictoriaMetrics +
  VictoriaLogs MCP tools). Use when investigating CPU/memory usage, inference
  spend or latency, edge/plugin traffic, or searching service and plugin logs.
sync_to_fleet: true
fleet_delivery: disk
mcp_servers: [observability]
---

# Fleet Observability (MCP)

Query metrics and logs across Fleet hosts and plugins through `mcp__observability__*` without waking Perses.

## Available MCP Tools

- **`mcp__observability__query_metrics`**: `{query, start?, end?, step?}` — Run PromQL/MetricsQL instant or range queries against VictoriaMetrics.
- **`mcp__observability__list_metrics`**: `{match?, label?}` — List metric names (`label="__name__"`) or label values matching an optional selector.
- **`mcp__observability__query_logs`**: `{query, start?, end?, limit?}` — Run LogsQL queries against VictoriaLogs (default `limit` 50, max 500).
- **`mcp__observability__log_stats`**: `{start?, service?, plugin?}` — Summarize log volume by `service`, `plugin`, and `level`.
- **`mcp__observability__observability_status`**: Inspect VictoriaMetrics, VictoriaLogs, scale-to-zero Perses state, tailed logs, and scraped plugins.

## Fleet Metrics Reference

- **Machines & Host/Mesh Network**:
  - `fleet_machine_cpu_pct{device,os,arch}`, `fleet_machine_load1{device}`
  - `fleet_machine_mem_used_bytes{device}`, `fleet_machine_mem_total_bytes{device}`, `fleet_machine_mem_used_pct{device}`
  - `fleet_machine_disk_used_bytes{device}`, `fleet_machine_disk_total_bytes{device}`, `fleet_machine_disk_used_pct{device}`
  - `fleet_machine_net_rx_bytes_total{device}`, `fleet_machine_net_tx_bytes_total{device}`
  - `fleet_machine_mesh_net_rx_bytes_total{device}`, `fleet_machine_mesh_net_tx_bytes_total{device}`
  - `fleet_process_cpu_pct{device,role,category}`, `fleet_process_rss_bytes{device,role,category}`, `fleet_process_count{device,role,category}`
  - `fleet_go_goroutines{device,daemon}`, `fleet_go_heap_alloc_bytes{device,daemon}`
- **Inference & Cost**:
  - `fleet_inference_cost_usd_total{lane,module,stream,call_kind,model,provider,status,is_local,is_fallback}`
  - `fleet_inference_calls_total{...}`
  - `fleet_inference_tokens_total{...,token_type}` (`prompt|cached|completion|reasoning`)
  - `fleet_inference_errors_total{...}`, `fleet_inference_last_duration_ms{...}`, `fleet_inference_last_ttft_ms{...}`
- **Ops & Health**:
  - `fleet_assistant_reachable`, `fleet_assistant_active_runs`, `fleet_assistant_daily_spend_usd`, `fleet_assistant_daily_cap_usd`
  - `fleet_curator_enabled`, `fleet_curator_pending_jobs`, `fleet_curator_failed_jobs`
  - `fleet_embedder_enabled`, `fleet_embedder_embedded_count`, `fleet_embedder_pending_count`, `fleet_embedder_total_count`
- **Inference Call Log (VictoriaLogs)**:
  - Structured JSON logs with `source:inference_call` and fields `lane`, `module`, `stream`, `call_kind`, `model`, `provider`, `status`, `duration_ms`, `ttft_ms`, `prompt_tokens`, `completion_tokens`, `cost_usd`, `is_local`, `is_fallback`, `error_text`.
- **HTTP Edge & API Traffic**:
  - `fleet_http_requests_total{service,subdomain,method,status_class}`
  - `fleet_http_ingress_bytes_total{service,subdomain,method,status_class}`
  - `fleet_http_egress_bytes_total{service,subdomain,method,status_class}`
  - `fleet_http_request_duration_seconds_sum{service,subdomain,method,status_class}`
- **Plugin Store**:
  - `fleet_plugin_store_ops_total{plugin,collection,action,changed,status}`
  - `fleet_plugin_store_op_duration_seconds_sum{plugin,collection,action,status}`
- **Plugin Metrics**: Scraped plugin metrics carry `plugin="<name>"`.

## Common Query Recipes

- Top Fleet process RSS by role: `topk(10, fleet_process_rss_bytes)`
- Inference spend over 24h by model: `sum by (model) (increase(fleet_inference_cost_usd_total[24h]))`
- Edge/API egress rate by service: `sum by (service) (rate(fleet_http_egress_bytes_total[5m]))`
- Plugin Store no-op write churn: `sum by (plugin, collection, changed) (increase(fleet_plugin_store_ops_total[1h]))`
- Recent error logs across Fleet: `level:error` or `service:serve AND error` (with `start: "1h"`)
- Slowest inference calls: `source:inference_call | sort by (duration_ms) desc`
- Failed inference calls: `source:inference_call AND (status:error OR status:timeout)`
