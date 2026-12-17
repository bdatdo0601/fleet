import type { JsonObject, JsonValue } from '../decode';
import type { EventIngressRule, EventTriageConfig } from '../triageTypes';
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
  auto_write_dirs?: string[];
  git_auto_commit?: boolean;
  observer_threshold_tokens?: number;
  observer_idle_minutes?: number;
  reflector_threshold_bytes?: number;
  models?: {
    default_chat?: string;
    fast?: string;
    frontier?: string;
    decision?: string;
    extraction?: string;
    observer?: string;
    reflector?: string;
    ui?: string;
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
      digest_times?: string[];
      triage_notes?: string;
    };
    ingress_rules?: EventIngressRule[];
    triage?: EventTriageConfig;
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
  defaultChatModel: string;
  fastModel: string;
  frontierModel: string;
  decisionModel: string;
  extractionModel: string;
  observerModel: string;
  uiModel: string;
  observerThresholdTokens: string;
  observerIdleMinutes: string;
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
  evIngressRules: EventIngressRule[];
  evTriageEnabled: boolean;
  evTriageMaxPendingDigests: string;
  evTriageFastDebounceSec: string;
  evTriageFastMaxWaitSec: string;
  evTriageBurstyDebounceSec: string;
  evTriageBurstyMaxWaitSec: string;
  evTriageLowDebounceSec: string;
  evTriageLowMaxWaitSec: string;
  evTriageBriefingMergeMins: string;
  evTriageRespectQuietHours: boolean;
  evTriageDigestModel: string;
  evTriageModel: string;
  evTriageBriefingModel: string;
  evTriageBriefingSynthesisModel: string;
  evTriageJevScoringEnabled: boolean;
  evTriageNotes: string;
  evDigestTimes: string;
  transEnabled: boolean;
  transAutoTranscribe: boolean;
  transModelPath: string;
  transLanguage: string;
}

export type SettingsJsonFieldKey =
  | 'mcpServersJson'
  | 'haPathsJson'
  | 'credentialsJson'
  | 'notifChannelRefsJson'
  | 'discChannelsJson';

export interface ParsedSettingsJson {
  mcpServers: JsonValue[];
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
      detailsKey?: 'mcp' | 'creds' | 'notifRefs' | 'discChannels';
    };
