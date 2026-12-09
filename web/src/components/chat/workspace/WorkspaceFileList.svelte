<script lang="ts">
  import { formatBytes, relTime } from "../../../lib/api";
  import { topicDotClass } from "../../../lib/chat/topics";
  import {
    classifyWorkspaceFile,
    formatWorkspaceSourceLabel,
    type WorkspaceFileItem,
    type WorkspaceTopicGroup,
  } from "../../../lib/chat/workspace";
  import type { JsonObject } from "../../../lib/decode";
  import Badge from "../../Badge.svelte";
  import WorkspaceFilePreview from "./WorkspaceFilePreview.svelte";
  import { fileUrlFor, kindTileClassFor, topicToneAttr } from "./workspaceHelpers";

  interface Props {
    activeChannel: string;
    focusedTopicID: string;
    viewMode: "by_topic" | "outputs" | "inputs";
    allCombinedCount: number;
    filteredCount: number;
    showSpills: boolean;
    spillCount: number;
    searchQuery: string;
    selectedTopic: string;
    topicGroups: WorkspaceTopicGroup[];
    flatItems: WorkspaceFileItem[];
    openPreviews: Record<string, string | true | null>;
    previewErrors: Record<string, string>;
    onSelectTopic: (topicId: string) => void;
    onFocusTopic?: (topicId: string) => void;
    onTogglePreview: (item: WorkspaceFileItem) => void;
    onDeleteFile: (item: WorkspaceFileItem) => void;
    onRunCleanup: (
      scope: string,
      extra: JsonObject,
      confirmTitle: string,
      confirmMsg: string,
    ) => void;
  }

  let {
    activeChannel,
    focusedTopicID,
    viewMode,
    allCombinedCount,
    filteredCount,
    showSpills,
    spillCount,
    searchQuery,
    selectedTopic,
    topicGroups,
    flatItems,
    openPreviews,
    previewErrors,
    onSelectTopic,
    onFocusTopic,
    onTogglePreview,
    onDeleteFile,
    onRunCleanup,
  }: Props = $props();
</script>

