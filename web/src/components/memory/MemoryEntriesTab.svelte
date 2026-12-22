<script lang="ts">
  import { relTime } from "../../lib/api";
  import type { MemoryEntry } from "../../lib/memory";
  import { bulkMemoryAction, MEMORY_KINDS } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import { openMemoryDetailModal } from "./MemoryDetailModal.svelte";

  interface Props {
    scopes: string[];
    entries: MemoryEntry[];
    entriesLoading: boolean;
    entriesError: string;
    searchQ: string;
    scopeFilter: string;
    kindFilter: string;
    tierFilter: string;
    statusFilter: string;
    onSearch: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    scopes,
    entries,
    entriesLoading,
    entriesError,
    searchQ = $bindable(),
    scopeFilter = $bindable(),
    kindFilter = $bindable(),
    tierFilter = $bindable(),
    statusFilter = $bindable(),
    onSearch,
    onRefresh,
  }: Props = $props();

  let selectedKeys = $state<string[]>([]);
  let bulkScopeTarget = $state("assistant");
  let bulkBusy = $state(false);

  function rowId(it: MemoryEntry) {
    return `${it.scope}::${it.key}`;
  }

  function toggleRow(id: string) {
    selectedKeys = selectedKeys.includes(id)
      ? selectedKeys.filter((x) => x !== id)
      : [...selectedKeys, id];
  }

  async function runBulk(action: "suppress" | "archive" | "promote_always" | "move_scope") {
    if (selectedKeys.length === 0 || bulkBusy) {
      return;
    }

    const items = selectedKeys.map((id) => {
      const idx = id.indexOf("::");

      return { scope: id.slice(0, idx), key: id.slice(idx + 2) };
    });

    bulkBusy = true;

    try {
      const res = await bulkMemoryAction(items, action, action === "move_scope" ? bulkScopeTarget.trim() : "");
      appStore.toast(`Bulk ${action}: ${res.succeeded} ok, ${res.failed} failed`, res.failed > 0 ? "warn" : "ok");
      selectedKeys = [];
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Bulk action failed", "error");
    } finally {
      bulkBusy = false;
    }
  }

  const trClickableCls =
    "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5 cursor-pointer hover:[&_td]:bg-surface-alt";

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const toolbarSelectCls = "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0";

  const scopeChipItems = $derived.by(() => {
    const items: Array<{ id: string; label: string }> = [{ id: "", label: "All scopes" }];
    const seen = new Set<string>([""]);

    const raw = Array.from(
      new Set(["global", "assistant", "channel:*", "project:*", "repo:*", "device:*", ...scopes]),
    ).slice(0, 12);

    for (const sc of raw) {
      const id = sc.endsWith(":*") ? sc.slice(0, -1) : sc;

      if (!seen.has(id)) {
        seen.add(id);
        items.push({ id, label: sc });
      }
    }

    return items;
  });
</script>

