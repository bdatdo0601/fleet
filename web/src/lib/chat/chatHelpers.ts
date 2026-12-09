import { shortModelName } from './stream';
import type { TopicRecord } from './topics';

export const MODEL_CHOICES = [
  { value: '', label: 'Channel / Default' },
  { value: 'auto', label: 'Auto (Decision Router)' },
  { value: 'anthropic/claude-haiku-5.5', label: 'Claude Haiku 5.5 (Fast Daily)' },
  { value: 'thinkingmachines/inkling-2-mini', label: 'Inkling 2 Mini (Ultra-Cheap)' },
  { value: 'meta/muse-ember', label: 'Muse Ember (Fast Agent)' },
  { value: 'thinkingmachines/inkling-2-small', label: 'Inkling 2 Small (Coding/Agent)' },
  { value: 'deepseek/deepseek-v4.1-flash-1017', label: 'DeepSeek V4.1 Flash (Low TTFT)' },
  { value: 'openai/gpt-6-luna', label: 'GPT-6 Luna' },
  { value: 'openai/gpt-6.1-terra', label: 'GPT-6.1 Terra (Mid)' },
  { value: 'meta/muse-spark-open', label: 'Muse Spark Open' },
  { value: 'google/gemini-4-hydrogen', label: 'Gemini 4 Hydrogen' },
  { value: 'openai/gpt-6.2-sol', label: 'GPT-6.2 Sol (Frontier Value)' },
  { value: 'anthropic/claude-sonnet-5.5', label: 'Claude Sonnet 5.5' },
  { value: 'google/gemini-4-neon', label: 'Gemini 4 Neon (Top Coding)' },
  { value: 'anthropic/claude-opus-5.5', label: 'Claude Opus 5.5 (Peak)' },
  { value: 'openai/gpt-6.2-astra', label: 'GPT-6.2 Astra (Peak)' },
] as const;

export interface ParsedChatSub {
  channel: string;
  topicId: string;
  msgId: string;
}

export function parseChatSub(sub: string | null | undefined) {
  const raw = (sub ?? '').trim();

  if (!raw) {
    return { channel: '', topicId: '', msgId: '' } satisfies ParsedChatSub;
  }

  const qIdx = raw.indexOf('?');

  if (qIdx < 0) {
    return { channel: decodeURIComponent(raw), topicId: '', msgId: '' } satisfies ParsedChatSub;
  }

  const chPart = raw.slice(0, qIdx).trim();
  const params = new URLSearchParams(raw.slice(qIdx + 1));

  return {
    channel: chPart ? decodeURIComponent(chPart) : '',
    topicId: (params.get('topic') || '').trim(),
    msgId: (params.get('msg') || '').trim(),
  } satisfies ParsedChatSub;
}

export function resolveInitialFocusedTopic({
  isEventsFeed = false,
  parsedSub = null,
  savedTopicID = '',
}: {
  isEventsFeed?: boolean;
  parsedSub?: ParsedChatSub | null;
  savedTopicID?: string;
} = {}) {
  if (isEventsFeed) {
    return '';
  }

  if (parsedSub?.msgId) {
    return '';
  }

  if (parsedSub?.topicId) {
    return parsedSub.topicId;
  }

  return savedTopicID || '';
}

function hasBoundingClientRect(el: HTMLElement): el is HTMLElement {
  return typeof el.getBoundingClientRect === 'function';
}

function hasScrollTo(el: HTMLElement): el is HTMLElement {
  return typeof el.scrollTo === 'function';
}

function hasStorageGetItem(storage: Pick<Storage, 'getItem'>): storage is Pick<Storage, 'getItem'> {
  return typeof storage.getItem === 'function';
}

export function computeCenteredScrollTop(
  container: HTMLElement | null,
  targetEl: HTMLElement | null
) {
  if (!(container && targetEl)) {
    return null;
  }

  let targetTop: number;
  let targetHeight: number;

  if (hasBoundingClientRect(container) && hasBoundingClientRect(targetEl)) {
    const cRect = container.getBoundingClientRect();
    const tRect = targetEl.getBoundingClientRect();
    targetTop = (container.scrollTop || 0) + (tRect.top - cRect.top);
    targetHeight = tRect.height || targetEl.offsetHeight || 0;
  } else {
    targetTop = targetEl.offsetTop || 0;
    targetHeight = targetEl.offsetHeight || 0;
  }

  const viewHeight = container.clientHeight || 0;
  const maxScroll = Math.max(0, (container.scrollHeight || 0) - viewHeight);
  const desired = targetTop - Math.max(0, (viewHeight - targetHeight) / 2);

  return Math.max(0, Math.min(maxScroll, Math.round(desired)));
}

export function scrollMessageIntoContainer(
  container: HTMLElement | null,
  targetEl: HTMLElement | null,
  { behavior = 'auto' }: { behavior?: ScrollBehavior } = {}
) {
  const top = computeCenteredScrollTop(container, targetEl);

  if (top === null || !container) {
    return;
  }

  if (behavior === 'smooth' && hasScrollTo(container)) {
    container.scrollTo({ top, behavior: 'smooth' });

    return;
  }

  container.scrollTop = top;
}

export function formatModelOverrideLabel(modelValue: string | null | undefined) {
  const v = (modelValue ?? '').trim();

  if (!v) {
    return '';
  }

  if (v === 'auto') {
    return 'Auto (Router)';
  }

  return shortModelName(v);
}

export function channelModelStorageKey(channelId: string) {
  return `fleet_chat_model:${channelId}`;
}

export function resolveSelectedModelForView({
  focusedTopicID = '',
  topicByID = null,
  channelId = '',
  storage = null,
}: {
  focusedTopicID?: string;
  topicByID?: ReadonlyMap<string, TopicRecord> | null;
  channelId?: string;
  storage?: Pick<Storage, 'getItem'> | null;
} = {}) {
  if (focusedTopicID) {
    const top = topicByID?.get(focusedTopicID);

    return (top?.model ?? '').trim();
  }

  if (storage && hasStorageGetItem(storage) && channelId) {
    return (storage.getItem(channelModelStorageKey(channelId)) ?? '').trim();
  }

  return '';
}
