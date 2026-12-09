import {
  type JsonObject,
  type JsonValue,
  parseJsonArray,
  parseJsonObject,
  parseJsonValue,
} from '../decode';
import type { RawTimerRecord } from './schedules';

export type SettingsTabId = 'general' | 'models' | 'integrations' | 'sandbox' | 'alerts' | 'timers';

export interface SettingsTabSpec {
  readonly id: SettingsTabId;
  readonly label: string;
}

export const SETTINGS_TABS: readonly SettingsTabSpec[] = [
  { id: 'general', label: 'General' },
  { id: 'models', label: 'Models & AI' },
  { id: 'integrations', label: 'Integrations' },
  { id: 'sandbox', label: 'Sandbox & Host' },
  { id: 'alerts', label: 'Alerts & Discord' },
  { id: 'timers', label: 'Timers & Health' },
];

export const AGENT_NOTIFY_OPTIONS: ReadonlyArray<{
  readonly value: string;
  readonly label: string;
}> = [
  { value: 'idle', label: 'Idle (turn completed)' },
  { value: 'waiting_permission', label: 'Waiting Permission' },
  { value: 'waiting_question', label: 'Waiting Question' },
  { value: 'working', label: 'Working' },
  { value: 'waiting_process', label: 'Waiting Process (background)' },
  { value: 'closed', label: 'Closed' },
];

export interface MCPServerConfig {
  name: string;
  transport?: string;
  url?: string;
  enabled?: boolean;
  load_mode?: string;
  exposure?: string;
  fleet_tags?: string[];
  require_personal?: boolean;
  fleet_repos?: string[];
  oauth?: {
    enabled?: boolean;
    provider?: string;
    scopes?: string[];
    redirect_uri?: string;
  } | null;
}

export interface MCPServerStatus {
  name?: string;
  transport?: string;
  load_mode?: string;
  enabled?: boolean;
  connected?: boolean;
  tool_count?: number;
  oauth_authorized?: boolean;
  error?: string;
}

export interface AssistantConfig {
  enabled?: boolean;
  zdr?: boolean;
  auto_approve?: boolean;
  api_key_hint?: string;
  base_url?: string;
  data_collection?: string;
  vault_path?: string;
  effective_vault_path?: string;
  vault_exposure?: string;
  auto_write_dirs?: string[];
  extra_vaults?: JsonValue[];
  git_auto_commit?: boolean;
  heartbeat_interval_minutes?: number;
  observer_threshold_tokens?: number;
  observer_idle_minutes?: number;
  reflector_threshold_bytes?: number;
  models?: {
    default_chat?: string;
    fast?: string;
    heartbeat?: string;
    frontier?: string;
    decision?: string;
    observer?: string;
    reflector?: string;
  };
  routing?: {
    mode?: string;
    grant_max_turns?: number;
    grant_max_cost_usd?: number;
    grant_idle_minutes?: number;
    daily_soft_cap_usd?: number;
  };
  topics?: {
    auto_archive_minutes?: number;
  };
  location?: {
    precision?: string;
    reverse_geocode?: boolean;
    ttl_minutes?: number;
    home_label?: string;
    home_airports?: string[];
    default_timezone?: string;
  };
  mcp_servers?: MCPServerConfig[];
  notifications?: {
    enabled?: boolean;
    fleet_base_url?: string;
    discord_webhook_op_ref?: string;
    discord_channel_op_refs?: { [key: string]: string };
    notify_approvals?: boolean;
    min_priority?: string;
  };
  discord?: {
    enabled?: boolean;
    bot_token_op_ref?: string;
    authorized_user_id?: string;
    guild_id?: string;
    category_name?: string;
    ping_channel_name?: string;
    ping_channel_id?: string;
    auto_sync_channels?: boolean;
    channels?: { [key: string]: string };
    allow_approvals?: boolean;
    auto_approve?: boolean;
    mirror_web_turns?: boolean;
    silent_web_mirrors?: boolean;
    async_ping_min_seconds?: number;
    fleet_base_url?: string;
  };
  sandbox?: {
    enabled?: boolean;
    untrusted_allow_network?: boolean;
    code_mode?: string;
    code_approval_timeout_sec?: number;
    retention_days?: number;
    max_file_mb?: number;
  };
  host_access?: {
    enabled?: boolean;
    allow_exec?: boolean;
    auto_allow_read_exec?: boolean;
    exec_timeout_sec?: number;
    paths?: JsonValue[];
  };
  local_llm?: {
    enabled?: boolean;
    base_url?: string;
    model?: string;
    keep_alive?: string;
    num_ctx?: number;
  };
  embeddings?: {
    enabled?: boolean;
    provider?: string;
    base_url?: string;
    model?: string;
    keep_alive?: string;
  };
  events?: {
    enabled?: boolean;
    quiet_hours_start?: string;
    quiet_hours_end?: string;
    timezone?: string;
    waiting_dwell_minutes?: number;
    escalation_cooldown_minutes?: number;
    proactive?: {
      agent_notify_states?: string[];
    };
    alerting?: {
      smart_ping_gate?: boolean;
      default_policy?: {
        discord_ping?: string;
        channel_notify?: string;
      };
    };
  };
  transcribe?: {
    enabled?: boolean;
    auto_transcribe?: boolean;
    model_path?: string;
    language?: string;
  };
}

