<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import AccessGuideSection from "../components/devices/AccessGuideSection.svelte";
  import ApproveMacModal from "../components/devices/ApproveMacModal.svelte";
  import ApproveMobileModal from "../components/devices/ApproveMobileModal.svelte";
  import DeviceConfigModal from "../components/devices/DeviceConfigModal.svelte";
  import RexUnlockModal from "../components/devices/RexUnlockModal.svelte";
  import SetGroupModal from "../components/devices/SetGroupModal.svelte";
  import SetTagsModal from "../components/devices/SetTagsModal.svelte";
  import VncViewerModal from "../components/devices/VncViewerModal.svelte";
  import Section from "../components/Section.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import {
    expectedClientVersion,
    filterDevices,
    type RevocationRecord,
  } from "../lib/adminViews";
  import { api, createAbortScope, daysUntil, relTime, shortDate } from "../lib/api";
  import type { JsonObject } from "../lib/decode";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { DeviceRecord, NavContext, RexLeaseRecord } from "../lib/types";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../lib/uiClasses";
  import { parseVncEndpoints, type VncEndpointInfo } from "../lib/vncClient";

  interface Props {
    ctx?: Partial<NavContext>;
    embedded?: boolean;
  }

  let { ctx, embedded = false }: Props = $props();

  let statusFilter = $state<"all" | "active" | "revoked">("all");
  let query = $state("");
  let allDevices = $state<DeviceRecord[]>([]);
  let revocations = $state<RevocationRecord[]>([]);
  let rexLeases = $state<RexLeaseRecord[]>([]);
  let vncLeases = $state<RexLeaseRecord[]>([]);
  let vncEndpoints = $state(new Map<string, VncEndpointInfo>());
  let onlineVncAgents = $state<string[]>([]);
  let caId = $state("");
  let loadedOnce = $state(false);
  let loading = $state(true);
  let loadError = $state("");

  const ov = $derived(appStore.overview);
  const expectedVer = $derived(expectedClientVersion(ov));
  const filteredDevices = $derived(filterDevices(allDevices, statusFilter, query));

  const rexLeaseByTarget = $derived.by(() => {
    const map = new Map<string, RexLeaseRecord>();

    for (const lease of rexLeases) {
      if (!(lease.revoked_at || map.has(lease.target_device))) {
        map.set(lease.target_device, lease);
      }
    }

    return map;
  });

  const vncLeaseByTarget = $derived.by(() => {
    const map = new Map<string, RexLeaseRecord>();

    for (const lease of vncLeases) {
      if (!(lease.revoked_at || map.has(lease.target_device))) {
        map.set(lease.target_device, lease);
      }
    }

    return map;
  });

  const onlineVncSet = $derived(new Set(onlineVncAgents.map((n) => n.toLowerCase())));
  const anyUnlocked = $derived(rexLeases.length > 0 || vncLeases.length > 0);

  const statusChips: readonly { id: "all" | "active" | "revoked"; label: string }[] = [
    { id: "all", label: "All" },
    { id: "active", label: "Active" },
    { id: "revoked", label: "Revoked" },
  ];

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  async function loadRexLeases(signal: AbortSignal) {
    try {
      const data = await api<{ leases?: RexLeaseRecord[] }>("GET", "/v1/rex/leases", undefined, {
        signal,
      });

      return data.leases || [];
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        throw err;
      }

      return [];
    }
  }

  async function loadVncState(signal: AbortSignal) {
    try {
      const data = await api<{ leases?: RexLeaseRecord[]; online_agents?: string[]; vnc_endpoints?: JsonObject }>("GET", "/v1/vnc/leases", undefined, { signal });

      return { leases: data.leases || [], online: data.online_agents || [], endpoints: parseVncEndpoints(data.vnc_endpoints) };
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) { throw err; }

      return { leases: [], online: [], endpoints: new Map<string, VncEndpointInfo>() };
    }
  }

  async function loadDevicesData(signal: AbortSignal) {
    loading = !loadedOnce;

    loadError = "";

    try {
      const [devData, revData, leaseList, vncState] = await Promise.all([
        api<{ devices?: DeviceRecord[]; ca_id?: string }>("GET", "/v1/devices", undefined, {
          signal,
        }),
        api<{ revocations?: RevocationRecord[] }>("GET", "/v1/revocations", undefined, {
          signal,
        }),
        loadRexLeases(signal),
        loadVncState(signal),
      ]);

      if (signal.aborted) {
        return;
      }

      allDevices = reconcileKeyedArray(allDevices, devData.devices || [], (d) => d.name);
      caId = devData.ca_id || "";
      revocations = reconcileKeyedArray(
        revocations,
        revData.revocations || [],
        (r) => `${r.fingerprint}:${r.name}`,
      );
      rexLeases = reconcileKeyedArray(rexLeases, leaseList, (l) => l.id);
      vncLeases = reconcileKeyedArray(vncLeases, vncState.leases, (l) => l.id);
      vncEndpoints = vncState.endpoints;
      onlineVncAgents = vncState.online;
      loadedOnce = true;
      loadError = "";
      loading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      loadError = err instanceof Error ? err.message : String(err);
      loading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    if (!admin) {
      loading = false;

      return;
    }

    const scope = createAbortScope(ctx?.signal);

    if (!scope.signal.aborted) {
      void loadDevicesData(scope.signal);
    }

    return scope.dispose;
  });

  function openApproveMac() {
    appStore.openModal("Approve Mac Device", ApproveMacModal, { onDone: doRefresh });
  }

  function openApproveMobile() {
    appStore.openModal("Approve Mobile Device", ApproveMobileModal, { onDone: doRefresh });
  }

  function openSetGroup(dev: DeviceRecord) {
    appStore.openModal(`Group / Renew: ${dev.name}`, SetGroupModal, {
      dev,
      initialMode: "group",
      onDone: doRefresh,
    });
  }

  function openRenewCert(dev: DeviceRecord) {
    appStore.openModal(`Renew Cert: ${dev.name}`, SetGroupModal, {
      dev,
      initialMode: "renew",
      onDone: doRefresh,
    });
  }

  function openRexUnlock(dev: DeviceRecord, activeLease: RexLeaseRecord | null) {
    appStore.openModal(`Rex Access: ${dev.name}`, RexUnlockModal, {
      dev,
      activeLease,
      onDone: doRefresh,
    });
  }

  function openVncViewer(dev: DeviceRecord, initialLease: RexLeaseRecord | null) {
    const ep = initialLease ? (vncEndpoints.get(initialLease.id) ?? null) : null;
    appStore.openModal(`VNC: ${dev.name}`, VncViewerModal, { dev, initialLease, initialVncEndpoint: ep, vncOnline: onlineVncSet.has(dev.name.toLowerCase()), onChanged: doRefresh }, { fullscreen: true, disableEscapeClose: true });
  }

  let lockingAllRex = $state(false);

  async function handleLockVnc(dev: DeviceRecord, lease: RexLeaseRecord) {
    try {
      await api("DELETE", `/v1/vnc/leases/${encodeURIComponent(lease.id)}`);
      appStore.toast(`Locked VNC on ${dev.name}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function handleLockRex(dev: DeviceRecord, lease: RexLeaseRecord) {
    try {
      await api("DELETE", `/v1/rex/leases/${encodeURIComponent(lease.id)}`);
      appStore.toast(`Locked Rex on ${dev.name}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function handleLockAllRex() {
    if (lockingAllRex) {
      return;
    }

    lockingAllRex = true;

    try {
      await api("POST", "/v1/rex/leases/revoke-all");
      appStore.toast("Locked all active Rex and VNC leases", "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      lockingAllRex = false;
    }
  }

  function openSetTags(dev: DeviceRecord) {
    appStore.openModal(`Node Tags: ${dev.name}`, SetTagsModal, { dev, onDone: doRefresh });
  }

  async function openDeviceConfig(name: string) {
    try {
      const res = await api<{ config?: string }>(
        "GET",
        `/v1/devices/${encodeURIComponent(name)}/config`,
      );

      appStore.openModal(`Nebula Config: ${name}`, DeviceConfigModal, {
        config: res.config || "",
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function toggleProfile(dev: DeviceRecord) {
    const curProf = dev.profile || "personal";
    const nextProf = curProf === "work" ? "personal" : "work";

    try {
      await api("POST", "/v1/set-profile", { name: dev.name, profile: nextProf });
      appStore.toast(`${dev.name} profile set to ${nextProf}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function handleRevoke(dev: DeviceRecord) {
    const ok = await appStore.confirmDialog(
      `Revoke ${dev.name}?`,
      `Revoke ${dev.name} (${dev.ip})? It will lose mesh access everywhere within ~5 minutes. Also remove its SSH key from authorized_keys on machines it could reach.`,
      "Revoke Device",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/revoke", { name: dev.name });
      appStore.toast(`Revoked ${dev.name}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:text-[12.5px] max-md:break-words";
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to manage devices." />
{:else if loadError && !loadedOnce}
  <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
{:else if loading && allDevices.length === 0}
  <EmptyState description="Loading devices…" />
{:else}
  {#if loadError}
    <AlertBanner variant="danger" role="alert" className="mb-3">{loadError}</AlertBanner>
  {/if}
  {#if embedded}
    <div class="mb-4 flex flex-wrap items-center justify-between gap-2.5 max-md:items-start">
      <p class="m-0 text-[13px] text-text-soft">{allDevices.length} registered · CA id {caId}</p>
      <div class="flex flex-wrap items-center gap-1.5 max-md:w-full">
        {#if appStore.isAdmin && anyUnlocked}
          <button
            type="button"
            class="btn btn-sm btn-danger max-md:flex-auto"
            disabled={lockingAllRex}
            onclick={() => void handleLockAllRex()}
          >
            {lockingAllRex ? "Locking…" : "Lock All Rex"}
          </button>
        {/if}
        <button type="button" class="btn btn-sm btn-primary max-md:flex-auto" onclick={openApproveMac}>+ Approve Mac</button>
        <button type="button" class="btn btn-sm max-md:flex-auto" onclick={openApproveMobile}>+ Approve Mobile</button>
      </div>
    </div>
  {:else}
    <header class="flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 mb-4 max-md:items-start">
      <div>
        <h1 class="fn-heading m-0 text-[20px] font-bold" data-fn-args={allDevices.length > 0 ? String(allDevices.length) : undefined}>Devices &amp; PKI</h1>
        <p class="mt-0.5 mb-0 text-text-soft text-[13px]">{allDevices.length} registered · CA id {caId}</p>
      </div>
      <div class="flex flex-wrap items-center gap-1.5 max-md:w-full">
        {#if appStore.isAdmin && anyUnlocked}
          <button
            type="button"
            class="btn btn-danger max-md:flex-auto"
            disabled={lockingAllRex}
            onclick={() => void handleLockAllRex()}
          >
            {lockingAllRex ? "Locking…" : "Lock All Rex"}
          </button>
        {/if}
        <button type="button" class="btn btn-primary max-md:flex-auto" onclick={openApproveMac}>+ Approve Mac</button>
        <button type="button" class="btn max-md:flex-auto" onclick={openApproveMobile}>+ Approve Mobile</button>
      </div>
    </header>
  {/if}

  <Section title="Registered Devices">
    <div class="flex flex-wrap items-center gap-2 mb-3">
      <FilterChips
        items={statusChips}
        active={statusFilter}
        ariaLabel="Filter devices by status"
        onSelect={(st) => {
          statusFilter = st;
        }}
      />
      <div class="flex-auto"></div>
      <input
        type="search"
        class="flex-[1_1_200px] max-md:flex-[1_1_100%]"
        aria-label="Filter devices"
        placeholder="Filter name, IP, kind, group…"
        bind:value={query}
      />
    </div>

    {#if filteredDevices.length === 0}
      <EmptyState description="No devices match the current filter." />
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Device</th>
              <th class={TABLE_TH_CLS}>Network</th>
              <th class={TABLE_TH_CLS}>Access</th>
              <th class={TABLE_TH_CLS}>Health</th>
              <th class={TABLE_TH_CLS}>Client</th>
              <th class={TABLE_TH_CLS}>Actions</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each filteredDevices as d (d.name)}
              {@const revoked = Boolean(d.revoked_at)}
              {@const remDays = daysUntil(d.not_after)}
              {@const canMutate = d.kind !== "lighthouse" && !revoked}
              {@const supportsRex = !revoked && (d.kind === "mac" || d.kind === "lighthouse")}
              {@const activeLease = supportsRex ? (rexLeaseByTarget.get(d.name) ?? null) : null}
              {@const activeVncLease = supportsRex ? (vncLeaseByTarget.get(d.name) ?? null) : null}
              {@const hasActions = d.kind !== "mobile" || canMutate}
              <tr class={TABLE_TR_CLS}>
                <td data-label="Device" class={tdPrimaryCls}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <strong>{d.name}</strong>
                    {#if revoked}
                      <Badge text="revoked" variant="danger" />
                    {/if}
                  </div>
                  <div class="text-[12px] text-text-soft">{d.kind}</div>
                </td>

                <td data-label="Network" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <CopyButton text={d.ip || ""} label={d.ip || "-"} />
                    {#if d.kind !== "mobile" && d.ip}
                      <CopyButton text={`ssh ${d.ip}`} label="ssh" />
                    {/if}
                  </div>
                </td>

                <td data-label="Access" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge
                      text={d.group || "-"}
                      variant={d.group === "admin" || d.group === "lighthouse" || d.group === "workstation" || d.group === "mobile-admin" ? "info" : "neutral"}
                    />
                    <Badge
                      text={d.profile || "personal"}
                      variant={d.profile === "work" ? "warn" : "ok"}
                    />
                    {#if activeLease}
                      <Badge text="rex unlocked" variant="ok" title={`Score ${activeLease.trust_score} · expires ${activeLease.expires_at}`} />
                    {/if}
                    {#if activeVncLease}
                      <Badge text="vnc unlocked" variant="ok" title={`Score ${activeVncLease.trust_score} · expires ${activeVncLease.expires_at}`} />
                    {/if}
                    {#each d.tags || [] as tag (tag)}
                      <Badge text={`#${tag}`} variant="neutral" />
                    {/each}
                  </div>
                </td>

                <td data-label="Health" class={TABLE_TD_CLS}>
                  <div>{relTime(d.last_seen)}</div>
                  <div class="text-[12px] text-text-soft">
                    exp <span class="font-mono text-[12px]">{shortDate(d.not_after)}</span>
                    {#if !revoked && remDays !== null && remDays <= 30}
                      {" "}
                      <Badge
                        text={remDays <= 0 ? "expired" : `${remDays}d`}
                        variant={remDays <= 0 ? "danger" : "warn"}
                      />
                    {/if}
                  </div>
                </td>

                <td data-label="Client" class={TABLE_TD_CLS}>
                  <span class="font-mono text-[12px]">{d.client_version || "-"}</span>
                  {#if !revoked && d.kind !== "mobile" && expectedVer && d.client_version !== expectedVer}
                    {" "}
                    <Badge text="outdated" variant="warn" />
                  {/if}
                  {#if d.nebula_version}
                    <div class="font-mono text-[11px] text-text-soft">nebula {d.nebula_version}</div>
                  {/if}
                </td>

                <td
                  data-label="Actions"
                  class={`px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:px-0 max-md:pt-2 max-md:pb-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-left max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5 max-md:before:mb-0.5${
                    hasActions ? "" : " max-md:hidden"
                  }`}
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
                    {#if d.kind !== "mobile"}
                      <button
                        type="button"
                        class="btn btn-sm"
                        onclick={() => void openDeviceConfig(d.name)}
                      >
                        Config
                      </button>
                      {#if !revoked}
                        <button type="button" class="btn btn-sm" onclick={() => openSetTags(d)}>
                          Tags
                        </button>
                      {/if}
                    {/if}
                    {#if supportsRex}
                      {#if activeLease}
                        <button type="button" class="btn btn-sm btn-danger" onclick={() => void handleLockRex(d, activeLease)}>Lock Rex</button>
                      {:else}
                        <button type="button" class="btn btn-sm" onclick={() => openRexUnlock(d, null)}>Unlock Rex</button>
                      {/if}
                      <button type="button" class="btn btn-sm" onclick={() => openVncViewer(d, activeVncLease)}>VNC</button>
                      {#if activeVncLease}
                        <button type="button" class="btn btn-sm btn-danger" onclick={() => void handleLockVnc(d, activeVncLease)}>Lock VNC</button>
                      {/if}
                    {/if}
                    {#if canMutate}
                      <button
                        type="button"
                        class="btn btn-sm"
                        onclick={() => void toggleProfile(d)}
                      >
                        {(d.profile || "personal") === "work" ? "Set Personal" : "Set Work"}
                      </button>
                      <button type="button" class="btn btn-sm" onclick={() => openRenewCert(d)}>
                        Renew Cert
                      </button>
                      <button type="button" class="btn btn-sm" onclick={() => openSetGroup(d)}>
                        Set Group
                      </button>
                      <button
                        type="button"
                        class="btn btn-sm btn-danger"
                        onclick={() => void handleRevoke(d)}
                      >
                        Revoke
                      </button>
                    {/if}
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Section>

  <AccessGuideSection devices={allDevices} {onlineVncAgents} />

  <Section title="PKI Blocklist">
    <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3">
      <summary class="cursor-pointer font-semibold text-[13px] text-text">Revoked Certificates ({revocations.length})</summary>
      {#if revocations.length === 0}
        <p class="text-text-soft text-[12px] mt-2 m-0">No revoked or replaced certificates recorded.</p>
      {:else}
        <div class={`${TABLE_WRAP_CLS} mt-2`}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr>
                <th class={TABLE_TH_CLS}>Device</th>
                <th class={TABLE_TH_CLS}>Fingerprint</th>
                <th class={TABLE_TH_CLS}>Reason</th>
                <th class={TABLE_TH_CLS}>Revoked</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each revocations as r (r.fingerprint + r.name)}
                <tr class={TABLE_TR_CLS}>
                  <td data-label="Device" class={tdPrimaryCls}>{r.name}</td>
                  <td data-label="Fingerprint" class={`font-mono text-[12px] ${TABLE_TD_CLS}`}>{r.fingerprint}</td>
                  <td data-label="Reason" class={TABLE_TD_CLS}>{r.reason}</td>
                  <td data-label="Revoked" class={TABLE_TD_CLS}>{relTime(r.revoked_at)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </details>
  </Section>
{/if}
