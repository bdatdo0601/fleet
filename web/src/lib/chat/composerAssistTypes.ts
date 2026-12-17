import { api } from '../api';
import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getObjectProp,
  getStringProp,
  isJsonObject,
  isString,
  type JsonObject,
  toJsonValue,
} from '../decode';
import type { ChatMessage } from '../types';

export interface ComposerTopicPrediction {
  mode: 'existing' | 'new' | 'briefing' | 'split';
  topic_id?: string;
  topic_slug?: string;
  topic_title?: string;
  briefing_digest_id?: string;
  briefing_title?: string;
  confidence?: number;
  referenced_topic_ids?: string[];
  is_compound_split?: boolean;
  compound_prob?: number;
}

export interface ComposerModelTierHint {
  frontier_prob: number;
  recommended_tier: 'balanced' | 'frontier';
  borderline?: boolean;
  gate_prob: number;
  frontier_model?: string;
  balanced_model?: string;
}

export interface ComposerDeliveryHint {
  mode: 'steer' | 'queue' | 'cancel_replace';
  confidence?: number;
}

export interface ComposerFastPathHint {
  kind: string;
  action_id?: string;
  source?: string;
  target_kind?: string;
  execution_policy?: string;
  has_form?: boolean;
  confidence?: number;
  auto_execute?: boolean;
  label: string;
  device?: string;
  harness?: string;
  repo_path?: string;
  peer_session_id?: string;
  peer_handle?: string;
  merge_target_topic_id?: string;
  merge_target_slug?: string;
  slash_command?: string;
}

export interface ComposerOption {
  label: string;
  value: string;
}

export interface ComposerNudge {
  kind: string;
  label: string;
  detail?: string;
  target_channel?: string;
  options?: ComposerOption[];
  confidence?: number;
}

export interface ComposerAssistResponse {
  enabled: boolean;
  topic?: ComposerTopicPrediction;
  model_tier?: ComposerModelTierHint;
  delivery?: ComposerDeliveryHint;
  fast_path?: ComposerFastPathHint;
  nudges?: ComposerNudge[];
  warmed_mcp_servers?: string[];
}

export interface ComposerSpawnPrefill {
  device?: string;
  harness?: string;
  repo_path?: string;
  prompt?: string;
}

export interface ComposerFastPathResult {
  handled: boolean;
  kind: string;
  fallback?: string;
  reason?: string;
  summary?: string;
  topic_id?: string;
  message?: ChatMessage;
  assistant_message?: ChatMessage;
  modal_prefill?: ComposerSpawnPrefill;
  event_seq?: number;
}

export interface ComposerAssistTopicOverride {
  mode: 'existing' | 'new' | 'briefing' | 'split';
  topicId?: string;
  topicSlug?: string;
  topicTitle?: string;
  briefingDigestId?: string;
  briefingTitle?: string;
}

export interface ComposerAssistSlotOverrides {
  device?: string;
  repoPath?: string;
  peerSessionId?: string;
  peerHandle?: string;
}

export interface ComposerAssistSendOverrides {
  topicId?: string;
  forceNewTopic?: boolean;
  briefingDigestId?: string;
  splitCompound?: boolean;
  referencedTopicIds?: string[];
  precomputedFrontierProb?: number;
  modelOverride?: string;
  cancelBeforeSend?: boolean;
  fastPath?: ComposerFastPathHint;
}

export interface ComposerAssistState {
  loading: boolean;
  response: ComposerAssistResponse | null;
  topicOverride: ComposerAssistTopicOverride | null;
  modelTierOverride: 'balanced' | 'frontier' | null;
  fastPathDismissed: boolean;
  slotOverrides: ComposerAssistSlotOverrides;
}

export interface ComposerAssistScheduleInput {
  channel: string;
  draft: string;
  focusedTopicId: string;
  replyToId: number;
  pendingFileCount: number;
  pendingFileNames: string[];
  hasActiveRun: boolean;
  canSteerActiveRun: boolean;
  activeRunHeadline: string;
  selectedModel: string;
  sandboxMode: string;
  locationActive: boolean;
  hasVaultGrant: boolean;
  isEventsFeed?: boolean;
}

const SECRET_PATTERNS = [
  /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/,
  /\bsk-(?:proj-|live-|test-|ant-|or-v1-)?[A-Za-z0-9_-]{18,}\b/,
  /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b/,
  /\bxox[bp]-[A-Za-z0-9-]{14,}\b/,
];

export function hasLikelySecretText(text: string) {
  for (const re of SECRET_PATTERNS) {
    if (re.test(text)) {
      return true;
    }
  }

  return false;
}

