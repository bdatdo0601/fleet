import type { SkillRecord } from './adminViews';
import type { MCPServerConfig, MCPServerStatus } from './chat/settingsTypes';
import { getNumberProp, getStringProp, isBoolean, isJsonObject, type JsonValue } from './decode';
import type {
  PluginManifest,
  PluginMCPConfig,
  PluginPullSourceConfig,
  PluginPushSourceConfig,
} from './pluginTypes';
import type { BadgeVariant } from './types';

export interface PluginIntegrationEventSource {
  key: string;
  name: string;
  type: 'push' | 'pull' | 'stream';
  kind: string;
  mode: string;
  endpoint: string;
  defaultChannel: string;
  enabled: boolean;
  forwardOnly: boolean;
}

export interface PluginIntegrationStatusBadge {
  text: string;
  variant: BadgeVariant;
}

export interface PluginIntegrationMCPRow {
  name: string;
  isPrimary: boolean;
  url: string;
  transport: string;
  exposure: string;
  loadMode: string;
  approvalPolicy: string;
  requirePersonal?: boolean;
  tags: string[];
  repos: string[];
  requireApprovalTools: string[];
  status: MCPServerStatus | null;
  liveConfig: MCPServerConfig | null;
  statusBadge: PluginIntegrationStatusBadge;
  statusDetail: string;
  oauthBadge: PluginIntegrationStatusBadge | null;
  canRestart: boolean;
  skills: SkillRecord[];
  events: PluginIntegrationEventSource[];
}

export interface PluginIntegrationsModel {
  mcpRows: PluginIntegrationMCPRow[];
  unboundSkills: SkillRecord[];
  manifestSkillPaths: string[];
  eventSources: PluginIntegrationEventSource[];
  totalSkillCount: number;
  hasAnyIntegrations: boolean;
}

interface DeclaredMCPItem {
  name: string;
  isPrimary: boolean;
  cfg: PluginMCPConfig;
}

function makeBadge(text: string, variant: BadgeVariant) {
  return { text, variant } satisfies PluginIntegrationStatusBadge;
}

function makeResolvedStatus(text: string, variant: BadgeVariant, statusDetail = '') {
  return {
    statusBadge: makeBadge(text, variant),
    statusDetail,
  };
}

export function decodePushSources(raw: JsonValue[]) {
  const out: PluginPushSourceConfig[] = [];

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    const name = getStringProp(item, 'name');

    if (!name) {
      continue;
    }

    out.push({
      name,
      kind: getStringProp(item, 'kind') || undefined,
      enabled: isBoolean(item.enabled) ? item.enabled : undefined,
      webhook_secret_op_ref: getStringProp(item, 'webhook_secret_op_ref') || undefined,
      allow_unsigned: isBoolean(item.allow_unsigned) ? item.allow_unsigned : undefined,
      forward_url: getStringProp(item, 'forward_url') || undefined,
      forward_only: isBoolean(item.forward_only) ? item.forward_only : undefined,
      default_channel: getStringProp(item, 'default_channel') || undefined,
    });
  }

  return out;
}

export function decodePullSources(raw: JsonValue[]) {
  const out: PluginPullSourceConfig[] = [];

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    const name = getStringProp(item, 'name');
    const kind = getStringProp(item, 'kind');

    if (!(name && kind)) {
      continue;
    }

    const interval = getNumberProp(item, 'interval_minutes', 0);

    out.push({
      name,
      kind,
      enabled: isBoolean(item.enabled) ? item.enabled : undefined,
      interval_minutes: interval > 0 ? interval : undefined,
      url: getStringProp(item, 'url') || undefined,
      token_op_ref: getStringProp(item, 'token_op_ref') || undefined,
      default_channel: getStringProp(item, 'default_channel') || undefined,
      prompt: getStringProp(item, 'prompt') || undefined,
    });
  }

  return out;
}

function collectDeclaredMCPs(manifest: PluginManifest) {
  const declared: DeclaredMCPItem[] = [];
  const primaryName = manifest.name.trim().toLowerCase();

  if (manifest.mcp?.url && primaryName) {
    declared.push({
      name: primaryName,
      isPrimary: true,
      cfg: manifest.mcp,
    });
  }

  for (const entry of manifest.mcp_servers || []) {
    const cleanName = entry.name.trim().toLowerCase();

    if (!(cleanName && entry.url)) {
      continue;
    }

    declared.push({
      name: cleanName,
      isPrimary: false,
      cfg: entry,
    });
  }

  return declared;
}

