<script lang="ts">
  import { untrack } from 'svelte';
  import MachineProfilingTab from '../components/telemetry/MachineProfilingTab.svelte';
  import ObservabilityStackCard from '../components/telemetry/ObservabilityStackCard.svelte';
  import TelemetryCallsTab from '../components/telemetry/TelemetryCallsTab.svelte';
  import TelemetryExplorerTab from '../components/telemetry/TelemetryExplorerTab.svelte';
  import TelemetryHealthTab from '../components/telemetry/TelemetryHealthTab.svelte';
  import TelemetryInferenceFilters from '../components/telemetry/TelemetryInferenceFilters.svelte';
  import TelemetryInferenceTab from '../components/telemetry/TelemetryInferenceTab.svelte';
  import TelemetryLogsTab from '../components/telemetry/TelemetryLogsTab.svelte';
  import TelemetryTrafficTab from '../components/telemetry/TelemetryTrafficTab.svelte';
  import AlertBanner from '../components/ui/AlertBanner.svelte';
  import EmptyState from '../components/ui/EmptyState.svelte';
  import SubTabs from '../components/ui/SubTabs.svelte';
  import { api } from '../lib/api';
  import type { MachineTelemetryDashboard, MachineWindow } from '../lib/machineTelemetry';
  import type { ObservabilityStatus } from '../lib/observability';
  import { reconcileValue } from '../lib/reconcile';
  import { appStore } from '../lib/stores/app.svelte';
  import type {
    InferenceTelemetryDashboard,
    LogsExplorer,
    LogsWindow,
    OpsDashboard,
    TelemetryInsight,
    TelemetryLaneFilter,
    TelemetryTab,
    TelemetryWindow,
    TrafficDashboard,
  } from '../lib/telemetry';
  import {
    buildTelemetryTabPath,
    parseTelemetryTabRoute,
    TELEMETRY_TAB_SPECS,
  } from '../lib/telemetryPaths';
  import type { NavContext } from '../lib/types';

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
  }

  let { ctx, subRoute = '', embedded = false }: Props = $props();

  let activeTab = $state<TelemetryTab>('inference');
  let lastSyncedSub = $state('');

  $effect(() => {
    const parsed = parseTelemetryTabRoute(subRoute);

    if (subRoute !== lastSyncedSub) {
      lastSyncedSub = subRoute;

      if (parsed) {
        activeTab = parsed;
      }
    }
  });

  let obsStatus = $state<ObservabilityStatus | null>(null);
  let obsLoading = $state(false);
  let obsError = $state('');
  let reloadSeq = $state(0);

  let infWindow = $state<TelemetryWindow>('24h');
  let infLane = $state<TelemetryLaneFilter>('');
  let infModule = $state('');
  let infStream = $state('');
  let infModel = $state('');
  let infDash = $state<InferenceTelemetryDashboard | null>(null);

  let machineWindow = $state<MachineWindow>('24h');
  let machineDevice = $state('all');
  let machineDash = $state<MachineTelemetryDashboard | null>(null);

  let opsWindow = $state<TelemetryWindow>('24h');
  let opsDash = $state<OpsDashboard | null>(null);

  let trafficWindow = $state<TelemetryWindow>('24h');
  let trafficService = $state('');
  let trafficSubdomain = $state('');
  let trafficDash = $state<TrafficDashboard | null>(null);

  let logsWindow = $state<LogsWindow>('1h');
  let logsLevel = $state('');
  let logsSource = $state('');
  let logsService = $state('');
  let logsPlugin = $state('');
  let logsQuery = $state('');
  let logsDash = $state<LogsExplorer | null>(null);

  let tabLoading = $state(false);
  let tabError = $state('');

  function createAbortScope() {
    const controller = new AbortController();
    const externalSig = ctx?.signal;

    const onExternalAbort = () => {
      controller.abort();
    };

    if (externalSig) {
      if (externalSig.aborted) {
        controller.abort();
      } else {
        externalSig.addEventListener('abort', onExternalAbort, { once: true });
      }
    }

    return {
      signal: controller.signal,
      cleanup: () => {
        controller.abort();
        externalSig?.removeEventListener('abort', onExternalAbort);
      },
    };
  }

  async function loadStatus(signal: AbortSignal) {
    const firstLoad = untrack(() => obsStatus === null);

    if (firstLoad) {
      obsLoading = true;
    }

    try {
      const res = await api<ObservabilityStatus>('GET', '/v1/telemetry/observability/status', undefined, {
        signal,
      });

      if (signal.aborted) {
        return;
      }

      obsStatus = reconcileValue(
        untrack(() => obsStatus),
        res
      );
      obsError = '';
    } catch (err) {
      if (signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        return;
      }

      obsError = err instanceof Error ? err.message : String(err);
    } finally {
      if (!signal.aborted) {
        obsLoading = false;
      }
    }
  }

  async function loadJsonInto<T extends object>(
    path: string,
    signal: AbortSignal,
    readPrev: () => T | null,
    assign: (next: T) => void
  ) {
    const res = await api<T>('GET', path, undefined, { signal });

    if (!signal.aborted) {
      const prev = untrack(readPrev);

      assign(prev ? reconcileValue(prev, res) : res);
    }
  }

  function hasExistingTabModel(tab: TelemetryTab) {
    switch (tab) {
      case 'inference':
      case 'calls':
        return infDash !== null;
      case 'machines':
        return machineDash !== null;
      case 'ops':
        return opsDash !== null;
      case 'traffic':
        return trafficDash !== null;
      case 'logs':
        return logsDash !== null;
      case 'explorer':
        return true;
    }
  }

  function fetchAndStoreTab(tab: TelemetryTab, path: string, signal: AbortSignal) {
    switch (tab) {
      case 'inference':
      case 'calls':
        return loadJsonInto<InferenceTelemetryDashboard>(
          path,
          signal,
          () => infDash,
          (next) => {
            infDash = next;
          }
        );
      case 'machines':
        return loadJsonInto<MachineTelemetryDashboard>(
          path,
          signal,
          () => machineDash,
          (next) => {
            machineDash = next;
          }
        );
      case 'ops':
        return loadJsonInto<OpsDashboard>(
          path,
          signal,
          () => opsDash,
          (next) => {
            opsDash = next;
          }
        );
      case 'traffic':
        return loadJsonInto<TrafficDashboard>(
          path,
          signal,
          () => trafficDash,
          (next) => {
            trafficDash = next;
          }
        );
      case 'logs':
        return loadJsonInto<LogsExplorer>(
          path,
          signal,
          () => logsDash,
          (next) => {
            logsDash = next;
          }
        );
      case 'explorer':
        return Promise.resolve();
    }
  }

  async function loadActiveTab(tab: TelemetryTab, path: string, signal: AbortSignal) {
    const firstLoad = untrack(() => !hasExistingTabModel(tab));

    if (firstLoad) {
      tabLoading = true;
    }

    try {
      await fetchAndStoreTab(tab, path, signal);

      if (!signal.aborted) {
        tabError = '';
      }
    } catch (err) {
      if (signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        return;
      }

      tabError = err instanceof Error ? err.message : String(err);
    } finally {
      if (!signal.aborted) {
        tabLoading = false;
      }
    }
  }

  $effect(() => {
    void reloadSeq;
    void appStore.refreshEpoch;

    if (!appStore.isAdmin) {
      return;
    }

    const scope = createAbortScope();

    void loadStatus(scope.signal);

    return scope.cleanup;
  });

  $effect(() => {
    void reloadSeq;
    void appStore.refreshEpoch;

    if (!(appStore.isAdmin && obsStatus?.installed)) {
      return;
    }

    const tab = activeTab;

    const path = buildTelemetryTabPath(tab, {
      infWindow,
      infLane,
      infModule,
      infStream,
      infModel,
      machineWindow,
      machineDevice,
      opsWindow,
      trafficWindow,
      trafficService,
      trafficSubdomain,
      logsWindow,
      logsLevel,
      logsSource,
      logsService,
      logsPlugin,
      logsQuery,
    });

    if (!path) {
      tabError = '';
      tabLoading = false;

      return;
    }

    const scope = createAbortScope();

    void loadActiveTab(tab, path, scope.signal);

    return scope.cleanup;
  });

  function applyInsight(ins: TelemetryInsight) {
    infModule = ins.module || '';
    infStream = ins.stream || '';
    infModel = ins.model || '';
  }

  function inspectStream(moduleName: string, streamName = '') {
    infModule = moduleName;
    infStream = streamName;
    activeTab = 'calls';
  }

  function toggleModelFilter(model: string) {
    infModel = infModel === model ? '' : model;
  }

  function clearInferenceFilters() {
    infLane = '';
    infModule = '';
    infStream = '';
    infModel = '';
  }
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to inspect observability." />
{:else}
  <header class="mb-4 flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 max-md:items-start">
    <div>
      {#if embedded}
        <h2 class="fn-heading m-0 text-[18px] font-bold">Observability</h2>
      {:else}
        <h1 class="fn-heading m-0 text-[20px] font-bold">Observability</h1>
      {/if}
      <p class="m-0 mt-0.5 text-[13px] text-text-soft">
        Host profiling, inference cost, call traces, operational health, and unified logs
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

  {#if obsError && !obsStatus}
    <AlertBanner variant="danger" role="alert">
      Failed to load observability status: {obsError}
    </AlertBanner>
  {:else if obsLoading && !obsStatus}
    <EmptyState description="Loading observability status…" />
  {:else if obsStatus}
    <ObservabilityStackCard
      status={obsStatus}
      onChanged={() => {
        reloadSeq += 1;
      }}
      onOpenExplorer={() => {
        activeTab = 'explorer';
      }}
    />

    {#if obsStatus.installed}
      <SubTabs
        tabs={TELEMETRY_TAB_SPECS}
        active={activeTab}
        ariaLabel="Observability dashboards"
        className="mb-4"
        onSelect={(next) => {
          activeTab = next;
          tabError = '';
        }}
      />

      {#if activeTab === 'inference' || activeTab === 'calls'}
        <TelemetryInferenceFilters
          win={infWindow}
          lane={infLane}
          moduleName={infModule}
          streamName={infStream}
          modelName={infModel}
          filters={infDash?.filters || { modules: [], streams: [], models: [] }}
          onSelectWindow={(next) => {
            infWindow = next;
          }}
          onSelectLane={(next) => {
            infLane = next;
          }}
          onSelectModule={(next) => {
            infModule = next;
          }}
          onSelectStream={(next) => {
            infStream = next;
          }}
          onSelectModel={(next) => {
            infModel = next;
          }}
          onClear={clearInferenceFilters}
        />
      {/if}

      {#if tabError && !hasExistingTabModel(activeTab)}
        <AlertBanner variant="danger" role="alert" className="mb-4">
          Failed to load dashboard: {tabError}
        </AlertBanner>
      {/if}

      {#if activeTab === 'inference'}
        {#if tabLoading && !infDash}
          <EmptyState description="Loading inference telemetry…" />
        {:else if infDash}
          <TelemetryInferenceTab
            dashboard={infDash}
            onApplyInsight={applyInsight}
            onInspectStream={inspectStream}
            onFilterModel={toggleModelFilter}
          />
        {/if}
      {:else if activeTab === 'calls'}
        {#if tabLoading && !infDash}
          <EmptyState description="Loading inference call traces…" />
        {:else if infDash}
          <TelemetryCallsTab
            recentCalls={infDash.recent_calls}
            slowestCalls={infDash.slowest_calls}
            failedCalls={infDash.failed_calls}
            fallbackCalls={infDash.fallback_calls || []}
          />
        {/if}
      {:else if activeTab === 'machines'}
        {#if tabLoading && !machineDash}
          <EmptyState description="Loading machine profiling telemetry…" />
        {:else if machineDash}
          <MachineProfilingTab
            dashboard={machineDash}
            win={machineWindow}
            selectedDevice={machineDevice}
            onSelectWindow={(next) => {
              machineWindow = next;
            }}
            onSelectDevice={(next) => {
              machineDevice = next;
            }}
            onReload={() => {
              reloadSeq += 1;
            }}
          />
        {/if}
      {:else if activeTab === 'ops'}
        {#if tabLoading && !opsDash}
          <EmptyState description="Loading operational health…" />
        {:else if opsDash}
          <TelemetryHealthTab
            dashboard={opsDash}
            win={opsWindow}
            onSelectWindow={(next) => {
              opsWindow = next;
            }}
          />
        {/if}
      {:else if activeTab === 'traffic'}
        {#if tabLoading && !trafficDash}
          <EmptyState description="Loading traffic analytics…" />
        {:else if trafficDash}
          <TelemetryTrafficTab
            dashboard={trafficDash}
            win={trafficWindow}
            selectedService={trafficService}
            selectedSubdomain={trafficSubdomain}
            onSelectWindow={(next) => {
              trafficWindow = next;
            }}
            onSelectService={(next) => {
              trafficService = next;
            }}
            onSelectSubdomain={(next) => {
              trafficSubdomain = next;
            }}
          />
        {/if}
      {:else if activeTab === 'logs'}
        {#if tabLoading && !logsDash}
          <EmptyState description="Loading unified VictoriaLogs explorer…" />
        {:else if logsDash}
          <TelemetryLogsTab
            logs={logsDash}
            win={logsWindow}
            level={logsLevel}
            source={logsSource}
            service={logsService}
            plugin={logsPlugin}
            queryText={logsQuery}
            loading={tabLoading}
            onSelectWindow={(next) => {
              logsWindow = next;
            }}
            onSelectLevel={(next) => {
              logsLevel = next;
            }}
            onSelectSource={(next) => {
              logsSource = next;
            }}
            onSelectService={(next) => {
              logsService = next;
            }}
            onSelectPlugin={(next) => {
              logsPlugin = next;
            }}
            onSubmitQuery={(next) => {
              logsQuery = next;
            }}
          />
        {/if}
      {:else}
        <TelemetryExplorerTab status={obsStatus} />
      {/if}
    {/if}
  {/if}
{/if}
