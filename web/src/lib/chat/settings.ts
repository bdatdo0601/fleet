import type { JsonValue } from '../decode';
import { createSettingsFormState, validateSettingsJsonFields } from './settingsForm';
import {
  AGENT_NOTIFY_OPTIONS,
  type AssistantConfig,
  type DoctorCheckResult,
  type DoctorReport,
  type MCPServerConfig,
  type MCPServerStatus,
  type ParsedSettingsJson,
  SETTINGS_TABS,
  type SettingsFormState,
  type SettingsJsonFieldKey,
  type SettingsTabId,
  type SettingsTabSpec,
  type TimerRecord,
  type ValidateSettingsJsonResult,
} from './settingsTypes';

export {
  AGENT_NOTIFY_OPTIONS,
  type AssistantConfig,
  createSettingsFormState,
  type DoctorCheckResult,
  type DoctorReport,
  type MCPServerConfig,
  type MCPServerStatus,
  type ParsedSettingsJson,
  SETTINGS_TABS,
  type SettingsFormState,
  type SettingsJsonFieldKey,
  type SettingsTabId,
  type SettingsTabSpec,
  type TimerRecord,
  type ValidateSettingsJsonResult,
  validateSettingsJsonFields,
};

function buildModelsAndRoutingPayload(cfg: AssistantConfig, form: SettingsFormState) {
  const models = cfg.models || {};
  const routing = cfg.routing || {};
  const topicsCfg = cfg.topics || {};

  return {
    models: {
      ...models,
      default_chat: form.defaultChatModel.trim(),
      fast: form.fastModel.trim(),
      heartbeat: form.fastModel.trim(),
      frontier: form.frontierModel.trim(),
      decision: form.decisionModel.trim(),
      observer: form.observerModel.trim(),
      reflector: form.observerModel.trim(),
    },
    routing: {
      ...routing,
      mode: form.routingMode,
      grant_max_turns: Number.parseInt(form.grantMaxTurns || '5', 10) || 5,
      grant_max_cost_usd: Number.parseFloat(form.grantMaxCostUsd || '0.25') || 0.25,
      grant_idle_minutes: Number.parseInt(form.grantIdleMinutes || '25', 10) || 25,
      daily_soft_cap_usd: Math.max(0, Number.parseFloat(form.dailySoftCapUsd || '0') || 0),
    },
    topics: {
      ...topicsCfg,
      auto_archive_minutes: Math.max(
        0,
        Number.parseInt(
          form.topicAutoArchiveMinutes === '' ? '60' : form.topicAutoArchiveMinutes,
          10
        ) || 0
      ),
    },
  };
}

function buildLocationPayload(cfg: AssistantConfig, form: SettingsFormState) {
  const locCfg = cfg.location || {};

  return {
    ...locCfg,
    precision: form.locPrecision || 'coarse',
    reverse_geocode: form.locReverseGeocode,
    ttl_minutes: Math.min(
      10_080,
      Math.max(5, Number.parseInt(form.locTtlMinutes || '360', 10) || 360)
    ),
    home_label: form.locHomeLabel.trim(),
    home_airports: form.locHomeAirports
      .split(/[,\s]+/)
      .map((s) => s.trim().toUpperCase())
      .filter(Boolean),
    default_timezone: form.locDefaultTimezone.trim(),
  };
}

const VALID_INGRESS_PRIORITIES = new Set([
  'normal',
  'urgent',
  'immediate',
  'fast',
  'bursty',
  'low',
]);

function normalizeRulePriority(raw?: string) {
  const clean = (raw || '').trim().toLowerCase();

  return VALID_INGRESS_PRIORITIES.has(clean) ? clean : '';
}

function clampParsedInt(raw: string, fallback: number, minVal: number, maxVal: number) {
  const parsed = Number.parseInt(raw, 10);
  const val = Number.isNaN(parsed) ? fallback : parsed;

  return Math.min(maxVal, Math.max(minVal, val));
}

function buildTriagePayload(
  evCfg: NonNullable<AssistantConfig['events']>,
  form: SettingsFormState
) {
  const evTriageCfg = evCfg.triage || {};
  const fastDebounce = clampParsedInt(form.evTriageFastDebounceSec, 15, 1, 600);
  const fastMaxWait = clampParsedInt(form.evTriageFastMaxWaitSec, 45, fastDebounce, 1800);
  const burstyDebounce = clampParsedInt(form.evTriageBurstyDebounceSec, 30, 1, 600);
  const burstyMaxWait = clampParsedInt(form.evTriageBurstyMaxWaitSec, 120, burstyDebounce, 3600);
  const briefingMergeMinutes = clampParsedInt(form.evTriageBriefingMergeMins, 15, 0, 120);
  const intervalMinutes = clampParsedInt(form.evTriageIntervalMinutes, 15, 1, 1440);
  const maxEscalationsPerHour = clampParsedInt(form.evTriageMaxEscalationsPerHour, 12, 1, 200);
  const parsedSalience = Number.parseFloat(form.evTriageMinSalience || '8');
  const minSalienceEarlyTrigger = Math.max(0.1, Number.isNaN(parsedSalience) ? 8 : parsedSalience);

  return {
    ingress_rules: form.evIngressRules.map((rule) => ({
      ...rule,
      name: (rule.name || '').trim(),
      match_query: (rule.match_query || '').trim(),
      channel_id: (rule.channel_id || '').trim(),
      priority: normalizeRulePriority(rule.priority),
    })),
    triage: {
      ...evTriageCfg,
      enabled: form.evTriageEnabled,
      mode: form.evTriageMode === 'interval' ? 'interval' : 'debounce',
      interval_minutes: intervalMinutes,
      max_escalations_per_hour: maxEscalationsPerHour,
      min_salience_early_trigger: minSalienceEarlyTrigger,
      fast_debounce_seconds: fastDebounce,
      fast_max_wait_seconds: fastMaxWait,
      bursty_debounce_seconds: burstyDebounce,
      bursty_max_wait_seconds: burstyMaxWait,
      briefing_merge_minutes: briefingMergeMinutes,
      respect_quiet_hours: form.evTriageRespectQuietHours,
      model: form.evTriageModel.trim(),
    },
  };
}

