<script lang="ts">
  import { relTime } from '../../../lib/api';
  import type {
    AutoHandledSummary,
    DeferredDigestSummary,
    LiveBriefingClearedItem,
  } from '../../../lib/triageTypes';
  import Badge from '../../Badge.svelte';

  interface Props {
    deferredDigests: DeferredDigestSummary[];
    autoHandled: AutoHandledSummary[];
    recentlyCleared: LiveBriefingClearedItem[];
    busyIds: Record<string, boolean>;
    onTriageNow: (digestId: string) => Promise<void> | void;
    onPromote: (digestId: string) => Promise<void> | void;
    onReopen: (briefingId: string) => Promise<void> | void;
    onOpenTrace: (targetType: 'briefing' | 'digest', targetId: string, label: string) => void;
  }

  let {
    deferredDigests,
    autoHandled,
    recentlyCleared,
    busyIds,
    onTriageNow,
    onPromote,
    onReopen,
    onOpenTrace,
  }: Props = $props();

  let showDeferred = $state(false);
  let showAutoHandled = $state(false);
  let showCleared = $state(false);
</script>

{#if deferredDigests.length > 0}
  <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
    <button
      type="button"
      class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
      aria-expanded={showDeferred ? 'true' : 'false'}
      onclick={() => {
        showDeferred = !showDeferred;
      }}
    >
      <span>{showDeferred ? '▾' : '▸'} Deferred ({deferredDigests.length})</span>
    </button>
    {#if showDeferred}
      <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
        {#each deferredDigests as def (def.id)}
          <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
            <div class="min-w-0 flex-1">
              <div class="text-text-muted truncate" title={def.title}>{def.title || def.id}</div>
              <div class="text-[10.5px] text-text-soft truncate">
                {def.wait_for || def.reason || 'waiting'}{def.defer_until ? ` · ${relTime(def.defer_until)}` : ''}
              </div>
            </div>
            <div class="flex items-center gap-1 shrink-0">
              <button type="button" class="btn px-1.5 py-[1px] text-[10px]" disabled={busyIds[def.id]} onclick={() => void onTriageNow(def.id)}>Now</button>
              <button type="button" class="btn px-1.5 py-[1px] text-[10px]" onclick={() => onOpenTrace('digest', def.id, def.title || def.id)}>Trace</button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

{#if autoHandled.length > 0}
  <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
    <button
      type="button"
      class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
      aria-expanded={showAutoHandled ? 'true' : 'false'}
      onclick={() => {
        showAutoHandled = !showAutoHandled;
      }}
    >
      <span>{showAutoHandled ? '▾' : '▸'} Auto-handled ({autoHandled.length})</span>
    </button>
    {#if showAutoHandled}
      <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
        {#each autoHandled as ah (ah.id)}
          <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1 min-w-0">
                <Badge text={ah.outcome} variant="neutral" />
                <span class="text-text-muted truncate" title={ah.title}>{ah.title || ah.id}</span>
              </div>
              {#if ah.reason}
                <div class="text-[10.5px] text-text-soft truncate" title={ah.reason}>{ah.reason}</div>
              {/if}
            </div>
            <div class="flex items-center gap-1 shrink-0">
              <button type="button" class="btn px-1.5 py-[1px] text-[10px]" disabled={busyIds[ah.id]} onclick={() => void onPromote(ah.id)}>Promote</button>
              <button type="button" class="btn px-1.5 py-[1px] text-[10px]" onclick={() => onOpenTrace('digest', ah.id, ah.title || ah.id)}>Trace</button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

{#if recentlyCleared.length > 0}
  <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
    <button
      type="button"
      class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
      aria-expanded={showCleared ? 'true' : 'false'}
      onclick={() => {
        showCleared = !showCleared;
      }}
    >
      <span>{showCleared ? '▾' : '▸'} Caught up / Cleared ({recentlyCleared.length})</span>
    </button>
    {#if showCleared}
      <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
        {#each recentlyCleared as cleared, idx (cleared.id || cleared.digest_id || idx)}
          {@const clearedId = cleared.id || cleared.digest_id || ''}
          {@const clearedLabel =
            cleared.brief_line || cleared.headline || cleared.title || clearedId}
          <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
            <div class="min-w-0 flex-1">
              <div class="text-text-muted truncate" title={clearedLabel}>
                {clearedLabel}
              </div>
              {#if cleared.resolution_reason}
                <div class="text-[10.5px] text-text-soft truncate" title={cleared.resolution_reason}>
                  {cleared.resolution_reason}
                </div>
              {/if}
            </div>
            <div class="flex items-center gap-1 shrink-0">
              {#if clearedId && cleared.state === 'acknowledged'}
                <button
                  type="button"
                  class="btn px-1.5 py-[1px] text-[10px]"
                  disabled={busyIds[clearedId]}
                  onclick={() => void onReopen(clearedId)}
                >
                  Undo
                </button>
              {/if}
              {#if cleared.resolved_at}
                <span class="text-[10px] font-mono tabular-nums shrink-0">{relTime(cleared.resolved_at)}</span>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}
