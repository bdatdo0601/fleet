<script lang="ts">
  import { onMount } from "svelte";
  import { api, formatBytes, relTime } from "../../lib/api";
  import { type TopicRecord, topicDotClass } from "../../lib/chat/topics";
  import {
    type ClassifiedWorkspaceItem,
    type ClassifiedWorkspaceListing,
    classifyWorkspaceListing,
    collectWorkspaceTopics,
    fetchWorkspaceFilePreview,
    filterWorkspaceItems,
    groupWorkspaceByTopic,
    kindTileClassFor,
    topicToneAttr,
    uploadSingleWorkspaceFile,
    type WorkspaceListing,
    workspaceFileUrl,
  } from "../../lib/chat/workspace";
  import { isString, type JsonObject, readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { chipCls } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";

  interface Props {
    activeChannel: string;
    focusedTopicID?: string;
    channelTopics?: TopicRecord[];
    fileInput?: HTMLInputElement | null;
    signal?: AbortSignal | null;
    initialListing?: WorkspaceListing;
    onMutated?: () => void;
    onFocusTopic?: (topicID: string) => void;
  }

  let {
    activeChannel,
    focusedTopicID = "",
    channelTopics = [],
    fileInput = null,
    signal = null,
    initialListing = undefined,
    onMutated = undefined,
    onFocusTopic = undefined,
  }: Props = $props();

  let loading = $state(true);
  let loadError = $state("");
  let loaded = $state<ClassifiedWorkspaceListing | null>(null);
  let viewMode = $state<"by_topic" | "outputs" | "inputs">("by_topic");
  let selectedTopic = $state("");
  let initialTopicPicked = $state(false);
  let searchQuery = $state("");
  let showSpills = $state(false);
  let spillsInitialized = $state(false);
  let uploading = $state(false);
  let openPreviews = $state<Record<string, string | true | null>>({});
  let previewErrors = $state<Record<string, string>>({});
  let internalFileInput = $state<HTMLInputElement | null>(null);

  const allCombined = $derived(loaded?.allCombined ?? []);
  const topicInfo = $derived(collectWorkspaceTopics(allCombined, channelTopics));

  const filteredAll = $derived(
    filterWorkspaceItems(allCombined, {
      topicFilter: selectedTopic,
      query: searchQuery,
      includeSpills: showSpills,
    }),
  );

  const topicGroups = $derived(
    viewMode === "by_topic"
      ? groupWorkspaceByTopic(filteredAll, { focusedTopicID, channelTopics })
      : [],
  );

  const flatItems = $derived(
    viewMode === "by_topic"
      ? []
      : filteredAll.filter((it) => it.cls.direction === (viewMode === "outputs" ? "out" : "in")),
  );

  function omitKey<T>(rec: Record<string, T>, key: string) {
    const out: Record<string, T> = {};

    for (const [k, v] of Object.entries(rec)) {
      if (k !== key) {
        out[k] = v;
      }
    }

    return out;
  }

  function applyListing(data: WorkspaceListing | null) {
    if (!data) {
      loaded = null;

      return;
    }

    const next = classifyWorkspaceListing(data);
    loaded = next;

    if (!spillsInitialized) {
      showSpills = next.allCombined.length - next.spillCount === 0 && next.spillCount > 0;
      spillsInitialized = true;
    }

    const hasTopic = (id: string) => next.allCombined.some((it) => it.topic_id === id);

    if (!initialTopicPicked) {
      initialTopicPicked = true;

      if (focusedTopicID && hasTopic(focusedTopicID)) {
        selectedTopic = focusedTopicID;
      }
    }

    if (selectedTopic && selectedTopic !== "__unassigned__" && !hasTopic(selectedTopic)) {
      selectedTopic = "";
    }
  }

  async function loadWorkspace() {
    loading = loaded === null;
    loadError = "";

    try {
      const res = await api<WorkspaceListing>(
        "GET",
        `/v1/assistant/sandbox/files?channel=${encodeURIComponent(activeChannel)}`,
        undefined,
        signal ? { signal } : {},
      );

      applyListing(res);
    } catch (err) {
      if (err instanceof Error && err.name === "AbortError") {
        return;
      }

      loadError = readErrorMessage(err, "Failed loading workspace");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    if (initialListing !== undefined) {
      applyListing(initialListing);
      loading = false;

      return;
    }

    void loadWorkspace();
  });

  async function togglePreview(item: ClassifiedWorkspaceItem) {
    if (item.path in openPreviews) {
      openPreviews = omitKey(openPreviews, item.path);

      return;
    }

    if (item.cls.isImage) {
      openPreviews = { ...openPreviews, [item.path]: true };

      return;
    }

    openPreviews = { ...openPreviews, [item.path]: null };
    previewErrors = omitKey(previewErrors, item.path);

    try {
      const text = await fetchWorkspaceFilePreview(activeChannel, item.path, signal);

      if (item.path in openPreviews) {
        openPreviews = { ...openPreviews, [item.path]: text };
      }
    } catch (err) {
      previewErrors = {
        ...previewErrors,
        [item.path]: readErrorMessage(err, "Preview failed"),
      };
    }
  }

  async function deleteFile(item: ClassifiedWorkspaceItem) {
    try {
      await api("DELETE", workspaceFileUrl(activeChannel, item.path));
      openPreviews = omitKey(openPreviews, item.path);
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Delete failed"), "error");
    }
  }

  async function runCleanup(scope: string, extra: JsonObject = {}, confirmTitle = "", confirmMsg = "") {
    if (confirmTitle && !(await appStore.confirmDialog(confirmTitle, confirmMsg, "Clean Up", true))) {
      return;
    }

    try {
      const res = await api<{ removed_files?: number; removed_bytes?: number }>(
        "POST",
        "/v1/assistant/sandbox/cleanup",
        { channel: activeChannel, scope, ...extra },
      );

      const count = Number(res?.removed_files) || 0;
      const freed = formatBytes(Number(res?.removed_bytes) || 0);
      appStore.toast(
        count > 0 ? `Removed ${count} file${count === 1 ? "" : "s"} (${freed})` : "Workspace is already clean",
        "ok",
      );
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Cleanup failed"), "error");
    }
  }

  async function resetVM() {
    const ok = await appStore.confirmDialog(
      "Reset Sandbox",
      `Stop & reset sandbox micro-VM for #${activeChannel}? (Clears /work/out/)`,
      "Reset",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/assistant/sandbox/reset", { channel: activeChannel, clear_output: true });
      appStore.toast("Sandbox reset", "ok");
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Reset failed"), "error");
    }
  }

  async function handleInternalFileSelect(ev: Event) {
    if (!(ev.currentTarget instanceof HTMLInputElement)) {
      return;
    }

    const input = ev.currentTarget;
    const files = Array.from(input.files || []);

    if (files.length === 0) {
      return;
    }

    uploading = true;

    try {
      for (const file of files) {
        await uploadSingleWorkspaceFile(activeChannel, focusedTopicID, file, signal);
      }

      appStore.toast(`Uploaded ${files.length} file${files.length === 1 ? "" : "s"} to /work/in/`, "ok");
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      if (!(err instanceof Error && err.name === "AbortError")) {
        appStore.toast(readErrorMessage(err, "Upload failed"), "error");
      }
    } finally {
      uploading = false;
      input.value = "";
    }
  }

  const segBtnCls = (active: boolean) =>
    `border-0 font-[inherit] text-xs px-[11px] py-[5px] rounded-[7px] cursor-pointer transition-[background-color,color,box-shadow] duration-150 ${active ? "bg-surface text-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`;
</script>

{#snippet fileRow(item: ClassifiedWorkspaceItem, showTopicPill: boolean)}
  {@const cls = item.cls}
  {@const url = workspaceFileUrl(activeChannel, item.path)}
  {@const deletable = !item.is_dir && (cls.direction === "in" || cls.direction === "out")}
  {@const contextParts = [cls.folder, item.label].filter(Boolean)}
  {@const previewOpen = item.path in openPreviews}
  {@const previewVal = openPreviews[item.path]}
  {@const previewErr = previewErrors[item.path]}
  <div
    class={[
      "flex flex-col gap-2 px-2.5 py-2 rounded-[7px] border border-border bg-surface min-w-0",
      cls.direction === "out" ? "border-l-[3px] border-l-ok" : cls.direction === "in" ? "border-l-[3px] border-l-secondary" : "",
      cls.isSpill ? "border-l-[3px] border-l-dashed border-l-border-strong opacity-85" : "",
    ].filter(Boolean).join(" ")}
  >
    <div class="flex flex-wrap items-center justify-between gap-2.5 min-w-0">
      {#if cls.isImage}
        <img class="w-12 h-12 object-cover rounded-[4px] border border-border flex-none" src={`${url}&inline=1`} alt={cls.filename} />
      {:else}
        <div class={`w-11 h-11 rounded-[6px] flex items-center justify-center font-mono text-[11px] font-bold tracking-[0.04em] flex-none border border-border ${kindTileClassFor(cls.kind)}`}>
          {cls.tileText}
        </div>
      {/if}
      <div class="flex-auto min-w-0 wrap-anywhere break-words">
        <div class="flex flex-wrap items-center gap-1.5">
          <span class="font-semibold text-[13px] break-words" title={`/work/${item.path}`}>{cls.filename || item.path}</span>
          <Badge text={cls.direction === "out" ? "OUTPUT" : cls.direction === "in" ? "INPUT" : "WORK"} variant={cls.direction === "out" ? "ok" : cls.direction === "in" ? "info" : "neutral"} />
          {#if cls.sourceLabel}
            <Badge text={cls.sourceLabel} variant={cls.isSpill ? "neutral" : "info"} />
          {/if}
        </div>
        {#if contextParts.length > 0}
          <div class="wrap-anywhere text-xs text-text-soft">{contextParts.join(" · ")}</div>
        {/if}
        <div class="flex flex-wrap items-center gap-1.5 text-xs text-text-soft">
          <span>{item.is_dir ? "directory" : `${formatBytes(item.size_bytes)} · ${item.modified_at ? relTime(item.modified_at) : "saved"} · ${cls.kindLabel}`}</span>
          {#if showTopicPill && item.topic_id}
            <button
              type="button"
              class="max-w-[min(220px,100%)] truncate px-[7px] py-[1px] text-[11px] rounded-full border border-border-subtle bg-surface text-text-muted font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
              data-topic-tone={topicToneAttr(item.topic_id)}
              title={item.topic_title ? `Filter to topic: ${item.topic_title}` : "Filter to topic"}
              onclick={() => { selectedTopic = item.topic_id || ""; }}
            >
              {item.topic_slug ? `$${item.topic_slug}` : item.topic_title || item.topic_id}
            </button>
          {/if}
        </div>
      </div>
      {#if !item.is_dir}
        <div class="flex flex-wrap items-center gap-1.5 flex-none">
          {#if cls.isTextPreviewable || cls.isImage}
            <button type="button" class="btn btn-sm" aria-pressed={previewOpen ? "true" : "false"} onclick={() => void togglePreview(item)}>
              {previewOpen ? "Hide" : "Preview"}
            </button>
          {/if}
          {#if cls.isImage || cls.isPDF}
            <a class="btn btn-sm" href={`${url}&inline=1`} target="_blank" rel="noopener noreferrer">Open</a>
          {/if}
          <a class="btn btn-sm" href={url} download={cls.filename || "file"}>Download</a>
          {#if deletable}
            <button type="button" class="btn btn-sm" aria-label={`Delete ${item.path}`} onclick={() => void deleteFile(item)}>×</button>
          {/if}
        </div>
      {/if}
    </div>
    {#if previewOpen}
      <div class="border-t border-border pt-2">
        {#if cls.isImage}
          <img class="block max-w-full max-h-[320px] rounded-[6px] border border-border" src={`${url}&inline=1`} alt={cls.filename} />
        {:else if previewErr}
          <div class="text-text-soft text-xs">Preview error: {previewErr}</div>
        {:else if isString(previewVal)}
          <pre class="m-0 px-2.5 py-2 rounded-[6px] bg-code-bg border border-border font-mono text-xs leading-[1.45] max-h-[240px] overflow-auto whitespace-pre-wrap break-words">{previewVal || "(empty file)"}</pre>
        {:else}
          <div class="text-text-soft text-xs">Loading preview…</div>
        {/if}
      </div>
    {/if}
  </div>
{/snippet}

{#snippet fileGroupSection(label: string, items: ClassifiedWorkspaceItem[])}
  {#if items.length > 0}
    <div class="font-semibold uppercase tracking-[0.03em] mt-0.5 text-xs text-text-soft">{label} ({items.length})</div>
    <div class="flex flex-col gap-1.5">
      {#each items as item (item.path)}
        {@render fileRow(item, false)}
      {/each}
    </div>
  {/if}
{/snippet}

<div class="flex flex-col h-full min-h-0">
  {#if loading}
    <div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 text-text-soft text-xs">Loading /work workspace…</div>
  {:else if loadError}
    <div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 text-text-soft text-xs">{loadError}</div>
  {:else if loaded}
    <input bind:this={internalFileInput} type="file" multiple class="hidden" onchange={(ev) => void handleInternalFileSelect(ev)} />

    <div class="flex-none px-4 py-3 border-b border-border bg-surface flex flex-col gap-1.5 min-w-0">
      <div class="flex flex-wrap items-center gap-1.5">
        <Badge text={`${loaded.outCount} output${loaded.outCount === 1 ? "" : "s"}`} variant={loaded.outCount > 0 ? "ok" : "neutral"} />
        <Badge text={`${loaded.nonSpillInCount} input${loaded.nonSpillInCount === 1 ? "" : "s"}`} variant={loaded.nonSpillInCount > 0 ? "info" : "neutral"} />
        {#if loaded.spillCount > 0}
          <Badge text={`${loaded.spillCount} tool spill${loaded.spillCount === 1 ? "" : "s"}`} variant="neutral" />
        {/if}
        <Badge text={formatBytes(loaded.totalBytes)} variant="neutral" />
        <Badge text={loaded.retentionDays > 0 ? `Auto-cleanup: ${loaded.retentionDays}d` : "Auto-cleanup: Off"} variant={loaded.retentionDays > 0 ? "neutral" : "warn"} />
      </div>

      {#if focusedTopicID && selectedTopic === focusedTopicID}
        {@const curMeta = topicInfo.topics.find((t) => t.id === focusedTopicID)}
        <div class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-[6px] bg-accent-soft text-text text-xs">
          <span>Showing files for current topic{curMeta?.title ? ` (“${curMeta.title}”)` : ""}.</span>
          <button type="button" class="btn btn-sm" onclick={() => { selectedTopic = ""; }}>Show all topics</button>
        </div>
      {/if}

      <div class="flex flex-wrap items-center gap-2 [&_select]:min-w-[160px] [&_select]:max-w-[260px] [&_select]:flex-[1_1_160px]">
        <fieldset class="inline-flex items-center p-[3px] rounded-[10px] border border-border-subtle bg-surface-alt gap-0.5" aria-label="Workspace view">
          <button type="button" class={segBtnCls(viewMode === "by_topic")} aria-pressed={viewMode === "by_topic" ? "true" : "false"} onclick={() => { viewMode = "by_topic"; }}>By Topic</button>
          <button type="button" class={segBtnCls(viewMode === "outputs")} aria-pressed={viewMode === "outputs" ? "true" : "false"} onclick={() => { viewMode = "outputs"; }}>Outputs ({loaded.outCount})</button>
          <button type="button" class={segBtnCls(viewMode === "inputs")} aria-pressed={viewMode === "inputs" ? "true" : "false"} onclick={() => { viewMode = "inputs"; }}>Inputs ({loaded.inCount})</button>
        </fieldset>

        <select aria-label="Filter by topic" bind:value={selectedTopic}>
          <option value="">All topics ({allCombined.length})</option>
          {#each topicInfo.topics as t (t.id)}
            <option value={t.id}>{t.slug ? `$${t.slug} · ` : ""}{t.title || t.id}{focusedTopicID && t.id === focusedTopicID ? " (current)" : ""} ({t.count})</option>
          {/each}
          {#if topicInfo.unassignedCount > 0}
            <option value="__unassigned__">Unassigned ({topicInfo.unassignedCount})</option>
          {/if}
        </select>

        <input type="search" class="min-w-[160px] max-w-[260px] flex-[1_1_160px]" placeholder="Search files, topics, tools…" aria-label="Search workspace files" bind:value={searchQuery} />

        {#if loaded.spillCount > 0}
          <button type="button" class={chipCls(showSpills)} onclick={() => { showSpills = !showSpills; }}>
            {showSpills ? "Hide" : "Show"} tool spills ({loaded.spillCount})
          </button>
        {/if}
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm btn-primary" disabled={uploading} onclick={() => (fileInput ?? internalFileInput)?.click()}>
          {uploading ? "Uploading…" : "Upload to /work/in/"}
        </button>
        {#if loaded.retentionDays > 0}
          {@const days = loaded.retentionDays}
          <button type="button" class="btn btn-sm" onclick={() => void runCleanup("stale", { older_than_days: days })}>
            Clean Stale ({days}d+)
          </button>
        {/if}
        {#if selectedTopic && selectedTopic !== "__unassigned__"}
          <button type="button" class="btn btn-sm" onclick={() => void runCleanup("topic", { topic_id: selectedTopic }, "Clear Topic Files", "Delete all /work/in/ and /work/out/ files linked to this topic?")}>
            Clear Topic Files
          </button>
        {/if}
        {#if !selectedTopic && loaded.outCount > 0}
          {@const outCnt = loaded.outCount}
          <button type="button" class="btn btn-sm" onclick={() => void runCleanup("out", {}, "Clear Outputs", `Delete all ${outCnt} file(s) in /work/out/ for #${activeChannel}?`)}>
            Clear Outputs
          </button>
        {/if}
        {#if !selectedTopic && loaded.inCount > 0}
          {@const inCnt = loaded.inCount}
          <button type="button" class="btn btn-sm" onclick={() => void runCleanup("in", {}, "Clear Inputs", `Delete all ${inCnt} staged file(s) in /work/in/ for #${activeChannel}?`)}>
            Clear Inputs
          </button>
        {/if}
        <button type="button" class="btn btn-sm" onclick={() => void resetVM()}>Reset VM</button>
      </div>
    </div>

    <div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 flex flex-col gap-3">
      {#if allCombined.length === 0}
        <div class="text-text-soft text-xs">Sandbox /work/ is empty. Upload files or run a sandbox task to stage inputs and deliverables.</div>
      {:else if filteredAll.length === 0}
        <div class="text-text-soft text-xs">
          {!showSpills && loaded.spillCount > 0 && !searchQuery && !selectedTopic
            ? `Only ${loaded.spillCount} internal tool output spill(s) present. Click “Show tool spills” above to inspect them.`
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
                {#if g.slug}<code class="inline-code text-xs">${g.slug}</code>{/if}
                {#if isCurrent}<Badge text="Current" variant="ok" />{/if}
                {#if g.status && g.status !== "ongoing"}<Badge text={g.status} variant="neutral" />{/if}
              </div>
              <div class="flex flex-wrap items-center gap-1.5">
                <span class="text-xs text-text-soft">{countParts.join(" · ")}</span>
                {#if g.id && onFocusTopic}
                  <button type="button" class="btn btn-sm" onclick={() => onFocusTopic?.(g.id)}>Open in chat</button>
                {/if}
                {#if g.id}
                  <button type="button" class="btn btn-sm" onclick={() => void runCleanup("topic", { topic_id: g.id }, "Clear Topic Files", `Delete all workspace files tied to “${g.title}”?`)}>Clear</button>
                {/if}
              </div>
            </div>

            <div class="flex flex-col gap-1.5 min-w-0">
              {@render fileGroupSection("Outputs — deliverables & generated files", g.outputs)}
              {@render fileGroupSection("Inputs — uploads & staged files", g.inputs)}
              {@render fileGroupSection("Workspace Root", g.other)}
            </div>
          </section>
        {/each}
      {:else if flatItems.length === 0}
        <div class="text-text-soft text-xs">No {viewMode === "outputs" ? "output" : "input"} files match the current filter.</div>
      {:else}
        <div class="flex flex-col gap-1.5">
          {#each flatItems as item (item.path)}
            {@render fileRow(item, true)}
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>
