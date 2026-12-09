<script lang="ts">
  import { onDestroy, onMount, type Snippet, tick, untrack } from "svelte";
  import {
    COMPOSER_TOOLTIP,
    classifyChatComposerKey,
    computeComposerHeight,
    filterSlashCommands,
    findSlashTrigger,
    formatSandboxModeLabel,
    nextSandboxMode,
    type SandboxMode,
    type SlashCommandDef,
    type SlashTrigger,
  } from "../../lib/chat/composer";
  import {
    buildClientContextPayload,
    type ChatLocationState,
    createChatLocationController,
    type LocationPrecision,
    loadCachedLocation,
    loadLocationOptIn,
    type ServerLocationResolved,
  } from "../../lib/chat/location";
  import {
    filterTopicsForAutocomplete,
    findTopicTrigger,
    resolveTopicTone,
    type TopicRecord,
    type TopicTrigger,
    topicDotClass,
  } from "../../lib/chat/topics";
  import {
    getBooleanProp,
    getNumberProp,
    getObjectProp,
    getStringProp,
    isNumber,
    isString,
    type JsonObject,
    parseJsonObject,
    readErrorMessage,
    readJsonObject,
  } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatMessage } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import SvgIcon from "../SvgIcon.svelte";
  import ChatLocationModal from "./ChatLocationModal.svelte";
  import ChatVaultPickerModal, { type ImportedFileItem } from "./ChatVaultPickerModal.svelte";

  export interface PendingAttachment {
    id: string;
    name: string;
    url?: string;
    mime_type?: string;
    is_image?: boolean;
    size_bytes?: number;
  }

  export interface ReplyTarget {
    msgId: number;
    topicId: string;
    label: string;
    preview: string;
  }

  export interface ComposerDraftState {
    rawText: string;
    pendingFiles: PendingAttachment[];
    replyTarget: ReplyTarget | null;
    sandboxMode: SandboxMode;
  }

  interface Props {
    activeChannel?: string;
    focusedTopicId?: string;
    channelTopics?: readonly TopicRecord[];
    topicById?: ReadonlyMap<string, TopicRecord>;
    isEventsFeed?: boolean;
    sandboxEnabled?: boolean;
    transcribeEnabled?: boolean;
    locationPrecision?: LocationPrecision | string;
    hasActiveRun?: boolean;
    cancellingRun?: boolean;
    replyTarget?: ReplyTarget | null;
    activityStrip?: Snippet;
    onSend?: (draft: ComposerDraftState) => Promise<void> | void;
    onSendPrompt?: (promptText: string) => Promise<void> | void;
    onCancelRun?: () => Promise<void> | void;
    onBeforeOpenActionsMenu?: () => void;
    onWorkspaceMutated?: () => void;
    onFocusInput?: () => void;
  }

  let {
    activeChannel = "general",
    focusedTopicId = "",
    channelTopics = [],
    topicById,
    isEventsFeed = false,
    sandboxEnabled = false,
    transcribeEnabled = false,
    locationPrecision = "coarse",
    hasActiveRun = false,
    cancellingRun = false,
    replyTarget = $bindable<ReplyTarget | null>(null),
    activityStrip,
    onSend,
    onSendPrompt,
    onCancelRun,
    onBeforeOpenActionsMenu,
    onWorkspaceMutated,
    onFocusInput,
  }: Props = $props();

  const DRAFT_KEY_PREFIX = "fleet_chat_draft:";

  let rawText = $state("");
  let sandboxMode = $state<SandboxMode>("auto");
  let pendingFiles = $state<PendingAttachment[]>([]);
  let uploading = $state(false);
  let actionsMenuOpen = $state(false);

  let acState = $state<SlashTrigger | TopicTrigger | null>(null);
  let acKind = $state<"" | "slash" | "topic">("");
  let acIndex = $state(0);

  let recording = $state(false);
  let recSeconds = $state(0);

  let inputEl = $state<HTMLTextAreaElement | null>(null);
  let fileInputEl = $state<HTMLInputElement | null>(null);
  let attachBtnEl = $state<HTMLButtonElement | null>(null);
  let actionsMenuEl = $state<HTMLDivElement | null>(null);

  let uploadAbortCtrl: AbortController | null = null;
  let mediaRecorder: MediaRecorder | null = null;
  let mediaStream: MediaStream | null = null;
  let recTimer: ReturnType<typeof setInterval> | null = null;
  let recStartMs = 0;
  let prevChannel: string | null = null;

  const canRecordVoice = $derived(
    transcribeEnabled &&
      'navigator' in globalThis &&
      Boolean(navigator.mediaDevices?.getUserMedia) &&
      'MediaRecorder' in globalThis
  );

  const slashItems = $derived<SlashCommandDef[]>(
    acKind === 'slash' && acState ? filterSlashCommands(acState.query) : []
  );

  const emptyTopicSplit: ReturnType<typeof filterTopicsForAutocomplete> = {
    ongoing: [],
    archived: [],
  };

  const topicSplit = $derived(
    acKind === 'topic' && acState
      ? filterTopicsForAutocomplete(channelTopics, acState.query)
      : emptyTopicSplit
  );

  const topicItems = $derived<TopicRecord[]>([
    ...topicSplit.ongoing.slice(0, 8),
    ...topicSplit.archived.slice(0, 4),
  ]);

  const firstArchivedTopicIndex = $derived(
    topicItems.findIndex((t) => Boolean(t.status && t.status !== "ongoing")),
  );

  const autocompleteOpen = $derived(
    Boolean(
      acState &&
        ((acKind === "slash" && slashItems.length > 0) ||
          (acKind === "topic" && topicItems.length > 0)),
    ),
  );

  const hasDraftContent = $derived(rawText.trim().length > 0 || pendingFiles.length > 0);
  const showCancelPrimary = $derived(Boolean(hasActiveRun && onCancelRun && !hasDraftContent));
  const showCompactCancel = $derived(Boolean(hasActiveRun && onCancelRun && hasDraftContent));

  let locState = $state<ChatLocationState | null>(null);

  const locCtrl = untrack(() =>
    createChatLocationController({
      isEventsFeed,
      initialPrecision: locationPrecision,
      sendMessage: (promptText: string) => onSendPrompt?.(promptText),
      onStateChange: (next) => {
        locState = next;
      },
      onToast: (msg, kind) => appStore.toast(msg, kind),
      onOpenModal: (mode, followUpPrompt) => {
        appStore.openModal(
          mode === "opt-in" ? "Share Approximate Location?" : "Location Sharing Active",
          ChatLocationModal,
          {
            controller: locCtrl,
            mode,
            followUpPrompt,
          },
        );
      },
    }),
  );

  const currentLocState = $derived(locState ?? locCtrl.getState());

  function loadDraft(channel: string) {
    if (!(channel && ('localStorage' in globalThis))) {
      return '';
    }

    try {
      return localStorage.getItem(`${DRAFT_KEY_PREFIX}${channel}`) || '';
    } catch {
      return '';
    }
  }

  function saveDraft(channel: string, text: string) {
    if (!(channel && ('localStorage' in globalThis))) {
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

  function resizeComposer() {
    if (!inputEl) {
      return;
    }

    const { height, overflowY } = computeComposerHeight(inputEl, 128);
    inputEl.style.height = height;
    inputEl.style.overflowY = overflowY;
  }

  function hideAutocomplete() {
    acState = null;
    acKind = '';
    acIndex = 0;
  }

  function resolveTopicMap() {
    if (topicById) {
      return topicById;
    }

    const map = new Map<string, TopicRecord>();

    for (const t of channelTopics) {
      if (t?.id) {
        map.set(t.id, t);
      }
    }

    return map;
  }

  function updateAutocompleteFromCaret() {
    if (isEventsFeed || !inputEl) {
      hideAutocomplete();

      return;
    }

    const caretPos = inputEl.selectionStart ?? rawText.length;
    const slashTrig = findSlashTrigger(rawText, caretPos);

    if (slashTrig) {
      const matches = filterSlashCommands(slashTrig.query);

      if (matches.length === 0) {
        hideAutocomplete();

        return;
      }

      acState = slashTrig;
      acKind = 'slash';

      if (acIndex >= matches.length) {
        acIndex = 0;
      }

      return;
    }

    if (channelTopics.length === 0) {
      hideAutocomplete();

      return;
    }

    const trig = findTopicTrigger(rawText, caretPos);

    if (!trig) {
      hideAutocomplete();

      return;
    }

    const { ongoing, archived } = filterTopicsForAutocomplete(channelTopics, trig.query);
    const total = Math.min(ongoing.length, 8) + Math.min(archived.length, 4);

    if (total === 0) {
      hideAutocomplete();

      return;
    }

    acState = trig;
    acKind = 'topic';

    if (acIndex >= total) {
      acIndex = 0;
    }
  }

  function applyAutocompleteItem(item: SlashCommandDef | TopicRecord | undefined) {
    if (!(acState && item)) {
      return;
    }

    let insert = '';

    if (acKind === 'slash' && 'command' in item) {
      insert = `${item.command} `;
    } else if ('slug' in item) {
      insert = `$${item.slug || ''} `;
    }

    const nextVal = rawText.slice(0, acState.start) + insert + rawText.slice(acState.end);
    const caret = acState.start + insert.length;
    rawText = nextVal;

    if (!isEventsFeed) {
      saveDraft(activeChannel, nextVal);
    }

    hideAutocomplete();
    void tick().then(() => {
      if (inputEl) {
        inputEl.value = nextVal;
        inputEl.setSelectionRange(caret, caret);
        resizeComposer();
        inputEl.focus();
      }
    });
  }

  function decodeUploadedFile(fileObj: JsonObject) {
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

    if (fileObj.is_image !== undefined) {
      out.is_image = getBooleanProp(fileObj, 'is_image');
    }

    if (isNumber(fileObj.size_bytes)) {
      out.size_bytes = getNumberProp(fileObj, 'size_bytes');
    }

    return out;
  }

  async function uploadSingleFile(file: File, signal: AbortSignal) {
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

  async function uploadSelectedFiles(files: File[]) {
    if (files.length === 0) {
      return;
    }

    uploadAbortCtrl?.abort();
    const ctrl = new AbortController();
    uploadAbortCtrl = ctrl;
    uploading = true;

    try {
      const uploaded: PendingAttachment[] = [];

      for (const file of files) {
        const attachment = await uploadSingleFile(file, ctrl.signal);

        if (attachment) {
          uploaded.push(attachment);
        }
      }

      if (uploaded.length > 0) {
        pendingFiles = [...pendingFiles, ...uploaded];
      }

      onWorkspaceMutated?.();
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        return;
      }

      appStore.toast(readErrorMessage(err, 'File upload failed'), 'error');
    } finally {
      if (uploadAbortCtrl === ctrl) {
        uploadAbortCtrl = null;
      }

      uploading = false;

      if (fileInputEl) {
        fileInputEl.value = '';
      }
    }
  }

  export function stopVoiceRecording() {
    if (recTimer) {
      clearInterval(recTimer);
      recTimer = null;
    }

    recording = false;
    recSeconds = 0;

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
  }

  async function toggleVoiceRecording() {
    if (mediaRecorder && mediaRecorder.state === 'recording') {
      stopVoiceRecording();

      return;
    }

    if (
      !('navigator' in globalThis && 'mediaDevices' in navigator && 'MediaRecorder' in globalThis)
    ) {
      appStore.toast('Voice recording is not supported in this browser', 'warn');

      return;
    }

    try {
      mediaStream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const chunks: BlobPart[] = [];
      const rec = new MediaRecorder(mediaStream);
      mediaRecorder = rec;
      recStartMs = Date.now();
      recSeconds = 0;
      recording = true;
      rec.ondataavailable = (ev: BlobEvent) => {
        if (ev.data && ev.data.size > 0) {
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
          void uploadSelectedFiles([f]);
        }
      };

      rec.start();
      recTimer = setInterval(() => {
        recSeconds = Math.max(0, Math.floor((Date.now() - recStartMs) / 1000));
      }, 500);
    } catch (err) {
      stopVoiceRecording();
      appStore.toast(readErrorMessage(err, 'Microphone access denied'), 'error');
    }
  }

  function openVaultPicker() {
    appStore.openModal('Attach from Obsidian Vault', ChatVaultPickerModal, {
      channel: activeChannel,
      topicId: focusedTopicId,
      onImported: (file: ImportedFileItem) => {
        pendingFiles = [...pendingFiles, file];
        onWorkspaceMutated?.();
      },
    });
  }

  function handleInput() {
    if (!isEventsFeed) {
      saveDraft(activeChannel, rawText);
    }

    resizeComposer();
    updateAutocompleteFromCaret();
  }

  function stepAutocomplete(delta: number, ev: KeyboardEvent) {
    const len = acKind === 'slash' ? slashItems.length : topicItems.length;

    if (len > 0) {
      ev.preventDefault();
      acIndex = (acIndex + delta + len) % len;
    }
  }

  function handleKeydown(ev: KeyboardEvent) {
    const action = classifyChatComposerKey(ev, { autocompleteOpen });

    if (action === 'ac_next') {
      stepAutocomplete(1, ev);
    } else if (action === 'ac_prev') {
      stepAutocomplete(-1, ev);
    } else if (action === 'ac_apply') {
      ev.preventDefault();
      const item = acKind === 'slash' ? slashItems[acIndex] : topicItems[acIndex];
      applyAutocompleteItem(item);
    } else if (action === 'ac_close') {
      ev.preventDefault();
      hideAutocomplete();
    } else if (action === 'newline') {
      if (acState) {
        hideAutocomplete();
      }
    } else if (action === 'send') {
      ev.preventDefault();
      void submitSend();
    }
  }

  function handlePaste(ev: ClipboardEvent) {
    const files = Array.from(ev.clipboardData?.files || []);

    if (files.length > 0) {
      ev.preventDefault();
      void uploadSelectedFiles(files);
    }
  }

  function handleDrop(ev: DragEvent) {
    ev.preventDefault();

    if (isEventsFeed) {
      return;
    }

    const files = Array.from(ev.dataTransfer?.files || []);

    if (files.length > 0) {
      void uploadSelectedFiles(files);
    }
  }

  async function submitSend() {
    if (isEventsFeed) {
      return;
    }

    const snapshot = getDraftState();
    await onSend?.(snapshot);
  }

  export function getDraftState() {
    return {
      rawText,
      pendingFiles: pendingFiles.slice(),
      replyTarget,
      sandboxMode,
    } satisfies ComposerDraftState;
  }

  export function clearAfterSend() {
    rawText = '';
    pendingFiles = [];
    replyTarget = null;

    if (!isEventsFeed) {
      saveDraft(activeChannel, '');
    }

    hideAutocomplete();
    void tick().then(resizeComposer);
  }

  export function clearReplyAndInput() {
    rawText = '';
    replyTarget = null;

    if (!isEventsFeed) {
      saveDraft(activeChannel, '');
    }

    hideAutocomplete();
    void tick().then(resizeComposer);
  }

  export function prefillText(text: string) {
    const next = String(text || '');
    rawText = next;

    if (!isEventsFeed) {
      saveDraft(activeChannel, next);
    }

    void tick().then(() => {
      if (inputEl) {
        inputEl.value = next;
        const end = next.length;
        inputEl.setSelectionRange(end, end);
        resizeComposer();
        inputEl.focus();
      }
    });
  }

  export function setReplyTarget(msg: ChatMessage | null) {
    if (!(msg && isNumber(msg.id))) {
      replyTarget = null;

      return;
    }

    const map = resolveTopicMap();
    const top = msg.topic_id ? map.get(msg.topic_id) : undefined;
    const label = top?.title || (msg.role === 'user' ? 'your message' : 'assistant');

    const preview = String(msg.content || '')
      .replace(/\s+/g, ' ')
      .trim()
      .slice(0, 60);

    replyTarget = {
      msgId: msg.id,
      topicId: msg.topic_id || '',
      label,
      preview,
    };
    inputEl?.focus();
  }

  export function closeActionsMenu() {
    actionsMenuOpen = false;
  }

  export function focusInput() {
    inputEl?.focus();
  }

  export function acquireQuickLocationForSend() {
    return locCtrl.acquireQuickLocationForSend();
  }

  export function getClientContextPayload() {
    return buildClientContextPayload({
      optIn: loadLocationOptIn(),
      cached: loadCachedLocation(undefined, Date.now(), 0),
      precision: locCtrl.getPrecision(),
      timezone: locCtrl.browserTimezone(),
    });
  }

  export function openLocationModal(followUpPrompt = '') {
    locCtrl.openLocationModal(followUpPrompt);
  }

  $effect(() => {
    const ch = activeChannel;
    const feed = isEventsFeed;

    if (prevChannel !== ch) {
      prevChannel = ch;
      actionsMenuOpen = false;
      hideAutocomplete();
      rawText = feed ? "" : loadDraft(ch);
      void tick().then(resizeComposer);
    }
  });

  $effect(() => {
    if (!isEventsFeed) {
      void locCtrl.fetchLocationStatus();
    }
  });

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

  function decodeServerLocation(obj: JsonObject | null) {
    if (!obj) {
      return undefined;
    }

    const out: ServerLocationResolved = {};

    if (obj.available !== undefined) {
      out.available = getBooleanProp(obj, 'available');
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

  onMount(() => {
    const onDocClick = (ev: MouseEvent) => {
      if (!actionsMenuOpen) {
        return;
      }

      if (
        ev.target instanceof Node &&
        !actionsMenuEl?.contains(ev.target) &&
        !attachBtnEl?.contains(ev.target)
      ) {
        actionsMenuOpen = false;
      }
    };

    const onWinKey = (ev: KeyboardEvent) => {
      if (ev.key === 'Escape' && actionsMenuOpen) {
        ev.preventDefault();
        actionsMenuOpen = false;
        attachBtnEl?.focus();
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
        locCtrl.handleLocationUpdated(decodeServerLocation(target));
      }
    };

    document.addEventListener("click", onDocClick);
    window.addEventListener("keydown", onWinKey);
    window.addEventListener("fleet-sse", onSSE);

    return () => {
      document.removeEventListener("click", onDocClick);
      window.removeEventListener("keydown", onWinKey);
      window.removeEventListener("fleet-sse", onSSE);
    };
  });

  onDestroy(() => {
    stopVoiceRecording();
    uploadAbortCtrl?.abort();
  });
</script>

<section
  class="flex-none bg-surface-glass backdrop-blur-[10px] border-t border-border-subtle pt-[6px] pr-[max(12px,env(safe-area-inset-right))] pb-[max(8px,env(safe-area-inset-bottom))] pl-[max(12px,env(safe-area-inset-left))] kb-open:pb-[6px] in-data-[drawer-open]:min-[1100px]:mr-[360px]"
  aria-label="Message composer"
  ondragover={(ev) => ev.preventDefault()}
  ondrop={handleDrop}
>
  <div class="relative max-w-[960px] w-full mx-auto flex flex-col gap-[6px]">
    {#if autocompleteOpen}
      <div
        class="absolute left-0 right-0 bottom-full mb-[6px] max-h-[260px] overflow-y-auto bg-surface border border-border-strong rounded-[10px] shadow-[0_10px_30px_rgba(0,0,0,0.25)] p-1 z-[var(--z-overlay)]"
        role="listbox"
        aria-label="Suggestions"
      >
        {#if acKind === "slash"}
          {#each slashItems as cmdItem, idx (cmdItem.command)}
            <button
              type="button"
              role="option"
              class={`flex items-center gap-2 w-full border-0 text-text px-2 py-[6px] rounded-[6px] cursor-pointer text-left hover:bg-accent-soft ${idx === acIndex ? "bg-accent-soft" : "bg-transparent"}`}
              aria-selected={idx === acIndex ? "true" : "false"}
              onmousedown={(ev) => {
                ev.preventDefault();
                applyAutocompleteItem(cmdItem);
              }}
            >
              <code class="inline-code text-xs">{cmdItem.command}</code>
              <span class="flex-1 min-w-0 truncate text-[13px]">{cmdItem.description}</span>
            </button>
          {/each}
        {:else}
          {#each topicItems as t, idx (t.id)}
            {@const tone = resolveTopicTone(t.id)}
            {#if idx === firstArchivedTopicIndex}
              <div class="px-2 py-1 border-t border-border mt-0.5 text-xs text-text-soft">
                Archived &amp; done (resurfaces on select)
              </div>
            {/if}
            <button
              type="button"
              role="option"
              class={`flex items-center gap-2 w-full border-0 text-text px-2 py-[6px] rounded-[6px] cursor-pointer text-left hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent ${idx === acIndex ? "bg-accent-soft" : "bg-transparent"}`}
              aria-selected={idx === acIndex ? "true" : "false"}
              data-topic-tone={tone >= 0 ? String(tone) : undefined}
              onmousedown={(ev) => {
                ev.preventDefault();
                applyAutocompleteItem(t);
              }}
            >
              <span class={topicDotClass(t.attention_state)}></span>
              <code class="inline-code text-xs">${t.slug}</code>
              <span class="flex-1 min-w-0 truncate text-[13px]">{t.title || ""}</span>
            </button>
          {/each}
        {/if}
      </div>
    {/if}

    {#if actionsMenuOpen}
      <div
        bind:this={actionsMenuEl}
        class="relative flex flex-col gap-0.5 p-[6px] mb-[6px] rounded-[10px] border border-border-strong bg-surface shadow-[0_8px_24px_rgba(0,0,0,0.14)] self-start max-w-[280px]"
        role="menu"
      >
        <button
          type="button"
          class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-[10px] py-[6px] text-[13px] cursor-pointer hover:bg-surface-alt"
          role="menuitem"
          onclick={() => {
            closeActionsMenu();
            fileInputEl?.click();
          }}
        >
          📎 Upload file to /work/in/
        </button>
        <button
          type="button"
          class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-[10px] py-[6px] text-[13px] cursor-pointer hover:bg-surface-alt"
          role="menuitem"
          onclick={() => {
            closeActionsMenu();
            openVaultPicker();
          }}
        >
          🗂 Attach from Obsidian Vault…
        </button>
        {#if sandboxEnabled}
          <button
            type="button"
            class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-[10px] py-[6px] text-[13px] cursor-pointer hover:bg-surface-alt"
            role="menuitem"
            onclick={() => {
              sandboxMode = nextSandboxMode(sandboxMode);
              closeActionsMenu();
            }}
          >
            🧪 {formatSandboxModeLabel(sandboxMode)} (click to cycle)
          </button>
        {/if}
        {#if canRecordVoice}
          <button
            type="button"
            class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-[10px] py-[6px] text-[13px] cursor-pointer hover:bg-surface-alt"
            role="menuitem"
            onclick={() => {
              closeActionsMenu();
              void toggleVoiceRecording();
            }}
          >
            {recording ? "⏹ Stop voice recording" : "🎙 Record voice note"}
          </button>
        {/if}
      </div>
    {/if}

    {#if activityStrip}
      {@render activityStrip()}
    {/if}

    {#if sandboxEnabled && sandboxMode !== "auto"}
      <div class="inline-flex items-center gap-[6px] self-start mb-1">
        <Badge
          text={formatSandboxModeLabel(sandboxMode)}
          variant={sandboxMode === "force" ? "info" : "warn"}
        />
        <button
          type="button"
          class="border-0 bg-transparent text-text-muted cursor-pointer px-0.5 py-0 text-[14px] leading-none"
          aria-label="Reset sandbox mode to Auto"
          onclick={() => {
            sandboxMode = "auto";
          }}
        >
          ×
        </button>
      </div>
    {/if}

    {#if recording}
      <div class="inline-flex items-center gap-[6px] self-start mb-1">
        <Badge text={`● Recording ${recSeconds}s`} variant="danger" />
        <button type="button" class="btn btn-sm" onclick={() => stopVoiceRecording()}>
          Stop &amp; Attach
        </button>
      </div>
    {/if}

    {#if replyTarget}
      <div class="flex items-center justify-between gap-2 px-[10px] py-1 rounded-[6px] bg-accent-soft border border-border">
        <span class="text-xs text-text-soft">
          Replying to {replyTarget.label}: {replyTarget.preview}
        </span>
        <button
          type="button"
          class="border-0 bg-transparent text-text-muted cursor-pointer px-0.5 py-0 text-[14px] leading-none"
          aria-label="Clear reply target"
          onclick={() => {
            replyTarget = null;
          }}
        >
          ×
        </button>
      </div>
    {/if}

    {#if pendingFiles.length > 0}
      <div class="flex flex-wrap gap-[6px]">
        {#each pendingFiles as f (f.id)}
          {@const isImg = Boolean(
            f.is_image || (f.mime_type && String(f.mime_type).startsWith("image/")),
          )}
          {@const previewURL = `${f.url || `/v1/assistant/files/${f.id}`}?inline=1`}
          <span class="inline-flex items-center gap-[6px] px-2 py-[3px] rounded-full border border-border-strong bg-bg max-w-full min-w-0 font-mono text-xs">
            {#if isImg}
              <img
                class="w-5 h-5 object-cover rounded-[4px] border border-border flex-none"
                src={previewURL}
                alt={f.name || "image"}
              />
            {/if}
            <span class="truncate max-w-[220px]">{f.name}</span>
            <button
              type="button"
              class="border-0 bg-transparent text-text-muted cursor-pointer px-0.5 py-0 text-[14px] leading-none"
              aria-label={`Remove ${f.name}`}
              onclick={() => {
                pendingFiles = pendingFiles.filter((it) => it.id !== f.id);
              }}
            >
              ×
            </button>
          </span>
        {/each}
      </div>
    {/if}

    <input
      bind:this={fileInputEl}
      type="file"
      multiple
      class="hidden"
      onchange={(ev) => {
        const files = Array.from(ev.currentTarget.files || []);
        void uploadSelectedFiles(files);
      }}
    />

    <div class="flex flex-nowrap items-end gap-[6px] min-w-0">
      <button
        bind:this={attachBtnEl}
        type="button"
        class="btn btn-sm flex-none h-[38px] min-h-[38px] min-w-[38px] w-[38px] p-0 rounded-full whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10"
        disabled={isEventsFeed || uploading}
        title="Attach files, Vault notes, Sandbox mode, or Voice"
        aria-label="Attachments and tools"
        aria-expanded={actionsMenuOpen ? "true" : "false"}
        onclick={(ev) => {
          ev.stopPropagation();
          onBeforeOpenActionsMenu?.();
          actionsMenuOpen = !actionsMenuOpen;
        }}
      >
        +
      </button>

      <button
        type="button"
        class={`btn btn-sm flex-none h-[38px] min-h-[38px] min-w-[38px] px-[10px] rounded-full whitespace-nowrap max-w-[140px] overflow-hidden text-ellipsis max-[768px]:h-10 max-[768px]:min-h-10 max-[640px]:w-[38px] max-[640px]:min-w-[38px] max-[640px]:p-0${currentLocState.button.active ? " border-accent text-accent-text bg-accent-soft" : ""}`}
        disabled={isEventsFeed}
        title={currentLocState.button.title}
        aria-label="Location sharing"
        aria-pressed={currentLocState.button.active ? "true" : "false"}
        onclick={() => locCtrl.openLocationModal("")}
      >
        <span>📍</span>
        {#if currentLocState.cityLabel}
          <span class="max-[640px]:hidden">{currentLocState.cityLabel}</span>
        {/if}
      </button>

      <textarea
        bind:this={inputEl}
        bind:value={rawText}
        class="flex-1 min-w-0 resize-none h-[38px] min-h-[38px] max-h-[128px] px-[14px] py-2 rounded-[20px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-bg text-text font-sans text-[14px] leading-[1.35] overflow-y-hidden transition-[border-color,box-shadow] duration-140 placeholder:text-text-soft placeholder:opacity-85 placeholder:whitespace-nowrap placeholder:overflow-hidden placeholder:text-ellipsis max-[768px]:text-[16px] max-[768px]:h-10 max-[768px]:min-h-10"
        rows={1}
        disabled={isEventsFeed}
        title={isEventsFeed
          ? "#events is a live zero-token Fleet event feed (read-only)"
          : COMPOSER_TOOLTIP}
        placeholder={isEventsFeed ? "#events is read-only" : "Message assistant…"}
        oninput={handleInput}
        onclick={updateAutocompleteFromCaret}
        onfocus={() => onFocusInput?.()}
        onpaste={handlePaste}
        onkeydown={handleKeydown}
      ></textarea>

      {#if showCompactCancel}
        <button
          type="button"
          class="btn btn-sm btn-danger flex-none h-[38px] min-h-[38px] min-w-[38px] px-[10px] rounded-full whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10"
          disabled={cancellingRun}
          title="Cancel active run"
          aria-label="Cancel active run"
          onclick={() => void onCancelRun?.()}
        >
          ■
        </button>
      {/if}

      {#if showCancelPrimary}
        <button
          type="button"
          class="btn btn-sm btn-danger flex-none h-[38px] min-h-[38px] px-[15px] rounded-full font-semibold whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10 max-[480px]:w-10 max-[480px]:min-w-10 max-[480px]:p-0"
          disabled={cancellingRun || isEventsFeed}
          title="Cancel active run"
          aria-label="Cancel active run"
          onclick={() => void onCancelRun?.()}
        >
          <SvgIcon paths={["M6 6h12v12H6z"]} className="w-[15px] h-[15px] flex-none" />
          <span class="max-[480px]:hidden">{cancellingRun ? "Stopping…" : "Stop"}</span>
        </button>
      {:else}
        <button
          type="button"
          class="btn btn-sm btn-primary flex-none h-[38px] min-h-[38px] px-[15px] rounded-full font-semibold whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10 max-[480px]:w-10 max-[480px]:min-w-10 max-[480px]:p-0"
          disabled={isEventsFeed}
          title="Send message"
          aria-label="Send message"
          onclick={() => void submitSend()}
        >
          <SvgIcon paths={["M12 19V5", "M5 12l7-7 7 7"]} className="w-[15px] h-[15px] flex-none" />
          <span class="max-[480px]:hidden">Send</span>
        </button>
      {/if}
    </div>
  </div>
</section>
