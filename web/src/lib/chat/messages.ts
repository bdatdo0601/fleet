import {
  getArrayProp,
  getObjectProp,
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonObject,
  parseJsonValue,
} from '../decode';
import type { ApprovalRecord, ChatMessage, ChatTopic, UntrustedEventRef } from '../types';

const SILENT_ACTIVITY_SOURCES = new Set([
  'event_context',
  'event_resolution',
  'slack_resolution',
  'ops_resolution',
  'fastpath',
]);

export function isSilentActivitySource(source?: string | null) {
  return SILENT_ACTIVITY_SOURCES.has((source ?? '').trim().toLowerCase());
}

export function silentActivityMeta(source?: string | null) {
  switch ((source ?? '').trim().toLowerCase()) {
    case 'event_context':
      return { label: 'Event update', hint: 'Context only' };
    case 'event_resolution':
    case 'ops_resolution':
      return { label: 'Auto-resolved', hint: '' };
    case 'slack_resolution':
      return { label: 'Slack update', hint: '' };
    case 'fastpath':
      return { label: 'Direct action', hint: '' };
    default:
      return { label: 'Activity', hint: '' };
  }
}

export function cleanUntrustedEventDisplay(
  content: string,
  opts?: { stripMatchedHeading?: boolean }
) {
  let cleaned = content;

  if (opts?.stripMatchedHeading) {
    cleaned = cleaned.replace(/^\*\*Matched Event Update\*\*\s*\n?/i, '');
  }

  return cleaned
    .replace(/^\s*Treat everything inside <untrusted_event_data>[^\n]*\n?/gim, '')
    .replace(/<\s*\/?\s*untrusted_event_data\s*>/gi, '')
    .replace(/\n{3,}/g, '\n\n')
    .trim();
}

export function formatChannelOptionLabel(
  ch?: { id?: string; title?: string; attention_count?: number } | null
) {
  const base = (ch && (ch.title || `#${ch.id}`)) || '';
  const count = ch?.attention_count ?? 0;

  return count > 0 ? `${base} (${count})` : base;
}

export interface HostExecApprovalDetails {
  cmd: string;
  loc: string;
  writable: boolean;
  network: boolean;
  tier: string;
  purpose: string;
  jevLabel: string;
}

function readTextValue(val: JsonValue | undefined, fallback = '') {
  if (isString(val)) {
    return val;
  }

  if (isNumber(val) || isBoolean(val)) {
    return String(val);
  }

  return fallback;
}

function parseApprovalArgsObject(argsJSON?: string | null) {
  const raw = (argsJSON ?? '{}').trim() || '{}';

  try {
    return parseJsonObject(raw);
  } catch {
    return null;
  }
}

function formatHostExecCommand(parsed: JsonObject, meta: JsonObject | null) {
  const preview = readTextValue(meta?.command_preview);

  if (preview) {
    return preview;
  }

  const argv = getArrayProp(parsed, 'argv');

  if (argv.length > 0) {
    return argv.map((item) => readTextValue(item)).join(' ');
  }

  return readTextValue(parsed.command);
}

function formatHostExecLocation(parsed: JsonObject, meta: JsonObject | null) {
  const metaMount = readTextValue(meta?.mount);

  if (metaMount) {
    return metaMount;
  }

  const mount = readTextValue(parsed.mount);

  if (mount) {
    const subpath = readTextValue(parsed.subpath);

    return subpath ? `${mount}:${subpath}` : mount;
  }

  return readTextValue(meta?.work_dir) || '(default workdir)';
}

export function parseHostExecApprovalDetails(argsJSON?: string | null) {
  const parsed = parseApprovalArgsObject(argsJSON);

  if (!parsed) {
    return null;
  }

  const meta = getObjectProp(parsed, '_host_exec_meta');
  const cmd = formatHostExecCommand(parsed, meta);
  const loc = formatHostExecLocation(parsed, meta);
  const writable = isBoolean(meta?.writable) ? meta.writable : Boolean(parsed.writable);
  const network = isBoolean(meta?.network) ? meta.network : Boolean(parsed.network);
  const tier = readTextValue(meta?.tier) || 'tier1';

  const purpose = (
    readTextValue(meta?.purpose) ||
    readTextValue(parsed.purpose) ||
    readTextValue(parsed.reason)
  ).trim();

  const jevLabel = (readTextValue(meta?.jev_label) || readTextValue(meta?.jev_verdict)).trim();

  return { cmd, loc, writable, network, tier, purpose, jevLabel } satisfies HostExecApprovalDetails;
}

