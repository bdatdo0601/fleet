import { untrack } from 'svelte';
import { isSessionSnapshot, isStaleSessionSnapshot } from '../agentsModals';
import { collectDeviceIPMap, type DevicesResponse } from '../agentsSpawn';
import { type AbortScope, api, createAbortScope, fetchPathsCatalog } from '../api';
import { fetchSessionOwners } from '../chat/sessionOwnerApi';
import {
  getStringProp,
  isNumber,
  type JsonObject,
  readErrorMessage,
  readJsonObject,
  toJsonValue,
} from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import type { SessionOwnerSummary } from '../triageTypes';
import type { AgentSession, PathsCatalog } from '../types';
import { appStore } from './app.svelte';

const IDENTITY_KEYS = [
  'name',
  'device',
  'harness',
  'backend',
  'repo',
  'branch',
  'cwd',
  'started_at',
  'full_raw_id',
  'remote_url',
  'fallback_links',
  'rex_session',
  'rex_block',
  'pid',
] as const;

function mergeIdentityFields(previous: AgentSession, snapshot: AgentSession) {
  const merged: AgentSession = { ...snapshot };

  for (const key of IDENTITY_KEYS) {
    if (merged[key] === undefined && previous[key] !== undefined) {
      Reflect.set(merged, key, previous[key]);
    }
  }

  return merged;
}

/** Progress events are full hub snapshots for volatile fields; omitted identity fields keep prior values. */
export function mergeSessionSnapshot(list: AgentSession[], snapshot: AgentSession | undefined) {
  if (!snapshot?.session_id) {
    return list;
  }

  const idx = list.findIndex((s) => s.session_id === snapshot.session_id);

  if (idx < 0) {
    return [snapshot, ...list];
  }

  const previous = list[idx];

  if (isStaleSessionSnapshot(previous, snapshot)) {
    return list;
  }

  const copy = list.slice();
  copy[idx] = mergeIdentityFields(previous, snapshot);

  return copy;
}

function isAbortLikeError(err: Error | string, signal: AbortSignal) {
  return signal.aborted || (err instanceof Error && err.name === 'AbortError');
}

class SessionsStore {
  sessions = $state<AgentSession[]>([]);
  owners = $state<Record<string, SessionOwnerSummary>>({});
  pathsCatalog = $state<PathsCatalog>({ paths: [], repos: [], workspaces: {} });
  deviceIPMap = $state<Record<string, string>>({});
  loadedOnce = $state(false);
  loading = $state(false);
  loadError = $state('');

  private activeCount = 0;
  private pathsCount = 0;
  private deviceIPsLoaded = false;
  private deviceIPsPromise: Promise<Record<string, string>> | null = null;
  private loadSeq = 0;
  private inFlightScope: AbortScope | null = null;
  private sseTimer: ReturnType<typeof setTimeout> | null = null;
  private pollTimer: ReturnType<typeof setInterval> | null = null;
  private lastSSESeq: number | null = null;
  private progressDuringLoad = new Map<string, AgentSession>();
  private unbindListeners: (() => void) | null = null;

  private canPoll() {
    if (typeof document === 'undefined' || document.hidden || this.inFlightScope) {
      return false;
    }

    return !(appStore.modalOpen || appStore.editing);
  }

  private readonly onVisibilityChange = () => {
    if (this.canPoll()) {
      void this.refresh({ silent: true });
    }
  };

  private readonly onOnline = () => {
    void this.refresh({ silent: true });
  };

  private readonly onSSE = (ev: Event) => {
    if (!(ev instanceof CustomEvent)) {
      return;
    }

    const detail = readJsonObject(toJsonValue(ev.detail));

    if (!detail) {
      return;
    }

    const type = getStringProp(detail, 'type');
    const payload = readJsonObject(detail.payload);
    this.handleSSE(type, payload ?? undefined);
  };

