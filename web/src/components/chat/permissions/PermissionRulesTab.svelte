<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    countObservedTrust,
    type EventTrustRule,
    type EventTrustSuggestion,
    filterObservedEvents,
    isObservedEventTrusted,
    type ObservedEventCategory,
    type ObservedFilterMode,
    suggestionTrust,
  } from "../../../lib/chat/permissions";
  import { SETTINGS_GRID_CLS } from "../../../lib/chat/settings";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";

  interface Props {
    active: boolean;
    assistantUser: string;
    rules: EventTrustRule[];
    observed: ObservedEventCategory[];
    suggestions: EventTrustSuggestion[] | null;
    scanning: boolean;
    applyingAll: boolean;
    applyingTrusted: boolean;
    onScanAndSuggest: () => void;
    onDismissSuggestions: () => void;
    onApplySuggestionList: (items: EventTrustSuggestion[]) => void;
    onApplyAllSuggestions: () => void;
    onApplyTrustedSuggestions: () => void;
    onUpsertRule: (rule: Required<EventTrustRule>) => void;
    onDeleteRule: (rule: EventTrustRule) => void;
  }

  let {
    active,
    assistantUser,
    rules,
    observed,
    suggestions,
    scanning,
    applyingAll,
    applyingTrusted,
    onScanAndSuggest,
    onDismissSuggestions,
    onApplySuggestionList,
    onApplyAllSuggestions,
    onApplyTrustedSuggestions,
    onUpsertRule,
    onDeleteRule,
  }: Props = $props();

  let filterMode = $state<ObservedFilterMode>("all");
  let searchQuery = $state("");
  let ruleSrc = $state("");
  let ruleType = $state("");
  let ruleActor = $state("");
  let ruleTrust = $state("trusted");
  let ruleNote = $state("");

  const counts = $derived(countObservedTrust(observed));
  const filteredObserved = $derived(filterObservedEvents(observed, filterMode, searchQuery));

  const trustedSuggestions = $derived(
    Array.isArray(suggestions) ? suggestions.filter((s) => suggestionTrust(s) === "trusted") : [],
  );

  const filterModes = $derived<readonly { id: ObservedFilterMode; label: string }[]>([
    { id: "all", label: `All (${observed.length})` },
    { id: "untrusted", label: `Untrusted (${counts.untrustedCount})` },
    { id: "trusted", label: `Trusted (${counts.trustedCount})` },
  ]);

  const LIST_CLS = "flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden";

  const SUGGEST_BOX_CLS =
    "border border-[color-mix(in_srgb,var(--accent)_32%,var(--border-subtle))] bg-[color-mix(in_srgb,var(--accent-soft)_45%,var(--surface))] rounded-[12px] px-3.5 py-3 flex flex-col gap-2.5";
</script>

