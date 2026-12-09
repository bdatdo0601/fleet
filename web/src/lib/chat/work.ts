import { isNumber } from '../decode';

export const DETAIL_VISIBILITY_STORAGE_KEY = 'fleet_chat_detail_visibility';

export type DetailVisibility = 'all' | 'tools' | 'thought' | 'none';

export interface DetailVisibilityOption {
  readonly value: DetailVisibility;
  readonly label: string;
}

export const DETAIL_VISIBILITY_OPTIONS: readonly DetailVisibilityOption[] = [
  { value: 'all', label: 'All (Tools & Thinking)' },
  { value: 'tools', label: 'Tools only' },
  { value: 'thought', label: 'Thinking only' },
  { value: 'none', label: 'Hidden' },
] as const;

export interface StorageLike {
  getItem(key: string): string | null;
  setItem?(key: string, value: string): void;
  removeItem?(key: string): void;
}

export type ToolKind = 'search' | 'read' | 'write' | 'command' | 'fetch' | 'agent' | 'other';

export type ToolStepStatus = 'ok' | 'error' | 'denied' | 'approval' | (string & {});

export interface ToolStep {
  call_id?: string;
  name?: string;
  summary?: string;
  args_preview?: string;
  output_preview?: string;
  status?: ToolStepStatus;
  error?: string;
  duration_ms?: number;
  started_at?: string;
  inner?: boolean;
}

export interface SandboxRunData {
  lang?: string;
  exit_code?: number;
  duration_ms?: number;
  code?: string;
  stdout?: string;
  stderr?: string;
  tool_calls?: number;
}

export interface SandboxRunEntry {
  title?: string;
  data?: SandboxRunData | null;
}

export interface ToolStepModel {
  key: string;
  name: string;
  summary: string;
  status: string;
  statusKind: 'running' | 'error' | 'approval' | 'ok';
  running: boolean;
  isInner: boolean;
  argsPreview: string;
  outputPreview: string;
  error: string;
  durLabel: string;
  hasDrawer: boolean;
  startedAt: string;
}

export interface WorkTimelineOptions {
  steps?: readonly (ToolStep | null | undefined)[];
  activeTools?: readonly (ToolStep | null | undefined)[];
  sandboxRuns?: readonly (SandboxRunEntry | null | undefined)[];
  toolCalls?: number | null;
  innerToolCalls?: number | null;
  reasoning?: string | null;
  notes?: readonly (string | null | undefined)[];
  isLive?: boolean;
  headline?: string;
  title?: string;
  visibility?: DetailVisibility | (string & {});
  open?: boolean;
  nowMs?: number;
}

export interface WorkTimelineModel {
  visibility: Exclude<DetailVisibility, 'none'>;
  showTools: boolean;
  showThought: boolean;
  steps: ToolStep[];
  activeTools: ToolStep[];
  sandboxRuns: Array<SandboxRunEntry & { data: SandboxRunData }>;
  reasoning: string;
  notes: string[];
  totalMs: number;
  errCount: number;
  durLabel: string;
  topCount: number;
  innerCount: number;
  summaryText: string;
  leadingIcon: 'live' | 'thought' | 'tools';
  isLive: boolean;
  open: boolean;
}

function defaultStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

function normalizeVisibility(value: DetailVisibility | (string & {}) | null | undefined) {
  const raw = (value ?? '').trim().toLowerCase();
  const matched = DETAIL_VISIBILITY_OPTIONS.find((option) => option.value === raw);

  return matched ? matched.value : 'all';
}

/**
 * Load the persisted assistant detail visibility mode ("all" | "tools" | "thought" | "none").
 */
export function loadDetailVisibility(storage: StorageLike | null = defaultStorage()) {
  if (!storage) {
    return 'all';
  }

  return normalizeVisibility(storage.getItem(DETAIL_VISIBILITY_STORAGE_KEY));
}

/**
 * Persist the assistant detail visibility mode.
 */
