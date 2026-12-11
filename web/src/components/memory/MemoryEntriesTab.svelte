<script lang="ts">
  import { relTime } from "../../lib/api";
  import type { MemoryEntry } from "../../lib/memory";
  import {
    ALERT_DANGER_CLS,
    chipCls,
    EMPTY_BOX_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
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

  const trClickableCls =
    "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5 cursor-pointer hover:[&_td]:bg-surface-alt";

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const toolbarSelectCls = "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0";
</script>

{#if entriesError && entries.length === 0}
  <div class={ALERT_DANGER_CLS} role="alert">{entriesError}</div>
{:else}
  <Section title="Memory Entries">
    {#if entriesError}
      <div class={`${ALERT_DANGER_CLS} mb-3`} role="alert">{entriesError}</div>
    {/if}
    <div>
      {#if scopes.length <= 6}
        <div class="flex flex-wrap gap-1.5 items-center mb-2">
          <button
            type="button"
            class={chipCls(scopeFilter === "")}
            onclick={() => {
              scopeFilter = "";
              onSearch();
            }}
          >
            All scopes
          </button>
          {#each scopes as sc (sc)}
            <button
              type="button"
              class={chipCls(scopeFilter === sc)}
              onclick={() => {
                scopeFilter = sc;
                onSearch();
              }}
            >
              {sc}
            </button>
          {/each}
        </div>
      {/if}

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

        {#if scopes.length > 6}
          <select
            class={toolbarSelectCls}
            aria-label="Filter by scope"
            bind:value={scopeFilter}
            onchange={onSearch}
          >
            <option value="">All scopes</option>
            {#each scopes as sc (sc)}
              <option value={sc}>{sc}</option>
            {/each}
          </select>
        {/if}

        <select
          class={toolbarSelectCls}
          aria-label="Filter by kind"
          bind:value={kindFilter}
          onchange={onSearch}
        >
          <option value="">All kinds</option>
          {#each ["preference", "feedback", "project", "reference"] as k (k)}
            <option value={k}>{k}</option>
          {/each}
        </select>

        <select
          class={toolbarSelectCls}
          aria-label="Filter by tier"
          bind:value={tierFilter}
          onchange={onSearch}
        >
          <option value="">All tiers</option>
          {#each ["always", "searchable"] as t (t)}
            <option value={t}>{t}</option>
          {/each}
        </select>

        <select
          class={toolbarSelectCls}
          aria-label="Filter by status"
          bind:value={statusFilter}
          onchange={onSearch}
        >
          <option value="active">active</option>
          <option value="all">all statuses</option>
          <option value="archived">archived</option>
          <option value="superseded">superseded</option>
        </select>
      </div>
    </div>

    {#if entriesLoading && entries.length === 0}
      <div class={EMPTY_BOX_CLS}>Loading memory entries…</div>
    {:else if entries.length === 0}
      <div class={EMPTY_BOX_CLS}>No memory entries match the current filter.</div>
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Memory</th>
              <th class={TABLE_TH_CLS}>Tags</th>
              <th class={TABLE_TH_CLS}>Summary</th>
              <th class={TABLE_TH_CLS}>Updated</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each entries as it (`${it.scope}/${it.key}`)}
              <tr
                class={trClickableCls}
                tabindex="0"
                onclick={() => void openMemoryDetailModal(it.scope, it.key, onRefresh)}
                onkeydown={(ev) => {
                  if (ev.key === "Enter" || ev.key === " ") {
                    ev.preventDefault();
                    void openMemoryDetailModal(it.scope, it.key, onRefresh);
                  }
                }}
              >
                <td data-label="Memory" class={tdPrimaryCls}>
                  <div class="font-mono text-xs text-text-soft">{it.scope}</div>
                  <strong class="font-mono text-xs">{it.key}</strong>
                </td>
                <td data-label="Tags" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge text={it.kind} variant="neutral" />
                    <Badge text={it.tier} variant={it.tier === "always" ? "info" : "neutral"} />
                    {#if it.status !== "active"}
                      <Badge text={it.status} variant="warn" />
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
