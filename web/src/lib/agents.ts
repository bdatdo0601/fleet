import { ApiError, api } from './api';
import {
  getArrayProp,
  getObjectProp,
  getStringProp,
  isString,
  parseJsonArray,
  readErrorMessage,
  readJsonObject,
} from './decode';
import { appStore } from './stores/app.svelte';
import type {
  AgentCapabilities,
  AgentLiveProgress,
  AgentSession,
  BadgeVariant,
  ProviderCapabilityRule,
  ProviderNode,
} from './types';

export interface BucketedAgentSessions {
  waiting: AgentSession[];
  working: AgentSession[];
  waitingProcess: AgentSession[];
  idle: AgentSession[];
  stale: AgentSession[];
}

export type AgentStateChip = 'live' | 'waiting' | 'working' | 'waiting_process' | 'idle' | 'all';

export interface AgentFacetFilters {
  device: string;
  harness: string;
  repo: string;
  query: string;
}

export interface ParsedCapError {
  isCapError: boolean;
  errorCode: string;
  capability: string;
  reason: string;
  alternatives: string[];
  message: string;
}

export interface FollowUpResponse {
  session_id: string;
  via: string;
  mode: string;
}

export interface SpawnSessionResponse {
  session_id: string;
  session_name: string;
  harness: string;
  backend: string;
  target_device: string;
  session?: AgentSession;
}

export interface RespondPayload {
  action_id: string;
  decision: 'approve' | 'deny' | 'answer';
  option_index?: number;
  answer?: string;
}

export interface RespondResult {
  decision: string;
  via: string;
}

export interface SessionArtifactPreview {
  text: string;
  kind: 'markdown' | 'diff';
}

export function bucketAgentSessions(sessions?: AgentSession[] | null) {
  const waiting: AgentSession[] = [];
  const working: AgentSession[] = [];
  const waitingProcess: AgentSession[] = [];
  const idle: AgentSession[] = [];
  const stale: AgentSession[] = [];

  for (const s of sessions || []) {
    if (!s.live || s.state === 'closed' || s.state === 'exited') {
      stale.push(s);
    } else if (s.state === 'waiting_permission' || s.state === 'waiting_question') {
      waiting.push(s);
    } else if (s.state === 'working') {
      working.push(s);
    } else if (s.state === 'waiting_process') {
      waitingProcess.push(s);
    } else {
      idle.push(s);
    }
  }

  waiting.sort((a, b) => (b.waiting_seconds || 0) - (a.waiting_seconds || 0));
  waitingProcess.sort((a, b) => (b.waiting_seconds || 0) - (a.waiting_seconds || 0));

  return { waiting, working, waitingProcess, idle, stale } satisfies BucketedAgentSessions;
}

export interface AttentionStateBadge {
  label: string;
  variant: BadgeVariant;
}

export function formatAttentionStateBadge(st?: string) {
  const s = (st || '').toLowerCase();

  switch (s) {
    case 'waiting_permission':
      return { label: 'Needs Approval', variant: 'warn' } satisfies AttentionStateBadge;
    case 'waiting_question':
      return { label: 'Needs Answer', variant: 'warn' } satisfies AttentionStateBadge;
    case 'idle':
    case 'idle_finished':
      return { label: 'Idle · Ready', variant: 'info' } satisfies AttentionStateBadge;
    case 'needs_user':
      return { label: 'Needs Action', variant: 'warn' } satisfies AttentionStateBadge;
    default:
      return { label: st || 'Open', variant: 'neutral' } satisfies AttentionStateBadge;
  }
}

export function canRemoteApproveAgent(ag?: AgentSession | null) {
  const caps = ag?.effective_capabilities || ag?.capabilities || null;

  return Boolean(caps?.remote_approve?.ok);
}

