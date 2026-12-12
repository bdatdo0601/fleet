<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import MachineProfilingTab from "../components/telemetry/MachineProfilingTab.svelte";
  import TelemetryCallsTab from "../components/telemetry/TelemetryCallsTab.svelte";
  import TelemetryHealthTab from "../components/telemetry/TelemetryHealthTab.svelte";
  import TelemetryModelsTable from "../components/telemetry/TelemetryModelsTable.svelte";
  import TelemetryStreamsTable from "../components/telemetry/TelemetryStreamsTable.svelte";
  import TelemetryTimelineChart from "../components/telemetry/TelemetryTimelineChart.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { api, relTime } from "../lib/api";
  import { reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import {
    formatMs,
    formatPct,
    formatTokens,
    formatUsd,
    healthBadgeVariant,
    type InferenceTelemetryDashboard,
    type TelemetryInsight,
    type TelemetryLaneFilter,
    type TelemetryTab,
    type TelemetryWindow,
  } from "../lib/telemetry";
  import type { BadgeVariant, NavContext } from "../lib/types";
  import { SELECT_CLS } from "../lib/uiClasses";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  let { ctx, subRoute }: Props = $props();

  const telTabs: readonly { id: TelemetryTab; label: string }[] = [
    { id: "profiling", label: "Profiling" },
    { id: "machines", label: "Machines" },
    { id: "health", label: "Health & Ops" },
    { id: "calls", label: "Call Log" },
  ];

  const windowItems: readonly { id: TelemetryWindow; label: string }[] = [
    { id: "1h", label: "1h" },
    { id: "6h", label: "6h" },
    { id: "24h", label: "24h" },
    { id: "7d", label: "7d" },
    { id: "30d", label: "30d" },
  ];

  const laneItems: readonly { id: TelemetryLaneFilter; label: string }[] = [
    { id: "", label: "All" },
    { id: "foreground", label: "Foreground" },
    { id: "background", label: "Background" },
    { id: "probe", label: "Probes" },
  ];

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state<TelemetryTab>("profiling");

  $effect(() => {
    if (activeSubRoute === "machines") {
      tab = "machines";
    } else if (activeSubRoute === "health") {
      tab = "health";
    } else if (activeSubRoute === "calls") {
      tab = "calls";
    } else if (activeSubRoute === "profiling" || activeSubRoute === "") {
      tab = "profiling";
    }
  });

  let win = $state<TelemetryWindow>("24h");
  let lane = $state<TelemetryLaneFilter>("");
  let modFilter = $state("");
  let streamFilter = $state("");
  let modelFilter = $state("");
  let reloadSeq = $state(0);

  let loading = $state(true);
  let loadError = $state("");
  let dashboard = $state<InferenceTelemetryDashboard | null>(null);

  const hasExtraFilters = $derived(
    Boolean(lane || modFilter || streamFilter || modelFilter),
  );

  const fgLane = $derived(
    dashboard?.lanes.find((l) => l.lane === "foreground"),
  );

  const bgLane = $derived(
    dashboard?.lanes.find((l) => l.lane === "background"),
  );

  const probeLane = $derived(
    dashboard?.lanes.find((l) => l.lane === "probe"),
  );

  const fgCostShare = $derived.by(() => {
    const total = dashboard?.totals.cost_usd || 0;
    const fg = fgLane?.cost_usd || 0;

    if (total <= 0) {
      return 0;
    }

    return Math.min(100, Math.max(0, (fg / total) * 100));
  });

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function clearFilters() {
    lane = "";
    modFilter = "";
    streamFilter = "";
    modelFilter = "";
  }

  function applyInsightFilter(ins: TelemetryInsight) {
    if (ins.module) {
      modFilter = ins.module;
    }

    if (ins.stream) {
      streamFilter = ins.stream;
    }

    if (ins.model && !ins.stream) {
      modelFilter = ins.model;
    }

    tab = "profiling";
    doNavigate("#telemetry");
  }

  function inspectStreamCalls(moduleName: string, streamName?: string) {
    modFilter = moduleName;
    streamFilter = streamName || "";
    tab = "calls";
    doNavigate("#telemetry/calls");
  }

  function insightVariant(severity: TelemetryInsight["severity"]) {
    if (severity === "danger") {
      return "danger" satisfies BadgeVariant;
    }

    if (severity === "warn") {
      return "warn" satisfies BadgeVariant;
    }

    return "info" satisfies BadgeVariant;
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const curWin = win;
    const curLane = lane;
    const curMod = modFilter;
    const curStream = streamFilter;
    const curModel = modelFilter;
    const _seq = reloadSeq;
    const _epoch = appStore.routeEpoch;
    void _seq;
    void _epoch;

    if (!admin) {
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

    const qs = new URLSearchParams();
    qs.set("window", curWin);

    if (curLane) {
      qs.set("lane", curLane);
    }

    if (curMod) {
      qs.set("module", curMod);
    }

    if (curStream) {
      qs.set("stream", curStream);
    }

    if (curModel) {
      qs.set("model", curModel);
    }

    loading = !dashboard;
    loadError = "";

    void (async () => {
      try {
        const res = await api<InferenceTelemetryDashboard>(
          "GET",
          `/v1/telemetry/inference?${qs.toString()}`,
          undefined,
          { signal: ac.signal },
        );

        if (ac.signal.aborted) {
          return;
        }

        if (dashboard) {
          dashboard = reconcileValue(dashboard, res);
        } else {
          dashboard = res;
        }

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
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to inspect inference telemetry." />
{:else}
  <header class="mb-4 flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 max-md:items-start">
    <div>
      <div class="flex flex-wrap items-center gap-2">
        <h1 class="fn-heading m-0 text-[20px] font-bold">Inference &amp; Telemetry</h1>
        {#if dashboard}
          <Badge text={dashboard.health.status} variant={healthBadgeVariant(dashboard.health.status)} />
        {/if}
      </div>
      <p class="m-0 mt-0.5 text-[13px] text-text-soft">
        Foreground &amp; background inference spend, module profiling, latency percentiles, and operational health
        {#if dashboard?.generated_at}
          · updated {relTime(dashboard.generated_at)}
        {/if}
      </p>
    </div>
    <button
      type="button"
      class="btn btn-sm"
      onclick={() => {
        reloadSeq += 1;
      }}
    >
      Refresh
    </button>
  </header>

  {#if tab !== "machines"}
    <Card as="section" className="mb-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <FilterChips
          items={windowItems}
          active={win}
          ariaLabel="Time window"
          onSelect={(next) => {
            win = next;
          }}
        />
        <FilterChips
          items={laneItems}
          active={lane}
          ariaLabel="Execution lane"
          onSelect={(next) => {
            lane = next;
          }}
        />
      </div>

      <div class="flex flex-wrap items-center gap-2 max-md:w-full">
        <select
          aria-label="Filter by module"
          class={SELECT_CLS}
          value={modFilter}
          onchange={(ev) => {
            modFilter = ev.currentTarget.value;
            streamFilter = "";
          }}
        >
          <option value="">All modules</option>
          {#each dashboard?.filters.modules || [] as mod (mod)}
            <option value={mod}>{mod}</option>
          {/each}
        </select>

        <select
          aria-label="Filter by model"
          class={SELECT_CLS}
          value={modelFilter}
          onchange={(ev) => {
            modelFilter = ev.currentTarget.value;
          }}
        >
          <option value="">All models</option>
          {#each dashboard?.filters.models || [] as m (m)}
            <option value={m}>{m}</option>
          {/each}
        </select>

        {#if hasExtraFilters}
          <button type="button" class="btn btn-sm" onclick={clearFilters}>
            Clear Filters
          </button>
        {/if}
      </div>
    </div>

    {#if streamFilter}
      <div class="mt-2 flex flex-wrap items-center gap-2 text-[12px] text-text-soft">
        <span>Active stream filter:</span>
        <Badge text={streamFilter} variant="info" />
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            streamFilter = "";
          }}
        >
          Clear stream
        </button>
      </div>
    {/if}
    </Card>
  {/if}

  <SubTabs
    tabs={telTabs}
    active={tab}
    ariaLabel="Telemetry sections"
    className="mb-4"
    onSelect={(next) => {
      tab = next;
      if (next === "machines") {
        doNavigate("#telemetry/machines");
      } else if (next === "health") {
        doNavigate("#telemetry/health");
      } else if (next === "calls") {
        doNavigate("#telemetry/calls");
      } else {
        doNavigate("#telemetry");
      }
    }}
  />

  {#if tab === "machines"}
    <MachineProfilingTab {ctx} {reloadSeq} />
  {:else if loadError && !dashboard}
    <AlertBanner variant="danger" role="alert">Failed to load inference telemetry: {loadError}</AlertBanner>
  {:else if loading && !dashboard}
    <EmptyState description="Loading inference telemetry…" />
  {:else if dashboard}
    {#if loadError}
      <AlertBanner variant="danger" className="mb-4" role="alert">
        Failed to refresh inference telemetry: {loadError}
      </AlertBanner>
    {/if}

    {#if dashboard.truncated}
      <AlertBanner variant="warn" className="mb-4" role="status">
        Showing the most recent {dashboard.total_scanned} inference records; older records in this window were truncated.
      </AlertBanner>
    {/if}

    {#if tab === "health"}
      <TelemetryHealthTab health={dashboard.health} failedCalls={dashboard.failed_calls} />
    {:else if tab === "calls"}
      <TelemetryCallsTab
        recentCalls={dashboard.recent_calls}
        slowestCalls={dashboard.slowest_calls}
        failedCalls={dashboard.failed_calls}
      />
    {:else}
      {@const t = dashboard.totals}
      {@const reliability = t.calls > 0 ? Math.max(0, 100 - t.error_rate_pct) : 100}

      <div class="mb-4 grid grid-cols-[repeat(auto-fit,minmax(min(210px,100%),1fr))] gap-3">
        <Card>
          <div class="text-[12px] font-medium text-text-soft">Total Spend ({dashboard.window})</div>
          <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
            {formatUsd(t.cost_usd)}
          </div>
          <svg viewBox="0 0 100 6" class="mt-2 h-1.5 w-full rounded-full bg-warn-bg" aria-hidden="true">
            <rect x="0" y="0" width={Math.round(fgCostShare)} height="6" rx="3" fill="var(--accent)" />
          </svg>
          <div class="mt-1.5 text-[11.5px] text-text-soft">
            fg {formatUsd(fgLane?.cost_usd)} · bg {formatUsd(bgLane?.cost_usd)}
          </div>
        </Card>

        <Card>
          <div class="text-[12px] font-medium text-text-soft">Inference Calls</div>
          <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">{t.calls}</div>
          <div class="mt-2 text-[11.5px] text-text-soft">
            {fgLane?.calls || 0} fg · {bgLane?.calls || 0} bg · {probeLane?.calls || 0} probe
            {#if t.local_calls > 0}
              · {t.local_calls} local
            {/if}
          </div>
        </Card>

        <Card>
          <div class="text-[12px] font-medium text-text-soft">Latency</div>
          <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
            {formatMs(t.p95_ms)} <span class="text-[12px] font-normal text-text-soft">p95</span>
          </div>
          <div class="mt-2 text-[11.5px] text-text-soft">
            p50 {formatMs(t.p50_ms)} · TTFT p95 {formatMs(t.ttft_p95_ms)}
          </div>
        </Card>

        <Card>
          <div class="text-[12px] font-medium text-text-soft">Prompt Cache Hit</div>
          <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
            {formatPct(t.cache_hit_pct)}
          </div>
          <div class="mt-2 text-[11.5px] text-text-soft">
            {formatTokens(t.cached_tokens)} / {formatTokens(t.prompt_tokens)} in · {formatTokens(t.completion_tokens)} out
          </div>
        </Card>

        <Card>
          <div class="text-[12px] font-medium text-text-soft">Reliability</div>
          <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
            {formatPct(reliability)}
          </div>
          <div class="mt-2 text-[11.5px] text-text-soft">
            {t.error_calls} err · {t.timeout_calls} timeout · {t.fallback_calls} fallback
          </div>
        </Card>
      </div>

      {#if dashboard.insights.length > 0}
        <Section title="Optimization Insights" subtitle="Automated cost, cache, latency, and reliability findings">
          <div class="grid grid-cols-[repeat(auto-fit,minmax(min(300px,100%),1fr))] gap-2.5">
            {#each dashboard.insights as ins (`${ins.category}:${ins.title}`)}
              <Card>
                <div class="mb-1 flex flex-wrap items-center justify-between gap-2">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <Badge text={ins.category} variant={insightVariant(ins.severity)} />
                    <span class="text-[13px] font-semibold text-text">{ins.title}</span>
                  </div>
                  {#if ins.module || ins.stream || ins.model}
                    <button type="button" class="btn btn-sm" onclick={() => applyInsightFilter(ins)}>
                      Focus
                    </button>
                  {/if}
                </div>
                <p class="m-0 text-[12px] text-text-soft">{ins.detail}</p>
              </Card>
            {/each}
          </div>
        </Section>
      {/if}

      <TelemetryTimelineChart timeline={dashboard.timeline} />

      <TelemetryStreamsTable
        streams={dashboard.streams}
        modules={dashboard.modules}
        onInspectStream={inspectStreamCalls}
      />

      <TelemetryModelsTable
        models={dashboard.models}
        onFilterModel={(model) => {
          modelFilter = model;
        }}
      />
    {/if}
  {/if}
{/if}
