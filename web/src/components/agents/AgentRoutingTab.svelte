<script lang="ts">
  import { isNodeOnline, isUnsafeObjectKey } from "../../lib/agents";
  import { api } from "../../lib/api";
  import { isJsonArray, isString } from "../../lib/decode";
  import { reconcileKeyedArray } from "../../lib/reconcile";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentRoutingConfig, DeviceRecord, PathsCatalog, ProviderNode } from "../../lib/types";
  import {
    ALERT_DANGER_CLS,
    CARD_GRID_CLS,
    EMPTY_BOX_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import Section from "../Section.svelte";

  interface RoutingRowState {
    name: string;
    inDefault: boolean;
    workspaceDir: string;
  }

  interface Props {
    pathsCatalog: PathsCatalog;
    signal?: AbortSignal;
    onSaved: () => Promise<void>;
  }

  let { pathsCatalog, signal, onSaved }: Props = $props();

  let routingLoadedOnce = $state(false);
  let lastServerConfigSig = "";
  let routingLoading = $state(false);
  let routingError = $state("");
  let routingRows = $state<RoutingRowState[]>([]);
  let routingNodes = $state<ProviderNode[]>([]);
  let defaultStrategy = $state("least_agents");
  let defaultPolicy = $state("auto");
  let savingRouting = $state(false);

  const defaultPoolCount = $derived(routingRows.filter((r) => r.inDefault).length);

  function buildRoutingRowsFromResponse(cfg: AgentRoutingConfig, devicesList: DeviceRecord[]) {
    const knownDevices = devicesList.flatMap((d) =>
      !d.revoked_at && d.kind !== "mobile" ? [d.name] : []
    );

    const deviceCfg = cfg.devices || {};
    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];

    const allDevs = Array.from(
      new Set([...knownDevices, ...Object.keys(deviceCfg), ...defaultDevices])
    ).sort();

    return allDevs.map((name) => ({
      name,
      inDefault: defaultDevices.includes(name),
      workspaceDir: deviceCfg[name]?.workspace_dir || "",
    }));
  }

  function applyRoutingResponse(
    provRes: { config?: AgentRoutingConfig; nodes?: ProviderNode[] },
    devicesRes: { devices?: DeviceRecord[] },
    forceFormSync = false
  ) {
    const cfg = provRes.config || {};
    routingNodes = reconcileKeyedArray(routingNodes, provRes.nodes || [], (n) => n.device);
    const nextRows = buildRoutingRowsFromResponse(cfg, devicesRes.devices || []);
    const nextStrategy = cfg.default_strategy || "least_agents";
    const nextPolicy = cfg.default_policy || "auto";
    const sig = JSON.stringify({ nextRows, nextStrategy, nextPolicy });

    if (forceFormSync || !routingLoadedOnce || sig !== lastServerConfigSig) {
      routingRows = reconcileKeyedArray(routingRows, nextRows, (r) => r.name);
      defaultStrategy = nextStrategy;
      defaultPolicy = nextPolicy;
      lastServerConfigSig = sig;
    }
  }

  async function loadRouting(reqSignal?: AbortSignal, forceFormSync = false) {
    if (!appStore.isAdmin) {
      return;
    }

    routingLoading = !routingLoadedOnce;

    routingError = "";

    try {
      const [provRes, devicesRes] = await Promise.all([
        api<{ config?: AgentRoutingConfig; nodes?: ProviderNode[] }>(
          "GET",
          "/v1/providers",
          undefined,
          { signal: reqSignal }
        ),
        api<{ devices?: DeviceRecord[] }>("GET", "/v1/devices", undefined, { signal: reqSignal }),
      ]);

      if (reqSignal?.aborted) {
        return;
      }

      applyRoutingResponse(provRes, devicesRes, forceFormSync);
      routingError = "";
      routingLoadedOnce = true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || reqSignal?.aborted) {
        return;
      }

      routingError = err instanceof Error ? err.message : "Failed to load routing configuration";
    } finally {
      if (!reqSignal?.aborted) {
        routingLoading = false;
      }
    }
  }

  $effect(() => {
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;
    const ac = new AbortController();
    const externalSig = signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    void loadRouting(ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  function workspaceSuggestionsForDevice(device: string) {
    const rawList = pathsCatalog?.workspaces[device];

    if (!isJsonArray(rawList)) {
      return [] satisfies string[];
    }

    return rawList.filter((item): item is string => isString(item));
  }

  async function saveRoutingConfig(ev: SubmitEvent) {
    ev.preventDefault();
    savingRouting = true;

    try {
      const devicesPayload: Record<string, { workspace_dir: string }> = Object.create(null);
      const defaultList: string[] = [];

      for (const row of routingRows) {
        if (isUnsafeObjectKey(row.name)) {
          continue;
        }

        const ws = row.workspaceDir.trim();

        if (ws) {
          devicesPayload[row.name] = { workspace_dir: ws };
        }

        if (row.inDefault) {
          defaultList.push(row.name);
        }
      }

      await api("POST", "/v1/agents/config", {
        devices: devicesPayload,
        default_devices: defaultList,
        default_strategy: defaultStrategy,
        default_policy: defaultPolicy,
      });
      appStore.toast("Saved machine workspaces & defaults", "ok");
      await loadRouting(signal, true);
      await onSaved();
    } catch (err) {
      appStore.toast(
        err instanceof Error ? err.message : "Failed to save routing configuration",
        "error"
      );
    } finally {
      savingRouting = false;
    }
  }

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";
</script>

{#if !appStore.isAdmin}
  <div class={EMPTY_BOX_CLS}>Admin privileges required to configure agent routing.</div>
{:else if routingLoading && routingRows.length === 0}
  <div class={EMPTY_BOX_CLS}>Loading routing configuration…</div>
{:else if routingError && !routingLoadedOnce}
  <div class={ALERT_DANGER_CLS} role="alert">{routingError}</div>
{:else}
  {#if routingError}
    <div class={`${ALERT_DANGER_CLS} mb-3`} role="alert">{routingError}</div>
  {/if}
  <Section
    title="Machine Workspaces & Default Pool"
    subtitle="Global spawn routing defaults shared by UI, CLI, MCP, Assistant, and plugins"
  >
    <form class={CARD_GRID_CLS} onsubmit={saveRoutingConfig}>
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">Active Mac &amp; Desktop Pool</h3>
        <Badge text={`${defaultPoolCount} in default pool`} variant="info" />
      </div>

      {#if routingRows.length === 0}
        <div class="text-text-soft text-xs">No active Mac/desktop devices registered yet.</div>
      {:else}
        <div class={TABLE_WRAP_CLS}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr>
                <th class={TABLE_TH_CLS}>Default Pool / Machine</th>
                <th class={TABLE_TH_CLS}>Node &amp; Load</th>
                <th class={TABLE_TH_CLS}>Default Workspace Dir</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each routingRows as row (row.name)}
                {@const online = isNodeOnline(routingNodes, row.name)}
                {@const node = routingNodes.find((n) => n.device === row.name)}
                {@const liveN = node ? node.live_sessions || 0 : 0}
                {@const wsListId = `agent-ws-list-${row.name}`}
                <tr class={TABLE_TR_CLS}>
                  <td data-label="Default Pool / Machine" class={tdPrimaryCls}>
                    <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                      <input
                        type="checkbox"
                        class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
                        bind:checked={row.inDefault}
                      />
                      <span class="font-mono text-xs">{row.name}</span>
                    </label>
                  </td>
                  <td data-label="Node & Load" class={TABLE_TD_CLS}>
                    <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                      <Badge
                        text={online ? "node online" : "node offline"}
                        variant={online ? "ok" : "neutral"}
                      />
                      <Badge
                        text={`${liveN} session${liveN === 1 ? "" : "s"}`}
                        variant={liveN > 0 ? "info" : "neutral"}
                      />
                    </div>
                  </td>
                  <td data-label="Workspace Dir" class={TABLE_TD_CLS}>
                    <input
                      type="text"
                      list={wsListId}
                      placeholder="~/workspace (required before repo spawns)"
                      bind:value={row.workspaceDir}
                    />
                    <datalist id={wsListId}>
                      {#each workspaceSuggestionsForDevice(row.name) as w (w)}
                        <option value={w}></option>
                      {/each}
                    </datalist>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}

      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
        <Field label="Default Routing Strategy">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={defaultStrategy}>
              <option value="least_agents">Least agents</option>
              <option value="round_robin">Round-robin</option>
            </select>
          {/snippet}
        </Field>

        <Field label="Default Permission Policy">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={defaultPolicy}>
              <option value="auto">Auto (bypass for tmux, default otherwise)</option>
              <option value="bypass">Bypass</option>
              <option value="safe">Safe (manual / plan)</option>
            </select>
          {/snippet}
        </Field>
      </div>

      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="submit" class="btn btn-primary" disabled={savingRouting}>
          Save Machines &amp; Defaults
        </button>
      </div>
    </form>
  </Section>
{/if}
