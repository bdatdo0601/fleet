<script lang="ts">
  import { bucketAgentSessions } from "../../../lib/agents";
  import { filterDrawerSessions, type ResolvedSessionDeepLink } from "../../../lib/chat/sessions";
  import type { ArtifactEntry } from "../../../lib/chat/sessionsDrawerHelpers";
  import type { AgentSession } from "../../../lib/types";
  import { ALERT_DANGER_CLS, chipCls } from "../../../lib/uiClasses";
  import SessionActivitySummary from "./SessionActivitySummary.svelte";
  import SessionCard from "./SessionCard.svelte";

  interface Props {
    listEl: HTMLDivElement | null;
    sessions: AgentSession[];
    closedSessions: AgentSession[];
    loading: boolean;
    loadedOnce: boolean;
    loadError: string;
    showClosed: boolean;
    closedLoaded: boolean;
    deviceIPMap: Record<string, string>;
    resolvedPlatform: string;
    activeAttachID: string;
    expandedDetailIDs: Record<string, boolean>;
    respondBusyByID: Record<string, boolean>;
    replyBusyByID: Record<string, boolean>;
    replyErrByID: Record<string, Error>;
    draftByID: Record<string, string>;
    artifactLoadingByID: Record<string, boolean>;
    artifactErrorByID: Record<string, Error>;
    artifactPreviewByID: Record<string, ArtifactEntry>;
    onListFocusOut: () => void;
    onToggleShowClosed: () => void;
    onToggleAttach: (sid: string) => void;
    onToggleDetails: (sid: string) => void;
    onOpenRexAppNotice: (linkInfo: ResolvedSessionDeepLink) => void;
    onRespond: (
      ag: AgentSession,
      payload: { decision: "approve" | "deny" | "answer"; option_index?: number; answer?: string },
    ) => void;
    onSetDraft: (sid: string, val: string) => void;
    onSubmitQuestionAnswer: (ag: AgentSession) => Promise<void>;
    onSubmitFollowUp: (ag: AgentSession) => Promise<void>;
    onReadArtifact: (sid: string, query: string, kind: "markdown" | "diff") => void;
    onRefresh: () => Promise<void>;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
  }

  let {
    listEl = $bindable(),
    sessions,
    closedSessions,
    loading,
    loadedOnce,
    loadError,
    showClosed,
    closedLoaded,
    deviceIPMap,
    resolvedPlatform,
    activeAttachID,
    expandedDetailIDs,
    respondBusyByID,
    replyBusyByID,
    replyErrByID,
    draftByID,
    artifactLoadingByID,
    artifactErrorByID,
    artifactPreviewByID,
    onListFocusOut,
    onToggleShowClosed,
    onToggleAttach,
    onToggleDetails,
    onOpenRexAppNotice,
    onRespond,
    onSetDraft,
    onSubmitQuestionAnswer,
    onSubmitFollowUp,
    onReadArtifact,
    onRefresh,
    onAskInChat,
  }: Props = $props();

  let stateFilter = $state<"all" | "waiting" | "working" | "idle">("all");
  let filterQuery = $state("");

  const bucketsAll = $derived(bucketAgentSessions(sessions));

  const filterCounts = $derived({
    all:
      bucketsAll.waiting.length +
      bucketsAll.working.length +
      bucketsAll.waitingProcess.length +
      bucketsAll.idle.length,
    waiting: bucketsAll.waiting.length,
    working: bucketsAll.working.length + bucketsAll.waitingProcess.length,
    idle: bucketsAll.idle.length,
  });

  const showSearch = $derived(filterCounts.all > 4 || Boolean(filterQuery.trim()));

  const filteredLive = $derived.by(() => {
    const allowedIDs = new Set(
      filterDrawerSessions(sessions, { stateFilter, query: filterQuery }).map((r) => r.session_id),
    );

    return sessions.filter((s) => allowedIDs.has(s.session_id));
  });

  const filteredBuckets = $derived(bucketAgentSessions(filteredLive));

  const sections = $derived(
    [
      { heading: "NEEDS ACTION", items: filteredBuckets.waiting },
      { heading: "WORKING", items: [...filteredBuckets.working, ...filteredBuckets.waitingProcess] },
      { heading: "IDLE", items: filteredBuckets.idle },
    ].filter((sec) => sec.items.length > 0),
  );

  const filteredClosed = $derived.by(() => {
    if (!showClosed) {
      return [];
    }

    const allowedIDs = new Set(
      filterDrawerSessions(closedSessions, { stateFilter: "all", query: filterQuery })
        .slice(0, 20)
        .map((r) => r.session_id),
    );

    return closedSessions.filter((s) => allowedIDs.has(s.session_id)).slice(0, 20);
  });
