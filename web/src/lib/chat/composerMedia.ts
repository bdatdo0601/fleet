import {
  getNumberProp,
  getObjectProp,
  getStringProp,
  isBoolean,
  isNumber,
  isString,
  type JsonObject,
  parseJsonObject,
  readErrorMessage,
  readJsonObject,
} from '../decode';
import type { ChatMessage } from '../types';
import { classifyChatComposerKey, type SandboxMode } from './composer';
import type { ComposerAssistSendOverrides } from './composerAssistTypes';
import {
  buildClientContextPayload,
  createChatLocationController,
  loadCachedLocation,
  loadLocationOptIn,
  type ServerLocationResolved,
} from './location';
import type { TopicRecord } from './topics';

export interface PendingAttachment {
  id: string;
  name: string;
  url?: string;
  mime_type?: string;
  is_image?: boolean;
  size_bytes?: number;
}

export interface ComposerReplyTarget {
  msgId: number;
  topicId: string;
  label: string;
  preview: string;
}

export interface ComposerDraftState {
  rawText: string;
  pendingFiles: PendingAttachment[];
  replyTarget: ComposerReplyTarget | null;
  sandboxMode: SandboxMode;
  deliveryMode?: 'steer' | 'queue';
  assist?: ComposerAssistSendOverrides;
}

const DRAFT_KEY_PREFIX = 'fleet_chat_draft:';

export function loadComposerDraft(channel: string) {
  if (!(channel && 'localStorage' in globalThis)) {
    return '';
  }

  try {
    return localStorage.getItem(`${DRAFT_KEY_PREFIX}${channel}`) || '';
  } catch {
    return '';
  }
}

export function saveComposerDraft(channel: string, text: string) {
  if (!(channel && 'localStorage' in globalThis)) {
    return;
  }

  try {
    const key = `${DRAFT_KEY_PREFIX}${channel}`;

    if (text) {
      localStorage.setItem(key, text);
    } else {
      localStorage.removeItem(key);
    }
  } catch {
    return;
  }
}

export function buildComposerReplyTarget(
  msg: ChatMessage | null,
  topicById: ReadonlyMap<string, TopicRecord> | undefined,
  channelTopics: readonly TopicRecord[]
) {
  if (!(msg && isNumber(msg.id))) {
    return null;
  }

  let top = msg.topic_id ? topicById?.get(msg.topic_id) : undefined;

  if (!top && msg.topic_id) {
    top = channelTopics.find((t) => t.id === msg.topic_id);
  }

  const label = top?.title || (msg.role === 'user' ? 'your message' : 'assistant');
  const preview = (msg.content || '').replace(/\s+/g, ' ').trim().slice(0, 60);

  return {
    msgId: msg.id,
    topicId: msg.topic_id || '',
    label,
    preview,
  } satisfies ComposerReplyTarget;
}

export function decodeUploadedFile(fileObj: JsonObject) {
  const out: PendingAttachment = {
    id: getStringProp(fileObj, 'id'),
    name: getStringProp(fileObj, 'name'),
  };

  const url = getStringProp(fileObj, 'url');

  if (url) {
    out.url = url;
  }

  const mimeType = getStringProp(fileObj, 'mime_type');

  if (mimeType) {
    out.mime_type = mimeType;
  }

  if (isBoolean(fileObj.is_image)) {
    out.is_image = fileObj.is_image;
  }

  if (isNumber(fileObj.size_bytes)) {
    out.size_bytes = getNumberProp(fileObj, 'size_bytes');
  }

  return out;
}

export async function uploadSingleFile(
  file: File,
  activeChannel: string,
  focusedTopicId: string,
  signal: AbortSignal
) {
  const fd = new FormData();
  fd.append('channel', activeChannel);

  if (focusedTopicId) {
    fd.append('topic_id', focusedTopicId);
  }

  fd.append('file', file);

  const resp = await fetch('/v1/assistant/files', {
    method: 'POST',
    body: fd,
    credentials: 'same-origin',
    signal,
  });

  const rawBody = await resp.text().catch(() => '');
  const data = rawBody ? parseJsonObject(rawBody) : null;

  if (!resp.ok) {
    throw new Error(getStringProp(data, 'error') || `${resp.status} ${resp.statusText}`);
  }

  const fileObj = getObjectProp(data, 'file');

  return fileObj ? decodeUploadedFile(fileObj) : null;
}

export async function uploadComposerFiles(
  files: File[],
  activeChannel: string,
  focusedTopicId: string,
  signal: AbortSignal
) {
  const uploaded: PendingAttachment[] = [];

  for (const file of files) {
    const attachment = await uploadSingleFile(file, activeChannel, focusedTopicId, signal);

    if (attachment) {
      uploaded.push(attachment);
    }
  }

  return uploaded;
}

