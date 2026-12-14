import type { TelemetryWindow } from './telemetry';
import type { BadgeVariant } from './types';

export type MachineWindow = TelemetryWindow;

export interface FleetProcess {
  pid: number;
  ppid: number;
  user: string;
  role: string;
  category: string;
  binary: string;
  summary: string;
  cpu_pct: number;
  rss_bytes: number;
  elapsed: string;
  expected: boolean;
}

export interface HostProcess {
  pid: number;
  user: string;
  name: string;
  cpu_pct: number;
  rss_bytes: number;
  elapsed: string;
}

export interface GoRuntimeStats {
  daemon: string;
  pid: number;
  goroutines: number;
  heap_alloc_bytes: number;
  heap_inuse_bytes: number;
  sys_bytes: number;
  num_gc: number;
  uptime_seconds: number;
}

export interface MachineSample {
  device: string;
  sampled_at: string;
  collector: string;
  os: string;
  arch: string;
  model?: string;
  cpu_cores: number;
  host_cpu_pct: number;
  load_1: number;
  load_5: number;
  load_15: number;
  mem_total_bytes: number;
  mem_used_bytes: number;
  mem_used_pct: number;
  swap_used_bytes: number;
  disk_total_bytes: number;
  disk_used_bytes: number;
  disk_used_pct: number;
  uptime_seconds: number;
  total_processes: number;
  net_rx_bytes?: number;
  net_tx_bytes?: number;
  mesh_net_rx_bytes?: number;
  mesh_net_tx_bytes?: number;
  fleet_cpu_pct: number;
  fleet_cpu_host_pct: number;
  fleet_rss_bytes: number;
  fleet_mem_pct: number;
  fleet_binary_count: number;
  fleet_process_count: number;
  browser_cpu_pct: number;
  browser_rss_bytes: number;
  browser_process_count: number;
  orphan_count: number;
  go_runtime?: GoRuntimeStats;
  fleet_processes: FleetProcess[];
  top_host_processes: HostProcess[];
}

export interface MachineRoleBreakdown {
  category: string;
  count: number;
  cpu_pct: number;
  rss_bytes: number;
}

export interface MachineRoleSeries {
  device: string;
  role: string;
  category: string;
  cpu_pct: number;
  rss_bytes: number;
  count: number;
}

export interface OrphanLogEntry {
  time: string;
  device: string;
  message: string;
}

export interface MachineWindowStats {
  samples: number;
  avg_host_cpu_pct: number;
  peak_host_cpu_pct: number;
  avg_fleet_cpu_pct: number;
  peak_fleet_cpu_pct: number;
  avg_fleet_cpu_host_pct: number;
  peak_fleet_cpu_host_pct: number;
  avg_mem_used_pct: number;
  peak_mem_used_pct: number;
  avg_fleet_rss_bytes: number;
  peak_fleet_rss_bytes: number;
  avg_browser_rss_bytes: number;
  peak_browser_rss_bytes: number;
  peak_fleet_processes: number;
}

export interface MachineSummary {
  device: string;
  kind: string;
  online: boolean;
  has_sample: boolean;
  latest?: MachineSample;
  window: MachineWindowStats;
  role_breakdown: MachineRoleBreakdown[];
}

export interface MachineTimelineBucket {
  timestamp: string;
  samples: number;
  host_cpu_pct: number;
  fleet_cpu_pct: number;
  fleet_cpu_host_pct: number;
  browser_cpu_host_pct: number;
  mem_used_pct: number;
  fleet_mem_pct: number;
  mem_used_bytes: number;
  swap_used_bytes: number;
  fleet_rss_bytes: number;
  browser_rss_bytes: number;
  disk_used_pct: number;
  fleet_process_count: number;
  load_1: number;
  load_5: number;
  load_15: number;
  net_rx_bytes_per_sec: number;
  net_tx_bytes_per_sec: number;
  mesh_rx_bytes_per_sec: number;
  mesh_tx_bytes_per_sec: number;
  go_goroutines: number;
  go_heap_alloc_bytes: number;
  go_heap_inuse_bytes: number;
  go_sys_bytes: number;
}

export interface MachineInsight {
  severity: 'info' | 'warn' | 'danger';
  category: 'cpu' | 'memory' | 'processes' | 'disk' | 'load';
  device: string;
  title: string;
  detail: string;
}

export interface MachineFleetTotals {
  machine_count: number;
  reporting_count: number;
  online_count: number;
  total_fleet_binaries: number;
  total_fleet_processes: number;
  total_browser_processes: number;
  total_orphan_processes: number;
  total_fleet_cpu_pct: number;
  avg_fleet_cpu_host_pct: number;
  total_fleet_rss_bytes: number;
  total_browser_rss_bytes: number;
  hottest_cpu_device?: string;
  hottest_mem_device?: string;
}

export interface MachineTelemetryDashboard {
  window: MachineWindow;
  since: string;
  generated_at: string;
  selected_device: string;
  summary: MachineFleetTotals;
  machines: MachineSummary[];
  timeline: MachineTimelineBucket[];
  role_series: MachineRoleSeries[];
  orphan_logs: OrphanLogEntry[];
  insights: MachineInsight[];
}

export interface MachineSampleAction {
  ok: boolean;
  sampled?: string[];
  errors?: Record<string, string>;
}

export function formatCpuPct(v?: number) {
  const n = v || 0;

  return `${n.toFixed(1)}%`;
}

export function formatUptime(seconds?: number) {
  const s = Math.max(0, Math.floor(seconds || 0));

  if (s === 0) {
    return '—';
  }

  const days = Math.floor(s / 86_400);
  const hours = Math.floor((s % 86_400) / 3600);
  const mins = Math.floor((s % 3600) / 60);

  if (days > 0) {
    return `${days}d ${hours}h`;
  }

  if (hours > 0) {
    return `${hours}h ${mins}m`;
  }

  if (mins > 0) {
    return `${mins}m`;
  }

  return `${s}s`;
}

export function categoryBadgeVariant(category: string) {
  switch (category) {
    case 'orphan':
      return 'danger' satisfies BadgeVariant;
    case 'core':
      return 'info' satisfies BadgeVariant;
    case 'mesh':
      return 'ok' satisfies BadgeVariant;
    case 'browser':
      return 'warn' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

export function usageBarColor(pct: number) {
  if (pct >= 85) {
    return 'var(--danger-text)';
  }

  if (pct >= 65) {
    return 'var(--warn-text)';
  }

  return 'var(--accent)';
}
