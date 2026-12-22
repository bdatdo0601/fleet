import { api } from '../api';
import {
  getObjectProp,
  isBoolean,
  isNumber,
  type JsonObject,
  safeParseJsonObject,
  toJsonValue,
} from '../decode';

export type ActionSourceFilter = 'all' | 'builtin' | 'plugin' | 'custom';

export interface ComposerActionWhen {
  requires_focused_topic?: boolean;
  requires_ongoing_topics?: boolean;
  min_ongoing_topics?: number;
  requires_active_run?: boolean;
  requires_live_peers?: boolean;
  requires_online_devices?: boolean;
  channels?: string[];
}

export interface ComposerActionRecord {
  id: string;
  source: string;
  plugin_name?: string;
  enabled: boolean;
  label: string;
  description?: string;
  trigger: string;
  examples?: string[];
  when?: ComposerActionWhen;
  input_schema?: JsonObject;
  extract_fields?: JsonObject;
  ui_dsl?: string;
  target_kind: string;
  target_ref: string;
  execution_policy: string;
  transcript_mode: string;
  content_sha256?: string;
  approved_by?: string;
  created_at?: string;
  updated_at?: string;
}

export interface ActionLibraryResponse {
  actions: ComposerActionRecord[];
  decision_model: string;
  extraction_model: string;
}

export interface ActionTestCaseResult {
  utterance: string;
  retrieved_top: boolean;
  matched_action_id?: string;
  matched_confidence?: number;
  stage1_passed: boolean;
  extracted_args?: JsonObject;
  missing_fields?: string[];
  validation_errors?: string[];
  ui_compiled: boolean;
  error?: string;
}

export interface ActionTestResponse {
  action_id: string;
  all_passed: boolean;
  cases: ActionTestCaseResult[];
}

export interface ActionEditorDraft {
  id: string;
  label: string;
  description: string;
  enabled: boolean;
  trigger: string;
  examples_text: string;
  target_kind: string;
  target_ref: string;
  execution_policy: string;
  transcript_mode: string;
  ui_dsl: string;
  input_schema_json: string;
  extract_fields_json: string;
  requires_focused_topic: boolean;
  requires_ongoing_topics: boolean;
  min_ongoing_topics: number;
  requires_active_run: boolean;
  requires_live_peers: boolean;
  requires_online_devices: boolean;
  channels_csv: string;
}

export async function fetchActionLibrary(signal?: AbortSignal) {
  const res = await api<Partial<ActionLibraryResponse>>(
    'GET',
    '/v1/assistant/composer/actions',
    undefined,
    { signal }
  );

  return {
    actions: Array.isArray(res.actions) ? res.actions : [],
    decision_model: res.decision_model || '',
    extraction_model: res.extraction_model || '',
  } satisfies ActionLibraryResponse;
}

export async function saveCustomAction(id: string, body: JsonObject) {
  const res = await api<{ action?: ComposerActionRecord }>(
    'PUT',
    `/v1/assistant/composer/actions/${encodeURIComponent(id)}`,
    body
  );

  if (!res.action?.id) {
    throw new Error(`Failed saving action ${id}`);
  }

  return res.action;
}

export async function setComposerActionEnabled(id: string, enabled: boolean) {
  const res = await api<{ action?: ComposerActionRecord }>(
    'PATCH',
    `/v1/assistant/composer/actions/${encodeURIComponent(id)}`,
    { enabled }
  );

  if (!res.action?.id) {
    throw new Error(`Failed updating action ${id}`);
  }

  return res.action;
}

export async function deleteCustomAction(id: string) {
  await api('DELETE', `/v1/assistant/composer/actions/${encodeURIComponent(id)}`);
}

export async function runComposerActionTest(
  id: string,
  utterances: string[],
  channel = 'general',
  focusedTopicId = ''
) {
  const body: JsonObject = {
    utterances: toJsonValue(utterances),
    channel,
  };

  if (focusedTopicId) {
    body.focused_topic_id = focusedTopicId;
  }

  const res = await api<Partial<ActionTestResponse>>(
    'POST',
    `/v1/assistant/composer/actions/${encodeURIComponent(id)}/test`,
    body
  );

  return {
    action_id: res.action_id || id,
    all_passed: Boolean(res.all_passed),
    cases: Array.isArray(res.cases) ? res.cases : [],
  } satisfies ActionTestResponse;
}

export function actionHasForm(act: ComposerActionRecord) {
  if ((act.ui_dsl || '').trim()) {
    return true;
  }

  const props = act.input_schema ? getObjectProp(act.input_schema, 'properties') : null;

  return Boolean(props && Object.keys(props).length > 0);
}

export function countActionsBySource(actions: readonly ComposerActionRecord[]) {
  let builtin = 0;
  let plugin = 0;
  let custom = 0;

  for (const act of actions) {
    if (act.source === 'builtin') {
      builtin += 1;
    } else if (act.source === 'plugin') {
      plugin += 1;
    } else {
      custom += 1;
    }
  }

  return { all: actions.length, builtin, plugin, custom };
}