  private trackSSESeq(type: string, payload?: JsonObject) {
    const seq = isNumber(payload?.seq) && payload.seq > 0 ? payload.seq : 0;

    if (seq <= 0) {
      return;
    }

    if (type !== 'ready' && this.lastSSESeq !== null && seq > this.lastSSESeq + 1) {
      this.scheduleRefresh();
    }

    if (this.lastSSESeq === null || seq > this.lastSSESeq) {
      this.lastSSESeq = seq;
    }
  }

  private handleSessionProgressSSE(data: JsonObject | null) {
    if (isSessionSnapshot(data)) {
      if (this.inFlightScope) {
        this.progressDuringLoad.set(data.session_id, data);
      }

      if (this.loadedOnce) {
        this.applySnapshot(data);
      }

      return;
    }

    this.scheduleRefresh();
  }

  private handleSSE(type: string, payload?: JsonObject) {
    this.trackSSESeq(type, payload);

    if (type === 'ready') {
      if (payload?.reconnected) {
        void this.refresh({ silent: true });
      }

      return;
    }

    const data = readJsonObject(payload?.data);

    if (type === 'session_progress') {
      this.handleSessionProgressSSE(data);

      return;
    }

    const kind = getStringProp(data, 'kind');
    const agentAttention = type === 'attention_updated' && (!kind || kind === 'agent');

    if (
      agentAttention ||
      type === 'session_owners_updated' ||
      type === 'briefing_updated' ||
      type === 'topics_updated'
    ) {
      this.scheduleRefresh();
    }
  }

  private scheduleRefresh() {
    if (this.activeCount <= 0 || this.sseTimer) {
      return;
    }

    this.sseTimer = setTimeout(() => {
      this.sseTimer = null;

      if (this.activeCount <= 0) {
        return;
      }

      if (this.inFlightScope) {
        this.scheduleRefresh();
      } else {
        void this.refresh({ silent: true });
      }
    }, 350);
  }

  private startListeners() {
    if (this.unbindListeners || typeof window === 'undefined' || typeof document === 'undefined') {
      return;
    }

    window.addEventListener('fleet-sse', this.onSSE);
    window.addEventListener('fleet-online', this.onOnline);
    document.addEventListener('visibilitychange', this.onVisibilityChange);

    this.pollTimer = setInterval(() => {
      if (this.canPoll()) {
        void this.refresh({ silent: true });
      }
    }, 15_000);

    this.unbindListeners = () => {
      window.removeEventListener('fleet-sse', this.onSSE);
      window.removeEventListener('fleet-online', this.onOnline);
      document.removeEventListener('visibilitychange', this.onVisibilityChange);

      if (this.pollTimer) {
        clearInterval(this.pollTimer);
        this.pollTimer = null;
      }
    };
  }

  private stopListeners() {
    this.unbindListeners?.();
    this.unbindListeners = null;

    if (this.sseTimer) {
      clearTimeout(this.sseTimer);
      this.sseTimer = null;
    }

    this.inFlightScope?.dispose();
    this.inFlightScope = null;
    this.progressDuringLoad.clear();
    this.lastSSESeq = null;
  }

  acquire(opts?: { includePaths?: boolean }) {
    const includePaths = Boolean(opts?.includePaths);
    this.activeCount += 1;

    if (includePaths) {
      this.pathsCount += 1;
    }

    if (this.activeCount === 1) {
      this.startListeners();
    }

    untrack(() => {
      void this.refresh({ includePaths });
    });
    let released = false;

    return () => {
      if (released) {
        return;
      }

      released = true;
      this.activeCount = Math.max(0, this.activeCount - 1);

      if (includePaths) {
        this.pathsCount = Math.max(0, this.pathsCount - 1);
      }

      if (this.activeCount === 0) {
        this.stopListeners();
      }
    };
  }

