<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import ApproveMacModal from "../components/devices/ApproveMacModal.svelte";
  import ApproveMobileModal from "../components/devices/ApproveMobileModal.svelte";
  import DeviceConfigModal from "../components/devices/DeviceConfigModal.svelte";
  import SetGroupModal from "../components/devices/SetGroupModal.svelte";
  import SetTagsModal from "../components/devices/SetTagsModal.svelte";
  import Section from "../components/Section.svelte";
  import {
    type DeviceRecord,
    type ExtendedOverviewData,
    expectedClientVersion,
    filterDevices,
    type RevocationRecord,
  } from "../lib/adminViews";
  import { api, daysUntil, relTime, shortDate } from "../lib/api";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
  }

  let { ctx }: Props = $props();

  let statusFilter = $state<"all" | "active" | "revoked">("all");
  let query = $state("");
  let allDevices = $state<DeviceRecord[]>([]);
  let revocations = $state<RevocationRecord[]>([]);
  let caId = $state("");
  let loading = $state(true);
  let loadError = $state("");

  // WARNING: /v1/overview returns ExtendedOverviewData fields when overview is present.
  const ov = $derived(appStore.overview as ExtendedOverviewData | null);
  const expectedVer = $derived(expectedClientVersion(ov));
  const filteredDevices = $derived(filterDevices(allDevices, statusFilter, query));

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const _epoch = appStore.routeEpoch;
    void _epoch;

    if (!admin) {
      loading = false;

      return;
    }

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    loading = true;
    loadError = "";
    void (async () => {
      try {
        const [devData, revData] = await Promise.all([
          api<{ devices?: DeviceRecord[]; ca_id?: string }>("GET", "/v1/devices", undefined, {
            signal: ac.signal,
          }),
          api<{ revocations?: RevocationRecord[] }>("GET", "/v1/revocations", undefined, {
            signal: ac.signal,
          }),
        ]);

        if (ac.signal.aborted) {
          return;
        }

        allDevices = devData.devices || [];
        caId = devData.ca_id || "";
        revocations = revData.revocations || [];
        loading = false;
      } catch (err) {
        if ((err instanceof Error && err.name === "AbortError") || ac.signal.aborted) {
          return;
        }

        loadError = err instanceof Error ? err.message : String(err);
        loading = false;
      }
    })();

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  function openApproveMac() {
    appStore.openModal("Approve Mac Device", ApproveMacModal, { onDone: doRefresh });
  }

  function openApproveMobile() {
    appStore.openModal("Approve Mobile Device", ApproveMobileModal, { onDone: doRefresh });
  }

  function openSetGroup(dev: DeviceRecord) {
    appStore.openModal(`Group / Renew: ${dev.name}`, SetGroupModal, { dev, onDone: doRefresh });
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
</script>

{#if !appStore.isAdmin}
  <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">Admin privileges required to manage devices.</div>
{:else if loadError}
  <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text">{loadError}</div>
{:else if loading && allDevices.length === 0}
  <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">Loading devices…</div>
{:else}
  <header class="flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 mb-4 max-md:items-start">
    <div>
      <h1 class="m-0 text-[20px] font-bold tracking-[-0.02em]">Devices &amp; PKI</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">{allDevices.length} registered · CA id {caId}</p>
    </div>
    <div class="flex flex-wrap items-center gap-1.5 max-md:w-full">
      <button type="button" class="btn btn-primary max-md:flex-auto" onclick={openApproveMac}>+ Approve Mac</button>
      <button type="button" class="btn max-md:flex-auto" onclick={openApproveMobile}>+ Approve Mobile</button>
    </div>
  </header>

  <Section title="Registered Devices">
    <div class="flex flex-wrap items-center gap-2 mb-3">
      <div class="flex flex-wrap gap-1.5 items-center">
        {#each ["all", "active", "revoked"] as const as st (st)}
          {@const active = statusFilter === st}
          <button
            type="button"
            class={`px-3 py-[5px] rounded-full border text-[12px] font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
              active
                ? "bg-accent border-accent text-accent-fg shadow-btn"
                : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
            }`}
            data-status={st}
            onclick={() => (statusFilter = st)}
          >
            {st === "all" ? "All" : st === "active" ? "Active" : "Revoked"}
          </button>
        {/each}
      </div>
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
      <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">No devices match the current filter.</div>
    {:else}
      <div class="w-full overflow-x-auto bg-surface border border-border-subtle rounded-[12px] shadow-card max-md:bg-transparent max-md:border-none max-md:shadow-none max-md:overflow-x-visible">
        <table class="w-full border-collapse text-left text-[13px] max-md:block">
          <thead class="max-md:hidden">
            <tr>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Device</th>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Network</th>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Access</th>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Health</th>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Client</th>
              <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Actions</th>
            </tr>
          </thead>
          <tbody class="max-md:flex max-md:flex-col max-md:gap-2.5 max-md:w-full">
            {#each filteredDevices as d (d.name)}
              {@const revoked = Boolean(d.revoked_at)}
              {@const remDays = daysUntil(d.not_after)}
              {@const canMutate = d.kind !== "lighthouse" && !revoked}
              {@const hasActions = d.kind !== "mobile" || canMutate}
              <tr class="max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5">
                <td
                  data-label="Device"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:text-[12.5px] max-md:break-words"
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <strong>{d.name}</strong>
                    {#if revoked}
                      <Badge text="revoked" variant="danger" />
                    {/if}
                  </div>
                  <div class="text-[12px] text-text-soft">{d.kind}</div>
                </td>

                <td
                  data-label="Network"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <CopyButton text={d.ip} label={d.ip} />
                    {#if d.kind !== "mobile"}
                      <CopyButton text={`ssh ${d.ip}`} label="ssh" />
                    {/if}
                  </div>
                </td>

                <td
                  data-label="Access"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                >
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge
                      text={d.group}
                      variant={d.group === "admin" || d.group === "lighthouse" ? "info" : "neutral"}
                    />
                    <Badge
                      text={d.profile || "personal"}
                      variant={d.profile === "work" ? "warn" : "ok"}
                    />
                    {#each d.tags || [] as tag (tag)}
                      <Badge text={`#${tag}`} variant="neutral" />
                    {/each}
                  </div>
                </td>

                <td
                  data-label="Health"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                >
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

                <td
                  data-label="Client"
                  class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                >
                  <span class="font-mono text-[12px]">{d.client_version || "-"}</span>
                  {#if !revoked && d.kind !== "mobile" && expectedVer && d.client_version !== expectedVer}
                    {" "}
                    <Badge text="outdated" variant="warn" />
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
                    {#if canMutate}
                      <button
                        type="button"
                        class="btn btn-sm"
                        onclick={() => void toggleProfile(d)}
                      >
                        {(d.profile || "personal") === "work" ? "Set Personal" : "Set Work"}
                      </button>
                      <button type="button" class="btn btn-sm" onclick={() => openSetGroup(d)}>
                        Group / Renew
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

  <Section title="PKI Blocklist">
    <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3">
      <summary class="cursor-pointer font-semibold text-[13px] text-text">Revoked Certificates ({revocations.length})</summary>
      {#if revocations.length === 0}
        <p class="text-text-soft text-[12px] mt-2 m-0">No revoked or replaced certificates recorded.</p>
      {:else}
        <div class="w-full overflow-x-auto bg-surface border border-border-subtle rounded-[12px] shadow-card max-md:bg-transparent max-md:border-none max-md:shadow-none max-md:overflow-x-visible mt-2">
          <table class="w-full border-collapse text-left text-[13px] max-md:block">
            <thead class="max-md:hidden">
              <tr>
                <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Device</th>
                <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Fingerprint</th>
                <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Reason</th>
                <th class="px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap">Revoked</th>
              </tr>
            </thead>
            <tbody class="max-md:flex max-md:flex-col max-md:gap-2.5 max-md:w-full">
              {#each revocations as r (r.fingerprint + r.name)}
                <tr class="max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5">
                  <td
                    data-label="Device"
                    class="px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:text-[12.5px] max-md:break-words"
                  >{r.name}</td>
                  <td
                    data-label="Fingerprint"
                    class="font-mono text-[12px] px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                  >{r.fingerprint}</td>
                  <td
                    data-label="Reason"
                    class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                  >{r.reason}</td>
                  <td
                    data-label="Revoked"
                    class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5"
                  >{relTime(r.revoked_at)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </details>
  </Section>
{/if}
