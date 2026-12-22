<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    formatDefaultPolicyLabel,
    formatDefaultStrategyLabel,
    SPAWN_BACKEND_OPTIONS,
    SPAWN_HARNESS_OPTIONS,
    SPAWN_POLICY_OPTIONS,
    SPAWN_STRATEGY_OPTIONS,
  } from "../../lib/agentsSpawn";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import type { AgentRoutingConfig } from "../../lib/types";
  import Field from "../Field.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";

  export interface SpawnRepoItem {
    value: string;
    name?: string;
    label: string;
    detail: string;
    pathHint?: string;
    devices?: string[];
  }

  interface Props {
    variant: "modal" | "compact";
    agentCfg: AgentRoutingConfig;
    datalistId: string;
    harness: string;
    backend: string;
    policy: string;
    strategy: string;
    name: string;
    repoPath: string;
    prompt: string;
    suggestions: readonly SpawnRepoItem[];
    wsHints?: readonly string[];
    selectedDevice?: string;
    submitting: boolean;
    submitError: unknown;
    submitLabel: string;
    submittingLabel?: string;
    devicePicker: Snippet;
    summaryHeader?: Snippet;
    extraFields?: Snippet;
    onSelectRepo: (val: string) => void;
    onRepoInput?: (val: string) => void;
    onHarnessChange?: (val: "claude" | "agy" | "codex") => void;
    onFieldInput?: () => void;
    onCancel?: () => void;
  }

  let {
    variant,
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
    selectedDevice = "",
    submitting,
    submitError,
    submitLabel,
    submittingLabel = "",
    devicePicker,
    summaryHeader,
    extraFields,
    onSelectRepo,
    onRepoInput,
    onHarnessChange,
    onFieldInput,
    onCancel,
  }: Props = $props();

  const isCompact = $derived(variant === "compact");
  const controlCls = $derived(isCompact ? "max-[768px]:text-[16px]" : "");
  const defaultPolicyLabel = $derived(formatDefaultPolicyLabel(agentCfg));
  const defaultStrategyLabel = $derived(formatDefaultStrategyLabel(agentCfg));
  const compactStrategyDefault = $derived(agentCfg?.default_strategy || "least_agents");
</script>

