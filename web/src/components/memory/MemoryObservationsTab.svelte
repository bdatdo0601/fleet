<script lang="ts">
  import { relTime } from "../../lib/api";
  import {
    type MemoryJob,
    type MemoryObservation,
    retryFailedMemoryJobs,
    type ScopeObservationStats,
    triggerObserveSessions,
    triggerReflectNow,
  } from "../../lib/memory";
  import { type RecallHit, searchTranscriptRecall } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface Props {
    scopes: string[];
    observations: MemoryObservation[];
    unreflectedScopes: ScopeObservationStats[];
    failedJobs: MemoryJob[];
    reflectTokenThreshold: number;
    loading: boolean;
    error: string;
    sourceFilter: string;
    scopeFilter: string;
    unreflectedOnly: boolean;
    searchQ: string;
    onFilterChange: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    scopes,
    observations,
    unreflectedScopes,
    failedJobs,
    reflectTokenThreshold,
    loading,
    error,
    sourceFilter = $bindable(),
    scopeFilter = $bindable(),
    unreflectedOnly = $bindable(),
    searchQ = $bindable(),
    onFilterChange,
    onRefresh,
  }: Props = $props();

  let busyOp = $state<"" | "observe" | "reflect" | "retry">("");
  let recallQ = $state("");
  let recallChannel = $state("");
  let recallHits = $state<RecallHit[]>([]);
  let recallLoading = $state(false);
  let recallSearched = $state(false);

  const totalUnreflectedTokens = $derived(
    unreflectedScopes.reduce((acc, s) => acc + (s.token_est || 0), 0),
  );

  const totalUnreflectedCount = $derived(
    unreflectedScopes.reduce((acc, s) => acc + (s.count || 0), 0),
  );

  const thresholdPct = $derived(
    Math.min(100, Math.round((totalUnreflectedTokens / Math.max(1, reflectTokenThreshold || 6000)) * 100)),
  );

  function priorityVariant(p: string) {
    if (p === "high") {
      return "danger" as const;
    }

    if (p === "low") {
      return "neutral" as const;
    }

    return "info" as const;
  }

  async function runAction(kind: "observe" | "reflect" | "retry") {
    if (busyOp) {
      return;
    }

    busyOp = kind;

    try {
      if (kind === "observe") {
        const res = await triggerObserveSessions(20);
        appStore.toast(`Observed ${res.observed} new session note(s)`, "ok");
      } else if (kind === "reflect") {
        const res = await triggerReflectNow(scopeFilter);
        const total = (res.reports || []).reduce((acc, r) => acc + r.nodes_created + r.nodes_updated, 0);
        appStore.toast(`Reflector updated ${total} memory node(s)`, "ok");
      } else {
        const res = await retryFailedMemoryJobs();
        appStore.toast(`Requeued ${res.retried} failed job(s)`, "ok");
      }

      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : `${kind} failed`, "error");
    } finally {
      busyOp = "";
    }
  }

  async function runRecall(ev: SubmitEvent) {
    ev.preventDefault();

    if (!recallQ.trim() || recallLoading) {
      return;
    }

    recallLoading = true;

    try {
      const res = await searchTranscriptRecall(recallQ.trim(), recallChannel.trim(), 15);
      recallHits = res.hits || [];
      recallSearched = true;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Transcript recall failed", "error");
    } finally {
      recallLoading = false;
    }
  }
</script>

