import {
  type JsonObject,
  type JsonValue,
  parseJsonArray,
  parseJsonObject,
  parseJsonValue,
} from '../decode';
import type {
  AssistantConfig,
  DoctorCheckResult,
  DoctorReport,
  MCPServerConfig,
  MCPServerStatus,
  TimerRecord,
} from './settingsTypes';

export type {
  AssistantConfig,
  DoctorCheckResult,
  DoctorReport,
  MCPServerConfig,
  MCPServerStatus,
  TimerRecord,
};

export type SettingsTabId = 'general' | 'models' | 'integrations' | 'sandbox' | 'alerts' | 'timers';

export const SETTINGS_TABS: readonly { readonly id: SettingsTabId; readonly label: string }[] = [
  { id: 'general', label: 'General' },
  { id: 'models', label: 'Models & AI' },
  { id: 'integrations', label: 'Integrations' },
  { id: 'sandbox', label: 'Sandbox & Host' },
  { id: 'alerts', label: 'Alerts & Discord' },
  { id: 'timers', label: 'Timers & Health' },
];

export const AGENT_NOTIFY_OPTIONS = [
  { value: 'idle', label: 'Idle (turn completed)' },
  { value: 'waiting_permission', label: 'Waiting Permission' },
  { value: 'waiting_question', label: 'Waiting Question' },
  { value: 'working', label: 'Working' },
  { value: 'waiting_process', label: 'Waiting Process (background)' },
  { value: 'closed', label: 'Closed' },
] as const;

export const SETTINGS_GRID_CLS =
  'grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0';

export const SETTINGS_DETAILS_CLS =
  'mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text';

export type SettingsJsonFieldKey =
  | 'mcpServersJson'
  | 'haPathsJson'
  | 'credentialsJson'
  | 'notifChannelRefsJson'
  | 'discChannelsJson';

const DEFAULT_NOTIFY_STATES = ['idle', 'waiting_permission', 'waiting_question'];
const str = (v: string | undefined, fb = '') => v || fb;
const trim = (v: string, fb = '') => v.trim() || fb;

function draftModelsAndLocal(cfg: AssistantConfig) {
  const {
    models: m = {},
    routing: r = {},
    local_llm: l = {},
    embeddings: e = {},
    transcribe: t = {},
  } = cfg;

  return {
    models: {
      default_chat: str(m.default_chat),
      fast: str(m.fast),
      frontier: str(m.frontier),
      decision: str(m.decision),
      extraction: str(m.extraction),
      observer: str(m.observer),
      ui: str(m.ui),
    },
    routing: {
      mode: str(r.mode, 'hybrid'),
      grant_max_turns: r.grant_max_turns ?? 5,
      grant_max_cost_usd: r.grant_max_cost_usd ?? 0.25,
      grant_idle_minutes: r.grant_idle_minutes ?? 25,
      daily_soft_cap_usd: r.daily_soft_cap_usd ?? 0,
    },
    topics: { auto_archive_minutes: cfg.topics?.auto_archive_minutes ?? 60 },
    local_llm: {
      enabled: Boolean(l.enabled),
      base_url: str(l.base_url),
      model: str(l.model),
      keep_alive: str(l.keep_alive),
      num_ctx: l.num_ctx ?? 16_384,
    },
    embeddings: {
      enabled: Boolean(e.enabled),
      provider: str(e.provider, 'ollama'),
      base_url: str(e.base_url),
      model: str(e.model),
      keep_alive: str(e.keep_alive),
    },
    transcribe: {
      enabled: Boolean(t.enabled),
      auto_transcribe: t.auto_transcribe !== false,
      model_path: str(t.model_path),
      language: str(t.language),
    },
  };
}

function draftDiscordAndSandbox(cfg: AssistantConfig) {
  const { notifications: n = {}, discord: d = {}, sandbox: sb = {}, host_access: ha = {} } = cfg;

  return {
    notifications: {
      enabled: Boolean(n.enabled),
      notify_approvals: n.notify_approvals !== false,
      discord_webhook_op_ref: str(n.discord_webhook_op_ref),
      min_priority: str(n.min_priority, 'normal'),
    },
    discord: {
      enabled: Boolean(d.enabled),
      bot_token_op_ref: str(d.bot_token_op_ref),
      authorized_user_id: str(d.authorized_user_id),
      guild_id: str(d.guild_id),
      category_name: str(d.category_name, 'Fleet Assistant'),
      auto_sync_channels: d.auto_sync_channels !== false,
      allow_approvals: d.allow_approvals !== false,
      auto_approve: Boolean(d.auto_approve),
      mirror_web_turns: d.mirror_web_turns !== false,
      silent_web_mirrors: d.silent_web_mirrors !== false,
      async_ping_min_seconds: d.async_ping_min_seconds ?? 30,
    },
    sandbox: {
      enabled: Boolean(sb.enabled),
      untrusted_allow_network: Boolean(sb.untrusted_allow_network),
      code_mode: str(sb.code_mode, 'code_only'),
      code_approval_timeout_sec: sb.code_approval_timeout_sec ?? 120,
      retention_days: sb.retention_days ?? 7,
      max_file_mb: sb.max_file_mb ?? 50,
    },
    host_access: {
      enabled: Boolean(ha.enabled),
      allow_exec: Boolean(ha.allow_exec),
      auto_allow_read_exec: Boolean(ha.auto_allow_read_exec),
      exec_timeout_sec: ha.exec_timeout_sec ?? 30,
    },
  };
}

