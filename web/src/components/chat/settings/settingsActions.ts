import { api } from '../../../lib/api';
import { startMCPOAuth } from '../../../lib/chat/oauth';
import { parseCronToPreset, toDatetimeLocalValue } from '../../../lib/chat/schedules';
import type {
  DoctorCheckResult,
  DoctorReport,
  MCPServerConfig,
  MCPServerStatus,
  SettingsFormState,
  TimerRecord,
} from '../../../lib/chat/settings';
import { isNumber, type JsonObject, type JsonValue, readErrorMessage } from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';

export interface InlineTimerFormState {
  editingTimer: TimerRecord | null;
  timerName: string;
  timerChannel: string;
  timerKind: 'cron' | 'interval' | 'once';
  timerFreq: string;
  timerTime: string;
  timerWeekdays: number[];
  timerCustomCron: string;
  timerIntervalVal: string;
  timerIntervalUnit: 'minutes' | 'hours';
  timerFireAt: string;
  timerPrompt: string;
  timerModel: string;
  timerMaxRuns: string;
  timerExpiresAt: string;
}

export async function testOpenRouterAction() {
  try {
    await api('POST', '/v1/assistant/test');
    appStore.toast('OpenRouter connection OK', 'ok');
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Connection test failed', 'error');
  }
}

export async function clearCachedServerLocationAction() {
  try {
    await api('DELETE', '/v1/assistant/location');
    appStore.toast('Cleared cached server location', 'ok');
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed clearing location', 'error');
  }
}

export async function resetSandboxAction() {
  const channel =
    (typeof localStorage !== 'undefined' ? localStorage.getItem('fleet_chat_channel') : null) ||
    'general';

  try {
    await api('POST', '/v1/assistant/sandbox/reset', { channel, clear_output: true });
    appStore.toast('Sandbox reset', 'ok');
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Reset failed', 'error');
  }
}

export async function loadMCPStatusData() {
  const res = await api<{ servers?: MCPServerConfig[]; statuses?: MCPServerStatus[] }>(
    'GET',
    '/v1/assistant/mcp'
  );

  const servers = Array.isArray(res.servers) ? res.servers : [];
  const statusByName = new Map<string, MCPServerStatus>();

  for (const st of res.statuses || []) {
    if (st.name) {
      statusByName.set(st.name, st);
    }
  }

  return { servers, statusByName };
}

export async function connectMCPOAuthAction(srv: MCPServerConfig) {
  try {
    const { startRes, popupBlocked } = await startMCPOAuth(srv.name, {
      explicitRedirectURI: srv.oauth?.redirect_uri,
      preferOriginRedirect: true,
      warnIfInsecure: true,
      toastFn: (msg, kind) => appStore.toast(msg, kind),
    });

    if (popupBlocked && startRes.authorize_url) {
      appStore.toast('Popup blocked — tap Open Sign-In Tab to continue', 'warn');

      return startRes.authorize_url;
    }
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'OAuth start failed', 'error');
  }

  return '';
}

export async function disconnectMCPOAuthAction(srvName: string) {
  try {
    await api('DELETE', `/v1/assistant/mcp/${encodeURIComponent(srvName)}/oauth`);
    appStore.toast(`Disconnected OAuth for ${srvName}`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'OAuth disconnect failed', 'error');

    return false;
  }
}

interface RestartMCPResponse {
  status?: string;
  next_step?: string;
  tool_count?: number;
  added_tools?: JsonValue[];
  removed_tools?: JsonValue[];
}

function notifyMCPRestartResult(srvName: string, r: RestartMCPResponse | null) {
  if (r?.status === 'oauth_required') {
    appStore.toast(r.next_step || `${srvName} requires OAuth sign-in`, 'warn');

    return;
  }

  const count = isNumber(r?.tool_count) ? r.tool_count : 0;
  const added = Array.isArray(r?.added_tools) ? r.added_tools.length : 0;
  const removed = Array.isArray(r?.removed_tools) ? r.removed_tools.length : 0;
  const diff = added || removed ? ` (+${added}/-${removed})` : '';
  appStore.toast(`Restarted ${srvName} (${count} tool(s)${diff})`, 'ok');
}