function collectPushEventSources(pushSources: PluginPushSourceConfig[] = []) {
  const out: PluginIntegrationEventSource[] = [];

  for (const push of pushSources) {
    const forwardOnly = Boolean(push.forward_only);
    const kind = push.kind || 'plugin_webhook';

    out.push({
      key: `push:${push.name}`,
      name: push.name,
      type: 'push',
      kind,
      mode: forwardOnly ? 'forward_only' : kind,
      endpoint: push.forward_url || '-',
      defaultChannel: push.default_channel || '-',
      enabled: push.enabled !== false,
      forwardOnly,
    });
  }

  return out;
}

function collectPullEventSources(pullSources: PluginPullSourceConfig[] = []) {
  const out: PluginIntegrationEventSource[] = [];

  for (const pull of pullSources) {
    const interval = pull.interval_minutes || 0;
    const kind = pull.kind || 'plugin_pull';

    out.push({
      key: `pull:${pull.name}`,
      name: pull.name,
      type: 'pull',
      kind,
      mode: interval > 0 ? `every ${interval}m` : kind,
      endpoint: pull.url || '-',
      defaultChannel: pull.default_channel || '-',
      enabled: pull.enabled !== false,
      forwardOnly: false,
    });
  }

  return out;
}

function collectStreamEventSources(manifest: PluginManifest) {
  const out: PluginIntegrationEventSource[] = [];

  for (const stream of manifest.events?.stream_sources || []) {
    out.push({
      key: `stream:${stream.name}`,
      name: stream.name,
      type: 'stream',
      kind: 'stream',
      mode: 'SSE stream',
      endpoint: stream.url,
      defaultChannel: stream.default_channel || '-',
      enabled: stream.enabled !== false,
      forwardOnly: false,
    });
  }

  return out;
}

function collectEventSources(manifest: PluginManifest) {
  const events = manifest.events;

  if (!events) {
    return [] satisfies PluginIntegrationEventSource[];
  }

  return [
    ...collectPushEventSources(events.push_sources),
    ...collectPullEventSources(events.pull_sources),
    ...collectStreamEventSources(manifest),
  ];
}

function resolveMCPStatus(
  liveAvailable: boolean,
  liveConfig: MCPServerConfig | null,
  status: MCPServerStatus | null,
  effectiveLoadMode: string
) {
  if (!liveAvailable) {
    return makeResolvedStatus('manifest only', 'neutral');
  }

  if (!(status || liveConfig)) {
    return makeResolvedStatus('not registered', 'neutral');
  }

  if (status?.error) {
    return makeResolvedStatus('error', 'danger', status.error);
  }

  if (liveConfig?.enabled === false || status?.enabled === false) {
    return makeResolvedStatus('disabled', 'neutral');
  }

  if (status?.connected) {
    return makeResolvedStatus(`connected · ${status.tool_count || 0} tool(s)`, 'ok');
  }

  if (effectiveLoadMode === 'on_demand') {
    return makeResolvedStatus('on_demand · dormant', 'info', 'Activates on skill read');
  }

  return makeResolvedStatus('disconnected', 'warn');
}

function resolveOAuthBadge(liveConfig: MCPServerConfig | null, status: MCPServerStatus | null) {
  if (!liveConfig?.oauth?.enabled) {
    return null;
  }

  return status?.oauth_authorized
    ? makeBadge('oauth:ok', 'ok')
    : makeBadge('oauth:disconnected', 'warn');
}

function skillBindsServer(skill: SkillRecord, serverName: string) {
  for (const ref of skill.mcp_servers || []) {
    if (ref.trim().toLowerCase() === serverName) {
      return true;
    }
  }

  return false;
}

function eventMatchesServer(src: PluginIntegrationEventSource, rowName: string, rowSuffix: string) {
  const srcName = src.name.trim().toLowerCase();

  if (srcName === rowName) {
    return true;
  }

  return rowSuffix !== '' && srcName === rowSuffix;
}

function indexLiveServers(liveServers: MCPServerConfig[]) {
  const lookup = new Map<string, MCPServerConfig>();

  for (const srv of liveServers) {
    const key = srv.name.trim().toLowerCase();

    if (key) {
      lookup.set(key, srv);
    }
  }

  return lookup;
}

function indexLiveStatuses(liveStatuses: MCPServerStatus[]) {
  const lookup = new Map<string, MCPServerStatus>();

  for (const st of liveStatuses) {
    const key = (st.name || '').trim().toLowerCase();

    if (key) {
      lookup.set(key, st);
    }
  }

  return lookup;
}

function matchBoundSkills(
  liveSkills: SkillRecord[],
  serverName: string,
  matchedSkillNames: Set<string>
) {
  const boundSkills: SkillRecord[] = [];

  for (const sk of liveSkills) {
    if (skillBindsServer(sk, serverName)) {
      boundSkills.push(sk);
      matchedSkillNames.add(sk.name);
    }
  }

  return boundSkills;
}

