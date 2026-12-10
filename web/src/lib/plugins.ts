import { sanitizeHttpUrl } from './adminViews';
import { ApiError } from './api';
import {
  getArrayProp,
  getObjectProp,
  getStringProp,
  isBoolean,
  isJsonObject,
  isString,
  type JsonObject,
  parseJsonValue,
  readJsonObject,
} from './decode';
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
  tags?: string[];
}

export interface PluginEventsConfig {
  emits_prefix?: string;
  subscribes?: string[];
  webhook?: string;
}

export interface PluginCollectionSpec {
  schema: string;
  search_fields?: string[];
  filter_fields?: string[];
}

export interface PluginStorageConfig {
  collections?: { [key: string]: PluginCollectionSpec };
}

export interface PluginManifest {
  name: string;
  version: string;
  description?: string;
  source?: string;
  auto_update?: boolean;
  service?: PluginServiceConfig;
  secrets?: PluginSecretsConfig;
  aws?: PluginAWSConfig;
  edge?: PluginEdgeConfig;
  mcp?: PluginMCPConfig;
  events?: PluginEventsConfig;
  storage?: PluginStorageConfig;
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

export type PluginDetailTab = 'overview' | 'store' | 'logs' | 'manifest';

export type PluginFilterMode = 'all' | 'healthy' | 'unhealthy' | 'edge' | 'storage';

export interface PluginCapabilityBadge {
  text: string;
  variant: BadgeVariant;
}

function decodeStringArray(obj: JsonObject | null, key: string) {
  const out: string[] = [];

  for (const item of getArrayProp(obj, key)) {
    if (isString(item)) {
      out.push(item);
    }
  }

  return out;
}

function decodeStringMap(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const out: { [key: string]: string } = {};

  for (const [k, v] of Object.entries(obj)) {
    if (isString(v)) {
      out[k] = v;
    }
  }

  return out;
}

function decodeSecretFields(rawFields: ReturnType<typeof getArrayProp>) {
  const fields: PluginSecretFieldSpec[] = [];

  for (const item of rawFields) {
    if (!isJsonObject(item)) {
      continue;
    }

    const field = getStringProp(item, 'field');
    const env = getStringProp(item, 'env');

    if (!(field || env)) {
      continue;
    }

    fields.push({
      env,
      field,
      required: isBoolean(item.required) ? item.required : undefined,
      generate: getStringProp(item, 'generate') || undefined,
      provider: getStringProp(item, 'provider') || undefined,
      concealed: isBoolean(item.concealed) ? item.concealed : undefined,
      description: getStringProp(item, 'description') || undefined,
    });
  }

  return fields;
}

function decodeCollections(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const out: { [key: string]: PluginCollectionSpec } = {};

  for (const [key, val] of Object.entries(obj)) {
    if (!isJsonObject(val)) {
      continue;
    }

    out[key] = {
      schema: getStringProp(val, 'schema'),
      search_fields: decodeStringArray(val, 'search_fields'),
      filter_fields: decodeStringArray(val, 'filter_fields'),
    };
  }

  return out;
}

function decodeServiceConfig(svc: JsonObject | null) {
  if (!svc) {
    return undefined;
  }

  return {
    upstream: getStringProp(svc, 'upstream'),
    health: getStringProp(svc, 'health') || undefined,
    command: decodeStringArray(svc, 'command'),
    env: decodeStringMap(getObjectProp(svc, 'env')),
  } satisfies PluginServiceConfig;
}

function decodeSecretsConfig(sec: JsonObject | null) {
  if (!sec) {
    return undefined;
  }

  return {
    vault: getStringProp(sec, 'vault') || undefined,
    item: getStringProp(sec, 'item') || undefined,
    fields: decodeSecretFields(getArrayProp(sec, 'fields')),
  } satisfies PluginSecretsConfig;
}

function decodeAWSConfig(aws: JsonObject | null) {
  if (!aws) {
    return undefined;
  }

  return {
    region: getStringProp(aws, 'region') || undefined,
    stack_name: getStringProp(aws, 'stack_name') || undefined,
    iam_user: getStringProp(aws, 'iam_user') || undefined,
    policy_arn_output: getStringProp(aws, 'policy_arn_output') || undefined,
  } satisfies PluginAWSConfig;
}

function decodeEdgeConfig(edge: JsonObject | null) {
  if (!edge) {
    return undefined;
  }

  return {
    subdomain: getStringProp(edge, 'subdomain'),
    exposure: getStringProp(edge, 'exposure') || undefined,
    frame_ancestors: decodeStringArray(edge, 'frame_ancestors'),
  } satisfies PluginEdgeConfig;
}

function decodeMCPConfig(mcp: JsonObject | null) {
  if (!mcp) {
    return undefined;
  }

  return {
    url: getStringProp(mcp, 'url'),
    transport: getStringProp(mcp, 'transport') || undefined,
    tags: decodeStringArray(mcp, 'tags'),
  } satisfies PluginMCPConfig;
}

function decodeEventsConfig(events: JsonObject | null) {
  if (!events) {
    return undefined;
  }

  return {
    emits_prefix: getStringProp(events, 'emits_prefix') || undefined,
    subscribes: decodeStringArray(events, 'subscribes'),
    webhook: getStringProp(events, 'webhook') || undefined,
  } satisfies PluginEventsConfig;
}

function decodeStorageConfig(storage: JsonObject | null) {
  if (!storage) {
    return undefined;
  }

  return {
    collections: decodeCollections(getObjectProp(storage, 'collections')),
  } satisfies PluginStorageConfig;
}

function decodeManifest(m: JsonObject | null) {
  return {
    name: getStringProp(m, 'name'),
    version: getStringProp(m, 'version'),
    description: getStringProp(m, 'description') || undefined,
    source: getStringProp(m, 'source') || undefined,
    auto_update: isBoolean(m?.auto_update) ? m.auto_update : undefined,
    service: decodeServiceConfig(getObjectProp(m, 'service')),
    secrets: decodeSecretsConfig(getObjectProp(m, 'secrets')),
    aws: decodeAWSConfig(getObjectProp(m, 'aws')),
    edge: decodeEdgeConfig(getObjectProp(m, 'edge')),
    mcp: decodeMCPConfig(getObjectProp(m, 'mcp')),
    events: decodeEventsConfig(getObjectProp(m, 'events')),
    storage: decodeStorageConfig(getObjectProp(m, 'storage')),
    skills: decodeStringArray(m, 'skills'),
  } satisfies PluginManifest;
}

function decodePluginDetailResponse(data: JsonObject | null) {
  const p = getObjectProp(data, 'plugin');
  const rel = getObjectProp(data, 'release');

  return {
    plugin: {
      manifest: decodeManifest(getObjectProp(p, 'manifest')),
      dir: getStringProp(p, 'dir'),
      skill_dirs: decodeStringArray(p, 'skill_dirs'),
    },
    release: rel
      ? {
          source: getStringProp(rel, 'source'),
          tag: getStringProp(rel, 'tag'),
          etag: getStringProp(rel, 'etag') || undefined,
          asset_name: getStringProp(rel, 'asset_name') || undefined,
          sha256: getStringProp(rel, 'sha256') || undefined,
          installed_at: getStringProp(rel, 'installed_at') || undefined,
          checked_at: getStringProp(rel, 'checked_at') || undefined,
        }
      : undefined,
  } satisfies PluginDetailResponse;
}

export async function uploadPluginBundle(file: File, noService: boolean) {
  const qs = noService ? '?no_service=1' : '';

  const resp = await fetch(`/v1/plugins/install${qs}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/gzip' },
    credentials: 'same-origin',
    body: file,
  });

  const text = await resp.text();
  let data: JsonObject | null = null;

  if (text) {
    try {
      data = readJsonObject(parseJsonValue(text));
    } catch {
      data = null;
    }
  }

  if (!resp.ok) {
    const errField = getStringProp(data, 'error');
    const reasonField = getStringProp(data, 'reason');

    const msg =
      errField && reasonField
        ? `${errField}: ${reasonField}`
        : reasonField || errField || `${resp.status} ${resp.statusText}`;

    throw new ApiError(msg, resp.status, data);
  }

  return decodePluginDetailResponse(data);
}

function normalizeDetailTab(raw: string) {
  const tab: PluginDetailTab =
    raw === 'store' || raw === 'logs' || raw === 'manifest' ? raw : 'overview';

  return tab;
}

export function parsePluginSubRoute(subRoute: string) {
  const trimmed = (subRoute || '').trim().replace(/^\/+|\/+$/g, '');
  const defaultTab: PluginDetailTab = 'overview';

  if (!trimmed) {
    return { name: '', tab: defaultTab };
  }

  const slashIdx = trimmed.indexOf('/');

  if (slashIdx < 0) {
    return { name: decodeURIComponent(trimmed), tab: defaultTab };
  }

  const rawName = trimmed.slice(0, slashIdx);
  const rawTab = trimmed.slice(slashIdx + 1).trim();

  return {
    name: decodeURIComponent(rawName),
    tab: normalizeDetailTab(rawTab),
  };
}

export function pluginEdgeUrl(plugin: InstalledPlugin, tlsDomain: string) {
  const sub = (plugin.manifest.edge?.subdomain || '').trim();
  const dom = (tlsDomain || '').trim().replace(/^\.+|\.+$/g, '');

  if (!(sub && dom)) {
    return null;
  }

  return sanitizeHttpUrl(`https://${sub}.${dom}`);
}

function matchesPluginFilter(
  plugin: InstalledPlugin,
  filter: PluginFilterMode,
  healthMap: { [name: string]: PluginDoctorEntry | undefined }
) {
  const m = plugin.manifest;
  const doc = healthMap[m.name];

  if (filter === 'healthy') {
    return doc?.healthy === true;
  }

  if (filter === 'unhealthy') {
    return doc !== undefined && !doc.healthy;
  }

  if (filter === 'edge') {
    return Boolean(m.edge?.subdomain);
  }

  if (filter === 'storage') {
    return Boolean(m.storage?.collections && Object.keys(m.storage.collections).length > 0);
  }

  return true;
}

function matchesPluginQuery(plugin: InstalledPlugin, query: string) {
  if (!query) {
    return true;
  }

  const m = plugin.manifest;

  const haystacks = [
    m.name,
    m.version,
    m.description || '',
    m.source || '',
    m.edge?.subdomain || '',
    m.mcp?.url || '',
    ...(m.skills || []),
  ];

  return haystacks.some((val) => val.toLowerCase().includes(query));
}

export function filterPlugins(
  plugins: InstalledPlugin[],
  query: string,
  filter: PluginFilterMode,
  healthMap: { [name: string]: PluginDoctorEntry | undefined }
) {
  const q = query.trim().toLowerCase();

  return plugins.filter(
    (plugin) => matchesPluginFilter(plugin, filter, healthMap) && matchesPluginQuery(plugin, q)
  );
}

export function buildPluginCapabilityBadges(plugin: InstalledPlugin) {
  const badges: PluginCapabilityBadge[] = [];
  const m = plugin.manifest;

  if (m.edge?.subdomain) {
    badges.push({
      text: m.edge.exposure ? `edge:${m.edge.exposure}` : 'edge',
      variant: 'info',
    });
  }

  if (m.service?.command && m.service.command.length > 0) {
    badges.push({ text: 'service', variant: 'neutral' });
  }

  if (m.secrets?.fields && m.secrets.fields.length > 0) {
    badges.push({ text: `secrets:${m.secrets.fields.length}`, variant: 'neutral' });
  }

  if (m.storage?.collections && Object.keys(m.storage.collections).length > 0) {
    badges.push({
      text: `store:${Object.keys(m.storage.collections).length}`,
      variant: 'ok',
    });
  }

  if (m.mcp?.url) {
    badges.push({ text: 'mcp', variant: 'info' });
  }

  if (m.events?.emits_prefix || (m.events?.subscribes && m.events.subscribes.length > 0)) {
    badges.push({ text: 'events', variant: 'neutral' });
  }

  if (m.skills && m.skills.length > 0) {
    badges.push({ text: `skills:${m.skills.length}`, variant: 'neutral' });
  }

  return badges;
}

export function parseMissingSecretFields(err: ApiError) {
  if (err.status !== 422 || !err.data) {
    return [] satisfies PluginSecretFieldSpec[];
  }

  return decodeSecretFields(getArrayProp(err.data, 'missing_fields'));
}
