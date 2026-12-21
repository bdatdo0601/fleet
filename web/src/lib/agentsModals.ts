import AgentFollowUpModal from '../components/agents/AgentFollowUpModal.svelte';
import AgentInspectModal from '../components/agents/AgentInspectModal.svelte';
import AgentSpawnModal from '../components/agents/AgentSpawnModal.svelte';
import type { AgentStateChip, FollowUpResponse, SpawnSessionResponse } from './agents';
import { loadSpawnMetadata } from './agentsSpawn';
import { api } from './api';
import { isBoolean, isString, type JsonObject } from './decode';
import { reconcileKeyedArray, reconcileValue } from './reconcile';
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

export interface AgentSessionsSSEOpts {
  getTab: () => AgentsTab;
  getSessions: () => AgentSession[];
  setSessions: (next: AgentSession[]) => void;
}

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

export function mergeSessionProgress(
  list: AgentSession[],
  update:
    | { mode: 'replace'; snapshot: AgentSession | undefined; insertMissing?: boolean }
    | { mode: 'merge'; patch: Partial<AgentSession> | undefined }
) {
  const incoming = update.mode === 'replace' ? update.snapshot : update.patch;
  const sid = incoming?.session_id;

  if (!sid) {
    return { sessions: list, matched: false, changed: false };
  }

  const idx = list.findIndex((s) => s.session_id === sid);

  if (idx >= 0) {
    const previous = list[idx];

    if (isStaleSessionSnapshot(previous, incoming)) {
      return { sessions: list, matched: true, changed: false };
    }

    const nextItem: AgentSession =
      update.mode === 'replace' && update.snapshot ? update.snapshot : { ...previous, ...incoming };

    const copy = list.slice();
    copy[idx] = nextItem;

    return { sessions: copy, matched: true, changed: true };
  }

  if (update.mode === 'replace' && update.insertMissing && update.snapshot) {
    return { sessions: [update.snapshot, ...list], matched: false, changed: true };
  }

  return { sessions: list, matched: false, changed: false };
}

export function subscribeAgentSessionsSSE(opts: AgentSessionsSSEOpts) {
  if (typeof window === 'undefined') {
    return () => undefined;
  }

  let sseTimer: ReturnType<typeof setTimeout> | null = null;
  let reloadSeq = 0;
  let needReload = false;

  const applySessionProgressUpdate = (updated: Partial<AgentSession> | undefined) => {
    const current = opts.getSessions();

    const {
      sessions: next,
      matched,
      changed,
    } = mergeSessionProgress(current, { mode: 'merge', patch: updated });

    if (!matched) {
      return false;
    }

    if (changed && updated?.session_id) {
      const existing = current.find((s) => s.session_id === updated.session_id);
      const merged = next.find((s) => s.session_id === updated.session_id);

      if (existing && merged) {
        reconcileValue(existing, merged);
        opts.setSessions(current);
      }
    }

    return true;
  };

  const refreshSessionsAndDraw = async () => {
    if (!needReload) {
      return;
    }

    needReload = false;
    const seq = ++reloadSeq;

    try {
      const res = await api<{ sessions?: AgentSession[] }>(
        'GET',
        '/v1/sessions?include_closed=true'
      );

      if (seq === reloadSeq) {
        opts.setSessions(
          reconcileKeyedArray(opts.getSessions(), res.sessions || [], (s) => s.session_id)
        );
      }
    } catch {
      return;
    }
  };

  const onSSE = (ev: Event) => {
    if (!(ev instanceof CustomEvent)) {
      return;
    }

    // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
    const customEv = ev as CustomEvent<{ type?: string; payload?: { data?: AgentSession } }>;
    const t = customEv.detail.type || '';

    if (t !== 'session_progress' && t !== 'attention_updated') {
      return;
    }

    if (opts.getTab() !== 'sessions' || appStore.modalOpen || appStore.editing) {
      return;
    }

    if (t !== 'session_progress' || !applySessionProgressUpdate(customEv.detail.payload?.data)) {
      needReload = true;
    }

    if (sseTimer) {
      clearTimeout(sseTimer);
    }

    sseTimer = setTimeout(() => {
      sseTimer = null;
      void refreshSessionsAndDraw();
    }, 350);
  };

  window.addEventListener('fleet-sse', onSSE);

  return () => {
    window.removeEventListener('fleet-sse', onSSE);

    if (sseTimer) {
      clearTimeout(sseTimer);
      sseTimer = null;
    }
  };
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
