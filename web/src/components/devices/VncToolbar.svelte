<script lang="ts">
  import { onDestroy } from 'svelte';
  import { appStore } from '../../lib/stores/app.svelte';
  import { sendTextToVnc, VNC_KEYS, type VncRfbClient } from '../../lib/vncClient';
  import Badge from '../Badge.svelte';

  type ConnState = 'idle' | 'connecting' | 'connected' | 'disconnected' | 'error';

  type ViewMode = 'fit' | 'pan' | 'mouse';

  type ModifierId = 'ctrl' | 'alt' | 'cmd' | 'shift';

  interface Props {
    connState: ConnState;
    desktopName: string;
    expiresAt: string;
    viewMode: ViewMode;
    viewOnly: boolean;
    fullscreenActive: boolean;
    canFullscreen: boolean;
    locking: boolean;
    remoteClipboard: string;
    rfb: VncRfbClient | null;
    vncUrl?: string;
    onSetViewMode: (mode: ViewMode) => void;
    onToggleViewOnly: () => void;
    onToggleFullscreen: () => void;
    onShowAppLink?: () => void;
    onReconnect: () => void;
    onLockAndClose: () => void;
  }

  let {
    connState,
    desktopName,
    expiresAt,
    viewMode,
    viewOnly,
    fullscreenActive,
    canFullscreen,
    locking,
    remoteClipboard,
    rfb,
    vncUrl = '',
    onSetViewMode,
    onToggleViewOnly,
    onToggleFullscreen,
    onShowAppLink,
    onReconnect,
    onLockAndClose,
  }: Props = $props();

  let keysOpen = $state(false);
  let clipOpen = $state(false);
  let keyboardActive = $state(false);
  let keyboardInputEl = $state<HTMLInputElement | null>(null);
  let clipText = $state('');
  let lastSyncedRemoteClip = $state('');

  let heldMods = $state<Record<ModifierId, boolean>>({
    ctrl: false,
    alt: false,
    cmd: false,
    shift: false,
  });

  const MODIFIERS: readonly { id: ModifierId; label: string; keysym: number; code: string }[] = [
    { id: 'ctrl', label: 'Ctrl', keysym: VNC_KEYS.ctrl.keysym, code: VNC_KEYS.ctrl.code },
    { id: 'alt', label: 'Opt', keysym: VNC_KEYS.alt.keysym, code: VNC_KEYS.alt.code },
    { id: 'cmd', label: 'Cmd', keysym: VNC_KEYS.cmd.keysym, code: VNC_KEYS.cmd.code },
    { id: 'shift', label: 'Shift', keysym: VNC_KEYS.shift.keysym, code: VNC_KEYS.shift.code },
  ];

  const SPECIAL_KEYS: readonly { label: string; aria: string; keysym: number; code: string }[] = [
    { label: 'Esc', aria: 'Send Escape', keysym: VNC_KEYS.escape.keysym, code: VNC_KEYS.escape.code },
    { label: 'Tab', aria: 'Send Tab', keysym: VNC_KEYS.tab.keysym, code: VNC_KEYS.tab.code },
    { label: 'Enter', aria: 'Send Enter', keysym: VNC_KEYS.enter.keysym, code: VNC_KEYS.enter.code },
    { label: '⌫', aria: 'Send Backspace', keysym: VNC_KEYS.backspace.keysym, code: VNC_KEYS.backspace.code },
    { label: '←', aria: 'Send Left Arrow', keysym: VNC_KEYS.left.keysym, code: VNC_KEYS.left.code },
    { label: '↑', aria: 'Send Up Arrow', keysym: VNC_KEYS.up.keysym, code: VNC_KEYS.up.code },
    { label: '↓', aria: 'Send Down Arrow', keysym: VNC_KEYS.down.keysym, code: VNC_KEYS.down.code },
    { label: '→', aria: 'Send Right Arrow', keysym: VNC_KEYS.right.keysym, code: VNC_KEYS.right.code },
  ];

  const statusLabel = $derived(
    connState === 'connected'
      ? 'Connected'
      : connState === 'connecting'
        ? 'Connecting'
        : connState === 'error'
          ? 'Error'
          : 'Disconnected'
  );

  const statusVariant = $derived(
    connState === 'connected' ? 'ok' : connState === 'error' ? 'danger' : 'warn'
  );

  const connected = $derived(connState === 'connected');

  function releaseAllModifiers() {
    for (const mod of MODIFIERS) {
      if (heldMods[mod.id]) {
        rfb?.sendKey(mod.keysym, mod.code, false);
        heldMods[mod.id] = false;
      }
    }
  }

  $effect(() => {
    if (!connected) {
      releaseAllModifiers();
      keyboardActive = false;
    }
  });

  $effect(() => {
    if (remoteClipboard && remoteClipboard !== lastSyncedRemoteClip) {
      lastSyncedRemoteClip = remoteClipboard;

      if (!clipText) {
        clipText = remoteClipboard;
      }
    }
  });

  onDestroy(releaseAllModifiers);

  function toggleModifier(mod: (typeof MODIFIERS)[number]) {
    if (!rfb || viewOnly) {
      return;
    }

    const next = !heldMods[mod.id];

    heldMods[mod.id] = next;
    rfb.sendKey(mod.keysym, mod.code, next);
  }

  function tapKey(keysym: number, code: string) {
    if (!rfb || viewOnly) {
      return;
    }

    rfb.sendKey(keysym, code);
  }

  function sendSpotlight() {
    if (!rfb || viewOnly) {
      return;
    }

    rfb.sendKey(VNC_KEYS.cmd.keysym, VNC_KEYS.cmd.code, true);
    rfb.sendKey(VNC_KEYS.space.keysym, VNC_KEYS.space.code);
    rfb.sendKey(VNC_KEYS.cmd.keysym, VNC_KEYS.cmd.code, false);
  }

  function toggleKeyboard() {
    if (!keyboardInputEl) {
      return;
    }

    if (keyboardActive) {
      keyboardInputEl.blur();
      keyboardActive = false;
      rfb?.focus();
    } else {
      keyboardInputEl.focus();
      keyboardActive = true;
    }
  }

  function handleBeforeInput(ev: InputEvent) {
    if (!rfb || viewOnly) {
      return;
    }

    if (ev.inputType === 'deleteContentBackward') {
      ev.preventDefault();
      rfb.sendKey(VNC_KEYS.backspace.keysym, VNC_KEYS.backspace.code);
    } else if (ev.inputType === 'insertLineBreak') {
      ev.preventDefault();
      rfb.sendKey(VNC_KEYS.enter.keysym, VNC_KEYS.enter.code);
    }
  }

  function handleVirtualInput(ev: Event) {
    if (!rfb || viewOnly || !keyboardInputEl) {
      return;
    }

    if (ev instanceof InputEvent && ev.isComposing) {
      return;
    }

    const val = keyboardInputEl.value;

    if (val) {
      sendTextToVnc(rfb, val);
      keyboardInputEl.value = '';
    }
  }

  function handleCompositionEnd() {
    if (!rfb || viewOnly || !keyboardInputEl) {
      return;
    }

    const val = keyboardInputEl.value;

    if (val) {
      sendTextToVnc(rfb, val);
      keyboardInputEl.value = '';
    }
  }

  function handleVirtualKeydown(ev: KeyboardEvent) {
    if (!rfb || viewOnly || ev.isComposing || ev.key === 'Unidentified' || ev.key === 'Process') {
      return;
    }

    let spec: { keysym: number; code: string } | null = null;

    if (ev.key === 'Backspace') {
      spec = VNC_KEYS.backspace;
    } else if (ev.key === 'Enter') {
      spec = VNC_KEYS.enter;
    } else if (ev.key === 'Tab') {
      spec = VNC_KEYS.tab;
    } else if (ev.key === 'Escape') {
      spec = VNC_KEYS.escape;
    } else if (ev.key === 'ArrowLeft') {
      spec = VNC_KEYS.left;
    } else if (ev.key === 'ArrowUp') {
      spec = VNC_KEYS.up;
    } else if (ev.key === 'ArrowDown') {
      spec = VNC_KEYS.down;
    } else if (ev.key === 'ArrowRight') {
      spec = VNC_KEYS.right;
    }

    if (spec) {
      ev.preventDefault();
      rfb.sendKey(spec.keysym, spec.code);
    }
  }

  function handleSendClipboard() {
    if (!(rfb && clipText)) {
      return;
    }

    rfb.clipboardPasteFrom(clipText);
    appStore.toast('Sent to remote clipboard', 'ok');
  }

  function handleTypeText() {
    if (!(rfb && clipText) || viewOnly) {
      return;
    }

    sendTextToVnc(rfb, clipText);
    appStore.toast('Typed text to remote screen', 'ok');
    rfb.focus();
  }

  async function handleCopyRemote() {
    if (!remoteClipboard) {
      return;
    }

    try {
      await navigator.clipboard.writeText(remoteClipboard);
      appStore.toast('Copied remote clipboard', 'ok');
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : 'Clipboard copy failed', 'error');
    }
  }

  function toggleKeysBar() {
    keysOpen = !keysOpen;

    if (keysOpen) {
      clipOpen = false;
    }
  }

  function toggleClipDrawer() {
    clipOpen = !clipOpen;

    if (clipOpen) {
      keysOpen = false;
    }
  }
