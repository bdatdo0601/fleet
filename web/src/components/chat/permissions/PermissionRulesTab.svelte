<script lang="ts">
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
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0 flex items-center justify-between gap-3 flex-wrap"
  >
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
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={scanning}
        onclick={onScanAndSuggest}
      >
        {scanning ? "Scanning…" : "Scan & Suggest (jev)"}
      </button>
    </div>
  </section>

  {#if Array.isArray(suggestions)}
    {#if suggestions.length === 0}
      <div
        class="border border-[color-mix(in_srgb,var(--accent)_32%,var(--border-subtle))] bg-[color-mix(in_srgb,var(--accent-soft)_45%,var(--surface))] rounded-[12px] px-3.5 py-3 flex flex-col gap-2.5"
      >
        <div class="flex items-center justify-between gap-2.5 flex-wrap">
          <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
            <strong>Jev Scan Complete</strong>
            <Badge text="0 new" variant="neutral" />
          </div>
          <button type="button" class="btn btn-sm" onclick={onDismissSuggestions}>
            Dismiss
          </button>
        </div>
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          No new event-trust rule suggestions for your unconfigured categories.
        </div>
      </div>
    {:else}
      <section
        class="border border-[color-mix(in_srgb,var(--accent)_32%,var(--border-subtle))] bg-[color-mix(in_srgb,var(--accent-soft)_45%,var(--surface))] rounded-[12px] px-3.5 py-3 flex flex-col gap-2.5"
      >
        <div class="flex items-center justify-between gap-2.5 flex-wrap">
          <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
            <strong>Jev Rule Suggestions</strong>
            <Badge text={`${suggestions.length} ready`} variant="info" />
          </div>
          <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
            {#if trustedSuggestions.length > 0 && trustedSuggestions.length < suggestions.length}
              <button
                type="button"
                class="btn btn-sm"
                disabled={applyingTrusted}
                onclick={onApplyTrustedSuggestions}
              >
                Apply Trusted ({trustedSuggestions.length})
              </button>
            {/if}
            <button
              type="button"
              class="btn btn-sm btn-primary"
              disabled={applyingAll}
              onclick={onApplyAllSuggestions}
            >
              {applyingAll ? "Applying…" : `Apply All (${suggestions.length})`}
            </button>
            <button type="button" class="btn btn-sm" onclick={onDismissSuggestions}>
              Dismiss
            </button>
          </div>
        </div>
        <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
          {#each suggestions as s}
            {@const trustVal = suggestionTrust(s)}
            {@const conf =
              typeof s.confidence === "number" && s.confidence > 0
                ? `${Math.round(s.confidence * 100)}% confidence`
                : ""}
            {@const meta = [s.reason || "", conf].filter(Boolean).join(" · ")}
            <div
              class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
            >
              <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                  <span class="font-mono text-xs">{s.source || "*"} / {s.type || "*"}</span>
                  {#if s.actor}
                    <Badge text={`actor: ${s.actor}`} variant="neutral" />
                  {/if}
                </div>
                {#if meta}
                  <div class="leading-[1.4] break-words text-xs text-text-soft">{meta}</div>
                {/if}
              </div>
              <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                <Badge text={trustVal} variant={trustVal === "trusted" ? "ok" : "warn"} />
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => onApplySuggestionList([s])}
                >
                  Apply
                </button>
              </div>
            </div>
          {/each}
        </div>
      </section>
    {/if}
  {/if}

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
  >
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Observed Event Categories</h4>
      <Badge text={String(observed.length)} variant="neutral" />
    </div>
    <div class="flex items-center justify-between gap-2 flex-wrap">
      <div
        class="inline-flex items-center gap-0.5 p-[3px] rounded-[8px] bg-surface-alt border border-border-subtle"
      >
        <button
          type="button"
          class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "all" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
          onclick={() => (filterMode = "all")}
        >
          All ({observed.length})
        </button>
        <button
          type="button"
          class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "untrusted" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
          onclick={() => (filterMode = "untrusted")}
        >
          Untrusted ({counts.untrustedCount})
        </button>
        <button
          type="button"
          class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "trusted" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
          onclick={() => (filterMode = "trusted")}
        >
          Trusted ({counts.trustedCount})
        </button>
      </div>
      <input
        type="search"
        class="flex-[1_1_180px] max-w-[260px] min-w-[140px] max-md:max-w-none max-md:w-full"
        placeholder="Filter source, type, or actor…"
        aria-label="Filter observed event categories"
        bind:value={searchQuery}
      />
    </div>
    <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
      {#if filteredObserved.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          {observed.length === 0
            ? "No events recorded in events.db yet."
            : "No observed event categories match this filter."}
        </div>
      {:else}
        {#each filteredObserved as ev}
          {@const isTrusted = isObservedEventTrusted(ev)}
          {@const subParts = [
            ev.sample_title ? `“${ev.sample_title}”` : "",
            ev.rule_source ? `matched: ${ev.rule_source}` : "",
          ].filter(Boolean)}
          <div
            class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
          >
            <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
              <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                <span class="font-mono text-xs">{ev.source || "?"} · {ev.type || "?"}</span>
                {#if ev.sample_actor}
                  <Badge text={`actor: ${ev.sample_actor}`} variant="neutral" />
                {/if}
              </div>
              {#if subParts.length > 0}
                <div class="leading-[1.4] break-words text-xs text-text-soft">
                  {subParts.join(" · ")}
                </div>
              {/if}
            </div>
            <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
              <span
                class="text-[11.5px] text-text-muted tabular-nums px-1.5 py-0.5 rounded-full bg-surface-alt"
              >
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
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
  >
    <div class="flex items-center justify-between gap-2.5">
      <h4 class="m-0 text-[14px] font-semibold text-text">Configured Trust Rules</h4>
      <Badge text={String(rules.length)} variant="neutral" />
    </div>
    <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
      {#if rules.length === 0}
        <div class="px-3 py-3.5 text-center text-xs text-text-soft">
          No custom event trust rules configured.
        </div>
      {:else}
        {#each rules as r}
          <div
            class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
          >
            <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
              <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                <span class="font-mono text-xs">{r.source || "*"} / {r.type || "*"}</span>
                {#if r.actor}
                  <Badge text={`actor: ${r.actor}`} variant="neutral" />
                {/if}
              </div>
              {#if r.note}
                <div class="leading-[1.4] break-words text-xs text-text-soft">{r.note}</div>
              {/if}
            </div>
            <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
              <Badge
                text={r.trust || "untrusted"}
                variant={r.trust === "trusted" ? "ok" : "warn"}
              />
              <button
                type="button"
                class="btn btn-sm btn-danger"
                onclick={() => onDeleteRule(r)}
              >
                Delete
              </button>
            </div>
          </div>
        {/each}
      {/if}
    </div>

    <details class="pt-1">
      <summary class="cursor-pointer text-[13px] font-semibold text-accent-text py-1">
        + Add Custom Event Trust Rule
      </summary>
      <div class="flex flex-col gap-1.5 min-w-0 mt-2">
        <div
          class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
        >
          <Field label="Source">
            {#snippet children(id)}
              <input {id} type="text" placeholder="source (e.g. plugin:slacker)" bind:value={ruleSrc} />
            {/snippet}
          </Field>
          <Field label="Event Type">
            {#snippet children(id)}
              <input {id} type="text" placeholder="type (e.g. slack.message or *)" bind:value={ruleType} />
            {/snippet}
          </Field>
          <Field label="Actor (optional)">
            {#snippet children(id)}
              <input {id} type="text" placeholder="actor (optional)" bind:value={ruleActor} />
            {/snippet}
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
          {#snippet children(id)}
            <input {id} type="text" placeholder="note (optional)" bind:value={ruleNote} />
          {/snippet}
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
