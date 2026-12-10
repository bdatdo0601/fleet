<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import { parseJsonObject } from "../../lib/decode";
  import type {
    PluginCollectionInfo,
    PluginCollectionSpec,
    PluginStoreRecord,
  } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    chipCls,
    INPUT_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    TEXTAREA_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface Props {
    pluginName: string;
    collectionsConfig: { [name: string]: PluginCollectionSpec };
  }

  let { pluginName, collectionsConfig }: Props = $props();

  let collections = $state<PluginCollectionInfo[]>([]);
  let selectedCol = $state("");
  let searchQuery = $state("");
  let filterValues = $state<{ [field: string]: string }>({});
  let records = $state<PluginStoreRecord[]>([]);
  let loadingCols = $state(false);
  let loadingRecords = $state(false);
  let errorMsg = $state("");
  let reloadSeq = $state(0);

  let editorOpen = $state(false);
  let editingId = $state("");
  let editorIdInput = $state("");
  let editorJson = $state("{\n  \n}");
  let saving = $state(false);

  const activeCollection = $derived(
    collections.find((c) => c.name === selectedCol) || null,
  );

  const activeFilterFields = $derived(
    activeCollection?.filter_fields ||
      collectionsConfig[selectedCol]?.filter_fields ||
      [],
  );

  async function loadCollections(signal: AbortSignal) {
    loadingCols = true;
    errorMsg = "";

    try {
      const res = await api<{ collections?: PluginCollectionInfo[] }>(
        "GET",
        `/v1/plugins/${encodeURIComponent(pluginName)}/store/collections`,
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      collections = res.collections || [];

      if (collections.length > 0 && !collections.some((c) => c.name === selectedCol)) {
        selectedCol = collections[0].name;
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      loadingCols = false;
    }
  }

  function buildRecordsPath() {
    const q = searchQuery.trim();
    const base = `/v1/plugins/${encodeURIComponent(pluginName)}/store`;

    if (q) {
      const params = new URLSearchParams({ collection: selectedCol, q, limit: "100" });

      return `${base}/search?${params.toString()}`;
    }

    const params = new URLSearchParams({ limit: "100" });

    for (const field of activeFilterFields) {
      const val = (filterValues[field] || "").trim();

      if (val) {
        params.set(`filter.${field}`, val);
      }
    }

    return `${base}/${encodeURIComponent(selectedCol)}?${params.toString()}`;
  }

  async function loadRecords(signal: AbortSignal) {
    if (!selectedCol) {
      records = [];

      return;
    }

    loadingRecords = true;
    errorMsg = "";

    try {
      const path = buildRecordsPath();
      const res = await api<{ records?: PluginStoreRecord[] }>("GET", path, undefined, { signal });

      if (signal.aborted) {
        return;
      }

      records = res.records || [];
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      loadingRecords = false;
    }
  }

  $effect(() => {
    const _name = pluginName;
    const _seq = reloadSeq;
    const _refresh = appStore.refreshEpoch;
    void _name;
    void _seq;
    void _refresh;

    const ac = new AbortController();

    untrack(() => {
      void loadCollections(ac.signal);
    });

    return () => ac.abort();
  });

  $effect(() => {
    const _name = pluginName;
    const _col = selectedCol;
    const _q = searchQuery;
    const _filters = JSON.stringify(filterValues);
    const _seq = reloadSeq;
    void _name;
    void _col;
    void _q;
    void _filters;
    void _seq;

    const ac = new AbortController();

    untrack(() => {
      void loadRecords(ac.signal);
    });

    return () => ac.abort();
  });

  function openNewRecord() {
    editingId = "";
    editorIdInput = "";
    editorJson = "{}";
    editorOpen = true;
  }

  function openEditRecord(rec: PluginStoreRecord) {
    editingId = rec.id;
    editorIdInput = rec.id;
    editorJson = JSON.stringify(rec.data, null, 2);
    editorOpen = true;
  }

  async function saveRecord(ev: SubmitEvent) {
    ev.preventDefault();
    const id = (editingId || editorIdInput).trim();

    if (!(selectedCol && id)) {
      appStore.toast("Collection and record ID are required", "warn");

      return;
    }

    let parsed: ReturnType<typeof parseJsonObject>;

    try {
      parsed = parseJsonObject(editorJson);
    } catch {
      parsed = null;
    }

    if (!parsed) {
      appStore.toast("Record payload must be valid JSON object", "warn");

      return;
    }

    saving = true;

    try {
      await api(
        "PUT",
        `/v1/plugins/${encodeURIComponent(pluginName)}/store/${encodeURIComponent(selectedCol)}/${encodeURIComponent(id)}`,
        parsed,
      );

      appStore.toast(`Saved ${selectedCol}/${id}`, "ok");
      editorOpen = false;
      reloadSeq += 1;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      saving = false;
    }
  }

  async function deleteRecord(rec: PluginStoreRecord) {
    const ok = await appStore.confirmDialog(
      "Delete Record?",
      `Delete record "${rec.id}" from collection "${rec.collection}"?`,
      "Delete",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api(
        "DELETE",
        `/v1/plugins/${encodeURIComponent(pluginName)}/store/${encodeURIComponent(rec.collection)}/${encodeURIComponent(rec.id)}`,
      );
      appStore.toast(`Deleted ${rec.collection}/${rec.id}`, "ok");
      reloadSeq += 1;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  function formatPreview(rec: PluginStoreRecord) {
    const raw = JSON.stringify(rec.data);

    return raw.length > 140 ? `${raw.slice(0, 140)}…` : raw;
  }
</script>

<div class="flex min-w-0 flex-col gap-3">
  {#if collections.length > 0}
    <div class="flex flex-wrap items-center justify-between gap-2">
      <fieldset class="m-0 flex flex-wrap items-center gap-1.5 border-0 p-0" aria-label="Collections">
        {#each collections as col (col.name)}
          <button
            type="button"
            class={`${chipCls(col.name === selectedCol)} inline-flex items-center gap-1.5`}
            aria-pressed={col.name === selectedCol}
            onclick={() => {
              selectedCol = col.name;
              filterValues = {};
              editorOpen = false;
            }}
          >
            <span>{col.name}</span>
            <span class="font-mono text-[11px] opacity-80">{col.count}</span>
          </button>
        {/each}
      </fieldset>

      <div class="flex items-center gap-1.5">
        <button type="button" class="btn btn-sm" onclick={() => { reloadSeq += 1; }}>
          Refresh
        </button>
        <button type="button" class="btn btn-sm btn-primary" onclick={openNewRecord}>
          New Record
        </button>
      </div>
    </div>
  {/if}

  {#if activeCollection}
    <Card padding="compact">
      <div class="flex flex-wrap items-end gap-2.5">
        <Field label="Full-Text Search" extraClass="flex-[1_1_220px]">
          {#snippet children(id)}
            <input
              {id}
              type="search"
              class={INPUT_CLS}
              placeholder="Search collection records…"
              bind:value={searchQuery}
            />
          {/snippet}
        </Field>

        {#each activeFilterFields as ff (ff)}
          <Field label={`Filter: ${ff}`} extraClass="flex-[0_1_170px]">
            {#snippet children(id)}
              <input
                {id}
                type="text"
                class={INPUT_CLS}
                placeholder={`Exact ${ff}`}
                value={filterValues[ff] || ""}
                oninput={(ev) => {
                  filterValues = { ...filterValues, [ff]: ev.currentTarget.value };
                }}
              />
            {/snippet}
          </Field>
        {/each}
      </div>
      <div class="mt-2 flex flex-wrap items-center gap-2 text-xs text-text-soft font-mono">
        <Badge text={activeCollection.schema} variant="neutral" />
        {#if activeCollection.search_fields?.length}
          <span>search: {activeCollection.search_fields.join(", ")}</span>
        {/if}
      </div>
    </Card>
  {/if}

  {#if editorOpen}
    <Card>
      <form class="flex flex-col gap-2.5" onsubmit={saveRecord}>
        <div class="flex items-center justify-between gap-2">
          <h4 class="m-0 text-[13.5px] font-semibold">
            {editingId ? `Edit ${selectedCol}/${editingId}` : `New Record in ${selectedCol}`}
          </h4>
          <button type="button" class="btn btn-sm btn-ghost" onclick={() => { editorOpen = false; }}>
            Close
          </button>
        </div>

        <Field label="Record ID">
          {#snippet children(id)}
            <input
              {id}
              type="text"
              class={INPUT_CLS}
              readonly={Boolean(editingId)}
              placeholder="record-id"
              bind:value={editorIdInput}
            />
          {/snippet}
        </Field>

        <Field label="JSON Payload">
          {#snippet children(id)}
            <textarea
              {id}
              rows={7}
              class={`${TEXTAREA_CLS} font-mono text-[12px]`}
              bind:value={editorJson}
            ></textarea>
          {/snippet}
        </Field>

        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-sm" onclick={() => { editorOpen = false; }}>
            Cancel
          </button>
          <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>
            {saving ? "Saving…" : "Save Record"}
          </button>
        </div>
      </form>
    </Card>
  {/if}

  {#if errorMsg}
    <AlertBanner variant="danger" role="alert">{errorMsg}</AlertBanner>
  {:else if loadingCols || loadingRecords}
    <EmptyState title="Loading plugin store…" />
  {:else if collections.length === 0}
    <EmptyState title="No store collections" description="This plugin does not declare any storage collections." />
  {:else if records.length === 0}
    <EmptyState
      title="No records found"
      description={searchQuery ? "Try clearing the search query or filters." : "Add a record to this collection."}
    />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr class={TABLE_TR_CLS}>
            <th class={TABLE_TH_CLS}>ID</th>
            <th class={TABLE_TH_CLS}>Data</th>
            <th class={TABLE_TH_CLS}>Updated</th>
            <th class={TABLE_TH_CLS}>Actions</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each records as rec (rec.id)}
            <tr class={TABLE_TR_CLS}>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="ID">{rec.id}</td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px] break-all`} data-label="Data">
                {formatPreview(rec)}
              </td>
              <td class={TABLE_TD_CLS} data-label="Updated">{relTime(rec.updated_at)}</td>
              <td class={TABLE_TD_CLS} data-label="Actions">
                <div class="flex flex-wrap gap-1.5 max-md:justify-end">
                  <button type="button" class="btn btn-sm" onclick={() => openEditRecord(rec)}>
                    Edit
                  </button>
                  <button type="button" class="btn btn-sm btn-danger" onclick={() => deleteRecord(rec)}>
                    Delete
                  </button>
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</div>