function buildEventsPayload(cfg: AssistantConfig, form: SettingsFormState) {
  const evCfg = cfg.events || {};
  const evProactiveCfg = evCfg.proactive || {};
  const evAlertCfg = evCfg.alerting || {};
  const evDefaultPolicy = evAlertCfg.default_policy || {};

  const digestTimes = form.evDigestTimes
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);

  return {
    ...evCfg,
    enabled: form.evEnabled,
    quiet_hours_start: form.evQuietStart.trim() || '23:00',
    quiet_hours_end: form.evQuietEnd.trim() || '07:00',
    timezone: form.evTimezone.trim() || 'Local',
    waiting_dwell_minutes: Math.max(1, Number.parseInt(form.evDwellMinutes || '2', 10) || 2),
    escalation_cooldown_minutes: Math.max(
      1,
      Number.parseInt(form.evCooldownMinutes || '30', 10) || 30
    ),
    ...buildTriagePayload(evCfg, form),
    proactive: {
      ...evProactiveCfg,
      agent_notify_states: AGENT_NOTIFY_OPTIONS.flatMap((opt) =>
        form.evAgentNotifyStates[opt.value] ? [opt.value] : []
      ),
      triage_notes: form.evTriageNotes.trim(),
      digest_times: digestTimes,
    },
    alerting: {
      ...evAlertCfg,
      smart_ping_gate: form.evSmartPingGate,
      default_policy: {
        ...evDefaultPolicy,
        discord_ping: form.evDefaultPing || 'opt_in',
        channel_notify: form.evDefaultChannelNotify || 'smart',
      },
    },
  };
}

function buildLocationAndEventsPayload(cfg: AssistantConfig, form: SettingsFormState) {
  return {
    location: buildLocationPayload(cfg, form),
    events: buildEventsPayload(cfg, form),
  };
}

function buildDiscordAndNotificationsPayload(
  cfg: AssistantConfig,
  form: SettingsFormState,
  parsed: ParsedSettingsJson,
  baseURL: string
) {
  const discCfg = cfg.discord || {};

  return {
    notifications: {
      enabled: form.notifEnabled,
      fleet_base_url: baseURL,
      discord_webhook_op_ref: form.notifWebhookRef.trim(),
      discord_channel_op_refs: parsed.discordChannelOPRefs,
      notify_approvals: form.notifApprovals,
      min_priority: form.notifMinPriority,
    },
    discord: {
      ...discCfg,
      enabled: form.discEnabled,
      bot_token_op_ref: form.discTokenRef.trim(),
      authorized_user_id: form.discUserId.trim(),
      guild_id: form.discGuildId.trim(),
      category_name: form.discCategoryName.trim(),
      auto_sync_channels: form.discAutoSync,
      channels: parsed.discordChannels,
      allow_approvals: form.discAllowApprovals,
      auto_approve: form.discAutoApprove,
      mirror_web_turns: form.discMirrorWeb,
      silent_web_mirrors: form.discSilentMirrors,
      async_ping_min_seconds: Math.max(5, Number.parseInt(form.discAsyncPingSec || '30', 10) || 30),
      fleet_base_url: baseURL,
    },
  };
}

function buildSandboxAndHostPayload(
  cfg: AssistantConfig,
  form: SettingsFormState,
  parsed: ParsedSettingsJson
) {
  const sbCfg = cfg.sandbox || {};
  const haCfg = cfg.host_access || {};
  const parsedRetention = Number.parseInt(form.sbRetentionDays, 10);

  const retentionDays = Number.isNaN(parsedRetention)
    ? 7
    : Math.min(365, Math.max(0, parsedRetention));

  return {
    sandbox: {
      ...sbCfg,
      enabled: form.sbEnabled,
      untrusted_allow_network: form.sbUntrustedNet,
      code_mode: form.sbCodeMode || 'code_only',
      code_approval_timeout_sec: Number.parseInt(form.sbCodeAprTimeout || '120', 10) || 120,
      retention_days: retentionDays,
      max_file_mb: Number.parseInt(form.sbMaxFileMb || '50', 10) || 50,
    },
    host_access: {
      ...haCfg,
      enabled: form.haEnabled,
      allow_exec: form.haAllowExec,
      auto_allow_read_exec: form.haAutoReadExec,
      exec_timeout_sec: Math.min(
        120,
        Math.max(1, Number.parseInt(form.haTimeoutSec || '30', 10) || 30)
      ),
      paths: parsed.hostPaths,
    },
  };
}

