<script lang="ts">
  import {
    type ExtendedOverviewData,
    formatNebulaRestartSummary,
    formatWatchdogSummary,
    type NebulaStatus,
  } from "../../lib/adminViews";
  import { api, formatBytes, formatDuration, shortDate } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    CARD_CLS,
    KV_DD_CLS,
    KV_DT_CLS,
    KV_GRID_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Section from "../Section.svelte";

  interface Props {
    ov: ExtendedOverviewData;
    nebStatus: NebulaStatus | null;
    onNebStatusChange: (next: NebulaStatus | null) => void;
  }

  let { ov, nebStatus, onNebStatusChange }: Props = $props();

  let restartingNebula = $state(false);
  let restartTimer: ReturnType<typeof setTimeout> | null = null;

  $effect(() => {
    return () => {
      if (restartTimer) {
        clearTimeout(restartTimer);
        restartTimer = null;
      }
    };
  });

  async function refreshNebula() {
    try {
      onNebStatusChange(await api<NebulaStatus>("GET", "/v1/nebula/status"));
    } catch {
      onNebStatusChange(null);
    }
  }

  async function handleRestartNebula() {
    const ok = await appStore.confirmDialog(
      "Restart Nebula",
      "Restart the lighthouse Nebula daemon now? This flushes stale relay mappings; relayed peers will re-handshake for ~1–2 seconds.",
      "Restart Nebula",
      true
    );

    if (!ok) {
      return;
    }

    restartingNebula = true;

    try {
      await api("POST", "/v1/nebula/restart", { reason: "manual (web ui)" });
      appStore.toast("Nebula restart queued on lighthouse", "ok");
      await refreshNebula();

      if (restartTimer) {
        clearTimeout(restartTimer);
      }

      restartTimer = setTimeout(() => {
        restartTimer = null;
        void refreshNebula();
      }, 2000);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      restartingNebula = false;
    }
  }

  const s = $derived(ov.server || {});
  const ca = $derived(ov.ca || {});
  const cfg = $derived(ov.settings || {});
  const manifest = $derived(ov.manifest);

  const binaries = $derived(
    manifest?.binaries
      ? Object.entries(manifest.binaries).sort(([a], [b]) => a.localeCompare(b))
      : []
  );
</script>

<Section title="Infrastructure & Binaries">
  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(360px,100%),1fr))] gap-3.5 [&>*]:min-w-0">
    <article class={CARD_CLS}>
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">Lighthouse &amp; PKI</h3>
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge text={`CA ${ca.ca_id || "-"}`} variant="info" />
          <button
            type="button"
            class="btn btn-sm btn-danger"
            disabled={Boolean(nebStatus?.pending) || restartingNebula}
            onclick={() => void handleRestartNebula()}
          >
            {nebStatus?.pending ? "Restart Queued…" : "Restart Nebula"}
          </button>
        </div>
      </div>
      <dl class={KV_GRID_CLS}>
        <dt class={KV_DT_CLS}>Public Host</dt>
        <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
          {cfg.lighthouse_host || "-"}:{cfg.lighthouse_port || "443"}/udp
        </dd>
        <dt class={KV_DT_CLS}>LAN IP</dt>
        <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>{cfg.lighthouse_lan_ip || "-"}</dd>
        <dt class={KV_DT_CLS}>Mesh Entry</dt>
        <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
          {s.lighthouse_ip ?? ""}:{s.api_port ?? ""} ({s.mesh_cidr ?? ""})
        </dd>
        <dt class={KV_DT_CLS}>CA Fingerprint</dt>
        <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>{ca.fingerprint || "-"}</dd>
        <dt class={KV_DT_CLS}>CA Expires</dt>
        <dd class={KV_DD_CLS}>{shortDate(ca.not_after)}</dd>
        <dt class={KV_DT_CLS}>Server Version</dt>
        <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
          {s.version ?? ""} ({s.commit ?? ""}) · {s.os ?? ""}/{s.arch ?? ""}
        </dd>
        <dt class={KV_DT_CLS}>Built / Uptime</dt>
        <dd class={KV_DD_CLS}>
          {s.built_at || "dev"} · up {formatDuration(s.uptime_seconds)}
        </dd>
        <dt class={KV_DT_CLS}>Relay Watchdog</dt>
        <dd class={KV_DD_CLS}>{formatWatchdogSummary(nebStatus)}</dd>
        <dt class={KV_DT_CLS}>Last Nebula Restart</dt>
        <dd class={KV_DD_CLS}>{formatNebulaRestartSummary(nebStatus)}</dd>
      </dl>
    </article>

    <article class={CARD_CLS}>
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">Published Binaries</h3>
        {#if manifest}
          <Badge
            text={String(manifest.commit || "").slice(0, 7) || manifest.version || ""}
            variant="ok"
          />
        {:else}
          <Badge text="none" variant="neutral" />
        {/if}
      </div>
      {#if !manifest || binaries.length === 0}
        <div class="text-text-soft text-[12px]">
          No compiled binary manifest published in ~/.fleet/bin/.
        </div>
      {:else}
        <div class="text-[12px] text-text-soft mb-2">
          Version {manifest.version ?? ""} · Built {manifest.built_at || "-"}
        </div>
        <div class={TABLE_WRAP_CLS}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr>
                <th class={TABLE_TH_CLS}>Platform</th>
                <th class={TABLE_TH_CLS}>File</th>
                <th class={TABLE_TH_CLS}>Size</th>
                <th class={TABLE_TH_CLS}>SHA-256</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each binaries as [platform, entry] (platform)}
                <tr class={TABLE_TR_CLS}>
                  <td
                    data-label="Platform"
                    class="font-mono text-[12px] px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:text-[12.5px] max-md:break-words"
                  >
                    {platform}
                  </td>
                  <td data-label="File" class={`${TABLE_TD_CLS} font-mono text-[12px]`}>{entry.file}</td>
                  <td data-label="Size" class={TABLE_TD_CLS}>{formatBytes(entry.size)}</td>
                  <td
                    data-label="SHA-256"
                    class="px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:px-0 max-md:pt-2 max-md:pb-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-left max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5 max-md:before:mb-0.5"
                  >
                    <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
                      <span class="font-mono text-[12px]">{entry.sha256.slice(0, 12)}…</span>
                      <CopyButton text={entry.sha256} />
                    </div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </article>
  </div>
</Section>
