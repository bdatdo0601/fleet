import { api } from '../api';
import { getStringProp, type JsonObject, toJsonValue } from '../decode';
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

  const res = await api<Partial<ComposerFastPathResult>>(
    'POST',
    '/v1/assistant/composer/fastpath',
    body
  );

  return {
    ...res,
    handled: Boolean(res.handled),
    kind: res.kind || payload.kind,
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
