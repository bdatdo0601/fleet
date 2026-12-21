import { api } from '../../../lib/api';
import { disconnectMCPOAuth, startMCPOAuth } from '../../../lib/chat/oauth';
import type {
  DoctorCheckResult,
  DoctorReport,
  MCPServerConfig,
  MCPServerStatus,
  SettingsDraft,
  TimerRecord,
} from '../../../lib/chat/settings';
import { isNumber, type JsonValue, readErrorMessage } from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';

async function runToastAction(fn: () => Promise<void>, okMsg: string, errFallback: string) {
  try {
    await fn();
    appStore.toast(okMsg, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, errFallback), 'error');

    return false;
  }
}

export function testOpenRouterAction() {
  return runToastAction(
    () => api('POST', '/v1/assistant/test').then(() => undefined),
    'OpenRouter connection OK',
    'Connection test failed'
  );
}

export function clearCachedServerLocationAction() {
  return runToastAction(
    () => api('DELETE', '/v1/assistant/location').then(() => undefined),
    'Cleared cached server location',
    'Failed clearing location'
  );
}

export function resetSandboxAction() {
  const channel =
    ('localStorage' in globalThis ? globalThis.localStorage.getItem('fleet_chat_channel') : null) ||
    'general';

  return runToastAction(
    () =>
      api('POST', '/v1/assistant/sandbox/reset', { channel, clear_output: true }).then(
        () => undefined
      ),
    'Sandbox reset',
    'Reset failed'
  );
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
    });

    if (popupBlocked && startRes.authorize_url) {
      appStore.toast('Popup blocked — tap Open Sign-In Tab to continue', 'warn');

      return startRes.authorize_url;
    }
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'OAuth start failed'), 'error');
  }

  return '';
}

export function disconnectMCPOAuthAction(srvName: string) {
  return runToastAction(
    () => disconnectMCPOAuth(srvName).then(() => undefined),
    `Disconnected OAuth for ${srvName}`,
    'OAuth disconnect failed'
  );
}

interface RestartMCPResponse {
  status?: string;
  next_step?: string;
  tool_count?: number;
  added_tools?: JsonValue[];
  removed_tools?: JsonValue[];
}

export async function restartMCPServerAction(srvName: string) {
  try {
    const r = await api<RestartMCPResponse>(
      'POST',
      `/v1/assistant/mcp/${encodeURIComponent(srvName)}/restart`
    );

    if (r.status === 'oauth_required') {
      appStore.toast(r.next_step || `${srvName} requires OAuth sign-in`, 'warn');

      return;
    }

    const count = isNumber(r.tool_count) ? r.tool_count : 0;
    const added = Array.isArray(r.added_tools) ? r.added_tools.length : 0;
    const removed = Array.isArray(r.removed_tools) ? r.removed_tools.length : 0;
    const diff = added || removed ? ` (+${added}/-${removed})` : '';
    appStore.toast(`Restarted ${srvName} (${count} tool(s)${diff})`, 'ok');
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Restart failed'), 'error');
  }
}

export async function syncDiscordChannelsAction(draft: SettingsDraft) {
  try {
    const res = await api<{
      sync?: {
        guild_id?: string;
        channels?: { [key: string]: string };
        created_in_discord?: JsonValue[];
        adopted_in_discord?: JsonValue[];
      };
    }>('POST', '/v1/assistant/discord/sync');

    const s = res.sync || {};

    if (s.guild_id) {
      draft.discord.guild_id = s.guild_id;
    }

    if (s.channels) {
      draft.discChannelsJson = JSON.stringify(s.channels, null, 2);
    }

    appStore.toast(
      `Synced ${Object.keys(s.channels || {}).length} Discord channel(s) (created: ${(s.created_in_discord || []).length}, adopted: ${(s.adopted_in_discord || []).length})`,
      'ok'
    );
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Sync failed'), 'error');
  }
}

export function testDiscordAlertAction() {
  return runToastAction(
    () => api('POST', '/v1/assistant/notifications/test').then(() => undefined),
    'Test Discord alert sent',
    'Test alert failed'
  );
}

export function addMorningBriefingTimerAction() {
  return runToastAction(
    () =>
      api('POST', '/v1/assistant/timers', {
        channel_id: 'briefing',
        name: 'morning-briefing',
        schedule_kind: 'cron',
        cron_expr: '0 8 * * 1-5',
        prompt:
          "Morning briefing: check waiting Fleet agents, unread Slack channels, and today's calendar/vault tasks, then send a concise summary.",
      }).then(() => undefined),
    'Added 8:00 AM weekday briefing timer',
    'Failed adding timer'
  );
}

export function deleteTimerAction(t: TimerRecord) {
  return runToastAction(
    () => api('DELETE', `/v1/assistant/timers/${encodeURIComponent(t.id)}`).then(() => undefined),
    `Deleted timer ${t.name || t.id}`,
    'Failed deleting timer'
  );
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