export interface DoctorCheckResult {
  name: string;
  status: string;
  detail?: string;
  hint?: string;
}

export interface DoctorReport {
  checks?: DoctorCheckResult[];
}

export type TimerRecord = RawTimerRecord;

export interface SettingsFormState {
  enabled: boolean;
  zdr: boolean;
  autoApprove: boolean;
  apiKey: string;
  vaultPath: string;
  vaultExposure: string;
  defaultChatModel: string;
  fastModel: string;
  frontierModel: string;
  decisionModel: string;
  observerModel: string;
  observerThresholdTokens: string;
  observerIdleMinutes: string;
  heartbeatIntervalMinutes: string;
  routingMode: string;
  grantMaxTurns: string;
  grantMaxCostUsd: string;
  grantIdleMinutes: string;
  dailySoftCapUsd: string;
  topicAutoArchiveMinutes: string;
  locPrecision: string;
  locReverseGeocode: boolean;
  locTtlMinutes: string;
  locHomeLabel: string;
  locHomeAirports: string;
  locDefaultTimezone: string;
  extraVaultsJson: string;
  mcpServersJson: string;
  credentialsJson: string;
  sharedBaseUrl: string;
  notifEnabled: boolean;
  notifApprovals: boolean;
  notifWebhookRef: string;
  notifMinPriority: string;
  notifChannelRefsJson: string;
  discEnabled: boolean;
  discAutoSync: boolean;
  discAllowApprovals: boolean;
  discAutoApprove: boolean;
  discMirrorWeb: boolean;
  discSilentMirrors: boolean;
  discTokenRef: string;
  discUserId: string;
  discGuildId: string;
  discCategoryName: string;
  discPingName: string;
  discPingId: string;
  discAsyncPingSec: string;
  discChannelsJson: string;
  sbEnabled: boolean;
  sbUntrustedNet: boolean;
  sbCodeMode: string;
  sbCodeAprTimeout: string;
  sbRetentionDays: string;
  sbMaxFileMb: string;
  haEnabled: boolean;
  haAllowExec: boolean;
  haAutoReadExec: boolean;
  haTimeoutSec: string;
  haPathsJson: string;
  localEnabled: boolean;
  localBaseUrl: string;
  localModel: string;
  localKeepAlive: string;
  localNumCtx: string;
  embedEnabled: boolean;
  embedProvider: string;
  embedBaseUrl: string;
  embedModel: string;
  embedKeepAlive: string;
  evEnabled: boolean;
  evAgentNotifyStates: { [key: string]: boolean };
  evDefaultPing: string;
  evDefaultChannelNotify: string;
  evSmartPingGate: boolean;
  evQuietStart: string;
  evQuietEnd: string;
  evTimezone: string;
  evDwellMinutes: string;
  evCooldownMinutes: string;
  transEnabled: boolean;
  transAutoTranscribe: boolean;
  transModelPath: string;
  transLanguage: string;
}

function buildGeneralFormFields(cfg: AssistantConfig) {
  return {
    enabled: Boolean(cfg.enabled),
    zdr: cfg.zdr !== false,
    autoApprove: Boolean(cfg.auto_approve),
    apiKey: '',
    vaultPath: cfg.vault_path || '',
    vaultExposure: cfg.vault_exposure || 'assistant_only',
  };
}