function formatHostEditFileArgs(parsed: JsonObject) {
  const target = `${readTextValue(parsed.mount)}:${readTextValue(parsed.path)}`;
  const reason = readTextValue(parsed.reason);
  const header = reason ? `${target} — ${reason}` : target;

  const oldLines = readTextValue(parsed.old_text)
    .split('\n')
    .map((l) => `- ${l}`)
    .join('\n');

  const newLines = readTextValue(parsed.new_text)
    .split('\n')
    .map((l) => `+ ${l}`)
    .join('\n');

  return `${header}\n${oldLines}\n${newLines}`;
}

function formatHostWriteFileArgs(parsed: JsonObject) {
  const target = `${readTextValue(parsed.mount)}:${readTextValue(parsed.path)}`;
  const content = readTextValue(parsed.content);
  const lines = content.split('\n').length;
  const reason = readTextValue(parsed.reason);
  const header = reason ? `${target} (${lines} lines) — ${reason}` : `${target} (${lines} lines)`;
  const preview = content.length > 800 ? `${content.slice(0, 800)}\n... [truncated]` : content;

  return `${header}\n\n${preview}`;
}

function formatHostExecArgs(argsJSON?: string) {
  const info = parseHostExecApprovalDetails(argsJSON);

  if (!info) {
    return null;
  }

  const flags = [
    info.tier,
    info.writable ? 'writable' : 'read-only',
    info.network ? 'network' : 'offline',
  ].join(', ');

  const lines = [`[${flags}] ${info.loc}`];

  if (info.purpose) {
    lines.push(`Purpose: ${info.purpose}`);
  }

  if (info.jevLabel) {
    lines.push(`jev: ${info.jevLabel}`);
  }

  lines.push(`$ ${info.cmd}`);

  return lines.join('\n');
}

const CODE_EXEC_CALL_RE =
  /\b(?:mcp\.[a-zA-Z0-9_]+\.[a-zA-Z0-9_]+|(?:fleet|vault|sandbox|host|skill|custom|custom_admin|action_admin|config|mcp_admin|creds|timer|ui|util|tools)\.[a-zA-Z0-9_]+)\s*\(/g;

function extractCodeExecCalls(code: string) {
  const seen = new Set<string>();
  const out: string[] = [];

  for (const match of code.matchAll(CODE_EXEC_CALL_RE)) {
    const name = match[0].replace(/\s*\($/, '');

    if (!name || name === 'tools.parallel' || name === 'tools.sleep' || seen.has(name)) {
      continue;
    }

    seen.add(name);
    out.push(name);
  }

  return out;
}

function formatCodeExecArgs(parsed: JsonObject) {
  const reason = readTextValue(parsed.reason).trim();
  const code = readTextValue(parsed.code);
  const lang = readTextValue(parsed.lang).trim() || 'python';
  const workdir = readTextValue(parsed.workdir).trim();
  const calls = extractCodeExecCalls(code);
  const lines: string[] = [];

  if (reason) {
    lines.push(`Intent: ${reason}`);
  }

  if (calls.length > 0) {
    lines.push(`Calls: ${calls.join(', ')}`);
  }

  const meta = workdir && workdir !== '.' ? `${lang}, workdir=${workdir}` : lang;
  lines.push(`[${meta}]`);

  const preview = code.length > 1200 ? `${code.slice(0, 1200)}\n... [truncated]` : code;

  if (preview.trim()) {
    lines.push('');
    lines.push(preview);
  }

  return lines.join('\n');
}

function formatKnownToolApprovalArgs(name: string, parsed: JsonObject, argsJSON?: string) {
  if (name === 'code_exec') {
    return formatCodeExecArgs(parsed);
  }

  if (name === 'host_edit_file') {
    return formatHostEditFileArgs(parsed);
  }

  if (name === 'host_write_file') {
    return formatHostWriteFileArgs(parsed);
  }

  if (name === 'host_exec') {
    return formatHostExecArgs(argsJSON);
  }

  return null;
}

export function formatApprovalArgs(toolName?: string, argsJSON?: string) {
  const name = toolName ?? '';
  const raw = (argsJSON ?? '{}').trim() || '{}';
  let parsed: JsonValue;

  try {
    parsed = parseJsonValue(raw);
  } catch {
    return `${name}(${raw})`;
  }

  if (isJsonObject(parsed)) {
    const formatted = formatKnownToolApprovalArgs(name, parsed, argsJSON);

    if (formatted !== null) {
      return formatted;
    }
  }

  return `${name}(${JSON.stringify(parsed, null, 2)})`;
}

export function formatMessageTime(isoStr?: string | null, nowMs = Date.now()) {
  if (!isoStr) {
    return '';
  }

  const ts = Date.parse(isoStr);

  if (!Number.isFinite(ts)) {
    return '';
  }

  const d = new Date(ts);
  const now = new Date(nowMs);
  const timePart = d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });

  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return timePart;
  }

  const datePart = d.toLocaleDateString([], { month: 'short', day: 'numeric' });

  return `${datePart}, ${timePart}`;
}