export function agentStateVariant(st: string, live?: boolean) {
  if (!live || st === 'closed' || st === 'exited') {
    return (st === 'closed' || st === 'exited' ? 'danger' : 'neutral') satisfies BadgeVariant;
  }

  if (st === 'working' || st === 'waiting_process') {
    return 'info' satisfies BadgeVariant;
  }

  if (st === 'waiting_permission' || st === 'waiting_question') {
    return 'warn' satisfies BadgeVariant;
  }

  return 'neutral' satisfies BadgeVariant;
}

export function sessionCaps(
  ag?: Pick<AgentSession, 'effective_capabilities' | 'capabilities'> | null
) {
  return (ag?.effective_capabilities ?? ag?.capabilities ?? {}) satisfies AgentCapabilities;
}

export function getCapStatus(caps: AgentCapabilities, key: keyof AgentCapabilities) {
  const val = caps[key];

  if (val !== undefined && !isString(val)) {
    return val;
  }

  return undefined;
}

export interface CapabilityBadgeItem {
  label: string;
  text: string;
  variant: BadgeVariant;
  title: string;
}

export function capabilityBadgeItems(caps: AgentCapabilities = {}) {
  const defs: [string, keyof AgentCapabilities][] = [
    ['Idle FU', 'follow_up_idle'],
    ['Queue', 'queue_while_busy'],
    ['Steer', 'steer_mid_turn'],
    ['Stream', 'live_stream'],
    ['Approve', 'remote_approve'],
    ['Ask', 'turn_reply'],
    ['Artifacts', 'read_artifacts'],
  ];

  return defs.map(([label, key]) => {
    const st = getCapStatus(caps, key);
    const ok = Boolean(st?.ok);
    const title = (st && (st.via || st.reason || st.code)) || (ok ? 'available' : 'unavailable');

    return {
      label,
      text: ok ? `${label}: ${st?.via || 'ok'}` : `${label}: no`,
      variant: ok ? 'ok' : 'neutral',
      title,
    } satisfies CapabilityBadgeItem;
  });
}

export function formatLiveProgressSummary(lp?: AgentLiveProgress | null) {
  if (!lp) {
    return '';
  }

  const parts: string[] = [];

  if (lp.phase) {
    parts.push(lp.phase);
  }

  if (Array.isArray(lp.steps) && lp.steps.length > 0) {
    const done = lp.steps.filter((s) => s.status === 'done' || s.status === 'completed').length;
    parts.push(`${done}/${lp.steps.length} steps`);
  }

  if (Array.isArray(lp.files_touched) && lp.files_touched.length > 0) {
    parts.push(`${lp.files_touched.length} file${lp.files_touched.length === 1 ? '' : 's'}`);
  }

  if (lp.last_error) {
    parts.push(`err: ${lp.last_error}`);
  }

  if (parts.length === 0 && lp.recent_text) {
    parts.push(lp.recent_text);
  }

  return parts.join(' · ');
}

export function parseCapError(cause: unknown) {
  const apiErr = cause instanceof ApiError ? cause : null;
  const fallbackMsg = readErrorMessage(cause, 'Request failed') || 'Request failed';
  const causeObj = apiErr ? null : readJsonObject(cause);
  const d = apiErr ? apiErr.data : getObjectProp(causeObj, 'data');
  const reason = getStringProp(d, 'reason');
  const capability = getStringProp(d, 'capability');

  if (!(d && (reason || capability))) {
    return {
      isCapError: false,
      errorCode: '',
      capability: '',
      reason: '',
      alternatives: [],
      message: fallbackMsg,
    } satisfies ParsedCapError;
  }

  const alts: string[] = [];

  for (const item of getArrayProp(d, 'supported_alternatives')) {
    if (isString(item) && item.length > 0) {
      alts.push(item);
    }
  }

  const errorCode = getStringProp(d, 'error') || 'capability_error';

  return {
    isCapError: true,
    errorCode,
    capability,
    reason: reason || fallbackMsg,
    alternatives: alts,
    message: fallbackMsg,
  } satisfies ParsedCapError;
}

