<script lang="ts">
  import { untrack } from "svelte";
  import { filterLogText, type LogTailResponse } from "../../lib/adminViews";
  import { api, formatBytes, relTime } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { CODE_PRE_CLS, INPUT_CLS, SELECT_CLS } from "../../lib/uiClasses";
  import CopyButton from "../CopyButton.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface Props {
    pluginName: string;
  }

  let { pluginName }: Props = $props();

  const LOG_LINE_COUNTS = [100, 150, 300, 500] as const;

  let lines = $state(150);
  let filterText = $state("");
  let logRes = $state<LogTailResponse | null>(null);
  let loading = $state(false);
  let errorMsg = $state("");
  let reloadSeq = $state(0);

  const renderedText = $derived(filterLogText(logRes, filterText));

  async function loadLogs(signal: AbortSignal) {
    loading = !logRes;
    errorMsg = "";

    try {
      const res = await api<LogTailResponse>(
        "GET",
        `/v1/logs?name=${encodeURIComponent(`plugin:${pluginName}`)}&lines=${lines}`,
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      logRes = res;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    const _name = pluginName;
    const _lines = lines;
    const _seq = reloadSeq;
    const _refresh = appStore.refreshEpoch;
    void _name;
    void _lines;
    void _seq;
    void _refresh;

    const ac = new AbortController();

    untrack(() => {
      void loadLogs(ac.signal);
    });

    return () => ac.abort();
  });
</script>

<Card>
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2">
      <select
        class={SELECT_CLS}
        aria-label="Log line count"
        value={String(lines)}
        onchange={(ev) => {
          lines = Number.parseInt(ev.currentTarget.value, 10) || 150;
        }}
      >
        {#each LOG_LINE_COUNTS as count (count)}
          <option value={String(count)}>Last {count} lines</option>
        {/each}
      </select>

      <input
        type="search"
        class={INPUT_CLS}
        placeholder="Filter log lines…"
        aria-label="Filter plugin logs"
        bind:value={filterText}
      />
    </div>

    <div class="flex items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => { reloadSeq += 1; }}>
        Refresh
      </button>
      <CopyButton text={renderedText} />
    </div>
  </div>

  {#if logRes?.path}
    <div class="mb-2 flex flex-wrap items-center gap-2 text-xs text-text-soft font-mono">
      <span>{logRes.path}</span>
      {#if logRes.size !== undefined}
        <span>· {formatBytes(logRes.size)}</span>
      {/if}
      {#if logRes.updated_at}
        <span>· updated {relTime(logRes.updated_at)}</span>
      {/if}
    </div>
  {/if}

  {#if errorMsg}
    <AlertBanner variant="danger" role="alert">{errorMsg}</AlertBanner>
  {:else if loading && !logRes}
    <EmptyState title="Loading plugin logs…" />
  {:else}
    <pre class={CODE_PRE_CLS}>{renderedText}</pre>
  {/if}
</Card>
