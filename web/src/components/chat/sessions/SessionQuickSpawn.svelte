<script lang="ts">
  import type { SpawnSessionResponse } from "../../../lib/agents";
  import { api, fetchPathsCatalog } from "../../../lib/api";
  import {
    buildQuickSpawnRepos,
    loadSavedRepoByDevice,
    QUICK_SPAWN_DEVICE_STORAGE_KEY,
    QUICK_SPAWN_HARNESS_STORAGE_KEY,
    QUICK_SPAWN_REPO_STORAGE_KEY,
    saveSavedRepoByDevice,
  } from "../../../lib/chat/sessions";
  import {
    type DevicesResponse,
    deviceRepoKey,
    extractActiveDeviceNames,
    type ProvidersResponse,
    readStoredHarness,
    resolveInitialDevice,
    resolveInitialRepo,
    type SpawnMeta,
  } from "../../../lib/chat/sessionsDrawerHelpers";
  import type { StorageLike } from "../../../lib/chat/topics";
  import { readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../../lib/textareaSubmit";
  import type { AgentSession } from "../../../lib/types";
  import CapErrorBanner from "../../agents/CapErrorBanner.svelte";
  import Field from "../../Field.svelte";

  interface Props {
    spawnOpen: boolean;
    getStorage: () => StorageLike | null;
    onMergeDeviceIPs: (devRes: DevicesResponse | null | undefined) => void;
    onClose: () => void;
    onSpawned: (session: AgentSession | undefined) => void;
  }

  let { spawnOpen, getStorage, onMergeDeviceIPs, onClose, onSpawned }: Props = $props();

  const uid = $props.id();
  const repoDatalistId = `drawer-spawn-repos-${uid}`;

  let spawnMeta = $state<SpawnMeta | null>(null);
  let spawnMetaLoading = $state(false);
  let spawnMetaError = $state<Error | null>(null);
  let spawnMetaPromise: Promise<SpawnMeta> | null = null;

  let selectedHarness = $state<"claude" | "agy" | "codex">("claude");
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

  const spawnCfg = $derived(spawnMeta?.provRes?.config || {});
  const spawnNodes = $derived(spawnMeta?.provRes?.nodes || []);
  const spawnDevices = $derived(extractActiveDeviceNames(spawnMeta?.devRes));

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

  function initSpawnFormFromMeta(meta: SpawnMeta) {
    const cfg = meta.provRes.config || {};
    const devices = extractActiveDeviceNames(meta.devRes);
    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];
    const autoAllowed = defaultDevices.length > 0 || devices.length > 1;
    const store = getStorage();
    const loadedRepoMap = { ...loadSavedRepoByDevice(store) };
    savedRepoMap = loadedRepoMap;

    selectedHarness = readStoredHarness(store);

    const nextDevice = resolveInitialDevice(
      store,
      devices,
      autoAllowed,
      QUICK_SPAWN_DEVICE_STORAGE_KEY,
    );

    selectedDevice = nextDevice;

    const legacySavedRepo = store
      ? String(store.getItem(QUICK_SPAWN_REPO_STORAGE_KEY) || "").trim()
      : "";

    repoValue = resolveInitialRepo(
      meta,
      loadedRepoMap,
      legacySavedRepo,
      nextDevice,
      autoPool,
    );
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
    spawnMetaPromise = Promise.all([
      api<ProvidersResponse>("GET", "/v1/providers"),
      api<DevicesResponse>("GET", "/v1/devices"),
      fetchPathsCatalog(""),
    ])
      .then(([provRes, devRes, pathsCatalog]) => {
        onMergeDeviceIPs(devRes);

        const meta: SpawnMeta = {
          provRes: provRes || {},
          devRes: devRes || {},
          pathsCatalog: pathsCatalog || { paths: [], repos: [], workspaces: {} },
        };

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

    const cfg = spawnMeta.provRes.config || {};

    const nextRepos = buildQuickSpawnRepos(spawnMeta.pathsCatalog, {
      device: selectedDevice,
      defaultDevices: autoPool,
      deviceConfigs: cfg.devices || {},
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
      const res = await api<SpawnSessionResponse & { session?: AgentSession }>(
        "POST",
        "/v1/sessions/spawn",
        {
          source: "ui",
          harness: selectedHarness,
          backend: backendValue,
          name: nameValue.trim(),
          devices,
          strategy: strategyValue,
          policy: policyValue,
          repo_path: repoPath,
          prompt: promptValue.trim(),
        },
      );

      appStore.toast(
        `Spawned ${res.harness}:${res.backend} ${res.session_name} on ${res.target_device}`,
        "ok",
      );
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
    {#if spawnMetaLoading && !spawnMeta}
      <div class="text-xs text-text-soft">Loading devices and repos…</div>
    {:else if spawnMetaError && !spawnMeta}
      <CapErrorBanner error={spawnMetaError} />
    {:else if spawnMeta}
      <form
        class="grid min-w-0 bg-surface border border-border-subtle rounded-[12px] px-3 py-[11px] gap-[10px] shadow-card"
        onsubmit={(ev) => void handleSpawnSubmit(ev)}
      >
        <div class="flex flex-wrap items-center justify-between gap-[6px]">
          <strong class="text-xs">Quick Spawn</strong>
          <button type="button" class="btn btn-sm btn-ghost" onclick={onClose}>Cancel</button>
        </div>

        <div class="flex flex-col gap-[5px] min-w-0">
          <div class="flex items-center justify-between gap-2">
            <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">MACHINE</span>
            <span class="text-[11px] text-text-muted font-mono">
              {spawnOnlineCount}/{spawnDevices.length} online
            </span>
          </div>
          <div class="flex flex-nowrap gap-[6px] overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden pb-px">
            {#if spawnAutoAllowed}
              {@const poolCount = autoPool.length}
              <button
                type="button"
                class={`inline-flex items-center gap-[6px] flex-none whitespace-nowrap px-[10px] py-[5px] rounded-[8px] border [font:inherit] text-xs cursor-pointer transition-[background-color,border-color,color] duration-140 max-[768px]:min-h-9 ${selectedDevice === "" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] text-text font-semibold" : "border-border-subtle bg-bg text-text-muted font-medium hover:bg-surface-alt hover:border-border-strong hover:text-text"}`}
                onclick={() => selectDevice("")}
              >
                <span>Auto</span>
                <span class={`text-[11px] font-mono ${selectedDevice === "" ? "text-accent-text" : "text-text-soft"}`}>
                  {poolCount}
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

        <div class="flex flex-col gap-[5px] min-w-0">
          <div class="flex items-center justify-between gap-2">
            <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">DIRECTORY</span>
            <span class="text-[11px] text-text-muted font-mono">
              {selectedDevice ? `on ${selectedDevice}` : "auto pool"}
            </span>
          </div>
          <div
            class={spawnRepoSuggestions.length === 0
              ? "hidden"
              : "grid grid-cols-[repeat(auto-fill,minmax(145px,1fr))] gap-[6px] max-h-[156px] overflow-y-auto"}
          >
            {#each spawnRepoSuggestions.slice(0, 8) as s (s.value)}
              {@const repoActive = repoValue.trim() === s.value}
              <button
                type="button"
                class={`flex flex-col items-start gap-0.5 min-w-0 px-[9px] py-[6px] rounded-[8px] border text-text [font:inherit] text-left cursor-pointer transition-[background-color,border-color] duration-140 max-[768px]:min-h-9 ${repoActive ? "bg-accent-soft border-accent" : "border-border-subtle bg-bg hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))]"}`}
                title={s.detail}
                onclick={() => selectRepoSuggestion(s.value)}
              >
                <span class="flex items-center justify-between gap-[6px] w-full min-w-0">
                  <span class={`text-[12.5px] font-semibold truncate ${repoActive ? "text-accent-text" : "text-text"}`}>
                    {s.name}
                  </span>
                  {#if !selectedDevice && s.devices.length > 0}
                    <span class="text-[10.5px] font-mono text-text-soft flex-[0_1_auto] truncate">
                      {s.devices.join(", ")}
                    </span>
                  {/if}
                </span>
                {#if s.pathHint}
                  <span class="text-[10.5px] font-mono text-text-muted w-full truncate">{s.pathHint}</span>
                {/if}
              </button>
            {/each}
          </div>
          <div
            class={spawnRepoSuggestions.length > 0
              ? "hidden"
              : "px-2 py-[6px] rounded-[8px] border border-dashed border-border bg-bg text-xs text-text-soft"}
          >
            {selectedDevice
              ? `No recent directories on ${selectedDevice} — enter a path below.`
              : "No recorded directories yet — enter a path below."}
          </div>
          <div>
            <input
              type="text"
              class="w-full text-[12.5px] max-[768px]:text-[16px]"
              list={repoDatalistId}
              value={repoValue}
              placeholder={selectedDevice
                ? `Path on ${selectedDevice} (e.g. fleet or ~/...)`
                : "Repo name or ~/path"}
              aria-label="Repository or directory"
              oninput={(ev) => {
                const val = ev.currentTarget.value;
                repoValue = val;
                savedRepoMap = {
                  ...savedRepoMap,
                  [deviceRepoKey(selectedDevice)]: val.trim(),
                };
              }}
            />
            <datalist id={repoDatalistId}>
              {#each spawnRepoSuggestions as s (s.value)}
                <option value={s.value} label={s.label || s.detail || undefined}></option>
              {/each}
            </datalist>
          </div>
        </div>

        <div class="flex flex-col gap-[5px] min-w-0">
          <div class="flex items-center justify-between gap-2">
            <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">AGENT</span>
          </div>
          <fieldset
            class="m-0 grid grid-cols-3 gap-1 p-[3px] rounded-[9px] bg-bg border border-border"
            aria-label="Agent harness"
          >
            {#each [
              ["claude", "Claude"],
              ["agy", "Agy"],
              ["codex", "Codex"],
            ] as const as [val, label]}
              <button
                type="button"
                class={`border-0 rounded-[6px] px-2 py-[5px] [font:inherit] text-[12.5px] cursor-pointer transition-[background-color,color] duration-140 max-[768px]:min-h-9 ${selectedHarness === val ? "bg-surface text-accent-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
                aria-pressed={selectedHarness === val ? "true" : "false"}
                onclick={() => selectHarness(val)}
              >
                {label}
              </button>
            {/each}
          </fieldset>
        </div>

        <div class="flex flex-col gap-[5px] min-w-0">
          <div class="flex items-center justify-between gap-2">
            <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">PROMPT</span>
          </div>
          <textarea
            rows={2}
            class="max-[768px]:text-[16px]"
            bind:value={promptValue}
            placeholder="Optional prompt (blank = interactive session)…"
            aria-label="Initial prompt"
            onkeydown={handleFormTextareaKeydown}
          ></textarea>
        </div>

        <div>
          {#if spawnSubmitError}
            <CapErrorBanner error={spawnSubmitError} />
          {/if}
        </div>

        <div class="flex flex-wrap items-center justify-between gap-[6px]">
          <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-[14px] py-3 [&>summary]:cursor-pointer [&>summary]:font-semibold [&>summary]:text-[13px] [&>summary]:text-text">
            <summary class="text-xs text-text-soft">Advanced</summary>
            <div class="grid grid-cols-2 max-[420px]:grid-cols-1 gap-2 mt-1">
              <Field label="Backend">
                {#snippet children(id)}
                  <select {id} class="max-[768px]:text-[16px]" bind:value={backendValue} aria-label="Backend">
                    <option value="auto">Auto (provider default)</option>
                    <option value="rex">Rex</option>
                    <option value="tmux">tmux</option>
                    <option value="app">Antigravity App</option>
                  </select>
                {/snippet}
              </Field>
              <Field label="Policy">
                {#snippet children(id)}
                  <select {id} class="max-[768px]:text-[16px]" bind:value={policyValue} aria-label="Permission policy">
                    <option value="">Default ({spawnCfg.default_policy || "auto"})</option>
                    <option value="auto">Auto</option>
                    <option value="bypass">Bypass</option>
                    <option value="safe">Safe</option>
                  </select>
                {/snippet}
              </Field>
              <Field label="Routing Strategy">
                {#snippet children(id)}
                  <select {id} class="max-[768px]:text-[16px]" bind:value={strategyValue} aria-label="Routing strategy">
                    <option value="">Default ({spawnCfg.default_strategy || "least_agents"})</option>
                    <option value="least_agents">Least agents</option>
                    <option value="round_robin">Round-robin</option>
                  </select>
                {/snippet}
              </Field>
              <Field label="Session Name">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    class="max-[768px]:text-[16px]"
                    bind:value={nameValue}
                    placeholder="auto-generated if blank"
                    aria-label="Session name"
                  />
                {/snippet}
              </Field>
            </div>
          </details>
          <button
            type="submit"
            class="btn btn-sm btn-primary"
            disabled={spawnSubmitting}
          >
            Spawn
          </button>
        </div>
      </form>
    {/if}
  {/if}
</div>
