import type { JsonObject } from './decode';
import type { BadgeVariant } from './types';

export type TelemetryWindow = '1h' | '6h' | '24h' | '7d' | '30d';

export const TELEMETRY_WINDOW_OPTIONS: readonly { id: TelemetryWindow; label: string }[] = [
  { id: '1h', label: '1h' },
  { id: '6h', label: '6h' },
  { id: '24h', label: '24h' },
  { id: '7d', label: '7d' },
  { id: '30d', label: '30d' },
];

export const TIMELINE_CHART_GEOMETRY = {
  svgW: 720,
  svgH: 190,
  padL: 8,
  padR: 8,
  padT: 14,
  padB: 26,
  plotW: 704,
  plotH: 150,
} as const;

export type LogsWindow = '15m' | '1h' | '6h' | '24h' | '7d';

export type TelemetryLaneFilter = '' | 'foreground' | 'background' | 'probe';

export type TelemetryTab =
  | 'inference'
  | 'calls'
  | 'machines'
  | 'ops'
  | 'traffic'
  | 'logs'
  | 'explorer';

export type ProfileSortKey = 'cost' | 'calls' | 'p95' | 'ttft' | 'cache' | 'errors' | 'tokens';

export interface InferenceMetricGroup {
  calls: number;
  ok_calls: number;
  error_calls: number;
  timeout_calls: number;
  canceled_calls: number;
  fallback_calls: number;
  local_calls: number;
  error_rate_pct: number;
  cost_usd: number;
  cost_share_pct: number;
  avg_cost_usd: number;
  prompt_tokens: number;
  cached_tokens: number;
  completion_tokens: number;
  reasoning_tokens: number;
  cache_hit_pct: number;
  avg_duration_ms: number;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
  max_ms: number;
  ttft_p50_ms: number;
  ttft_p95_ms: number;
  tokens_per_sec: number;
}

export interface LaneProfile extends InferenceMetricGroup {
  lane: string;
}

export interface ModuleProfile extends InferenceMetricGroup {
  module: string;
  stream_count: number;
  top_model: string;
  last_call_at?: string;
  last_error?: string;
}

export interface StreamProfile extends InferenceMetricGroup {
  module: string;
  stream: string;
  lane: string;
  call_kind: string;
  top_model: string;
  last_call_at?: string;
  last_error?: string;
}

export interface ModelProfile extends InferenceMetricGroup {
  model: string;
  provider: string;
  upstream_providers: string[];
  is_local: boolean;
  last_call_at?: string;
  last_error?: string;
}

export interface TimelineBucket {
  timestamp: string;
  calls: number;
  foreground_calls: number;
  background_calls: number;
  probe_calls: number;
  errors: number;
  cost_usd: number;
  foreground_cost_usd: number;
  background_cost_usd: number;
  prompt_tokens: number;
  cached_tokens: number;
  completion_tokens: number;
  reasoning_tokens: number;
  p50_ms: number;
  p95_ms: number;
}

export interface TelemetryInsight {
  severity: 'info' | 'warn' | 'danger';
  category: 'cost' | 'latency' | 'cache' | 'reliability';
  title: string;
  detail: string;
  module?: string;
  stream?: string;
  model?: string;
}

export interface SubsystemHealth {
  name: string;
  status: 'ok' | 'warn' | 'fail' | 'off';
  detail: string;
  metric?: string;
}

export interface OperationalHealth {
  status: 'healthy' | 'degraded' | 'unhealthy';
  summary: string;
  assistant_reachable: boolean;
  assistant_error?: string;
  daily_spend_usd: number;
  daily_soft_cap_usd: number;
  active_runs: number;
  subsystems: SubsystemHealth[];
}

export interface FilterOptions {
  modules: string[];
  streams: string[];
  models: string[];
}

export interface InferenceCallEntry {
  id?: number;
  source: string;
  created_at: string;
  lane: string;
  module: string;
  stream: string;
  call_kind: string;
  provider: string;
  upstream_provider?: string;
  model: string;
  channel_id?: string;
  topic_id?: string;
  round_num?: number;
  is_local: boolean;
  is_fallback?: boolean;
  status: string;
  http_status?: number;
  finish_reason?: string;
  error_text?: string;
  duration_ms: number;
  ttft_ms?: number;
  prompt_tokens: number;
  cached_tokens: number;
  completion_tokens: number;
  reasoning_tokens?: number;
  cost_usd: number;
}

