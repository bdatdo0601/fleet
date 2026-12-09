<script lang="ts">
  import { formatBytes } from "../../../lib/api";
  import type { WorkspaceTopicSummary } from "../../../lib/chat/workspace";
  import type { JsonObject } from "../../../lib/decode";
  import { chipCls } from "../../../lib/uiClasses";
  import Badge from "../../Badge.svelte";

  interface Props {
    activeChannel: string;
    focusedTopicID: string;
    allOutCount: number;
    allInCount: number;
    nonSpillInCount: number;
    allCombinedCount: number;
    spillCount: number;
    totalBytes: number;
    retentionDays: number;
    topics: WorkspaceTopicSummary[];
    unassignedCount: number;
    viewMode: "by_topic" | "outputs" | "inputs";
    selectedTopic: string;
    searchQuery: string;
    showSpills: boolean;
    uploading: boolean;
    onUploadClick: () => void;
    onRunCleanup: (
      scope: string,
      extra?: JsonObject,
      confirmTitle?: string,
      confirmMsg?: string,
    ) => void;
    onResetVM: () => void;
  }

  let {
    activeChannel,
    focusedTopicID,
    allOutCount,
    allInCount,
    nonSpillInCount,
    allCombinedCount,
    spillCount,
    totalBytes,
    retentionDays,
    topics,
    unassignedCount,
    viewMode = $bindable(),
    selectedTopic = $bindable(),
    searchQuery = $bindable(),
    showSpills = $bindable(),
    uploading,
    onUploadClick,
    onRunCleanup,
    onResetVM,
  }: Props = $props();
</script>

<div class="flex-none px-4 py-3 border-b border-border bg-surface flex flex-col gap-1.5 min-w-0">
  <div class="flex flex-wrap items-center gap-1.5">
    <Badge
      text={`${allOutCount} output${allOutCount === 1 ? "" : "s"}`}
      variant={allOutCount > 0 ? "ok" : "neutral"}
    />
    <Badge
      text={`${nonSpillInCount} input${nonSpillInCount === 1 ? "" : "s"}`}
      variant={nonSpillInCount > 0 ? "info" : "neutral"}
    />
    {#if spillCount > 0}
      <Badge
        text={`${spillCount} tool spill${spillCount === 1 ? "" : "s"}`}
        variant="neutral"
      />
    {/if}
    <Badge text={formatBytes(totalBytes)} variant="neutral" />
    <Badge
      text={retentionDays > 0 ? `Auto-cleanup: ${retentionDays}d` : "Auto-cleanup: Off"}
      variant={retentionDays > 0 ? "neutral" : "warn"}
    />
  </div>

  {#if focusedTopicID && selectedTopic === focusedTopicID}
    {@const curMeta = topics.find((t) => t.id === focusedTopicID)}
    <div
      class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-[6px] bg-accent-soft text-text text-xs"
    >
      <span>
        Showing files for current topic{curMeta?.title ? ` (“${curMeta.title}”)` : ""}.
      </span>
      <button type="button" class="btn btn-sm" onclick={() => (selectedTopic = "")}>
        Show all topics
      </button>
    </div>
  {/if}

  <div
    class="flex flex-wrap items-center gap-2 [&_select]:min-w-[160px] [&_select]:max-w-[260px] [&_select]:flex-[1_1_160px]"
  >
    <fieldset
      class="inline-flex items-center p-[3px] rounded-[10px] border border-border-subtle bg-surface-alt gap-0.5"
      aria-label="Workspace view"
    >
      <button
        type="button"
        class={`border-0 font-[inherit] text-xs px-[11px] py-[5px] rounded-[7px] cursor-pointer transition-[background-color,color,box-shadow] duration-150 ${viewMode === "by_topic" ? "bg-surface text-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
        aria-pressed={viewMode === "by_topic" ? "true" : "false"}
        onclick={() => (viewMode = "by_topic")}
      >
        By Topic
      </button>
      <button
        type="button"
        class={`border-0 font-[inherit] text-xs px-[11px] py-[5px] rounded-[7px] cursor-pointer transition-[background-color,color,box-shadow] duration-150 ${viewMode === "outputs" ? "bg-surface text-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
        aria-pressed={viewMode === "outputs" ? "true" : "false"}
        onclick={() => (viewMode = "outputs")}
      >
        Outputs ({allOutCount})
      </button>
      <button
        type="button"
        class={`border-0 font-[inherit] text-xs px-[11px] py-[5px] rounded-[7px] cursor-pointer transition-[background-color,color,box-shadow] duration-150 ${viewMode === "inputs" ? "bg-surface text-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
        aria-pressed={viewMode === "inputs" ? "true" : "false"}
        onclick={() => (viewMode = "inputs")}
      >
        Inputs ({allInCount})
      </button>
    </fieldset>

    <select aria-label="Filter by topic" bind:value={selectedTopic}>
      <option value="">All topics ({allCombinedCount})</option>
      {#each topics as t (t.id)}
        {@const curMark = focusedTopicID && t.id === focusedTopicID ? " (current)" : ""}
        {@const slugPart = t.slug ? `$${t.slug} · ` : ""}
        <option value={t.id}>{slugPart}{t.title || t.id}{curMark} ({t.count})</option>
      {/each}
      {#if unassignedCount > 0}
        <option value="__unassigned__">Unassigned ({unassignedCount})</option>
      {/if}
    </select>

    <input
      type="search"
      class="min-w-[160px] max-w-[260px] flex-[1_1_160px]"
      placeholder="Search files, topics, tools…"
      aria-label="Search workspace files"
      bind:value={searchQuery}
    />

    {#if spillCount > 0}
      <button
        type="button"
        class={chipCls(showSpills)}
        onclick={() => (showSpills = !showSpills)}
      >
        {showSpills ? "Hide" : "Show"} tool spills ({spillCount})
      </button>
    {/if}
  </div>

  <div class="flex flex-wrap items-center gap-1.5">
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={uploading}
      onclick={onUploadClick}
    >
      {uploading ? "Uploading…" : "Upload to /work/in/"}
    </button>
    {#if retentionDays > 0}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() => onRunCleanup("stale", { older_than_days: retentionDays })}
      >
        Clean Stale ({retentionDays}d+)
      </button>
    {/if}
    {#if selectedTopic && selectedTopic !== "__unassigned__"}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() =>
          onRunCleanup(
            "topic",
            { topic_id: selectedTopic },
            "Clear Topic Files",
            "Delete all /work/in/ and /work/out/ files linked to this topic?",
          )}
      >
        Clear Topic Files
      </button>
    {/if}
    {#if !selectedTopic && allOutCount > 0}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() =>
          onRunCleanup(
            "out",
            {},
            "Clear Outputs",
            `Delete all ${allOutCount} file(s) in /work/out/ for #${activeChannel}?`,
          )}
      >
        Clear Outputs
      </button>
    {/if}
    {#if !selectedTopic && allInCount > 0}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() =>
          onRunCleanup(
            "in",
            {},
            "Clear Inputs",
            `Delete all ${allInCount} staged file(s) in /work/in/ for #${activeChannel}?`,
          )}
      >
        Clear Inputs
      </button>
    {/if}
    <button type="button" class="btn btn-sm" onclick={onResetVM}>Reset VM</button>
  </div>
</div>
