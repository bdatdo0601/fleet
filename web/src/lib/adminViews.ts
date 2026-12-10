import { relTime } from './api';
import type { OverviewTelemetrySummary } from './telemetry';
import type { AgentSession, BadgeVariant, OverviewData } from './types';

export interface OverviewAlert {
  variant: BadgeVariant;
  label: string;
  text: string;
  btnLabel: string;
  hash: string;
}

export interface ExtendedOverviewData extends OverviewData {
  server?: {
    version?: string;
    commit?: string;
    uptime_seconds?: number;
    lighthouse_ip?: string;
    api_port?: number | string;
    mesh_cidr?: string;
    os?: string;
    arch?: string;
    built_at?: string;
    tls_domain?: string;
  };
  agents?: {
    live?: number;
    working?: number;
    waiting?: number;
    idle?: number;
    closed?: number;
    total?: number;
  };
  memory?: {
    active?: number;
    always_count?: number;
    searchable_count?: number;
    pending_proposals?: number;
    total?: number;
  };
  curator?: {
    enabled?: boolean;
    configured?: boolean;
    pending_jobs?: number;
    last_error?: string;
    failed_jobs?: number;
  };
  devices?: {
    active?: number;
    admins?: number;
    managed?: number;
    mobiles?: number;
    expiring_soon?: number;
    outdated?: number;
    revoked?: number;
    total?: number;
    online?: number;
  };
  degraded_devices?: { device?: string }[];
  nodes?: {
    online?: number;
    total?: number;
  };
  slacker?: {
    enabled?: boolean;
    configured?: boolean;
    listener_connected?: boolean;
    connected?: boolean;
    accounts?: number;
    channels?: number;
    failed_jobs?: number;
  };
  ca?: {
    ca_id?: string;
    fingerprint?: string;
    not_after?: string;
  };
  settings?: {
    lighthouse_host?: string;
    lighthouse_port?: string | number;
    lighthouse_lan_ip?: string;
  };
  ddns?: {
    configured?: boolean;
    zone_id?: string;
    name?: string;
  };
  manifest?: {
    version?: string;
    commit?: string;
    built_at?: string;
    binaries?: Record<string, { file: string; size: number; sha256: string }>;
  };
  telemetry?: OverviewTelemetrySummary;
  plugins?: {
    installed?: number;
    with_edge?: number;
    with_storage?: number;
    with_mcp?: number;
  };
}

export interface DeviceRecord {
  name: string;
  ip: string;
  kind: string;
  group: string;
  profile?: string;
  tags?: string[];
  last_seen?: string;
  not_after?: string;
  revoked_at?: string;
  client_version?: string;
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
  lighthouse?: {
    ip?: string;
    address?: string;
  };
}

export interface SkillRecord {
  name: string;
  description?: string;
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
  source?: {
    source?: string;
  };
}

export interface SlackerAccount {
  id: string;
  enabled?: boolean;
  allow_unmapped_send?: boolean;
  allow_self_events?: boolean;
  authorized_user_id?: string;
  authorized_user?: string;
  team_name?: string;
  team_id?: string;
  app_token_hint?: string;
  user_token_hint?: string;
  bot_token_hint?: string;
  bot_user?: string;
  bot_user_id?: string;
  has_app_token?: boolean;
  has_user_token?: boolean;
  has_bot_token?: boolean;
}

export interface SlackerChannelRow {
  account: string;
  channel_id: string;
  channel_name?: string;
  device?: string;
  devices: string[];
  strategy: string;
  policy: string;
  repo_path: string;
  use_tmux?: boolean;
}

