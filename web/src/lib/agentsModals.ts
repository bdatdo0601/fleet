import AgentFollowUpModal from '../components/agents/AgentFollowUpModal.svelte';
import AgentInspectModal from '../components/agents/AgentInspectModal.svelte';
import AgentSpawnModal from '../components/agents/AgentSpawnModal.svelte';
import type { FollowUpResponse, SpawnSessionResponse } from './agents';
import { api, fetchPathsCatalog } from './api';
import { isString } from './decode';
import { appStore } from './stores/app.svelte';
import type {
  AgentArtifactEntry,
  AgentRoutingConfig,
  AgentSession,
  DeviceRecord,
  PathsCatalog,
  ProviderNode,
} from './types';

export interface SpawnInitialOptions {
  device?: string;
  repo_path?: string;
}

export async function openAgentInspectModal(
  sessionId: string,
  onChanged?: () => void | Promise<void>
) {
  try {
    const [dRes, aRes] = await Promise.all([
      api<{ session: AgentSession }>('GET', `/v1/sessions/${encodeURIComponent(sessionId)}`),
      api<{ artifacts?: AgentArtifactEntry[] }>(
        'GET',
        `/v1/sessions/${encodeURIComponent(sessionId)}/artifacts`
      ),
    ]);

    const detail = dRes.session;
    appStore.openModal(
      `Session: ${detail.name || detail.session_id}`,
      AgentInspectModal,
      {
        sessionId,
        initialDetail: detail,
        initialArtifacts: aRes.artifacts || [],
        onChanged,
      },
      {
        onClose: () => {
          appStore.editing = false;
        },
      }
    );
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to load session', 'error');
  }
}

export function openFollowUpModal(
  agent: AgentSession | string,
  onSent?: (res: FollowUpResponse) => void
) {
  const name = isString(agent) ? agent : agent.name || agent.session_id;
  appStore.openModal(
    `Follow-Up: ${name}`,
    AgentFollowUpModal,
    { agent, onSent },
    {
      onClose: () => {
        appStore.editing = false;
      },
    }
  );
}

export function openSpawnModal(
  nodes: ProviderNode[],
  defaultDev: string | SpawnInitialOptions = '',
  pathsCatalog: PathsCatalog | null = null,
  agentCfg: AgentRoutingConfig = {},
  onDone?: (res: SpawnSessionResponse) => void,
  devices?: string[]
) {
  const initial: SpawnInitialOptions = isString(defaultDev)
    ? defaultDev
      ? { device: defaultDev }
      : {}
    : defaultDev;

  appStore.openModal(
    'Spawn Agent Session',
    AgentSpawnModal,
    {
      nodes,
      devices,
      initial,
      pathsCatalog: pathsCatalog || { paths: [], repos: [], workspaces: {} },
      agentCfg,
      onDone,
    },
    {
      onClose: () => {
        appStore.editing = false;
      },
    }
  );
}

export async function openSpawnSessionModal(
  onSpawned?: (res: SpawnSessionResponse) => void,
  initial: SpawnInitialOptions = {}
) {
  try {
    const [provRes, devicesRes, pathsCatalog] = await Promise.all([
      api<{ config?: AgentRoutingConfig; nodes?: ProviderNode[] }>('GET', '/v1/providers'),
      api<{ devices?: DeviceRecord[] }>('GET', '/v1/devices'),
      fetchPathsCatalog(),
    ]);

    const cfg = provRes.config || {};
    const nodes = provRes.nodes || [];

    const devices = (devicesRes.devices || [])
      .filter((d) => !d.revoked_at && d.kind !== 'mobile')
      .map((d) => d.name);

    openSpawnModal(nodes, initial, pathsCatalog, cfg, onSpawned, devices);
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to load spawn options', 'error');
  }
}