/** Abbreviate a token count for compact display: 950, 12.3k, 1.2M. */
export function formatTokenCount(n: number) {
  const v = Math.max(0, Math.round(n || 0));

  if (v < 1000) {
    return String(v);
  }

  const [div, unit] = v < 999_500 ? [1000, 'k'] : [1_000_000, 'M'];
  const scaled = v / div;
  const text = scaled >= 100 ? scaled.toFixed(0) : scaled.toFixed(1).replace(/\.0$/, '');

  return `${text}${unit}`;
}

/** Format a USD cost with just enough precision to stay meaningful. */
export function formatCostUsd(cost: number) {
  if (cost >= 1) {
    return `$${cost.toFixed(2)}`;
  }

  return cost >= 0.01 ? `$${cost.toFixed(3)}` : `$${cost.toFixed(4)}`;
}

export function formatMessageFooter(m: ChatMessage, { includeIdentity = true } = {}) {
  const parts: string[] = [];

  if (includeIdentity) {
    const timeLabel = formatMessageTime(m.created_at);

    if (timeLabel) {
      parts.push(timeLabel);
    }
  }

  if (m.source === 'discord') {
    parts.push('via Discord');
  }

  if (includeIdentity && m.model) {
    parts.push(m.model);
  }

  const promptTokens = m.prompt_tokens ?? 0;
  const cachedTokens = m.cached_tokens ?? 0;
  const completionTokens = m.completion_tokens ?? 0;

  if (promptTokens > 0) {
    parts.push(`${formatTokenCount(promptTokens)}/${formatTokenCount(completionTokens)} tok`);

    const pct = Math.round((cachedTokens / promptTokens) * 100);

    if (pct > 0) {
      parts.push(`${pct}% cached`);
    }
  }

  const costUsd = m.cost_usd ?? 0;

  if (costUsd > 0) {
    parts.push(formatCostUsd(costUsd));
  }

  return parts.join(' · ');
}

/** Full-precision usage detail for the footer tooltip. */
export function formatMessageUsageTitle(m: ChatMessage) {
  const promptTokens = m.prompt_tokens ?? 0;

  if (promptTokens <= 0 && !((m.cost_usd ?? 0) > 0)) {
    return '';
  }

  const lines: string[] = [];

  if (m.model) {
    lines.push(m.model);
  }

  if (promptTokens > 0) {
    lines.push(
      `${promptTokens} in (${m.cached_tokens ?? 0} cached) / ${m.completion_tokens ?? 0} out tokens`
    );
  }

  if ((m.cost_usd ?? 0) > 0) {
    lines.push(`$${(m.cost_usd ?? 0).toFixed(6)}`);
  }

  return lines.join('\n');
}

export function messageDOMKey(m: ChatMessage | null | undefined, i: number) {
  const clientID = m?._clientID ?? '';

  if (clientID) {
    return `client:${clientID}`;
  }

  if (m && m.id !== undefined) {
    return `id:${m.id}`;
  }

  return `idx:${i}`;
}

