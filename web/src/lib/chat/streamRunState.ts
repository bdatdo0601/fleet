import {
  getBooleanProp,
  getNumberProp,
  getObjectProp,
  getStringProp,
  isJsonArray,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  readJsonObject,
  readStringArrayProp,
} from '../decode';
import type { ChatMessage } from '../types';
import { isPureRoutingRun } from './streamHeadline';
import type {
  ActiveRunState,
  ActiveToolCall,
  SSEEventDetail,
  SSEEventPayload,
  StreamEntry,
  StreamEntrySnapshot,
  StreamFrameHandle,
  StreamStep,
} from './streamTypes';
import type { TopicRecord } from './topics';
import { DEFAULT_MAX_ROUNDS } from './topics';
import { decodeChatWidgets } from './widgetActionState';

const optStr = (o: JsonObject | undefined, k: string) => getStringProp(o, k) || undefined;

const optPosNum = (o: JsonObject, k: string) => getNumberProp(o, k, 0) || undefined;

function decodeObjectList<T>(raw: JsonValue | undefined, decode: (obj: JsonObject) => T) {
  const out: T[] = [];

  if (!Array.isArray(raw)) {
    return out;
  }

  for (const item of raw) {
    const obj = readJsonObject(item);

    if (obj) {
      out.push(decode(obj));
    }
  }

  return out;
}

export function scheduleFrame(cb: () => void) {
  return typeof requestAnimationFrame !== 'undefined'
    ? ({ kind: 'raf', id: requestAnimationFrame(cb) } satisfies StreamFrameHandle)
    : ({ kind: 'timer', id: setTimeout(cb, 0) } satisfies StreamFrameHandle);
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
  return (d.run_id || getStringProp(d.data, 'run_id')).trim() || resolvePayloadTopicID(d);
}

export function resolveActiveRunKey(r: ActiveRunState) {
  const explicit = (r.run_id || '').trim();

  if (explicit) {
    return explicit;
  }

  return isNumber(r.event_id) && r.event_id > 0 ? `ev-${r.event_id}` : streamKeyOf(r.topic_id);
}

function decodeBaseTool(o: JsonObject | undefined) {
  return {
    call_id: getStringProp(o, 'call_id'),
    name: getStringProp(o, 'name'),
    summary: getStringProp(o, 'summary'),
    args_preview: getStringProp(o, 'args_preview'),
    inner: getBooleanProp(o, 'inner'),
  };
}

function decodeToolCallItem(o: JsonObject) {
  return {
    ...decodeBaseTool(o),
    started_at: getStringProp(o, 'started_at'),
  } satisfies ActiveToolCall;
}

function decodeToolStepItem(o: JsonObject) {
  return {
    ...decodeBaseTool(o),
    output_preview: getStringProp(o, 'output_preview'),
    status: getStringProp(o, 'status'),
    duration_ms: getNumberProp(o, 'duration_ms', 0),
    error: getStringProp(o, 'error'),
    round: getNumberProp(o, 'round', 0),
  } satisfies StreamStep;
}

export function decodeSSEPayload(raw: JsonObject | null | undefined) {
  if (!raw) {
    return {} satisfies SSEEventPayload;
  }

  return {
    seq: optPosNum(raw, 'seq'),
    run_id: optStr(raw, 'run_id'),
    reconnected: raw.reconnected === true ? true : undefined,
    status: optStr(raw, 'status'),
    channel_id: optStr(raw, 'channel_id'),
    topic_id: optStr(raw, 'topic_id'),
    data: getObjectProp(raw, 'data') ?? undefined,
  } satisfies SSEEventPayload;
}

