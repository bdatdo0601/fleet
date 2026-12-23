import { api } from '../api';
import type { JsonObject } from '../decode';
import type { ComposerFastPathHint, ComposerSpawnPrefill } from './composerAssistTypes';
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
  briefing_id?: string;
  force_confirm?: boolean;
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
  briefing_id?: string;
  force_confirm?: boolean;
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
  const raw = await api<Partial<ComposerActionPrepareResponse>>(
    'POST',
    '/v1/assistant/composer/actions/prepare',
    buildActionRequestBody(req)
  );

  return {
    ...raw,
    action_id: raw.action_id || req.action_id,
    label: raw.label || req.action_id,
    execution_policy: raw.execution_policy || 'confirm',
    target_kind: raw.target_kind || 'builtin',
    args: raw.args ?? {},
    ready: Boolean(raw.ready),
    requires_confirm: Boolean(raw.requires_confirm),
    ui_surface: raw.ui_surface?.data
      ? { ...raw.ui_surface, kind: raw.ui_surface.kind || 'a2ui' }
      : undefined,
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

  const raw = await api<Partial<ComposerActionExecuteResponse>>(
    'POST',
    '/v1/assistant/composer/actions/execute',
    body
  );

  return {
    ...raw,
    handled: Boolean(raw.handled),
    status: raw.status || 'fallback',
    action_id: raw.action_id || req.action_id,
    ui_surface: raw.ui_surface?.data
      ? { ...raw.ui_surface, kind: raw.ui_surface.kind || 'a2ui' }
      : undefined,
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
