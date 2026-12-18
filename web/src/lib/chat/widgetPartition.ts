import {
  getArrayProp,
  getBooleanProp,
  getStringProp,
  isBoolean,
  isJsonArray,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonObject,
  parseJsonValue,
} from '../decode';
import type { ChatTopic, ChatWidget } from '../types';
import type { MCPOAuthCardData } from './oauth';
import type { TopicRecord } from './topics';
import type { SandboxRunData, SandboxRunEntry, ToolStep } from './work';

export type TopicLike = TopicRecord | ChatTopic;

export interface SandboxRunPayload extends SandboxRunData {
  new_files?: string[];
  tools_used?: string[];
  contacted_hosts?: string[];
  internet?: boolean;
}

export interface DirectActionMeta {
  action_id?: string;
  label?: string;
  session_id?: string;
}

export interface WidgetEntry {
  widget: ChatWidget;
  index: number;
  kind: string;
  data: JsonValue;
}

export interface WorkAccumulator {
  workSteps: ToolStep[];
  workTopCalls: number;
  workInnerCalls: number;
  hasWorkTopCalls: boolean;
  hasWorkInnerCalls: boolean;
  workSandboxRuns: SandboxRunEntry[];
  workReasoning: string;
  workNotes: string[];
  directActionMeta?: DirectActionMeta;
  otherWidgets: WidgetEntry[];
}

export interface WorkAggregation {
  workSteps: ToolStep[];
  workTopCalls: number | undefined;
  workInnerCalls: number | undefined;
  workSandboxRuns: SandboxRunEntry[];
  workReasoning: string;
  workNotes: string[];
  hasWork: boolean;
  directActionMeta?: DirectActionMeta;
  otherWidgets: WidgetEntry[];
}

export function topicIdOf(top: TopicLike | null | undefined) {
  if (!top) {
    return '';
  }

  const tid = 'topic_id' in top ? top.topic_id || '' : '';

  return (top.id || tid).trim();
}

export function parseWidgetData(rawData: JsonValue | undefined, kind: string) {
  const initial = rawData ?? {};

  if (isString(initial) && kind !== 'markdown') {
    try {
      const parsed = parseJsonValue(initial);

      if (isJsonObject(parsed) || isJsonArray(parsed)) {
        return parsed;
      }
    } catch {
      if (kind === 'mcp_oauth') {
        return { server: initial } satisfies JsonValue;
      }
    }
  }

  return initial;
}

export function decodeToolStep(item: JsonObject) {
  return {
    call_id: getStringProp(item, 'call_id') || undefined,
    name: getStringProp(item, 'name') || undefined,
    summary: getStringProp(item, 'summary') || undefined,
    args_preview: getStringProp(item, 'args_preview') || undefined,
    output_preview: getStringProp(item, 'output_preview') || undefined,
    status: getStringProp(item, 'status') || undefined,
    error: getStringProp(item, 'error') || undefined,
    duration_ms: isNumber(item.duration_ms) ? item.duration_ms : undefined,
    started_at: getStringProp(item, 'started_at') || undefined,
    inner: isBoolean(item.inner) ? item.inner : undefined,
  } satisfies ToolStep;
}

export function decodeToolSteps(rawSteps: JsonValue[]) {
  const out: ToolStep[] = [];

  for (const item of rawSteps) {
    if (isJsonObject(item)) {
      out.push(decodeToolStep(item));
    }
  }

  return out;
}

export function readStringArrayProp(obj: JsonObject, key: string) {
  const out: string[] = [];

  for (const item of getArrayProp(obj, key)) {
    if (isString(item)) {
      out.push(item);
    }
  }

  return out;
}

export function decodeSandboxRunPayload(obj: JsonObject) {
  return {
    lang: getStringProp(obj, 'lang') || undefined,
    exit_code: isNumber(obj.exit_code) ? obj.exit_code : undefined,
    duration_ms: isNumber(obj.duration_ms) ? obj.duration_ms : undefined,
    tool_calls: isNumber(obj.tool_calls) ? obj.tool_calls : undefined,
    code: getStringProp(obj, 'code') || undefined,
    stdout: getStringProp(obj, 'stdout') || undefined,
    stderr: getStringProp(obj, 'stderr') || undefined,
    new_files: readStringArrayProp(obj, 'new_files'),
    tools_used: readStringArrayProp(obj, 'tools_used'),
    contacted_hosts: readStringArrayProp(obj, 'contacted_hosts'),
    internet: getBooleanProp(obj, 'internet'),
  } satisfies SandboxRunPayload;
}

export function decodeMCPOAuthData(obj: JsonObject) {
  return {
    server: getStringProp(obj, 'server') || undefined,
    name: getStringProp(obj, 'name') || undefined,
    server_name: getStringProp(obj, 'server_name') || undefined,
    provider: getStringProp(obj, 'provider') || undefined,
    scopes: readStringArrayProp(obj, 'scopes'),
    redirect_uri: getStringProp(obj, 'redirect_uri') || undefined,
    cli_command: getStringProp(obj, 'cli_command') || undefined,
    authorized: isBoolean(obj.authorized) ? obj.authorized : undefined,
    url: getStringProp(obj, 'url') || undefined,
    expires_at: getStringProp(obj, 'expires_at') || undefined,
  } satisfies MCPOAuthCardData;
}

