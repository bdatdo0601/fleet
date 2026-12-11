import type { JsonObject } from './decode';
import type { BadgeVariant } from './types';

export interface PluginServiceConfig {
  upstream: string;
  health?: string;
  command?: string[];
  env?: { [key: string]: string };
}

export interface PluginSecretFieldSpec {
  env: string;
  field: string;
  required?: boolean;
  generate?: string;
  provider?: string;
  concealed?: boolean;
  description?: string;
}

export interface PluginSecretsConfig {
  vault?: string;
  item?: string;
  profiles?: string[];
  fields?: PluginSecretFieldSpec[];
}

export interface PluginAWSConfig {
  region?: string;
  stack_name?: string;
  iam_user?: string;
  policy_arn_output?: string;
}

export interface PluginEdgeConfig {
  subdomain: string;
  exposure?: string;
  frame_ancestors?: string[];
}

export interface PluginMCPConfig {
  url: string;
  transport?: string;
  exposure?: string;
  tags?: string[];
  require_personal?: boolean;
  repos?: string[];
  load_mode?: string;
  approval_policy?: string;
  require_approval_tools?: string[];
}

export interface PluginNamedMCPConfig extends PluginMCPConfig {
  name: string;
}

export interface PluginPushSourceConfig {
  name: string;
  kind?: string;
  enabled?: boolean;
  webhook_secret_op_ref?: string;
  allow_unsigned?: boolean;
  forward_url?: string;
  forward_only?: boolean;
  default_channel?: string;
}

export interface PluginPullSourceConfig {
  name: string;
  kind: string;
  enabled?: boolean;
  interval_minutes?: number;
  url?: string;
  token_op_ref?: string;
  default_channel?: string;
  prompt?: string;
}

export interface PluginStreamSourceConfig {
  name: string;
  url: string;
  enabled?: boolean;
  default_channel?: string;
}

export interface PluginEventsConfig {
  emits_prefix?: string;
  subscribes?: string[];
  webhook?: string;
  push_sources?: PluginPushSourceConfig[];
  pull_sources?: PluginPullSourceConfig[];
  stream_sources?: PluginStreamSourceConfig[];
}

export interface PluginConversationConfig {
  provider: string;
  read_tool?: string;
}

export interface PluginCollectionSpec {
  schema: string;
  search_fields?: string[];
  filter_fields?: string[];
}

export interface PluginStorageConfig {
  collections?: { [key: string]: PluginCollectionSpec };
}

export interface PluginConfigSpec {
  schema: string;
  reload_url?: string;
}

export interface PluginManifest {
  name: string;
  version: string;
  description?: string;
  source?: string;
  auto_update?: boolean;
  capabilities?: string[];
  service?: PluginServiceConfig;
  secrets?: PluginSecretsConfig;
  aws?: PluginAWSConfig;
  edge?: PluginEdgeConfig;
  mcp?: PluginMCPConfig;
  mcp_servers?: PluginNamedMCPConfig[];
  events?: PluginEventsConfig;
  conversation?: PluginConversationConfig;
  storage?: PluginStorageConfig;
  config?: PluginConfigSpec;
  skills?: string[];
}

export interface InstalledPlugin {
  manifest: PluginManifest;
  dir: string;
  skill_dirs?: string[];
}

export interface PluginReleaseState {
  source: string;
  tag: string;
  etag?: string;
  asset_name?: string;
  sha256?: string;
  installed_at?: string;
  checked_at?: string;
}

export interface PluginDoctorEntry {
  name: string;
  subdomain?: string;
  health_url?: string;
  status_code?: number;
  healthy: boolean;
  error?: string;
  release_tag?: string;
}

export interface PluginUpdateEntry {
  name: string;
  old_tag?: string;
  new_tag?: string;
  updated: boolean;
  skipped_reason?: string;
  plugin?: InstalledPlugin;
  error?: string;
}

export interface PluginOnboardSummary {
  vault: string;
  item: string;
  profile?: string;
  created: boolean;
  written_fields?: string[];
  preserved_fields?: string[];
  generated_fields?: string[];
  aws_fields?: string[];
}

export interface PluginCollectionInfo {
  name: string;
  schema: string;
  search_fields?: string[];
  filter_fields?: string[];
  count: number;
}

export interface PluginStoreRecord {
  collection: string;
  id: string;
  data: JsonObject;
  created_at: string;
  updated_at: string;
}

export interface PluginDetailResponse {
  plugin: InstalledPlugin;
  release?: PluginReleaseState;
}

export interface PluginConfigResponse {
  plugin: string;
  schema?: JsonObject;
  config: JsonObject;
  updated_at?: string;
  reload_url?: string;
}

export interface PluginConfigSaveResponse {
  plugin: string;
  config: JsonObject;
  updated_at?: string;
  reloaded: boolean;
  reload_error?: string;
}

export type PluginDetailTab = 'overview' | 'config' | 'store' | 'logs' | 'manifest';

export type PluginFilterMode = 'all' | 'healthy' | 'unhealthy' | 'edge' | 'storage';

export interface PluginCapabilityBadge {
  text: string;
  variant: BadgeVariant;
}
