import type { JsonObject } from '../decode';
import type { ExternalLink } from '../externalLinks';

export const QUICK_SPAWN_HARNESS_STORAGE_KEY = 'fleet_quick_spawn_harness';
export const QUICK_SPAWN_REPO_STORAGE_KEY = 'fleet_quick_spawn_repo';
export const QUICK_SPAWN_DEVICE_STORAGE_KEY = 'fleet_quick_spawn_device';
export const QUICK_SPAWN_REPO_MAP_STORAGE_KEY = 'fleet_quick_spawn_repo_by_device';

export interface PathCatalogEntry {
  device: string;
  path: string;
  tilde_path?: string;
  subpath?: string;
  repo?: string;
  last_seen?: string;
  use_count?: number;
}

export interface PathsCatalog {
  paths?: readonly PathCatalogEntry[];
  repos?: readonly string[];
  workspaces?: JsonObject;
}

export interface DeviceConfigEntry {
  workspace_dir?: string;
}

export interface QuickSpawnRepoSuggestion {
  value: string;
  name: string;
  pathHint: string;
  label: string;
  detail: string;
  devices: string[];
  last_seen: string;
  use_count: number;
}

export interface BuildQuickSpawnReposOptions {
  device?: string;
  defaultDevices?: readonly string[];
  deviceConfigs?: Readonly<Record<string, DeviceConfigEntry | undefined>>;
}

export interface NavigatorLike {
  userAgent?: string;
  platform?: string;
  maxTouchPoints?: number;
}

export type ClientPlatform = 'android' | 'ios' | 'macos' | 'other';

export interface CapabilityFlag {
  ok?: boolean;
  via?: string;
  reason?: string;
}

export interface SessionCapabilities {
  remote_ui?: string;
  steer_mid_turn?: CapabilityFlag;
  queue_while_busy?: CapabilityFlag;
  follow_up_idle?: CapabilityFlag;
  remote_approve?: CapabilityFlag;
  live_stream?: CapabilityFlag;
  turn_reply?: CapabilityFlag;
  read_artifacts?: CapabilityFlag;
}

export interface SessionPendingAction {
  kind?: string;
  tool?: string;
  detail?: string;
  action_id?: string;
  options?: string;
}

export interface SessionLiveProgress {
  phase?: string;
  recent_text?: string;
  last_error?: string;
}

export interface AgentSessionRecord {
  session_id: string;
  device?: string;
  harness?: string;
  backend?: string;
  name?: string;
  title?: string;
  full_raw_id?: string;
  repo?: string;
  branch?: string;
  cwd?: string;
  state?: string;
  live?: boolean;
  summary?: string;
  last_assistant?: string;
  updated_at?: string;
  waiting_seconds?: number;
  state_age_seconds?: number;
  git_diff_stat?: string;
  remote_url?: string;
  git_remote_url?: string;
  external_links?: ExternalLink[];
  rex_session?: string;
  rex_block?: string;
  pending_action?: SessionPendingAction | null;
  live_progress?: SessionLiveProgress | null;
  effective_capabilities?: SessionCapabilities | null;
  capabilities?: SessionCapabilities | null;
}

export interface RexTargetInfo {
  host: string;
  device: string;
  session: string;
  block: string;
  rexPocketUrl: string;
  rexAppUrl: string;
}

export interface ResolvedSessionDeepLink {
  kind: 'web' | 'terminal';
  platform: string;
  label: string;
  appUrl: string;
  appLabel: string;
  url: string;
  copyText: string;
  hint: string;
  rexTarget: RexTargetInfo | null;
}

export interface OverviewAgentsSummary {
  live?: number;
  waiting?: number;
  working?: number;
  waiting_process?: number;
}

export type DrawerBadgeTone = 'none' | 'open' | 'running' | 'needs';

export interface DrawerBadgeSummary {
  count: number;
  tone: DrawerBadgeTone;
  topicsCount: number;
  sessionsCount: number;
  sessionsTone: DrawerBadgeTone;
}

export interface FollowUpHint {
  canReply: boolean;
  modeLabel: string;
  reason: string;
}

export interface FilterDrawerSessionsOptions {
  stateFilter?: string;
  query?: string;
}

export interface RexPocketHrefParams {
  host?: string;
  device?: string;
  session?: string;
  block?: string;
}