export function asSafeHref(raw: JsonValue | undefined) {
  const s = isString(raw) ? raw.trim() : '';

  if (!s) {
    return '';
  }

  if (s.startsWith('/') && !s.startsWith('//')) {
    return s;
  }

  try {
    const u = new URL(s);

    if (u.protocol === 'https:' || u.protocol === 'http:') {
      return u.toString();
    }
  } catch {
    return '';
  }

  return '';
}

function decodeWidgetJson(rawData: JsonValue | undefined) {
  const val = rawData ?? {};

  if (isString(val)) {
    try {
      const parsed = parseJsonObject(val);

      if (parsed) {
        return parsed satisfies JsonValue;
      }
    } catch {
      return val satisfies JsonValue;
    }
  }

  return val;
}

function appendReasoning(acc: WorkAccumulator, text: string) {
  if (text.trim()) {
    acc.workReasoning = acc.workReasoning ? `${acc.workReasoning}\n\n${text}` : text;
  }
}

function collectWidgetNotes(rec: JsonObject) {
  const noteStrings: string[] = [];

  for (const n of getArrayProp(rec, 'notes')) {
    if (isString(n)) {
      noteStrings.push(n);
    } else if (isNumber(n) || isBoolean(n)) {
      noteStrings.push(String(n));
    }
  }

  return noteStrings;
}

function collectToolStepsWidget(acc: WorkAccumulator, wData: JsonValue) {
  const rec = isJsonObject(wData) ? wData : null;

  if (!rec) {
    return;
  }

  const decodedSteps = decodeToolSteps(getArrayProp(rec, 'steps'));

  if (decodedSteps.length > 0) {
    acc.workSteps = acc.workSteps.concat(decodedSteps);
  }

  if (isNumber(rec.tool_calls)) {
    acc.workTopCalls += rec.tool_calls;
    acc.hasWorkTopCalls = true;
  } else {
    acc.workTopCalls += decodedSteps.filter((s) => !s.inner).length;
  }

  if (isNumber(rec.inner_tool_calls)) {
    acc.workInnerCalls += rec.inner_tool_calls;
    acc.hasWorkInnerCalls = true;
  } else {
    acc.workInnerCalls += decodedSteps.filter((s) => Boolean(s.inner)).length;
  }

  appendReasoning(acc, getStringProp(rec, 'reasoning'));
  const noteStrings = collectWidgetNotes(rec);

  if (noteStrings.length > 0) {
    acc.workNotes = acc.workNotes.concat(noteStrings);
  }
}

function collectReasoningWidget(acc: WorkAccumulator, wData: JsonValue) {
  const rText = isString(wData)
    ? wData
    : isJsonObject(wData)
      ? getStringProp(wData, 'text') || getStringProp(wData, 'reasoning')
      : '';

  appendReasoning(acc, rText);
}

function processWidgetItem(acc: WorkAccumulator, w: ChatWidget, wi: number, userMsg: boolean) {
  const wKind = (w.kind || '').toLowerCase();
  const wData = decodeWidgetJson(w.data);

  if (!userMsg && wKind === 'tool_steps') {
    collectToolStepsWidget(acc, wData);

    return;
  }

  if (!userMsg && wKind === 'sandbox_run' && isJsonObject(wData)) {
    acc.workSandboxRuns.push({
      data: decodeSandboxRunPayload(wData),
      title: w.title || '',
    });

    return;
  }

  if (!userMsg && wKind === 'reasoning') {
    collectReasoningWidget(acc, wData);

    return;
  }

  if (!userMsg && wKind === 'direct_action') {
    if (isJsonObject(wData)) {
      acc.directActionMeta = {
        action_id: getStringProp(wData, 'action_id') || undefined,
        label: getStringProp(wData, 'label') || undefined,
        session_id: getStringProp(wData, 'session_id') || undefined,
      };
    }

    return;
  }

  acc.otherWidgets.push({
    widget: w,
    index: wi,
    kind: wKind,
    data: parseWidgetData(w.data, wKind),
  });
}

export function partitionMessageWidgets(widgetsList: ChatWidget[], userMsg: boolean) {
  const acc: WorkAccumulator = {
    workSteps: [],
    workTopCalls: 0,
    workInnerCalls: 0,
    hasWorkTopCalls: false,
    hasWorkInnerCalls: false,
    workSandboxRuns: [],
    workReasoning: '',
    workNotes: [],
    otherWidgets: [],
  };

  for (let wi = 0; wi < widgetsList.length; wi++) {
    processWidgetItem(acc, widgetsList[wi], wi, userMsg);
  }

  const hasWork =
    !userMsg &&
    (acc.workSteps.length > 0 ||
      acc.workSandboxRuns.length > 0 ||
      acc.workReasoning.trim().length > 0 ||
      acc.workNotes.length > 0);

  return {
    workSteps: acc.workSteps,
    workTopCalls: acc.hasWorkTopCalls ? acc.workTopCalls : undefined,
    workInnerCalls: acc.hasWorkInnerCalls ? acc.workInnerCalls : undefined,
    workSandboxRuns: acc.workSandboxRuns,
    workReasoning: acc.workReasoning,
    workNotes: acc.workNotes,
    hasWork,
    directActionMeta: acc.directActionMeta,
    otherWidgets: acc.otherWidgets,
  } satisfies WorkAggregation;
}