export function decodeStreamChatMessage(raw: JsonValue | undefined) {
  const obj = readJsonObject(raw);
  const id = obj ? getNumberProp(obj, 'id', 0) : 0;

  if (!obj || id <= 0) {
    return null;
  }

  return {
    id,
    role: getStringProp(obj, 'role', 'assistant') || 'assistant',
    content: getStringProp(obj, 'content'),
    channel_id: getStringProp(obj, 'channel_id'),
    topic_id: getStringProp(obj, 'topic_id'),
    reply_to_id: optPosNum(obj, 'reply_to_id'),
    source: optStr(obj, 'source'),
    model: optStr(obj, 'model'),
    created_at: optStr(obj, 'created_at'),
    prompt_tokens: optPosNum(obj, 'prompt_tokens'),
    cached_tokens: optPosNum(obj, 'cached_tokens'),
    completion_tokens: optPosNum(obj, 'completion_tokens'),
    cost_usd: isNumber(obj.cost_usd) ? obj.cost_usd : undefined,
    widgets: isJsonArray(obj.widgets) ? decodeChatWidgets(obj.widgets) : undefined,
  } satisfies ChatMessage;
}

export function decodeTopicFromData(raw: JsonObject | undefined) {
  const id = raw ? getStringProp(raw, 'id') : '';

  if (!(raw && id)) {
    return null;
  }

  return {
    id,
    channel_id: optStr(raw, 'channel_id'),
    slug: optStr(raw, 'slug'),
    title: optStr(raw, 'title'),
    model: optStr(raw, 'model'),
    status: optStr(raw, 'status'),
    attention_state: optStr(raw, 'attention_state'),
    pinned: Boolean(raw.pinned),
    needs_user: Boolean(raw.needs_user),
    updated_at: optStr(raw, 'updated_at'),
  } satisfies TopicRecord;
}

export function isSilentRunVisibility(v: string | null | undefined) {
  return (v || '').trim().toLowerCase() === 'silent';
}

export function decodeActiveRunFromData(runKey: string, tid: string, sd: JsonObject | undefined) {
  return {
    run_id: getStringProp(sd, 'run_id') || runKey,
    event_id: getNumberProp(sd, 'event_id', 0),
    channel_id: getStringProp(sd, 'channel_id'),
    topic_id: getStringProp(sd, 'topic_id') || tid,
    topic_title: getStringProp(sd, 'topic_title'),
    model: getStringProp(sd, 'model'),
    source: optStr(sd, 'source'),
    trigger_source: optStr(sd, 'trigger_source'),
    lane: optStr(sd, 'lane'),
    visibility: optStr(sd, 'visibility'),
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
    active_tools: decodeObjectList(sd?.active_tools, decodeToolCallItem),
    steps: decodeObjectList(sd?.steps, decodeToolStepItem),
    text: getStringProp(sd, 'text'),
    reasoning: getStringProp(sd, 'reasoning'),
    notes: Array.isArray(sd?.notes) ? readStringArrayProp(sd, 'notes') : undefined,
  } satisfies ActiveRunState;
}

function nextToolCallCount(
  rawVal: JsonValue | undefined,
  prev: number,
  isInner: boolean,
  countInner: boolean
) {
  return isNumber(rawVal) ? rawVal : isInner === countInner ? prev + 1 : prev;
}

