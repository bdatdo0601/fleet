<script lang="ts">
  import { loadSpawnMetadata, type SpawnMetadata, submitSpawnSession } from "../../../lib/agentsSpawn";
  import {
    deviceRepoKey,
    readStoredHarness,
    resolveInitialDevice,
    resolveInitialRepo,
  } from "../../../lib/chat/sessionsDrawerHelpers";
  import {
    buildQuickSpawnRepos,
    loadSavedRepoByDevice,
    QUICK_SPAWN_DEVICE_STORAGE_KEY,
    QUICK_SPAWN_HARNESS_STORAGE_KEY,
    QUICK_SPAWN_REPO_STORAGE_KEY,
    saveSavedRepoByDevice,
  } from "../../../lib/chat/sessionsFormat";
  import type { StorageLike } from "../../../lib/chat/topics";
  import { readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import type { AgentSession, DeviceRecord } from "../../../lib/types";
  import CapErrorBanner from "../../agents/CapErrorBanner.svelte";
  import SpawnSessionFormFields from "../../agents/SpawnSessionFormFields.svelte";

  interface Props {
    spawnOpen: boolean;
    getStorage: () => StorageLike | null;
    onMergeDeviceIPs: (devices: readonly DeviceRecord[] | null | undefined) => void;
    onClose: () => void;
    onSpawned: (session: AgentSession | undefined) => void;
  }

  let { spawnOpen, getStorage, onMergeDeviceIPs, onClose, onSpawned }: Props = $props();

  const uid = $props.id();
  const repoDatalistId = `drawer-spawn-repos-${uid}`;

  let spawnMeta = $state<SpawnMetadata | null>(null);
  let spawnMetaLoading = $state(false);
  let spawnMetaError = $state<Error | null>(null);
  let spawnMetaPromise: Promise<SpawnMetadata> | null = null;

  let selectedHarness = $state<string>("claude");
  let selectedDevice = $state("");
  let savedRepoMap = $state<Record<string, string>>({});
  let repoValue = $state("");
  let promptValue = $state("");
  let backendValue = $state("auto");
  let policyValue = $state("");
  let strategyValue = $state("");
  let nameValue = $state("");
  let spawnSubmitting = $state(false);
  let spawnSubmitError = $state<Error | null>(null);
  let prevSpawnOpen = false;

  const spawnCfg = $derived(spawnMeta?.config || {});
  const spawnNodes = $derived(spawnMeta?.nodes || []);
  const spawnDevices = $derived(spawnMeta?.devices || []);

  const spawnDefaultDevices = $derived(
    Array.isArray(spawnCfg.default_devices) ? spawnCfg.default_devices : [],
  );

  const spawnAutoAllowed = $derived(spawnDefaultDevices.length > 0 || spawnDevices.length > 1);
  const autoPool = $derived(spawnDefaultDevices.length ? spawnDefaultDevices : spawnDevices);

  const spawnOnlineCount = $derived(
    spawnDevices.filter((dev) => Boolean(spawnNodes.find((n) => n.device === dev && n.online))).length,
  );

  const spawnRepoSuggestions = $derived(
    spawnMeta
      ? buildQuickSpawnRepos(spawnMeta.pathsCatalog, {
          device: selectedDevice,
          defaultDevices: autoPool,
          deviceConfigs: spawnCfg.devices || {},
        })
      : [],
  );

  function initSpawnFormFromMeta(meta: SpawnMetadata) {
    const defaultDevices = Array.isArray(meta.config.default_devices) ? meta.config.default_devices : [];
    const autoAllowed = defaultDevices.length > 0 || meta.devices.length > 1;
    const pool = defaultDevices.length ? defaultDevices : meta.devices;
    const store = getStorage();
    const loadedRepoMap = { ...loadSavedRepoByDevice(store) };
    savedRepoMap = loadedRepoMap;

    selectedHarness = readStoredHarness(store);

    const nextDevice = resolveInitialDevice(
      store,
      meta.devices,
      autoAllowed,
      QUICK_SPAWN_DEVICE_STORAGE_KEY,
    );

    selectedDevice = nextDevice;

    const legacySavedRepo = store
      ? String(store.getItem(QUICK_SPAWN_REPO_STORAGE_KEY) || "").trim()
      : "";

    repoValue = resolveInitialRepo(meta, loadedRepoMap, legacySavedRepo, nextDevice, pool);
    spawnSubmitError = null;
  }

  function loadSpawnMeta(force = false) {
    if (spawnMeta && !force) {
      return Promise.resolve(spawnMeta);
    }

    if (spawnMetaPromise && !force) {
      return spawnMetaPromise;
    }

    spawnMetaLoading = true;
    spawnMetaError = null;
    spawnMetaPromise = loadSpawnMetadata()
      .then((meta) => {
        onMergeDeviceIPs(meta.rawDevices);
        spawnMeta = meta;
        initSpawnFormFromMeta(meta);

        return meta;
      })
      .catch((err) => {
        spawnMetaError =
          err instanceof Error
            ? err
            : new Error(readErrorMessage(err, "Failed loading spawn metadata"));
        throw err;
      })
      .finally(() => {
        spawnMetaLoading = false;
        spawnMetaPromise = null;
      });

    return spawnMetaPromise;
  }

  function selectDevice(nextDev: string) {
    if (!spawnMeta) {
      return;
    }

    selectedDevice = nextDev;
    getStorage()?.setItem?.(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);

    const nextRepos = buildQuickSpawnRepos(spawnMeta.pathsCatalog, {
      device: selectedDevice,
      defaultDevices: autoPool,
      deviceConfigs: spawnMeta.config.devices || {},
    });

    const savedForDev = savedRepoMap[deviceRepoKey(selectedDevice)] || "";
    const curVal = repoValue.trim();
    const curMatches = Boolean(curVal && nextRepos.some((r) => r.value === curVal));

    if (savedForDev) {
      repoValue = savedForDev;
    } else if (!curMatches) {
      repoValue = nextRepos[0]?.value || "";
    }
  }

  function selectHarness(val: "claude" | "agy" | "codex") {
    selectedHarness = val;
    getStorage()?.setItem?.(QUICK_SPAWN_HARNESS_STORAGE_KEY, val);
  }

  function selectRepoSuggestion(val: string) {
    repoValue = val;
    const nextMap = { ...savedRepoMap, [deviceRepoKey(selectedDevice)]: val };
    savedRepoMap = nextMap;
    saveSavedRepoByDevice(getStorage(), nextMap);
  }

  async function handleSpawnSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (spawnSubmitting) {
      return;
    }

    spawnSubmitting = true;
    spawnSubmitError = null;
    const repoPath = repoValue.trim();
    const repo = spawnRepoSuggestions.find((item) => item.value === repoPath);

    const devices = selectedDevice
      ? [selectedDevice]
      : repo
        ? autoPool.filter((device) => repo.devices.includes(device))
        : autoPool;

    const nextMap = { ...savedRepoMap, [deviceRepoKey(selectedDevice)]: repoPath };
    savedRepoMap = nextMap;
    const store = getStorage();
    saveSavedRepoByDevice(store, nextMap);

    store?.setItem?.(QUICK_SPAWN_REPO_STORAGE_KEY, repoPath);
    store?.setItem?.(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);

    try {
      const res = await submitSpawnSession({
        harness: selectedHarness,
        backend: backendValue,
        name: nameValue,
        devices,
        strategy: strategyValue,
        policy: policyValue,
        repoPath,
        prompt: promptValue,
      });

      promptValue = "";
      nameValue = "";
      onSpawned(res?.session);
    } catch (err) {
      spawnSubmitError =
        err instanceof Error ? err : new Error(readErrorMessage(err, "Spawn failed"));
      appStore.toast(readErrorMessage(err, "Spawn failed"), "error");
    } finally {
      spawnSubmitting = false;
    }
  }

  $effect(() => {
    const isSp = spawnOpen;

    if (isSp && !prevSpawnOpen) {
      if (!spawnMeta) {
        void loadSpawnMeta();
      } else {
        initSpawnFormFromMeta(spawnMeta);
      }
    }

    prevSpawnOpen = isSp;
  });