export function extractClipboardFiles(ev: ClipboardEvent) {
  return Array.from(ev.clipboardData?.files || []);
}

export function extractDroppedFiles(ev: DragEvent) {
  return Array.from(ev.dataTransfer?.files || []);
}

export function canUseBrowserVoiceRecorder() {
  return (
    'navigator' in globalThis &&
    'mediaDevices' in navigator &&
    'getUserMedia' in navigator.mediaDevices &&
    'MediaRecorder' in globalThis
  );
}

export interface VoiceRecorderCallbacks {
  onRecordingChange: (recording: boolean) => void;
  onSecondsChange: (seconds: number) => void;
  onRecordedFile: (file: File) => void;
  onToast: (message: string, kind: 'warn' | 'error') => void;
}

export function createVoiceRecorder(callbacks: VoiceRecorderCallbacks) {
  let mediaRecorder: MediaRecorder | null = null;
  let mediaStream: MediaStream | null = null;
  let recTimer: ReturnType<typeof setInterval> | null = null;
  let recStartMs = 0;

  const stop = () => {
    if (recTimer) {
      clearInterval(recTimer);
      recTimer = null;
    }

    callbacks.onRecordingChange(false);
    callbacks.onSecondsChange(0);

    if (mediaRecorder && mediaRecorder.state !== 'inactive') {
      try {
        mediaRecorder.stop();
      } catch {
        mediaRecorder = null;
      }
    }

    if (mediaStream) {
      for (const tr of mediaStream.getTracks()) {
        tr.stop();
      }

      mediaStream = null;
    }
  };

  const toggle = async () => {
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      stop();

      return;
    }

    if (
      !('navigator' in globalThis && 'mediaDevices' in navigator && 'MediaRecorder' in globalThis)
    ) {
      callbacks.onToast('Voice recording is not supported in this browser', 'warn');

      return;
    }

    try {
      mediaStream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const chunks: BlobPart[] = [];
      const rec = new MediaRecorder(mediaStream);
      mediaRecorder = rec;
      recStartMs = Date.now();
      callbacks.onSecondsChange(0);
      callbacks.onRecordingChange(true);

      rec.ondataavailable = (ev: BlobEvent) => {
        if (ev.data.size > 0) {
          chunks.push(ev.data);
        }
      };

      rec.onstop = () => {
        const mime = rec.mimeType || 'audio/webm';
        const ext = mime.includes('mp4') ? 'm4a' : mime.includes('ogg') ? 'ogg' : 'webm';
        const blob = new Blob(chunks, { type: mime });
        mediaRecorder = null;

        if (blob.size > 0) {
          const f = new File([blob], `voice-note-${Date.now()}.${ext}`, { type: mime });
          callbacks.onRecordedFile(f);
        }
      };

      rec.start();
      recTimer = setInterval(() => {
        callbacks.onSecondsChange(Math.max(0, Math.floor((Date.now() - recStartMs) / 1000)));
      }, 500);
    } catch (err) {
      stop();
      callbacks.onToast(readErrorMessage(err, 'Microphone access denied'), 'error');
    }
  };

  return {
    stop,
    toggle,
  };
}

function decodeClientLocation(locObj: JsonObject) {
  const loc: NonNullable<ServerLocationResolved['location']> = {};

  if (isNumber(locObj.lat)) {
    loc.lat = locObj.lat;
  }

  if (isNumber(locObj.lng)) {
    loc.lng = locObj.lng;
  }

  if (isNumber(locObj.accuracy_m)) {
    loc.accuracy_m = locObj.accuracy_m;
  }

  if (isString(locObj.label)) {
    loc.label = locObj.label;
  }

  if (isString(locObj.source)) {
    loc.source = locObj.source;
  }

  if (isString(locObj.timezone)) {
    loc.timezone = locObj.timezone;
  }

  return loc;
}

export function decodeServerLocation(obj: JsonObject | null) {
  if (!obj) {
    return undefined;
  }

  const out: ServerLocationResolved = {};

  if (isBoolean(obj.available)) {
    out.available = obj.available;
  }

  if (isString(obj.status)) {
    out.status = obj.status;
  }

  if (isString(obj.precision)) {
    out.precision = obj.precision;
  }

  if (isString(obj.timezone)) {
    out.timezone = obj.timezone;
  }

  const locObj = getObjectProp(obj, 'location');

  if (locObj) {
    out.location = decodeClientLocation(locObj);
  }

  const resolvedObj = getObjectProp(obj, 'resolved');

  if (resolvedObj) {
    out.resolved = decodeServerLocation(resolvedObj) ?? null;
  }

  return out;
}

