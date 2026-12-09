<script lang="ts">
  import { api, relTime } from "../lib/api";
  import { appStore } from "../lib/stores/app.svelte";
  import type { PathCatalogEntry, PathsCatalog } from "../lib/types";
  import Badge from "./Badge.svelte";
  import CopyButton from "./CopyButton.svelte";

  interface Props {
    catalog: PathsCatalog | null;
    devices?: string[];
    open?: boolean;
    useLabel?: string;
    onUse?: (entry: PathCatalogEntry) => void;
    onChanged?: () => void;
  }

  let { catalog, devices = [], open = false, useLabel = "Use", onUse, onChanged }: Props = $props();

  const paths = $derived(Array.isArray(catalog?.paths) ? catalog.paths : []);

  const knownDevices = $derived(
    devices.length > 0
      ? devices
      : Array.from(new Set([appStore.caller?.name || "", ...paths.map((p) => p.device)].filter(Boolean))).sort(),
  );

  let selectedDevice = $state("");
  let pathVal = $state("");
  let repoVal = $state("");
  let adding = $state(false);

  $effect(() => {
    if (!selectedDevice) {
      selectedDevice = appStore.caller?.name || knownDevices[0] || "";
    }
  });

  async function removePath(p: PathCatalogEntry) {
    try {
      await api("DELETE", `/v1/agents/paths?device=${encodeURIComponent(p.device)}&path=${encodeURIComponent(p.path)}`);
      appStore.toast(`Removed ${p.path}`, "ok");
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove path", "error");
    }
  }

  async function addPath(ev: SubmitEvent) {
    ev.preventDefault();
    const cleanPath = pathVal.trim();

    if (!cleanPath) {
      appStore.toast("Directory path is required", "warn");

      return;
    }

    adding = true;

    try {
      await api("POST", "/v1/agents/paths", {
        device: selectedDevice.trim(),
        path: cleanPath,
        repo: repoVal.trim(),
      });
      pathVal = "";
      repoVal = "";
      appStore.toast("Tracked directory saved", "ok");
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save path", "error");
    } finally {
      adding = false;
    }
  }
</script>

<details class="details-box mt-3 mb-3" {open}>
  <summary>Known Directories &amp; Repos ({paths.length})</summary>
  <div class="form-grid mt-2">
    {#if paths.length === 0}
      <div class="muted small">
        No directories or repos recorded yet — they are captured automatically from agent heartbeats, spawns, and Slacker configs.
      </div>
    {:else}
      <div class="table-wrap">
        <table class="responsive-table">
          <thead>
            <tr>
              <th>Device</th>
              <th>Repo</th>
              <th>Directory</th>
              <th>Source</th>
              <th>Last Seen</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each paths as p (`${p.device}:${p.path}`)}
              {@const canEdit = appStore.isAdmin || appStore.caller?.name === p.device}
              <tr>
                <td data-label="Device" class="mono small">{p.device}</td>
                <td data-label="Repo" class="mono small">{p.repo || "-"}</td>
                <td data-label="Directory" class="mono small cell-primary">
                  {p.path}
                  {#if p.subpath}
                    <div class="mt-1"><Badge text={`subpath: ${p.subpath}`} variant="info" /></div>
                  {/if}
                </td>
                <td data-label="Source" class="small muted">{p.source || "-"} ({p.use_count || 1})</td>
                <td data-label="Last Seen" class="small">{relTime(p.last_seen)}</td>
                <td data-label="Actions" class="cell-actions">
                  <div class="actions-row">
                    {#if onUse}
                      <button type="button" class="btn btn-sm" onclick={() => onUse(p)}>{useLabel}</button>
                    {/if}
                    <CopyButton text={p.subpath || p.tilde_path || p.path} label="Copy" />
                    {#if canEdit}
                      <button type="button" class="btn btn-sm btn-danger" onclick={() => removePath(p)}>Remove</button>
                    {/if}
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}

    <form class="toolbar m-0" onsubmit={addPath}>
      {#if appStore.isAdmin && knownDevices.length > 0}
        <select aria-label="Device" bind:value={selectedDevice}>
          {#each knownDevices as d}
            <option value={d}>{d}</option>
          {/each}
        </select>
      {:else}
        <input type="text" aria-label="Device" value={appStore.caller?.name || ""} disabled />
      {/if}
      <input
        type="text"
        class="grow"
        aria-label="Directory path"
        placeholder="Add directory (/abs/path, ~/path, or workspace subpath)"
        bind:value={pathVal}
      />
      <input
        type="text"
        class="max-w-sm"
        aria-label="Repo name"
        placeholder="Repo name (optional)"
        bind:value={repoVal}
      />
      <button type="submit" class="btn btn-sm btn-primary" disabled={adding}>+ Track Path</button>
    </form>
  </div>
</details>