</script>

<div class={spawnOpen ? "px-3 py-[10px] border-b border-border bg-surface-alt max-h-[68%] overflow-y-auto" : "hidden"}>
  {#if spawnOpen}
    <div class="flex items-center justify-between gap-1.5 mb-2">
      <strong class="text-xs">Quick Spawn</strong>
      <button type="button" class="btn btn-sm btn-ghost max-md:min-h-10" onclick={onClose}>Cancel</button>
    </div>
    {#if spawnMetaLoading && !spawnMeta}
      <div class="text-xs text-text-soft">Loading devices and repos…</div>
    {:else if spawnMetaError && !spawnMeta}
      <CapErrorBanner error={spawnMetaError} />
    {:else if spawnMeta}
      <form
        class="grid min-w-0 bg-surface border border-border-subtle rounded-[12px] px-3 py-[11px] gap-[10px] shadow-card"
        onsubmit={(ev) => void handleSpawnSubmit(ev)}
      >
        <SpawnSessionFormFields
          variant="compact"
          agentCfg={spawnCfg}
          datalistId={repoDatalistId}
          bind:harness={selectedHarness}
          bind:backend={backendValue}
          bind:policy={policyValue}
          bind:strategy={strategyValue}
          bind:name={nameValue}
          bind:repoPath={repoValue}
          bind:prompt={promptValue}
          suggestions={spawnRepoSuggestions}
          {selectedDevice}
          submitting={spawnSubmitting}
          submitError={spawnSubmitError}
          submitLabel="Spawn"
          onSelectRepo={selectRepoSuggestion}
          onRepoInput={(val) => {
            savedRepoMap = {
              ...savedRepoMap,
              [deviceRepoKey(selectedDevice)]: val.trim(),
            };
          }}
          onHarnessChange={selectHarness}
        >
          {#snippet devicePicker()}
            <div class="flex flex-col gap-[5px] min-w-0">
              <div class="flex items-center justify-between gap-2">
                <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">MACHINE</span>
                <span class="text-[11px] text-text-muted font-mono">
                  {spawnOnlineCount}/{spawnDevices.length} online
                </span>
              </div>
              <div class="flex flex-nowrap gap-[6px] overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden pb-px">
                {#if spawnAutoAllowed}
                  <button
                    type="button"
                    class={`inline-flex items-center gap-[6px] flex-none whitespace-nowrap px-[10px] py-[5px] rounded-[8px] border [font:inherit] text-xs cursor-pointer transition-[background-color,border-color,color] duration-140 max-[768px]:min-h-9 ${selectedDevice === "" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] text-text font-semibold" : "border-border-subtle bg-bg text-text-muted font-medium hover:bg-surface-alt hover:border-border-strong hover:text-text"}`}
                    onclick={() => selectDevice("")}
                  >
                    <span>Auto</span>
                    <span class={`text-[11px] font-mono ${selectedDevice === "" ? "text-accent-text" : "text-text-soft"}`}>
                      {autoPool.length}
                    </span>
                  </button>
                {/if}
                {#each spawnDevices as dev}
                  {@const node = spawnNodes.find((n) => n.device === dev)}
                  {@const count = node?.live_sessions || 0}
                  {@const online = Boolean(node?.online)}
                  <button
                    type="button"
                    class={`inline-flex items-center gap-[6px] flex-none whitespace-nowrap px-[10px] py-[5px] rounded-[8px] border [font:inherit] text-xs cursor-pointer transition-[background-color,border-color,color] duration-140 max-[768px]:min-h-9 ${selectedDevice === dev ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] text-text font-semibold" : "border-border-subtle bg-bg text-text-muted font-medium hover:bg-surface-alt hover:border-border-strong hover:text-text"}`}
                    onclick={() => selectDevice(dev)}
                  >
                    <span class={`w-[7px] h-[7px] rounded-full flex-none ${online ? "bg-ok" : "bg-text-soft"}`}></span>
                    <span>{dev}</span>
                    <span class={`text-[11px] font-mono ${selectedDevice === dev ? "text-accent-text" : "text-text-soft"}`}>
                      {count}
                    </span>
                  </button>
                {/each}
              </div>
            </div>
          {/snippet}
        </SpawnSessionFormFields>
      </form>
    {/if}
  {/if}
</div>
