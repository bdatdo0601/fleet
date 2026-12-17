import { api } from '../api';
import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getObjectProp,
  getStringProp,
  isBoolean,
  isNumber,
  isString,
  type JsonObject,
  parseJsonObject,
  readJsonObject,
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
  examplesText: string;
  targetKind: string;
  targetRef: string;
  executionPolicy: string;
  transcriptMode: string;
  uiDsl: string;
  inputSchemaJson: string;
  extractFieldsJson: string;
  requiresFocusedTopic: boolean;
  requiresOngoingTopics: boolean;
  minOngoingTopics: number;
  requiresActiveRun: boolean;
  requiresLivePeers: boolean;
  requiresOnlineDevices: boolean;
  channelsCsv: string;
}

function readStringArray(obj: JsonObject, key: string) {
  const out: string[] = [];

  for (const item of getArrayProp(obj, key)) {
    if (isString(item) && item) {
      out.push(item);
    }
  }

  return out;
}

function decodeActionWhen(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const out: ComposerActionWhen = {};

  if (getBooleanProp(obj, 'requires_focused_topic')) {
    out.requires_focused_topic = true;
  }

  if (getBooleanProp(obj, 'requires_ongoing_topics')) {
    out.requires_ongoing_topics = true;
  }

  const minTopics = getNumberProp(obj, 'min_ongoing_topics');

  if (minTopics > 0) {
    out.min_ongoing_topics = minTopics;
  }

  if (getBooleanProp(obj, 'requires_active_run')) {
    out.requires_active_run = true;
  }

  if (getBooleanProp(obj, 'requires_live_peers')) {
    out.requires_live_peers = true;
  }

  if (getBooleanProp(obj, 'requires_online_devices')) {
    out.requires_online_devices = true;
  }

  const channels = readStringArray(obj, 'channels');

  if (channels.length > 0) {
    out.channels = channels;
  }

  return Object.keys(out).length > 0 ? out : undefined;
}

export function decodeComposerAction(obj: JsonObject | null) {
  if (!obj) {
    return null;
  }

  const id = getStringProp(obj, 'id');

  if (!id) {
    return null;
  }

  const examples = readStringArray(obj, 'examples');

  return {
    id,
    source: getStringProp(obj, 'source', 'custom'),
    plugin_name: getStringProp(obj, 'plugin_name') || undefined,
    enabled: getBooleanProp(obj, 'enabled'),
    label: getStringProp(obj, 'label', id),
    description: getStringProp(obj, 'description') || undefined,
    trigger: getStringProp(obj, 'trigger'),
    examples: examples.length > 0 ? examples : undefined,
    when: decodeActionWhen(getObjectProp(obj, 'when')),
    input_schema: getObjectProp(obj, 'input_schema') ?? undefined,
    extract_fields: getObjectProp(obj, 'extract_fields') ?? undefined,
    ui_dsl: getStringProp(obj, 'ui_dsl') || undefined,
    target_kind: getStringProp(obj, 'target_kind', 'builtin'),
    target_ref: getStringProp(obj, 'target_ref'),
    execution_policy: getStringProp(obj, 'execution_policy', 'confirm'),
    transcript_mode: getStringProp(obj, 'transcript_mode', 'compact_log'),
    content_sha256: getStringProp(obj, 'content_sha256') || undefined,
    approved_by: getStringProp(obj, 'approved_by') || undefined,
    created_at: getStringProp(obj, 'created_at') || undefined,
    updated_at: getStringProp(obj, 'updated_at') || undefined,
  } satisfies ComposerActionRecord;
}

function decodeTestCase(obj: JsonObject | null) {
  if (!obj) {
    return null;
  }

  const missingFields = readStringArray(obj, 'missing_fields');
  const validationErrors = readStringArray(obj, 'validation_errors');

  return {
    utterance: getStringProp(obj, 'utterance'),
    retrieved_top: getBooleanProp(obj, 'retrieved_top'),
    matched_action_id: getStringProp(obj, 'matched_action_id') || undefined,
    matched_confidence: getNumberProp(obj, 'matched_confidence') || undefined,
    stage1_passed: getBooleanProp(obj, 'stage1_passed'),
    extracted_args: getObjectProp(obj, 'extracted_args') ?? undefined,
    missing_fields: missingFields.length > 0 ? missingFields : undefined,
    validation_errors: validationErrors.length > 0 ? validationErrors : undefined,
    ui_compiled: getBooleanProp(obj, 'ui_compiled'),
    error: getStringProp(obj, 'error') || undefined,
  } satisfies ActionTestCaseResult;
}

export async function fetchActionLibrary(signal?: AbortSignal) {
  const raw = await api('GET', '/v1/assistant/composer/actions', undefined, { signal });
  const actions: ComposerActionRecord[] = [];

  for (const item of getArrayProp(raw, 'actions')) {
    const decoded = decodeComposerAction(readJsonObject(item));

    if (decoded) {
      actions.push(decoded);
    }
  }

  return {
    actions,
    decision_model: getStringProp(raw, 'decision_model'),
    extraction_model: getStringProp(raw, 'extraction_model'),
  } satisfies ActionLibraryResponse;
}

export async function fetchActionDetail(id: string) {
  const raw = await api('GET', `/v1/assistant/composer/actions/${encodeURIComponent(id)}`);
  const decoded = decodeComposerAction(getObjectProp(raw, 'action'));

  if (!decoded) {
    throw new Error(`Invalid action payload for ${id}`);
  }

  return decoded;
}

export async function saveCustomAction(id: string, body: JsonObject) {
  const raw = await api('PUT', `/v1/assistant/composer/actions/${encodeURIComponent(id)}`, body);
  const decoded = decodeComposerAction(getObjectProp(raw, 'action'));

  if (!decoded) {
    throw new Error(`Failed saving action ${id}`);
  }

  return decoded;
}

