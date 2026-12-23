import { relTime } from './api';
import type { AgentSession, BadgeVariant, DeviceRecord, OverviewData } from './types';

export type { DeviceRecord } from './types';

export interface OverviewAlert {
  variant: BadgeVariant;
  label: string;
  text: string;
  btnLabel: string;
  hash: string;
}

export interface RevocationRecord {
  name: string;
  fingerprint: string;
  reason: string;
  revoked_at?: string;
}

export interface MobileApprovalResponse {
  name: string;
  ip: string;
  kind?: string;
  group?: string;
  not_after?: string;
  cert?: string;
  ca?: string;
  cert_qr_data_uri?: string;
  ca_qr_data_uri?: string;
  lighthouse?: {
    ip?: string;
    address?: string;
  };
}

export interface SkillRecord {
  name: string;
  description?: string;
  plugin_name?: string;
  exposure?: string;
  require_personal?: boolean;
  content?: string;
  model?: string;
  sync_to_fleet?: boolean;
  fleet_tags?: string[];
  fleet_delivery?: string;
  fleet_repos?: string[];
  local_mcp_servers?: string[];
  files?: string[];
  tags?: string[];
  mcp_servers?: string[];
  tool_packs?: string[];
  source?: {
    source?: string;
  };
}

export interface NebulaStatus {
  pending?: boolean;
  pending_request?: {
    reason?: string;
    by?: string;
    requested_at?: string;
  };
  last_restart?: {
    ok?: boolean;
    error?: string;
    restarted_at?: string;
    reason?: string;
    by?: string;
  };
  watchdog?: {
    enabled?: boolean;
    burst_threshold?: number;
    burst_window_sec?: number;
    last_error?: string;
    recent_errors?: number;
  };
}

export interface LogTailResponse {
  path?: string;
  size?: number;
  updated_at?: string;
  exists?: boolean;
  error?: string;
  lines?: string[];
}

function appendWorkAlerts(rows: OverviewAlert[], ov: OverviewData) {
  const waitingAgents = ov.agents?.waiting || 0;

  if (waitingAgents > 0) {
    rows.push({
      variant: 'warn',
      label: 'Agents',
      text: `${waitingAgents} agent session(s) waiting for permission or user question.`,
      btnLabel: 'View Waiting',
      hash: '#fleet/waiting',
    });
  }

  const contradictions = ov.memory?.contradiction_count || 0;

  if (contradictions > 0) {
    rows.push({
      variant: 'warn',
      label: 'Memory',
      text: `${contradictions} pinned memory contradiction(s) need resolution.`,
      btnLabel: 'Resolve',
      hash: '#agent/memory/graph',
    });
  }
}

function appendDeviceAlerts(rows: OverviewAlert[], ov: OverviewData) {
  const expiring = ov.devices?.expiring_soon || 0;

  if (expiring > 0) {
    rows.push({
      variant: 'warn',
      label: 'Certs',
      text: `${expiring} active device certificate(s) expire within 30 days.`,
      btnLabel: 'Manage',
      hash: '#fleet/devices',
    });
  }

  const outdated = ov.devices?.outdated || 0;

  if (outdated > 0) {
    rows.push({
      variant: 'warn',
      label: 'Binaries',
      text: `${outdated} Mac device(s) have not yet synced to the latest published binary.`,
      btnLabel: 'View Devices',
      hash: '#fleet/devices',
    });
  }

  if (ov.degraded_devices && ov.degraded_devices.length > 0) {
    const names = ov.degraded_devices
      .map((d) => d.device)
      .filter(Boolean)
      .join(', ');

    rows.push({
      variant: 'warn',
      label: 'Health',
      text: `${ov.degraded_devices.length} device(s) reporting degraded features${names ? ` (${names})` : ''}.`,
      btnLabel: 'View Nodes',
      hash: '#fleet/nodes',
    });
  }
}

function appendReflectorAlerts(rows: OverviewAlert[], ov: OverviewData) {
  if (ov.reflector?.last_error) {
    rows.push({
      variant: 'danger',
      label: 'Reflector',
      text: `Reflector last error: ${ov.reflector.last_error}`,
      btnLabel: 'Open Engine',
      hash: '#agent/memory/activity',
    });

    return;
  }

  const failedJobs = ov.reflector?.failed_jobs || 0;

  if (failedJobs > 0) {
    rows.push({
      variant: 'warn',
      label: 'Reflector',
      text: `${failedJobs} memory observation/reflection job(s) failed after retries.`,
      btnLabel: 'Inspect',
      hash: '#agent/memory/observations',
    });
  }
}

