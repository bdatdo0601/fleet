<script lang="ts">
  import { onDestroy, onMount, type Snippet, tick, untrack } from 'svelte';
  import {
    COMPOSER_TOOLTIP,
    computeComposerHeight,
    nextSandboxMode,
    type SandboxMode,
  } from '../../lib/chat/composer';
  import {
    bindComposerWindowEvents,
    buildComposerClientContext,
    buildComposerReplyTarget,
    type ComposerDraftState,
    type ComposerReplyTarget,
    canUseBrowserVoiceRecorder,
    createChatLocationController,
    createComposerUploadManager,
    createVoiceRecorder,
    extractClipboardFiles,
    extractDroppedFiles,
    loadComposerDraft,
    type PendingAttachment,
    routeComposerKeydown,
    saveComposerDraft,
  } from '../../lib/chat/composerMedia';
  import type { ChatLocationState, LocationPrecision } from '../../lib/chat/location';
  import type { TopicRecord } from '../../lib/chat/topics';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatMessage } from '../../lib/types';
  import SvgIcon from '../SvgIcon.svelte';
  import ChatComposerActionsMenu from './ChatComposerActionsMenu.svelte';
  import ChatComposerAutocomplete from './ChatComposerAutocomplete.svelte';
  import ChatLocationModal from './ChatLocationModal.svelte';
  import ChatVaultPickerModal, { type ImportedFileItem } from './ChatVaultPickerModal.svelte';

  export type { ComposerDraftState, PendingAttachment };

  export type ReplyTarget = ComposerReplyTarget;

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
    canSteerActiveRun?: boolean;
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
    activeChannel = 'general',
    focusedTopicId = '',
    channelTopics = [],
    topicById,
    isEventsFeed = false,
    sandboxEnabled = false,
    transcribeEnabled = false,
    locationPrecision = 'coarse',
    hasActiveRun = false,
    canSteerActiveRun = false,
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

  let rawText = $state('');
  let sandboxMode = $state<SandboxMode>('auto');
  let pendingFiles = $state<PendingAttachment[]>([]);
  let uploading = $state(false);
  let actionsMenuOpen = $state(false);
  let recording = $state(false);
  let recSeconds = $state(0);

  let inputEl = $state<HTMLTextAreaElement | null>(null);
  let fileInputEl = $state<HTMLInputElement | null>(null);
  let attachBtnEl = $state<HTMLButtonElement | null>(null);
  let actionsMenuEl = $state<HTMLDivElement | null>(null);
  let acRef = $state<ChatComposerAutocomplete | null>(null);
  let prevChannel: string | null = null;

  const canRecordVoice = $derived(transcribeEnabled && canUseBrowserVoiceRecorder());
  const hasDraftContent = $derived(rawText.trim().length > 0 || pendingFiles.length > 0);
  const showCancelPrimary = $derived(Boolean(hasActiveRun && onCancelRun && !hasDraftContent));
  const showCompactCancel = $derived(Boolean(hasActiveRun && onCancelRun && hasDraftContent));
  const showSteerActions = $derived(Boolean(canSteerActiveRun && hasDraftContent && !showCancelPrimary));

  let locState = $state<ChatLocationState | null>(null);

  const locCtrl = untrack(() =>
    createChatLocationController({
      isEventsFeed,
      initialPrecision: locationPrecision,
      sendMessage: (promptText: string) => onSendPrompt?.(promptText),
      onStateChange: (next) => { locState = next; },
      onToast: (msg, kind) => appStore.toast(msg, kind),
      onOpenModal: (mode, followUpPrompt) => {
        appStore.openModal(
          mode === 'opt-in' ? 'Share Approximate Location?' : 'Location Sharing Active',
          ChatLocationModal,
          { controller: locCtrl, mode, followUpPrompt }
        );
      },
    })
  );

  const currentLocState = $derived(locState ?? locCtrl.getState());

  const uploadMgr = createComposerUploadManager({
    getChannel: () => activeChannel,
    getTopicId: () => focusedTopicId,
    setUploading: (v) => { uploading = v; },
    onUploaded: (items) => {
      pendingFiles = [...pendingFiles, ...items];
      onWorkspaceMutated?.();
    },
    onResetInput: () => {
      if (fileInputEl) {
        fileInputEl.value = '';
      }
    },
    onToast: (msg, kind) => appStore.toast(msg, kind),
  });

  const voiceRecorder = createVoiceRecorder({
    onRecordingChange: (next) => { recording = next; },
    onSecondsChange: (secs) => { recSeconds = secs; },
    onRecordedFile: (file) => void uploadMgr.upload([file]),
    onToast: (msg, kind) => appStore.toast(msg, kind),
  });

  function resizeComposer() {
    if (!inputEl) {
      return;
    }

    const { height, overflowY } = computeComposerHeight(inputEl, 128);
    inputEl.style.height = height;
    inputEl.style.overflowY = overflowY;
  }

  function applyDraftText(nextVal: string, caret: number) {
    rawText = nextVal;

    if (!isEventsFeed) {
      saveComposerDraft(activeChannel, nextVal);
    }

    void tick().then(() => {
      if (inputEl) {
        inputEl.value = nextVal;
        inputEl.setSelectionRange(caret, caret);
        resizeComposer();
        inputEl.focus();
      }
    });
  }

  function resetInputState(clearFiles: boolean) {
    rawText = '';
    replyTarget = null;

    if (clearFiles) {
      pendingFiles = [];
    }

    if (!isEventsFeed) {
      saveComposerDraft(activeChannel, '');
    }

    acRef?.hide();
    void tick().then(resizeComposer);
  }

  function handleInput() {
    if (!isEventsFeed) {
      saveComposerDraft(activeChannel, rawText);
    }

    resizeComposer();
    acRef?.updateFromCaret();
  }

  function handlePaste(ev: ClipboardEvent) {
    const files = extractClipboardFiles(ev);

    if (files.length > 0) {
      ev.preventDefault();
      void uploadMgr.upload(files);
    }
  }

  function handleDrop(ev: DragEvent) {
    ev.preventDefault();

    if (!isEventsFeed) {
      void uploadMgr.upload(extractDroppedFiles(ev));
    }
  }

  async function submitSend(deliveryMode?: 'steer' | 'queue') {
    if (!isEventsFeed) {
      const mode = deliveryMode ?? (canSteerActiveRun ? 'steer' : 'queue');
      await onSend?.({ ...getDraftState(), deliveryMode: mode });
    }
  }

  export function stopVoiceRecording() {
    voiceRecorder.stop();
  }

  export function clearAfterSend() {
    resetInputState(true);
  }

  export function clearReplyAndInput() {
    resetInputState(false);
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

  export function openLocationModal(followUpPrompt = '') {
    locCtrl.openLocationModal(followUpPrompt);
  }

  export function getDraftState() {
    return { rawText, pendingFiles: pendingFiles.slice(), replyTarget, sandboxMode } satisfies ComposerDraftState;
  }

  export function prefillText(text: string) {
    const next = String(text || '');
    applyDraftText(next, next.length);
  }

  export function setReplyTarget(msg: ChatMessage | null) {
    replyTarget = buildComposerReplyTarget(msg, topicById, channelTopics);

    if (replyTarget) {
      inputEl?.focus();
    }
  }

  export function getClientContextPayload() {
    return buildComposerClientContext(locCtrl.getPrecision(), locCtrl.browserTimezone());
  }

  $effect(() => {
    const ch = activeChannel;
    const feed = isEventsFeed;

    if (prevChannel !== ch) {
      prevChannel = ch;
      actionsMenuOpen = false;
      acRef?.hide();
      rawText = feed ? '' : loadComposerDraft(ch);
      void tick().then(resizeComposer);
    }
  });

  $effect(() => {
    if (!isEventsFeed) {
      void locCtrl.fetchLocationStatus();
    }
  });

  onMount(() =>
    bindComposerWindowEvents({
      isMenuOpen: () => actionsMenuOpen,
      getMenuEl: () => actionsMenuEl,
      getAttachBtnEl: () => attachBtnEl,
      closeMenu: () => {
        actionsMenuOpen = false;
      },
      onLocationUpdated: (resolved) => locCtrl.handleLocationUpdated(resolved),
    })
  );

  onDestroy(() => {
    stopVoiceRecording();
    uploadMgr.abort();
  });

  const CIRCLE_BTN_CLS =
    'btn btn-sm flex-none h-[38px] min-h-[38px] min-w-[38px] rounded-full whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10';

  const PILL_ACTION_CLS =
    'btn btn-sm flex-none h-[38px] min-h-[38px] px-[15px] rounded-full font-semibold whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10 max-[480px]:w-10 max-[480px]:min-w-10 max-[480px]:p-0';
</script>

<section
  class="flex-none bg-surface-glass backdrop-blur-[10px] border-t border-border-subtle pt-[6px] pr-[max(12px,env(safe-area-inset-right))] pb-[max(8px,env(safe-area-inset-bottom))] pl-[max(12px,env(safe-area-inset-left))] kb-open:pb-[6px] in-data-[drawer-open]:min-[1100px]:mr-[var(--chat-drawer-w,360px)]"
  aria-label="Message composer"
  ondragover={(ev) => ev.preventDefault()}
  ondrop={handleDrop}
>
  <div class="relative max-w-[960px] w-full mx-auto flex flex-col gap-[6px]">
    <ChatComposerAutocomplete
      bind:this={acRef}
      {rawText}
      {channelTopics}
      {isEventsFeed}
      getCaretPos={() => inputEl?.selectionStart ?? rawText.length}
      onApply={applyDraftText}
    />

    <ChatComposerActionsMenu
      open={actionsMenuOpen}
      bind:menuEl={actionsMenuEl}
      {sandboxEnabled}
      {sandboxMode}
      {canRecordVoice}
      {recording}
      {recSeconds}
      {replyTarget}
      {pendingFiles}
      {activityStrip}
      onUploadFile={() => {
        closeActionsMenu();
        fileInputEl?.click();
      }}
      onOpenVaultPicker={() => {
        closeActionsMenu();
        appStore.openModal('Attach from Assistant Vault', ChatVaultPickerModal, {
          channel: activeChannel,
          topicId: focusedTopicId,
          onImported: (file: ImportedFileItem) => {
            pendingFiles = [...pendingFiles, file];
            onWorkspaceMutated?.();
          },
        });
      }}
      onCycleSandboxMode={() => {
        sandboxMode = nextSandboxMode(sandboxMode);
        closeActionsMenu();
      }}
      onToggleVoiceRecording={() => {
        closeActionsMenu();
        void voiceRecorder.toggle();
      }}
      onResetSandboxMode={() => {
        sandboxMode = 'auto';
      }}
      onStopVoiceRecording={stopVoiceRecording}
      onClearReplyTarget={() => {
        replyTarget = null;
      }}
      onRemoveFile={(fileId) => {
        pendingFiles = pendingFiles.filter((it) => it.id !== fileId);
      }}
    />

    <input
      bind:this={fileInputEl}
      type="file"
      multiple
      class="hidden"
      onchange={(ev) => void uploadMgr.upload(Array.from(ev.currentTarget.files || []))}
    />

    <div class="flex flex-nowrap items-end gap-[6px] min-w-0">
      <button
        bind:this={attachBtnEl}
        type="button"
        class={`${CIRCLE_BTN_CLS} w-[38px] p-0`}
        disabled={isEventsFeed || uploading}
        title="Attach files, Vault notes, Sandbox mode, or Voice"
        aria-label="Attachments and tools"
        aria-expanded={actionsMenuOpen ? 'true' : 'false'}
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
        class={`${CIRCLE_BTN_CLS} px-[10px] max-w-[140px] overflow-hidden text-ellipsis max-[640px]:w-[38px] max-[640px]:min-w-[38px] max-[640px]:p-0${currentLocState.button.active ? ' border-accent text-accent-text bg-accent-soft' : ''}`}
        disabled={isEventsFeed}
        title={currentLocState.button.title}
        aria-label="Location sharing"
        aria-pressed={currentLocState.button.active ? 'true' : 'false'}
        onclick={() => locCtrl.openLocationModal('')}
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
        title={isEventsFeed ? '#events is a live zero-token Fleet event feed (read-only)' : COMPOSER_TOOLTIP}
        placeholder={isEventsFeed ? '#events is read-only' : canSteerActiveRun ? 'Steer active run…' : 'Message assistant…'}
        oninput={handleInput}
        onclick={() => acRef?.updateFromCaret()}
        onfocus={() => onFocusInput?.()}
        onpaste={handlePaste}
        onkeydown={(ev) => routeComposerKeydown(ev, acRef, () => void submitSend())}
      ></textarea>

      {#if showCompactCancel}
        <button
          type="button"
          class={`${CIRCLE_BTN_CLS} btn-danger px-[10px]`}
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
          class={`${PILL_ACTION_CLS} btn-danger`}
          disabled={cancellingRun || isEventsFeed}
          title="Cancel active run"
          aria-label="Cancel active run"
          onclick={() => void onCancelRun?.()}
        >
          <SvgIcon paths={['M6 6h12v12H6z']} className="w-[15px] h-[15px] flex-none" />
          <span class="max-[480px]:hidden">{cancellingRun ? 'Stopping…' : 'Stop'}</span>
        </button>
      {:else if showSteerActions}
        <button
          type="button"
          class={`${CIRCLE_BTN_CLS} btn-ghost px-[11px] font-medium text-text-soft`}
          disabled={isEventsFeed}
          title="Queue message after active run"
          aria-label="Queue message"
          onclick={() => void submitSend('queue')}
        >
          Queue
        </button>
        <button
          type="button"
          class={`${PILL_ACTION_CLS} btn-primary`}
          disabled={isEventsFeed}
          title="Steer active run at next step"
          aria-label="Steer active run"
          onclick={() => void submitSend('steer')}
        >
          <SvgIcon paths={['M12 19V5', 'M5 12l7-7 7 7']} className="w-[15px] h-[15px] flex-none" />
          <span class="max-[480px]:hidden">Steer</span>
        </button>
      {:else}
        <button
          type="button"
          class={`${PILL_ACTION_CLS} btn-primary`}
          disabled={isEventsFeed}
          title="Send message"
          aria-label="Send message"
          onclick={() => void submitSend()}
        >
          <SvgIcon paths={['M12 19V5', 'M5 12l7-7 7 7']} className="w-[15px] h-[15px] flex-none" />
          <span class="max-[480px]:hidden">Send</span>
        </button>
      {/if}
    </div>
  </div>
</section>
