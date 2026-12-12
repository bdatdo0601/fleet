import type { BadgeVariant } from './types';

export type TelemetryWindow = '1h' | '6h' | '24h' | '7d' | '30d';

export type TelemetryLaneFilter = '' | 'foreground' | 'background' | 'probe';

export type TelemetryTab = 'profiling' | 'machines' | 'health' | 'calls';

export type ProfileSortKey = 'cost' | 'calls' | 'p95' | 'ttft' | 'cache' | 'errors' | 'tokens';

export interface OverviewTelemetrySummary {
  calls_24h?: number;
  cost_24h_usd?: number;
  fg_cost_24h_usd?: number;
  bg_cost_24h_usd?: number;
  error_count_24h?: number;
  timeout_count_24h?: number;
  avg_duration_24h_ms?: number;
  error_rate_24h_pct?: number;
}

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

export interface InferenceCallRecord {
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
  recent_calls: InferenceCallRecord[];
  slowest_calls: InferenceCallRecord[];
  failed_calls: InferenceCallRecord[];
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