export function buildOverviewAlerts(ov: OverviewData | null | undefined) {
  if (!ov) {
    return [] satisfies OverviewAlert[];
  }

  const rows: OverviewAlert[] = [];
  appendWorkAlerts(rows, ov);
  appendDeviceAlerts(rows, ov);
  appendReflectorAlerts(rows, ov);

  return rows;
}

export function getSessionSnippet(session: AgentSession) {
  const lastDigest = session.last_digest;
  const digestTxt = lastDigest?.final_assistant || session.title || session.summary || '';

  return digestTxt.length > 160 ? `${digestTxt.slice(0, 160)}…` : digestTxt;
}

export function expectedClientVersion(ov: OverviewData | null | undefined) {
  const commit = ov?.manifest?.commit;

  if (!commit) {
    return '';
  }

  return `go/${commit.slice(0, 7)}`;
}

export function filterDevices(
  devices: DeviceRecord[],
  status: 'all' | 'active' | 'revoked',
  query: string
) {
  const q = query.trim().toLowerCase();

  return devices.filter((d) => {
    const revoked = Boolean(d.revoked_at);

    if (status === 'active' && revoked) {
      return false;
    }

    if (status === 'revoked' && !revoked) {
      return false;
    }

    if (!q) {
      return true;
    }

    return [
      d.name,
      d.ip || '',
      d.kind || '',
      d.group || '',
      d.client_version || '',
      ...(d.tags || []),
    ].some((v) => v.toLowerCase().includes(q));
  });
}

export function filterSkills(skills: SkillRecord[], query: string) {
  const q = query.trim().toLowerCase();

  if (!q) {
    return skills;
  }

  return skills.filter((sk) =>
    [
      sk.name,
      sk.description,
      sk.plugin_name,
      sk.exposure,
      sk.model,
      sk.fleet_delivery,
      ...(sk.tags || []),
      ...(sk.fleet_tags || []),
      ...(sk.fleet_repos || []),
      ...(sk.mcp_servers || []),
      ...(sk.local_mcp_servers || []),
      sk.source?.source,
    ].some((v) => (v || '').toLowerCase().includes(q))
  );
}

export function formatWatchdogSummary(nebStatus?: NebulaStatus | null) {
  const wd = nebStatus?.watchdog;

  if (!wd?.enabled) {
    return 'inactive';
  }

  const base = `active (≥${wd.burst_threshold} relay errors/${wd.burst_window_sec}s)`;

  if (wd.last_error) {
    return `${base} · error: ${wd.last_error}`;
  }

  if ((wd.recent_errors || 0) > 0) {
    return `${base} · ${wd.recent_errors} recent`;
  }

  return base;
}

export function formatNebulaRestartSummary(nebStatus?: NebulaStatus | null) {
  if (!nebStatus) {
    return '-';
  }

  if (nebStatus.pending && nebStatus.pending_request) {
    const req = nebStatus.pending_request;

    return `Pending (${req.reason || 'manual'} by ${req.by || 'admin'}, ${relTime(req.requested_at)})`;
  }

  const lr = nebStatus.last_restart;

  if (!lr) {
    return 'none';
  }

  const status = lr.ok ? 'ok' : `failed (${lr.error || 'error'})`;

  return `${relTime(lr.restarted_at)} · ${status} (${lr.reason || 'manual'} by ${lr.by || 'admin'})`;
}

export function filterLogText(logRes: LogTailResponse | null, filter: string) {
  if (!logRes) {
    return '';
  }

  const q = filter.trim().toLowerCase();
  const lines = (logRes.lines || []).filter((ln) => !q || ln.toLowerCase().includes(q));

  if (lines.length > 0) {
    return lines.join('\n');
  }

  return logRes.exists ? '(no matching log lines)' : '(log file does not exist yet)';
}

export function sanitizeHttpUrl(raw?: string | null) {
  if (!raw) {
    return null;
  }

  try {
    const parsed = new URL(
      raw,
      typeof window !== 'undefined' ? window.location.origin : 'https://localhost'
    );

    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return raw;
    }
  } catch {
    return null;
  }

  return null;
}