export interface SlackerEmojiRow {
  emoji: string;
  harness: string;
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

function appendWorkAlerts(rows: OverviewAlert[], ov: ExtendedOverviewData) {
  const waitingAgents = ov.agents?.waiting || 0;

  if (waitingAgents > 0) {
    rows.push({
      variant: 'warn',
      label: 'Agents',
      text: `${waitingAgents} agent session(s) waiting for permission or user question.`,
      btnLabel: 'View Waiting',
      hash: '#agents/waiting',
    });
  }

  const pendingProposals = ov.memory?.pending_proposals || 0;

  if (pendingProposals > 0) {
    rows.push({
      variant: 'info',
      label: 'Proposals',
      text: `${pendingProposals} memory curator proposal(s) awaiting review.`,
      btnLabel: 'Review',
      hash: '#memory/proposals',
    });
  }
}

function appendDeviceAlerts(rows: OverviewAlert[], ov: ExtendedOverviewData) {
  const expiring = ov.devices?.expiring_soon || 0;

  if (expiring > 0) {
    rows.push({
      variant: 'warn',
      label: 'Certs',
      text: `${expiring} active device certificate(s) expire within 30 days.`,
      btnLabel: 'Manage',
      hash: '#devices',
    });
  }

  const outdated = ov.devices?.outdated || 0;

  if (outdated > 0) {
    rows.push({
      variant: 'warn',
      label: 'Binaries',
      text: `${outdated} Mac device(s) have not yet synced to the latest published binary.`,
      btnLabel: 'View Devices',
      hash: '#devices',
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
      hash: '#agents/nodes',
    });
  }
}

function appendCuratorAlerts(rows: OverviewAlert[], ov: ExtendedOverviewData) {
  if (ov.curator?.last_error) {
    rows.push({
      variant: 'danger',
      label: 'Curator',
      text: `Curator last error: ${ov.curator.last_error}`,
      btnLabel: 'Open Curator',
      hash: '#memory/curator',
    });

    return;
  }

  const failedJobs = ov.curator?.failed_jobs || 0;

  if (failedJobs > 0) {
    rows.push({
      variant: 'warn',
      label: 'Curator',
      text: `${failedJobs} memory curation job(s) failed after retries.`,
      btnLabel: 'Inspect',
      hash: '#memory/curator',
    });
  }
}

export function buildOverviewAlerts(ov: ExtendedOverviewData | null | undefined) {
  if (!ov) {
    return [] satisfies OverviewAlert[];
  }

  const rows: OverviewAlert[] = [];
  appendWorkAlerts(rows, ov);
  appendDeviceAlerts(rows, ov);
  appendCuratorAlerts(rows, ov);

  return rows;
}

export function getSessionSnippet(session: AgentSession) {
  const lastDigest = session.last_digest;
  const digestTxt = lastDigest?.final_assistant || session.title || session.summary || '';

  return digestTxt.length > 160 ? `${digestTxt.slice(0, 160)}…` : digestTxt;
}

export function expectedClientVersion(ov: ExtendedOverviewData | null | undefined) {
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

    return [d.name, d.ip, d.kind, d.group, d.client_version || '', ...(d.tags || [])].some((v) =>
      v.toLowerCase().includes(q)
    );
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

export function formatSlackerAccountTokens(a: SlackerAccount) {
  const botSuffix = a.bot_token_hint
    ? ` · bot:${a.bot_token_hint}${a.bot_user || a.bot_user_id ? ` (${a.bot_user || a.bot_user_id})` : ''}`
    : '';

  return `app:${a.app_token_hint || '-'} · user:${a.user_token_hint || '-'}${botSuffix}`;
}

export type SlackerChannelPayload = {
  account: string;
  channel_id: string;
  channel_name: string;
  device: string;
  devices: string[];
  strategy: string;
  policy: string;
  repo_path: string;
  use_tmux: boolean;
};

function toSlackerChannelEntry(ch: SlackerChannelRow) {
  const cid = (ch.channel_id || '').trim();

  if (!cid) {
    return null;
  }

  const acct = (ch.account || 'default').trim();
  const devs: string[] = [];

  for (const dev of Array.isArray(ch.devices) ? ch.devices : []) {
    const trimmed = dev.trim();

    if (trimmed) {
      devs.push(trimmed);
    }
  }

  const key = acct === 'default' ? cid : `${acct}:${cid}`;

  const value: SlackerChannelPayload = {
    account: acct,
    channel_id: cid,
    channel_name: (ch.channel_name || '').trim(),
    device: devs.length === 1 ? devs[0] : '',
    devices: devs,
    strategy: (ch.strategy || '').trim(),
    policy: (ch.policy || '').trim(),
    repo_path: (ch.repo_path || '').trim(),
    use_tmux: Boolean(ch.use_tmux),
  };

  return [key, value] as const;
}

export function buildSlackerChannelsPayload(channels: SlackerChannelRow[]) {
  const chMap: { [key: string]: SlackerChannelPayload } = {};

  for (const ch of channels) {
    const entry = toSlackerChannelEntry(ch);

    if (entry) {
      chMap[entry[0]] = entry[1];
    }
  }

  return chMap;
}

export function buildSlackerEmojisPayload(emojis: SlackerEmojiRow[]) {
  const emMap: { [key: string]: string } = {};

  for (const e of emojis) {
    const name = (e.emoji || '').trim();

    if (name) {
      emMap[name] = e.harness;
    }
  }

  return emMap;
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
