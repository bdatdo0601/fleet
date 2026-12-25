<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import OverviewLayersSection from "../components/OverviewLayersSection.svelte";
  import Section from "../components/Section.svelte";
  import UsageCard from "../components/UsageCard.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { buildOverviewAlerts, getSessionSnippet } from "../lib/adminViews";
  import { agentStateVariant } from "../lib/agents";
  import { openAgentInspectModal, openFollowUpModal } from "../lib/agentsModals";
  import { api, createAbortScope, formatDuration, relTime, shortDate } from "../lib/api";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { AgentSession, BadgeVariant, NavContext } from "../lib/types";
  import EventsView from "./EventsView.svelte";
  import TelemetryView from "./TelemetryView.svelte";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    onInspectAgent?: (sid: string, onDone?: () => void) => void;
    onFollowUpAgent?: (ag: AgentSession, onDone?: () => void) => void;
  }

  let { ctx, subRoute = "", onInspectAgent, onFollowUpAgent }: Props = $props();

  type OverviewTab = "summary" | "observability" | "events";

  const activeSub = $derived((subRoute || appStore.subRoute || "").trim());

  const tab = $derived<OverviewTab>(
    !appStore.isAdmin
      ? "summary"
      : activeSub === "observability" || activeSub.startsWith("observability/")
        ? "observability"
        : activeSub === "events" || activeSub.startsWith("events/")
          ? "events"
          : "summary"
  );

  const observabilitySub = $derived(
    activeSub.startsWith("observability/")
      ? activeSub.slice("observability/".length)
      : ""
  );

  const eventsQuery = $derived(
    activeSub.startsWith("events/") ? activeSub.slice("events/".length) : ""
  );

  const overviewTabs: readonly { id: OverviewTab; label: string }[] = [
    { id: "summary", label: "Overview" },
    { id: "observability", label: "Observability" },
    { id: "events", label: "Event Stream" },
  ];

  const overviewTabHash: Record<OverviewTab, string> = {
    summary: "#overview",
    observability: "#overview/observability",
    events: "#overview/events",
  };

  let recentSessions = $state<AgentSession[]>([]);

  const waiting = $derived(
    recentSessions.filter(
      (s) => s.state === "waiting_permission" || s.state === "waiting_question",
    ),
  );

  const ov = $derived(appStore.overview);
  const alerts = $derived(buildOverviewAlerts(ov));
  const usageList = $derived(ov?.usage ?? []);

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function inspectAgent(sid: string) {
    if (onInspectAgent) {
      onInspectAgent(sid, doRefresh);
    } else {
      openAgentInspectModal(sid, doRefresh);
    }
  }

  function followUpAgent(ag: AgentSession) {
    if (onFollowUpAgent) {
      onFollowUpAgent(ag, doRefresh);
    } else {
      openFollowUpModal(ag, doRefresh);
    }
  }

  $effect(() => {
    const hasOverview = Boolean(ov);
    const activeTab = tab;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    if (!hasOverview || activeTab !== "summary") {
      return;
    }

    const scope = createAbortScope(ctx?.signal);

    if (scope.signal.aborted) {
      return scope.dispose;
    }

    void (async () => {
      try {
        const sRes = await api<{ sessions?: AgentSession[] }>("GET", "/v1/sessions", undefined, {
          signal: scope.signal,
        });

        if (scope.signal.aborted) {
          return;
        }

        const allLive = sRes.sessions || [];
        recentSessions = reconcileKeyedArray(recentSessions, allLive, (s) => s.session_id);
      } catch (err) {
        if ((err instanceof Error && err.name === "AbortError") || scope.signal.aborted) {
          return;
        }

        const msg = err instanceof Error ? err.message : String(err);
        appStore.toast(`Failed loading overview details: ${msg}`, "warn");
      }
    })();

    return scope.dispose;
  });
</script>

