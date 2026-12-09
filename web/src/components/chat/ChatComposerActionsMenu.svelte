<script lang="ts">
  import type { Snippet } from 'svelte';
  import { formatSandboxModeLabel, type SandboxMode } from '../../lib/chat/composer';
  import type { ComposerReplyTarget, PendingAttachment } from '../../lib/chat/composerMedia';
  import Badge from '../Badge.svelte';

  interface Props {
    open: boolean;
    menuEl?: HTMLDivElement | null;
    sandboxEnabled: boolean;
    sandboxMode: SandboxMode;
    canRecordVoice: boolean;
    recording: boolean;
    recSeconds: number;
    replyTarget: ComposerReplyTarget | null;
    pendingFiles: readonly PendingAttachment[];
    activityStrip?: Snippet;
    onUploadFile: () => void;
    onOpenVaultPicker: () => void;
    onCycleSandboxMode: () => void;
    onToggleVoiceRecording: () => void;
    onResetSandboxMode: () => void;
    onStopVoiceRecording: () => void;
    onClearReplyTarget: () => void;
    onRemoveFile: (fileId: string) => void;
  }

  let {
    open,
    menuEl = $bindable<HTMLDivElement | null>(null),
    sandboxEnabled,
    sandboxMode,
    canRecordVoice,
    recording,
    recSeconds,
    replyTarget,
    pendingFiles,
    activityStrip,
    onUploadFile,
    onOpenVaultPicker,
    onCycleSandboxMode,
    onToggleVoiceRecording,
    onResetSandboxMode,
    onStopVoiceRecording,
    onClearReplyTarget,
    onRemoveFile,
  }: Props = $props();

  const MENU_ITEM_CLS =
    'flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-[10px] py-[6px] text-[13px] cursor-pointer hover:bg-surface-alt';

  const DISMISS_BTN_CLS =
    'border-0 bg-transparent text-text-muted cursor-pointer px-0.5 py-0 text-[14px] leading-none';
</script>

{#if open}
  <div
    bind:this={menuEl}
    class="relative flex flex-col gap-0.5 p-[6px] mb-[6px] rounded-[10px] border border-border-strong bg-surface shadow-[0_8px_24px_rgba(0,0,0,0.14)] self-start max-w-[280px]"
    role="menu"
  >
    <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={onUploadFile}>
      📎 Upload file to /work/in/
    </button>
    <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={onOpenVaultPicker}>
      🗂 Attach from Obsidian Vault…
    </button>
    {#if sandboxEnabled}
      <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={onCycleSandboxMode}>
        🧪 {formatSandboxModeLabel(sandboxMode)} (click to cycle)
      </button>
    {/if}
    {#if canRecordVoice}
      <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={onToggleVoiceRecording}>
        {recording ? '⏹ Stop voice recording' : '🎙 Record voice note'}
      </button>
    {/if}
  </div>
{/if}

{#if activityStrip}
  {@render activityStrip()}
{/if}

{#if sandboxEnabled && sandboxMode !== 'auto'}
  <div class="inline-flex items-center gap-[6px] self-start mb-1">
    <Badge text={formatSandboxModeLabel(sandboxMode)} variant={sandboxMode === 'force' ? 'info' : 'warn'} />
    <button type="button" class={DISMISS_BTN_CLS} aria-label="Reset sandbox mode to Auto" onclick={onResetSandboxMode}>
      ×
    </button>
  </div>
{/if}

{#if recording}
  <div class="inline-flex items-center gap-[6px] self-start mb-1">
    <Badge text={`● Recording ${recSeconds}s`} variant="danger" />
    <button type="button" class="btn btn-sm" onclick={onStopVoiceRecording}>Stop &amp; Attach</button>
  </div>
{/if}

{#if replyTarget}
  <div class="flex items-center justify-between gap-2 px-[10px] py-1 rounded-[6px] bg-accent-soft border border-border">
    <span class="text-xs text-text-soft">Replying to {replyTarget.label}: {replyTarget.preview}</span>
    <button type="button" class={DISMISS_BTN_CLS} aria-label="Clear reply target" onclick={onClearReplyTarget}>
      ×
    </button>
  </div>
{/if}

{#if pendingFiles.length > 0}
  <div class="flex flex-wrap gap-[6px]">
    {#each pendingFiles as f (f.id)}
      {@const isImg = Boolean(f.is_image || (f.mime_type && String(f.mime_type).startsWith('image/')))}
      {@const previewURL = `${f.url || `/v1/assistant/files/${f.id}`}?inline=1`}
      <span class="inline-flex items-center gap-[6px] px-2 py-[3px] rounded-full border border-border-strong bg-bg max-w-full min-w-0 font-mono text-xs">
        {#if isImg}
          <img class="w-5 h-5 object-cover rounded-[4px] border border-border flex-none" src={previewURL} alt={f.name || 'image'} />
        {/if}
        <span class="truncate max-w-[220px]">{f.name}</span>
        <button
          type="button"
          class={DISMISS_BTN_CLS}
          aria-label={`Remove ${f.name}`}
          onclick={() => onRemoveFile(f.id)}
        >
          ×
        </button>
      </span>
    {/each}
  </div>
{/if}
