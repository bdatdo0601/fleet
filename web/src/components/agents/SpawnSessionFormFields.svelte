<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    formatDefaultPolicyLabel,
    formatDefaultStrategyLabel,
    SPAWN_BACKEND_OPTIONS,
    SPAWN_HARNESS_OPTIONS,
    SPAWN_POLICY_OPTIONS,
    SPAWN_STRATEGY_OPTIONS,
    type SpawnDirectoryItem,
  } from "../../lib/agentsSpawn";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import type { AgentRoutingConfig } from "../../lib/types";
  import Field from "../Field.svelte";
  import SvgIcon from "../SvgIcon.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";
  import SpawnDirectoryPicker from "./SpawnDirectoryPicker.svelte";

  interface Props {
    agentCfg: AgentRoutingConfig;
    datalistId: string;
    harness: string;
    backend: string;
    policy: string;
    strategy: string;
    name: string;
    repoPath: string;
    prompt: string;
    suggestions: readonly SpawnDirectoryItem[];
    wsHints?: readonly string[];
    defaultDirectoryOpen?: boolean;
    extraCustomizedCount?: number;
    submitting: boolean;
    submitError: unknown;
    submitLabel: string;
    submittingLabel?: string;
    devicePicker: Snippet;
    summaryHeader?: Snippet;
    extraFields?: Snippet;
    onSelectRepo: (val: string) => void;
    onFieldInput?: () => void;
    onCancel?: () => void;
  }

  let {
    agentCfg,
    datalistId,
    harness = $bindable(),
    backend = $bindable(),
    policy = $bindable(),
    strategy = $bindable(),
    name = $bindable(),
    repoPath = $bindable(),
    prompt = $bindable(),
    suggestions,
    wsHints = [],
    defaultDirectoryOpen = true,
    extraCustomizedCount = 0,
    submitting,
    submitError,
    submitLabel,
    submittingLabel = "",
    devicePicker,
    summaryHeader,
    extraFields,
    onSelectRepo,
    onFieldInput,
    onCancel,
  }: Props = $props();

  const controlCls = "w-full max-md:min-h-[44px] max-md:text-[16px]";
  const defaultPolicyLabel = $derived(formatDefaultPolicyLabel(agentCfg));
  const defaultStrategyLabel = $derived(formatDefaultStrategyLabel(agentCfg));

  const advancedCount = $derived(
    (backend !== "auto" ? 1 : 0) +
      (policy ? 1 : 0) +
      (strategy ? 1 : 0) +
      (name.trim() ? 1 : 0) +
      extraCustomizedCount,
  );

  const CHEVRON_ICON = "m6 9 6 6 6-6";
</script>