function draftLocationAndEvents(cfg: AssistantConfig) {
  const loc = cfg.location || {};
  const ev = cfg.events || {};
  const pol = ev.alerting?.default_policy || {};

  return {
    location: {
      precision: str(loc.precision, 'coarse'),
      reverse_geocode: loc.reverse_geocode !== false,
      ttl_minutes: loc.ttl_minutes ?? 360,
      home_label: str(loc.home_label),
      default_timezone: str(loc.default_timezone),
    },
    events: {
      enabled: ev.enabled !== false,
      quiet_hours_start: str(ev.quiet_hours_start, '23:00'),
      quiet_hours_end: str(ev.quiet_hours_end, '07:00'),
      timezone: str(ev.timezone, 'Local'),
      waiting_dwell_minutes: ev.waiting_dwell_minutes ?? 2,
      escalation_cooldown_minutes: ev.escalation_cooldown_minutes ?? 30,
      triage: {
        enabled: ev.triage?.enabled !== false,
        respect_quiet_hours: ev.triage?.respect_quiet_hours !== false,
      },
      proactive: {
        agent_notify_states: Array.isArray(ev.proactive?.agent_notify_states)
          ? ev.proactive.agent_notify_states.map((s) => s.trim().toLowerCase())
          : [...DEFAULT_NOTIFY_STATES],
      },
      alerting: {
        smart_ping_gate: ev.alerting?.smart_ping_gate !== false,
        default_policy: {
          discord_ping: str(pol.discord_ping, 'opt_in'),
          channel_notify: str(pol.channel_notify, 'smart'),
        },
      },
    },
  };
}

export function createSettingsDraft(cfg: AssistantConfig = {}) {
  return {
    cfg,
    enabled: Boolean(cfg.enabled),
    zdr: cfg.zdr !== false,
    auto_approve: Boolean(cfg.auto_approve),
    vault_path: str(cfg.vault_path),
    observer_idle_minutes: cfg.observer_idle_minutes ?? 30,
    ...draftModelsAndLocal(cfg),
    ...draftDiscordAndSandbox(cfg),
    ...draftLocationAndEvents(cfg),
    apiKey: '',
    sharedBaseUrl: cfg.discord?.fleet_base_url || cfg.notifications?.fleet_base_url || '',
    homeAirportsText: Array.isArray(cfg.location?.home_airports)
      ? cfg.location.home_airports.join(', ')
      : '',
    mcpServersJson: JSON.stringify(cfg.mcp_servers || [], null, 2),
    credentialsJson: '',
    haPathsJson: JSON.stringify(cfg.host_access?.paths || [], null, 2),
    notifChannelRefsJson: JSON.stringify(cfg.notifications?.discord_channel_op_refs || {}, null, 2),
    discChannelsJson: JSON.stringify(cfg.discord?.channels || {}, null, 2),
  };
}

export type SettingsDraft = ReturnType<typeof createSettingsDraft>;

type NumInput = number | string | null | undefined;

function clampInt(raw: NumInput, fallback: number, min: number, max = Number.POSITIVE_INFINITY) {
  const s = raw === null || raw === undefined ? '' : String(raw).trim();
  const parsed = s === '' ? Number.NaN : Number.parseInt(s, 10);

  return Math.min(max, Math.max(min, Number.isNaN(parsed) ? fallback : parsed));
}

function posInt(raw: NumInput, fallback: number, min = 1, max = Number.POSITIVE_INFINITY) {
  return Math.min(max, Math.max(min, Number.parseInt(String(raw ?? ''), 10) || fallback));
}

function clampFloat(raw: NumInput, fallback: number, min = 0) {
  const parsed = Number.parseFloat(String(raw ?? ''));

  return Math.max(min, Number.isNaN(parsed) ? fallback : parsed);
}

function tryParse<T>(fn: () => T) {
  try {
    return { ok: true as const, value: fn() };
  } catch {
    return { ok: false as const, value: null };
  }
}

