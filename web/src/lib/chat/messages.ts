import {
  getArrayProp,
  getObjectProp,
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  safeParseJsonObject,
} from '../decode';
import type { ApprovalRecord, ChatMessage, UntrustedEventRef } from '../types';

export const ASSISTANT_BUBBLE_TONE_CLS =
  'self-stretch w-full max-w-full pt-1 pb-[6px] px-0 rounded-none border-0 bg-transparent text-text leading-[1.6] shadow-none max-[768px]:[&_.chat-md]:text-[14.5px] max-[768px]:[&_.chat-md]:leading-[1.6] [&[data-topic-tone]]:pt-2 [&[data-topic-tone]]:pr-3 [&[data-topic-tone]]:pb-[9px] [&[data-topic-tone]]:pl-[13px] [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:rounded-[3px_10px_10px_3px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_6%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_9%,var(--surface))] max-[768px]:[&[data-topic-tone]]:py-2 max-[768px]:[&[data-topic-tone]]:pr-[10px] max-[768px]:[&[data-topic-tone]]:pl-[11px]';

export const TOPIC_PILL_BASE_CLS =
  'inline-flex items-center gap-[5px] max-w-[min(240px,100%)] max-[768px]:max-w-[min(180px,100%)] min-w-0 overflow-hidden px-[9px] py-[2px] rounded-full border border-border-subtle bg-surface-alt text-text text-[11px] transition-[border-color,background-color] duration-140 [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_13%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_15%,var(--surface-alt))] [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_38%,var(--border-subtle))] dark:[&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_42%,var(--border-subtle))] [&[data-topic-tone]]:text-topic-text';

export const MODEL_CHIP_CLS =
  'font-mono text-[11.5px] font-semibold text-text-muted px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border';

const SILENT_ACTIVITY_META = new Map<string, { label: string; hint: string }>([
  ['event_context', { label: 'Event update', hint: 'Context only' }],
  ['event_resolution', { label: 'Auto-resolved', hint: '' }],
  ['ops_resolution', { label: 'Auto-resolved', hint: '' }],
  ['slack_resolution', { label: 'Slack update', hint: '' }],
  ['fastpath', { label: 'Direct action', hint: '' }],
]);

const GRANT_SCOPE_TOASTS = new Map<string, string>([
  ['ttl_15m', 'Full authorization granted for 15 minutes — resuming'],
  ['ttl_30m', 'Full authorization granted for 30 minutes — resuming'],
  ['ttl_2h', 'Full authorization granted for 2 hours — resuming'],
  ['topic', 'Full authorization granted for this topic — resuming'],
  ['session', 'Full authorization granted for session — resuming'],
]);

const HOST_APPROVAL_RISKS = new Set([
  'host_exec',
  'host_acl_grant',
  'host_write',
  'lighthouse_spawn',
]);

export function isSilentActivitySource(source?: string | null) {
  return SILENT_ACTIVITY_META.has((source ?? '').trim().toLowerCase());
}

export function silentActivityMeta(source?: string | null) {
  return (
    SILENT_ACTIVITY_META.get((source ?? '').trim().toLowerCase()) ?? { label: 'Activity', hint: '' }
  );
}

export function cleanUntrustedEventDisplay(
  content: string,
  opts?: { stripMatchedHeading?: boolean }
) {
  const base = opts?.stripMatchedHeading
    ? content.replace(/^\*\*Matched Event Update\*\*\s*\n?/i, '')
    : content;

  return base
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
  return isString(val) ? val : isNumber(val) || isBoolean(val) ? String(val) : fallback;
}

