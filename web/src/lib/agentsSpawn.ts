import type { SpawnSessionResponse } from './agents';
import { api, fetchPathsCatalog } from './api';
import { appStore } from './stores/app.svelte';
import type {
  AgentRoutingConfig,
  AgentSession,
  DeviceRecord,
  PathsCatalog,
  ProviderNode,
} from './types';

export interface ProvidersResponse {
  config?: AgentRoutingConfig;
  nodes?: ProviderNode[];
}

export interface DevicesResponse {
  devices?: DeviceRecord[];
}

export interface SpawnMetadata {
  config: AgentRoutingConfig;
  nodes: ProviderNode[];
  devices: string[];
  rawDevices: DeviceRecord[];
  pathsCatalog: PathsCatalog;
}

export interface SpawnFormValues {
  harness: string;
  backend: string;
  policy: string;
  strategy: string;
  name: string;
  role?: string;
  repoPath: string;
  prompt: string;
  devices: string[];
}

export interface SpawnPayload {
  source: 'ui';
  harness: string;
  backend: string;
  name: string;
  devices: string[];
  strategy: string;
  policy: string;
  repo_path: string;
  prompt: string;
  role?: string;
}

export interface SpawnDirectoryItem {
  value: string;
  name?: string;
  repo?: string;
  path?: string;
  label: string;
  detail: string;
  matchesTarget?: boolean;
  devices?: string[];
}

export interface FormattedDirectoryItem {
  title: string;
  repoTag: string;
  subtitle: string;
  deviceLabel: string;
  deviceTitle: string;
}

export const SPAWN_HARNESS_OPTIONS = [
  { value: 'claude', shortLabel: 'Claude', hint: 'CLI', modalLabel: 'Claude' },
  { value: 'agy', shortLabel: 'Agy', hint: 'App', modalLabel: 'Agy (Antigravity)' },
  { value: 'codex', shortLabel: 'Codex', hint: 'CLI', modalLabel: 'Codex' },
] as const;

export const SPAWN_BACKEND_OPTIONS = [
  {
    value: 'auto',
    compactLabel: 'Auto (provider default)',
    modalLabel: 'Auto (provider default)',
  },
  {
    value: 'rex',
    compactLabel: 'Rex',
    modalLabel: 'Rex (terminal)',
  },
  {
    value: 'app',
    compactLabel: 'Antigravity App',
    modalLabel: 'Antigravity App',
  },
] as const;

export const SPAWN_POLICY_OPTIONS = [
  { value: 'auto', compactLabel: 'Auto', modalLabel: 'Auto' },
  { value: 'bypass', compactLabel: 'Bypass', modalLabel: 'Bypass (skip permissions)' },
  { value: 'safe', compactLabel: 'Safe', modalLabel: 'Safe (manual / plan)' },
] as const;

export const SPAWN_STRATEGY_OPTIONS = [
  { value: 'least_agents', label: 'Least agents' },
  { value: 'round_robin', label: 'Round-robin' },
] as const;

export function extractActiveDeviceNames(devices?: readonly DeviceRecord[] | null) {
  const names: string[] = [];

  for (const d of devices || []) {
    if (!d.revoked_at && d.kind !== 'mobile') {
      names.push(d.name);
    }
  }

  return names;
}

export function collectDeviceIPMap(devices?: readonly DeviceRecord[] | null) {
  const nextIPs: Record<string, string> = {};

  for (const d of devices || []) {
    if (d.name && d.ip) {
      nextIPs[d.name] = d.ip;
    }
  }

  return nextIPs;
}

export async function loadSpawnMetadata() {
  const [provRes, devRes, pathsCatalog] = await Promise.all([
    api<ProvidersResponse>('GET', '/v1/providers'),
    api<DevicesResponse>('GET', '/v1/devices'),
    fetchPathsCatalog(''),
  ]);

  const rawDevices = devRes.devices || [];

  return {
    config: provRes.config || {},
    nodes: provRes.nodes || [],
    devices: extractActiveDeviceNames(rawDevices),
    rawDevices,
    pathsCatalog,
  } satisfies SpawnMetadata;
}

