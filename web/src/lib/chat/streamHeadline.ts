import { isNumber } from '../decode';
import { formatElapsedSince } from '../format';
import type {
  ActiveRunState,
  ActiveToolCall,
  StreamEntry,
  StreamStatusClassification,
} from './streamTypes';
import { DEFAULT_MAX_ROUNDS } from './topics';

const STATUS_CLASSIFICATIONS = new Map<string, StreamStatusClassification>([
  [
    'live',
    {
      dotClass: 'chat-status-dot chat-status-dot-live',
      title: 'Connected (live)',
      ariaLabel: 'Stream live',
      bannerText: '',
      bannerVariant: '',
    },
  ],
  [
    'reconnecting',
    {
      dotClass: 'chat-status-dot chat-status-dot-reconnecting',
      title: 'Reconnecting…',
      ariaLabel: 'Stream reconnecting',
      bannerText: 'Reconnecting…',
      bannerVariant: 'warn',
    },
  ],
  [
    'offline',
    {
      dotClass: 'chat-status-dot chat-status-dot-offline',
      title: 'Offline',
      ariaLabel: 'Stream offline',
      bannerText: 'Offline',
      bannerVariant: 'danger',
    },
  ],
]);

/**
 * Strip provider prefix from a model slug (e.g. "anthropic/claude-haiku-5.5" -> "claude-haiku-5.5").
 */
export function shortModelName(slug: string | null | undefined) {
  const s = (slug || '').trim();
  const idx = s.indexOf('/');

  return idx >= 0 ? s.slice(idx + 1) : s;
}

/**
 * Classify SSE stream status into compact indicator dot and optional status-bar banner props.
 */
export function classifyStreamStatusDot(statusText: string | null | undefined) {
  const s = (statusText || 'connecting').trim().toLowerCase();

  return (
    STATUS_CLASSIFICATIONS.get(s) ?? {
      dotClass: 'chat-status-dot chat-status-dot-connecting',
      title: `Stream status: ${s}`,
      ariaLabel: `Stream status: ${s}`,
      bannerText: '',
      bannerVariant: '',
    }
  );
}

function plural(count: number, unit: string) {
  return `${count} ${unit}${count === 1 ? '' : 's'}`;
}

function formatToolsSummaryText(run: ActiveRunState) {
  const steps = Array.isArray(run.steps) ? run.steps : [];
  const stepInner = steps.filter((s) => s.inner).length;
  const stepTop = steps.length - stepInner;
  const topCount = isNumber(run.tool_calls) ? Math.max(run.tool_calls, stepTop) : stepTop;

  const innerCount = isNumber(run.inner_tool_calls)
    ? Math.max(run.inner_tool_calls, stepInner)
    : stepInner;

  if (innerCount > 0) {
    const innerText = plural(innerCount, 'inner call');

    return topCount > 0 ? `${plural(topCount, 'tool')} · ${innerText}` : innerText;
  }

  return topCount > 0 ? `${plural(topCount, 'tool')} used` : '';
}

