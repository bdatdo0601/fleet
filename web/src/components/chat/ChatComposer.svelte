<script lang="ts">
  import { onDestroy, onMount, type Snippet, tick, untrack } from 'svelte';
  import { openFollowUpModal } from '../../lib/agentsModals';
  import { COMPOSER_TOOLTIP, computeComposerHeight, nextSandboxMode, type SandboxMode } from '../../lib/chat/composer';
  import {
    type ComposerActionPopoverState, type ComposerAssistState, type ComposerFastPathHint,
    createComposerAssistController, createInitialAssistState, type SubmitPhase,
  } from '../../lib/chat/composerAssist';
  import {
    bindComposerWindowEvents, buildComposerClientContext, buildComposerReplyTarget,
    type ComposerDraftState, type ComposerReplyTarget, canUseBrowserVoiceRecorder,
    createChatLocationController, createComposerUploadManager, createVoiceRecorder,
    extractClipboardFiles, extractDroppedFiles, loadComposerDraft, type PendingAttachment,
    routeComposerKeydown, saveComposerDraft,
  } from '../../lib/chat/composerMedia';
  import { createComposerSubmitController } from '../../lib/chat/composerSubmitHelpers';
  import type { ChatLocationState, LocationPrecision } from '../../lib/chat/location';
  import type { TopicRecord } from '../../lib/chat/topics';
  import type { JsonObject } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatMessage } from '../../lib/types';
  import ChatComposerActionPopover from './ChatComposerActionPopover.svelte';
  import ChatComposerActionsMenu from './ChatComposerActionsMenu.svelte';
  import ChatComposerAssistBar from './ChatComposerAssistBar.svelte';
  import ChatComposerAutocomplete from './ChatComposerAutocomplete.svelte';
  import ChatComposerSubmitButtons from './ChatComposerSubmitButtons.svelte';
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
    selectedModel?: string;
    hasVaultGrant?: boolean;
    activeRunHeadline?: string;
    replyTarget?: ReplyTarget | null;
    activityStrip?: Snippet;
    onSend?: (draft: ComposerDraftState) => Promise<void> | void;
    onSendPrompt?: (promptText: string) => Promise<void> | void;
    onCancelRun?: () => Promise<void> | void;
    onRunFastPath?: (draft: ComposerDraftState, fp: ComposerFastPathHint) => Promise<void> | void;
    onExecuteActionForm?: (
      popover: ComposerActionPopoverState,
      data: JsonObject
    ) =>
      | Promise<{ close: boolean; updatedPopover?: ComposerActionPopoverState }>
      | { close: boolean; updatedPopover?: ComposerActionPopoverState };
    onSwitchChannel?: (channelId: string, draftText: string) => void;
    onQuickGrant?: () => void;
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
    selectedModel = '',
    hasVaultGrant = false,
    activeRunHeadline = '',
    replyTarget = $bindable<ReplyTarget | null>(null),
    activityStrip,
    onSend,
    onSendPrompt,
    onCancelRun,
    onRunFastPath,
    onExecuteActionForm,
    onSwitchChannel,
    onQuickGrant,
    onBeforeOpenActionsMenu,
    onWorkspaceMutated,
    onFocusInput,
  }: Props = $props();

  let rawText = $state('');
  let sandboxMode = $state<SandboxMode>('auto');
  let pendingFiles = $state<PendingAttachment[]>([]);
  let submitPhase = $state<SubmitPhase>('idle');
  let actionPopover = $state<ComposerActionPopoverState | null>(null);
  let uploading = $state(false);
  const submitting = $derived(submitPhase !== 'idle');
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
  const attachDisabled = $derived(isEventsFeed || submitting || uploading);
  const submitDisabled = $derived(attachDisabled || recording || cancellingRun || !hasDraftContent);
  const showCancelPrimary = $derived(Boolean(hasActiveRun && onCancelRun && !hasDraftContent));
  const showCompactCancel = $derived(Boolean(hasActiveRun && onCancelRun && hasDraftContent));
  const showSteerActions = $derived(Boolean(canSteerActiveRun && hasDraftContent && !showCancelPrimary));

  let locState = $state<ChatLocationState | null>(null);
  let assistState = $state<ComposerAssistState>(createInitialAssistState());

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

  const assistCtrl = untrack(() =>
    createComposerAssistController({
      onStateChange: (next) => {
        assistState = next;
      },
      onWarmLocation: () => {
        void locCtrl.acquireQuickLocationForSend();
      },
    })
  );

  const currentLocState = $derived(locState ?? locCtrl.getState());
  const deliveryPref = $derived(assistState.response?.delivery?.mode ?? 'steer');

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
    actionPopover = null;

    if (clearFiles) {
      pendingFiles = [];
    }

    if (!isEventsFeed) {
      saveComposerDraft(activeChannel, '');
    }

    acRef?.hide();
    assistCtrl.reset();
    void tick().then(resizeComposer);
  }

  function handleInput(ev: Event & { currentTarget: HTMLTextAreaElement }) {
    rawText = ev.currentTarget.value;

    if (!isEventsFeed) {
      saveComposerDraft(activeChannel, rawText);
    }

    resizeComposer();
    acRef?.updateFromCaret();
  }

  function handlePaste(ev: ClipboardEvent) {
    const files = extractClipboardFiles(ev);

    if (!attachDisabled && files.length > 0) {
      ev.preventDefault();
      void uploadMgr.upload(files);
    }
  }

  function handleDrop(ev: DragEvent) {
    ev.preventDefault();

    if (!attachDisabled) {
      void uploadMgr.upload(extractDroppedFiles(ev));
    }
  }

  const submitCtrl = untrack(() =>
    createComposerSubmitController({
      getSubmitDisabled: () => submitDisabled,
      getCanSteerActiveRun: () => canSteerActiveRun,
      getChannel: () => activeChannel,
      getFocusedTopicId: () => focusedTopicId,
      getTimezone: () => locCtrl.browserTimezone(),
      getDraftState,
      getAssistState: () => assistState,
      getPopover: () => actionPopover,
      setPopover: (next) => { actionPopover = next; },
      setSubmitPhase: (phase) => { submitPhase = phase; },
      clearAfterSend,
      closeMenus: () => {
        closeActionsMenu();
        acRef?.hide();
      },
      assistCtrl,
      onToast: (msg, level) => appStore.toast(msg, level),
      getOnSend: () => onSend,
      getOnRunFastPath: () => onRunFastPath,
      getOnExecuteActionForm: () => onExecuteActionForm,
    })
  );

  export function stopVoiceRecording() { voiceRecorder.stop(); }

  export function clearReplyAndInput() { resetInputState(false); }

  export function closeActionsMenu() { actionsMenuOpen = false; }

  export function focusInput() { inputEl?.focus(); }

  export function acquireQuickLocationForSend() { return locCtrl.acquireQuickLocationForSend(); }

  export function openLocationModal(followUpPrompt = '') { locCtrl.openLocationModal(followUpPrompt); }

  export function openActionPopover(next: ComposerActionPopoverState) { actionPopover = next; }

  export function getDraftState() { return { rawText, pendingFiles: pendingFiles.slice(), replyTarget, sandboxMode } satisfies ComposerDraftState; }

  export function getClientContextPayload() { return buildComposerClientContext(locCtrl.getPrecision(), locCtrl.browserTimezone()); }

  export function prefillText(text: string) { const next = String(text || ''); applyDraftText(next, next.length); }

  export function clearAfterSend(expected?: ComposerDraftState) {
    if (!expected || (expected.rawText === rawText && expected.replyTarget === replyTarget &&
      expected.pendingFiles.length === pendingFiles.length && expected.pendingFiles.every((f, i) => f.id === pendingFiles[i].id))) {
      resetInputState(true);
    }
  }

  function handleSwitchChannelChip(targetChannel: string) {
    const text = rawText;
    resetInputState(false);

    if (targetChannel) {
      saveComposerDraft(targetChannel, text);
      onSwitchChannel?.(targetChannel, text);
    }
  }

  export function setReplyTarget(msg: ChatMessage | null) {
    if (submitting) { return; }

    replyTarget = buildComposerReplyTarget(msg, topicById, channelTopics);

    if (replyTarget) { inputEl?.focus(); }
  }

  $effect(() => {
    const ch = activeChannel;

    if (prevChannel !== ch) {
      prevChannel = ch;
      actionsMenuOpen = false;
      actionPopover = null;
      acRef?.hide();
      assistCtrl.reset();
      rawText = isEventsFeed ? '' : loadComposerDraft(ch);
      void tick().then(resizeComposer);
    }
  });

  $effect(() => {
    if (submitting) {
      return;
    }

    assistCtrl.schedule({
      channel: activeChannel,
      draft: rawText,
      focusedTopicId,
      replyToId: replyTarget?.msgId || 0,
      pendingFileCount: pendingFiles.length,
      pendingFileNames: pendingFiles.map(f => f.name).filter(Boolean),
      hasActiveRun,
      canSteerActiveRun,
      activeRunHeadline,
      selectedModel,
      sandboxMode,
      locationActive: currentLocState.button.active,
      hasVaultGrant,
      isEventsFeed,
    });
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
      closeMenu: closeActionsMenu,
      onLocationUpdated: (resolved) => locCtrl.handleLocationUpdated(resolved),
    })
  );

  onDestroy(() => {
    stopVoiceRecording();
    uploadMgr.abort();
    assistCtrl.dispose();
  });

  const CIRCLE_BTN_CLS = 'btn btn-sm flex-none h-[38px] min-h-[38px] min-w-[38px] rounded-full whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10';
