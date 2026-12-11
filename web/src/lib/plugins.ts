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
import { decodePullSources, decodePushSources } from './pluginIntegrations';
import type {
  InstalledPlugin,
  PluginAWSConfig,
  PluginCapabilityBadge,
  PluginCollectionSpec,
  PluginConfigSpec,
  PluginConversationConfig,
  PluginDetailResponse,
  PluginDetailTab,
  PluginDoctorEntry,
  PluginEdgeConfig,
  PluginEventsConfig,
  PluginFilterMode,
  PluginManifest,
  PluginMCPConfig,
  PluginNamedMCPConfig,
  PluginSecretFieldSpec,
  PluginSecretsConfig,
  PluginServiceConfig,
  PluginStorageConfig,
  PluginStreamSourceConfig,
} from './pluginTypes';

export type * from './pluginTypes';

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
    profiles: decodeStringArray(sec, 'profiles'),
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
    exposure: getStringProp(mcp, 'exposure') || undefined,
    tags: decodeStringArray(mcp, 'tags'),
    require_personal: isBoolean(mcp.require_personal) ? mcp.require_personal : undefined,
    repos: decodeStringArray(mcp, 'repos'),
    load_mode: getStringProp(mcp, 'load_mode') || undefined,
    approval_policy: getStringProp(mcp, 'approval_policy') || undefined,
    require_approval_tools: decodeStringArray(mcp, 'require_approval_tools'),
  } satisfies PluginMCPConfig;
}

function decodeNamedMCPServers(raw: ReturnType<typeof getArrayProp>) {
  const out: PluginNamedMCPConfig[] = [];

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    const name = getStringProp(item, 'name');
    const url = getStringProp(item, 'url');

    if (!(name && url)) {
      continue;
    }

    out.push({
      name,
      url,
      transport: getStringProp(item, 'transport') || undefined,
      exposure: getStringProp(item, 'exposure') || undefined,
      tags: decodeStringArray(item, 'tags'),
      require_personal: isBoolean(item.require_personal) ? item.require_personal : undefined,
      repos: decodeStringArray(item, 'repos'),
      load_mode: getStringProp(item, 'load_mode') || undefined,
      approval_policy: getStringProp(item, 'approval_policy') || undefined,
      require_approval_tools: decodeStringArray(item, 'require_approval_tools'),
    });
  }

  return out;
}

function decodeStreamSources(raw: ReturnType<typeof getArrayProp>) {
  const out: PluginStreamSourceConfig[] = [];

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    const name = getStringProp(item, 'name');
    const url = getStringProp(item, 'url');

    if (!(name && url)) {
      continue;
    }

    out.push({
      name,
      url,
      enabled: isBoolean(item.enabled) ? item.enabled : undefined,
      default_channel: getStringProp(item, 'default_channel') || undefined,
    });
  }

  return out;
}

function decodeEventsConfig(events: JsonObject | null) {
  if (!events) {
    return undefined;
  }

  return {
    emits_prefix: getStringProp(events, 'emits_prefix') || undefined,
    subscribes: decodeStringArray(events, 'subscribes'),
    webhook: getStringProp(events, 'webhook') || undefined,
    push_sources: decodePushSources(getArrayProp(events, 'push_sources')),
    pull_sources: decodePullSources(getArrayProp(events, 'pull_sources')),
    stream_sources: decodeStreamSources(getArrayProp(events, 'stream_sources')),
  } satisfies PluginEventsConfig;
}

function decodeConversationConfig(conv: JsonObject | null) {
  if (!conv) {
    return undefined;
  }

  const provider = getStringProp(conv, 'provider');

  if (!provider) {
    return undefined;
  }

  return {
    provider,
    read_tool: getStringProp(conv, 'read_tool') || undefined,
  } satisfies PluginConversationConfig;
}

function decodeStorageConfig(storage: JsonObject | null) {
  if (!storage) {
    return undefined;
  }

  return {
    collections: decodeCollections(getObjectProp(storage, 'collections')),
  } satisfies PluginStorageConfig;
}

function decodeConfigSpec(cfg: JsonObject | null) {
  if (!cfg) {
    return undefined;
  }

  const schema = getStringProp(cfg, 'schema');

  if (!schema) {
    return undefined;
  }

  return {
    schema,
    reload_url: getStringProp(cfg, 'reload_url') || undefined,
  } satisfies PluginConfigSpec;
}

function decodeManifest(m: JsonObject | null) {
  return {
    name: getStringProp(m, 'name'),
    version: getStringProp(m, 'version'),
    description: getStringProp(m, 'description') || undefined,
    source: getStringProp(m, 'source') || undefined,
    auto_update: isBoolean(m?.auto_update) ? m.auto_update : undefined,
    capabilities: decodeStringArray(m, 'capabilities'),
    service: decodeServiceConfig(getObjectProp(m, 'service')),
    secrets: decodeSecretsConfig(getObjectProp(m, 'secrets')),
    aws: decodeAWSConfig(getObjectProp(m, 'aws')),
    edge: decodeEdgeConfig(getObjectProp(m, 'edge')),
    mcp: decodeMCPConfig(getObjectProp(m, 'mcp')),
    mcp_servers: decodeNamedMCPServers(getArrayProp(m, 'mcp_servers')),
    events: decodeEventsConfig(getObjectProp(m, 'events')),
    conversation: decodeConversationConfig(getObjectProp(m, 'conversation')),
    storage: decodeStorageConfig(getObjectProp(m, 'storage')),
    config: decodeConfigSpec(getObjectProp(m, 'config')),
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
    raw === 'config' || raw === 'store' || raw === 'logs' || raw === 'manifest' ? raw : 'overview';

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
    ...(m.mcp_servers || []).flatMap((s) => [s.name, s.url]),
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

function hasPluginEvents(events?: PluginEventsConfig) {
  if (!events) {
    return false;
  }

  return Boolean(
    events.emits_prefix ||
      events.subscribes?.length ||
      events.push_sources?.length ||
      events.pull_sources?.length ||
      events.stream_sources?.length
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

  if (m.service?.command?.length) {
    badges.push({ text: 'service', variant: 'neutral' });
  }

  if (m.secrets?.fields?.length) {
    badges.push({ text: `secrets:${m.secrets.fields.length}`, variant: 'neutral' });
  }

  const colCount = Object.keys(m.storage?.collections ?? {}).length;

  if (colCount > 0) {
    badges.push({ text: `store:${colCount}`, variant: 'ok' });
  }

  const mcpCount = (m.mcp?.url ? 1 : 0) + (m.mcp_servers?.length || 0);

  if (mcpCount > 0) {
    badges.push({ text: mcpCount > 1 ? `mcp:${mcpCount}` : 'mcp', variant: 'info' });
  }

  if (hasPluginEvents(m.events)) {
    badges.push({ text: 'events', variant: 'neutral' });
  }

  if (m.capabilities?.length) {
    badges.push({ text: `caps:${m.capabilities.length}`, variant: 'info' });
  }

  if (m.skills?.length) {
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
