<script module lang="ts">
  export { openSpawnModal, openSpawnSessionModal, type SpawnInitialOptions } from "../../lib/agentsModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import type { SpawnSessionResponse } from "../../lib/agents";
  import type { SpawnInitialOptions } from "../../lib/agentsModals";
  import {
    deriveSpawnDevicePool,
    formatDefaultPolicyLabel,
    formatDefaultStrategyLabel,
    SPAWN_HARNESS_OPTIONS,
    submitSpawnSession,
  } from "../../lib/agentsSpawn";
  import { api, buildRepoSuggestions } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { sessionsStore } from "../../lib/stores/sessions.svelte";
  import type { AgentRoutingConfig, PathsCatalog, ProviderNode } from "../../lib/types";
  import DevicePoolPicker from "../DevicePoolPicker.svelte";
  import Field from "../Field.svelte";
  import SvgIcon from "../SvgIcon.svelte";
  import SpawnSessionFormFields from "./SpawnSessionFormFields.svelte";

  interface Props {
    nodes?: ProviderNode[];
    devices?: string[];
    initial?: SpawnInitialOptions;
    pathsCatalog?: PathsCatalog;
    agentCfg?: AgentRoutingConfig;
    onDone?: (res: SpawnSessionResponse) => void;
  }

  let {
    nodes = [],
    devices = undefined,
    initial = {},
    pathsCatalog = { paths: [], repos: [], workspaces: {} },
    agentCfg = {},
    onDone,
  }: Props = $props();

  const defaultDevices = $derived(Array.isArray(agentCfg?.default_devices) ? agentCfg.default_devices : []);
  const devicePool = $derived(deriveSpawnDevicePool(nodes, agentCfg, devices, initial?.device));
  const globalStrategyLabel = $derived(formatDefaultStrategyLabel(agentCfg));
  const globalPolicyLabel = $derived(formatDefaultPolicyLabel(agentCfg));

  const wsHints = $derived(
    Object.entries(agentCfg?.devices || {})
      .filter(([, dc]) => dc?.workspace_dir)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([d, dc]) => `${d}:${dc.workspace_dir}`),
  );

  const initialRepoPath = untrack(() => initial?.repo_path || "");
  let harness = $state(untrack(() => initial?.harness || "claude"));
  let backend = $state("auto");
  let policy = $state("");
  let strategy = $state("");
  let role = $state("");
  let availableRoles = $state<Array<{ slug: string; name: string; source: string }>>([]);
  let repoPath = $state(initialRepoPath);
  let name = $state("");
  let prompt = $state(untrack(() => initial?.prompt || ""));
  let selectedDevices = $state<string[]>([]);
  let initializedDevices = $state(false);
  let spawning = $state(false);
  let errorVal = $state<unknown>(null);

  $effect(() => {
    if (initializedDevices) {
      return;
    }

    initializedDevices = true;
    selectedDevices =
      initial?.device && devicePool.includes(initial.device)
        ? [initial.device]
        : defaultDevices.length > 0
          ? []
          : devicePool.length > 0
            ? [devicePool[0]]
            : [];
    appStore.editing = Boolean(prompt.trim() || repoPath.trim() || name.trim());
  });

  $effect(() => {
    const repo = repoPath.trim();
    const qs = repo ? `?repo=${encodeURIComponent(repo)}` : "";
    const ac = new AbortController();

    void api<{ roles?: Array<{ slug: string; name: string; source: string }> }>(
      "GET",
      `/v1/assistant/roles${qs}`,
      undefined,
      { signal: ac.signal },
    )
      .then((res) => {
        if (!ac.signal.aborted) {
          availableRoles = res.roles || [];
        }
      })
      .catch(() => {
        if (!ac.signal.aborted) {
          availableRoles = [];
        }
      });

    return () => ac.abort();
  });

  const effectiveDevices = $derived(selectedDevices.length > 0 ? selectedDevices : defaultDevices);
  const suggestions = $derived(buildRepoSuggestions(pathsCatalog, effectiveDevices, agentCfg?.devices || {}));
  const target = $derived(effectiveDevices.join(", ") || "Auto");

  const routing = $derived(
    strategy ? (strategy === "least_agents" ? "Least agents" : "Round-robin") : globalStrategyLabel,
  );

  const harnessLabel = $derived(
    SPAWN_HARNESS_OPTIONS.find((opt) => opt.value === harness)?.shortLabel || harness,
  );

  const selectedRoleName = $derived(
    role ? availableRoles.find((r) => r.slug === role)?.name || role : "",
  );

  function markEditing() {
    appStore.editing = Boolean(prompt.trim() || repoPath.trim() || name.trim());
  }

  function labelForDevice(devName: string) {
    const node = nodes.find((n) => n.device === devName);
    const count = node ? node.live_sessions || 0 : 0;
    const online = Boolean(node?.online);

    return `${devName} (${count})${online ? " · online" : " · offline"}`;
  }

  function metaForDevice(devName: string) {
    const node = nodes.find((n) => n.device === devName);

    return {
      online: Boolean(node?.online),
      count: node ? node.live_sessions || 0 : 0,
    };
  }

  function selectRepoSuggestion(val: string) {
    repoPath = val;
    markEditing();
  }

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (spawning) {
      return;
    }

    const modal = appStore.activeModal;

    if (modal) {
      modal.busy = true;
    }

    spawning = true;
    errorVal = null;

    try {
      const res = await submitSpawnSession({
        harness,
        backend,
        name,
        role,
        devices: selectedDevices,
        strategy,
        policy,
        repoPath,
        prompt,
      });

      if (res.session) {
        sessionsStore.applySnapshot(res.session);
      }

      if (appStore.activeModal === modal) {
        appStore.editing = false;
        appStore.closeModal();
      }

      onDone?.(res);
    } catch (err) {
      errorVal = err;
      appStore.toast(err instanceof Error ? err.message : "Failed to spawn session", "error");
    } finally {
      if (modal) {
        modal.busy = false;
      }

      spawning = false;
    }
  }

  const TERMINAL_ICON = ["m4 17 6-6-6-6", "M12 19h8"];