  ensureDeviceIPs() {
    if (this.deviceIPsLoaded) {
      return Promise.resolve(this.deviceIPMap);
    }

    if (this.deviceIPsPromise) {
      return this.deviceIPsPromise;
    }

    this.deviceIPsPromise = api<DevicesResponse>('GET', '/v1/devices')
      .then((devRes) => {
        const nextIPs = collectDeviceIPMap(devRes.devices);
        this.deviceIPMap = reconcileValue(this.deviceIPMap, nextIPs);
        this.deviceIPsLoaded = true;

        return this.deviceIPMap;
      })
      .catch(() => this.deviceIPMap)
      .finally(() => {
        this.deviceIPsPromise = null;
      });

    return this.deviceIPsPromise;
  }

  applySnapshot(snapshot: AgentSession | undefined) {
    if (!snapshot?.session_id) {
      return;
    }

    const merged = mergeSessionSnapshot(this.sessions, snapshot);
    this.sessions = reconcileKeyedArray(this.sessions, merged, (s) => s.session_id);
  }

  private fetchRefreshData(signal: AbortSignal, wantPaths: boolean) {
    return Promise.all([
      api<{ sessions?: AgentSession[] }>('GET', '/v1/sessions?include_closed=true', undefined, {
        signal,
      }),
      appStore.isAdmin
        ? fetchSessionOwners(signal).catch(() => this.owners)
        : Promise.resolve<Record<string, SessionOwnerSummary>>({}),
      wantPaths
        ? fetchPathsCatalog('', { signal }).catch(() => this.pathsCatalog)
        : Promise.resolve(this.pathsCatalog),
    ]);
  }

  private applyRefreshResult(
    res: { sessions?: AgentSession[] },
    nextOwners: Record<string, SessionOwnerSummary>,
    nextPaths: PathsCatalog,
    wantPaths: boolean
  ) {
    let merged = Array.isArray(res.sessions) ? res.sessions : [];

    for (const snapshot of this.progressDuringLoad.values()) {
      merged = mergeSessionSnapshot(merged, snapshot);
    }

    this.sessions = reconcileKeyedArray(this.sessions, merged, (s) => s.session_id);
    this.owners = reconcileValue(this.owners, nextOwners);

    if (wantPaths) {
      this.pathsCatalog = reconcileValue(this.pathsCatalog, nextPaths);
    }

    this.loadedOnce = true;
    this.loadError = '';
  }

  async refresh(opts?: { silent?: boolean; includePaths?: boolean; signal?: AbortSignal }) {
    this.inFlightScope?.dispose();
    this.progressDuringLoad.clear();
    const scope = createAbortScope(opts?.signal);
    this.inFlightScope = scope;
    const seq = ++this.loadSeq;
    const wantPaths = Boolean(opts?.includePaths) || this.pathsCount > 0;
    this.loading = !this.loadedOnce;

    if (!opts?.silent) {
      this.loadError = '';
    }

    void this.ensureDeviceIPs();

    try {
      const [res, nextOwners, nextPaths] = await this.fetchRefreshData(scope.signal, wantPaths);

      if (seq !== this.loadSeq || scope.signal.aborted) {
        return false;
      }

      this.applyRefreshResult(res, nextOwners, nextPaths, wantPaths);

      return true;
    } catch (err) {
      const errVal = err instanceof Error ? err : String(err);

      if (seq === this.loadSeq && !isAbortLikeError(errVal, scope.signal)) {
        this.loadError = readErrorMessage(err, 'Failed to load sessions');
      }

      return false;
    } finally {
      scope.dispose();

      if (this.inFlightScope === scope) {
        this.inFlightScope = null;
        this.progressDuringLoad.clear();
      }

      if (seq === this.loadSeq) {
        this.loading = false;
      }
    }
  }

  reset() {
    this.stopListeners();
    this.activeCount = 0;
    this.pathsCount = 0;
    this.loadSeq += 1;
    this.deviceIPsLoaded = false;
    this.deviceIPsPromise = null;
    this.sessions = [];
    this.owners = {};
    this.pathsCatalog = { paths: [], repos: [], workspaces: {} };
    this.deviceIPMap = {};
    this.loadedOnce = false;
    this.loading = false;
    this.loadError = '';
  }
}

export const sessionsStore = new SessionsStore();
