import {
  getBooleanProp,
  getNumberProp,
  getStringProp,
  isJsonArray,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
} from '../decode';
import type { ChatMessage as TypesChatMessage } from '../types';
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
import type { TopicRecord } from './topics';
import { DEFAULT_MAX_ROUNDS } from './topicsTone';
import { decodeChatWidgets } from './widgetActionState';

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

export function resolveRunKey(d: SSEEventPayload) {
  const explicit = (d.run_id || getStringProp(d.data, 'run_id')).trim();

  if (explicit) {
    return explicit;
  }

  return resolvePayloadTopicID(d);
}

export function resolveActiveRunKey(r: ActiveRunState) {
  const explicit = (r.run_id || '').trim();

  if (explicit) {
    return explicit;
  }

  if (isNumber(r.event_id) && r.event_id > 0) {
    return `ev-${r.event_id}`;
  }

  return streamKeyOf(r.topic_id);
}

function decodeToolCallItem(o: JsonObject) {
  return {
    call_id: getStringProp(o, 'call_id'),
    name: getStringProp(o, 'name'),
    summary: getStringProp(o, 'summary'),
    args_preview: getStringProp(o, 'args_preview'),
    started_at: getStringProp(o, 'started_at'),
    inner: getBooleanProp(o, 'inner'),
  } satisfies ActiveToolCall;
}

function decodeToolStepItem(o: JsonObject) {
  return {
    call_id: getStringProp(o, 'call_id'),
    name: getStringProp(o, 'name'),
    summary: getStringProp(o, 'summary'),
    args_preview: getStringProp(o, 'args_preview'),
    output_preview: getStringProp(o, 'output_preview'),
    status: getStringProp(o, 'status'),
    duration_ms: getNumberProp(o, 'duration_ms', 0),
    error: getStringProp(o, 'error'),
    round: getNumberProp(o, 'round', 0),
    inner: getBooleanProp(o, 'inner'),
  } satisfies StreamStep;
}

export function decodeStreamChatMessage(raw: JsonValue | undefined) {
  const obj = readJsonObject(raw);

  if (!obj) {
    return null;
  }

  const id = getNumberProp(obj, 'id', 0);

  if (!(isNumber(id) && id > 0)) {
    return null;
  }

  const widgetsRaw = obj.widgets;

  const decoded: TypesChatMessage = {
    id,
    role: getStringProp(obj, 'role', 'assistant') || 'assistant',
    content: getStringProp(obj, 'content'),
    channel_id: getStringProp(obj, 'channel_id'),
    topic_id: getStringProp(obj, 'topic_id'),
    reply_to_id: getNumberProp(obj, 'reply_to_id', 0) || undefined,
    source: getStringProp(obj, 'source') || undefined,
    model: getStringProp(obj, 'model') || undefined,
    created_at: getStringProp(obj, 'created_at') || undefined,
    prompt_tokens: getNumberProp(obj, 'prompt_tokens', 0) || undefined,
    cached_tokens: getNumberProp(obj, 'cached_tokens', 0) || undefined,
    completion_tokens: getNumberProp(obj, 'completion_tokens', 0) || undefined,
    cost_usd: isNumber(obj.cost_usd) ? obj.cost_usd : undefined,
    widgets: isJsonArray(widgetsRaw) ? decodeChatWidgets(widgetsRaw) : undefined,
  };

  return decoded;
}

export function decodeTopicFromData(raw: JsonObject | undefined) {
  if (!raw) {
    return null;
  }

  const id = getStringProp(raw, 'id');

  if (!id) {
    return null;
  }

  const decoded: TopicRecord = {
    id,
    channel_id: getStringProp(raw, 'channel_id') || undefined,
    slug: getStringProp(raw, 'slug') || undefined,
    title: getStringProp(raw, 'title') || undefined,
    model: getStringProp(raw, 'model') || undefined,
    status: getStringProp(raw, 'status') || undefined,
    attention_state: getStringProp(raw, 'attention_state') || undefined,
    pinned: Boolean(raw.pinned),
    needs_user: Boolean(raw.needs_user),
    updated_at: getStringProp(raw, 'updated_at') || undefined,
  };

  return decoded;
}