export interface InferenceTelemetryDashboard {
  window: TelemetryWindow;
  since: string;
  generated_at: string;
  truncated: boolean;
  total_scanned: number;
  totals: InferenceMetricGroup;
  lanes: LaneProfile[];
  modules: ModuleProfile[];
  streams: StreamProfile[];
  models: ModelProfile[];
  timeline: TimelineBucket[];
  insights: TelemetryInsight[];
  health: OperationalHealth;
  filters: FilterOptions;
  recent_calls: InferenceCallEntry[];
  slowest_calls: InferenceCallEntry[];
  failed_calls: InferenceCallEntry[];
  fallback_calls?: InferenceCallEntry[];
}

export interface OpsTimelinePoint {
  timestamp: string;
  daily_spend_usd: number;
  daily_soft_cap_usd: number;
  agents_live: number;
  agents_waiting: number;
  nodes_online: number;
  nodes_total: number;
  curator_pending: number;
  curator_failed: number;
  embedder_embedded: number;
  embedder_pending: number;
  embedder_total: number;
  inference_err_rate: number;
  store_ops_rate: number;
  store_avg_latency_ms: number;
}

export interface OpsDashboard {
  window: TelemetryWindow;
  since: string;
  generated_at: string;
  health: OperationalHealth;
  timeline: OpsTimelinePoint[];
  failed_calls: InferenceCallEntry[];
}

export interface TrafficTotals {
  requests: number;
  error_rate_pct: number;
  avg_latency_ms: number;
  http_ingress_bytes: number;
  http_egress_bytes: number;
  mesh_rx_bytes_per_sec: number;
  mesh_tx_bytes_per_sec: number;
}

export interface TrafficEndpoint {
  service: string;
  subdomain: string;
  requests: number;
  errors_4xx_5xx: number;
  error_rate_pct: number;
  avg_latency_ms: number;
  ingress_bytes: number;
  egress_bytes: number;
}

export interface TrafficTimelinePoint {
  timestamp: string;
  requests_per_sec: number;
  errors_per_sec: number;
  avg_latency_ms: number;
  ingress_bytes_per_sec: number;
  egress_bytes_per_sec: number;
  mesh_rx_bytes_per_sec: number;
  mesh_tx_bytes_per_sec: number;
  host_rx_bytes_per_sec: number;
  host_tx_bytes_per_sec: number;
}

export interface TrafficFilters {
  services: string[];
  subdomains: string[];
}

export interface TrafficDashboard {
  window: TelemetryWindow;
  since: string;
  generated_at: string;
  totals: TrafficTotals;
  by_endpoint: TrafficEndpoint[];
  timeline: TrafficTimelinePoint[];
  filters: TrafficFilters;
}

export interface LogStatBucket {
  service: string;
  plugin?: string;
  level: string;
  rows: number;
}

export interface LogsFilters {
  services: string[];
  plugins: string[];
  sources: string[];
}

export interface LogsExplorer {
  window: LogsWindow;
  query: string;
  limit?: number;
  generated_at: string;
  rows: JsonObject[];
  stats: LogStatBucket[];
  filters: LogsFilters;
}

export function formatUsd(v?: number) {
  const n = v || 0;

  if (n === 0) {
    return '$0.00';
  }

  if (n < 0.01) {
    return `$${n.toFixed(4)}`;
  }

  if (n < 1) {
    return `$${n.toFixed(3)}`;
  }

  return `$${n.toFixed(2)}`;
}

export function formatMs(v?: number) {
  const n = Math.round(v || 0);

  if (n <= 0) {
    return '—';
  }

  if (n < 1000) {
    return `${n}ms`;
  }

  if (n < 60_000) {
    return `${(n / 1000).toFixed(1)}s`;
  }

  return `${(n / 60_000).toFixed(1)}m`;
}

export function formatTokens(v?: number) {
  const n = Math.round(v || 0);

  if (n >= 1_000_000) {
    return `${(n / 1_000_000).toFixed(1)}M`;
  }

  if (n >= 1000) {
    return `${(n / 1000).toFixed(1)}K`;
  }

  return String(n);
}

export function formatPct(v?: number) {
  const n = v || 0;

  return `${n.toFixed(1)}%`;
}

