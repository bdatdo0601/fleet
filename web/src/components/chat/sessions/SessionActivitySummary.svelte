<script lang="ts">
  import { onDestroy } from 'svelte';
  import { api } from '../../../lib/api';
  import { getArrayProp, getStringProp, isJsonObject, readErrorMessage } from '../../../lib/decode';
  import type { AgentSession } from '../../../lib/types';
  import SvgIcon from '../../SvgIcon.svelte';

  interface Props {
    sessions: AgentSession[];
    onJump: (id: string) => void;
  }

  let { sessions, onJump }: Props = $props();

  const targets = $derived(sessions.slice(0, 8));

  const revision = $derived(JSON.stringify(targets.map(s => [
    s.session_id, s.state, s.title, s.summary, s.live_progress?.phase,
    s.live_progress?.recent_text, s.last_digest?.turn_number,
  ])));

  let snapshot = $state('');
  let notice = $state('');
  let error = $state('');
  let items = $state<{ id: string; label: string; text: string }[]>([]);
  let pending = $state<AbortController | null>(null);
  let expanded = $state(false);

  async function summarize() {
    if (pending) {
      return;
    }

    const source = revision;
    const labels = new Map(targets.map(s => [s.session_id, s.name || s.title || s.session_id]));
    const ctrl = new AbortController();
    pending = ctrl;
    error = '';
    expanded = true;

    try {
      const data = await api('POST', '/v1/assistant/sessions/activity',
        { session_ids: [...labels.keys()] }, { signal: ctrl.signal });

      items = getArrayProp(data, 'items').flatMap(row => {
        if (!isJsonObject(row)) {
          return [];
        }

        const id = getStringProp(row, 'session_id');
        const label = labels.get(id);
        const text = getStringProp(row, 'text');

        return label && text ? [{ id, label, text }] : [];
      });
      notice = getStringProp(data, 'notice') || (items.length ? '' : 'No highlights found.');
      snapshot = source;
    } catch (err) {
      if (!ctrl.signal.aborted) {
        error = readErrorMessage(err, 'Unable to summarize activity.');
      }
    } finally {
      pending = null;
    }
  }

  onDestroy(() => pending?.abort());
</script>

<section class="min-w-0 shrink-0 text-xs" aria-label="Session activity summary">
  <div class="flex items-center gap-1">
    <button
      type="button"
      class="btn btn-sm btn-ghost min-w-0 text-accent-text max-md:min-h-10"
      disabled={Boolean(pending)}
      aria-expanded={expanded}
      onclick={() => {
        if (snapshot || error) {
          expanded = !expanded;
        } else {
          void summarize();
        }
      }}
    >
      <SvgIcon paths={['M4 5h16', 'M4 12h12', 'M4 19h8']} className="size-4" />
      {pending ? 'Summarizing…' : snapshot || error ? 'Activity summary' : 'Summarize activity'}
      {#if snapshot || error}
        <SvgIcon paths="M6 9l6 6 6-6" className={expanded ? 'size-3.5 rotate-180' : 'size-3.5'} />
      {/if}
    </button>
    {#if expanded && !pending && (snapshot || error)}
      <button type="button" class="btn btn-sm btn-ghost ml-auto max-md:min-h-10" onclick={() => void summarize()}>
        {error ? 'Retry' : 'Refresh'}
      </button>
    {/if}
  </div>
  {#if expanded}
    <div class="grid gap-1 rounded-lg bg-surface-alt px-2.5 py-2" role="status">
      {#if error}
        <span class="text-danger-text">{error}</span>
      {:else if pending}
        <span class="text-text-muted">Checking {targets.length} {targets.length === 1 ? 'session' : 'sessions'}…</span>
      {:else}
        {#if snapshot !== revision}
          <span class="text-warn-text">Activity changed. Refresh for the latest updates.</span>
        {/if}
        {#if notice}
          <span class="text-text-muted">{notice}</span>
        {/if}
        {#each items as item (item.id)}
          {#if targets.some(s => s.session_id === item.id)}
            <button
              type="button"
              class="grid min-w-0 cursor-pointer gap-0.5 rounded-md p-1 text-left hover:bg-surface max-md:min-h-10"
              onclick={() => onJump(item.id)}
            >
              <span class="truncate font-semibold text-accent-text">{item.label}</span>
              <span class="wrap-anywhere text-text leading-relaxed">{item.text}</span>
            </button>
          {/if}
        {/each}
      {/if}
    </div>
  {:else if sessions.length > targets.length}
    <p class="px-2 text-text-soft">Covers the first eight matching sessions.</p>
  {/if}
</section>