<div class="grid gap-4 min-w-0">
  {#if failedJobs.length > 0}
    <AlertBanner variant="warn" role="alert">
      <span>{`${failedJobs.length} background observation/reflection job(s) failed after retries.`}</span>
      {#snippet actions()}
        <button type="button" class="btn btn-sm" disabled={busyOp !== ""} onclick={() => void runAction("retry")}>
          Retry Failed
        </button>
      {/snippet}
    </AlertBanner>
  {/if}

  <Card className="grid gap-2.5">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <div class="text-sm font-semibold">Unreflected Observation Buffer</div>
        <div class="text-xs text-text-soft">
          {`${totalUnreflectedCount} observation(s) · ~${totalUnreflectedTokens} / ${reflectTokenThreshold || 6000} tokens (${thresholdPct}% of auto-reflect threshold)`}
        </div>
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" disabled={busyOp !== ""} onclick={() => void runAction("observe")}>
          {busyOp === "observe" ? "Observing…" : "Observe Coding Sessions"}
        </button>
        <button type="button" class="btn btn-sm btn-primary" disabled={busyOp !== ""} onclick={() => void runAction("reflect")}>
          {busyOp === "reflect" ? "Reflecting…" : "Reflect Now"}
        </button>
      </div>
    </div>
    <div class="w-full h-2 rounded-full bg-surface-alt overflow-hidden">
      <div class="h-full bg-accent transition-[width] duration-200" style={`width: ${thresholdPct}%`}></div>
    </div>
    {#if unreflectedScopes.length > 0}
      <div class="flex flex-wrap gap-1.5">
        {#each unreflectedScopes as st (st.scope)}
          <Badge text={`${st.scope}: ${st.count} (${st.token_est}t)`} variant="info" />
        {/each}
      </div>
    {/if}
  </Card>

  <Section title="Observation Log (Assistant + Coding Sessions)">
    <form
      class="flex flex-wrap items-center gap-2 mb-3"
      onsubmit={(e) => { e.preventDefault(); onFilterChange(); }}
    >
      <select class="w-auto min-w-[150px]" aria-label="Observation source" bind:value={sourceFilter} onchange={onFilterChange}>
        <option value="">All sources</option>
        <option value="assistant_topic">Assistant Topics</option>
        <option value="agent_session">Coding Sessions</option>
      </select>
      <select class="w-auto min-w-[140px]" aria-label="Observation scope" bind:value={scopeFilter} onchange={onFilterChange}>
        <option value="">All scopes</option>
        {#each scopes as s (s)}
          <option value={s}>{s}</option>
        {/each}
      </select>
      <label class="inline-flex items-center gap-1.5 text-xs text-text-soft cursor-pointer">
        <input type="checkbox" bind:checked={unreflectedOnly} onchange={onFilterChange} />
        <span>Unreflected only</span>
      </label>
      <input
        type="text"
        class="flex-1 min-w-[180px]"
        aria-label="Search observations"
        placeholder="Search observations…"
        bind:value={searchQ}
      />
      <button type="submit" class="btn btn-sm">Filter</button>
    </form>

    {#if error}
      <AlertBanner variant="danger" role="alert">{error}</AlertBanner>
    {:else if loading && observations.length === 0}
      <EmptyState description="Loading observations…" />
    {:else if observations.length === 0}
      <EmptyState title="No observations yet" description="Observations are appended automatically from Assistant topics and coding sessions." />
    {:else}
      <div class="grid gap-2">
        {#each observations as obs (obs.id)}
          <div class="border border-border-subtle rounded-[10px] px-3.5 py-2.5 bg-surface grid gap-1.5">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge text={obs.priority} variant={priorityVariant(obs.priority)} />
                <Badge text={obs.source_kind === "agent_session" ? "coding session" : "assistant"} variant="neutral" />
                <span class="font-mono text-text-soft">{obs.scope}</span>
                <span class="font-mono text-[11px] text-text-muted">{obs.source_id}</span>
              </div>
              <div class="flex flex-wrap items-center gap-1.5 text-text-soft">
                <Badge text={obs.reflected_at ? "reflected" : "pending"} variant={obs.reflected_at ? "ok" : "warn"} />
                <span>{relTime(obs.observed_at)}</span>
                {#if obs.referenced_at}
                  <span class="font-mono text-[11px]">{`ref:${obs.referenced_at}`}</span>
                {/if}
              </div>
            </div>
            <p class="m-0 text-[13px] text-text whitespace-pre-wrap break-words">{obs.body}</p>
          </div>
        {/each}
      </div>
    {/if}
  </Section>

  <Section title="Verbatim Transcript Recall">
    <form class="flex flex-wrap items-center gap-2 mb-3" onsubmit={runRecall}>
      <input
        type="text"
        class="flex-1 min-w-[200px]"
        aria-label="Recall search query"
        placeholder="Search exact assistant messages (FTS5)…"
        bind:value={recallQ}
      />
      <input
        type="text"
        class="w-[150px]"
        aria-label="Recall channel filter"
        placeholder="channel (optional)"
        bind:value={recallChannel}
      />
      <button type="submit" class="btn btn-sm btn-primary" disabled={recallLoading || !recallQ.trim()}>
        {recallLoading ? "Searching…" : "Search Recall"}
      </button>
    </form>

    {#if recallSearched && recallHits.length === 0}
      <EmptyState description="No matching transcript messages found." />
    {:else if recallHits.length > 0}
      <div class="grid gap-2">
        {#each recallHits as hit (hit.message_id)}
          <div class="border border-border-subtle rounded-[10px] px-3 py-2 bg-surface-alt grid gap-1 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-1.5">
                <Badge text={hit.role} variant="neutral" />
                <span class="font-mono text-text-soft">{`#${hit.channel_id}`}</span>
                {#if hit.topic_title}
                  <span class="font-semibold text-text">{hit.topic_title}</span>
                {/if}
              </div>
              <span class="text-text-soft">{relTime(hit.created_at)}</span>
            </div>
            <p class="m-0 text-text whitespace-pre-wrap break-words">{hit.snippet}</p>
          </div>
        {/each}
      </div>
    {/if}
  </Section>
</div>