</script>

<input
  bind:this={keyboardInputEl}
  type="text"
  aria-label="Mobile keyboard input"
  class="fixed -left-[9999px] top-0 h-px w-px opacity-0 text-[16px] pointer-events-none"
  autocapitalize="none"
  autocorrect="off"
  autocomplete="off"
  spellcheck={false}
  enterkeyhint="send"
  onbeforeinput={handleBeforeInput}
  oninput={handleVirtualInput}
  oncompositionend={handleCompositionEnd}
  onkeydown={handleVirtualKeydown}
  onblur={() => {
    keyboardActive = false;
  }}
/>

<div class="flex flex-none flex-col border-b border-border-subtle bg-surface">
  <div class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5">
    <div class="flex min-w-0 flex-wrap items-center gap-1.5">
      <Badge text={statusLabel} variant={statusVariant} />
      {#if desktopName}
        <span class="max-w-[160px] truncate text-[12px] font-medium text-text-muted">{desktopName}</span>
      {/if}
      <span class="hidden text-[12px] text-text-soft sm:inline">Expires {expiresAt}</span>
    </div>

    <div class="flex flex-wrap items-center gap-1.5">
      <fieldset
        class="m-0 inline-flex rounded-[8px] border border-border bg-surface-alt p-0.5"
        aria-label="Viewport mode"
      >
        <button
          type="button"
          class={`btn btn-sm border-0 max-md:min-h-[38px] ${viewMode === 'fit' ? 'btn-primary' : 'btn-ghost'}`}
          aria-pressed={viewMode === 'fit'}
          onclick={() => onSetViewMode('fit')}
        >
          Fit
        </button>
        <button
          type="button"
          class={`btn btn-sm border-0 max-md:min-h-[38px] ${viewMode === 'pan' ? 'btn-primary' : 'btn-ghost'}`}
          aria-pressed={viewMode === 'pan'}
          onclick={() => onSetViewMode('pan')}
        >
          1:1 Pan
        </button>
        <button
          type="button"
          class={`btn btn-sm border-0 max-md:min-h-[38px] ${viewMode === 'mouse' ? 'btn-primary' : 'btn-ghost'}`}
          aria-pressed={viewMode === 'mouse'}
          onclick={() => onSetViewMode('mouse')}
        >
          Mouse
        </button>
      </fieldset>

      {#if connected}
        <button
          type="button"
          class={`btn btn-sm max-md:min-h-[38px] ${keyboardActive ? 'btn-primary' : ''}`}
          aria-pressed={keyboardActive}
          disabled={viewOnly}
          onclick={toggleKeyboard}
        >
          Keyboard
        </button>
        <button
          type="button"
          class={`btn btn-sm max-md:min-h-[38px] ${keysOpen ? 'btn-primary' : ''}`}
          aria-pressed={keysOpen}
          onclick={toggleKeysBar}
        >
          Keys
        </button>
        <button
          type="button"
          class={`btn btn-sm max-md:min-h-[38px] ${clipOpen ? 'btn-primary' : ''}`}
          aria-pressed={clipOpen}
          onclick={toggleClipDrawer}
        >
          Clip
        </button>
        <button
          type="button"
          class={`btn btn-sm max-md:min-h-[38px] ${viewOnly ? 'btn-primary' : ''}`}
          aria-pressed={viewOnly}
          onclick={onToggleViewOnly}
        >
          View
        </button>
      {/if}

      {#if vncUrl && onShowAppLink}
        <button type="button" class="btn btn-sm max-md:min-h-[38px]" onclick={onShowAppLink}>
          App Link
        </button>
      {/if}

      {#if canFullscreen}
        <button
          type="button"
          class={`btn btn-sm max-md:min-h-[38px] ${fullscreenActive ? 'btn-primary' : ''}`}
          aria-pressed={fullscreenActive}
          onclick={onToggleFullscreen}
        >
          Full
        </button>
      {/if}

      {#if connState === 'disconnected' || connState === 'error'}
        <button type="button" class="btn btn-sm btn-primary max-md:min-h-[38px]" onclick={onReconnect}>
          Reconnect
        </button>
      {/if}

      <button
        type="button"
        class="btn btn-sm btn-danger max-md:min-h-[38px]"
        disabled={locking}
        onclick={onLockAndClose}
      >
        {locking ? 'Locking…' : 'Lock'}
      </button>
    </div>
  </div>

  {#if keysOpen && connected}
    <div class="flex flex-col gap-1.5 border-t border-border-subtle bg-surface-alt px-2.5 py-2">
      <div class="flex items-center gap-1.5 overflow-x-auto pb-0.5" role="toolbar" aria-label="Special keys and modifiers">
        {#each MODIFIERS as mod (mod.id)}
          <button
            type="button"
            class={`btn btn-sm flex-none max-md:min-h-[38px] ${heldMods[mod.id] ? 'btn-primary' : ''}`}
            aria-pressed={heldMods[mod.id]}
            disabled={viewOnly}
            onclick={() => toggleModifier(mod)}
          >
            {mod.label}
          </button>
        {/each}

        <span class="mx-0.5 h-5 w-px flex-none bg-border" aria-hidden="true"></span>

        {#each SPECIAL_KEYS as sk (sk.code)}
          <button
            type="button"
            class="btn btn-sm flex-none max-md:min-h-[38px]"
            aria-label={sk.aria}
            disabled={viewOnly}
            onclick={() => tapKey(sk.keysym, sk.code)}
          >
            {sk.label}
          </button>
        {/each}

        <button
          type="button"
          class="btn btn-sm flex-none max-md:min-h-[38px]"
          aria-label="Send Command Space for Spotlight"
          disabled={viewOnly}
          onclick={sendSpotlight}
        >
          ⌘Space
        </button>
        <button
          type="button"
          class="btn btn-sm flex-none max-md:min-h-[38px]"
          aria-label="Send Control Alt Delete"
          disabled={viewOnly}
          onclick={() => rfb?.sendCtrlAltDel()}
        >
          ⌃⌥Del
        </button>
      </div>
      <p class="m-0 text-[11px] text-text-soft md:hidden">
        Tap = click · 2-finger tap = right-click · 2-finger drag = scroll
      </p>
    </div>
  {/if}

  {#if clipOpen && connected}
    <div class="flex flex-col gap-2 border-t border-border-subtle bg-surface-alt px-2.5 py-2">
      <textarea
        bind:value={clipText}
        aria-label="Clipboard or text to type"
        placeholder="Paste text to send to remote clipboard or type directly…"
        class="min-h-[68px] w-full resize-y rounded-[8px] border border-border bg-surface px-2.5 py-2 text-[16px] text-text"
      ></textarea>
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-sm btn-primary max-md:min-h-[38px]"
          disabled={!clipText}
          onclick={handleSendClipboard}
        >
          Send Clipboard
        </button>
        <button
          type="button"
          class="btn btn-sm max-md:min-h-[38px]"
          disabled={!clipText || viewOnly}
          onclick={handleTypeText}
        >
          Type Text
        </button>
        {#if remoteClipboard}
          <button
            type="button"
            class="btn btn-sm max-md:min-h-[38px]"
            onclick={() => void handleCopyRemote()}
          >
            Copy Remote
          </button>
        {/if}
      </div>
    </div>
  {/if}
</div>
