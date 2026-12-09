<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api, formatBytes } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";

  export interface VaultFileEntry {
    vault?: string;
    path: string;
    name?: string;
    size_bytes?: number;
    mime_type?: string;
  }

  export interface ImportedFileItem {
    id: string;
    name: string;
    url?: string;
    mime_type?: string;
    is_image?: boolean;
    size_bytes?: number;
  }

  interface Props {
    channel: string;
    topicId?: string;
    onImported: (file: ImportedFileItem) => void;
  }

  let { channel, topicId = "", onImported }: Props = $props();

  let query = $state("");
  let loading = $state(true);
  let errorMsg = $state("");
  let files = $state<VaultFileEntry[]>([]);
  let importingPath = $state("");

  let searchTimer: ReturnType<typeof setTimeout> | null = null;
  let activeCtrl: AbortController | null = null;

  async function loadVaultFiles(q: string) {
    if (activeCtrl) {
      activeCtrl.abort();
    }

    const ctrl = new AbortController();
    activeCtrl = ctrl;
    loading = true;
    errorMsg = "";

    try {
      const res = await api<{ files?: VaultFileEntry[] }>(
        "GET",
        `/v1/assistant/vault/files?vault=all&limit=40&q=${encodeURIComponent(q || "")}`,
        undefined,
        { signal: ctrl.signal },
      );

      if (ctrl.signal.aborted) {
        return;
      }

      files = Array.isArray(res?.files) ? res.files : [];
    } catch (err) {
      if (ctrl.signal.aborted || (err instanceof Error && err.name === "AbortError")) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : "Failed to load vault files";
      files = [];
    } finally {
      if (activeCtrl === ctrl) {
        loading = false;
      }
    }
  }

  function handleSearchInput() {
    if (searchTimer) {
      clearTimeout(searchTimer);
    }

    const nextQ = query;
    searchTimer = setTimeout(() => {
      void loadVaultFiles(nextQ);
    }, 160);
  }

  async function importFile(vf: VaultFileEntry) {
    if (importingPath) {
      return;
    }

    importingPath = vf.path;

    try {
      const imp = await api<{ file?: ImportedFileItem }>("POST", "/v1/assistant/sandbox/vault-import", {
        channel,
        topic_id: topicId || "",
        vault: vf.vault || "agent",
        vault_path: vf.path,
      });

      if (imp?.file) {
        onImported(imp.file);
        appStore.toast(`Staged ${vf.name || vf.path} to /work/in/`, "ok");
      }

      appStore.closeModal();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to stage vault file", "error");
    } finally {
      importingPath = "";
    }
  }

  onMount(() => {
    void loadVaultFiles("");
  });

  onDestroy(() => {
    if (searchTimer) {
      clearTimeout(searchTimer);
    }

    if (activeCtrl) {
      activeCtrl.abort();
    }
  });
</script>

<div class="flex flex-col gap-3 min-w-0">
  <input
    type="search"
    bind:value={query}
    placeholder="Filter Obsidian vault files (PDF, CSV, images, notes)…"
    aria-label="Filter Obsidian vault files"
    oninput={handleSearchInput}
  />
  <div class="flex flex-col gap-1.5 min-w-0 max-h-[360px] overflow-y-auto">
    {#if loading}
      <div class="text-text-soft text-xs">Loading vault files…</div>
    {:else if errorMsg}
      <div class="text-text-soft text-xs">{errorMsg}</div>
    {:else if files.length === 0}
      <div class="text-text-soft text-xs">No matching files found.</div>
    {:else}
      {#each files as vf (`${vf.vault ?? ''}:${vf.path}`)}
        <button
          type="button"
          class="flex flex-col gap-0.5 text-left px-2.5 py-2 rounded-[8px] border border-border bg-bg text-text cursor-pointer hover:border-accent"
          disabled={Boolean(importingPath)}
          onclick={() => void importFile(vf)}
        >
          <div class="font-mono text-xs">{vf.path}</div>
          <div class="text-text-soft text-xs">
            {`${vf.vault || "agent"} · ${formatBytes(vf.size_bytes)} · ${vf.mime_type || "file"}`}
          </div>
        </button>
      {/each}
    {/if}
  </div>
</div>