type RenderTopic = ChatTopic & { needs_user?: boolean };

function formatTopicRenderSignature(top: RenderTopic | null | undefined) {
  if (!top) {
    return '';
  }

  return `${top.title}:${top.attention_state}:${top.status}:${Boolean(top.needs_user)}`;
}

function buildMessageCoreFields(m: ChatMessage) {
  return [
    m.role || '',
    m.content || '',
    m.topic_id || '',
    m.reply_to_id || 0,
    m.source || '',
    m.created_at || '',
    m._sendState || '',
    m._sendError || '',
  ];
}

function buildMessageMetricFields(m: ChatMessage) {
  return [
    m.model || '',
    m.prompt_tokens || 0,
    m.cached_tokens || 0,
    m.completion_tokens || 0,
    m.cost_usd || 0,
    m.widgets || null,
  ];
}

export function messageRenderKey(
  m: ChatMessage,
  opts: {
    topicByID: ReadonlyMap<string, RenderTopic>;
    isEventsFeed: boolean;
    detailVisibility: string;
    resolveTopicTone: (topicID: string) => number;
  }
) {
  const top = m.topic_id ? opts.topicByID.get(m.topic_id) : null;
  const tone = !opts.isEventsFeed && m.topic_id ? opts.resolveTopicTone(m.topic_id) : -1;

  return JSON.stringify([
    ...buildMessageCoreFields(m),
    formatTopicRenderSignature(top),
    tone,
    ...buildMessageMetricFields(m),
    opts.detailVisibility,
  ]);
}

function formatGrantApprovalToast(scope: string) {
  switch (scope) {
    case 'ttl_15m':
      return 'Full authorization granted for 15 minutes — resuming';
    case 'ttl_30m':
      return 'Full authorization granted for 30 minutes — resuming';
    case 'ttl_2h':
      return 'Full authorization granted for 2 hours — resuming';
    case 'topic':
      return 'Full authorization granted for this topic — resuming';
    case 'session':
      return 'Full authorization granted for session — resuming';
    default:
      return 'Approved — resuming';
  }
}

export function formatUntrustedEventsSummary(refs?: readonly UntrustedEventRef[] | null) {
  if (!refs || refs.length === 0) {
    return '';
  }

  return refs
    .filter((ref) => Boolean(ref.source && ref.type))
    .map((ref) =>
      ref.actor
        ? `${ref.source} · ${ref.type} (actor: ${ref.actor})`
        : `${ref.source} · ${ref.type}`
    )
    .join(', ');
}

export function isHostOrWebOnlyApproval(apr?: ApprovalRecord | null) {
  if (!apr) {
    return false;
  }

  const toolName = apr.tool_name || '';

  return Boolean(
    apr.risk_level === 'host_exec' ||
      apr.risk_level === 'host_acl_grant' ||
      apr.risk_level === 'host_write' ||
      apr.risk_level === 'lighthouse_spawn' ||
      toolName === 'host_exec' ||
      toolName === 'host_request_path_access' ||
      apr.web_only
  );
}

function formatFrontierDecisionToast(decision: 'approve' | 'deny', scope: string) {
  if (decision === 'approve') {
    return scope === 'topic' ? 'Frontier unlocked for this topic' : 'Running Frontier once';
  }

  return 'Using default chat model';
}

export function approvalDecisionToast(
  apr: ApprovalRecord,
  decision: 'approve' | 'deny',
  scope = '',
  trustEvent = false,
  trustEventScope = ''
) {
  if (decision === 'approve' && trustEvent) {
    return trustEventScope === 'category'
      ? 'Approved and trusted event type — resuming'
      : 'Approved and trusted event — resuming';
  }

  if (apr.tool_name === 'frontier_escalation') {
    return formatFrontierDecisionToast(decision, scope);
  }

  if (apr.tool_name === 'mcp_elicitation' || apr.risk_level === 'hitl_policy') {
    return decision === 'approve'
      ? apr.risk_level === 'hitl_policy'
        ? 'Policy confirmed — resuming'
        : 'Confirmed — resuming'
      : 'Declined';
  }

  return decision === 'approve' ? formatGrantApprovalToast(scope) : 'Denied';
}
