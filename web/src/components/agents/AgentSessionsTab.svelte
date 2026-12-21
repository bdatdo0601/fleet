<script lang="ts">
  import {
    type AgentStateChip,
    agentStateVariant,
    bucketAgentSessions,
    canControlSession,
    closeAllAgents,
    closeSession,
    computeScopeLiveStats,
    filterSessionsByFacets,
    filterSessionsByStateChip,
    formatLiveProgressSummary,
    formatRepoLabel,
    sessionCaps,
  } from "../../lib/agents";
  import { formatDuration, relTime } from "../../lib/api";
  import { resolveSessionDeepLink } from "../../lib/chat/sessionsDeepLink";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession, PathsCatalog } from "../../lib/types";
  import {
    chipCls,
    EMPTY_BOX_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import KanbanBoard, { type KanbanColumn } from "../KanbanBoard.svelte";
  import Section from "../Section.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import ViewToggle from "../ViewToggle.svelte";
  import { openFollowUpModal } from "./AgentFollowUpModal.svelte";
  import { openAgentInspectModal } from "./AgentInspectModal.svelte";

  interface Props {
    sessions: AgentSession[];
    pathsCatalog: PathsCatalog;
    devices: string[];
    loading: boolean;
    highlightWaiting: boolean;
    viewMode: "board" | "list";
    showStale: boolean;
    stateChip: AgentStateChip;
    deviceFilter: string;
    harnessFilter: string;
    repoFilter: string;
    queryFilter: string;
    onPersistedChange: () => void;
    onViewModeChange: (next: "board" | "list") => void;
    onRefresh: () => Promise<void>;
  }

  let {
    sessions,
    pathsCatalog,
    devices,
    loading,
    highlightWaiting,
    viewMode,
    showStale = $bindable(),
    stateChip = $bindable(),
    deviceFilter = $bindable(),
    harnessFilter = $bindable(),
    repoFilter = $bindable(),
    queryFilter = $bindable(),
    onPersistedChange,
    onViewModeChange,
    onRefresh,
  }: Props = $props();

  const harnesses = $derived(
    [...new Set(sessions.map((s) => s.harness).filter((h): h is string => Boolean(h)))].sort()
  );

  const repos = $derived(
    [
      ...new Set(
        [...sessions.map((s) => s.repo), ...pathsCatalog.repos].filter((r): r is string =>
          Boolean(r)
        )
      ),
    ].sort()
  );

  const facetMatched = $derived(
    filterSessionsByFacets(sessions, {
      device: deviceFilter,
      harness: harnessFilter,
      repo: repoFilter,
      query: queryFilter,
    })
  );

  const buckets = $derived(bucketAgentSessions(facetMatched));
  const listFiltered = $derived(filterSessionsByStateChip(facetMatched, stateChip));

  const scopeStats = $derived(
    computeScopeLiveStats(sessions, appStore.isAdmin, deviceFilter, appStore.caller?.name)
  );

  const boardColumns = $derived.by(() => {
    const cols: KanbanColumn<AgentSession>[] = [
      {
        id: "waiting",
        title: "Needs Attention",
        variant: "warn",
        items: buckets.waiting,
        emptyText: "No sessions waiting",
        highlight: highlightWaiting,
      },
      {
        id: "working",
        title: "Working",
        variant: "info",
        items: buckets.working,
        emptyText: "No sessions working",
      },
      {
        id: "waiting_process",
        title: "Waiting on Process",
        variant: "info",
        items: buckets.waitingProcess,
        emptyText: "No sessions waiting on processes",
      },
      {
        id: "idle",
        title: "Idle",
        variant: "ok",
        items: buckets.idle,
        emptyText: "No idle sessions",
      },
    ];

    if (showStale) {
      cols.push({
        id: "stale",
        title: "Closed",
        variant: "neutral",
        items: buckets.stale,
        emptyText: "No closed sessions",
      });
    }

    return cols;
  });

  const stateChipItems = [
    { id: "live", label: "Live" },
    { id: "waiting", label: "Waiting" },
    { id: "working", label: "Working" },
    { id: "waiting_process", label: "Waiting on Process" },
    { id: "idle", label: "Idle" },
    { id: "all", label: "All (incl. closed)" },
  ] as const;

  const toolbarSelectCls = "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0";

  const trClickableCls =
    "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5 cursor-pointer hover:[&_td]:bg-surface-alt";

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const tdActionsCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:text-left max-md:px-0 max-md:pt-2 max-md:pb-0.5 max-md:border-b-0 max-md:text-[12.5px] max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:mb-0.5";
</script>

<Section title="Agent Sessions">
  <div class="flex flex-wrap items-center gap-2 mb-3">
    <div>
      <ViewToggle mode={viewMode} onChange={onViewModeChange} />
    </div>

    {#if devices.length > 1 || deviceFilter}
      <select
        class={toolbarSelectCls}
        aria-label="Filter by device"
        bind:value={deviceFilter}
        onchange={onPersistedChange}
      >
        <option value="">All devices</option>
        {#each devices as d (d)}
          <option value={d}>{d}</option>
        {/each}
      </select>
    {/if}

    {#if harnesses.length > 1 || harnessFilter}
      <select
        class={toolbarSelectCls}
        aria-label="Filter by harness"
        bind:value={harnessFilter}
        onchange={onPersistedChange}
      >
        <option value="">All harnesses</option>
        {#each harnesses as h (h)}
          <option value={h}>{h}</option>
        {/each}
      </select>
    {/if}

    {#if repos.length > 1 || repoFilter}
      <select
        class={toolbarSelectCls}
        aria-label="Filter by repo"
        bind:value={repoFilter}
        onchange={onPersistedChange}
      >
        <option value="">All repos</option>
        {#each repos as r (r)}
          <option value={r}>{r}</option>
        {/each}
      </select>
    {/if}

    <input
      type="search"
      class="flex-[1_1_200px] min-w-0 max-md:flex-[1_1_100%]"
      aria-label="Search sessions"
      placeholder="Search name, title, repo, session…"
      bind:value={queryFilter}
      oninput={onPersistedChange}
    />

    <div class="flex flex-wrap gap-1.5 items-center">
      {#if viewMode === "board"}
        <button
          type="button"
          class={chipCls(showStale)}
          onclick={() => {
            showStale = !showStale;
            onPersistedChange();
          }}
        >
          {`Show closed (${buckets.stale.length})`}
        </button>
      {:else}
        <FilterChips
          items={stateChipItems}
          active={stateChip}
          ariaLabel="Filter sessions by state"
          onSelect={(val) => {
            stateChip = val;
            onPersistedChange();
          }}
        />
      {/if}
    </div>
  </div>

  {#if loading && sessions.length === 0}
    <div class={EMPTY_BOX_CLS}>Loading sessions…</div>
  {:else if viewMode === "board"}
    <KanbanBoard columns={boardColumns} getItemKey={(ag) => ag.session_id}>
      {#snippet card(ag)}
        {@const pending = ag.pending_action || {}}
        {@const pendingText = [pending.tool, pending.detail].filter(Boolean).join(": ")}
        {@const repoLabel = formatRepoLabel(ag)}
        {@const waitStr = ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : ""}
        {@const isWaiting = Boolean(ag.live && (ag.state === "waiting_permission" || ag.state === "waiting_question"))}
        {@const caps = sessionCaps(ag)}
        {@const linkInfo = resolveSessionDeepLink(ag)}
        {@const idleFU = caps.follow_up_idle}
        {@const lpText = formatLiveProgressSummary(ag.live_progress)}
        {@const summaryText = lpText || ag.title || ag.summary}
        {@const showCallout = Boolean(isWaiting || (ag.live && ag.state === "waiting_process") || pendingText)}
        <article
          class="flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border border-border-subtle bg-surface shadow-btn min-w-0 overflow-hidden transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong"
        >
          <button
            type="button"
            class="w-full min-w-0 max-w-full text-left flex flex-col gap-1.5 border-0 bg-transparent p-0 cursor-pointer"
            onclick={() => void openAgentInspectModal(ag.session_id, onRefresh)}
          >
            <div class="flex items-start justify-between gap-2 min-w-0 w-full">
              <strong class="text-[13px] leading-[1.3] min-w-0 wrap-anywhere break-words">{ag.name || ag.session_id}</strong>
              <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" className="flex-none" />
            </div>
            <div class="flex flex-wrap gap-1 w-full min-w-0 text-[11.5px] text-text-soft wrap-anywhere break-words font-mono">
              <span>{ag.device || ""}</span>
              {#if repoLabel}
                <span>{`· ${repoLabel}`}</span>
              {/if}
            </div>
            {#if summaryText}
              <div class="w-full min-w-0 text-xs text-text-muted line-clamp-2 wrap-anywhere break-words">{summaryText}</div>
            {/if}
            {#if showCallout}
              <div class="w-full min-w-0 max-w-full px-2 py-[5px] rounded-[6px] bg-warn-bg text-warn-text text-[11.5px] leading-[1.35] wrap-anywhere break-words font-mono">
                {[waitStr ? `${ag.state} (${waitStr})` : ag.state, pendingText].filter(Boolean).join(" — ")}
              </div>
            {/if}
          </button>
          <div class="flex flex-wrap items-center justify-between gap-1.5 pt-1 border-t border-border mt-0.5">
            <div class="flex flex-wrap items-center gap-1.5">
              <span class="text-xs text-text-soft">{relTime(ag.updated_at)}</span>
              {#if idleFU?.ok}
                <Badge text={`idle:${idleFU.via || "ok"}`} variant="ok" />
              {:else}
                <Badge text="no idle FU" variant="neutral" />
              {/if}
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              {#if linkInfo.kind === "web" && linkInfo.url}
                <a
                  href={linkInfo.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  class="btn btn-sm"
                  title={linkInfo.hint}
                  onclick={(ev) => ev.stopPropagation()}
                >
                  {linkInfo.label}
                </a>
              {/if}
              <button
                type="button"
                class="btn btn-sm"
                onclick={(ev) => {
                  ev.stopPropagation();
                  openFollowUpModal(ag, () => void onRefresh());
                }}
              >
                Follow-Up
              </button>
              {#if canControlSession(ag, appStore.isAdmin, appStore.caller?.name) && ag.state !== "closed" && ag.state !== "exited"}
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  onclick={(ev) => {
                    ev.stopPropagation();
                    void closeSession(ag, onRefresh);
                  }}
                >
                  Close
                </button>
              {/if}
            </div>
          </div>
        </article>
      {/snippet}
    </KanbanBoard>
  {:else if listFiltered.length === 0}
    <div class={EMPTY_BOX_CLS}>No agent sessions match the current filters.</div>
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Session</th>
            <th class={TABLE_TH_CLS}>State</th>
            <th class={TABLE_TH_CLS}>Follow-Up Idle</th>
            <th class={TABLE_TH_CLS}>Updated</th>
            <th class={TABLE_TH_CLS}>Actions</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each listFiltered as ag (ag.session_id)}
            {@const repoLabel = formatRepoLabel(ag, "-")}
            {@const linkInfo = resolveSessionDeepLink(ag)}
            {@const idleFU = sessionCaps(ag).follow_up_idle}
            <tr
              class={trClickableCls}
              tabindex="0"
              onclick={() => void openAgentInspectModal(ag.session_id, onRefresh)}
              onkeydown={(ev) => {
                if (ev.key === "Enter" || ev.key === " ") {
                  ev.preventDefault();
                  void openAgentInspectModal(ag.session_id, onRefresh);
                }
              }}
            >
              <td data-label="Session" class={tdPrimaryCls}>
                <div class="font-semibold">{ag.name || ag.session_id}</div>
                <div class="text-xs text-text-soft font-mono">
                  {`${ag.device || ""} · ${ag.harness || ""}:${ag.backend || "rex"} · ${repoLabel}`}
                </div>
              </td>
              <td data-label="State" class={TABLE_TD_CLS}>
                <Badge text={ag.state} variant={agentStateVariant(ag.state, ag.live)} />
              </td>
              <td data-label="Follow-Up Idle" class={TABLE_TD_CLS}>
                {#if idleFU?.ok}
                  <Badge text={idleFU.via || "ok"} variant="ok" />
                {:else}
                  <Badge text="no" variant="neutral" />
                {/if}
              </td>
              <td data-label="Updated" class={`${TABLE_TD_CLS} text-xs text-text-soft`}>{relTime(ag.updated_at)}</td>
              <td data-label="Actions" class={tdActionsCls}>
                <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
                  {#if linkInfo.kind === "web" && linkInfo.url}
                    <a
                      href={linkInfo.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      class="btn btn-sm"
                      title={linkInfo.hint}
                      onclick={(ev) => ev.stopPropagation()}
                    >
                      {linkInfo.label}
                    </a>
                  {/if}
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={(ev) => {
                      ev.stopPropagation();
                      openFollowUpModal(ag, () => void onRefresh());
                    }}
                  >
                    Follow-Up
                  </button>
                  {#if canControlSession(ag, appStore.isAdmin, appStore.caller?.name) && ag.state !== "closed" && ag.state !== "exited"}
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      onclick={(ev) => {
                        ev.stopPropagation();
                        void closeSession(ag, onRefresh);
                      }}
                    >
                      Close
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

<Section ariaLabel="Bulk session controls">
  <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
    <summary class="cursor-pointer font-semibold text-[13px] text-text">
      {scopeStats.scopeDevice
        ? `Bulk Session Controls (${scopeStats.scopeDevice})`
        : "Bulk Session Controls (all devices)"}
    </summary>
    <div class="flex flex-wrap items-center gap-1.5 mt-2">
      {#each [
        ["claude", "Claude"],
        ["codex", "Codex"],
        ["antigravity", "Antigravity"],
      ] as const as [h, label] (h)}
        {@const cnt = scopeStats.liveByHarness[h]}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() =>
            void closeAllAgents(h, `${label} Sessions`, scopeStats.scopeDevice, cnt, onRefresh)}
        >
          {cnt > 0 ? `Close ${label} (${cnt})` : `Close ${label}`}
        </button>
      {/each}
      <button
        type="button"
        class="btn btn-sm btn-danger"
        onclick={() =>
          void closeAllAgents(
            "all",
            "All Sessions",
            scopeStats.scopeDevice,
            scopeStats.totalLiveForScope,
            onRefresh
          )}
      >
        {scopeStats.totalLiveForScope > 0
          ? `Close All (${scopeStats.totalLiveForScope})`
          : "Close All"}
      </button>
    </div>
  </details>
</Section>