{#snippet listRow(title: string, actor: string | undefined, subtitle: string, trailing: Snippet)}
  <div class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start">
    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
        <span class="font-mono text-xs">{title}</span>
        {#if actor}
          <Badge text={`actor: ${actor}`} variant="neutral" />
        {/if}
      </div>
      {#if subtitle}
        <div class="leading-[1.4] break-words text-xs text-text-soft">{subtitle}</div>
      {/if}
    </div>
    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
      {@render trailing()}
    </div>
  </div>
{/snippet}

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={`${CARD_CLS} flex items-center justify-between gap-3 flex-wrap`}>
    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
        <h4 class="m-0 text-[14px] font-semibold text-text">Event Trust Scanner</h4>
        <Badge text={assistantUser} variant="info" />
      </div>
      <div class="mt-[3px] text-xs text-text-soft">
        {counts.trustedCount} trusted · {counts.untrustedCount} untrusted · {rules.length} rule(s)
      </div>
    </div>
    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
      <button type="button" class="btn btn-sm btn-primary" disabled={scanning} onclick={onScanAndSuggest}>
        {scanning ? "Scanning…" : "Scan & Suggest (jev)"}
      </button>
    </div>
  </section>

  {#if Array.isArray(suggestions)}
    <section class={SUGGEST_BOX_CLS}>
      <div class="flex items-center justify-between gap-2.5 flex-wrap">
        <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
          <strong>{suggestions.length === 0 ? "Jev Scan Complete" : "Jev Rule Suggestions"}</strong>
          <Badge
            text={suggestions.length === 0 ? "0 new" : `${suggestions.length} ready`}
            variant={suggestions.length === 0 ? "neutral" : "info"}
          />
        </div>
        <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
          {#if trustedSuggestions.length > 0 && trustedSuggestions.length < suggestions.length}
            <button type="button" class="btn btn-sm" disabled={applyingTrusted} onclick={onApplyTrustedSuggestions}>
              Apply Trusted ({trustedSuggestions.length})
            </button>
          {/if}
          {#if suggestions.length > 0}
            <button type="button" class="btn btn-sm btn-primary" disabled={applyingAll} onclick={onApplyAllSuggestions}>
              {applyingAll ? "Applying…" : `Apply All (${suggestions.length})`}
            </button>
          {/if}
          <button type="button" class="btn btn-sm" onclick={onDismissSuggestions}>Dismiss</button>
        </div>
      </div>

      {#if suggestions.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          No new event-trust rule suggestions for your unconfigured categories.
        </div>
      {:else}
        <div class={LIST_CLS}>
          {#each suggestions as s}
            {@const trustVal = suggestionTrust(s)}
            {@const conf =
              typeof s.confidence === "number" && s.confidence > 0
                ? `${Math.round(s.confidence * 100)}% confidence`
                : ""}
            {@const meta = [s.reason || "", conf].filter(Boolean).join(" · ")}
            {#snippet suggestActions()}
              <Badge text={trustVal} variant={trustVal === "trusted" ? "ok" : "warn"} />
              <button type="button" class="btn btn-sm" onclick={() => onApplySuggestionList([s])}>Apply</button>
            {/snippet}
            {@render listRow(`${s.source || "*"} / ${s.type || "*"}`, s.actor, meta, suggestActions)}
          {/each}
        </div>
      {/if}
    </section>
  {/if}

  <section class={`${CARD_CLS} flex flex-col gap-1.5`}>
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Observed Event Categories</h4>
      <Badge text={String(observed.length)} variant="neutral" />
    </div>
    <div class="flex items-center justify-between gap-2 flex-wrap">
      <div class="inline-flex items-center gap-0.5 p-[3px] rounded-[8px] bg-surface-alt border border-border-subtle">
        {#each filterModes as m (m.id)}
          <button
            type="button"
            class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === m.id ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
            onclick={() => (filterMode = m.id)}
          >
            {m.label}
          </button>
        {/each}
      </div>
      <input
        type="search"
        class="flex-[1_1_180px] max-w-[260px] min-w-[140px] max-md:max-w-none max-md:w-full"
        placeholder="Filter source, type, or actor…"
        aria-label="Filter observed event categories"
        bind:value={searchQuery}
      />
    </div>
    <div class={LIST_CLS}>
      {#if filteredObserved.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          {observed.length === 0
            ? "No events recorded in events.db yet."
            : "No observed event categories match this filter."}
        </div>
      {:else}
        {#each filteredObserved as ev}
          {@const isTrusted = isObservedEventTrusted(ev)}
          {@const sub = [
            ev.sample_title ? `“${ev.sample_title}”` : "",
            ev.rule_source ? `matched: ${ev.rule_source}` : "",
          ]
            .filter(Boolean)
            .join(" · ")}
          {#snippet observedActions()}
            <span class="text-[11.5px] text-text-muted tabular-nums px-1.5 py-0.5 rounded-full bg-surface-alt">
              {ev.count || 0}×
            </span>
            <Badge text={isTrusted ? "trusted" : "untrusted"} variant={isTrusted ? "ok" : "warn"} />
            <button
              type="button"
              class="btn btn-sm"
              onclick={() =>
                onUpsertRule({
                  source: ev.source || "",
                  type: ev.type || "",
                  actor: ev.sample_actor || "",
                  trust: isTrusted ? "untrusted" : "trusted",
                  note: "web permissions toggle",
                })}
            >
              {isTrusted ? "Mark Untrusted" : "Mark Trusted"}
            </button>
          {/snippet}
          {@render listRow(`${ev.source || "?"} · ${ev.type || "?"}`, ev.sample_actor, sub, observedActions)}
        {/each}
      {/if}
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-1.5`}>
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Configured Trust Rules</h4>
      <Badge text={String(rules.length)} variant="neutral" />
    </div>
    <div class={LIST_CLS}>
      {#if rules.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">No custom event trust rules configured.</div>
      {:else}
        {#each rules as r}
          {#snippet ruleActions()}
            <Badge text={r.trust || "untrusted"} variant={r.trust === "trusted" ? "ok" : "warn"} />
            <button type="button" class="btn btn-sm btn-danger" onclick={() => onDeleteRule(r)}>Delete</button>
          {/snippet}
          {@render listRow(`${r.source || "*"} / ${r.type || "*"}`, r.actor, r.note || "", ruleActions)}
        {/each}
      {/if}
    </div>

    <details class="pt-1">
      <summary class="cursor-pointer text-[13px] font-semibold text-accent-text py-1">
        + Add Custom Event Trust Rule
      </summary>
      <div class="flex flex-col gap-1.5 min-w-0 mt-2">
        <div class={SETTINGS_GRID_CLS}>
          <Field label="Source">
            {#snippet children(id)}<input {id} type="text" placeholder="source (e.g. plugin:slacker)" bind:value={ruleSrc} />{/snippet}
          </Field>
          <Field label="Event Type">
            {#snippet children(id)}<input {id} type="text" placeholder="type (e.g. slack.message or *)" bind:value={ruleType} />{/snippet}
          </Field>
          <Field label="Actor (optional)">
            {#snippet children(id)}<input {id} type="text" placeholder="actor (optional)" bind:value={ruleActor} />{/snippet}
          </Field>
          <Field label="Trust">
            {#snippet children(id)}
              <select {id} bind:value={ruleTrust}>
                <option value="trusted">trusted</option>
                <option value="untrusted">untrusted</option>
              </select>
            {/snippet}
          </Field>
        </div>
        <Field label="Note">
          {#snippet children(id)}<input {id} type="text" placeholder="note (optional)" bind:value={ruleNote} />{/snippet}
        </Field>
        <div class="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            class="btn btn-sm btn-primary"
            onclick={() =>
              onUpsertRule({
                source: ruleSrc.trim(),
                type: ruleType.trim() || "*",
                actor: ruleActor.trim(),
                trust: ruleTrust,
                note: ruleNote.trim(),
              })}
          >
            Add / Update Rule
          </button>
        </div>
      </div>
    </details>
  </section>
</div>