export function bindComposerWindowEvents(deps: {
  isMenuOpen: () => boolean;
  getMenuEl: () => HTMLDivElement | null;
  getAttachBtnEl: () => HTMLButtonElement | null;
  closeMenu: () => void;
  onLocationUpdated: (resolved: ServerLocationResolved | undefined) => void;
}) {
  const onDocClick = (ev: MouseEvent) => {
    if (!deps.isMenuOpen()) {
      return;
    }

    if (
      ev.target instanceof Node &&
      !deps.getMenuEl()?.contains(ev.target) &&
      !deps.getAttachBtnEl()?.contains(ev.target)
    ) {
      deps.closeMenu();
    }
  };

  const onWinKey = (ev: KeyboardEvent) => {
    if (ev.key === 'Escape' && deps.isMenuOpen()) {
      ev.preventDefault();
      deps.closeMenu();
      deps.getAttachBtnEl()?.focus();
    }
  };

  const onSSE = (ev: Event) => {
    if (!(ev instanceof CustomEvent)) {
      return;
    }

    const detail = readJsonObject(ev.detail);

    if (getStringProp(detail, 'type') === 'location_updated') {
      const payload = getObjectProp(detail, 'payload');
      const target = getObjectProp(payload, 'data') ?? payload;
      deps.onLocationUpdated(decodeServerLocation(target));
    }
  };

  document.addEventListener('click', onDocClick);
  window.addEventListener('keydown', onWinKey);
  window.addEventListener('fleet-sse', onSSE);

  return () => {
    document.removeEventListener('click', onDocClick);
    window.removeEventListener('keydown', onWinKey);
    window.removeEventListener('fleet-sse', onSSE);
  };
}

export function createComposerUploadManager(deps: {
  getChannel: () => string;
  getTopicId: () => string;
  setUploading: (v: boolean) => void;
  onUploaded: (items: PendingAttachment[]) => void;
  onResetInput: () => void;
  onToast: (msg: string, kind: 'error') => void;
}) {
  let abortCtrl: AbortController | null = null;

  const upload = async (files: File[]) => {
    if (files.length === 0) {
      return;
    }

    abortCtrl?.abort();
    const ctrl = new AbortController();
    abortCtrl = ctrl;
    deps.setUploading(true);

    try {
      const uploaded = await uploadComposerFiles(
        files,
        deps.getChannel(),
        deps.getTopicId(),
        ctrl.signal
      );

      if (uploaded.length > 0) {
        deps.onUploaded(uploaded);
      }
    } catch (err) {
      if (!(err instanceof Error && err.name === 'AbortError')) {
        deps.onToast(readErrorMessage(err, 'File upload failed'), 'error');
      }
    } finally {
      if (abortCtrl === ctrl) {
        abortCtrl = null;
      }

      deps.setUploading(false);
      deps.onResetInput();
    }
  };

  const abort = () => {
    abortCtrl?.abort();
  };

  return { upload, abort };
}

export function routeComposerKeydown(
  ev: KeyboardEvent,
  ac: {
    isOpen: () => boolean;
    hasTrigger: () => boolean;
    step: (delta: number) => void;
    applyCurrent: () => void;
    hide: () => void;
  } | null,
  onSend: () => void,
  onTabAssist?: () => boolean
) {
  if (
    ev.key === 'Tab' &&
    !ev.shiftKey &&
    !ev.altKey &&
    !ev.ctrlKey &&
    !ev.metaKey &&
    !ac?.isOpen()
  ) {
    if (onTabAssist?.()) {
      ev.preventDefault();

      return;
    }
  }

  const action = classifyChatComposerKey(ev, { autocompleteOpen: ac?.isOpen() ?? false });

  if (action === 'ac_next' || action === 'ac_prev') {
    ev.preventDefault();
    ac?.step(action === 'ac_next' ? 1 : -1);
  } else if (action === 'ac_apply') {
    ev.preventDefault();
    ac?.applyCurrent();
  } else if (action === 'ac_close') {
    ev.preventDefault();
    ac?.hide();
  } else if (action === 'newline') {
    if (ac?.hasTrigger()) {
      ac.hide();
    }
  } else if (action === 'send') {
    ev.preventDefault();
    onSend();
  }
}

export function buildComposerClientContext(precision: string, timezone: string) {
  return buildClientContextPayload({
    optIn: loadLocationOptIn(),
    cached: loadCachedLocation(undefined, Date.now(), 0),
    precision,
    timezone,
  });
}

export { createChatLocationController };