{#if entriesError && entries.length === 0}
  <AlertBanner variant="danger" role="alert">{entriesError}</AlertBanner>
{:else}
  <Section title="Memory Entries">
    {#if entriesError}
      <AlertBanner variant="danger" role="alert" className="mb-3">{entriesError}</AlertBanner>
    {/if}
    <div>
      <FilterChips
        items={scopeChipItems}
        active={scopeFilter}
        ariaLabel="Filter by scope"
        className="mb-2"
        onSelect={(sc) => {
          scopeFilter = sc;
          onSearch();
        }}
      />

      <div class="flex flex-wrap items-center gap-2 mb-3">
        <input
          type="search"
          class="flex-[1_1_200px] min-w-0 max-md:flex-[1_1_100%]"
          aria-label="Search memories"
          placeholder="FTS5 search memories…"
          bind:value={searchQ}
          onkeydown={(ev) => {
            if (ev.key === "Enter") {
              onSearch();
            }
          }}
        />
        <button type="button" class="btn btn-sm btn-primary" onclick={onSearch}>Search</button>

        <select class={toolbarSelectCls} aria-label="Filter by kind" bind:value={kindFilter} onchange={onSearch}>
          <option value="">All kinds</option>
          {#each MEMORY_KINDS as k (k)}
            <option value={k}>{k}</option>
          {/each}
        </select>

        <select class={toolbarSelectCls} aria-label="Filter by tier" bind:value={tierFilter} onchange={onSearch}>
          <option value="">All tiers</option>
          {#each ["always", "searchable"] as t (t)}
            <option value={t}>{t}</option>
          {/each}
        </select>

        <select class={toolbarSelectCls} aria-label="Filter by status" bind:value={statusFilter} onchange={onSearch}>
          <option value="active">active</option>
          <option value="suppressed">suppressed</option>
          <option value="all">all statuses</option>
          <option value="archived">archived</option>
          <option value="superseded">superseded</option>
        </select>
      </div>

      {#if selectedKeys.length > 0}
        <div class="flex flex-wrap items-center gap-2 mb-3 px-3 py-2 rounded-[10px] border border-border bg-surface-alt">
          <span class="text-xs font-medium">{`${selectedKeys.length} selected`}</span>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("suppress")}>Suppress</button>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("archive")}>Archive</button>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("promote_always")}>Promote Always</button>
          <input type="text" class="w-[140px]" aria-label="Target scope" bind:value={bulkScopeTarget} placeholder="assistant" />
          <button type="button" class="btn btn-sm" disabled={bulkBusy || !bulkScopeTarget.trim()} onclick={() => void runBulk("move_scope")}>Move Scope</button>
          <button type="button" class="btn btn-sm btn-ghost" onclick={() => (selectedKeys = [])}>Clear</button>
        </div>
      {/if}
    </div>

    {#if entriesLoading && entries.length === 0}
      <EmptyState description="Loading memory entries…" />
    {:else if entries.length === 0}
      <EmptyState description="No memory entries match the current filter." />
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={`${TABLE_TH_CLS} w-[36px]`}>Sel</th>
              <th class={TABLE_TH_CLS}>Memory</th>
              <th class={TABLE_TH_CLS}>Tags</th>
              <th class={TABLE_TH_CLS}>Summary</th>
              <th class={TABLE_TH_CLS}>Updated</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each entries as it (rowId(it))}
              {@const rid = rowId(it)}
              <tr
                class={trClickableCls}
                onclick={() => void openMemoryDetailModal(it.scope, it.key, onRefresh)}
              >
                <td data-label="Select" class={TABLE_TD_CLS}>
                  <input
                    type="checkbox"
                    aria-label={`Select ${it.scope}/${it.key}`}
                    checked={selectedKeys.includes(rid)}
                    onclick={(ev) => ev.stopPropagation()}
                    onchange={() => toggleRow(rid)}
                  />
                </td>
                <td data-label="Memory" class={tdPrimaryCls}>
                  <div class="font-mono text-xs text-text-soft">{it.scope}</div>
                  <strong class="font-mono text-xs">{it.key}</strong>
                </td>
                <td data-label="Tags" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge text={it.kind} variant="neutral" />
                    <Badge text={it.tier} variant={it.tier === "always" ? "info" : "neutral"} />
                    {#if (it.evidence_count ?? 0) > 0}
                      <Badge text={`${it.evidence_count} ev`} variant="ok" />
                    {/if}
                    {#if it.status !== "active"}
                      <Badge text={it.status} variant={it.status === "suppressed" ? "danger" : "warn"} />
                    {/if}
                    {#if it.locked}
                      <Badge text="locked" variant="info" />
                    {/if}
                  </div>
                </td>
                <td data-label="Summary" class={`${TABLE_TD_CLS} text-xs`}>{it.summary}</td>
                <td data-label="Updated" class={TABLE_TD_CLS}>
                  <div>{relTime(it.updated_at)}</div>
                  <div class="text-xs text-text-soft">{`${it.source} r${it.revision}`}</div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Section>
{/if}