export function parseQuestionOptions(rawOptions?: string | null) {
  const empty: string[] = [];

  if (!rawOptions) {
    return empty;
  }

  try {
    const parsed = parseJsonArray(rawOptions);

    if (parsed) {
      return parsed.slice(0, 4).map((opt) => (isString(opt) ? opt : JSON.stringify(opt)));
    }
  } catch {
    return empty;
  }

  return empty;
}

export function canControlSession(
  ag: Pick<AgentSession, 'device'>,
  isAdmin: boolean,
  callerName?: string
) {
  return isAdmin || Boolean(callerName && ag.device === callerName);
}

export function isNodeOnline(nodes: ProviderNode[] | null | undefined, devName: string) {
  return Boolean((nodes || []).find((n) => n.device === devName && n.online));
}

export function filterSessionsByFacets<T extends AgentSession>(
  sessions: readonly T[],
  filters: Partial<AgentFacetFilters>
) {
  const q = (filters.query || '').trim().toLowerCase();

  return sessions.filter((s) => {
    if (filters.device && s.device !== filters.device) {
      return false;
    }

    if (filters.harness && s.harness !== filters.harness) {
      return false;
    }

    if (filters.repo && s.repo !== filters.repo) {
      return false;
    }

    if (!q) {
      return true;
    }

    return [
      s.name,
      s.title,
      s.summary,
      s.repo,
      s.branch,
      s.cwd,
      s.session_id,
      s.device,
      s.harness,
      s.backend,
    ].some((v) => (v || '').toLowerCase().includes(q));
  });
}

const STATE_CHIP_PREDICATES: Record<AgentStateChip, (s: AgentSession) => boolean> = {
  all: () => true,
  live: (s) => Boolean(s.live),
  waiting: (s) =>
    Boolean(s.live) && (s.state === 'waiting_permission' || s.state === 'waiting_question'),
  working: (s) => Boolean(s.live) && s.state === 'working',
  waiting_process: (s) => Boolean(s.live) && s.state === 'waiting_process',
  idle: (s) => Boolean(s.live) && s.state === 'idle',
};

export function filterSessionsByStateChip<T extends AgentSession>(
  sessions: readonly T[],
  chip: AgentStateChip
) {
  return sessions.filter(STATE_CHIP_PREDICATES[chip]);
}

export function computeScopeLiveStats(
  sessions: AgentSession[],
  isAdmin: boolean,
  deviceFilter: string,
  callerName?: string
) {
  const scopeDevice = isAdmin ? deviceFilter : callerName || '';
  const liveByHarness = { claude: 0, codex: 0, antigravity: 0 };
  let totalLiveForScope = 0;

  for (const s of sessions) {
    if (!s.live) {
      continue;
    }

    if (scopeDevice && s.device !== scopeDevice) {
      continue;
    }

    totalLiveForScope++;

    if (s.harness === 'claude' || s.harness === 'codex' || s.harness === 'antigravity') {
      liveByHarness[s.harness]++;
    }
  }

  return { scopeDevice, liveByHarness, totalLiveForScope };
}

export interface ProviderRuleBadge {
  text: string;
  variant: BadgeVariant;
}

export function providerRuleBadge(rule?: ProviderCapabilityRule | null) {
  if (!rule?.supported) {
    return { text: 'no', variant: 'neutral' } satisfies ProviderRuleBadge;
  }

  if (rule.requires_runtime_check) {
    return { text: `probe (${rule.mechanism || ''})`, variant: 'warn' } satisfies ProviderRuleBadge;
  }

  return { text: rule.mechanism || 'yes', variant: 'ok' } satisfies ProviderRuleBadge;
}

export function formatRepoLabel(ag: Pick<AgentSession, 'repo' | 'branch' | 'cwd'>, fallback = '') {
  return ag.repo ? (ag.branch ? `${ag.repo}@${ag.branch}` : ag.repo) : ag.cwd || fallback;
}

export function isUnsafeObjectKey(key: string) {
  return key === '__proto__' || key === 'constructor' || key === 'prototype';
}

export function sendSessionFollowUp(sid: string, message: string, mode = 'auto') {
  return api<FollowUpResponse>('POST', `/v1/sessions/${encodeURIComponent(sid)}/follow-up`, {
    message,
    mode,
  });
}

