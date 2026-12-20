<script module lang="ts">
  export { openSpawnModal, openSpawnSessionModal, type SpawnInitialOptions } from "../../lib/agentsModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import type { SpawnSessionResponse } from "../../lib/agents";
  import type { SpawnInitialOptions } from "../../lib/agentsModals";
  import { api, buildRepoSuggestions } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import type { AgentRoutingConfig, PathsCatalog, ProviderNode } from "../../lib/types";
  import DevicePoolPicker from "../DevicePoolPicker.svelte";
  import Field from "../Field.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";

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

  const devicePool = $derived.by(() => {
    if (Array.isArray(devices)) {
      return devices;
    }

    return Array.from(
      new Set([
        ...nodes.map((n) => n.device),
        ...defaultDevices,
        ...Object.keys(agentCfg?.devices || {}),
        ...(initial?.device ? [initial.device] : []),
      ].filter(Boolean)),
    ).sort();
  });

  const globalStrategyLabel = $derived(
    (agentCfg?.default_strategy || "least_agents") === "round_robin" ? "round-robin" : "least agents",
  );

  const globalPolicyLabel = $derived(agentCfg?.default_policy || "auto");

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
      const base = {
        source: "ui",
        harness,
        backend,
        name: name.trim(),
        devices: selectedDevices,
        strategy,
        policy,
        repo_path: repoPath.trim(),
        prompt: prompt.trim(),
      };

      const trimmedRole = role.trim();
      const spawnPayload = trimmedRole ? { ...base, role: trimmedRole } : base;

      const res = await api<SpawnSessionResponse>("POST", "/v1/sessions/spawn", spawnPayload);

      appStore.toast(`Spawned ${res.harness}:${res.backend} session ${res.session_name} on ${res.target_device}`, "ok");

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
    <section class="grid min-w-0 gap-1 rounded-xl bg-surface-alt px-3 py-2.5" aria-label="Session configuration">
      <div class="text-sm font-semibold text-text wrap-anywhere">{repoPath.trim() || "New workspace"}</div>
      <div class="text-xs text-text-muted wrap-anywhere">{harness} on {target} · Backend {backend} · Policy {policy || globalPolicyLabel} · {routing}</div>
    </section>

    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
      <Field label="Provider / Harness">
        {#snippet children(controlId)}
          <select id={controlId} bind:value={harness}>
            <option value="claude">claude</option>
            <option value="agy">agy (antigravity)</option>
            <option value="codex">codex</option>
          </select>
        {/snippet}
      </Field>

      <Field label="Backend">
        {#snippet children(controlId)}
          <select id={controlId} bind:value={backend}>
            <option value="auto">Auto (provider default: app for agy, rex for CLI)</option>
            <option value="rex">Rex (interactive terminal / remote control)</option>
            <option value="tmux">tmux (detached session)</option>
            <option value="app">Antigravity App</option>
          </select>
        {/snippet}
      </Field>
    </div>

    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
      <Field label="Permission Policy">
        {#snippet children(controlId)}
          <select id={controlId} bind:value={policy}>
            <option value="">{`Default (${globalPolicyLabel})`}</option>
            <option value="auto">Auto</option>
            <option value="bypass">Bypass (skip permissions)</option>
            <option value="safe">Safe (manual / plan)</option>
          </select>
        {/snippet}
      </Field>

      <Field label="Routing Strategy">
        {#snippet children(controlId)}
          <select id={controlId} bind:value={strategy}>
            <option value="">{`Default (${globalStrategyLabel})`}</option>
            <option value="least_agents">Least agents</option>
            <option value="round_robin">Round-robin</option>
          </select>
        {/snippet}
      </Field>
    </div>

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

    <Field label="Session Name (optional)">
      {#snippet children(controlId)}
        <input
          id={controlId}
          type="text"
          placeholder="auto-generated if blank"
          bind:value={name}
          oninput={markEditing}
        />
      {/snippet}
    </Field>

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

    <Field label="Directory / Repo">
      {#snippet children(controlId)}
        <input
          id={controlId}
          type="text"
          list="spawn-repo-list"
          placeholder="subpath (e.g. fleet), ~/path, or blank=~/workspace/<session>"
          bind:value={repoPath}
          oninput={markEditing}
        />
        <div>
          <datalist id="spawn-repo-list">
            {#each suggestions as s (s.value)}
              <option value={s.value} label={s.label || s.detail || undefined}></option>
            {/each}
          </datalist>
          {#if suggestions.length || wsHints.length}
            <details class="mt-1 text-xs text-text-muted">
              <summary class="cursor-pointer py-1 font-medium">Browse repositories and workspaces</summary>
              <div class="flex flex-wrap gap-1.5 items-center mt-1">
                {#each suggestions.slice(0, 12) as s (s.value)}
                  <button
                    type="button"
                    class={`px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
                      repoPath.trim() === s.value
                        ? "bg-accent border-accent text-accent-fg shadow-btn"
                        : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
                    }`}
                    title={s.detail}
                    onclick={() => selectRepoSuggestion(s.value)}
                  >
                    {s.label}
                  </button>
                {/each}
              </div>
              {#if wsHints.length > 0}
                <div class="text-xs text-text-soft break-words font-mono mt-1">{`Workspaces: ${wsHints.join(" · ")}`}</div>
              {/if}
            </details>
          {/if}
        </div>
      {/snippet}
    </Field>

    <Field label="Initial Prompt (optional)">
      {#snippet children(controlId)}
        <textarea
          id={controlId}
          rows={4}
          placeholder="Optional prompt (leave blank for an interactive session)"
          bind:value={prompt}
          oninput={markEditing}
          onkeydown={handleFormTextareaKeydown}
        ></textarea>
      {/snippet}
    </Field>

    {#if errorVal}
      <CapErrorBanner error={errorVal} />
    {/if}

    <div class="flex flex-wrap items-center justify-end gap-1.5">
      <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
      <button type="submit" class="btn btn-primary" disabled={spawning}>
        {#if spawning}
          <span aria-hidden="true" class="size-4 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"></span>
          Spawning…
        {:else}
          Spawn Session
        {/if}
      </button>
    </div>
  </fieldset>
</form>
