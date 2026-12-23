<script lang="ts">
  import { relTime } from '../../lib/api';
  import { readErrorMessage } from '../../lib/decode';
  import { fetchBriefingTrace, fetchDigestTrace } from '../../lib/triageRulesApi';
  import type {
    BriefingLinkEvent,
    EventDecision,
    WorkerRunDetail,
  } from '../../lib/triageTypes';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';

  interface Props {
    targetType: 'briefing' | 'digest';
    targetId: string;
  }

  let { targetType, targetId }: Props = $props();

  let loading = $state(true);
  let error = $state('');
  let decisions = $state<EventDecision[]>([]);
  let workerRuns = $state<WorkerRunDetail[]>([]);
  let correlationEvents = $state<BriefingLinkEvent[]>([]);
  let expandedRunIds = $state<Record<number, boolean>>({});

  async function loadTrace(type: 'briefing' | 'digest', id: string) {
    loading = true;
    error = '';

    try {
      if (type === 'briefing') {
        const res = await fetchBriefingTrace(id);
        decisions = res.decisions ?? [];
        workerRuns = res.worker_runs ?? [];
        correlationEvents = res.correlation_events ?? [];
      } else {
        const res = await fetchDigestTrace(id);
        decisions = res.decisions ?? [];
        workerRuns = res.worker_runs ?? [];
        correlationEvents = [];
      }
    } catch (err) {
      error = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadTrace(targetType, targetId);
  });

  function formatMetaEntries(dec: EventDecision) {
    if (!dec.metadata) {
      return [];
    }

    return Object.entries(dec.metadata).map(([k, v]) => `${k}: ${String(v)}`);
  }
</script>

<div class="flex flex-col gap-3 text-[12px] min-w-0">
  {#if loading}
    <div class="text-text-soft py-3 text-center">Loading trace…</div>
  {:else if error}
    <AlertBanner variant="danger">{error}</AlertBanner>
  {:else}
    <section class="flex flex-col gap-1.5 min-w-0">
      <h4 class="m-0 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        Decision Timeline ({decisions.length})
      </h4>
      {#if decisions.length === 0}
        <div class="text-text-soft text-[11.5px]">No decision events recorded.</div>
      {:else}
        <ol class="m-0 p-0 list-none flex flex-col gap-1.5">
          {#each decisions as dec (dec.id)}
            {@const meta = formatMetaEntries(dec)}
            <li class="rounded-[6px] border border-border-subtle bg-surface-alt/40 px-2.5 py-1.5 flex flex-col gap-1 min-w-0">
              <div class="flex flex-wrap items-center justify-between gap-1.5">
                <div class="flex flex-wrap items-center gap-1 min-w-0">
                  <Badge text={dec.stage} variant="neutral" />
                  <Badge text={dec.outcome} variant={dec.outcome.includes('resolve') ? 'ok' : dec.outcome.includes('defer') ? 'warn' : 'info'} />
                  {#if dec.actor_type}
                    <span class="font-mono text-[10.5px] text-text-soft">{dec.actor_type}{dec.actor_id ? `:${dec.actor_id}` : ''}</span>
                  {/if}
                  {#if dec.trust_verdict}
                    <Badge text={dec.trust_verdict} variant={dec.trust_verdict === 'untrusted' ? 'warn' : 'ok'} />
                  {/if}
                </div>
                <span class="font-mono text-[10.5px] text-text-soft shrink-0">{relTime(dec.created_at)}</span>
              </div>
              {#if dec.reason}
                <div class="text-text-muted wrap-anywhere">{dec.reason}</div>
              {/if}
              {#if meta.length > 0}
                <div class="flex flex-wrap gap-1.5 text-[10.5px] font-mono text-text-soft">
                  {#each meta as entry (entry)}
                    <span>{entry}</span>
                  {/each}
                </div>
              {/if}
            </li>
          {/each}
        </ol>
      {/if}
    </section>

    {#if correlationEvents.length > 0}
      <section class="flex flex-col gap-1.5 min-w-0">
        <h4 class="m-0 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
          Correlation ({correlationEvents.length})
        </h4>
        <div class="flex flex-col gap-1">
          {#each correlationEvents as ev (ev.id)}
            <div class="rounded-[6px] border border-border-subtle px-2 py-1 flex flex-wrap items-center gap-1.5 text-[11px]">
              <Badge text={ev.event_kind} variant="neutral" />
              {#if ev.link_source}
                <Badge text={ev.link_source} variant="info" />
              {/if}
              {#if ev.jev_prob}
                <span class="font-mono text-text-soft">p={ev.jev_prob.toFixed(2)}</span>
              {/if}
              {#if ev.reason}
                <span class="text-text-muted wrap-anywhere">{ev.reason}</span>
              {/if}
            </div>
          {/each}
        </div>
      </section>
    {/if}

    {#if workerRuns.length > 0}
      <section class="flex flex-col gap-1.5 min-w-0">
        <h4 class="m-0 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
          Background Worker Runs ({workerRuns.length})
        </h4>
        <div class="flex flex-col gap-1.5">
          {#each workerRuns as wr (wr.inbox.id)}
            {@const isOpen = Boolean(expandedRunIds[wr.inbox.id])}
            <div class="rounded-[6px] border border-border-subtle bg-surface-alt/30 px-2.5 py-1.5 flex flex-col gap-1.5">
              <button
                type="button"
                class="w-full flex items-center justify-between gap-2 text-left bg-transparent border-0 p-0 cursor-pointer"
                aria-expanded={isOpen ? 'true' : 'false'}
                onclick={() => {
                  expandedRunIds = { ...expandedRunIds, [wr.inbox.id]: !isOpen };
                }}
              >
                <span class="flex flex-wrap items-center gap-1.5 text-[11px]">
                  <span class="text-text-soft">{isOpen ? '▾' : '▸'}</span>
                  <Badge text={wr.inbox.source} variant="neutral" />
                  <Badge text={wr.run?.status || wr.inbox.status} variant={wr.run?.status === 'completed' ? 'ok' : wr.run?.status === 'failed' ? 'danger' : 'info'} />
                  <span class="text-text-soft font-mono">{wr.steps.length} step{wr.steps.length === 1 ? '' : 's'}</span>
                </span>
                <span class="font-mono text-[10.5px] text-text-soft">{relTime(wr.inbox.created_at)}</span>
              </button>
              {#if isOpen}
                {#if wr.run?.result_summary}
                  <div class="text-[11px] text-text-muted whitespace-pre-wrap wrap-anywhere">{wr.run.result_summary}</div>
                {/if}
                {#if wr.steps.length > 0}
                  <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 text-[11px] font-mono text-text-soft">
                    {#each wr.steps as st (st.id)}
                      <li class="wrap-anywhere">
                        r{st.round} {st.tool_name || st.kind} ({st.status || 'ok'}){st.summary ? `: ${st.summary}` : ''}{st.error ? ` err: ${st.error}` : ''}
                      </li>
                    {/each}
                  </ul>
                {/if}
              {/if}
            </div>
          {/each}
        </div>
      </section>
    {/if}
  {/if}
</div>
