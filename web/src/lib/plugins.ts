import { sanitizeHttpUrl } from './adminViews';
import { type ApiError, parseApiResponse } from './api';
import { getArrayProp, getStringProp, isBoolean, isJsonObject } from './decode';
import type {
  InstalledPlugin,
  PluginCapabilityBadge,
  PluginDetailResponse,
  PluginDetailTab,
  PluginDoctorEntry,
  PluginEventsConfig,
  PluginFilterMode,
  PluginSecretFieldSpec,
} from './pluginTypes';

export type * from './pluginTypes';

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

export async function uploadPluginBundle(file: File, noService: boolean) {
  const qs = noService ? '?no_service=1' : '';

  const resp = await fetch(`/v1/plugins/install${qs}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/gzip' },
    credentials: 'same-origin',
    body: file,
  });

  return parseApiResponse<PluginDetailResponse>(resp);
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
