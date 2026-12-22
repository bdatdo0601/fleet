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
    submitSpawnSession,
  } from "../../lib/agentsSpawn";
  import { api, buildRepoSuggestions } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { sessionsStore } from "../../lib/stores/sessions.svelte";
  import type { AgentRoutingConfig, PathsCatalog, ProviderNode } from "../../lib/types";
  import DevicePoolPicker from "../DevicePoolPicker.svelte";
  import Field from "../Field.svelte";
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

  let harness = $state(untrack(() => initial?.harness || "claude"));
  let backend = $state("auto");
  let policy = $state("");
  let strategy = $state("");
  let role = $state("");
  let availableRoles = $state<Array<{ slug: string; name: string; source: string }>>([]);
  let repoPath = $state(untrack(() => initial?.repo_path || ""));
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
  const routing = $derived(strategy ? (strategy === "least_agents" ? "Least agents" : "Round-robin") : globalStrategyLabel);

  function markEditing() {
    appStore.editing = Boolean(prompt.trim() || repoPath.trim() || name.trim());
  }

  function labelForDevice(devName: string) {
    const node = nodes.find((n) => n.device === devName);
    const count = node ? node.live_sessions || 0 : 0;
    const online = Boolean(node?.online);

    return `${devName} (${count})${online ? " · online" : " · offline"}`;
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
</script>

<form aria-busy={spawning} onsubmit={handleSubmit}>
  <fieldset disabled={spawning} class="grid gap-3 min-w-0 border-0 p-0">
    <SpawnSessionFormFields
      variant="modal"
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
      submitting={spawning}
      submitError={errorVal}
      submitLabel="Spawn Session"
      submittingLabel="Spawning…"
      onSelectRepo={selectRepoSuggestion}
      onFieldInput={markEditing}
      onCancel={() => appStore.closeModal()}
    >
      {#snippet summaryHeader()}
        <section class="grid min-w-0 gap-1 rounded-xl bg-surface-alt px-3 py-2.5" aria-label="Session configuration">
          <div class="text-sm font-semibold text-text wrap-anywhere">{repoPath.trim() || "New workspace"}</div>
          <div class="text-xs text-text-muted wrap-anywhere">
            {harness} on {target} · Backend {backend} · Policy {policy || globalPolicyLabel} · {routing}
          </div>
        </section>
      {/snippet}

      {#snippet devicePicker()}
        <div class="flex flex-col gap-[5px] min-w-0">
          <span class="text-xs font-semibold text-text-muted">Target Machine(s)</span>
          <DevicePoolPicker
            pool={devicePool}
            selected={selectedDevices}
            {defaultDevices}
            {labelForDevice}
            onChange={(next) => {
              selectedDevices = next;
            }}
          />
        </div>
      {/snippet}

      {#snippet extraFields()}
        <Field label="Agent Role (optional)">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={role}>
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