</script>

<svelte:window onresize={resizeComposer} />

<section
  class="flex-none bg-surface-glass backdrop-blur-[10px] border-t border-border-subtle pt-[6px] pr-[max(12px,env(safe-area-inset-right))] pb-[max(8px,env(safe-area-inset-bottom))] pl-[max(12px,env(safe-area-inset-left))] kb-open:pb-[6px] in-data-[drawer-open]:min-[1100px]:mr-[var(--chat-drawer-w,360px)]"
  aria-label="Message composer"
  aria-busy={submitting}
  data-update-busy={uploading || recording || cancellingRun || pendingFiles.length > 0 || Boolean(replyTarget) || sandboxMode !== 'auto'}
  ondragover={(ev) => ev.preventDefault()}
  ondrop={handleDrop}
>
  <div class="relative max-w-[960px] w-full mx-auto flex flex-col gap-[6px]">
    {#if actionPopover}
      <ChatComposerActionPopover
        popover={actionPopover}
        busy={submitPhase === 'executing'}
        onSubmit={(data) => void submitCtrl.submitActionPopover(data)}
        onClose={() => { actionPopover = null; }}
        onAskAssistant={() => void submitCtrl.askAssistantFromPopover()}
      />
    {/if}

    <ChatComposerAutocomplete
      bind:this={acRef}
      {rawText}
      {channelTopics}
      {isEventsFeed}
      getCaretPos={() => inputEl?.selectionStart ?? rawText.length}
      onApply={applyDraftText}
    />

    <fieldset disabled={submitting} class="contents disabled:[&_button]:cursor-default disabled:[&_button]:opacity-60">
      <ChatComposerAssistBar
        {submitDisabled}
        {assistState}
        {rawText}
        {focusedTopicId}
        {replyTarget}
        {channelTopics}
        autocompleteOpen={acRef?.isOpen() ?? false}
        preparingForm={submitPhase === 'preparing'}
        onSelectTopicOverride={(ov) => assistCtrl.setTopicOverride(ov)}
        onRunFastPath={(fp) => void submitCtrl.submitSend(undefined, false, fp)}
        onOpenForm={(fp) => void submitCtrl.openActionForm(fp)}
        onReviewOverlap={(peer, task) => {
          const draft = getDraftState();
          const channel = activeChannel;
          openFollowUpModal(peer.value, () => {
            if (channel === activeChannel) {
              clearAfterSend(draft);
            }
          }, { label: peer.label, request: draft.rawText, task });
        }}
        onDismissFastPath={() => assistCtrl.dismissFastPath()}
        onToggleModelTier={() => assistCtrl.toggleModelTier()}
        onAttachFile={() => fileInputEl?.click()}
        onOpenLocation={() => locCtrl.openLocationModal('')}
        onQuickGrant={() => onQuickGrant?.()}
        onForceSandbox={() => {
          sandboxMode = 'force';
        }}
        onSwitchChannel={handleSwitchChannelChip}
        onPickSlotOption={(kind, opt) => assistCtrl.applySlotOption(kind, opt)}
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
    actionPopover = null;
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
    </fieldset>

    <div class="flex flex-nowrap items-end gap-[6px] min-w-0">
      <button
        bind:this={attachBtnEl}
        type="button"
        class={`${CIRCLE_BTN_CLS} w-[38px] p-0`}
        disabled={attachDisabled}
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
        disabled={isEventsFeed || submitting}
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
        data-chat-draft={activeChannel}
        value={rawText}
        class="flex-1 min-w-0 resize-none h-[38px] min-h-[38px] max-h-[128px] px-[14px] py-2 rounded-[20px] border border-[color-mix(in_srgb,var(--border-strong)_78%,transparent)] bg-bg text-text font-sans text-[14px] leading-[1.35] overflow-y-hidden transition-[border-color,box-shadow] duration-140 placeholder:text-text-soft placeholder:opacity-85 placeholder:whitespace-nowrap placeholder:overflow-hidden placeholder:text-ellipsis max-[768px]:text-[16px] max-[768px]:h-10 max-[768px]:min-h-10"
        rows={1}
        readonly={submitting}
        disabled={isEventsFeed}
        title={isEventsFeed ? '#events is a live zero-token Fleet event feed (read-only)' : COMPOSER_TOOLTIP}
        placeholder={isEventsFeed ? '#events is read-only' : canSteerActiveRun ? 'Steer active run…' : 'Message assistant…'}
        oninput={handleInput}
        onclick={() => !submitting && acRef?.updateFromCaret()}
        onfocus={() => onFocusInput?.()}
        onpaste={handlePaste}
        onkeydown={(ev) => routeComposerKeydown(ev, acRef, () => void submitCtrl.submitSend(), submitCtrl.handleTabAssist)}
      ></textarea>

      <ChatComposerSubmitButtons
        {isEventsFeed}
        {submitting}
        {submitPhase}
        {submitDisabled}
        {cancellingRun}
        {showCompactCancel}
        {showCancelPrimary}
        {showSteerActions}
        {deliveryPref}
        {onCancelRun}
        onSubmitSend={(mode, cancelFirst) => void submitCtrl.submitSend(mode, cancelFirst)}
      />
    </div>
  </div>
</section>