export async function restartMCPServerAction(srvName: string) {
  try {
    const r = await api<RestartMCPResponse>(
      'POST',
      `/v1/assistant/mcp/${encodeURIComponent(srvName)}/restart`
    );

    notifyMCPRestartResult(srvName, r);
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Restart failed'), 'error');
  }
}

export async function syncDiscordChannelsAction(form: SettingsFormState) {
  try {
    const res = await api<{
      sync?: {
        guild_id?: string;
        ping_channel_id?: string;
        channels?: Record<string, string>;
        created_in_discord?: JsonValue[];
        adopted_in_discord?: JsonValue[];
      };
    }>('POST', '/v1/assistant/discord/sync');

    const s = res.sync || {};

    if (s.guild_id) {
      form.discGuildId = s.guild_id;
    }

    if (s.ping_channel_id) {
      form.discPingId = s.ping_channel_id;
    }

    if (s.channels) {
      form.discChannelsJson = JSON.stringify(s.channels, null, 2);
    }

    appStore.toast(
      `Synced ${Object.keys(s.channels || {}).length} Discord channel(s) (created: ${(s.created_in_discord || []).length}, adopted: ${(s.adopted_in_discord || []).length})`,
      'ok'
    );
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Sync failed', 'error');
  }
}

export async function testDiscordAlertAction() {
  try {
    await api('POST', '/v1/assistant/notifications/test');
    appStore.toast('Test Discord alert sent', 'ok');
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Test alert failed', 'error');
  }
}

export async function addMorningBriefingTimerAction() {
  try {
    await api('POST', '/v1/assistant/timers', {
      channel_id: 'briefing',
      name: 'morning-briefing',
      schedule_kind: 'cron',
      cron_expr: '0 8 * * 1-5',
      prompt:
        "Morning briefing: check waiting Fleet agents, unread Slack channels, and today's calendar/vault tasks, then send a concise summary.",
    });
    appStore.toast('Added 8:00 AM weekday briefing timer', 'ok');

    return true;
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed adding timer', 'error');

    return false;
  }
}

