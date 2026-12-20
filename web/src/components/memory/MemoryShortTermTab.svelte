<script lang="ts">
  import { onMount } from "svelte";
  import { api, relTime } from "../../lib/api";
  import {
    compactTopicNow,
    discardCompactionCandidate,
    fetchMemoryExtractions,
    fetchTopicCompactions,
    type MemoryExtractionJob,
    type RecallHit,
    searchTranscriptRecall,
    setExtractionStatus,
    type TopicCompaction,
  } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import { EMPTY_BOX_CLS, TABLE_CLS, TABLE_TD_CLS, TABLE_TH_CLS, TABLE_WRAP_CLS, TBODY_CLS, THEAD_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    onPendingChange?: (count: number) => void;
    onRefresh: () => Promise<void>;
  }

  let { onPendingChange, onRefresh }: Props = $props();

  let compactions = $state<TopicCompaction[]>([]);
  let extractions = $state<MemoryExtractionJob[]>([]);
  let incognitoCount = $state(0);
  let loading = $state(true);
  let recallQ = $state("");
  let recallChannel = $state("");
  let recallHits = $state<RecallHit[]>([]);
  let recalling = $state(false);
  let compactTopicID = $state("");
  let busyID = $state("");

  async function loadShortTerm() {
    loading = true;

    try {
      const [comps, exts, topicsRes] = await Promise.all([
        fetchTopicCompactions(),
        fetchMemoryExtractions(),
        api<{ topics?: Array<{ incognito?: boolean }> }>("GET", "/v1/assistant/topics?include_closed=1").catch(() => ({ topics: [] })),
      ]);

      compactions = comps;
      extractions = exts.extractions;
      incognitoCount = (topicsRes.topics || []).filter((t) => Boolean(t.incognito)).length;
      onPendingChange?.(exts.pending);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to load short-term state", "error");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void loadShortTerm();
  });

  async function handleCompactNow(topicId: string) {
    const clean = topicId.trim();

    if (!clean || busyID) {
      return;
    }

    busyID = `cmp:${clean}`;

    try {
      await compactTopicNow(clean);
      appStore.toast(`Compacted topic ${clean}`, "ok");
      await loadShortTerm();
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Compaction failed", "error");
    } finally {
      busyID = "";
    }
  }

  async function handleDiscard(id: string) {
    busyID = `disc:${id}`;

    try {
      await discardCompactionCandidate(id);
      appStore.toast("Discarded compaction candidate", "ok");
      await loadShortTerm();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Discard failed", "error");
    } finally {
      busyID = "";
    }
  }

  async function handleExtractionStatus(id: number, status: "queued" | "skipped") {
    busyID = `ext:${id}`;

    try {
      await setExtractionStatus(id, status);
      appStore.toast(`Extraction #${id} -> ${status}`, "ok");
      await loadShortTerm();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Update failed", "error");
    } finally {
      busyID = "";
    }
  }

  async function runRecall(ev?: SubmitEvent) {
    ev?.preventDefault();

    if (!recallQ.trim()) {
      recallHits = [];

      return;
    }

    recalling = true;

    try {
      recallHits = await searchTranscriptRecall(recallQ, recallChannel, true);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Recall search failed", "error");
    } finally {
      recalling = false;
    }
  }
</script>