function readStringArray(obj: JsonObject, key: string) {
  const raw = getArrayProp(obj, key);
  const out: string[] = [];

  for (const item of raw) {
    if (isString(item) && item) {
      out.push(item);
    }
  }

  return out;
}

function decodeTopicPrediction(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const rawMode = getStringProp(obj, 'mode', 'new');

  const mode =
    rawMode === 'existing' || rawMode === 'briefing' || rawMode === 'split' ? rawMode : 'new';

  return {
    mode,
    topic_id: getStringProp(obj, 'topic_id') || undefined,
    topic_slug: getStringProp(obj, 'topic_slug') || undefined,
    topic_title: getStringProp(obj, 'topic_title') || undefined,
    briefing_digest_id: getStringProp(obj, 'briefing_digest_id') || undefined,
    briefing_title: getStringProp(obj, 'briefing_title') || undefined,
    confidence: getNumberProp(obj, 'confidence') || undefined,
    referenced_topic_ids: readStringArray(obj, 'referenced_topic_ids'),
    is_compound_split: getBooleanProp(obj, 'is_compound_split') || undefined,
    compound_prob: getNumberProp(obj, 'compound_prob') || undefined,
  } satisfies ComposerTopicPrediction;
}

function decodeModelTierHint(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const rawTier = getStringProp(obj, 'recommended_tier', 'balanced');

  return {
    frontier_prob: getNumberProp(obj, 'frontier_prob'),
    recommended_tier: rawTier === 'frontier' ? 'frontier' : 'balanced',
    borderline: getBooleanProp(obj, 'borderline') || undefined,
    gate_prob: getNumberProp(obj, 'gate_prob', 0.8),
    frontier_model: getStringProp(obj, 'frontier_model') || undefined,
    balanced_model: getStringProp(obj, 'balanced_model') || undefined,
  } satisfies ComposerModelTierHint;
}

function decodeDeliveryHint(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const raw = getStringProp(obj, 'mode', 'steer');
  const mode = raw === 'queue' || raw === 'cancel_replace' ? raw : 'steer';

  return {
    mode,
    confidence: getNumberProp(obj, 'confidence') || undefined,
  } satisfies ComposerDeliveryHint;
}

function decodeFastPathTargetMeta(obj: JsonObject) {
  return {
    action_id: getStringProp(obj, 'action_id') || undefined,
    source: getStringProp(obj, 'source') || undefined,
    target_kind: getStringProp(obj, 'target_kind') || undefined,
    execution_policy: getStringProp(obj, 'execution_policy') || undefined,
    has_form: getBooleanProp(obj, 'has_form') || undefined,
  };
}

function decodeFastPathSlotMeta(obj: JsonObject) {
  return {
    device: getStringProp(obj, 'device') || undefined,
    harness: getStringProp(obj, 'harness') || undefined,
    repo_path: getStringProp(obj, 'repo_path') || undefined,
    peer_session_id: getStringProp(obj, 'peer_session_id') || undefined,
    peer_handle: getStringProp(obj, 'peer_handle') || undefined,
    merge_target_topic_id: getStringProp(obj, 'merge_target_topic_id') || undefined,
    merge_target_slug: getStringProp(obj, 'merge_target_slug') || undefined,
    slash_command: getStringProp(obj, 'slash_command') || undefined,
  };
}

function decodeFastPathHint(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const kind = getStringProp(obj, 'kind');

  if (!kind) {
    return undefined;
  }

  return {
    kind,
    ...decodeFastPathTargetMeta(obj),
    confidence: getNumberProp(obj, 'confidence') || undefined,
    auto_execute: getBooleanProp(obj, 'auto_execute') || undefined,
    label: getStringProp(obj, 'label', kind),
    ...decodeFastPathSlotMeta(obj),
  } satisfies ComposerFastPathHint;
}

function decodeNudgeOptions(item: JsonObject) {
  const opts: ComposerOption[] = [];

  for (const opt of getArrayProp(item, 'options')) {
    if (!isJsonObject(opt)) {
      continue;
    }

    const optVal = getStringProp(opt, 'value');
    const optLabel = getStringProp(opt, 'label', optVal);

    if (optVal) {
      opts.push({ label: optLabel, value: optVal });
    }
  }

  return opts.length > 0 ? opts : undefined;
}