function buildLocalServicesPayload(cfg: AssistantConfig, form: SettingsFormState) {
  const localCfg = cfg.local_llm || {};
  const embedCfg = cfg.embeddings || {};
  const transCfg = cfg.transcribe || {};

  return {
    local_llm: {
      ...localCfg,
      enabled: form.localEnabled,
      base_url: form.localBaseUrl.trim(),
      model: form.localModel.trim(),
      keep_alive: form.localKeepAlive.trim(),
      num_ctx: Number.parseInt(form.localNumCtx || '16384', 10) || 16_384,
    },
    embeddings: {
      ...embedCfg,
      enabled: form.embedEnabled,
      provider: form.embedProvider,
      base_url: form.embedBaseUrl.trim(),
      model: form.embedModel.trim(),
      keep_alive: form.embedKeepAlive.trim(),
    },
    transcribe: {
      ...transCfg,
      enabled: form.transEnabled,
      auto_transcribe: form.transAutoTranscribe,
      model_path: form.transModelPath.trim(),
      language: form.transLanguage.trim(),
    },
  };
}

interface AssistantConfigExtraFields {
  api_key?: string;
  credentials?: JsonValue;
}

export function buildAssistantConfigPayload(
  cfg: AssistantConfig,
  form: SettingsFormState,
  parsed: ParsedSettingsJson
) {
  const baseURL = form.sharedBaseUrl.trim();
  const trimmedApiKey = form.apiKey.trim();
  const extra: AssistantConfigExtraFields = {};

  if (trimmedApiKey) {
    extra.api_key = trimmedApiKey;
  }

  if (parsed.credentialsPayload !== null) {
    extra.credentials = parsed.credentialsPayload;
  }

  return {
    enabled: form.enabled,
    zdr: form.zdr,
    auto_approve: form.autoApprove,
    base_url: cfg.base_url,
    data_collection: cfg.data_collection,
    vault_path: form.vaultPath.trim(),
    auto_write_dirs: cfg.auto_write_dirs,
    git_auto_commit: cfg.git_auto_commit !== false,
    heartbeat_interval_minutes: Number.parseInt(form.heartbeatIntervalMinutes || '0', 10) || 0,
    observer_threshold_tokens: Math.max(
      500,
      Number.parseInt(form.observerThresholdTokens || '3000', 10) || 3000
    ),
    observer_idle_minutes: Math.max(0, Number.parseInt(form.observerIdleMinutes || '0', 10) || 0),
    reflector_threshold_bytes: cfg.reflector_threshold_bytes || 24_000,
    ...buildModelsAndRoutingPayload(cfg, form),
    ...buildLocationAndEventsPayload(cfg, form),
    mcp_servers: parsed.mcpServers,
    ...buildDiscordAndNotificationsPayload(cfg, form, parsed, baseURL),
    ...buildSandboxAndHostPayload(cfg, form, parsed),
    ...buildLocalServicesPayload(cfg, form),
    test: Boolean(trimmedApiKey),
    ...extra,
  };
}

function resolveMCPDetailText(
  srv: MCPServerConfig,
  st: MCPServerStatus,
  loadMode: 'on_demand' | 'default'
) {
  if (st.error) {
    return st.error;
  }

  if (!srv.enabled) {
    return 'Disabled';
  }

  if (loadMode === 'on_demand') {
    return st.connected
      ? `On-demand · ${st.tool_count || 0} tool(s) ready`
      : 'On-demand (loads via skill)';
  }

  return `${st.tool_count || 0} tool(s) ready`;
}

export function formatMCPExposureBadge(srv: MCPServerConfig) {
  if (srv.exposure === 'tagged') {
    const tags = Array.isArray(srv.fleet_tags) ? srv.fleet_tags.filter(Boolean) : [];
    const tagSuffix = tags.length > 0 ? `: ${tags.join(',')}` : '';
    const scopeSuffix = srv.require_personal === false ? ' (any profile)' : '';

    return {
      text: `tagged${tagSuffix}${scopeSuffix}`,
      variant: 'ok' as const,
    };
  }

  if (srv.exposure === 'personal_devices') {
    return { text: 'personal_devices', variant: 'ok' as const };
  }

  return { text: 'assistant_only', variant: 'neutral' as const };
}

export function formatMCPStatusDetail(srv: MCPServerConfig, st: MCPServerStatus = {}) {
  const loadMode = srv.load_mode === 'on_demand' ? 'on_demand' : 'default';

  return {
    loadMode,
    detail: resolveMCPDetailText(srv, st, loadMode),
  };
}
