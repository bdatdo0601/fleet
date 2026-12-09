import { isNumber } from '../decode';
import {
  buildToolStepModel,
  classifyToolKind,
  DETAIL_VISIBILITY_OPTIONS,
  DETAIL_VISIBILITY_STORAGE_KEY,
  type DetailVisibility,
  type DetailVisibilityOption,
  formatElapsedSince,
  formatToolDuration,
  hasSandboxRunData,
  isDefinedStep,
  loadDetailVisibility,
  normalizeVisibility,
  type SandboxRunData,
  type SandboxRunEntry,
  type StorageLike,
  saveDetailVisibility,
  summarizeSandboxRuns,
  summarizeToolSteps,
  type ToolKind,
  type ToolStep,
  type ToolStepModel,
  type ToolStepStatus,
  type WorkTimelineModel,
  type WorkTimelineOptions,
} from './workStep';

export {
  buildToolStepModel,
  classifyToolKind,
  DETAIL_VISIBILITY_OPTIONS,
  DETAIL_VISIBILITY_STORAGE_KEY,
  type DetailVisibility,
  type DetailVisibilityOption,
  formatElapsedSince,
  formatToolDuration,
  loadDetailVisibility,
  type SandboxRunData,
  type SandboxRunEntry,
  type StorageLike,
  saveDetailVisibility,
  summarizeSandboxRuns,
  summarizeToolSteps,
  type ToolKind,
  type ToolStep,
  type ToolStepModel,
  type ToolStepStatus,
  type WorkTimelineModel,
  type WorkTimelineOptions,
};

function computeTimelineTotals(
  visSteps: ToolStep[],
  visSandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>,
  isLive: boolean
) {
  if (visSteps.length === 0 && visSandboxRuns.length > 0) {
    const totalMs = visSandboxRuns.reduce((acc, r) => acc + (r.data.duration_ms ?? 0), 0);
    const errCount = visSandboxRuns.filter((r) => (r.data.exit_code ?? 0) !== 0).length;
    const durLabel = !isLive && totalMs > 0 ? formatToolDuration(totalMs) : '';

    return { totalMs, errCount, durLabel };
  }

  const totalMs = visSteps.reduce((acc, s) => acc + (s.duration_ms ?? 0), 0);
  const errCount = visSteps.filter((s) => s.status === 'error' || s.status === 'denied').length;
  const durLabel = !isLive && totalMs > 0 ? formatToolDuration(totalMs) : '';

  return { totalMs, errCount, durLabel };
}

function computeTimelineCounts(
  showTools: boolean,
  visSteps: ToolStep[],
  visSandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>,
  toolCalls: number | null,
  innerToolCalls: number | null
) {
  const topSteps = visSteps.filter((s) => !s.inner);
  const innerSteps = visSteps.filter((s) => Boolean(s.inner));

  const topCount = showTools && isNumber(toolCalls) && toolCalls >= 0 ? toolCalls : topSteps.length;

  if (!showTools) {
    return { topSteps, topCount, innerCount: 0 };
  }

  const innerFromRuns = visSandboxRuns.reduce((acc, r) => acc + (r.data.tool_calls ?? 0), 0);

  let innerCount = 0;

  if (isNumber(innerToolCalls) && innerToolCalls >= 0) {
    innerCount = innerToolCalls;
  } else if (innerSteps.length > 0) {
    innerCount = innerSteps.length;
  } else if (topCount === 0) {
    innerCount = innerFromRuns;
  }

  return { topSteps, topCount, innerCount };
}

function formatMixedToolParts(topCount: number, sandboxRunCount: number, innerCount: number) {
  const parts: string[] = [];

  if (topCount > 0) {
    parts.push(`${topCount} tool${topCount === 1 ? '' : 's'}`);
  }

  if (sandboxRunCount > 0) {
    parts.push(`${sandboxRunCount} sandbox run${sandboxRunCount === 1 ? '' : 's'}`);
  }

  if (innerCount > 0) {
    parts.push(`${innerCount} inner call${innerCount === 1 ? '' : 's'}`);
  }

  return parts.join(' · ');
}

function formatCompletedTimelineSummary(
  topSteps: ToolStep[],
  visSteps: ToolStep[],
  visSandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>,
  topCount: number,
  innerCount: number
) {
  if (topCount > 0 || visSteps.length > 0) {
    if (innerCount > 0 || visSandboxRuns.length > 0) {
      return formatMixedToolParts(topCount, visSandboxRuns.length, innerCount);
    }

    const semantic = summarizeToolSteps(topSteps);
    const countLabel = `${topCount} tool${topCount === 1 ? '' : 's'}`;

    return semantic ? `${semantic} · ${countLabel}` : `${countLabel} used`;
  }

  if (visSandboxRuns.length > 0) {
    const base = summarizeSandboxRuns(visSandboxRuns);

    return innerCount > 0
      ? `${base} · ${innerCount} inner call${innerCount === 1 ? '' : 's'}`
      : base;
  }

  return 'Thought process';
}