export function filterComposerActions(
  actions: readonly ComposerActionRecord[],
  source: ActionSourceFilter,
  query: string
) {
  const q = query.trim().toLowerCase();

  return actions.filter((act) => {
    if (source !== 'all' && act.source !== source) {
      return false;
    }

    if (!q) {
      return true;
    }

    const haystack = [
      act.id,
      act.label,
      act.description || '',
      act.trigger,
      act.plugin_name || '',
      act.target_kind,
      act.target_ref,
      ...(act.examples || []),
    ]
      .join('\n')
      .toLowerCase();

    return haystack.includes(q);
  });
}

export function createEmptyActionDraft() {
  const draft: ActionEditorDraft = {
    id: '',
    label: '',
    description: '',
    enabled: true,
    trigger: '',
    examples_text: '',
    target_kind: 'mcp',
    target_ref: '',
    execution_policy: 'confirm',
    transcript_mode: 'compact_log',
    ui_dsl: '',
    input_schema_json: '',
    extract_fields_json: '',
    requires_focused_topic: false,
    requires_ongoing_topics: false,
    min_ongoing_topics: 0,
    requires_active_run: false,
    requires_live_peers: false,
    requires_online_devices: false,
    channels_csv: '',
  };

  return draft;
}

function formatOptionalJson(obj: JsonObject | undefined) {
  return obj && Object.keys(obj).length > 0 ? JSON.stringify(obj, null, 2) : '';
}

export function actionToEditorDraft(act: ComposerActionRecord, asClone = false) {
  const when = act.when ?? {};

  return {
    id: asClone ? `custom.${act.id.replace(/^custom\./, '')}_copy` : act.id,
    label: asClone ? `${act.label} (Copy)` : act.label,
    description: act.description || '',
    enabled: act.enabled,
    trigger: act.trigger,
    examples_text: (act.examples || []).join('\n'),
    target_kind: act.target_kind,
    target_ref: act.target_ref,
    execution_policy: act.execution_policy,
    transcript_mode: act.transcript_mode,
    ui_dsl: act.ui_dsl || '',
    input_schema_json: formatOptionalJson(act.input_schema),
    extract_fields_json: formatOptionalJson(act.extract_fields),
    requires_focused_topic: Boolean(when.requires_focused_topic),
    requires_ongoing_topics: Boolean(when.requires_ongoing_topics),
    min_ongoing_topics: isNumber(when.min_ongoing_topics) ? when.min_ongoing_topics : 0,
    requires_active_run: Boolean(when.requires_active_run),
    requires_live_peers: Boolean(when.requires_live_peers),
    requires_online_devices: Boolean(when.requires_online_devices),
    channels_csv: (when.channels || []).join(', '),
  } satisfies ActionEditorDraft;
}

const WHEN_BOOL_KEYS = [
  'requires_focused_topic',
  'requires_ongoing_topics',
  'requires_active_run',
  'requires_live_peers',
  'requires_online_devices',
] as const;

function buildWhenPayload(draft: ActionEditorDraft) {
  const when: JsonObject = {};

  for (const key of WHEN_BOOL_KEYS) {
    if (draft[key]) {
      when[key] = true;
    }
  }

  if (draft.min_ongoing_topics > 0) {
    when.min_ongoing_topics = Math.floor(draft.min_ongoing_topics);
  }

  const channels = draft.channels_csv
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);

  if (channels.length > 0) {
    when.channels = toJsonValue(channels);
  }

  return when;
}

function parseOptionalJsonField(raw: string, label: string) {
  const trimmed = raw.trim();

  if (!trimmed) {
    return { value: undefined, error: '' };
  }

  const parsed = safeParseJsonObject(trimmed);

  if (!parsed) {
    return { value: undefined, error: `${label} must be a valid JSON object.` };
  }

  return { value: parsed, error: '' };
}

export function buildActionSavePayload(draft: ActionEditorDraft) {
  const id = draft.id.trim().toLowerCase();
  const label = draft.label.trim();
  const trigger = draft.trigger.trim();
  const target_ref = draft.target_ref.trim();

  if (!(id && label && trigger && target_ref)) {
    return { payload: null, error: 'ID, label, trigger, and target ref are required.' };
  }

  const inputSchema = parseOptionalJsonField(draft.input_schema_json, 'Input Schema');

  if (inputSchema.error) {
    return { payload: null, error: inputSchema.error };
  }

  const extractFields = parseOptionalJsonField(draft.extract_fields_json, 'Extract Fields');

  if (extractFields.error) {
    return { payload: null, error: extractFields.error };
  }

  const examples = draft.examples_text
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean);

  const payload: JsonObject = {
    id,
    label,
    description: draft.description.trim(),
    enabled: isBoolean(draft.enabled) ? draft.enabled : true,
    trigger,
    examples: toJsonValue(examples),
    when: buildWhenPayload(draft),
    target_kind: draft.target_kind.trim() || 'mcp',
    target_ref,
    execution_policy: draft.execution_policy.trim() || 'confirm',
    transcript_mode: draft.transcript_mode.trim() || 'compact_log',
    ui_dsl: draft.ui_dsl.trim(),
  };

  if (inputSchema.value) {
    payload.input_schema = inputSchema.value;
  }

  if (extractFields.value) {
    payload.extract_fields = extractFields.value;
  }

  return { payload, error: '' };
}
