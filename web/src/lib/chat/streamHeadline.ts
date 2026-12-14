import { isNumber } from '../decode';
import { formatElapsedSince } from './format';
import type {
  ActiveRunState,
  ActiveToolCall,
  StreamEntry,
  StreamStatusClassification,
} from './streamTypes';
import { DEFAULT_MAX_ROUNDS } from './topicsTone';

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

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

  if (s === 'live') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-live',
      title: 'Connected (live)',
      ariaLabel: 'Stream live',
      bannerText: '',
      bannerVariant: '',
    } satisfies StreamStatusClassification;
  }

  if (s === 'reconnecting') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-reconnecting',
      title: 'Reconnecting…',
      ariaLabel: 'Stream reconnecting',
      bannerText: 'Reconnecting…',
      bannerVariant: 'warn',
    } satisfies StreamStatusClassification;
  }

  if (s === 'offline') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-offline',
      title: 'Offline',
      ariaLabel: 'Stream offline',
      bannerText: 'Offline',
      bannerVariant: 'danger',
    } satisfies StreamStatusClassification;
  }

  return {
    dotClass: 'chat-status-dot chat-status-dot-connecting',
    title: `Stream status: ${s}`,
    ariaLabel: `Stream status: ${s}`,
    bannerText: '',
    bannerVariant: '',
  } satisfies StreamStatusClassification;
}

function formatToolsSummaryText(run: ActiveRunState) {
  const steps = isArrayOf(run.steps) ? run.steps : [];
  const stepTopCount = steps.filter((s) => !s.inner).length;
  const stepInnerCount = steps.filter((s) => s.inner).length;

  const topCount = isNumber(run.tool_calls) ? Math.max(run.tool_calls, stepTopCount) : stepTopCount;

  const innerCount = isNumber(run.inner_tool_calls)
    ? Math.max(run.inner_tool_calls, stepInnerCount)
    : stepInnerCount;

  if (innerCount > 0) {
    const innerText = `${innerCount} inner call${innerCount === 1 ? '' : 's'}`;

    return topCount > 0 ? `${topCount} tool${topCount === 1 ? '' : 's'} · ${innerText}` : innerText;
  }

  if (topCount > 0) {
    return `${topCount} tool${topCount === 1 ? '' : 's'} used`;
  }

  return '';
}

function formatMultiToolHeadline(
  activeTools: readonly ActiveToolCall[],
  startedAt: string | undefined,
  nowMs: number
) {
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

function formatThinkingHeadline(
  run: ActiveRunState,
  modelLabel: string,
  gt: string,
  toolsSummary: string,
  nowMs: number
) {
  const parts = [`Thinking (${modelLabel}${gt})`];

  if ((run.round || 0) > 1) {
    parts.push(`round ${run.round}/${run.max_rounds || DEFAULT_MAX_ROUNDS}`);
  }

  if (toolsSummary) {
    parts.push(toolsSummary);
  }

  const ts = run.started_at ? Date.parse(run.started_at) : Number.NaN;

  if (Number.isFinite(ts) && nowMs - ts >= 2000) {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    if (elapsed) {
      parts.push(elapsed);
    }
  }

  return parts.join(' · ');
}

function formatActiveToolsHeadline(
  activeTools: readonly ActiveToolCall[],
  startedAt: string | undefined,
  nowMs: number
) {
  if (activeTools.length > 1) {
    return formatMultiToolHeadline(activeTools, startedAt, nowMs);
  }

  const t = activeTools[0];
  const argPart = t.summary ? `(${t.summary})` : '';
  const elapsed = formatElapsedSince(t.started_at || startedAt, nowMs);

  return `Calling ${t.name || 'tool'}${argPart}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatWritingHeadline(modelLabel: string, gt: string, toolsSummary: string) {
  const toolsPart = toolsSummary ? ` · ${toolsSummary}` : '';

  return `Writing (${modelLabel || 'assistant'}${gt})${toolsPart}`;
}

function formatModelPhaseHeadline(run: ActiveRunState, nowMs: number) {
  const toolsSummary = formatToolsSummaryText(run);
  const modelLabel = run.model ? shortModelName(run.model) : '';
  const gt = run.grant_turn ? ` · topic ${run.grant_turn}/${run.grant_max_turns || 5}` : '';

  if (run.phase === 'streaming' || run.has_text) {
    return formatWritingHeadline(modelLabel, gt, toolsSummary);
  }

  if (!run.model || run.phase === 'routing') {
    return 'Routing…';
  }

  return formatThinkingHeadline(run, modelLabel, gt, toolsSummary, nowMs);
}

function formatRunBaseHeadline(run: ActiveRunState, nowMs: number) {
  const activeTools = isArrayOf(run.active_tools) ? run.active_tools : [];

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

function formatHeadToolsLabel(activeTools: readonly ActiveToolCall[], elapsed: string) {
  const names = activeTools
    .slice(0, 2)
    .flatMap((t) => (t.name ? [t.name] : []))
    .join(', ');

  const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : '';

  return `Running ${names || 'tool'}${extra}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatIdleHeadPhase(r: ActiveRunState, elapsed: string) {
  if (!r.model || r.phase === 'routing') {
    return 'Routing…';
  }

  const roundPart = (r.round || 0) > 1 ? ` · round ${r.round}` : '';

  return `Thinking${roundPart}${elapsed ? ` · ${elapsed}` : ''}`;
}

/**
 * Format compact header phase label for a live streaming assistant card.
 */
export function formatStreamHeadPhase(
  entry: { run?: ActiveRunState; text?: string },
  nowMs: number = Date.now()
) {
  const r = entry.run || {};

  if (r.stopping) {
    return 'Stopping…';
  }

  const activeTools = isArrayOf(r.active_tools) ? r.active_tools : [];
  const elapsed = formatElapsedSince(r.started_at, nowMs);

  if (r.phase === 'approval') {
    return `Waiting for approval (${r.tool_name || 'action'})${elapsed ? ` · ${elapsed}` : ''}`;
  }

  if (activeTools.length > 0) {
    return formatHeadToolsLabel(activeTools, elapsed);
  }

  if (entry.text?.trim()) {
    return elapsed ? `Writing · ${elapsed}` : 'Writing…';
  }

  return formatIdleHeadPhase(r, elapsed);
}

/**
 * Return true while a run is still in the brief pure-routing phase before reveal.
 */
export function isPureRoutingRun(
  entry: Pick<StreamEntry, 'run' | 'reasoning' | 'routingRevealed'>
) {
  const r = entry.run;
  const hasTools = isArrayOf(r.active_tools) && r.active_tools.length > 0;
  const hasSteps = isArrayOf(r.steps) && r.steps.length > 0;
  const hasReasoning = Boolean(entry.reasoning && entry.reasoning.trim().length > 0);

  return (
    (!r.model || r.phase === 'routing') &&
    !r.has_text &&
    !hasTools &&
    !hasSteps &&
    !hasReasoning &&
    !r.stopping &&
    !entry.routingRevealed
  );
}