function formatActiveToolsHeadline(
  activeTools: readonly ActiveToolCall[],
  startedAt: string | undefined,
  nowMs: number
) {
  if (activeTools.length === 1) {
    const t = activeTools[0];
    const argPart = t.summary ? `(${t.summary})` : '';
    const elapsed = formatElapsedSince(t.started_at || startedAt, nowMs);

    return `Calling ${t.name || 'tool'}${argPart}${elapsed ? ` · ${elapsed}` : ''}`;
  }

  const names = activeTools
    .slice(0, 2)
    .flatMap((t) => (t.name ? [t.name] : []))
    .join(', ');

  const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : '';

  const earliest =
    activeTools.flatMap((t) => (t.started_at ? [t.started_at] : [])).sort()[0] || startedAt;

  const elapsed = formatElapsedSince(earliest, nowMs);

  return `Running ${activeTools.length} tools${names ? `: ${names}${extra}` : ''}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatThinkingElapsed(startedAt: string | undefined, nowMs: number) {
  const ts = startedAt ? Date.parse(startedAt) : Number.NaN;

  return Number.isFinite(ts) && nowMs - ts >= 2000 ? formatElapsedSince(startedAt, nowMs) : '';
}

function formatModelPhaseHeadline(run: ActiveRunState, nowMs: number) {
  const toolsSummary = formatToolsSummaryText(run);
  const modelLabel = run.model ? shortModelName(run.model) : '';
  const gt = run.grant_turn ? ` · topic ${run.grant_turn}/${run.grant_max_turns || 5}` : '';

  if (run.phase === 'streaming' || run.has_text) {
    return `Writing (${modelLabel || 'assistant'}${gt})${toolsSummary ? ` · ${toolsSummary}` : ''}`;
  }

  if (!run.model || run.phase === 'routing') {
    return 'Routing…';
  }

  const parts = [`Thinking (${modelLabel}${gt})`];

  if ((run.round || 0) > 1) {
    parts.push(`round ${run.round}/${run.max_rounds || DEFAULT_MAX_ROUNDS}`);
  }

  if (toolsSummary) {
    parts.push(toolsSummary);
  }

  const elapsed = formatThinkingElapsed(run.started_at, nowMs);

  if (elapsed) {
    parts.push(elapsed);
  }

  return parts.join(' · ');
}

function formatRunBaseHeadline(run: ActiveRunState, nowMs: number) {
  const activeTools = Array.isArray(run.active_tools) ? run.active_tools : [];

  if (run.phase === 'approval') {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    return `Waiting for approval (${run.tool_name || 'action'})${elapsed ? ` · ${elapsed}` : ''}…`;
  }

  if (activeTools.length > 0) {
    return formatActiveToolsHeadline(activeTools, run.started_at, nowMs);
  }

  if (run.tool_name) {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    return `Calling ${run.tool_name}${elapsed ? ` · ${elapsed}` : ''}`;
  }

  return formatModelPhaseHeadline(run, nowMs);
}

/**
 * Format a single-line status headline for an active assistant run.
 */
export function formatActivityHeadline(
  run: ActiveRunState | null | undefined,
  queuedCount: number = 0,
  nowMs: number = Date.now()
) {
  if (!run) {
    return '';
  }

  if (run.stopping) {
    return 'Stopping…';
  }

  const base = formatRunBaseHeadline(run, nowMs);

  return queuedCount > 0 ? `${base} · ${queuedCount} queued` : base;
}

const TRIGGER_SOURCE_LABELS = new Map<string, string>([
  ['triage_escalate', 'Triggered by Triage'],
  ['event_digest', 'Triggered by Triage'],
  ['briefing_synthesize', 'Triggered by Triage'],
  ['briefing_recheck', 'Triggered by Triage'],
  ['user_investigate_briefing', 'Briefing investigation'],
  ['event', 'Triggered by Event'],
  ['event_batch', 'Triggered by Event'],
  ['agent_watch', 'Triggered by Agent Watch'],
  ['agent_handoff', 'Triggered by Agent Handoff'],
  ['conversation_delegation', 'Triggered by Delegation'],
  ['timer', 'Triggered by Schedule'],
  ['discovery', 'Triggered by Discovery'],
  ['goal', 'Triggered by Goal'],
]);

/**
 * Format trigger attribution for non-interactive active stream bubbles.
 */
export function formatStreamTriggerInfo(run: ActiveRunState | null | undefined) {
  const src = (run?.trigger_source || run?.source || '').trim().toLowerCase();

  if (!src || src === 'chat' || src === 'approval') {
    return null;
  }

  return {
    label: TRIGGER_SOURCE_LABELS.get(src) ?? `Triggered by ${src.replaceAll('_', ' ')}`,
    preview: (run?.trigger_preview || '').trim(),
  };
}

/**
 * Return true while a run is still in the brief pure-routing phase before reveal.
 */
export function isPureRoutingRun(
  entry: Pick<StreamEntry, 'run' | 'reasoning' | 'routingRevealed'>
) {
  const r = entry.run;

  return (
    (!r.model || r.phase === 'routing') &&
    !r.has_text &&
    !(Array.isArray(r.active_tools) && r.active_tools.length > 0) &&
    !(Array.isArray(r.steps) && r.steps.length > 0) &&
    !entry.reasoning.trim() &&
    !r.stopping &&
    !entry.routingRevealed
  );
}