function formatHostExecCommand(parsed: JsonObject, meta: JsonObject | null) {
  const preview = readTextValue(meta?.command_preview);

  if (preview) {
    return preview;
  }

  const argv = getArrayProp(parsed, 'argv');

  return argv.length > 0
    ? argv.map((item) => readTextValue(item)).join(' ')
    : readTextValue(parsed.command);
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
  const parsed = safeParseJsonObject((argsJSON ?? '{}').trim() || '{}');

  if (!parsed) {
    return null;
  }

  const meta = getObjectProp(parsed, '_host_exec_meta');

  return {
    cmd: formatHostExecCommand(parsed, meta),
    loc: formatHostExecLocation(parsed, meta),
    writable: isBoolean(meta?.writable) ? meta.writable : Boolean(parsed.writable),
    network: isBoolean(meta?.network) ? meta.network : Boolean(parsed.network),
    tier: readTextValue(meta?.tier) || 'tier1',
    purpose: (
      readTextValue(meta?.purpose) ||
      readTextValue(parsed.purpose) ||
      readTextValue(parsed.reason)
    ).trim(),
    jevLabel: (readTextValue(meta?.jev_label) || readTextValue(meta?.jev_verdict)).trim(),
  } satisfies HostExecApprovalDetails;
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

    if (name && name !== 'tools.parallel' && name !== 'tools.sleep' && !seen.has(name)) {
      seen.add(name);
      out.push(name);
    }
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

  lines.push(`[${workdir && workdir !== '.' ? `${lang}, workdir=${workdir}` : lang}]`);

  const preview = code.length > 1200 ? `${code.slice(0, 1200)}\n... [truncated]` : code;

  if (preview.trim()) {
    lines.push('', preview);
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

  return name === 'host_exec' ? formatHostExecArgs(argsJSON) : null;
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

  const formatted = isJsonObject(parsed)
    ? formatKnownToolApprovalArgs(name, parsed, argsJSON)
    : null;

  return formatted ?? `${name}(${JSON.stringify(parsed, null, 2)})`;
}

export function formatMessageTime(isoStr?: string | null, nowMs = Date.now()) {
  const ts = isoStr ? Date.parse(isoStr) : Number.NaN;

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

  return `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })}, ${timePart}`;
}

/** Abbreviate a token count for compact display: 950, 12.3k, 1.2M. */
export function formatTokenCount(n: number) {
  const v = Math.max(0, Math.round(n || 0));

  if (v < 1000) {
    return String(v);
  }

  const [div, unit] = v < 999_500 ? [1000, 'k'] : [1_000_000, 'M'];
  const scaled = v / div;

  return `${scaled >= 100 ? scaled.toFixed(0) : scaled.toFixed(1).replace(/\.0$/, '')}${unit}`;
}

/** Format a USD cost with just enough precision to stay meaningful. */
export function formatCostUsd(cost: number) {
  return cost >= 1
    ? `$${cost.toFixed(2)}`
    : cost >= 0.01
      ? `$${cost.toFixed(3)}`
      : `$${cost.toFixed(4)}`;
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

  if (promptTokens > 0) {
    parts.push(
      `${formatTokenCount(promptTokens)}/${formatTokenCount(m.completion_tokens ?? 0)} tok`
    );
    const pct = Math.round(((m.cached_tokens ?? 0) / promptTokens) * 100);

    if (pct > 0) {
      parts.push(`${pct}% cached`);
    }
  }

  if ((m.cost_usd ?? 0) > 0) {
    parts.push(formatCostUsd(m.cost_usd ?? 0));
  }

  return parts.join(' · ');
}

/** Full-precision usage detail for the footer tooltip. */
export function formatMessageUsageTitle(m: ChatMessage) {
  const promptTokens = m.prompt_tokens ?? 0;
  const costUsd = m.cost_usd ?? 0;

  if (promptTokens <= 0 && costUsd <= 0) {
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

  if (costUsd > 0) {
    lines.push(`$${costUsd.toFixed(6)}`);
  }

  return lines.join('\n');
}

export function formatUntrustedEventsSummary(refs?: readonly UntrustedEventRef[] | null) {
  if (!refs || refs.length === 0) {
    return '';
  }

  return refs
    .flatMap((ref) =>
      ref.source && ref.type
        ? [
            ref.actor
              ? `${ref.source} · ${ref.type} (actor: ${ref.actor})`
              : `${ref.source} · ${ref.type}`,
          ]
        : []
    )
    .join(', ');
}

export function isHostOrWebOnlyApproval(apr?: ApprovalRecord | null) {
  if (!apr) {
    return false;
  }

  return (
    Boolean(apr.web_only) ||
    Boolean(apr.risk_level && HOST_APPROVAL_RISKS.has(apr.risk_level)) ||
    apr.tool_name === 'host_exec' ||
    apr.tool_name === 'host_request_path_access'
  );
}

function formatDenyDecisionToast(apr: ApprovalRecord) {
  if (apr.tool_name === 'frontier_escalation') {
    return 'Using default chat model';
  }

  return apr.tool_name === 'mcp_elicitation' || apr.risk_level === 'hitl_policy'
    ? 'Declined'
    : 'Denied';
}

export function approvalDecisionToast(
  apr: ApprovalRecord,
  decision: 'approve' | 'deny',
  scope = '',
  trustEvent = false,
  trustEventScope = ''
) {
  if (decision !== 'approve') {
    return formatDenyDecisionToast(apr);
  }

  if (trustEvent) {
    return trustEventScope === 'category'
      ? 'Approved and trusted event type — resuming'
      : 'Approved and trusted event — resuming';
  }

  if (apr.tool_name === 'frontier_escalation') {
    return scope === 'topic' ? 'Frontier unlocked for this topic' : 'Running Frontier once';
  }

  if (apr.tool_name === 'mcp_elicitation' || apr.risk_level === 'hitl_policy') {
    return apr.risk_level === 'hitl_policy'
      ? 'Policy confirmed — resuming'
      : 'Confirmed — resuming';
  }

  return GRANT_SCOPE_TOASTS.get(scope) ?? 'Approved — resuming';
}
