import {
  getBooleanProp,
  getNumberProp,
  getStringProp,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
} from '../decode';
import { isPureRoutingRun } from './streamHeadline';
import type {
  ActiveRunState,
  ActiveToolCall,
  SSEEventDetail,
  SSEEventPayload,
  StreamApiFn,
  StreamEntry,
  StreamEntrySnapshot,
  StreamFrameHandle,
  StreamStep,
} from './streamTypes';

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function parseResponseObject(text: string) {
  if (!text) {
    return null;
  }

  try {
    const parsed = parseJsonValue(text);

    return readJsonObject(parsed);
  } catch {
    return null;
  }
}

export function createFetchApi(fetchImpl: typeof fetch) {
  const fn: StreamApiFn = async (method, path, body, opts = {}) => {
    const headers: { [key: string]: string } = {};
    let serialized: string | undefined;

    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      serialized = JSON.stringify(body);
    }

    const resp = await fetchImpl(path, {
      method,
      headers,
      body: serialized,
      credentials: 'same-origin',
      signal: opts.signal ?? undefined,
    });

    const parsed = parseResponseObject(await resp.text());

    if (!resp.ok) {
      const msg = getStringProp(parsed, 'error') || `${resp.status} ${resp.statusText}`;

      throw new Error(msg);
    }

    return parsed;
  };

  return fn;
}

export function scheduleFrame(cb: () => void) {
  if (typeof requestAnimationFrame !== 'undefined') {
    return { kind: 'raf', id: requestAnimationFrame(cb) } satisfies StreamFrameHandle;
  }

  return { kind: 'timer', id: setTimeout(cb, 0) } satisfies StreamFrameHandle;
}

export function cancelFrame(handle: StreamFrameHandle) {
  if (!handle) {
    return;
  }

  if (handle.kind === 'raf' && typeof cancelAnimationFrame !== 'undefined') {
    cancelAnimationFrame(handle.id);
  } else if (handle.kind === 'timer') {
    clearTimeout(handle.id);
  }
}

export function streamKeyOf(topicID: string | null | undefined) {
  return (topicID || '').trim();
}

export function resolvePayloadTopicID(d: SSEEventPayload) {
  return streamKeyOf(d.topic_id || getStringProp(d.data, 'topic_id'));
}

export function buildRunStartState(
  tid: string,
  sd: JsonObject | undefined,
  prevRun: ActiveRunState
) {
  const triggerPreview = getStringProp(sd, 'trigger_preview') || prevRun.trigger_preview || '';

  const startedAt =
    getStringProp(sd, 'started_at') || prevRun.started_at || new Date().toISOString();

  return {
    topic_id: tid,
    model: getStringProp(sd, 'model'),
    phase: getStringProp(sd, 'phase', 'thinking') || 'thinking',
    trigger_preview: triggerPreview,
    started_at: startedAt,
    grant_turn: getNumberProp(sd, 'grant_turn', 0),
    grant_max_turns: getNumberProp(sd, 'grant_max_turns', 5) || 5,
    round: 1,
    max_rounds: 60,
    tool_calls: 0,
    inner_tool_calls: 0,
    tool_name: '',
    active_tools: [],
    steps: [],
    stopping: false,
    has_text: false,
  } satisfies ActiveRunState;
}

function nextToolCallCount(
  rawVal: JsonValue | undefined,
  prev: number,
  isInner: boolean,
  countInner: boolean
) {
  if (isNumber(rawVal)) {
    return rawVal;
  }

  return isInner === countInner ? prev + 1 : prev;
}

export function applyToolStartToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const isInner = getBooleanProp(td, 'inner');
  const tdName = getStringProp(td, 'name', 'tool') || 'tool';
  const tdRound = getNumberProp(td, 'round', 0);
  const tdToolCalls = getNumberProp(td, 'tool_calls', 0);
  const tdInnerCalls = getNumberProp(td, 'inner_tool_calls', 0);

  const callID =
    getStringProp(td, 'call_id') || `${tdName}-${tdRound}-${tdToolCalls}-${tdInnerCalls}`;

  const prevActive = isArrayOf(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = prevActive.filter((a) => a.call_id !== callID);
  nextActive.push({
    call_id: callID,
    name: tdName,
    summary: getStringProp(td, 'summary'),
    args_preview: getStringProp(td, 'args_preview'),
    started_at: getStringProp(td, 'started_at') || new Date().toISOString(),
    inner: isInner,
  });

  const tdModel = getStringProp(td, 'model');
  const tdMaxRounds = getNumberProp(td, 'max_rounds', 0);

  entry.run = {
    ...entry.run,
    model: tdModel || entry.run.model || '',
    phase: 'tool',
    tool_name: tdName,
    round: tdRound || entry.run.round || 0,
    max_rounds: tdMaxRounds || entry.run.max_rounds || 60,
    tool_calls: nextToolCallCount(td?.tool_calls, entry.run.tool_calls || 0, isInner, false),
    inner_tool_calls: nextToolCallCount(
      td?.inner_tool_calls,
      entry.run.inner_tool_calls || 0,
      isInner,
      true
    ),
    active_tools: nextActive,
  };
}

function removeFinishedTool(
  prevActive: readonly ActiveToolCall[],
  tdCallID: string,
  tdName: string
) {
  if (tdCallID) {
    return prevActive.filter((a) => a.call_id !== tdCallID);
  }

  if (!tdName) {
    return prevActive.slice();
  }

  const idx = prevActive.findIndex((a) => a.name === tdName);

  if (idx < 0) {
    return prevActive.slice();
  }

  return [...prevActive.slice(0, idx), ...prevActive.slice(idx + 1)];
}