function buildTimelineSummary(opts: {
  title: string;
  isLive: boolean;
  headline: string;
  visSteps: ToolStep[];
  visActive: ToolStep[];
  visSandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>;
  visReasoning: string;
  topSteps: ToolStep[];
  topCount: number;
  innerCount: number;
}) {
  if (opts.title) {
    return opts.title;
  }

  if (opts.isLive) {
    return (
      opts.headline ||
      summarizeToolSteps(opts.visSteps, opts.visActive) ||
      (opts.visReasoning ? 'Thinking…' : 'Working…')
    );
  }

  return formatCompletedTimelineSummary(
    opts.topSteps,
    opts.visSteps,
    opts.visSandboxRuns,
    opts.topCount,
    opts.innerCount
  );
}

function resolveLeadingIcon(
  isLive: boolean,
  visSteps: ToolStep[],
  visSandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>,
  visReasoning: string
) {
  if (isLive) {
    return 'live' satisfies WorkTimelineModel['leadingIcon'];
  }

  if (visSteps.length === 0 && visSandboxRuns.length === 0 && visReasoning) {
    return 'thought' satisfies WorkTimelineModel['leadingIcon'];
  }

  return 'tools' satisfies WorkTimelineModel['leadingIcon'];
}

/**
 * Build a structured work timeline model separating top-level tool calls from inner bridge calls.
 */
export function buildWorkTimelineModel({
  steps = [],
  activeTools = [],
  sandboxRuns = [],
  toolCalls = null,
  innerToolCalls = null,
  reasoning = '',
  notes = [],
  isLive = false,
  headline = '',
  title = '',
  visibility = 'all',
  open = false,
}: WorkTimelineOptions = {}) {
  const vis = normalizeVisibility(visibility);

  if (vis === 'none') {
    return null;
  }

  const showTools = vis === 'all' || vis === 'tools';
  const showThought = vis === 'all' || vis === 'thought';
  const visSteps = showTools && Array.isArray(steps) ? steps.filter(isDefinedStep) : [];

  const visActive =
    showTools && Array.isArray(activeTools) ? activeTools.filter(isDefinedStep) : [];

  const visSandboxRuns =
    showTools && Array.isArray(sandboxRuns) ? sandboxRuns.filter(hasSandboxRunData) : [];

  const visReasoning = showThought ? (reasoning ?? '').trim() : '';

  const visNotes: string[] =
    showThought && Array.isArray(notes)
      ? notes.flatMap((n: string | null | undefined) => {
          const trimmed = (n ?? '').trim();

          return trimmed ? [trimmed] : [];
        })
      : [];

  if (
    visSteps.length === 0 &&
    visActive.length === 0 &&
    visSandboxRuns.length === 0 &&
    !visReasoning &&
    visNotes.length === 0
  ) {
    return null;
  }

  const { totalMs, errCount, durLabel } = computeTimelineTotals(visSteps, visSandboxRuns, isLive);

  const { topSteps, topCount, innerCount } = computeTimelineCounts(
    showTools,
    visSteps,
    visSandboxRuns,
    toolCalls,
    innerToolCalls
  );

  const summaryText = buildTimelineSummary({
    title,
    isLive,
    headline,
    visSteps,
    visActive,
    visSandboxRuns,
    visReasoning,
    topSteps,
    topCount,
    innerCount,
  });

  const leadingIcon = resolveLeadingIcon(isLive, visSteps, visSandboxRuns, visReasoning);

  return {
    visibility: vis,
    showTools,
    showThought,
    steps: visSteps,
    activeTools: visActive,
    sandboxRuns: visSandboxRuns,
    reasoning: visReasoning,
    notes: visNotes,
    totalMs,
    errCount,
    durLabel,
    topCount,
    innerCount,
    summaryText,
    leadingIcon,
    isLive,
    open,
  } satisfies WorkTimelineModel;
}

/**
 * Build a collapsed disclosure model for tool steps executed during a turn.
 */
export function buildToolStepsDisclosureModel(
  steps: readonly (ToolStep | null | undefined)[] | null | undefined,
  title = '',
  opts: Omit<WorkTimelineOptions, 'steps' | 'title'> = {}
) {
  if (!Array.isArray(steps) || steps.length === 0) {
    return null;
  }

  const fallbackTitle = title || `${steps.length} tool${steps.length === 1 ? '' : 's'} used`;

  return buildWorkTimelineModel({
    steps,
    title: fallbackTitle,
    ...opts,
  });
}
