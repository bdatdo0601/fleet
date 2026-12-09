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
  <div class="empty-state">Admin privileges required to manage devices.</div>
{:else if loadError}
  <div class="alert-banner alert-danger">{loadError}</div>
{:else if loading && allDevices.length === 0}
  <div class="loading-box">Loading devices…</div>
{:else}
  <header class="page-header">
    <div>
      <h1 class="page-title">Devices &amp; PKI</h1>
      <p class="page-subtitle">{allDevices.length} registered · CA id {caId}</p>
    </div>
    <div class="actions-row">
      <button type="button" class="btn btn-primary" onclick={openApproveMac}>+ Approve Mac</button>
      <button type="button" class="btn" onclick={openApproveMobile}>+ Approve Mobile</button>
    </div>
  </header>

  <Section title="Registered Devices" className="ui-section">
    <div class="toolbar">
      <div class="chips-row">
        {#each ["all", "active", "revoked"] as const as st (st)}
          <button
            type="button"
            class={`chip${statusFilter === st ? " active" : ""}`}
            data-status={st}
            onclick={() => (statusFilter = st)}
          >
            {st === "all" ? "All" : st === "active" ? "Active" : "Revoked"}
          </button>
        {/each}
      </div>
      <div class="toolbar-spacer"></div>
      <input
        type="search"
        class="grow"
        aria-label="Filter devices"
        placeholder="Filter name, IP, kind, group…"
        bind:value={query}
      />
    </div>

    {#if filteredDevices.length === 0}
      <div class="empty-state">No devices match the current filter.</div>
    {:else}
      <div class="table-wrap">
        <table class="responsive-table">
          <thead>
            <tr>
              <th>Device</th>
              <th>Network</th>
              <th>Access</th>
              <th>Health</th>
              <th>Client</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each filteredDevices as d (d.name)}
              {@const revoked = Boolean(d.revoked_at)}
              {@const remDays = daysUntil(d.not_after)}
              {@const canMutate = d.kind !== "lighthouse" && !revoked}
              {@const hasActions = d.kind !== "mobile" || canMutate}
              <tr>
                <td data-label="Device" class="cell-primary">
                  <div class="actions-row">
                    <strong>{d.name}</strong>
                    {#if revoked}
                      <Badge text="revoked" variant="danger" />
                    {/if}
                  </div>
                  <div class="small muted">{d.kind}</div>
                </td>

                <td data-label="Network">
                  <div class="actions-row">
                    <CopyButton text={d.ip} label={d.ip} />
                    {#if d.kind !== "mobile"}
                      <CopyButton text={`ssh ${d.ip}`} label="ssh" />
                    {/if}
                  </div>
                </td>

                <td data-label="Access">
                  <div class="actions-row">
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

                <td data-label="Health">
                  <div>{relTime(d.last_seen)}</div>
                  <div class="small muted">
                    exp <span class="mono">{shortDate(d.not_after)}</span>
                    {#if !revoked && remDays !== null && remDays <= 30}
                      {" "}
                      <Badge
                        text={remDays <= 0 ? "expired" : `${remDays}d`}
                        variant={remDays <= 0 ? "danger" : "warn"}
                      />
                    {/if}
                  </div>
                </td>

                <td data-label="Client">
                  <span class="mono">{d.client_version || "-"}</span>
                  {#if !revoked && d.kind !== "mobile" && expectedVer && d.client_version !== expectedVer}
                    {" "}
                    <Badge text="outdated" variant="warn" />
                  {/if}
                </td>

                <td
                  data-label="Actions"
                  class={hasActions ? "cell-actions" : "cell-actions cell-empty"}
                >
                  <div class="actions-row">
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

  <Section title="PKI Blocklist" className="ui-section">
    <details class="details-box m-0">
      <summary>Revoked Certificates ({revocations.length})</summary>
      {#if revocations.length === 0}
        <p class="muted small mt-2 m-0">No revoked or replaced certificates recorded.</p>
      {:else}
        <div class="table-wrap mt-2">
          <table class="responsive-table">
            <thead>
              <tr>
                <th>Device</th>
                <th>Fingerprint</th>
                <th>Reason</th>
                <th>Revoked</th>
              </tr>
            </thead>
            <tbody>
              {#each revocations as r (r.fingerprint + r.name)}
                <tr>
                  <td data-label="Device" class="cell-primary">{r.name}</td>
                  <td data-label="Fingerprint" class="mono">{r.fingerprint}</td>
                  <td data-label="Reason">{r.reason}</td>
                  <td data-label="Revoked">{relTime(r.revoked_at)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </details>
  </Section>
{/if}