export function decodeActiveRunFromData(runKey: string, tid: string, sd: JsonObject | undefined) {
  const runID = getStringProp(sd, 'run_id') || runKey;
  const activeToolsRaw = sd?.active_tools;
  const stepsRaw = sd?.steps;
  const notesRaw = sd?.notes;

  const activeTools: ActiveToolCall[] = Array.isArray(activeToolsRaw)
    ? activeToolsRaw
        .map((item) => readJsonObject(item))
        .filter((o): o is JsonObject => Boolean(o))
        .map(decodeToolCallItem)
    : [];

  const steps: StreamStep[] = Array.isArray(stepsRaw)
    ? stepsRaw
        .map((item) => readJsonObject(item))
        .filter((o): o is JsonObject => Boolean(o))
        .map(decodeToolStepItem)
    : [];

  const notes = Array.isArray(notesRaw)
    ? notesRaw.filter((n): n is string => typeof n === 'string')
    : undefined;

  return {
    run_id: runID,
    event_id: getNumberProp(sd, 'event_id', 0),
    channel_id: getStringProp(sd, 'channel_id'),
    topic_id: getStringProp(sd, 'topic_id') || tid,
    topic_title: getStringProp(sd, 'topic_title'),
    model: getStringProp(sd, 'model'),
    phase: getStringProp(sd, 'phase', 'thinking') || 'thinking',
    trigger_preview: getStringProp(sd, 'trigger_preview'),
    started_at: getStringProp(sd, 'started_at') || new Date().toISOString(),
    grant_turn: getNumberProp(sd, 'grant_turn', 0),
    grant_max_turns: getNumberProp(sd, 'grant_max_turns', 5) || 5,
    round: getNumberProp(sd, 'round', 1),
    max_rounds: getNumberProp(sd, 'max_rounds', DEFAULT_MAX_ROUNDS) || DEFAULT_MAX_ROUNDS,
    tool_calls: getNumberProp(sd, 'tool_calls', 0),
    inner_tool_calls: getNumberProp(sd, 'inner_tool_calls', 0),
    tool_name: getStringProp(sd, 'tool_name'),
    approval_id: getStringProp(sd, 'approval_id'),
    active_tools: activeTools,
    steps,
    text: getStringProp(sd, 'text'),
    reasoning: getStringProp(sd, 'reasoning'),
    notes,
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
    max_rounds: tdMaxRounds || entry.run.max_rounds || DEFAULT_MAX_ROUNDS,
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

function mergeEntryStreamBuffers(entry: StreamEntry, r: ActiveRunState) {
  if (isString(r.text) && (r.text.length > entry.text.length || (r.text && !entry.text))) {
    entry.text = r.text;
  }

  if (isString(r.reasoning) && r.reasoning.length > entry.reasoning.length) {
    entry.reasoning = r.reasoning;
  }

  if (isArrayOf(r.notes) && r.notes.length > entry.notes.length) {
    entry.notes = r.notes.slice();
  }
}

function shouldRevealRunEntry(entry: StreamEntry, hadText: boolean) {
  return Boolean(
    entry.run.model ||
      (entry.run.phase && entry.run.phase !== 'routing') ||
      entry.run.active_tools?.length ||
      entry.run.steps?.length ||
      entry.reasoning ||
      hadText
  );
}

export function applyServerRunSnapshotToEntry(
  entry: StreamEntry,
  r: ActiveRunState,
  seq: number = 0
) {
  if (seq > 0 && entry.lastSeq > seq) {
    return false;
  }

  if (seq > entry.lastSeq) {
    entry.lastSeq = seq;
  }

  const wasStopping = Boolean(entry.run.stopping);
  mergeEntryStreamBuffers(entry, r);
  const hadText = Boolean(entry.text.trim());
  const nextActiveTools = isArrayOf(r.active_tools) ? r.active_tools : [];
  const nextSteps = isArrayOf(r.steps) ? r.steps : [];

  const keepActive =
    nextActiveTools.length === 0 &&
    seq === 0 &&
    entry.lastSeq > 0 &&
    entry.run.active_tools?.length;

  entry.run = {
    ...entry.run,
    ...r,
    run_id: r.run_id || entry.run.run_id || entry.key,
    topic_id: (r.topic_id || '').trim() || entry.run.topic_id || '',
    model: (r.model || '').trim() || entry.run.model || '',
    active_tools: keepActive ? entry.run.active_tools : nextActiveTools,
    steps: nextSteps.length < (entry.run.steps?.length || 0) ? entry.run.steps : nextSteps,
    stopping: wasStopping,
    has_text: hadText,
  };

  if (shouldRevealRunEntry(entry, hadText)) {
    entry.routingRevealed = true;
  }

  return true;
}

export function snapshotEntry(entry: StreamEntry, focusedTopicID: string) {
  const pureRouting = isPureRoutingRun(entry);
  const focus = focusedTopicID.trim();
  const runTopic = (entry.run.topic_id || '').trim();
  const hiddenByFocus = Boolean(focus && runTopic !== focus);

  return {
    key: entry.key,
    lastSeq: entry.lastSeq,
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
    lastSeq: 0,
    run: {
      run_id: key,
      topic_id: '',
      model: '',
      phase: 'routing',
      round: 0,
      max_rounds: DEFAULT_MAX_ROUNDS,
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

export function applySteerToEntry(entry: StreamEntry, data: JsonObject | undefined, seq: number) {
  entry.lastSeq = Math.max(entry.lastSeq, seq);
  const preview = getStringProp(data, 'preview').trim();
  const note = preview ? `Steered: ${preview}` : 'Steered mid-turn';

  if (entry.notes[entry.notes.length - 1] !== note) {
    entry.notes.push(note);
  }

  entry.run = { ...entry.run, phase: 'thinking' };
}

export function applyRoundToEntry(entry: StreamEntry, data: JsonObject | undefined, seq: number) {
  entry.lastSeq = Math.max(entry.lastSeq, seq);
  const note = (getStringProp(data, 'note') || entry.text || '').trim();

  if (note && entry.notes[entry.notes.length - 1] !== note) {
    entry.notes.push(note);
  }

  entry.text = '';
  entry.run.has_text = false;
}