export async function readSessionArtifact(
  sid: string,
  query: string,
  kind: 'markdown' | 'diff' = 'diff'
) {
  const res = await api<{ content?: string }>(
    'GET',
    `/v1/sessions/${encodeURIComponent(sid)}/artifacts/read?${query}`
  );

  return {
    text: res.content || '(empty)',
    kind,
  } satisfies SessionArtifactPreview;
}

export function respondToSessionAction(
  ag: Pick<AgentSession, 'session_id' | 'pending_action'>,
  payload: Omit<RespondPayload, 'action_id'>,
  onDone?: (res: RespondResult | null) => void | Promise<void>
) {
  return respondToPendingSession(
    ag.session_id,
    { action_id: ag.pending_action?.action_id || '', ...payload },
    onDone
  );
}

export async function respondToPendingSession(
  sid: string,
  payload: RespondPayload,
  onDone?: (res: RespondResult | null) => void | Promise<void>
) {
  try {
    const res = await api<RespondResult>(
      'POST',
      `/v1/sessions/${encodeURIComponent(sid)}/respond`,
      payload
    );

    appStore.toast(`Sent ${res.decision} via ${res.via}`, 'ok');

    if (onDone) {
      await onDone(res);
    }

    return true;
  } catch (err) {
    const apiErr = err instanceof ApiError ? err : null;
    const code = getStringProp(apiErr?.data, 'error');

    if (code === 'action_already_resolved' || apiErr?.status === 409) {
      appStore.toast('Already resolved locally', 'info');

      if (onDone) {
        await onDone(null);
      }

      return false;
    }

    appStore.toast(err instanceof Error ? err.message : 'Failed to send response', 'error');

    return false;
  }
}

export async function closeSession(ag: AgentSession, onDone?: () => void | Promise<void>) {
  const ok = await appStore.confirmDialog(
    'Close Agent Session?',
    `Terminate ${ag.name || ag.session_id} (${ag.harness}:${ag.backend}) on ${ag.device}?`,
    'Close Session',
    true
  );

  if (!ok) {
    return false;
  }

  try {
    const res = await api<{ worker_online?: boolean }>(
      'POST',
      `/v1/sessions/${encodeURIComponent(ag.session_id)}/close`,
      {}
    );

    appStore.toast(
      res.worker_online
        ? `Closed ${ag.name || ag.session_id} on ${ag.device}`
        : `Marked ${ag.name || ag.session_id} closed (node offline)`,
      res.worker_online ? 'ok' : 'warn'
    );

    if (onDone) {
      await onDone();
    }

    return true;
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to close session', 'error');

    return false;
  }
}

function formatCloseScope(deviceFilter: string) {
  if (deviceFilter) {
    return `on ${deviceFilter}`;
  }

  if (appStore.isAdmin) {
    return 'across all devices';
  }

  return `on ${appStore.caller?.name || 'this device'}`;
}

export async function closeAllAgents(
  harness: string,
  label: string,
  deviceFilter: string,
  liveCount: number,
  onDone?: () => void | Promise<void>
) {
  const scopeDev = formatCloseScope(deviceFilter);
  const countTxt = liveCount > 0 ? ` (${liveCount} live)` : '';

  const ok = await appStore.confirmDialog(
    `Close ${label}?`,
    `Close ${label.toLowerCase()} ${scopeDev}${countTxt}?`,
    `Close ${label}`,
    true
  );

  if (!ok) {
    return false;
  }

  try {
    const res = await api<{ devices?: string[]; closed?: number }>(
      'POST',
      '/v1/sessions/close-all',
      {
        harness,
        device: deviceFilter || '',
      }
    );

    const devs = (res.devices || []).join(', ') || 'none';
    appStore.toast(`Closed ${res.closed || 0} ${label.toLowerCase()} (${devs})`, 'ok');

    if (onDone) {
      await onDone();
    }

    return true;
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed to close sessions', 'error');

    return false;
  }
}