export function applyToolDoneToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const tdCallID = getStringProp(td, 'call_id');
  const tdName = getStringProp(td, 'name');
  const prevActive = isArrayOf(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = removeFinishedTool(prevActive, tdCallID, tdName);
  const prevSteps = isArrayOf(entry.run.steps) ? entry.run.steps : [];
  const tdRound = getNumberProp(td, 'round', 0);

  const stepObj: StreamStep = {
    call_id: tdCallID,
    name: tdName || 'tool',
    summary: getStringProp(td, 'summary'),
    args_preview: getStringProp(td, 'args_preview'),
    output_preview: getStringProp(td, 'output_preview'),
    status: getStringProp(td, 'status', 'ok') || 'ok',
    duration_ms: getNumberProp(td, 'duration_ms', 0),
    error: getStringProp(td, 'error'),
    round: tdRound || entry.run.round || 0,
    inner: getBooleanProp(td, 'inner'),
  };

  const deduped = tdCallID ? prevSteps.filter((s) => s.call_id !== tdCallID) : prevSteps;
  const nextSteps = [...deduped, stepObj].slice(-40);
  const tdMaxRounds = getNumberProp(td, 'max_rounds', 0);

  entry.run = {
    ...entry.run,
    phase: nextActive.length > 0 ? 'tool' : entry.run.has_text ? 'streaming' : 'thinking',
    tool_name: nextActive.length > 0 ? nextActive[0].name || '' : '',
    round: tdRound || entry.run.round,
    max_rounds: tdMaxRounds || entry.run.max_rounds,
    tool_calls: isNumber(td?.tool_calls) ? td.tool_calls : entry.run.tool_calls,
    inner_tool_calls: isNumber(td?.inner_tool_calls)
      ? td.inner_tool_calls
      : entry.run.inner_tool_calls,
    active_tools: nextActive,
    steps: nextSteps,
  };
}

export function mergeServerRunIntoEntry(entry: StreamEntry, r: ActiveRunState) {
  const wasStopping = Boolean(entry.run.stopping);

  const hadText =
    Boolean(entry.run.has_text) || Boolean(entry.text && entry.text.trim().length > 0);

  if (isString(r.reasoning) && r.reasoning.length > entry.reasoning.length) {
    entry.reasoning = r.reasoning;
  }

  if (isArrayOf(r.notes) && r.notes.length > entry.notes.length) {
    entry.notes = r.notes.slice();
  }

  entry.run = {
    ...entry.run,
    ...r,
    active_tools: isArrayOf(r.active_tools) ? r.active_tools : [],
    steps: isArrayOf(r.steps) ? r.steps : [],
    stopping: wasStopping,
    has_text: hadText,
  };

  if (
    entry.run.model ||
    (entry.run.phase && entry.run.phase !== 'routing') ||
    (entry.run.active_tools && entry.run.active_tools.length > 0) ||
    (entry.run.steps && entry.run.steps.length > 0) ||
    entry.reasoning
  ) {
    entry.routingRevealed = true;
  }
}

export function snapshotEntry(entry: StreamEntry, focusedTopicID: string) {
  const pureRouting = isPureRoutingRun(entry);
  const hiddenByFocus = Boolean(focusedTopicID && entry.key !== focusedTopicID);

  return {
    key: entry.key,
    runSeq: entry.runSeq,
    completing: entry.completing,
    run: {
      ...entry.run,
      active_tools: isArrayOf(entry.run.active_tools) ? entry.run.active_tools.slice() : [],
      steps: isArrayOf(entry.run.steps) ? entry.run.steps.slice() : [],
    },
    text: entry.text,
    reasoning: entry.reasoning,
    notes: entry.notes.slice(),
    userToggledWork: entry.userToggledWork,
    openToolIDs: Array.from(entry.openToolIDs),
    routingRevealed: entry.routingRevealed,
    pureRouting,
    visible: !(hiddenByFocus || pureRouting),
  } satisfies StreamEntrySnapshot;
}

export function createEmptyStreamEntry(key: string) {
  return {
    key,
    runSeq: 0,
    completing: false,
    run: {
      topic_id: key,
      model: '',
      phase: 'routing',
      round: 0,
      max_rounds: 60,
      tool_calls: 0,
      inner_tool_calls: 0,
      tool_name: '',
      active_tools: [],
      steps: [],
      stopping: false,
      has_text: false,
    },
    text: '',
    reasoning: '',
    notes: [],
    userToggledWork: null,
    openToolIDs: new Set<string>(),
    raf: null,
    workRaf: null,
    routingRevealed: false,
  } satisfies StreamEntry;
}

function isCustomSSEEvent(
  ev: CustomEvent<SSEEventDetail | undefined> | SSEEventDetail
): ev is CustomEvent<SSEEventDetail | undefined> {
  return 'detail' in ev;
}

export function extractSSEDetail(
  evOrDetail: CustomEvent<SSEEventDetail | undefined> | SSEEventDetail
) {
  if (isCustomSSEEvent(evOrDetail)) {
    return evOrDetail.detail ?? { type: evOrDetail.type };
  }

  return evOrDetail;
}

export function readDataIDString(data: JsonObject | undefined) {
  const raw = data?.id;

  if (isString(raw)) {
    return raw;
  }

  if (isNumber(raw)) {
    return String(raw);
  }

  return '';
}
