<script lang="ts">
  import { fetchVaultFileContent } from '../../../lib/chat/briefingWorkstreamsApi';
  import { readErrorMessage } from '../../../lib/decode';
  import AlertBanner from '../../ui/AlertBanner.svelte';
  import ChatMarkdown from '../ChatMarkdown.svelte';

  interface Props {
    vault: string;
    path: string;
    title?: string;
  }

  let { vault, path, title = '' }: Props = $props();

  let loading = $state(true);
  let errorMsg = $state('');
  let content = $state('');

  $effect(() => {
    const v = vault;
    const p = path;
    let cancelled = false;
    loading = true;
    errorMsg = '';

    void fetchVaultFileContent(v, p)
      .then((res) => {
        if (!cancelled) {
          content = res.content || '';
        }
      })
      .catch((err) => {
        if (!cancelled) {
          errorMsg = readErrorMessage(err, 'Failed to load vault note');
        }
      })
      .finally(() => {
        if (!cancelled) {
          loading = false;
        }
      });

    return () => {
      cancelled = true;
    };
  });
</script>

<div class="flex flex-col gap-2 min-w-0">
  <div class="text-[11px] font-mono text-text-soft truncate" title={`${vault}:${path}`}>
    {title ? `${title} · ` : ''}{vault}:{path}
  </div>

  {#if loading}
    <div class="text-xs text-text-soft py-4 text-center">Loading note…</div>
  {:else if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {:else if !content.trim()}
    <div class="text-xs text-text-soft py-3">Note is empty.</div>
  {:else}
    <div class="max-h-[60vh] overflow-y-auto rounded-[8px] border border-border-subtle bg-surface-alt/30 p-3 text-xs">
      <ChatMarkdown {content} />
    </div>
  {/if}
</div>
