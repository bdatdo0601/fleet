<script lang="ts">
  import type { ComposerFastPathHint, ComposerNudge, ComposerOption } from '../../lib/chat/composerAssist';
  import { SELECT_CLS } from '../../lib/uiClasses';
  import SvgIcon from '../SvgIcon.svelte';

  interface Props {
    action: ComposerFastPathHint;
    nudges: ComposerNudge[];
    autocompleteOpen: boolean;
    disabled: boolean;
    preparingForm?: boolean;
    onRun: (action: ComposerFastPathHint) => void;
    onDismiss: () => void;
    onPickSlotOption: (kind: string, option: ComposerOption) => void;
    onOpenForm?: (action: ComposerFastPathHint) => void;
  }

  let {
    action,
    nudges,
    autocompleteOpen,
    disabled,
    preparingForm = false,
    onRun,
    onDismiss,
    onPickSlotOption,
    onOpenForm = undefined,
  }: Props = $props();

  let open = $state(false);
  let picker = $state<HTMLDivElement>();
  let trigger = $state<HTMLButtonElement>();
  const panelId = $props.id();
  const devices = $derived(nudges.find(n => n.kind === 'pick_device')?.options ?? []);
  const repos = $derived(nudges.find(n => n.kind === 'pick_repo')?.options ?? []);
  const hasOptions = $derived(action.kind === 'spawn_session');

  const repo = $derived(action.kind === 'spawn_session' && action.repo_path
    ? repos.find(r => r.value === action.repo_path)?.label || action.repo_path.split('/').filter(Boolean).at(-1)
    : '');

  const label = $derived(repo ? `${action.label} · ${repo}` : action.label);

  function closeOutside(event: Event) {
    if (open && event.target instanceof Node && !picker?.contains(event.target)) {
      open = false;
    }
  }

  function handleEscape(event: KeyboardEvent) {
    if (open && event.key === 'Escape') {
      open = false;
      trigger?.focus();
    }
  }

  const segment = 'inline-flex items-center justify-center gap-1 px-2 min-h-[20px] max-md:min-h-[30px] max-md:relative max-md:after:absolute max-md:after:inset-x-0 max-md:after:-inset-y-[4px] max-md:min-w-[38px] text-xs font-semibold cursor-pointer hover:bg-accent-soft focus-visible:-outline-offset-2 disabled:cursor-default';
</script>

<svelte:window onpointerdown={closeOutside} onfocusin={closeOutside} onkeydown={handleEscape} />

{#snippet choice(name: string, kind: string, options: ComposerOption[], selected?: string)}
  {#if options.length}
    <label class="grid gap-1 text-xs font-medium text-text-muted">
      {name}
      <select
        class={SELECT_CLS}
        value={selected || ''}
        onchange={(event) => {
          const value = event.currentTarget.value;
          onPickSlotOption(kind, { value, label: event.currentTarget.selectedOptions[0].label });
        }}
      >
        <option value="">Auto</option>
        {#each options as option (option.value)}
          <option value={option.value} title={option.value}>{option.label}</option>
        {/each}
      </select>
    </label>
  {/if}
{/snippet}

<div class="inline-flex min-w-0 max-w-full items-stretch rounded-md border border-accent bg-[color-mix(in_srgb,var(--accent)_10%,var(--surface))] text-accent-text divide-x divide-accent/30">
  <button
    type="button"
    class={`${segment} min-w-0 rounded-l-[5px]`}
    title={action.repo_path ? `${action.label} · ${action.repo_path}` : label}
    {disabled}
    onclick={() => onRun(action)}
  >
    <SvgIcon paths="M13 2 4 14h7l-1 8 10-12h-8z" className="size-3.5 shrink-0" />
    <span class="truncate max-w-[240px]">{label}</span>
    {#if !autocompleteOpen}
      <kbd class="hidden sm:inline-block px-1 text-[10px] leading-tight rounded bg-surface border border-border-strong text-text-soft">Tab</kbd>
    {/if}
  </button>
  {#if hasOptions}
    <div bind:this={picker} class="flex shrink-0 sm:relative">
      <button
        bind:this={trigger}
        type="button"
        class={`${segment} aria-expanded:bg-surface`}
        aria-label="Spawn options"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onclick={() => { open = !open; }}
      >
        Options
        <SvgIcon paths="M6 9l6 6 6-6" className={`size-3.5 ${open ? 'rotate-180' : ''}`} />
      </button>
      {#if open}
        <div
          id={panelId}
          class="absolute bottom-full left-0 sm:left-auto sm:right-0 z-[var(--z-popover)] mb-1.5 grid gap-3 w-60 max-sm:max-w-full max-h-[40dvh] overflow-y-auto rounded-xl border border-border-strong bg-surface p-3 shadow-lg"
        >
          <div class="text-xs font-semibold text-text">Spawn {action.harness || 'claude'}</div>
          {#if !devices.length}
            <div class="text-xs text-text-muted break-all">Device · {action.device || 'Auto'}</div>
          {/if}
          {#if !repos.length}
            <div class="text-xs text-text-muted break-all">Repository · {action.repo_path || 'Auto'}</div>
          {/if}
          {@render choice('Device', 'pick_device', devices, action.device)}
          {@render choice('Repository', 'pick_repo', repos, action.repo_path)}
        </div>
      {/if}
    </div>
  {/if}
  {#if action.has_form && onOpenForm}
    <button
      type="button"
      class={`${segment} shrink-0`}
      data-action-form-trigger="true"
      aria-label="Open action form"
      title="Review or fill action inputs"
      disabled={disabled || preparingForm}
      onclick={() => onOpenForm(action)}
    >
      {#if preparingForm}
        <span
          aria-hidden="true"
          class="size-3 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"
        ></span>
        <span>Preparing…</span>
      {:else}
        <span>Form</span>
      {/if}
    </button>
  {/if}
  <button
    type="button"
    class={`${segment} shrink-0 rounded-r-[5px]`}
    aria-label="Use normal chat instead"
    title="Use normal chat instead"
    onclick={onDismiss}
  >
    <SvgIcon paths={['M6 6l12 12', 'M6 18 18 6']} className="size-3.5" />
  </button>
</div>