<div class="grid gap-4">
  <Section title="Topic Compactions">
    <div class="flex flex-wrap items-center justify-between gap-2 mb-3">
      <div class="flex flex-wrap items-center gap-2">
        <input
          type="text"
          class="min-w-[200px]"
          placeholder="Topic ID to compact now…"
          aria-label="Topic ID to compact"
          bind:value={compactTopicID}
        />
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={!compactTopicID.trim() || Boolean(busyID)}
          onclick={() => void handleCompactNow(compactTopicID)}
        >
          Compact Now
        </button>
      </div>
      <Badge text={`Incognito Topics: ${incognitoCount}`} variant={incognitoCount > 0 ? "info" : "neutral"} />
    </div>

    {#if loading && compactions.length === 0}
      <div class={EMPTY_BOX_CLS}>Loading compactions…</div>
    {:else if compactions.length === 0}
      <div class={EMPTY_BOX_CLS}>No topic compactions recorded yet.</div>
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Topic</th>
              <th class={TABLE_TH_CLS}>Status / Origin</th>
              <th class={TABLE_TH_CLS}>Cut &amp; Tokens</th>
              <th class={TABLE_TH_CLS}>Actions</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each compactions as c (c.id)}
              <tr>
                <td data-label="Topic" class={TABLE_TD_CLS}>
                  <div class="font-mono text-xs">{c.topic_id}</div>
                  <div class="text-xs text-text-soft">{`#${c.channel_id} · ${relTime(c.created_at)}`}</div>
                </td>
                <td data-label="Status" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap gap-1.5">
                    <Badge text={c.status} variant={c.status === "adopted" ? "ok" : c.status === "candidate" ? "warn" : "neutral"} />
                    <Badge text={c.origin} variant="neutral" />
                  </div>
                </td>
                <td data-label="Tokens" class={`${TABLE_TD_CLS} font-mono text-xs`}>
                  {`msg ${c.from_msg_id}..${c.through_msg_id} (${c.source_tokens} -> ${c.summary_tokens} tok)`}
                </td>
                <td data-label="Actions" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap gap-1.5">
                    <button type="button" class="btn btn-sm" disabled={Boolean(busyID)} onclick={() => void handleCompactNow(c.topic_id)}>
                      Compact Now
                    </button>
                    {#if c.status === "candidate"}
                      <button type="button" class="btn btn-sm btn-danger" disabled={Boolean(busyID)} onclick={() => void handleDiscard(c.id)}>
                        Discard Candidate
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

  <Section title="Memory Extraction Queue">
    {#if extractions.length === 0}
      <div class={EMPTY_BOX_CLS}>Extraction queue is empty.</div>
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Job</th>
              <th class={TABLE_TH_CLS}>Status</th>
              <th class={TABLE_TH_CLS}>Range / Output</th>
              <th class={TABLE_TH_CLS}>Actions</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each extractions as job (job.id)}
              <tr>
                <td data-label="Job" class={TABLE_TD_CLS}>
                  <div class="font-mono text-xs">{`#${job.id} · ${job.topic_id}`}</div>
                  <div class="text-xs text-text-soft">{`${job.trigger_kind} · ${relTime(job.updated_at)}`}</div>
                </td>
                <td data-label="Status" class={TABLE_TD_CLS}>
                  <Badge text={job.status} variant={job.status === "done" ? "ok" : job.status === "failed" ? "danger" : "info"} />
                </td>
                <td data-label="Range" class={`${TABLE_TD_CLS} text-xs`}>
                  <div>{`msg ${job.after_msg_id}..${job.through_msg_id} · extracted ${job.extracted_count}`}</div>
                  {#if job.last_error}
                    <div class="text-danger-text">{job.last_error}</div>
                  {/if}
                </td>
                <td data-label="Actions" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap gap-1.5">
                    {#if job.status === "failed" || job.status === "skipped"}
                      <button type="button" class="btn btn-sm" onclick={() => void handleExtractionStatus(job.id, "queued")}>Retry</button>
                    {/if}
                    {#if job.status === "queued" || job.status === "failed"}
                      <button type="button" class="btn btn-sm" onclick={() => void handleExtractionStatus(job.id, "skipped")}>Skip</button>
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

  <Section title="Transcript Recall FTS Sandbox">
    <Card className="grid gap-3">
      <form class="flex flex-wrap items-center gap-2" onsubmit={runRecall}>
        <input
          type="search"
          class="flex-[1_1_220px] min-w-0"
          aria-label="Recall search query"
          placeholder="Search non-incognito chat transcripts…"
          bind:value={recallQ}
        />
        <input
          type="text"
          class="w-[150px]"
          aria-label="Channel filter"
          placeholder="channel (optional)"
          bind:value={recallChannel}
        />
        <button type="submit" class="btn btn-sm btn-primary" disabled={recalling}>
          {recalling ? "Searching…" : "Search Recall"}
        </button>
      </form>
      {#if recallHits.length > 0}
        <div class="grid gap-2">
          {#each recallHits as hit (`${hit.topic_id}:${hit.message_id}`)}
            <div class="border border-border-subtle rounded-[8px] px-3 py-2 bg-surface-alt grid gap-1">
              <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span class="font-mono text-text-soft">{`#${hit.channel_id} · ${hit.topic_title || hit.topic_id} · msg ${hit.message_id}`}</span>
                <button
                  type="button"
                  class="btn btn-sm btn-ghost"
                  onclick={() => appStore.navigate(`#chat/${encodeURIComponent(hit.channel_id)}?topic=${encodeURIComponent(hit.topic_id)}&msg=${hit.message_id}`)}
                >
                  Open
                </button>
              </div>
              <div class="text-xs whitespace-pre-wrap break-words">{hit.snippet}</div>
            </div>
          {/each}
        </div>
      {/if}
    </Card>
  </Section>
</div>