export function formatRateBytes(bps?: number) {
  const n = Math.max(0, bps || 0);

  if (n >= 1_048_576) {
    return `${(n / 1_048_576).toFixed(2)} MiB/s`;
  }

  if (n >= 1024) {
    return `${(n / 1024).toFixed(1)} KiB/s`;
  }

  return `${Math.round(n)} B/s`;
}

export function laneBadgeVariant(lane: string) {
  switch (lane) {
    case 'foreground':
      return 'info' satisfies BadgeVariant;
    case 'probe':
      return 'neutral' satisfies BadgeVariant;
    default:
      return 'warn' satisfies BadgeVariant;
  }
}

export function laneShortLabel(lane: string) {
  switch (lane) {
    case 'foreground':
      return 'fg';
    case 'probe':
      return 'probe';
    default:
      return 'bg';
  }
}

export function healthBadgeVariant(status: string) {
  switch (status) {
    case 'healthy':
    case 'ok':
      return 'ok' satisfies BadgeVariant;
    case 'degraded':
    case 'warn':
      return 'warn' satisfies BadgeVariant;
    case 'unhealthy':
    case 'fail':
    case 'error':
      return 'danger' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

export function callStatusBadgeVariant(status: string) {
  switch (status) {
    case 'ok':
      return 'ok' satisfies BadgeVariant;
    case 'timeout':
    case 'canceled':
      return 'warn' satisfies BadgeVariant;
    default:
      return 'danger' satisfies BadgeVariant;
  }
}

export function metricSortValue(group: InferenceMetricGroup, key: ProfileSortKey) {
  switch (key) {
    case 'calls':
      return group.calls;
    case 'p95':
      return group.p95_ms;
    case 'ttft':
      return group.ttft_p95_ms;
    case 'cache':
      return group.cache_hit_pct;
    case 'errors':
      return group.error_calls + group.timeout_calls;
    case 'tokens':
      return group.prompt_tokens + group.completion_tokens;
    default:
      return group.cost_usd;
  }
}

export function sortMetricRows<T extends InferenceMetricGroup>(
  rows: readonly T[],
  key: ProfileSortKey,
  asc: boolean
) {
  const copy = [...rows];
  const dir = asc ? 1 : -1;

  copy.sort((a, b) => {
    const diff = metricSortValue(a, key) - metricSortValue(b, key);

    if (diff !== 0) {
      return diff * dir;
    }

    return b.cost_usd - a.cost_usd || b.calls - a.calls;
  });

  return copy;
}

export function insightVariant(severity: 'info' | 'warn' | 'danger') {
  if (severity === 'danger') {
    return 'danger' satisfies BadgeVariant;
  }

  if (severity === 'warn') {
    return 'warn' satisfies BadgeVariant;
  }

  return 'info' satisfies BadgeVariant;
}

export function maxSeriesValue<T>(
  items: readonly T[],
  readValue: (item: T) => number,
  fallback: number,
  multiplier = 1
) {
  let top = 0;

  for (const item of items) {
    const val = readValue(item);

    if (val > top) {
      top = val;
    }
  }

  return top > 0 ? top * multiplier : fallback;
}

export function buildPolyline<T extends { cx: number }>(
  points: readonly T[],
  getY: (point: T) => number
) {
  return points.map((p) => `${p.cx.toFixed(1)},${getY(p).toFixed(1)}`).join(' ');
}

export function chartY(val: number, maxVal: number, clamp = false) {
  const { padT, plotH } = TIMELINE_CHART_GEOMETRY;
  const ratio = clamp ? Math.min(maxVal, Math.max(0, val)) / maxVal : val / maxVal;

  return padT + plotH - ratio * plotH;
}

export function chartBarHeight(val: number, maxVal: number) {
  return (val / maxVal) * TIMELINE_CHART_GEOMETRY.plotH;
}

export function chartSlotGeometry(count: number, maxBarW = 24, barRatio = 0.72) {
  const { padL, plotW } = TIMELINE_CHART_GEOMETRY;
  const slotW = count > 0 ? plotW / count : plotW;
  const barW = Math.max(3, Math.min(maxBarW, slotW * barRatio));

  return {
    slotW,
    barW,
    cxAt: (index: number) => padL + slotW * index + slotW / 2,
  };
}

export function formatChartTime(iso: string) {
  const dt = new Date(iso);

  if (Number.isNaN(dt.getTime())) {
    return iso;
  }

  return dt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}