function parseDraftJsonFields(d: SettingsDraft) {
  const fail = (
    tab: SettingsTabId,
    field: SettingsJsonFieldKey,
    message: string,
    detailsKey?: 'mcp' | 'creds' | 'notifRefs' | 'discChannels'
  ) => ({ ok: false as const, tab, field, message, detailsKey });

  const mcpServers = tryParse(() => parseJsonArray(d.mcpServersJson || '[]')).value;

  if (!mcpServers) {
    return fail('integrations', 'mcpServersJson', 'Invalid MCP servers JSON', 'mcp');
  }

  const hostPaths = tryParse(() => parseJsonArray(d.haPathsJson || '[]')).value;

  if (!hostPaths) {
    return fail('sandbox', 'haPathsJson', 'Invalid host_access paths JSON');
  }

  const creds = d.credentialsJson.trim()
    ? tryParse<JsonValue | null>(() => parseJsonValue(d.credentialsJson))
    : { ok: true as const, value: null };

  if (!creds.ok) {
    return fail('integrations', 'credentialsJson', 'Invalid credentials JSON', 'creds');
  }

  const discordChannelOPRefs = d.notifChannelRefsJson.trim()
    ? tryParse(() => parseJsonObject(d.notifChannelRefsJson)).value
    : ({} satisfies JsonObject);

  if (!discordChannelOPRefs) {
    return fail('alerts', 'notifChannelRefsJson', 'Invalid Discord channel refs JSON', 'notifRefs');
  }

  const discordChannels = d.discChannelsJson.trim()
    ? tryParse(() => parseJsonObject(d.discChannelsJson)).value
    : ({} satisfies JsonObject);

  if (!discordChannels) {
    return fail('alerts', 'discChannelsJson', 'Invalid Discord channel map JSON', 'discChannels');
  }

  return {
    ok: true as const,
    mcpServers,
    hostPaths,
    credentialsPayload: creds.value,
    discordChannelOPRefs,
    discordChannels,
  };
}

interface AssistantConfigExtraFields {
  api_key?: string;
  credentials?: JsonValue;
}

