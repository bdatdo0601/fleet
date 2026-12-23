<script lang="ts">
  import { readPackDetail, type ToolPack } from '../../lib/toolplaneApi';
  import AlertBanner from '../ui/AlertBanner.svelte';

  interface Props {
    pack: ToolPack;
    onSelectTool?: (toolId: string) => void;
  }

  let { pack, onSelectTool }: Props = $props();
  let skillContent = $state('');
  let loadError = $state('');

  async function loadPack(slug: string) {
    loadError = '';
    skillContent = '';

    try {
      const res = await readPackDetail(slug);
      skillContent = res.content ?? '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Failed to load pack details';
    }
  }

  $effect(() => {
    void loadPack(pack.slug);
  });
</script>

<div class="flex flex-col gap-3 rounded-[10px] border border-border bg-surface p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h3 class="text-base font-semibold text-text">{pack.title || pack.slug}</h3>
      <p class="text-xs text-text-muted">{pack.description || 'No description provided.'}</p>
    </div>
    <div class="flex flex-wrap gap-1.5 text-[11px] font-medium">
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">{pack.runtime}</span>
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">
        profile: {pack.exposure?.profile || 'personal'}
      </span>
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">
        approval: {pack.approval?.default || 'writes_only'}
      </span>
      {#if pack.has_sqlite}
        <span class="rounded border border-border px-2 py-0.5 text-text-muted">SQLite</span>
      {/if}
    </div>
  </div>

  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  {#if pack.tools && pack.tools.length > 0}
    <div class="flex flex-col gap-1.5">
      <h4 class="text-xs font-semibold uppercase tracking-wide text-text-muted">
        Tools ({pack.tools.length})
      </h4>
      <div class="flex flex-col gap-1">
        {#each pack.tools as t (t.id)}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface-alt px-2.5 py-1.5">
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <code class="text-xs font-medium text-text">{t.id}</code>
                <span class={`rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase ${t.effect === 'query' ? 'bg-surface text-text-muted' : 'bg-amber-500/15 text-amber-600 dark:text-amber-300'}`}>
                  {t.effect}
                </span>
              </div>
              {#if t.description}
                <p class="truncate text-xs text-text-muted">{t.description}</p>
              {/if}
            </div>
            {#if onSelectTool}
              <button type="button" class="btn btn-sm" onclick={() => onSelectTool(t.id)}>
                Run
              </button>
            {/if}
          </div>
        {/each}
      </div>
    </div>
  {/if}

  {#if skillContent}
    <div class="flex flex-col gap-1">
      <h4 class="text-xs font-semibold uppercase tracking-wide text-text-muted">SKILL.md</h4>
      <pre class="max-h-72 overflow-auto rounded-[6px] border border-border-subtle bg-surface-alt p-3 text-xs text-text">{skillContent}</pre>
    </div>
  {/if}
</div>