export async function setComposerActionEnabled(id: string, enabled: boolean) {
  const raw = await api('PATCH', `/v1/assistant/composer/actions/${encodeURIComponent(id)}`, {
    enabled,
  });

  const decoded = decodeComposerAction(getObjectProp(raw, 'action'));

  if (!decoded) {
    throw new Error(`Failed updating action ${id}`);
  }

  return decoded;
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

  const raw = await api(
    'POST',
    `/v1/assistant/composer/actions/${encodeURIComponent(id)}/test`,
    body
  );

  const cases: ActionTestCaseResult[] = [];

  for (const item of getArrayProp(raw, 'cases')) {
    const tc = decodeTestCase(readJsonObject(item));

    if (tc) {
      cases.push(tc);
    }
  }

  return {
    action_id: getStringProp(raw, 'action_id', id),
    all_passed: getBooleanProp(raw, 'all_passed'),
    cases,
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
    examplesText: '',
    targetKind: 'mcp',
    targetRef: '',
    executionPolicy: 'confirm',
    transcriptMode: 'compact_log',
    uiDsl: '',
    inputSchemaJson: '',
    extractFieldsJson: '',
    requiresFocusedTopic: false,
    requiresOngoingTopics: false,
    minOngoingTopics: 0,
    requiresActiveRun: false,
    requiresLivePeers: false,
    requiresOnlineDevices: false,
    channelsCsv: '',
  };

  return draft;
}

export function actionToEditorDraft(act: ComposerActionRecord, asClone = false) {
  const when = act.when ?? {};

  const draft: ActionEditorDraft = {
    id: asClone ? `custom.${act.id.replace(/^custom\./, '')}_copy` : act.id,
    label: asClone ? `${act.label} (Copy)` : act.label,
    description: act.description || '',
    enabled: act.enabled,
    trigger: act.trigger,
    examplesText: (act.examples || []).join('\n'),
    targetKind: act.target_kind,
    targetRef: act.target_ref,
    executionPolicy: act.execution_policy,
    transcriptMode: act.transcript_mode,
    uiDsl: act.ui_dsl || '',
    inputSchemaJson:
      act.input_schema && Object.keys(act.input_schema).length > 0
        ? JSON.stringify(act.input_schema, null, 2)
        : '',
    extractFieldsJson:
      act.extract_fields && Object.keys(act.extract_fields).length > 0
        ? JSON.stringify(act.extract_fields, null, 2)
        : '',
    requiresFocusedTopic: Boolean(when.requires_focused_topic),
    requiresOngoingTopics: Boolean(when.requires_ongoing_topics),
    minOngoingTopics: isNumber(when.min_ongoing_topics) ? when.min_ongoing_topics : 0,
    requiresActiveRun: Boolean(when.requires_active_run),
    requiresLivePeers: Boolean(when.requires_live_peers),
    requiresOnlineDevices: Boolean(when.requires_online_devices),
    channelsCsv: (when.channels || []).join(', '),
  };

  return draft;
}

function buildWhenPayload(draft: ActionEditorDraft) {
  const when: JsonObject = {};

  if (draft.requiresFocusedTopic) {
    when.requires_focused_topic = true;
  }

  if (draft.requiresOngoingTopics) {
    when.requires_ongoing_topics = true;
  }

  if (draft.minOngoingTopics > 0) {
    when.min_ongoing_topics = Math.floor(draft.minOngoingTopics);
  }

  if (draft.requiresActiveRun) {
    when.requires_active_run = true;
  }

  if (draft.requiresLivePeers) {
    when.requires_live_peers = true;
  }

  if (draft.requiresOnlineDevices) {
    when.requires_online_devices = true;
  }

  const channels = draft.channelsCsv
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);

  if (channels.length > 0) {
    when.channels = toJsonValue(channels);
  }

  return when;
}

function safeParseJsonObject(raw: string) {
  try {
    return parseJsonObject(raw);
  } catch {
    return null;
  }
}

export function buildActionSavePayload(draft: ActionEditorDraft) {
  const id = draft.id.trim().toLowerCase();
  const label = draft.label.trim();
  const trigger = draft.trigger.trim();
  const targetRef = draft.targetRef.trim();

  if (!(id && label && trigger && targetRef)) {
    return {
      payload: null,
      error: 'ID, label, trigger, and target ref are required.',
    };
  }

  let inputSchema: JsonObject | undefined;
  const rawSchema = draft.inputSchemaJson.trim();

  if (rawSchema) {
    const parsed = safeParseJsonObject(rawSchema);

    if (!parsed) {
      return { payload: null, error: 'Input Schema must be a valid JSON object.' };
    }

    inputSchema = parsed;
  }

  let extractFields: JsonObject | undefined;
  const rawExtract = draft.extractFieldsJson.trim();

  if (rawExtract) {
    const parsed = safeParseJsonObject(rawExtract);

    if (!parsed) {
      return { payload: null, error: 'Extract Fields must be a valid JSON object.' };
    }

    extractFields = parsed;
  }

  const examples = draft.examplesText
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
    target_kind: draft.targetKind.trim() || 'mcp',
    target_ref: targetRef,
    execution_policy: draft.executionPolicy.trim() || 'confirm',
    transcript_mode: draft.transcriptMode.trim() || 'compact_log',
    ui_dsl: draft.uiDsl.trim(),
  };

  if (inputSchema) {
    payload.input_schema = inputSchema;
  }

  if (extractFields) {
    payload.extract_fields = extractFields;
  }

  return { payload, error: '' };
}
