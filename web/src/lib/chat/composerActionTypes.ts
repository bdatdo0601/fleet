import { api } from '../api';
import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getObjectProp,
  getStringProp,
  isString,
  type JsonObject,
} from '../decode';
import {
  type ComposerFastPathHint,
  type ComposerSpawnPrefill,
  decodeSpawnPrefill,
} from './composerAssistTypes';
import type { ComposerDraftState } from './composerMedia';

export type SubmitPhase = 'idle' | 'preparing' | 'executing' | 'sending';

export type ComposerActionExecuteStatus =
  | 'executed'
  | 'needs_input'
  | 'needs_confirm'
  | 'client_action'
  | 'fallback';

export interface ComposerActionUISurface {
  kind: string;
  title?: string;
  summary?: string;
  data: JsonObject;
}

export interface ComposerActionPrepareRequest {
  action_id: string;
  channel: string;
  topic_id?: string;
  focused_topic_id?: string;
  reply_to_id?: number;
  content: string;
  args?: JsonObject;
  timezone?: string;
}

export interface ComposerActionPrepareResponse {
  action_id: string;
  label: string;
  description?: string;
  execution_policy: string;
  target_kind: string;
  args: JsonObject;
  missing_fields?: string[];
  ready: boolean;
  requires_confirm: boolean;
  reason?: string;
  ui_surface?: ComposerActionUISurface;
}

export interface ComposerActionExecuteRequest {
  action_id: string;
  channel: string;
  topic_id?: string;
  focused_topic_id?: string;
  reply_to_id?: number;
  force_new_topic?: boolean;
  content: string;
  args?: JsonObject;
  skip_extract?: boolean;
  confirmed?: boolean;
  timezone?: string;
}

export interface ComposerActionExecuteResponse {
  handled: boolean;
  status: ComposerActionExecuteStatus;
  action_id: string;
  label?: string;
  fallback?: string;
  reason?: string;
  summary?: string;
  toast_only?: boolean;
  topic_id?: string;
  client_command?: string;
  args?: JsonObject;
  missing_fields?: string[];
  ui_surface?: ComposerActionUISurface;
  modal_prefill?: ComposerSpawnPrefill;
  event_seq?: number;
}

export interface ComposerActionPopoverState {
  actionId: string;
  label: string;
  description?: string;
  reason?: string;
  mode: 'input' | 'confirm' | 'form';
  args: JsonObject;
  uiSurface: ComposerActionUISurface;
  draft: ComposerDraftState;
  fastPath?: ComposerFastPathHint;
}

function readStringArrayProp(obj: JsonObject, key: string) {
  const out: string[] = [];

  for (const item of getArrayProp(obj, key)) {
    if (isString(item) && item) {
      out.push(item);
    }
  }

  return out;
}

function decodeUISurface(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const data = getObjectProp(obj, 'data');

  if (!data) {
    return undefined;
  }

  return {
    kind: getStringProp(obj, 'kind', 'a2ui'),
    title: getStringProp(obj, 'title') || undefined,
    summary: getStringProp(obj, 'summary') || undefined,
    data,
  } satisfies ComposerActionUISurface;
}

function normalizeExecuteStatus(raw: string) {
  if (
    raw === 'executed' ||
    raw === 'needs_input' ||
    raw === 'needs_confirm' ||
    raw === 'client_action'
  ) {
    return raw satisfies ComposerActionExecuteStatus;
  }

  return 'fallback' satisfies ComposerActionExecuteStatus;
}

export function slotArgsFromFastPath(fp: ComposerFastPathHint) {
  const out: JsonObject = {};

  if (fp.device) {
    out.device = fp.device;
  }

  if (fp.harness) {
    out.harness = fp.harness;
  }

  if (fp.repo_path) {
    out.repo_path = fp.repo_path;
  }

  if (fp.peer_session_id) {
    out.peer_session_id = fp.peer_session_id;
  }

  if (fp.merge_target_topic_id) {
    out.merge_target_topic_id = fp.merge_target_topic_id;
  }

  return out satisfies JsonObject;
}

