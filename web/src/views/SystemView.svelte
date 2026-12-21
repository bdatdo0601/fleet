<script lang="ts">
  import Section from "../components/Section.svelte";
  import SystemAuthCard, { type AuthStatusData } from "../components/system/SystemAuthCard.svelte";
  import SystemDdnsCard, { type DDNSData } from "../components/system/SystemDdnsCard.svelte";
  import SystemNebulaSection from "../components/system/SystemNebulaSection.svelte";
  import SystemTlsCard, { type TLSData } from "../components/system/SystemTlsCard.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import LogTailViewer from "../components/ui/LogTailViewer.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import type { NebulaStatus } from "../lib/adminViews";
  import { api, createAbortScope } from "../lib/api";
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

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state<"status" | "logs">("status");

  $effect(() => {
    if (activeSubRoute === "logs") {
      tab = "logs";
    } else if (activeSubRoute === "status" || activeSubRoute === "") {
      tab = "status";
    }
  });

  const ov = $derived(appStore.overview);

  let statusLoadedOnce = $state(false);
  let statusLoading = $state(true);
  let statusError = $state("");
  let ddnsData = $state<DDNSData>({});
  let tlsData = $state<TLSData>({});
  let nebStatus = $state<NebulaStatus | null>(null);
  let authStatus = $state<AuthStatusData | null>(null);

  let logName = $state("serve");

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

    const scope = createAbortScope(ctx?.signal);

    if (!scope.signal.aborted) {
      void loadSystemStatus(scope.signal);
    }

    return scope.dispose;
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
      <LogTailViewer
        sourceName={logName}
        sources={logSourceItems}
        onSelectSource={(name) => {
          logName = name;
        }}
        title="Service Log Tail"
        signal={ctx?.signal}
        refreshLabel="Refresh Log"
        lineCountAriaLabel="Log lines count"
        autoScrollBottom={true}
        preClassName="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 overflow-x-auto overflow-y-auto min-w-0 max-w-full m-0 max-h-[520px] whitespace-pre max-md:max-h-[55dvh] max-md:whitespace-pre-wrap max-md:break-words"
      />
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
        <SystemDdnsCard {ddnsData} defaultHost={ov?.settings?.lighthouse_host || ""} />
        <SystemTlsCard {tlsData} defaultZoneId={ov?.ddns?.zone_id || ""} />
      </div>
    </Section>

    <Section title="Core Auth &amp; SSH CA">
      <SystemAuthCard {authStatus} />
    </Section>
  {/if}
{/if}