{#if summaryHeader}
  {@render summaryHeader()}
{/if}

<div class="grid min-w-0 gap-4">
  <div class="flex min-w-0 flex-col gap-1.5">
    <span id="spawn-harness-label" class="text-xs font-semibold text-text-muted">
      Provider / Harness
    </span>
    <fieldset
      aria-labelledby="spawn-harness-label"
      class="m-0 grid grid-cols-3 gap-1.5 rounded-[12px] border border-border bg-bg/70 p-1"
    >
      {#each SPAWN_HARNESS_OPTIONS as opt (opt.value)}
        {@const active = harness === opt.value}
        <button
          type="button"
          aria-pressed={active ? "true" : "false"}
          class={`flex min-h-[40px] max-md:min-h-[44px] min-w-0 flex-col items-center justify-center gap-0.5 rounded-[8px] border px-2 py-1.5 text-center cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
            active
              ? "border-accent/40 bg-surface text-accent-text font-semibold shadow-btn"
              : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface/60 hover:text-text"
          }`}
          onclick={() => {
            harness = opt.value;
          }}
        >
          <span class="truncate text-[13px] leading-tight">{opt.shortLabel}</span>
          <span class={`text-[10.5px] leading-tight ${active ? "text-accent-text/80" : "text-text-soft"}`}>
            {opt.hint}
          </span>
        </button>
      {/each}
    </fieldset>
  </div>

  {@render devicePicker()}

  <SpawnDirectoryPicker
    {datalistId}
    bind:repoPath
    {suggestions}
    {wsHints}
    defaultExpanded={defaultDirectoryOpen}
    {onSelectRepo}
    {onFieldInput}
  />

  <Field
    label="Initial Prompt (optional)"
    hint="Leave blank for an interactive session · Shift+Enter to spawn"
  >
    {#snippet children(controlId)}
      <textarea
        id={controlId}
        rows={3}
        class="w-full font-sans text-[13.5px] leading-relaxed max-md:text-[16px]"
        placeholder="Describe the task or leave blank to start interactively…"
        bind:value={prompt}
        oninput={() => onFieldInput?.()}
        onkeydown={handleFormTextareaKeydown}
      ></textarea>
    {/snippet}
  </Field>

  <details
    class="group min-w-0 overflow-hidden rounded-[12px] border border-border-subtle bg-surface-alt/35"
  >
    <summary
      class="flex min-h-[40px] max-md:min-h-[44px] cursor-pointer list-none items-center justify-between gap-2 px-3.5 py-2 text-xs font-semibold text-text transition-colors hover:bg-surface-alt/65 [&::-webkit-details-marker]:hidden"
    >
      <span>Advanced options</span>
      <span class="flex items-center gap-2 text-text-soft">
        <span
          class={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
            advancedCount > 0
              ? "bg-accent-soft text-accent-text"
              : "bg-surface text-text-muted border border-border-subtle"
          }`}
        >
          {advancedCount > 0 ? `${advancedCount} custom` : "Defaults"}
        </span>
        <SvgIcon
          paths={CHEVRON_ICON}
          className="size-4 transition-transform duration-150 group-open:rotate-180"
        />
      </span>
    </summary>

    <div class="grid min-w-0 gap-3 border-t border-border-subtle bg-surface/65 p-3.5">
      <div class="grid grid-cols-2 max-sm:grid-cols-1 gap-3 [&>*]:min-w-0">
        <Field label="Backend">
          {#snippet children(controlId)}
            <select id={controlId} class={controlCls} aria-label="Backend" bind:value={backend}>
              {#each SPAWN_BACKEND_OPTIONS as opt (opt.value)}
                <option value={opt.value}>{opt.modalLabel}</option>
              {/each}
            </select>
          {/snippet}
        </Field>

        <Field label="Permission Policy">
          {#snippet children(controlId)}
            <select id={controlId} class={controlCls} aria-label="Permission policy" bind:value={policy}>
              <option value="">{`Default (${defaultPolicyLabel})`}</option>
              {#each SPAWN_POLICY_OPTIONS as opt (opt.value)}
                <option value={opt.value}>{opt.modalLabel}</option>
              {/each}
            </select>
          {/snippet}
        </Field>
      </div>

      <div class="grid grid-cols-2 max-sm:grid-cols-1 gap-3 [&>*]:min-w-0">
        <Field label="Routing Strategy">
          {#snippet children(controlId)}
            <select id={controlId} class={controlCls} aria-label="Routing strategy" bind:value={strategy}>
              <option value="">{`Default (${defaultStrategyLabel})`}</option>
              {#each SPAWN_STRATEGY_OPTIONS as opt (opt.value)}
                <option value={opt.value}>{opt.label}</option>
              {/each}
            </select>
          {/snippet}
        </Field>

        <Field label="Session Name (optional)">
          {#snippet children(controlId)}
            <input
              id={controlId}
              type="text"
              class={controlCls}
              placeholder="auto-generated if blank"
              bind:value={name}
              oninput={() => onFieldInput?.()}
            />
          {/snippet}
        </Field>
      </div>

      {#if extraFields}
        {@render extraFields()}
      {/if}
    </div>
  </details>
</div>

{#if submitError}
  <CapErrorBanner error={submitError} />
{/if}

<div
  class="sticky -bottom-4 z-10 -mx-4 -mb-4 mt-1 flex items-center justify-end gap-2 rounded-b-[14px] border-t border-border-subtle bg-surface px-4 py-3 max-sm:-bottom-[calc(18px+env(safe-area-inset-bottom))] max-sm:-mx-3.5 max-sm:-mb-[calc(18px+env(safe-area-inset-bottom))] max-sm:grid max-sm:grid-cols-[auto_1fr] max-sm:rounded-none max-sm:px-3.5 max-sm:pt-3 max-sm:pb-[calc(14px+env(safe-area-inset-bottom))]"
>
  {#if onCancel}
    <button type="button" class="btn max-sm:min-h-[44px] max-sm:px-4" onclick={onCancel}>
      Cancel
    </button>
  {/if}
  <button
    type="submit"
    class={`btn btn-primary max-sm:min-h-[44px] ${onCancel ? "" : "max-sm:col-span-2"}`}
    disabled={submitting}
  >
    {#if submitting}
      <span
        aria-hidden="true"
        class="size-4 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"
      ></span>
      {submittingLabel || submitLabel}
    {:else}
      {submitLabel}
    {/if}
  </button>
</div>