</script>

{#snippet renderCard(ag: AgentSession)}
  {@const sid = ag.session_id}
  <SessionCard
    {ag}
    {deviceIPMap}
    {resolvedPlatform}
    attachOpen={activeAttachID === sid}
    detailsOpen={Boolean(expandedDetailIDs[sid])}
    respondBusy={Boolean(respondBusyByID[sid])}
    replyBusy={Boolean(replyBusyByID[sid])}
    replyErr={replyErrByID[sid]}
    draftText={draftByID[sid] || ""}
    artLoading={Boolean(artifactLoadingByID[sid])}
    artErr={artifactErrorByID[sid]}
    artEntry={artifactPreviewByID[sid]}
    onToggleAttach={() => onToggleAttach(sid)}
    onToggleDetails={() => onToggleDetails(sid)}
    {onOpenRexAppNotice}
    onRespond={(payload) => onRespond(ag, payload)}
    onSetDraft={(val) => onSetDraft(sid, val)}
    onSubmitQuestionAnswer={() => onSubmitQuestionAnswer(ag)}
    onSubmitFollowUp={() => onSubmitFollowUp(ag)}
    onReadArtifact={(q, kind) => onReadArtifact(sid, q, kind)}
    {onRefresh}
    {onAskInChat}
  />
{/snippet}

<div class="px-3 py-2 border-b border-border flex flex-col gap-[6px]">
  <div class="flex flex-wrap items-center gap-1">
    {#each [
      ["all", `All (${filterCounts.all})`],
      ["waiting", `Waiting (${filterCounts.waiting})`],
      ["working", `Working (${filterCounts.working})`],
      ["idle", `Idle (${filterCounts.idle})`],
    ] as const as [id, label]}
      <button
        type="button"
        class={chipCls(stateFilter === id)}
        onclick={() => {
          stateFilter = id;
        }}
      >
        {label}
      </button>
    {/each}
  </div>
  <input
    type="search"
    class={showSearch
      ? "w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
      : "hidden"}
    bind:value={filterQuery}
    placeholder="Filter sessions…"
    aria-label="Filter sessions"
  />
</div>

<div
  bind:this={listEl}
  class="flex-1 basis-0 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden [overflow-anchor:none] px-3 pt-[10px] pb-[18px] flex flex-col gap-2"
  onfocusout={onListFocusOut}
>
  {#if loading && !loadedOnce}
    <div class="text-xs text-text-soft">Loading sessions…</div>
  {:else}
    {#if loadError}
      <div class={ALERT_DANGER_CLS}>{loadError}</div>
    {/if}

    {#if sections.length}
      {#key JSON.stringify([stateFilter, filterQuery])}
        <SessionActivitySummary
          sessions={sections.flatMap(section => section.items)}
          onJump={(id) => {
            const card = listEl?.querySelector<HTMLElement>(`[data-session-id="${CSS.escape(id)}"]`);
            card?.scrollIntoView({ block: "start" });
            card?.focus({ preventScroll: true });
          }}
        />
      {/key}
    {/if}

    {#each sections as sec (sec.heading)}
      <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
        {sec.heading} ({sec.items.length})
      </div>
      {#each sec.items as ag (ag.session_id)}
        {@render renderCard(ag)}
      {/each}
    {/each}

    {#if sections.length === 0 && loadedOnce}
      <div class="text-xs text-text-soft">
        {filterQuery || stateFilter !== "all"
          ? "No matching live sessions."
          : "No live agent sessions. Click + Spawn to launch one."}
      </div>
    {/if}

    <button
      type="button"
      class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
      onclick={onToggleShowClosed}
    >
      {showClosed ? "▾" : "▸"} Closed{closedLoaded ? ` (${closedSessions.length})` : ""}
    </button>

    {#if showClosed}
      {#each filteredClosed as ag (ag.session_id)}
        {@render renderCard(ag)}
      {/each}
    {/if}
  {/if}
</div>