function decodeNudges(arr: ReturnType<typeof getArrayProp>) {
  const out: ComposerNudge[] = [];

  for (const item of arr) {
    if (!isJsonObject(item)) {
      continue;
    }

    const kind = getStringProp(item, 'kind');
    const label = getStringProp(item, 'label');

    if (!(kind && label)) {
      continue;
    }

    out.push({
      kind,
      label,
      detail: getStringProp(item, 'detail') || undefined,
      target_channel: getStringProp(item, 'target_channel') || undefined,
      options: decodeNudgeOptions(item),
      confidence: getNumberProp(item, 'confidence') || undefined,
    });
  }

  return out;
}

export function decodeComposerAssistResponse(raw: JsonObject) {
  return {
    enabled: getBooleanProp(raw, 'enabled'),
    topic: decodeTopicPrediction(getObjectProp(raw, 'topic')),
    model_tier: decodeModelTierHint(getObjectProp(raw, 'model_tier')),
    delivery: decodeDeliveryHint(getObjectProp(raw, 'delivery')),
    fast_path: decodeFastPathHint(getObjectProp(raw, 'fast_path')),
    nudges: decodeNudges(getArrayProp(raw, 'nudges')),
    warmed_mcp_servers: readStringArray(raw, 'warmed_mcp_servers'),
  } satisfies ComposerAssistResponse;
}

export function decodeSpawnPrefill(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  return {
    device: getStringProp(obj, 'device') || undefined,
    harness: getStringProp(obj, 'harness') || undefined,
    repo_path: getStringProp(obj, 'repo_path') || undefined,
    prompt: getStringProp(obj, 'prompt') || undefined,
  } satisfies ComposerSpawnPrefill;
}

export async function executeComposerFastPath(payload: {
  channel: string;
  topicId?: string;
  forceNewTopic?: boolean;
  content: string;
  kind: string;
  device?: string;
  harness?: string;
  repoPath?: string;
  peerSessionId?: string;
}) {
  const body: JsonObject = {
    channel: payload.channel,
    content: payload.content,
    kind: payload.kind,
  };

  if (payload.topicId) {
    body.topic_id = payload.topicId;
  }

  if (payload.forceNewTopic) {
    body.force_new_topic = true;
  }

  if (payload.device) {
    body.device = payload.device;
  }

  if (payload.harness) {
    body.harness = payload.harness;
  }

  if (payload.repoPath) {
    body.repo_path = payload.repoPath;
  }

  if (payload.peerSessionId) {
    body.peer_session_id = payload.peerSessionId;
  }

  const raw = await api('POST', '/v1/assistant/composer/fastpath', body);

  return {
    handled: getBooleanProp(raw, 'handled'),
    kind: getStringProp(raw, 'kind', payload.kind),
    fallback: getStringProp(raw, 'fallback') || undefined,
    reason: getStringProp(raw, 'reason') || undefined,
    summary: getStringProp(raw, 'summary') || undefined,
    topic_id: getStringProp(raw, 'topic_id') || undefined,
    modal_prefill: decodeSpawnPrefill(getObjectProp(raw, 'modal_prefill')),
    event_seq: getNumberProp(raw, 'event_seq') || undefined,
  } satisfies ComposerFastPathResult;
}

export function applyAssistToPayload(
  payload: JsonObject,
  optMsg: ChatMessage,
  assist: ComposerAssistSendOverrides | undefined
) {
  if (!assist) {
    return;
  }

  if (assist.topicId && !getStringProp(payload, 'topic_id')) {
    payload.topic_id = assist.topicId;
    optMsg.topic_id = assist.topicId;
  }

  if (assist.forceNewTopic && !getStringProp(payload, 'topic_id')) {
    payload.force_new_topic = true;
  }

  if (assist.briefingDigestId && !getStringProp(payload, 'topic_id')) {
    payload.briefing_digest_id = assist.briefingDigestId;
  }

  if (assist.splitCompound && !getStringProp(payload, 'topic_id')) {
    payload.split_compound = true;
  }

  if (assist.referencedTopicIds && assist.referencedTopicIds.length > 0) {
    payload.referenced_topic_ids = toJsonValue(assist.referencedTopicIds);
  }

  if (assist.precomputedFrontierProb !== undefined) {
    payload.precomputed_frontier_prob = assist.precomputedFrontierProb;
  }

  if (assist.modelOverride) {
    payload.model = assist.modelOverride;
  }
}

export function resolveEffectiveDeliveryMode(
  canSteerActiveRun: boolean,
  assistDelivery: ComposerDeliveryHint | undefined,
  explicitMode?: 'steer' | 'queue'
) {
  if (explicitMode) {
    return explicitMode;
  }

  if (!canSteerActiveRun) {
    return 'queue';
  }

  return assistDelivery?.mode === 'queue' ? 'queue' : 'steer';
}