export function deriveSpawnDevicePool(
  nodes: readonly ProviderNode[],
  agentCfg: AgentRoutingConfig,
  devices?: readonly string[],
  initialDevice?: string
) {
  if (devices) {
    return [...devices];
  }

  const defaultDevices = Array.isArray(agentCfg.default_devices) ? agentCfg.default_devices : [];

  return Array.from(
    new Set(
      [
        ...nodes.map((n) => n.device),
        ...defaultDevices,
        ...Object.keys(agentCfg.devices || {}),
        ...(initialDevice ? [initialDevice] : []),
      ].filter(Boolean)
    )
  ).sort();
}

export function formatDefaultStrategyLabel(agentCfg?: AgentRoutingConfig | null) {
  return (agentCfg?.default_strategy || 'least_agents') === 'round_robin'
    ? 'round-robin'
    : 'least agents';
}

export function formatDefaultPolicyLabel(agentCfg?: AgentRoutingConfig | null) {
  return agentCfg?.default_policy || 'auto';
}

export function buildSpawnPayload(values: SpawnFormValues) {
  const trimmedRole = (values.role || '').trim();

  const base: SpawnPayload = {
    source: 'ui',
    harness: values.harness,
    backend: values.backend,
    name: values.name.trim(),
    devices: values.devices,
    strategy: values.strategy,
    policy: values.policy,
    repo_path: values.repoPath.trim(),
    prompt: values.prompt.trim(),
  };

  return trimmedRole ? { ...base, role: trimmedRole } : base;
}

export async function submitSpawnSession(values: SpawnFormValues) {
  const res = await api<SpawnSessionResponse & { session?: AgentSession }>(
    'POST',
    '/v1/sessions/spawn',
    buildSpawnPayload(values)
  );

  appStore.toast(
    `Spawned ${res.harness}:${res.backend} session ${res.session_name} on ${res.target_device}`,
    'ok'
  );

  return res;
}

export function shortenDisplayPath(raw: string) {
  const trimmed = raw.trim();

  if (!trimmed) {
    return '';
  }

  return trimmed.replace(/^\/(?:Users|home)\/[^/]+(?=\/|$)/, '~');
}

function lastPathSegment(raw: string) {
  const cleaned = raw.trim().replace(/\/+$/, '');

  if (!cleaned || cleaned === '~' || cleaned === '/') {
    return cleaned;
  }

  const idx = cleaned.lastIndexOf('/');

  return idx >= 0 ? cleaned.slice(idx + 1) : cleaned;
}

export function formatDirectorySuggestion(item: SpawnDirectoryItem) {
  const baseSegment = lastPathSegment(item.value);
  const title = item.name || baseSegment || item.repo || item.label || item.value;
  const repoTag = item.repo && item.repo !== title ? item.repo : '';
  const shortenedPath = item.path ? shortenDisplayPath(item.path) : '';
  const displayValue = shortenDisplayPath(item.value);

  const subtitle =
    displayValue && displayValue !== title
      ? displayValue
      : shortenedPath && shortenedPath !== title
        ? shortenedPath
        : '';

  const devs = item.devices || [];

  const deviceLabel =
    devs.length === 0 ? '' : devs.length === 1 ? devs[0] : `${devs[0]} +${devs.length - 1}`;

  return {
    title,
    repoTag,
    subtitle,
    deviceLabel,
    deviceTitle: devs.join(', '),
  } satisfies FormattedDirectoryItem;
}

export function filterDirectorySuggestions(
  suggestions: readonly SpawnDirectoryItem[],
  query: string
) {
  const needle = query.trim().toLowerCase();

  if (!needle) {
    return [...suggestions];
  }

  const matches: SpawnDirectoryItem[] = [];

  for (const item of suggestions) {
    const haystack = [
      item.value,
      item.name || '',
      item.repo || '',
      item.path || '',
      item.label,
      ...(item.devices || []),
    ]
      .join(' ')
      .toLowerCase();

    if (haystack.includes(needle)) {
      matches.push(item);
    }
  }

  return matches;
}