function buildActionRequestBody(req: ComposerActionPrepareRequest | ComposerActionExecuteRequest) {
  const body: JsonObject = {
    action_id: req.action_id,
    channel: req.channel,
    content: req.content,
  };

  if (req.topic_id) {
    body.topic_id = req.topic_id;
  }

  if (req.focused_topic_id) {
    body.focused_topic_id = req.focused_topic_id;
  }

  if (req.reply_to_id && req.reply_to_id > 0) {
    body.reply_to_id = req.reply_to_id;
  }

  if (req.args) {
    body.args = req.args;
  }

  if (req.timezone) {
    body.timezone = req.timezone;
  }

  return body;
}

export async function prepareComposerAction(req: ComposerActionPrepareRequest) {
  const raw = await api(
    'POST',
    '/v1/assistant/composer/actions/prepare',
    buildActionRequestBody(req)
  );

  return {
    action_id: getStringProp(raw, 'action_id', req.action_id),
    label: getStringProp(raw, 'label', req.action_id),
    description: getStringProp(raw, 'description') || undefined,
    execution_policy: getStringProp(raw, 'execution_policy', 'confirm'),
    target_kind: getStringProp(raw, 'target_kind', 'builtin'),
    args: getObjectProp(raw, 'args') ?? {},
    missing_fields: readStringArrayProp(raw, 'missing_fields'),
    ready: getBooleanProp(raw, 'ready'),
    requires_confirm: getBooleanProp(raw, 'requires_confirm'),
    reason: getStringProp(raw, 'reason') || undefined,
    ui_surface: decodeUISurface(getObjectProp(raw, 'ui_surface')),
  } satisfies ComposerActionPrepareResponse;
}

export async function executeComposerAction(req: ComposerActionExecuteRequest) {
  const body = buildActionRequestBody(req);

  if (req.force_new_topic) {
    body.force_new_topic = true;
  }

  if (req.skip_extract) {
    body.skip_extract = true;
  }

  if (req.confirmed) {
    body.confirmed = true;
  }

  const raw = await api('POST', '/v1/assistant/composer/actions/execute', body);
  const missingFields = readStringArrayProp(raw, 'missing_fields');

  return {
    handled: getBooleanProp(raw, 'handled'),
    status: normalizeExecuteStatus(getStringProp(raw, 'status', 'fallback')),
    action_id: getStringProp(raw, 'action_id', req.action_id),
    label: getStringProp(raw, 'label') || undefined,
    fallback: getStringProp(raw, 'fallback') || undefined,
    reason: getStringProp(raw, 'reason') || undefined,
    summary: getStringProp(raw, 'summary') || undefined,
    toast_only: getBooleanProp(raw, 'toast_only') || undefined,
    topic_id: getStringProp(raw, 'topic_id') || undefined,
    client_command: getStringProp(raw, 'client_command') || undefined,
    args: getObjectProp(raw, 'args') ?? undefined,
    missing_fields: missingFields.length > 0 ? missingFields : undefined,
    ui_surface: decodeUISurface(getObjectProp(raw, 'ui_surface')),
    modal_prefill: decodeSpawnPrefill(getObjectProp(raw, 'modal_prefill')),
    event_seq: getNumberProp(raw, 'event_seq') || undefined,
  } satisfies ComposerActionExecuteResponse;
}

export function actionPopoverFromPrepareResponse(
  res: ComposerActionPrepareResponse,
  draft: ComposerDraftState,
  fastPath?: ComposerFastPathHint
) {
  if (!res.ui_surface) {
    return null;
  }

  const mode = res.requires_confirm ? 'confirm' : res.missing_fields?.length ? 'input' : 'form';

  return {
    actionId: res.action_id,
    label: res.label,
    description: res.description,
    reason: res.reason,
    mode,
    args: res.args,
    uiSurface: res.ui_surface,
    draft,
    fastPath,
  } satisfies ComposerActionPopoverState;
}

export function actionPopoverFromExecuteResponse(
  res: ComposerActionExecuteResponse,
  draft: ComposerDraftState,
  fastPath?: ComposerFastPathHint
) {
  if (!res.ui_surface) {
    return null;
  }

  return {
    actionId: res.action_id,
    label: res.label || fastPath?.label || res.action_id,
    reason: res.reason,
    mode: res.status === 'needs_confirm' ? 'confirm' : 'input',
    args: res.args ?? {},
    uiSurface: res.ui_surface,
    draft,
    fastPath,
  } satisfies ComposerActionPopoverState;
}
