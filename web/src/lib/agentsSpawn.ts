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

export const SPAWN_HARNESS_OPTIONS = [
  { value: 'claude', shortLabel: 'Claude', modalLabel: 'claude' },
  { value: 'agy', shortLabel: 'Agy', modalLabel: 'agy (antigravity)' },
  { value: 'codex', shortLabel: 'Codex', modalLabel: 'codex' },
] as const;

export const SPAWN_BACKEND_OPTIONS = [
  {
    value: 'auto',
    compactLabel: 'Auto (provider default)',
    modalLabel: 'Auto (provider default: app for agy, rex for CLI)',
  },
  {
    value: 'rex',
    compactLabel: 'Rex',
    modalLabel: 'Rex (interactive terminal / remote control)',
  },
  {
    value: 'tmux',
    compactLabel: 'tmux',
    modalLabel: 'tmux (detached session)',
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
