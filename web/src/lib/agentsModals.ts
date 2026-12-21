import AgentFollowUpModal from '../components/agents/AgentFollowUpModal.svelte';
import AgentInspectModal from '../components/agents/AgentInspectModal.svelte';
import AgentSpawnModal from '../components/agents/AgentSpawnModal.svelte';
import type { AgentStateChip, FollowUpResponse, SpawnSessionResponse } from './agents';
import { loadSpawnMetadata } from './agentsSpawn';
import { api } from './api';
import { isBoolean, isString, type JsonObject } from './decode';
import { appStore } from './stores/app.svelte';
import type {
  AgentArtifactEntry,
  AgentRoutingConfig,
  AgentSession,
  PathsCatalog,
  ProviderNode,
} from './types';

export interface SpawnInitialOptions {
  device?: string;
  harness?: string;
  repo_path?: string;
  prompt?: string;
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
  onSent?: (res: FollowUpResponse) => void,
  overlap?: { label: string; request: string; task?: string }
) {
  const name = overlap?.label || (isString(agent) ? agent : agent.name || agent.session_id);
  appStore.openModal(
    `Follow-Up: ${name}`,
    AgentFollowUpModal,
    { agent, onSent, request: overlap?.request, task: overlap?.task },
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
    const meta = await loadSpawnMetadata();
    openSpawnModal(meta.nodes, initial, meta.pathsCatalog, meta.config, onSpawned, meta.devices);
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to load spawn options', 'error');
  }
}

export type AgentsTab = 'sessions' | 'nodes' | 'devices' | 'paths' | 'routing';

export interface PersistedAgentsFilter {
  tab: AgentsTab;
  viewMode: 'board' | 'list';
  showStale: boolean;
  stateChip: AgentStateChip;
  device: string;
  harness: string;
  repo: string;
  query: string;
}

const savedAgentView =
  typeof localStorage !== 'undefined' && localStorage.getItem('fleet_agents_view') === 'list'
    ? 'list'
    : 'board';

export const persistedAgentFilter: PersistedAgentsFilter = {
  tab: 'sessions',
  viewMode: savedAgentView,
  showStale: false,
  stateChip: 'live',
  device: '',
  harness: '',
  repo: '',
  query: '',
};

/** Progress events are full hub snapshots when session_id, state, and live are present. */
export function isSessionSnapshot(data?: JsonObject | null): data is JsonObject & AgentSession {
  return Boolean(
    data &&
      isString(data.session_id) &&
      data.session_id &&
      isString(data.state) &&
      data.state &&
      isBoolean(data.live)
  );
}

export function isStaleSessionSnapshot(
  previous: Pick<AgentSession, 'updated_at'>,
  incoming: Pick<AgentSession, 'updated_at'>
) {
  return Boolean(
    previous.updated_at &&
      incoming.updated_at &&
      Date.parse(previous.updated_at) > Date.parse(incoming.updated_at)
  );
}

export function subscribeSessionProgressSSE(
  sessionId: string,
  onUpdate: (updated: Partial<AgentSession>) => void
) {
  if (typeof window === 'undefined') {
    return () => undefined;
  }

  const onSSE = (ev: Event) => {
    if (!(ev instanceof CustomEvent)) {
      return;
    }

    // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
    const customEv = ev as CustomEvent<{
      type?: string;
      payload?: { data?: Partial<AgentSession> };
    }>;

    if (customEv.detail.type !== 'session_progress') {
      return;
    }

    const updated = customEv.detail.payload?.data;

    if (updated && updated.session_id === sessionId) {
      onUpdate(updated);
    }
  };

  window.addEventListener('fleet-sse', onSSE);

  return () => {
    window.removeEventListener('fleet-sse', onSSE);
  };
}
