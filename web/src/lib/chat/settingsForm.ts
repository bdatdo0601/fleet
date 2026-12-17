import {
  type JsonObject,
  type JsonValue,
  parseJsonArray,
  parseJsonObject,
  parseJsonValue,
} from '../decode';
import {
  AGENT_NOTIFY_OPTIONS,
  type AssistantConfig,
  type ParsedSettingsJson,
  type SettingsFormState,
  type SettingsJsonFieldKey,
  type SettingsTabId,
  type ValidateSettingsJsonResult,
} from './settingsTypes';

function buildGeneralFormFields(cfg: AssistantConfig) {
  return {
    enabled: Boolean(cfg.enabled),
    zdr: cfg.zdr !== false,
    autoApprove: Boolean(cfg.auto_approve),
    apiKey: '',
    vaultPath: cfg.vault_path || '',
  };
}

function buildModelFormFields(cfg: AssistantConfig) {
  const models = cfg.models || {};

  return {
    defaultChatModel: models.default_chat || '',
    fastModel: models.fast || '',
    frontierModel: models.frontier || '',
    decisionModel: models.decision || '',
    extractionModel: models.extraction || '',
    observerModel: models.observer || '',
    uiModel: models.ui || '',
    observerThresholdTokens: String(cfg.observer_threshold_tokens ?? 3000),
    observerIdleMinutes: String(cfg.observer_idle_minutes ?? 30),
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

function buildTriageTimingFields(
  evTriageCfg: NonNullable<NonNullable<AssistantConfig['events']>['triage']>
) {
  return {
    evTriageMaxPendingDigests: String(evTriageCfg.max_pending_digests ?? 10),
    evTriageFastDebounceSec: String(evTriageCfg.fast_debounce_seconds ?? 10),
    evTriageFastMaxWaitSec: String(evTriageCfg.fast_max_wait_seconds ?? 30),
    evTriageBurstyDebounceSec: String(evTriageCfg.bursty_debounce_seconds ?? 20),
    evTriageBurstyMaxWaitSec: String(evTriageCfg.bursty_max_wait_seconds ?? 60),
    evTriageLowDebounceSec: String(evTriageCfg.low_debounce_seconds ?? 60),
    evTriageLowMaxWaitSec: String(evTriageCfg.low_max_wait_seconds ?? 180),
  };
}

function buildTriageFormFields(evCfg: NonNullable<AssistantConfig['events']>) {
  const evProactiveCfg = evCfg.proactive || {};
  const evTriageCfg = evCfg.triage || {};

  const evIngressRules = Array.isArray(evCfg.ingress_rules)
    ? evCfg.ingress_rules.map((r) => ({ ...r }))
    : [];

  const digestTimes = Array.isArray(evProactiveCfg.digest_times)
    ? evProactiveCfg.digest_times.join(', ')
    : '';

  return {
    evIngressRules,
    evTriageEnabled: evTriageCfg.enabled !== false,
    ...buildTriageTimingFields(evTriageCfg),
    evTriageBriefingMergeMins: String(evTriageCfg.briefing_merge_minutes ?? 15),
    evTriageRespectQuietHours: evTriageCfg.respect_quiet_hours !== false,
    evTriageDigestModel: evTriageCfg.digest_model || '',
    evTriageModel: evTriageCfg.model || '',
    evTriageBriefingModel: evTriageCfg.briefing_model || '',
    evTriageBriefingSynthesisModel: evTriageCfg.briefing_synthesis_model || '',
    evTriageJevScoringEnabled: evTriageCfg.jev_scoring_enabled !== false,
    evTriageNotes: evProactiveCfg.triage_notes || '',
    evDigestTimes: digestTimes,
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
    ...buildTriageFormFields(evCfg),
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
  detailsKey?: 'mcp' | 'creds' | 'notifRefs' | 'discChannels'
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
      hostPaths,
      credentialsPayload: creds.value,
      discordChannelOPRefs,
      discordChannels,
    } satisfies ParsedSettingsJson,
  } satisfies ValidateSettingsJsonResult;
}
