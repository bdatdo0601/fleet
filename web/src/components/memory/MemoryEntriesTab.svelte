<script lang="ts">
  import { relTime } from "../../lib/api";
  import {
    activationLabel,
    activationVariant,
    type MemoryEntry,
    sendMemoryFeedback,
    setMemoryPinned,
  } from "../../lib/memory";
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
    pinnedOnly: boolean;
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
    pinnedOnly = $bindable(),
    statusFilter = $bindable(),
    onSearch,
    onRefresh,
  }: Props = $props();

  let selectedKeys = $state<string[]>([]);
  let bulkScopeTarget = $state("global");
  let bulkBusy = $state(false);
  let rowBusy = $state("");

  function rowId(it: MemoryEntry) {
    return `${it.scope}::${it.key}`;
  }

  function toggleRow(id: string) {
    selectedKeys = selectedKeys.includes(id)
      ? selectedKeys.filter((x) => x !== id)
      : [...selectedKeys, id];
  }

  async function runBulk(action: "pin" | "unpin" | "suppress" | "archive" | "move_scope") {
    if (selectedKeys.length === 0 || bulkBusy) {
      return;
    }

    const items = selectedKeys.map((id) => {
      const idx = id.indexOf("::");

      return { scope: id.slice(0, idx), key: id.slice(idx + 2) };
    });

    bulkBusy = true;

    try {
      const res = await bulkMemoryAction(
        items,
        action,
        action === "move_scope" ? bulkScopeTarget.trim() : "",
      );

      appStore.toast(`Bulk ${action}: ${res.succeeded} ok, ${res.failed} failed`, res.failed > 0 ? "warn" : "ok");
      selectedKeys = [];
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Bulk action failed", "error");
    } finally {
      bulkBusy = false;
    }
  }

  async function quickPin(it: MemoryEntry, ev: MouseEvent) {
    ev.stopPropagation();

    if (rowBusy) {
      return;
    }

    rowBusy = `pin:${rowId(it)}`;

    try {
      await setMemoryPinned(it.scope, it.key, !it.pinned);
      appStore.toast(it.pinned ? "Unpinned memory" : "Pinned memory", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Pin toggle failed", "error");
    } finally {
      rowBusy = "";
    }
  }

  async function quickBoost(it: MemoryEntry, ev: MouseEvent) {
    ev.stopPropagation();

    if (rowBusy) {
      return;
    }

    rowBusy = `boost:${rowId(it)}`;

    try {
      await sendMemoryFeedback({ scope: it.scope, key: it.key, outcome: "helpful" });
      appStore.toast(`Boosted ${it.key}`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Feedback failed", "error");
    } finally {
      rowBusy = "";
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
      new Set(["global", "assistant", "wiki:agent", "repo:*", "channel:*", "device:*", ...scopes]),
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
  <Section title="Memory Graph Nodes">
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
          class="flex-[1_1_220px] min-w-0 max-md:flex-[1_1_100%]"
          aria-label="Search memories"
          placeholder="Hybrid BM25 + vector + 1-hop graph search…"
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

        <select class={toolbarSelectCls} aria-label="Filter by status" bind:value={statusFilter} onchange={onSearch}>
          <option value="active_dormant">active + dormant</option>
          <option value="active">active only</option>
          <option value="dormant">dormant</option>
          <option value="suppressed">suppressed</option>
          <option value="archived">archived</option>
          <option value="superseded">superseded</option>
          <option value="all">all statuses</option>
        </select>

        <label class="inline-flex items-center gap-1.5 text-xs cursor-pointer px-2 py-1 rounded-[8px] border border-border">
          <input type="checkbox" class="accent-accent cursor-pointer" bind:checked={pinnedOnly} onchange={onSearch} />
          <span>Pinned only</span>
        </label>
      </div>

      {#if selectedKeys.length > 0}
        <div class="flex flex-wrap items-center gap-2 mb-3 px-3 py-2 rounded-[10px] border border-border bg-surface-alt">
          <span class="text-xs font-medium">{`${selectedKeys.length} selected`}</span>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("pin")}>Pin</button>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("unpin")}>Unpin</button>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("suppress")}>Forget</button>
          <button type="button" class="btn btn-sm" disabled={bulkBusy} onclick={() => void runBulk("archive")}>Archive</button>
          <input type="text" class="w-[140px]" aria-label="Target scope" bind:value={bulkScopeTarget} placeholder="global" />
          <button type="button" class="btn btn-sm" disabled={bulkBusy || !bulkScopeTarget.trim()} onclick={() => void runBulk("move_scope")}>Move Scope</button>
          <button type="button" class="btn btn-sm btn-ghost" onclick={() => (selectedKeys = [])}>Clear</button>
        </div>
      {/if}
    </div>

    {#if entriesLoading && entries.length === 0}
      <EmptyState description="Loading memory nodes…" />
    {:else if entries.length === 0}
      <EmptyState description="No memory nodes match the current filter." />
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={`${TABLE_TH_CLS} w-[36px]`}>Sel</th>
              <th class={TABLE_TH_CLS}>Node</th>
              <th class={TABLE_TH_CLS}>Activation & Links</th>
              <th class={TABLE_TH_CLS}>Summary</th>
              <th class={TABLE_TH_CLS}>Actions</th>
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
                <td data-label="Node" class={tdPrimaryCls}>
                  <div class="font-mono text-xs text-text-soft">{it.scope}</div>
                  <strong class="font-mono text-xs">{it.key}</strong>
                  <div class="text-[11px] text-text-soft mt-0.5">{`${it.source} · r${it.revision} · ${relTime(it.updated_at)}`}</div>
                </td>
                <td data-label="Activation" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge text={it.kind} variant="neutral" />
                    <Badge text={activationLabel(it)} variant={activationVariant(it)} />
                    {#if (it.edge_count ?? 0) > 0}
                      <Badge text={`${it.edge_count} links`} variant="info" />
                    {/if}
                    {#if (it.evidence_count ?? 0) > 0}
                      <Badge text={`${it.evidence_count} ev`} variant="ok" />
                    {/if}
                    {#if it.status !== "active"}
                      <Badge text={it.status} variant={it.status === "suppressed" ? "danger" : "warn"} />
                    {/if}
                  </div>
                </td>
                <td data-label="Summary" class={`${TABLE_TD_CLS} text-xs`}>
                  {it.summary}
                  {#if it.origin_path}
                    <div class="font-mono text-[11px] text-text-soft mt-0.5">{it.origin_path}</div>
                  {/if}
                </td>
                <td data-label="Actions" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1 max-md:justify-end">
                    <button
                      type="button"
                      class="btn btn-sm"
                      disabled={rowBusy !== ""}
                      onclick={(ev) => void quickPin(it, ev)}
                    >
                      {it.pinned ? "Unpin" : "Pin"}
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm"
                      disabled={rowBusy !== ""}
                      onclick={(ev) => void quickBoost(it, ev)}
                    >
                      +Boost
                    </button>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Section>
{/if}
