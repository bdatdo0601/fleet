<script lang="ts">
  import { tick } from "svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import Section from "../components/Section.svelte";
  import SystemAuthCard, { type AuthStatusData } from "../components/system/SystemAuthCard.svelte";
  import SystemDdnsCard, { type DDNSData } from "../components/system/SystemDdnsCard.svelte";
  import SystemNebulaSection from "../components/system/SystemNebulaSection.svelte";
  import SystemTlsCard, { type TLSData } from "../components/system/SystemTlsCard.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import {
    type ExtendedOverviewData,
    filterLogText,
    type LogTailResponse,
    type NebulaStatus,
  } from "../lib/adminViews";
  import { api, formatBytes, relTime } from "../lib/api";
  import { reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  let { ctx, subRoute }: Props = $props();

  const sysTabs: readonly { id: "status" | "logs"; label: string }[] = [
    { id: "status", label: "Status & Network" },
    { id: "logs", label: "Service Logs" },
  ];

  const LOG_SOURCES = ["serve", "edge", "ddns", "sync", "nebula"] as const;
  const logSourceItems = LOG_SOURCES.map((name) => ({ id: name, label: name }));

  const LOG_LINE_COUNTS = [100, 150, 300, 500] as const;

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state<"status" | "logs">("status");

  $effect(() => {
    if (activeSubRoute === "logs") {
      tab = "logs";
    } else if (activeSubRoute === "status" || activeSubRoute === "") {
      tab = "status";
    }
  });

  // WARNING: /v1/overview returns ExtendedOverviewData fields when overview is present.
  const ov = $derived((appStore.overview || {}) as ExtendedOverviewData);

  let statusLoadedOnce = $state(false);
  let statusLoading = $state(true);
  let statusError = $state("");
  let ddnsData = $state<DDNSData>({});
  let tlsData = $state<TLSData>({});
  let nebStatus = $state<NebulaStatus | null>(null);
  let authStatus = $state<AuthStatusData | null>(null);

  let logName = $state("serve");
  let logLines = $state(150);
  let logFilter = $state("");
  let logRes = $state<LogTailResponse | null>(null);
  let logsLoadedOnce = $state(false);
  let logsLoading = $state(false);
  let logsError = $state("");
  let logReloadSeq = $state(0);
  let logPreEl = $state<HTMLPreElement | null>(null);

  const filteredLogText = $derived(filterLogText(logRes, logFilter));

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  async function loadSystemStatus(signal: AbortSignal) {
    statusLoading = !statusLoadedOnce;

    statusError = "";

    try {
      const [ddns, tls, neb, authRes] = await Promise.all([
        api<DDNSData>("GET", "/v1/ddns", undefined, { signal }),
        api<TLSData>("GET", "/v1/tls", undefined, { signal }),
        api<NebulaStatus>("GET", "/v1/nebula/status", undefined, { signal }),
        api<AuthStatusData>("GET", "/v1/auth/status", undefined, { signal }).catch(() => null),
      ]);

      if (signal.aborted) {
        return;
      }

      ddnsData = reconcileValue(ddnsData, ddns || {});
      tlsData = reconcileValue(tlsData, tls || {});
      nebStatus = reconcileValue(nebStatus, neb || null);
      authStatus = reconcileValue(authStatus, authRes);
      statusError = "";
      statusLoadedOnce = true;
      statusLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      statusError = err instanceof Error ? err.message : String(err);
      statusLoading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const currentTab = tab;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    if (!admin || currentTab !== "status") {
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

    void loadSystemStatus(ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  async function loadLogsData(name: string, lines: number, signal: AbortSignal) {
    logsLoading = !logsLoadedOnce;
    logsError = "";

    try {
      const res = await api<LogTailResponse>(
        "GET",
        `/v1/logs?name=${encodeURIComponent(name)}&lines=${lines}`,
        undefined,
        { signal }
      );

      if (signal.aborted) {
        return;
      }

      logRes = reconcileValue(logRes, res);
      logsError = "";
      logsLoadedOnce = true;
      logsLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      logsError = err instanceof Error ? err.message : String(err);
      logsLoading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const currentTab = tab;
    const name = logName;
    const lines = logLines;
    const _seq = logReloadSeq;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _seq;
    void _epoch;
    void _refresh;

    if (!admin || currentTab !== "logs") {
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

    void loadLogsData(name, lines, ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  $effect(() => {
    const _text = filteredLogText;
    void _text;

    if (logPreEl) {
      void tick().then(() => {
        if (logPreEl) {
          logPreEl.scrollTop = logPreEl.scrollHeight;
        }
      });
    }
  });
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to inspect lighthouse system internals." />
{:else}
  <header class="flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 mb-4 max-md:items-start">
    <div>
      <h1 class="fn-heading m-0 text-[20px] font-bold">Lighthouse System</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
        PKI, cross-compiled binaries, Route 53 DDNS, and service logs
      </p>
    </div>
  </header>

  <SubTabs
    tabs={sysTabs}
    active={tab}
    ariaLabel="System views"
    className="mb-4"
    onSelect={(id) => {
      tab = id;
      doNavigate(id === "logs" ? "#system/logs" : "#system");
    }}
  />

  {#if tab === "logs"}
    <Section title="Lighthouse Logs">
      {#if logsError && !logRes}
        <AlertBanner variant="danger" role="alert">{logsError}</AlertBanner>
      {:else if logsLoading && !logRes}
        <EmptyState description="Loading logs…" />
      {:else if logRes}
        {#if logsError}
          <AlertBanner variant="danger" role="alert" className="mb-3">{logsError}</AlertBanner>
        {/if}
        <Card as="article">
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Service Log Tail</h3>
            <span class="font-mono text-[12px] text-text-soft">
              {logRes.path || ""} ({formatBytes(logRes.size || 0)}{logRes.updated_at
                ? `, ${relTime(logRes.updated_at)}`
                : ""})
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-2 mb-3">
            <FilterChips
              items={logSourceItems}
              active={logName}
              ariaLabel="Log source"
              onSelect={(name) => {
                logName = name;
              }}
            />

            <select
              aria-label="Log lines count"
              class="max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0"
              bind:value={logLines}
            >
              {#each LOG_LINE_COUNTS as n (n)}
                <option value={n}>{n} lines</option>
              {/each}
            </select>

            <input
              type="search"
              class="flex-[1_1_200px] max-md:flex-[1_1_100%]"
              aria-label="Filter log lines"
              placeholder="Filter log lines…"
              bind:value={logFilter}
            />

            <button
              type="button"
              class="btn btn-sm"
              onclick={() => {
                logReloadSeq += 1;
              }}
            >
              Refresh Log
            </button>
            <CopyButton text={(logRes.lines || []).join("\n")} label="Copy" />
          </div>

          {#if logRes.error}
            <AlertBanner variant="warn" className="mb-2">{logRes.error}</AlertBanner>
          {/if}

          <pre
            bind:this={logPreEl}
            class="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 overflow-x-auto overflow-y-auto min-w-0 max-w-full m-0 max-h-[520px] whitespace-pre max-md:max-h-[55dvh] max-md:whitespace-pre-wrap max-md:break-words"
          >{filteredLogText}</pre>
        </Card>
      {/if}
    </Section>
  {:else if statusError && !statusLoadedOnce}
    <AlertBanner variant="danger" role="alert">{statusError}</AlertBanner>
  {:else if statusLoading && !nebStatus && !ddnsData.name && !tlsData.domain}
    <EmptyState description="Loading system status…" />
  {:else}
    {#if statusError}
      <AlertBanner variant="danger" role="alert" className="mb-3">{statusError}</AlertBanner>
    {/if}
    <SystemNebulaSection
      {ov}
      {nebStatus}
      onNebStatusChange={(next) => {
        nebStatus = next;
      }}
    />

    <Section title="DNS & TLS">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(360px,100%),1fr))] gap-3.5 [&>*]:min-w-0">
        <SystemDdnsCard {ddnsData} defaultHost={ov.settings?.lighthouse_host || ""} />
        <SystemTlsCard {tlsData} defaultZoneId={ov.ddns?.zone_id || ""} />
      </div>
    </Section>

    <Section title="Core Auth &amp; SSH CA">
      <SystemAuthCard {authStatus} />
    </Section>
  {/if}
{/if}
