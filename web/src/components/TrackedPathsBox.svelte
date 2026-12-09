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

<details class="mt-3 mb-3 rounded-[12px] border border-border-subtle bg-surface px-3.5 py-3 shadow-card" {open}>
  <summary class="cursor-pointer text-[13px] font-semibold text-text">
    Known Directories &amp; Repos ({paths.length})
  </summary>
  <div class="mt-2 grid min-w-0 gap-3">
    {#if paths.length === 0}
      <div class="text-xs text-text-soft">
        No directories or repos recorded yet — they are captured automatically from agent heartbeats, spawns, and Slacker configs.
      </div>
    {:else}
      <div
        class="w-full overflow-x-auto [-webkit-overflow-scrolling:touch] rounded-[12px] border border-border-subtle bg-surface shadow-card max-md:overflow-x-visible max-md:border-none max-md:bg-transparent max-md:shadow-none"
      >
        <table class="w-full border-collapse text-left text-[13px] max-md:block">
          <thead class="max-md:hidden">
            <tr>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Device
              </th>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Repo
              </th>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Directory
              </th>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Source
              </th>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Last Seen
              </th>
              <th
                class="border-b border-border-subtle bg-surface-alt px-3 py-2.5 align-top text-[11px] font-semibold tracking-[0.04em] whitespace-nowrap text-text-soft uppercase"
              >
                Actions
              </th>
            </tr>
          </thead>
          <tbody class="max-md:flex max-md:w-full max-md:flex-col max-md:gap-2.5">
            {#each paths as p (`${p.device}:${p.path}`)}
              {@const canEdit = appStore.isAdmin || appStore.caller?.name === p.device}
              <tr class="max-md:block max-md:rounded-[10px] max-md:border max-md:border-border max-md:bg-surface max-md:px-3 max-md:py-2.5">
                <td
                  data-label="Device"
                  class="border-b border-border-subtle px-3 py-2.5 align-top font-mono text-xs max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:border-border max-md:px-0 max-md:py-1.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:flex-none max-md:before:pt-0.5 max-md:before:text-left max-md:before:text-[11px] max-md:before:font-semibold max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:uppercase max-md:before:content-[attr(data-label)]"
                >
                  {p.device}
                </td>
                <td
                  data-label="Repo"
                  class="border-b border-border-subtle px-3 py-2.5 align-top font-mono text-xs max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:border-border max-md:px-0 max-md:py-1.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:flex-none max-md:before:pt-0.5 max-md:before:text-left max-md:before:text-[11px] max-md:before:font-semibold max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:uppercase max-md:before:content-[attr(data-label)]"
                >
                  {p.repo || "-"}
                </td>
                <td
                  data-label="Directory"
                  class="border-b border-border-subtle px-3 py-2.5 align-top font-mono text-xs max-md:block max-md:border-border max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:text-left max-md:text-[12.5px] max-md:break-words"
                >
                  {p.path}
                  {#if p.subpath}
                    <div class="mt-1"><Badge text={`subpath: ${p.subpath}`} variant="info" /></div>
                  {/if}
                </td>
                <td
                  data-label="Source"
                  class="border-b border-border-subtle px-3 py-2.5 align-top text-xs text-text-soft max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:border-border max-md:px-0 max-md:py-1.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:flex-none max-md:before:pt-0.5 max-md:before:text-left max-md:before:text-[11px] max-md:before:font-semibold max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:uppercase max-md:before:content-[attr(data-label)]"
                >
                  {p.source || "-"} ({p.use_count || 1})
                </td>
                <td
                  data-label="Last Seen"
                  class="border-b border-border-subtle px-3 py-2.5 align-top text-xs max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:border-border max-md:px-0 max-md:py-1.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:flex-none max-md:before:pt-0.5 max-md:before:text-left max-md:before:text-[11px] max-md:before:font-semibold max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:uppercase max-md:before:content-[attr(data-label)]"
                >
                  {relTime(p.last_seen)}
                </td>
                <td
                  data-label="Actions"
                  class="border-b border-border-subtle px-3 py-2.5 align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:border-b-0 max-md:px-0 max-md:pt-2 max-md:pb-0.5 max-md:text-left max-md:text-[12.5px] max-md:break-words max-md:before:mb-0.5 max-md:before:flex-none max-md:before:pt-0.5 max-md:before:text-left max-md:before:text-[11px] max-md:before:font-semibold max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:uppercase max-md:before:content-[attr(data-label)]"
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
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

    <form class="m-0 flex flex-wrap items-center gap-2" onsubmit={addPath}>
      {#if appStore.isAdmin && knownDevices.length > 0}
        <select
          class="max-md:min-h-10 max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0 max-md:text-base"
          aria-label="Device"
          bind:value={selectedDevice}
        >
          {#each knownDevices as d (d)}
            <option value={d}>{d}</option>
          {/each}
        </select>
      {:else}
        <input
          type="text"
          class="max-md:min-h-10 max-md:flex-[1_1_100%] max-md:text-base"
          aria-label="Device"
          value={appStore.caller?.name || ""}
          disabled
        />
      {/if}
      <input
        type="text"
        class="flex-[1_1_200px] max-md:min-h-10 max-md:flex-[1_1_100%] max-md:text-base"
        aria-label="Directory path"
        placeholder="Add directory (/abs/path, ~/path, or workspace subpath)"
        bind:value={pathVal}
      />
      <input
        type="text"
        class="max-w-[150px] max-md:min-h-10 max-md:max-w-none max-md:flex-[1_1_100%] max-md:text-base"
        aria-label="Repo name"
        placeholder="Repo name (optional)"
        bind:value={repoVal}
      />
      <button type="submit" class="btn btn-sm btn-primary" disabled={adding}>+ Track Path</button>
    </form>
  </div>
</details>