function buildModelFormFields(cfg: AssistantConfig) {
  const models = cfg.models || {};

  return {
    defaultChatModel: models.default_chat || '',
    fastModel: models.fast || '',
    frontierModel: models.frontier || '',
    decisionModel: models.decision || '',
    observerModel: models.observer || '',
    observerThresholdTokens: String(cfg.observer_threshold_tokens ?? 3000),
    observerIdleMinutes: String(cfg.observer_idle_minutes ?? 30),
    heartbeatIntervalMinutes: String(cfg.heartbeat_interval_minutes ?? 30),
  };
}

function buildRoutingFormFields(cfg: AssistantConfig) {
  const routing = cfg.routing || {};
  const topicsCfg = cfg.topics || {};

  return {
    routingMode: routing.mode || 'hybrid',
    grantMaxTurns: String(routing.grant_max_turns ?? 5),
    grantMaxCostUsd: String(routing.grant_max_cost_usd ?? 0.25),
    grantIdleMinutes: String(routing.grant_idle_minutes ?? 25),
    dailySoftCapUsd: String(routing.daily_soft_cap_usd ?? 0),
    topicAutoArchiveMinutes: String(topicsCfg.auto_archive_minutes ?? 60),
  };
}

function buildLocationAndIntegrationsFormFields(cfg: AssistantConfig) {
  const locCfg = cfg.location || {};
  const notifCfg = cfg.notifications || {};
  const discCfg = cfg.discord || {};

  return {
    locPrecision: locCfg.precision || 'coarse',
    locReverseGeocode: locCfg.reverse_geocode !== false,
    locTtlMinutes: String(locCfg.ttl_minutes ?? 360),
    locHomeLabel: locCfg.home_label || '',
    locHomeAirports: Array.isArray(locCfg.home_airports) ? locCfg.home_airports.join(', ') : '',
    locDefaultTimezone: locCfg.default_timezone || '',
    extraVaultsJson: JSON.stringify(cfg.extra_vaults || [], null, 2),
    mcpServersJson: JSON.stringify(cfg.mcp_servers || [], null, 2),
    credentialsJson: '',
    sharedBaseUrl: discCfg.fleet_base_url || notifCfg.fleet_base_url || '',
  };
}

function buildNotificationsFormFields(cfg: AssistantConfig) {
  const notifCfg = cfg.notifications || {};

  return {
    notifEnabled: Boolean(notifCfg.enabled),
    notifApprovals: notifCfg.notify_approvals !== false,
    notifWebhookRef: notifCfg.discord_webhook_op_ref || '',
    notifMinPriority: notifCfg.min_priority || 'normal',
    notifChannelRefsJson: JSON.stringify(notifCfg.discord_channel_op_refs || {}, null, 2),
  };
}

function buildDiscordFormFields(cfg: AssistantConfig) {
  const discCfg = cfg.discord || {};

  return {
    discEnabled: Boolean(discCfg.enabled),
    discAutoSync: discCfg.auto_sync_channels !== false,
    discAllowApprovals: discCfg.allow_approvals !== false,
    discAutoApprove: Boolean(discCfg.auto_approve),
    discMirrorWeb: discCfg.mirror_web_turns !== false,
    discSilentMirrors: discCfg.silent_web_mirrors !== false,
    discTokenRef: discCfg.bot_token_op_ref || '',
    discUserId: discCfg.authorized_user_id || '',
    discGuildId: discCfg.guild_id || '',
    discCategoryName: discCfg.category_name || 'Fleet Assistant',
    discPingName: discCfg.ping_channel_name || 'pings',
    discPingId: discCfg.ping_channel_id || '',
    discAsyncPingSec: String(discCfg.async_ping_min_seconds ?? 30),
    discChannelsJson: JSON.stringify(discCfg.channels || {}, null, 2),
  };
}