function matchPairedEvents(
  eventSources: PluginIntegrationEventSource[],
  serverName: string,
  pluginPrefix: string
) {
  const rowSuffix = serverName.startsWith(pluginPrefix)
    ? serverName.slice(pluginPrefix.length)
    : '';

  const pairedEvents: PluginIntegrationEventSource[] = [];

  for (const src of eventSources) {
    if (eventMatchesServer(src, serverName, rowSuffix)) {
      pairedEvents.push(src);
    }
  }

  return pairedEvents;
}

function canRestartMCP(
  liveAvailable: boolean,
  liveConfig: MCPServerConfig | null,
  status: MCPServerStatus | null
) {
  if (!liveAvailable) {
    return false;
  }

  if (liveConfig?.enabled === true || status?.enabled === true) {
    return true;
  }

  return liveConfig === null && status !== null && status.enabled !== false;
}

function buildMCPRow(
  item: DeclaredMCPItem,
  pluginPrefix: string,
  liveConfig: MCPServerConfig | null,
  status: MCPServerStatus | null,
  liveSkills: SkillRecord[],
  eventSources: PluginIntegrationEventSource[],
  liveAvailable: boolean,
  matchedSkillNames: Set<string>
) {
  const loadMode = item.cfg.load_mode || liveConfig?.load_mode || status?.load_mode || 'default';
  const resolved = resolveMCPStatus(liveAvailable, liveConfig, status, loadMode);
  const boundSkills = matchBoundSkills(liveSkills, item.name, matchedSkillNames);
  const pairedEvents = matchPairedEvents(eventSources, item.name, pluginPrefix);

  return {
    name: item.name,
    isPrimary: item.isPrimary,
    url: item.cfg.url,
    transport: item.cfg.transport || 'streamable-http',
    exposure: item.cfg.exposure || 'personal_devices',
    loadMode,
    approvalPolicy: item.cfg.approval_policy || 'default',
    requirePersonal: item.cfg.require_personal,
    tags: item.cfg.tags || [],
    repos: item.cfg.repos || [],
    requireApprovalTools: item.cfg.require_approval_tools || [],
    status,
    liveConfig,
    statusBadge: resolved.statusBadge,
    statusDetail: resolved.statusDetail,
    oauthBadge: resolveOAuthBadge(liveConfig, status),
    canRestart: canRestartMCP(liveAvailable, liveConfig, status),
    skills: boundSkills,
    events: pairedEvents,
  } satisfies PluginIntegrationMCPRow;
}

function collectUnboundPluginSkills(
  liveSkills: SkillRecord[],
  pluginLower: string,
  matchedSkillNames: Set<string>
) {
  const unboundSkills: SkillRecord[] = [];
  const allPluginSkillNames = new Set<string>(matchedSkillNames);

  for (const sk of liveSkills) {
    if ((sk.plugin_name || '').trim().toLowerCase() !== pluginLower) {
      continue;
    }

    allPluginSkillNames.add(sk.name);

    if (!matchedSkillNames.has(sk.name)) {
      unboundSkills.push(sk);
    }
  }

  return { unboundSkills, liveSkillCount: allPluginSkillNames.size };
}

export function buildPluginIntegrationsModel(
  manifest: PluginManifest,
  liveServers: MCPServerConfig[],
  liveStatuses: MCPServerStatus[],
  liveSkills: SkillRecord[],
  liveAvailable: boolean
) {
  const declaredMCPs = collectDeclaredMCPs(manifest);
  const eventSources = collectEventSources(manifest);
  const pluginLower = manifest.name.trim().toLowerCase();
  const pluginPrefix = `${pluginLower}-`;
  const serverLookup = indexLiveServers(liveServers);
  const statusLookup = indexLiveStatuses(liveStatuses);
  const matchedSkillNames = new Set<string>();
  const mcpRows: PluginIntegrationMCPRow[] = [];

  for (const item of declaredMCPs) {
    mcpRows.push(
      buildMCPRow(
        item,
        pluginPrefix,
        serverLookup.get(item.name) || null,
        statusLookup.get(item.name) || null,
        liveSkills,
        eventSources,
        liveAvailable,
        matchedSkillNames
      )
    );
  }

  const { unboundSkills, liveSkillCount } = collectUnboundPluginSkills(
    liveSkills,
    pluginLower,
    matchedSkillNames
  );

  const manifestSkillPaths = manifest.skills || [];
  const totalSkillCount = liveSkillCount > 0 ? liveSkillCount : manifestSkillPaths.length;

  return {
    mcpRows,
    unboundSkills,
    manifestSkillPaths,
    eventSources,
    totalSkillCount,
    hasAnyIntegrations:
      mcpRows.length > 0 ||
      unboundSkills.length > 0 ||
      manifestSkillPaths.length > 0 ||
      eventSources.length > 0,
  } satisfies PluginIntegrationsModel;
}