{#snippet backendField()}
  <Field label="Backend">
    {#snippet children(controlId)}
      <select id={controlId} class={controlCls} aria-label="Backend" bind:value={backend}>
        {#each SPAWN_BACKEND_OPTIONS as opt (opt.value)}
          <option value={opt.value}>{isCompact ? opt.compactLabel : opt.modalLabel}</option>
        {/each}
      </select>
    {/snippet}
  </Field>
{/snippet}

{#snippet policyField()}
  <Field label={isCompact ? "Policy" : "Permission Policy"}>
    {#snippet children(controlId)}
      <select id={controlId} class={controlCls} aria-label="Permission policy" bind:value={policy}>
        <option value="">{`Default (${defaultPolicyLabel})`}</option>
        {#each SPAWN_POLICY_OPTIONS as opt (opt.value)}
          <option value={opt.value}>{isCompact ? opt.compactLabel : opt.modalLabel}</option>
        {/each}
      </select>
    {/snippet}
  </Field>
{/snippet}

{#snippet strategyField()}
  <Field label="Routing Strategy">
    {#snippet children(controlId)}
      <select id={controlId} class={controlCls} aria-label="Routing strategy" bind:value={strategy}>
        <option value="">{`Default (${isCompact ? compactStrategyDefault : defaultStrategyLabel})`}</option>
        {#each SPAWN_STRATEGY_OPTIONS as opt (opt.value)}
          <option value={opt.value}>{opt.label}</option>
        {/each}
      </select>
    {/snippet}
  </Field>
{/snippet}

{#snippet sessionNameField()}
  <Field label={isCompact ? "Session Name" : "Session Name (optional)"}>
    {#snippet children(controlId)}
      <input
        id={controlId}
        type="text"
        class={controlCls}
        placeholder="auto-generated if blank"
        aria-label={isCompact ? "Session name" : undefined}
        bind:value={name}
        oninput={() => onFieldInput?.()}
      />
    {/snippet}
  </Field>
{/snippet}

{#snippet repoDatalist()}
  <datalist id={datalistId}>
    {#each suggestions as s (s.value)}
      <option value={s.value} label={s.label || s.detail || undefined}></option>
    {/each}
  </datalist>
{/snippet}

{#if isCompact}
  {@render devicePicker()}

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex items-center justify-between gap-2">
      <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">DIRECTORY</span>
      <span class="text-[11px] text-text-muted font-mono">
        {selectedDevice ? `on ${selectedDevice}` : "auto pool"}
      </span>
    </div>
    <div
      class={suggestions.length === 0
        ? "hidden"
        : "grid grid-cols-[repeat(auto-fill,minmax(145px,1fr))] gap-[6px] max-h-[156px] overflow-y-auto"}
    >
      {#each suggestions.slice(0, 8) as s (s.value)}
        {@const repoActive = repoPath.trim() === s.value}
        <button
          type="button"
          class={`flex flex-col items-start gap-0.5 min-w-0 px-[9px] py-[6px] rounded-[8px] border text-text [font:inherit] text-left cursor-pointer transition-[background-color,border-color] duration-140 max-[768px]:min-h-9 ${repoActive ? "bg-accent-soft border-accent" : "border-border-subtle bg-bg hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))]"}`}
          title={s.detail}
          onclick={() => onSelectRepo(s.value)}
        >
          <span class="flex items-center justify-between gap-[6px] w-full min-w-0">
            <span class={`text-[12.5px] font-semibold truncate ${repoActive ? "text-accent-text" : "text-text"}`}>
              {s.name || s.label}
            </span>
            {#if !selectedDevice && s.devices && s.devices.length > 0}
              <span class="text-[10.5px] font-mono text-text-soft flex-[0_1_auto] truncate">
                {s.devices.join(", ")}
              </span>
            {/if}
          </span>
          {#if s.pathHint}
            <span class="text-[10.5px] font-mono text-text-muted w-full truncate">{s.pathHint}</span>
          {/if}
        </button>
      {/each}
    </div>
    <div
      class={suggestions.length > 0
        ? "hidden"
        : "px-2 py-[6px] rounded-[8px] border border-dashed border-border bg-bg text-xs text-text-soft"}
    >
      {selectedDevice
        ? `No recent directories on ${selectedDevice} — enter a path below.`
        : "No recorded directories yet — enter a path below."}
    </div>
    <div>
      <input
        type="text"
        class="w-full text-[12.5px] max-[768px]:text-[16px]"
        list={datalistId}
        value={repoPath}
        placeholder={selectedDevice
          ? `Path on ${selectedDevice} (e.g. fleet or ~/...)`
          : "Repo name or ~/path"}
        aria-label="Repository or directory"
        oninput={(ev) => {
          const val = ev.currentTarget.value;
          repoPath = val;
          onRepoInput?.(val);
        }}
      />
      {@render repoDatalist()}
    </div>
  </div>

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex items-center justify-between gap-2">
      <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">AGENT</span>
    </div>
    <fieldset
      class="m-0 grid grid-cols-3 gap-1 p-[3px] rounded-[9px] bg-bg border border-border"
      aria-label="Agent harness"
    >
      {#each SPAWN_HARNESS_OPTIONS as opt (opt.value)}
        <button
          type="button"
          class={`border-0 rounded-[6px] px-2 py-[5px] [font:inherit] text-[12.5px] cursor-pointer transition-[background-color,color] duration-140 max-[768px]:min-h-9 ${harness === opt.value ? "bg-surface text-accent-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
          aria-pressed={harness === opt.value ? "true" : "false"}
          onclick={() => {
            harness = opt.value;
            onHarnessChange?.(opt.value);
          }}
        >
          {opt.shortLabel}
        </button>
      {/each}
    </fieldset>
  </div>

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex items-center justify-between gap-2">
      <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">PROMPT</span>
    </div>
    <textarea
      rows={2}
      class="max-[768px]:text-[16px]"
      bind:value={prompt}
      placeholder="Optional prompt (blank = interactive session)…"
      aria-label="Initial prompt"
      onkeydown={handleFormTextareaKeydown}
    ></textarea>
  </div>

  <div>
    {#if submitError}
      <CapErrorBanner error={submitError} />
    {/if}
  </div>

  <div class="flex flex-wrap items-center justify-between gap-[6px]">
    <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-[14px] py-3 [&>summary]:cursor-pointer [&>summary]:font-semibold [&>summary]:text-[13px] [&>summary]:text-text">
      <summary class="text-xs text-text-soft">Advanced</summary>
      <div class="grid grid-cols-2 max-[420px]:grid-cols-1 gap-2 mt-1">
        {@render backendField()}
        {@render policyField()}
        {@render strategyField()}
        {@render sessionNameField()}
      </div>
    </details>
    <button type="submit" class="btn btn-sm btn-primary" disabled={submitting}>
      {submitLabel}
    </button>
  </div>
{:else}
  {#if summaryHeader}
    {@render summaryHeader()}
  {/if}

  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
    <Field label="Provider / Harness">
      {#snippet children(controlId)}
        <select id={controlId} bind:value={harness}>
          {#each SPAWN_HARNESS_OPTIONS as opt (opt.value)}
            <option value={opt.value}>{opt.modalLabel}</option>
          {/each}
        </select>
      {/snippet}
    </Field>
    {@render backendField()}
  </div>

  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
    {@render policyField()}
    {@render strategyField()}
  </div>

  {@render devicePicker()}

  {@render sessionNameField()}

  {#if extraFields}
    {@render extraFields()}
  {/if}

  <Field label="Directory / Repo">
    {#snippet children(controlId)}
      <input
        id={controlId}
        type="text"
        list={datalistId}
        placeholder="subpath (e.g. fleet), ~/path, or blank=~/workspace/<session>"
        bind:value={repoPath}
        oninput={() => onFieldInput?.()}
      />
      <div>
        {@render repoDatalist()}
        {#if suggestions.length || wsHints.length}
          <details class="mt-1 text-xs text-text-muted">
            <summary class="cursor-pointer py-1 font-medium">Browse repositories and workspaces</summary>
            <div class="flex flex-wrap gap-1.5 items-center mt-1">
              {#each suggestions.slice(0, 12) as s (s.value)}
                <button
                  type="button"
                  class={`px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
                    repoPath.trim() === s.value
                      ? "bg-accent border-accent text-accent-fg shadow-btn"
                      : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
                  }`}
                  title={s.detail}
                  onclick={() => onSelectRepo(s.value)}
                >
                  {s.label}
                </button>
              {/each}
            </div>
            {#if wsHints.length > 0}
              <div class="text-xs text-text-soft break-words font-mono mt-1">{`Workspaces: ${wsHints.join(" · ")}`}</div>
            {/if}
          </details>
        {/if}
      </div>
    {/snippet}
  </Field>

  <Field label="Initial Prompt (optional)">
    {#snippet children(controlId)}
      <textarea
        id={controlId}
        rows={4}
        placeholder="Optional prompt (leave blank for an interactive session)"
        bind:value={prompt}
        oninput={() => onFieldInput?.()}
        onkeydown={handleFormTextareaKeydown}
      ></textarea>
    {/snippet}
  </Field>

  {#if submitError}
    <CapErrorBanner error={submitError} />
  {/if}

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    {#if onCancel}
      <button type="button" class="btn" onclick={onCancel}>Cancel</button>
    {/if}
    <button type="submit" class="btn btn-primary" disabled={submitting}>
      {#if submitting}
        <span aria-hidden="true" class="size-4 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"></span>
        {submittingLabel || submitLabel}
      {:else}
        {submitLabel}
      {/if}
    </button>
  </div>
{/if}