export function buildSettingsPayload(d: SettingsDraft) {
  const parsed = parseDraftJsonFields(d);

  if (!parsed.ok) {
    return parsed;
  }

  const { cfg } = d;
  const baseURL = d.sharedBaseUrl.trim();
  const apiKey = d.apiKey.trim();
  const extra: AssistantConfigExtraFields = {};

  if (apiKey) {
    extra.api_key = apiKey;
  }

  if (parsed.credentialsPayload !== null) {
    extra.credentials = parsed.credentialsPayload;
  }

  return {
    ok: true as const,
    payload: {
      enabled: d.enabled,
      zdr: d.zdr,
      auto_approve: d.auto_approve,
      base_url: cfg.base_url,
      data_collection: cfg.data_collection,
      vault_path: d.vault_path.trim(),
      auto_write_dirs: cfg.auto_write_dirs,
      git_auto_commit: cfg.git_auto_commit !== false,
      observer_idle_minutes: clampInt(d.observer_idle_minutes, 0, 0),
      models: {
        ...cfg.models,
        default_chat: d.models.default_chat.trim(),
        fast: d.models.fast.trim(),
        frontier: d.models.frontier.trim(),
        decision: d.models.decision.trim(),
        extraction: d.models.extraction.trim(),
        observer: d.models.observer.trim(),
        ui: d.models.ui.trim(),
      },
      routing: {
        ...cfg.routing,
        mode: d.routing.mode,
        grant_max_turns: posInt(d.routing.grant_max_turns, 5, 1),
        grant_max_cost_usd: clampFloat(d.routing.grant_max_cost_usd, 0.25, 0) || 0.25,
        grant_idle_minutes: posInt(d.routing.grant_idle_minutes, 25, 1),
        daily_soft_cap_usd: clampFloat(d.routing.daily_soft_cap_usd, 0, 0),
      },
      topics: {
        ...cfg.topics,
        auto_archive_minutes: clampInt(d.topics.auto_archive_minutes, 60, 0),
      },
      location: {
        ...cfg.location,
        precision: d.location.precision || 'coarse',
        reverse_geocode: d.location.reverse_geocode,
        ttl_minutes: posInt(d.location.ttl_minutes, 360, 5, 10_080),
        home_label: d.location.home_label.trim(),
        home_airports: d.homeAirportsText
          .split(/[,\s]+/)
          .flatMap((s) => (s.trim() ? [s.trim().toUpperCase()] : [])),
        default_timezone: d.location.default_timezone.trim(),
      },
      events: {
        ...cfg.events,
        enabled: d.events.enabled,
        quiet_hours_start: trim(d.events.quiet_hours_start, '23:00'),
        quiet_hours_end: trim(d.events.quiet_hours_end, '07:00'),
        timezone: trim(d.events.timezone, 'Local'),
        waiting_dwell_minutes: posInt(d.events.waiting_dwell_minutes, 2, 1),
        escalation_cooldown_minutes: posInt(d.events.escalation_cooldown_minutes, 30, 1),
        triage: { ...cfg.events?.triage, ...d.events.triage },
        proactive: {
          ...cfg.events?.proactive,
          agent_notify_states: AGENT_NOTIFY_OPTIONS.flatMap((opt) =>
            d.events.proactive.agent_notify_states.includes(opt.value) ? [opt.value] : []
          ),
        },
        alerting: {
          ...cfg.events?.alerting,
          smart_ping_gate: d.events.alerting.smart_ping_gate,
          default_policy: {
            ...cfg.events?.alerting?.default_policy,
            discord_ping: d.events.alerting.default_policy.discord_ping || 'opt_in',
            channel_notify: d.events.alerting.default_policy.channel_notify || 'smart',
          },
        },
      },
      mcp_servers: parsed.mcpServers,
      notifications: {
        ...d.notifications,
        fleet_base_url: baseURL,
        discord_webhook_op_ref: d.notifications.discord_webhook_op_ref.trim(),
        discord_channel_op_refs: parsed.discordChannelOPRefs,
      },
      discord: {
        ...cfg.discord,
        ...d.discord,
        bot_token_op_ref: d.discord.bot_token_op_ref.trim(),
        authorized_user_id: d.discord.authorized_user_id.trim(),
        guild_id: d.discord.guild_id.trim(),
        category_name: d.discord.category_name.trim(),
        channels: parsed.discordChannels,
        async_ping_min_seconds: posInt(d.discord.async_ping_min_seconds, 30, 5),
        fleet_base_url: baseURL,
      },
      sandbox: {
        ...cfg.sandbox,
        ...d.sandbox,
        code_mode: d.sandbox.code_mode || 'code_only',
        code_approval_timeout_sec: posInt(d.sandbox.code_approval_timeout_sec, 120, 1),
        retention_days: clampInt(d.sandbox.retention_days, 7, 0, 365),
        max_file_mb: posInt(d.sandbox.max_file_mb, 50, 1),
      },
      host_access: {
        ...cfg.host_access,
        ...d.host_access,
        exec_timeout_sec: posInt(d.host_access.exec_timeout_sec, 30, 1, 120),
        paths: parsed.hostPaths,
      },
      local_llm: {
        ...cfg.local_llm,
        enabled: d.local_llm.enabled,
        base_url: d.local_llm.base_url.trim(),
        model: d.local_llm.model.trim(),
        keep_alive: d.local_llm.keep_alive.trim(),
        num_ctx: posInt(d.local_llm.num_ctx, 16_384, 1),
      },
      embeddings: {
        ...cfg.embeddings,
        enabled: d.embeddings.enabled,
        provider: d.embeddings.provider,
        base_url: d.embeddings.base_url.trim(),
        model: d.embeddings.model.trim(),
        keep_alive: d.embeddings.keep_alive.trim(),
      },
      transcribe: {
        ...cfg.transcribe,
        enabled: d.transcribe.enabled,
        auto_transcribe: d.transcribe.auto_transcribe,
        model_path: d.transcribe.model_path.trim(),
        language: d.transcribe.language.trim(),
      },
      test: Boolean(apiKey),
      ...extra,
    },
  };
}

export function formatMCPExposureBadge(srv: MCPServerConfig) {
  if (srv.exposure === 'tagged') {
    const tags = Array.isArray(srv.fleet_tags) ? srv.fleet_tags.filter(Boolean) : [];
    const tagSuffix = tags.length > 0 ? `: ${tags.join(',')}` : '';
    const scopeSuffix = srv.require_personal === false ? ' (any profile)' : '';

    return { text: `tagged${tagSuffix}${scopeSuffix}`, variant: 'ok' as const };
  }

  if (srv.exposure === 'personal_devices') {
    return { text: 'personal_devices', variant: 'ok' as const };
  }

  return { text: 'assistant_only', variant: 'neutral' as const };
}

export function formatMCPStatusDetail(srv: MCPServerConfig, st: MCPServerStatus = {}) {
  const loadMode = srv.load_mode === 'on_demand' ? ('on_demand' as const) : ('default' as const);

  const detail = st.error
    ? st.error
    : !srv.enabled
      ? 'Disabled'
      : loadMode === 'on_demand'
        ? st.connected
          ? `On-demand · ${st.tool_count || 0} tool(s) ready`
          : 'On-demand (loads via skill)'
        : `${st.tool_count || 0} tool(s) ready`;

  return { loadMode, detail };
}