{#if !ov}
  <EmptyState description="Loading overview…" />
{:else}
  {@const server = ov.server || {}}
  {@const agents = ov.agents || {}}
  {@const memory = ov.memory || {}}
  {@const reflector = ov.reflector || {}}
  {@const refLabel = reflector.enabled ? "Enabled" : reflector.configured ? "Disabled" : "Not set"}
  {@const memBadge =
    (memory.contradiction_count || 0) > 0
      ? { text: `${memory.contradiction_count} conflicts`, variant: "danger" as BadgeVariant }
      : reflector.last_error
        ? { text: "reflector error", variant: "danger" as BadgeVariant }
        : { text: `Reflector ${refLabel}`, variant: (reflector.enabled ? "ok" : "neutral") as BadgeVariant }}
  {@const nodeSummaryText = ov.nodes ? ` · ${ov.nodes.online || 0}/${ov.nodes.total || 0} nodes` : ""}

  <header class="flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 mb-4 max-md:items-start">
    <div>
      <h1 class="fn-heading m-0 text-[20px] font-bold">Fleet Overview</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
        Lighthouse {server.version ?? ""} ({server.commit ?? ""}) · up {formatDuration(server.uptime_seconds)}
      </p>
    </div>
  </header>

  {#if appStore.isAdmin}
    <SubTabs
      tabs={overviewTabs}
      active={tab}
      ariaLabel="Overview views"
      className="mb-4"
      onSelect={(next) => doNavigate(overviewTabHash[next])}
    />
  {/if}

  {#if tab === "observability"}
    <TelemetryView {ctx} subRoute={observabilitySub} embedded={true} />
  {:else if tab === "events"}
    <EventsView {ctx} sub={eventsQuery} embedded={true} />
  {:else}
    {#if alerts.length > 0}
    <section
      class="flex flex-col bg-surface border border-border-subtle border-l-[3.5px] border-l-warn-text rounded-[12px] shadow-card mb-4 overflow-hidden"
      aria-label="Attention required"
    >
      {#each alerts as alert (alert.label + alert.hash + alert.text)}
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-[9px] border-b border-border-subtle text-[13px] last:border-b-0">
          <div class="flex flex-wrap items-center gap-2 min-w-0 flex-auto">
            <Badge text={alert.label} variant={alert.variant} />
            <span>{alert.text}</span>
          </div>
          <button type="button" class="btn btn-sm" onclick={() => doNavigate(alert.hash)}>
            {alert.btnLabel}
          </button>
        </div>
      {/each}
    </section>
  {/if}

  <Section title="Fleet Status">
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(230px,100%),1fr))] gap-3 [&>*]:min-w-0">
      <a
        href="#fleet"
        class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 block text-inherit no-underline cursor-pointer transition-[border-color,box-shadow,transform] duration-150 hover:border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] hover:shadow-elevated hover:-translate-y-px hover:no-underline"
      >
        <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">AI Agents</h3>
          {#if (agents.waiting || 0) > 0}
            <Badge text={`${agents.waiting} waiting`} variant="warn" />
          {:else}
            <Badge text={`${agents.closed || 0} closed`} variant="neutral" />
          {/if}
        </div>
        <div class="text-[26px] font-bold tracking-[-0.02em] leading-[1.15]">{agents.live ?? 0} live</div>
        <div class="mt-1.5 text-[12px] text-text-soft">
          {agents.working ?? 0} working · {agents.waiting ?? 0} waiting · {agents.idle ?? 0} idle{nodeSummaryText}
        </div>
      </a>

      <a
        href="#agent/memory"
        class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 block text-inherit no-underline cursor-pointer transition-[border-color,box-shadow,transform] duration-150 hover:border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] hover:shadow-elevated hover:-translate-y-px hover:no-underline"
      >
        <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">Memory Graph</h3>
          <Badge text={memBadge.text} variant={memBadge.variant} />
        </div>
        <div class="text-[26px] font-bold tracking-[-0.02em] leading-[1.15]">{memory.active ?? 0} active</div>
        <div class="mt-1.5 text-[12px] text-text-soft">
          {memory.pinned_count ?? 0} pinned · {memory.edge_count ?? 0} edges · {memory.unreflected_observations ?? 0} obs
        </div>
      </a>

      {#if appStore.isAdmin && ov.devices}
        {@const devices = ov.devices}
        {@const devWarn = (devices.expiring_soon || 0) + (devices.outdated || 0)}
        <a
          href="#fleet/devices"
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 block text-inherit no-underline cursor-pointer transition-[border-color,box-shadow,transform] duration-150 hover:border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] hover:shadow-elevated hover:-translate-y-px hover:no-underline"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Devices</h3>
            {#if devWarn > 0}
              <Badge text={`${devWarn} attention`} variant="warn" />
            {:else if (devices.revoked || 0) > 0}
              <Badge text={`${devices.revoked} revoked`} variant="neutral" />
            {:else}
              <Badge text="healthy" variant="ok" />
            {/if}
          </div>
          <div class="text-[26px] font-bold tracking-[-0.02em] leading-[1.15]">{devices.active ?? 0} active</div>
          <div class="mt-1.5 text-[12px] text-text-soft">
            {devices.admins ?? 0} admin · {devices.managed ?? 0} managed · {devices.mobiles ?? 0} mobile
          </div>
        </a>
      {/if}

      {#if appStore.isAdmin && ov.ca}
        {@const host = ov.settings?.lighthouse_host || server.lighthouse_ip || ""}
        {@const port = ov.settings?.lighthouse_port || "443"}
        <a
          href="#system"
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 block text-inherit no-underline cursor-pointer transition-[border-color,box-shadow,transform] duration-150 hover:border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] hover:shadow-elevated hover:-translate-y-px hover:no-underline"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Lighthouse &amp; PKI</h3>
            <Badge
              text={ov.ddns?.configured ? "DDNS on" : "DDNS off"}
              variant={ov.ddns?.configured ? "ok" : "neutral"}
            />
          </div>
          <div class="text-[26px] font-bold tracking-[-0.02em] leading-[1.15]">CA {ov.ca.ca_id ?? ""}</div>
          <div class="mt-1.5 text-[12px] text-text-soft">{host}:{port} · expires {shortDate(ov.ca.not_after)}</div>
        </a>
      {/if}

      {#if ov.plugins}
        {@const plg = ov.plugins}
        <a
          href="#plugins"
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 block text-inherit no-underline cursor-pointer transition-[border-color,box-shadow,transform] duration-150 hover:border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] hover:shadow-elevated hover:-translate-y-px hover:no-underline"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Plugins</h3>
            <Badge
              text={(plg.installed || 0) > 0 ? "active" : "none"}
              variant={(plg.installed || 0) > 0 ? "ok" : "neutral"}
            />
          </div>
          <div class="text-[26px] font-bold tracking-[-0.02em] leading-[1.15]">{plg.installed ?? 0} installed</div>
          <div class="mt-1.5 text-[12px] text-text-soft">
            {plg.with_edge ?? 0} edge · {plg.with_storage ?? 0} store · {plg.with_mcp ?? 0} mcp
          </div>
        </a>
      {/if}
    </div>
  </Section>

  <Section
    title="Harness Usage & Quotas"
    subtitle="Claude statusLine · Codex app-server · Antigravity"
  >
    <UsageCard {usageList} omitHeader={true} />
  </Section>

  {#snippet recentCard()}
    <Card as="article">
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">Recent Sessions</h3>
        <a href="#fleet" class="text-[12px]">Open Sessions</a>
      </div>
      {#if recentSessions.length === 0}
        <div class="text-text-soft text-[12px]">No live sessions active right now.</div>
      {:else}
        {#each recentSessions.slice(0, 6) as s (s.session_id)}
          {@const snippet = getSessionSnippet(s)}
          <button
            type="button"
            class="px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface shadow-card mb-2 last:mb-0 w-full text-left cursor-pointer hover:border-border-strong transition-colors"
            onclick={() => inspectAgent(s.session_id)}
          >
            <div class="flex flex-wrap items-center justify-between gap-1.5 text-[12px] text-text-soft mb-1.5">
              <span>
                <strong>{s.name || s.session_id}</strong> · <span class="font-mono text-[12px]">{s.device}/{s.harness}:{s.backend || "rex"}</span>
              </span>
              <span>
                <Badge text={s.state} variant={agentStateVariant(s.state, s.live ?? true)} /> {relTime(s.updated_at)}
              </span>
            </div>
            {#if snippet}
              <div class="whitespace-pre-wrap break-words text-[12px]">{snippet}</div>
            {/if}
          </button>
        {/each}
      {/if}
    </Card>
  {/snippet}

  {#if appStore.isAdmin && ov.layers}
    <OverviewLayersSection layers={ov.layers} />
  {/if}

  <Section title="Live Activity">
    {#snippet actions()}
      {#if waiting.length === 0}
        <Badge text="No agents waiting" variant="ok" />
      {/if}
    {/snippet}

    {#if waiting.length > 0}
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(360px,100%),1fr))] gap-3.5 [&>*]:min-w-0">
        <Card as="article">
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Waiting Agents</h3>
            <a href="#fleet/waiting" class="text-[12px]">Open board</a>
          </div>
          {#each waiting.slice(0, 6) as ag (ag.session_id)}
            {@const pending = ag.pending_action || {}}
            {@const detail = [pending.tool, pending.detail].filter(Boolean).join(": ")}
            {@const waitText = ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : ""}
            <div class="px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface shadow-card mb-2 last:mb-0 min-w-0 overflow-hidden">
              <div class="flex flex-wrap items-center justify-between gap-1.5 text-[12px] text-text-soft mb-1.5 min-w-0">
                <span class="min-w-0 wrap-anywhere break-words">
                  <strong>{ag.name || ag.session_id}</strong> · <span class="font-mono text-[12px]">{ag.device}/{ag.harness}</span>
                </span>
                <Badge text={`${ag.state}${waitText ? ` (${waitText})` : ""}`} variant="warn" />
              </div>
              {#if detail}
                <div class="text-[12px] font-mono mb-2 min-w-0 wrap-anywhere break-words">{detail}</div>
              {/if}
              {#if ag.title}
                <div class="text-[12px] text-text-soft mb-2 min-w-0 wrap-anywhere break-words">{ag.title}</div>
              {/if}
              <div class="flex flex-wrap items-center gap-1.5">
                <button type="button" class="btn btn-sm" onclick={() => inspectAgent(ag.session_id)}>
                  Inspect
                </button>
                <button type="button" class="btn btn-sm" onclick={() => followUpAgent(ag)}>
                  Follow Up
                </button>
              </div>
            </div>
          {/each}
        </Card>
        {@render recentCard()}
      </div>
    {:else}
      {@render recentCard()}
    {/if}
  </Section>
  {/if}
{/if}