</script>

<form aria-busy={spawning} onsubmit={handleSubmit}>
  <fieldset disabled={spawning} class="grid min-w-0 gap-4 border-0 p-0">
    <SpawnSessionFormFields
      {agentCfg}
      datalistId="spawn-repo-list"
      bind:harness
      bind:backend
      bind:policy
      bind:strategy
      bind:name
      bind:repoPath
      bind:prompt
      {suggestions}
      {wsHints}
      defaultDirectoryOpen={!initialRepoPath}
      extraCustomizedCount={role ? 1 : 0}
      submitting={spawning}
      submitError={errorVal}
      submitLabel="Spawn Session"
      submittingLabel="Spawning…"
      onSelectRepo={selectRepoSuggestion}
      onFieldInput={markEditing}
      onCancel={() => appStore.closeModal()}
    >
      {#snippet summaryHeader()}
        <section
          class="grid min-w-0 gap-2 rounded-[12px] border border-border-subtle bg-surface-alt/60 px-3.5 py-3"
          aria-label="Session configuration"
        >
          <div class="flex min-w-0 items-center justify-between gap-2.5">
            <div class="flex min-w-0 items-center gap-2">
              <span
                aria-hidden="true"
                class="flex size-7 flex-none items-center justify-center rounded-[8px] bg-accent-soft text-accent-text"
              >
                <SvgIcon paths={TERMINAL_ICON} className="size-4" />
              </span>
              <span class="min-w-0 truncate font-mono text-[13px] font-semibold text-text">
                {repoPath.trim() || "New workspace"}
              </span>
            </div>
            <span class="badge badge-info flex-none">{harnessLabel}</span>
          </div>
          <div class="flex flex-wrap items-center gap-1.5 text-[11.5px] text-text-muted">
            <span class="rounded-full border border-border-subtle bg-surface px-2 py-0.5 font-mono text-[11px]">
              {target}
            </span>
            <span class="rounded-full border border-border-subtle bg-surface px-2 py-0.5 text-[11px]">
              Backend: {backend}
            </span>
            <span class="rounded-full border border-border-subtle bg-surface px-2 py-0.5 text-[11px]">
              Policy: {policy || globalPolicyLabel}
            </span>
            <span class="rounded-full border border-border-subtle bg-surface px-2 py-0.5 text-[11px]">
              {routing}
            </span>
            {#if selectedRoleName}
              <span class="rounded-full border border-accent/35 bg-accent-soft px-2 py-0.5 text-[11px] text-accent-text">
                Role: {selectedRoleName}
              </span>
            {/if}
          </div>
        </section>
      {/snippet}

      {#snippet devicePicker()}
        <div class="flex min-w-0 flex-col gap-1.5">
          <span class="text-xs font-semibold text-text-muted">Target Machine(s)</span>
          <DevicePoolPicker
            pool={devicePool}
            selected={selectedDevices}
            {defaultDevices}
            {labelForDevice}
            {metaForDevice}
            onChange={(next) => {
              selectedDevices = next;
            }}
          />
        </div>
      {/snippet}

      {#snippet extraFields()}
        <Field label="Agent Role (optional)">
          {#snippet children(controlId)}
            <select id={controlId} class="w-full max-md:min-h-[44px] max-md:text-[16px]" bind:value={role}>
              <option value="">None (default instructions)</option>
              {#each availableRoles as r (r.slug)}
                <option value={r.slug}>{`${r.name} (${r.source})`}</option>
              {/each}
            </select>
          {/snippet}
        </Field>
      {/snippet}
    </SpawnSessionFormFields>
  </fieldset>
</form>