{#snippet fileRow(item: WorkspaceFileItem, showTopicPill: boolean)}
  {@const cls = classifyWorkspaceFile(item)}
  {@const url = fileUrlFor(activeChannel, item.path)}
  {@const deletable = !item.is_dir && (cls.direction === "in" || cls.direction === "out")}
  {@const srcText = formatWorkspaceSourceLabel(item.source)}
  {@const contextParts = [cls.folder, item.label].filter(Boolean)}
  {@const canInlinePreview = !item.is_dir && (cls.isTextPreviewable || cls.isImage)}
  {@const previewOpen = item.path in openPreviews}
  {@const previewVal = openPreviews[item.path]}
  {@const previewErr = previewErrors[item.path]}
  <div
    class={[
      "flex flex-col gap-2 px-2.5 py-2 rounded-[7px] border border-border bg-surface min-w-0",
      cls.direction === "out"
        ? "border-l-[3px] border-l-ok"
        : cls.direction === "in"
          ? "border-l-[3px] border-l-secondary"
          : "",
      cls.isSpill ? "border-l-[3px] border-l-dashed border-l-border-strong opacity-85" : "",
    ]
      .filter(Boolean)
      .join(" ")}
  >
    <div class="flex flex-wrap items-center justify-between gap-2.5 min-w-0">
      {#if cls.isImage}
        <img
          class="w-12 h-12 object-cover rounded-[4px] border border-border flex-none"
          src={`${url}&inline=1`}
          alt={cls.filename}
        />
      {:else}
        <div
          class={`w-11 h-11 rounded-[6px] flex items-center justify-center font-mono text-[11px] font-bold tracking-[0.04em] flex-none border border-border ${kindTileClassFor(cls.kind)}`}
        >
          {cls.tileText}
        </div>
      {/if}
      <div class="flex-auto min-w-0 wrap-anywhere break-words">
        <div class="flex flex-wrap items-center gap-1.5">
          <span class="font-semibold text-[13px] break-words" title={`/work/${item.path}`}>
            {cls.filename || item.path}
          </span>
          <Badge
            text={cls.direction === "out" ? "OUTPUT" : cls.direction === "in" ? "INPUT" : "WORK"}
            variant={cls.direction === "out" ? "ok" : cls.direction === "in" ? "info" : "neutral"}
          />
          {#if srcText}
            <Badge text={srcText} variant={cls.isSpill ? "neutral" : "info"} />
          {/if}
        </div>
        {#if contextParts.length > 0}
          <div class="wrap-anywhere text-xs text-text-soft">{contextParts.join(" · ")}</div>
        {/if}
        <div class="flex flex-wrap items-center gap-1.5 text-xs text-text-soft">
          <span>
            {item.is_dir
              ? "directory"
              : `${formatBytes(item.size_bytes)} · ${item.modified_at ? relTime(item.modified_at) : "saved"} · ${cls.kindLabel}`}
          </span>
          {#if showTopicPill && item.topic_id}
            <button
              type="button"
              class="max-w-[min(220px,100%)] truncate px-[7px] py-[1px] text-[11px] rounded-full border border-border-subtle bg-surface text-text-muted font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
              data-topic-tone={topicToneAttr(item.topic_id)}
              title={item.topic_title ? `Filter to topic: ${item.topic_title}` : "Filter to topic"}
              onclick={() => onSelectTopic(item.topic_id || "")}
            >
              {item.topic_slug ? `$${item.topic_slug}` : item.topic_title || item.topic_id}
            </button>
          {/if}
        </div>
      </div>
      {#if !item.is_dir}
        <div class="flex flex-wrap items-center gap-1.5 flex-none">
          {#if canInlinePreview}
            <button
              type="button"
              class="btn btn-sm"
              aria-pressed={previewOpen ? "true" : "false"}
              onclick={() => onTogglePreview(item)}
            >
              {previewOpen ? "Hide" : "Preview"}
            </button>
          {/if}
          {#if cls.isImage || cls.isPDF}
            <a class="btn btn-sm" href={`${url}&inline=1`} target="_blank" rel="noopener noreferrer">
              Open
            </a>
          {/if}
          <a class="btn btn-sm" href={url} download={cls.filename || "file"}>Download</a>
          {#if deletable}
            <button
              type="button"
              class="btn btn-sm"
              aria-label={`Delete ${item.path}`}
              onclick={() => onDeleteFile(item)}
            >
              ×
            </button>
          {/if}
        </div>
      {/if}
    </div>
    {#if previewOpen}
      <WorkspaceFilePreview
        isImage={cls.isImage}
        {url}
        filename={cls.filename}
        {previewErr}
        {previewVal}
      />
    {/if}
  </div>
{/snippet}

<div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 flex flex-col gap-3">
  {#if allCombinedCount === 0}
    <div class="text-text-soft text-xs">
      Sandbox /work/ is empty. Upload files or run a sandbox task to stage inputs and deliverables.
    </div>
  {:else if filteredCount === 0}
    <div class="text-text-soft text-xs">
      {!showSpills && spillCount > 0 && !searchQuery && !selectedTopic
        ? `Only ${spillCount} internal tool output spill(s) present. Click “Show tool spills” above to inspect them.`
        : "No files match the current filter."}
    </div>
  {:else if viewMode === "by_topic"}
    {#each topicGroups as g (g.key)}
      {@const isCurrent = Boolean(focusedTopicID && g.id && g.id === focusedTopicID)}
      {@const tone = g.id ? topicToneAttr(g.id) : undefined}
      {@const countParts = [
        g.outputs.length > 0 ? `${g.outputs.length} output${g.outputs.length === 1 ? "" : "s"}` : "",
        g.inputs.length > 0 ? `${g.inputs.length} input${g.inputs.length === 1 ? "" : "s"}` : "",
        g.other.length > 0 ? `${g.other.length} root` : "",
        formatBytes(g.totalBytes),
      ].filter(Boolean)}
      <section
        class={`flex flex-col gap-2.5 p-3 rounded-[8px] border bg-surface-alt ${tone && isCurrent ? "border-topic-accent border-l-[3.5px]" : tone ? "border-border border-l-[3.5px] border-l-topic-accent" : isCurrent ? "border-accent" : "border-border"}`}
        data-topic-tone={tone}
      >
        <div class="flex flex-wrap items-center justify-between gap-2 pb-2 border-b border-border">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0">
            {#if g.id}
              <span class={topicDotClass(g.attention_state || (g.status === "archived" ? "done" : "open"))}></span>
            {/if}
            <strong class="text-[14px] break-words">{g.title}</strong>
            {#if g.slug}
              <code class="inline-code text-xs">${g.slug}</code>
            {/if}
            {#if isCurrent}
              <Badge text="Current" variant="ok" />
            {/if}
            {#if g.status && g.status !== "ongoing"}
              <Badge text={g.status} variant="neutral" />
            {/if}
          </div>
          <div class="flex flex-wrap items-center gap-1.5">
            <span class="text-xs text-text-soft">{countParts.join(" · ")}</span>
            {#if g.id && onFocusTopic}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => onFocusTopic?.(g.id)}
              >
                Open in chat
              </button>
            {/if}
            {#if g.id}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() =>
                  onRunCleanup(
                    "topic",
                    { topic_id: g.id },
                    "Clear Topic Files",
                    `Delete all workspace files tied to “${g.title}”?`,
                  )}
              >
                Clear
              </button>
            {/if}
          </div>
        </div>

        <div class="flex flex-col gap-1.5 min-w-0">
          {#if g.outputs.length > 0}
            <div class="font-semibold uppercase tracking-[0.03em] mt-0.5 text-xs text-text-soft">
              Outputs — deliverables &amp; generated files ({g.outputs.length})
            </div>
            <div class="flex flex-col gap-1.5">
              {#each g.outputs as item (item.path)}
                {@render fileRow(item, false)}
              {/each}
            </div>
          {/if}
          {#if g.inputs.length > 0}
            <div class="font-semibold uppercase tracking-[0.03em] mt-0.5 text-xs text-text-soft">
              Inputs — uploads &amp; staged files ({g.inputs.length})
            </div>
            <div class="flex flex-col gap-1.5">
              {#each g.inputs as item (item.path)}
                {@render fileRow(item, false)}
              {/each}
            </div>
          {/if}
          {#if g.other.length > 0}
            <div class="font-semibold uppercase tracking-[0.03em] mt-0.5 text-xs text-text-soft">
              Workspace Root ({g.other.length})
            </div>
            <div class="flex flex-col gap-1.5">
              {#each g.other as item (item.path)}
                {@render fileRow(item, false)}
              {/each}
            </div>
          {/if}
        </div>
      </section>
    {/each}
  {:else}
    {#if flatItems.length === 0}
      <div class="text-text-soft text-xs">
        No {viewMode === "outputs" ? "output" : "input"} files match the current filter.
      </div>
    {:else}
      <div class="flex flex-col gap-1.5">
        {#each flatItems as item (item.path)}
          {@render fileRow(item, true)}
        {/each}
      </div>
    {/if}
  {/if}
</div>