function buildSandboxAndHostFormFields(cfg: AssistantConfig) {
  const sbCfg = cfg.sandbox || {};
  const haCfg = cfg.host_access || {};

  return {
    sbEnabled: Boolean(sbCfg.enabled),
    sbUntrustedNet: Boolean(sbCfg.untrusted_allow_network),
    sbCodeMode: sbCfg.code_mode || 'code_only',
    sbCodeAprTimeout: String(sbCfg.code_approval_timeout_sec ?? 120),
    sbRetentionDays: String(sbCfg.retention_days ?? 7),
    sbMaxFileMb: String(sbCfg.max_file_mb ?? 50),
    haEnabled: Boolean(haCfg.enabled),
    haAllowExec: Boolean(haCfg.allow_exec),
    haAutoReadExec: Boolean(haCfg.auto_allow_read_exec),
    haTimeoutSec: String(haCfg.exec_timeout_sec ?? 30),
    haPathsJson: JSON.stringify(haCfg.paths || [], null, 2),
  };
}

function buildLocalAIAndTranscribeFormFields(cfg: AssistantConfig) {
  const localCfg = cfg.local_llm || {};
  const embedCfg = cfg.embeddings || {};
  const transCfg = cfg.transcribe || {};

  return {
    localEnabled: Boolean(localCfg.enabled),
    localBaseUrl: localCfg.base_url || '',
    localModel: localCfg.model || '',
    localKeepAlive: localCfg.keep_alive || '',
    localNumCtx: String(localCfg.num_ctx ?? 16_384),
    embedEnabled: Boolean(embedCfg.enabled),
    embedProvider: embedCfg.provider || 'ollama',
    embedBaseUrl: embedCfg.base_url || '',
    embedModel: embedCfg.model || '',
    embedKeepAlive: embedCfg.keep_alive || '',
    transEnabled: Boolean(transCfg.enabled),
    transAutoTranscribe: transCfg.auto_transcribe !== false,
    transModelPath: transCfg.model_path || '',
    transLanguage: transCfg.language || '',
  };
}

function buildEventsFormFields(cfg: AssistantConfig) {
  const evCfg = cfg.events || {};
  const evProactiveCfg = evCfg.proactive || {};
  const evAlertCfg = evCfg.alerting || {};
  const evDefaultPolicy = evAlertCfg.default_policy || {};

  const selectedStates = new Set(
    Array.isArray(evProactiveCfg.agent_notify_states)
      ? evProactiveCfg.agent_notify_states.map((s) => s.trim().toLowerCase())
      : ['idle', 'waiting_permission', 'waiting_question']
  );

  const evAgentNotifyStates: { [key: string]: boolean } = {};

  for (const opt of AGENT_NOTIFY_OPTIONS) {
    evAgentNotifyStates[opt.value] = selectedStates.has(opt.value);
  }

  return {
    evEnabled: evCfg.enabled !== false,
    evAgentNotifyStates,
    evDefaultPing: evDefaultPolicy.discord_ping || 'opt_in',
    evDefaultChannelNotify: evDefaultPolicy.channel_notify || 'smart',
    evSmartPingGate: evAlertCfg.smart_ping_gate !== false,
    evQuietStart: evCfg.quiet_hours_start || '23:00',
    evQuietEnd: evCfg.quiet_hours_end || '07:00',
    evTimezone: evCfg.timezone || 'Local',
    evDwellMinutes: String(evCfg.waiting_dwell_minutes ?? 2),
    evCooldownMinutes: String(evCfg.escalation_cooldown_minutes ?? 30),
  };
}

export function createSettingsFormState(cfg: AssistantConfig = {}) {
  return {
    ...buildGeneralFormFields(cfg),
    ...buildModelFormFields(cfg),
    ...buildRoutingFormFields(cfg),
    ...buildLocationAndIntegrationsFormFields(cfg),
    ...buildNotificationsFormFields(cfg),
    ...buildDiscordFormFields(cfg),
    ...buildSandboxAndHostFormFields(cfg),
    ...buildLocalAIAndTranscribeFormFields(cfg),
    ...buildEventsFormFields(cfg),
  } satisfies SettingsFormState;
}

export type SettingsJsonFieldKey =
  | 'mcpServersJson'
  | 'extraVaultsJson'
  | 'haPathsJson'
  | 'credentialsJson'
  | 'notifChannelRefsJson'
  | 'discChannelsJson';

export interface ParsedSettingsJson {
  mcpServers: JsonValue[];
  extraVaults: JsonValue[];
  hostPaths: JsonValue[];
  credentialsPayload: JsonValue | null;
  discordChannelOPRefs: JsonObject;
  discordChannels: JsonObject;
}