export async function deleteTimerAction(t: TimerRecord) {
  try {
    await api('DELETE', `/v1/assistant/timers/${encodeURIComponent(t.id)}`);
    appStore.toast(`Deleted timer ${t.name || t.id}`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(err instanceof Error ? err.message : 'Failed deleting timer', 'error');

    return false;
  }
}

export async function runDoctorAction() {
  try {
    const rep = await api<DoctorReport>('GET', '/v1/assistant/doctor');
    const emptyChecks: DoctorCheckResult[] = [];

    return Array.isArray(rep.checks) ? rep.checks : emptyChecks;
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Doctor check failed'), 'error');

    return null;
  }
}

export function buildNewTimerState() {
  return {
    editingTimer: null,
    timerName: '',
    timerChannel: 'briefing',
    timerKind: 'cron',
    timerFreq: 'weekly',
    timerTime: '16:00',
    timerWeekdays: [5],
    timerCustomCron: '0 16 * * 5',
    timerIntervalVal: '30',
    timerIntervalUnit: 'minutes',
    timerFireAt: '',
    timerPrompt: '',
    timerModel: '',
    timerMaxRuns: '',
    timerExpiresAt: '',
  } satisfies InlineTimerFormState;
}

function resolveTimerKind(rawKind: string | undefined) {
  const kind = (rawKind || 'cron').toLowerCase();

  if (kind === 'interval') {
    return 'interval' as const;
  }

  return kind === 'once' ? ('once' as const) : ('cron' as const);
}

function computeEditTimerInterval(intervalSeconds: number | undefined) {
  const initSec = intervalSeconds || 1800;
  const useHours = initSec >= 3600 && initSec % 3600 === 0;

  const unitVal = useHours
    ? Math.max(1, Math.round(initSec / 3600))
    : Math.max(1, Math.round(initSec / 60));

  return {
    timerIntervalVal: String(unitVal),
    timerIntervalUnit: useHours ? ('hours' as const) : ('minutes' as const),
  };
}

export function buildEditTimerState(timer: TimerRecord) {
  const timerKind = resolveTimerKind(timer.schedule_kind);

  const preset =
    timerKind === 'cron'
      ? parseCronToPreset(timer.cron_expr)
      : {
          frequency: 'weekly' as const,
          timeHHMM: '16:00',
          weekdays: [5],
          customCron: '0 16 * * 5',
        };

  const intervalCfg = computeEditTimerInterval(timer.interval_seconds);

  return {
    editingTimer: timer,
    timerName: timer.name || '',
    timerChannel: timer.channel_id || 'general',
    timerKind,
    timerFreq: preset.frequency,
    timerTime: preset.timeHHMM || '09:00',
    timerWeekdays: preset.weekdays.length > 0 ? [...preset.weekdays] : [5],
    timerCustomCron: preset.customCron || '0 16 * * 5',
    timerIntervalVal: intervalCfg.timerIntervalVal,
    timerIntervalUnit: intervalCfg.timerIntervalUnit,
    timerFireAt: timer.fire_at ? toDatetimeLocalValue(timer.fire_at) : '',
    timerPrompt: timer.prompt || '',
    timerModel: timer.model || '',
    timerMaxRuns: Number(timer.max_runs) > 0 ? String(timer.max_runs) : '',
    timerExpiresAt: timer.expires_at ? toDatetimeLocalValue(timer.expires_at) : '',
  } satisfies InlineTimerFormState;
}

function applyInlineTimerExpiry(payload: JsonObject, timerExpiresAt: string, isEdit: boolean) {
  if (timerExpiresAt) {
    const expMs = Date.parse(timerExpiresAt);

    if (!Number.isNaN(expMs)) {
      payload.expires_at = new Date(expMs).toISOString();
    }
  } else if (isEdit) {
    payload.expires_at = '';
  }
}

function applyInlineTimerScheduleField(
  payload: JsonObject,
  state: InlineTimerFormState,
  currentTimerCronExpr: string
) {
  if (state.timerKind === 'cron') {
    if (currentTimerCronExpr.split(/\s+/).length !== 5) {
      return 'Enter a valid 5-field cron expression';
    }

    payload.cron_expr = currentTimerCronExpr;

    return '';
  }

  if (state.timerKind === 'interval') {
    const rawN = Number.parseFloat(state.timerIntervalVal || '0');

    if (!Number.isFinite(rawN) || rawN <= 0) {
      return 'Interval must be > 0';
    }

    payload.interval_seconds = Math.max(
      60,
      Math.round(rawN * (state.timerIntervalUnit === 'hours' ? 3600 : 60))
    );

    return '';
  }

  if (!state.timerFireAt) {
    return 'Run time is required for one-shot timers';
  }

  const fireMs = Date.parse(state.timerFireAt);

  if (Number.isNaN(fireMs)) {
    return 'Invalid run timestamp';
  }

  payload.fire_at = new Date(fireMs).toISOString();

  return '';
}

export function buildInlineTimerPayload(state: InlineTimerFormState, currentTimerCronExpr: string) {
  const name = state.timerName.trim();
  const prompt = state.timerPrompt.trim();

  if (!(name && prompt)) {
    return { error: 'Name and prompt are required', payload: null, name };
  }

  const isEdit = Boolean(state.editingTimer?.id);

  const payload: JsonObject = {
    name,
    prompt,
    channel_id: state.timerChannel.trim() || 'general',
    schedule_kind: state.timerKind,
    model: state.timerModel.trim(),
    max_runs: Number.parseInt(state.timerMaxRuns || '0', 10) || 0,
  };

  applyInlineTimerExpiry(payload, state.timerExpiresAt, isEdit);
  const error = applyInlineTimerScheduleField(payload, state, currentTimerCronExpr);

  if (error) {
    return { error, payload: null, name };
  }

  return { error: '', payload, name };
}