export function applyToolStartToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const base = decodeBaseTool(td);
  const tdName = base.name || 'tool';
  const tdRound = getNumberProp(td, 'round', 0);

  const callID =
    base.call_id ||
    `${tdName}-${tdRound}-${getNumberProp(td, 'tool_calls', 0)}-${getNumberProp(td, 'inner_tool_calls', 0)}`;

  const prevActive = Array.isArray(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = prevActive.filter((a) => a.call_id !== callID);
  nextActive.push({
    ...base,
    call_id: callID,
    name: tdName,
    started_at: getStringProp(td, 'started_at') || new Date().toISOString(),
  });

  entry.run = {
    ...entry.run,
    model: getStringProp(td, 'model') || entry.run.model || '',
    phase: 'tool',
    tool_name: tdName,
    round: tdRound || entry.run.round || 0,
    max_rounds: getNumberProp(td, 'max_rounds', 0) || entry.run.max_rounds || DEFAULT_MAX_ROUNDS,
    tool_calls: nextToolCallCount(td?.tool_calls, entry.run.tool_calls || 0, base.inner, false),
    inner_tool_calls: nextToolCallCount(
      td?.inner_tool_calls,
      entry.run.inner_tool_calls || 0,
      base.inner,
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

  const idx = tdName ? prevActive.findIndex((a) => a.name === tdName) : -1;

  return idx < 0 ? prevActive.slice() : [...prevActive.slice(0, idx), ...prevActive.slice(idx + 1)];
}

export function applyToolDoneToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const base = decodeBaseTool(td);
  const prevActive = Array.isArray(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = removeFinishedTool(prevActive, base.call_id, base.name);
  const prevSteps = Array.isArray(entry.run.steps) ? entry.run.steps : [];
  const tdRound = getNumberProp(td, 'round', 0);

  const stepObj: StreamStep = {
    ...base,
    name: base.name || 'tool',
    output_preview: getStringProp(td, 'output_preview'),
    status: getStringProp(td, 'status', 'ok') || 'ok',
    duration_ms: getNumberProp(td, 'duration_ms', 0),
    error: getStringProp(td, 'error'),
    round: tdRound || entry.run.round || 0,
  };

  const deduped = base.call_id ? prevSteps.filter((s) => s.call_id !== base.call_id) : prevSteps;

  entry.run = {
    ...entry.run,
    phase: nextActive.length > 0 ? 'tool' : entry.run.has_text ? 'streaming' : 'thinking',
    tool_name: nextActive.length > 0 ? nextActive[0].name || '' : '',
    round: tdRound || entry.run.round,
    max_rounds: getNumberProp(td, 'max_rounds', 0) || entry.run.max_rounds,
    tool_calls: isNumber(td?.tool_calls) ? td.tool_calls : entry.run.tool_calls,
    inner_tool_calls: isNumber(td?.inner_tool_calls)
      ? td.inner_tool_calls
      : entry.run.inner_tool_calls,
    active_tools: nextActive,
    steps: [...deduped, stepObj].slice(-40),
  };
}

function mergeEntryStreamBuffers(entry: StreamEntry, r: ActiveRunState) {
  if (isString(r.text) && (r.text.length > entry.text.length || (r.text && !entry.text))) {
    entry.text = r.text;
  }

  if (isString(r.reasoning) && r.reasoning.length > entry.reasoning.length) {
    entry.reasoning = r.reasoning;
  }

  if (Array.isArray(r.notes) && r.notes.length > entry.notes.length) {
    entry.notes = r.notes.slice();
  }
}

function shouldRevealEntry(entry: StreamEntry, hadText: boolean) {
  const { run } = entry;

  return Boolean(
    run.model ||
      (run.phase && run.phase !== 'routing') ||
      run.active_tools?.length ||
      run.steps?.length ||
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

  entry.lastSeq = Math.max(entry.lastSeq, seq);
  const wasStopping = Boolean(entry.run.stopping);
  mergeEntryStreamBuffers(entry, r);
  const hadText = Boolean(entry.text.trim());
  const nextActiveTools = Array.isArray(r.active_tools) ? r.active_tools : [];
  const nextSteps = Array.isArray(r.steps) ? r.steps : [];

  const keepActive =
    nextActiveTools.length === 0 &&
    seq === 0 &&
    entry.lastSeq > 0 &&
    Boolean(entry.run.active_tools?.length);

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

  if (shouldRevealEntry(entry, hadText)) {
    entry.routingRevealed = true;
  }

  return true;
}

export function snapshotEntry(entry: StreamEntry, focusedTopicID: string) {
  const pureRouting = isPureRoutingRun(entry);
  const focus = focusedTopicID.trim();
  const hiddenByFocus = Boolean(focus && (entry.run.topic_id || '').trim() !== focus);

  return {
    key: entry.key,
    lastSeq: entry.lastSeq,
    run: {
      ...entry.run,
      active_tools: Array.isArray(entry.run.active_tools) ? entry.run.active_tools.slice() : [],
      steps: Array.isArray(entry.run.steps) ? entry.run.steps.slice() : [],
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

export function extractSSEDetail(
  evOrDetail: CustomEvent<SSEEventDetail | undefined> | SSEEventDetail
) {
  return 'detail' in evOrDetail ? (evOrDetail.detail ?? { type: evOrDetail.type }) : evOrDetail;
}

export function readDataIDString(data: JsonObject | undefined) {
  const raw = data?.id;

  return isString(raw) ? raw : isNumber(raw) ? String(raw) : '';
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