export function saveDetailVisibility(
  value: DetailVisibility | (string & {}) | null | undefined,
  storage: StorageLike | null = defaultStorage()
) {
  const norm = normalizeVisibility(value);

  storage?.setItem?.(DETAIL_VISIBILITY_STORAGE_KEY, norm);

  return norm;
}

/**
 * Format a tool duration in milliseconds into a compact human label.
 */
export function formatToolDuration(ms: number | string | null | undefined) {
  const n = ms === null || ms === undefined || ms === '' ? Number.NaN : Number(ms);

  if (!Number.isFinite(n) || n < 0) {
    return '';
  }

  if (n < 1000) {
    return `${Math.round(n)}ms`;
  }

  if (n < 10_000) {
    return `${(n / 1000).toFixed(1)}s`;
  }

  const totalSec = Math.round(n / 1000);

  if (totalSec < 60) {
    return `${totalSec}s`;
  }

  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;

  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

/**
 * Format elapsed whole seconds/minutes since an ISO timestamp.
 */
export function formatElapsedSince(isoStr: string | null | undefined, nowMs = Date.now()) {
  if (!isoStr) {
    return '';
  }

  const ts = Date.parse(isoStr);

  if (!Number.isFinite(ts)) {
    return '';
  }

  const diffSec = Math.floor((nowMs - ts) / 1000);

  if (diffSec < 1) {
    return '';
  }

  if (diffSec < 60) {
    return `${diffSec}s`;
  }

  const mins = Math.floor(diffSec / 60);
  const secs = diffSec % 60;

  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

const TOOL_KIND_KEYWORDS: ReadonlyArray<readonly [ToolKind, readonly string[]]> = [
  ['search', ['search', 'grep', 'find', 'query', 'lookup']],
  [
    'read',
    ['read', 'list', 'get_', 'stat', 'inspect', 'vault_list', 'memory_search', 'memory_get'],
  ],
  [
    'write',
    ['write', 'edit', 'create', 'update', 'delete', 'remove', 'patch', 'save', 'remember', 'set_'],
  ],
  ['command', ['exec', 'bash', 'shell', 'run', 'sandbox', 'code']],
  ['fetch', ['fetch', 'http', 'browse', 'open_url']],
  ['agent', ['agent', 'spawn', 'handoff', 'session']],
];

/**
 * Classify a tool name into a coarse semantic category for compact summaries.
 */
export function classifyToolKind(name: string | null | undefined) {
  const raw = (name ?? '').trim().toLowerCase();

  if (!raw) {
    return 'other' satisfies ToolKind;
  }

  for (const [kind, keywords] of TOOL_KIND_KEYWORDS) {
    if (keywords.some((kw) => raw.includes(kw))) {
      return kind;
    }
  }

  return 'other' satisfies ToolKind;
}

const KIND_PAST_VERB: Record<ToolKind, string> = {
  search: 'searched',
  read: 'read',
  write: 'edited',
  command: 'ran',
  fetch: 'fetched',
  agent: 'delegated',
  other: 'used',
};

function capFirst(str: string) {
  return str ? str[0].toUpperCase() + str.slice(1) : '';
}

function formatCompletedToolPhrase(doneList: ToolStep[]) {
  const counts = new Map<ToolKind, number>();

  for (const s of doneList) {
    const k = classifyToolKind(s.name);
    counts.set(k, (counts.get(k) || 0) + 1);
  }

  const ordered = Array.from(counts.entries()).sort((a, b) => b[1] - a[1]);

  if (ordered.length === 1 && ordered[0][0] === 'command') {
    const n = ordered[0][1];

    return `Ran ${n} command${n === 1 ? '' : 's'}`;
  }

  const parts = ordered.slice(0, 3).map(([kind, n], idx) => {
    const verb = KIND_PAST_VERB[kind];

    return `${idx === 0 ? capFirst(verb) : verb} ${n}`;
  });

  if (ordered.length > 3) {
    const rest = ordered.slice(3).reduce((acc, [, n]) => acc + n, 0);
    parts.push(`+${rest} more`);
  }

  return parts.join(', ');
}

function isDefinedStep(step: ToolStep | null | undefined): step is ToolStep {
  return Boolean(step);
}

/**
 * Produce a concise semantic summary phrase for tool steps and active calls.
 */
export function summarizeToolSteps(
  steps: readonly (ToolStep | null | undefined)[] = [],
  activeTools: readonly (ToolStep | null | undefined)[] = []
) {
  const doneList = Array.isArray(steps) ? steps.filter(isDefinedStep) : [];
  const activeList = Array.isArray(activeTools) ? activeTools.filter(isDefinedStep) : [];

  if (doneList.length === 0) {
    if (activeList.length === 1) {
      return `Calling ${activeList[0].name || 'tool'}`;
    }

    return activeList.length > 1 ? `Running ${activeList.length} tools` : '';
  }

  const base = formatCompletedToolPhrase(doneList);

  return activeList.length > 0 ? `${base} · ${activeList.length} running` : base;
}

function normalizeSandboxRunLang(rawLang: string | null | undefined) {
  const lang = (rawLang || 'python').toLowerCase().trim();

  if (lang === 'sh' || lang === 'bash') {
    return 'Shell';
  }

  if (lang === 'ts' || lang === 'typescript' || lang === 'js' || lang === 'javascript') {
    return 'TypeScript';
  }

  if (lang === 'python' || lang === 'python3' || lang === '') {
    return 'Python';
  }

  return 'code';
}

function hasSandboxRunData(
  entry: SandboxRunEntry | null | undefined
): entry is SandboxRunEntry & { data: SandboxRunData } {
  return (
    entry !== null && entry !== undefined && typeof entry.data === 'object' && entry.data !== null
  );
}

/**
 * Produce a compact label for grouped sandbox_run widgets (e.g. "3 Python runs").
 */
export function summarizeSandboxRuns(runs: readonly (SandboxRunEntry | null | undefined)[] = []) {
  const list = Array.isArray(runs) ? runs.filter(hasSandboxRunData) : [];

  if (list.length === 0) {
    return '';
  }

  const langs = new Set(list.map((r) => normalizeSandboxRunLang(r.data.lang)));
  const label = langs.size === 1 ? Array.from(langs)[0] : 'code';

  return `${list.length} ${label} run${list.length === 1 ? '' : 's'}`;
}

function resolveToolStepStatusKind(running: boolean, status: string) {
  if (running) {
    return 'running' satisfies ToolStepModel['statusKind'];
  }

  if (status === 'error' || status === 'denied') {
    return 'error' satisfies ToolStepModel['statusKind'];
  }

  if (status === 'approval') {
    return 'approval' satisfies ToolStepModel['statusKind'];
  }

  return 'ok' satisfies ToolStepModel['statusKind'];
}

function resolveToolStepDurLabel(running: boolean, step: ToolStep, opts: { elapsedText?: string }) {
  if (running) {
    return opts.elapsedText ?? '';
  }

  const durMs = step.duration_ms ?? 0;

  return durMs > 0 ? formatToolDuration(durMs) : '';
}

/**
 * Build structured display metadata for a single tool execution step.
 */
export function buildToolStepModel(
  step: ToolStep | null | undefined,
  opts: { index?: number; running?: boolean; elapsedText?: string } = {}
) {
  if (!step) {
    return null;
  }

  const running = Boolean(opts.running);
  const status = step.status || 'ok';
  const statusKind = resolveToolStepStatusKind(running, status);
  const argsPreview = (step.args_preview ?? '').trim();
  const outputPreview = (step.output_preview ?? '').trim();
  const error = (step.error ?? '').trim();
  const durLabel = resolveToolStepDurLabel(running, step, opts);
  const idx = opts.index ?? 0;
  const key = step.call_id || `${running ? 'active-' : ''}${step.name || 'tool'}-${idx}`;

  return {
    key,
    name: step.name || 'tool',
    summary: step.summary ?? '',
    status,
    statusKind,
    running,
    isInner: Boolean(step.inner),
    argsPreview,
    outputPreview,
    error,
    durLabel,
    hasDrawer: Boolean(argsPreview || outputPreview),
    startedAt: step.started_at || '',
  } satisfies ToolStepModel;
}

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