export type ValidateSettingsJsonResult =
  | { ok: true; data: ParsedSettingsJson }
  | {
      ok: false;
      tab: SettingsTabId;
      field: SettingsJsonFieldKey;
      message: string;
      detailsKey?: 'mcp' | 'extraVaults' | 'creds' | 'notifRefs' | 'discChannels';
    };

function tryParseArrayField(raw: string) {
  try {
    return parseJsonArray(raw || '[]');
  } catch {
    return null;
  }
}

function tryParseOptionalObjectField(raw: string) {
  if (!raw.trim()) {
    return {} satisfies JsonObject;
  }

  try {
    return parseJsonObject(raw);
  } catch {
    return null;
  }
}

function tryParseOptionalValueField(raw: string) {
  if (!raw.trim()) {
    const emptyValue: JsonValue | null = null;

    return { ok: true as const, value: emptyValue };
  }

  try {
    const parsedValue: JsonValue | null = parseJsonValue(raw);

    return { ok: true as const, value: parsedValue };
  } catch {
    return { ok: false as const, value: null };
  }
}

function makeJsonValidationError(
  tab: SettingsTabId,
  field: SettingsJsonFieldKey,
  message: string,
  detailsKey?: 'mcp' | 'extraVaults' | 'creds' | 'notifRefs' | 'discChannels'
) {
  return {
    ok: false as const,
    tab,
    field,
    detailsKey,
    message,
  } satisfies ValidateSettingsJsonResult;
}

export function validateSettingsJsonFields(form: SettingsFormState) {
  const mcpServers = tryParseArrayField(form.mcpServersJson);

  if (!mcpServers) {
    return makeJsonValidationError(
      'integrations',
      'mcpServersJson',
      'Invalid MCP servers JSON',
      'mcp'
    );
  }

  const extraVaults = tryParseArrayField(form.extraVaultsJson);

  if (!extraVaults) {
    return makeJsonValidationError(
      'integrations',
      'extraVaultsJson',
      'Invalid extra vaults JSON',
      'extraVaults'
    );
  }

  const hostPaths = tryParseArrayField(form.haPathsJson);

  if (!hostPaths) {
    return makeJsonValidationError('sandbox', 'haPathsJson', 'Invalid host_access paths JSON');
  }

  const creds = tryParseOptionalValueField(form.credentialsJson);

  if (!creds.ok) {
    return makeJsonValidationError(
      'integrations',
      'credentialsJson',
      'Invalid credentials JSON',
      'creds'
    );
  }

  const discordChannelOPRefs = tryParseOptionalObjectField(form.notifChannelRefsJson);

  if (!discordChannelOPRefs) {
    return makeJsonValidationError(
      'alerts',
      'notifChannelRefsJson',
      'Invalid Discord channel refs JSON',
      'notifRefs'
    );
  }

  const discordChannels = tryParseOptionalObjectField(form.discChannelsJson);

  if (!discordChannels) {
    return makeJsonValidationError(
      'alerts',
      'discChannelsJson',
      'Invalid Discord channel map JSON',
      'discChannels'
    );
  }

  return {
    ok: true as const,
    data: {
      mcpServers,
      extraVaults,
      hostPaths,
      credentialsPayload: creds.value,
      discordChannelOPRefs,
      discordChannels,
    } satisfies ParsedSettingsJson,
  } satisfies ValidateSettingsJsonResult;
}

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

function buildEventsPayload(cfg: AssistantConfig, form: SettingsFormState) {
  const evCfg = cfg.events || {};
  const evProactiveCfg = evCfg.proactive || {};
  const evAlertCfg = evCfg.alerting || {};
  const evDefaultPolicy = evAlertCfg.default_policy || {};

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
    proactive: {
      ...evProactiveCfg,
      agent_notify_states: AGENT_NOTIFY_OPTIONS.flatMap((opt) =>
        form.evAgentNotifyStates[opt.value] ? [opt.value] : []
      ),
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
      ping_channel_name: form.discPingName.trim() || 'pings',
      ping_channel_id: form.discPingId.trim(),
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
    vault_exposure: form.vaultExposure,
    auto_write_dirs: cfg.auto_write_dirs,
    extra_vaults: parsed.extraVaults,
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
