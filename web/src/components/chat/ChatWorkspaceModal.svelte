<script module lang="ts">
  import type { TopicRecord } from "../../lib/chat/topics";
  import { appStore } from "../../lib/stores/app.svelte";
  import ChatWorkspaceModalSelf from "./ChatWorkspaceModal.svelte";

  export interface OpenSandboxWorkspaceOptions {
    activeChannel: string;
    focusedTopicID?: string;
    channelTopics?: TopicRecord[];
    fileInput?: HTMLInputElement | null;
    signal?: AbortSignal | null;
    onMutated?: () => void;
    onFocusTopic?: (topicID: string) => void;
  }

  export function openSandboxWorkspaceModal(opts: OpenSandboxWorkspaceOptions) {
    appStore.openModal(
      `Sandbox Workspace (#${opts.activeChannel})`,
      ChatWorkspaceModalSelf,
      {
        activeChannel: opts.activeChannel,
        focusedTopicID: opts.focusedTopicID || '',
        channelTopics: opts.channelTopics || [],
        fileInput: opts.fileInput ?? null,
        signal: opts.signal ?? null,
        onMutated: opts.onMutated,
        onFocusTopic: opts.onFocusTopic,
      },
      { wide: true }
    );
  }
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import { api, formatBytes, relTime } from "../../lib/api";
  import { resolveTopicTone, topicDotClass } from "../../lib/chat/topics";
  import {
    classifyWorkspaceFile,
    collectWorkspaceTopics,
    filterWorkspaceItems,
    formatWorkspaceSourceLabel,
    groupWorkspaceByTopic,
    type WorkspaceFileItem,
    type WorkspaceListing,
  } from "../../lib/chat/workspace";
  import {
    getStringProp,
    isString,
    type JsonObject,
    parseJsonObject,
    readErrorMessage,
  } from '../../lib/decode';
  import Badge from '../Badge.svelte';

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
  let latestData = $state<WorkspaceListing | null>(null);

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

  const allIn = $derived(Array.isArray(latestData?.in) ? latestData.in : []);
  const allOut = $derived(Array.isArray(latestData?.out) ? latestData.out : []);
  const allRoot = $derived(Array.isArray(latestData?.root) ? latestData.root : []);
  const allCombined = $derived<WorkspaceFileItem[]>([...allOut, ...allIn, ...allRoot]);
  const spillCount = $derived(allCombined.filter((it) => classifyWorkspaceFile(it).isSpill).length);
  const nonSpillInCount = $derived(allIn.filter((it) => !classifyWorkspaceFile(it).isSpill).length);
  const retentionDays = $derived(Number(latestData?.retention_days ?? 7));
  const totalBytes = $derived(Number(latestData?.total_bytes) || 0);

  const topicInfo = $derived(collectWorkspaceTopics(latestData, channelTopics));
  const topics = $derived(topicInfo.topics);
  const unassignedCount = $derived(topicInfo.unassignedCount);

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

  const flatItems = $derived.by(() => {
    if (viewMode === 'by_topic') {
      return [];
    }

    const targetDir = viewMode === 'outputs' ? 'out' : 'in';

    return filteredAll.filter((it) => classifyWorkspaceFile(it).direction === targetDir);
  });

  function applyListing(data: WorkspaceListing | null) {
    latestData = data;

    if (!data) {
      return;
    }

    const comb = [
      ...(Array.isArray(data.out) ? data.out : []),
      ...(Array.isArray(data.in) ? data.in : []),
      ...(Array.isArray(data.root) ? data.root : []),
    ];

    const spills = comb.filter((it) => classifyWorkspaceFile(it).isSpill).length;
    const nonSpills = comb.length - spills;

    if (!spillsInitialized) {
      showSpills = nonSpills === 0 && spills > 0;
      spillsInitialized = true;
    }

    const { topics: nextTopics } = collectWorkspaceTopics(data, channelTopics);

    if (!initialTopicPicked) {
      initialTopicPicked = true;

      if (focusedTopicID && nextTopics.some((t) => t.id === focusedTopicID)) {
        selectedTopic = focusedTopicID;
      }
    }

    if (selectedTopic && selectedTopic !== "__unassigned__" && !nextTopics.some((t) => t.id === selectedTopic)) {
      selectedTopic = "";
    }
  }

  async function loadWorkspace() {
    loading = latestData === null;
    loadError = '';

    try {
      const res = await api<WorkspaceListing>(
        'GET',
        `/v1/assistant/sandbox/files?channel=${encodeURIComponent(activeChannel)}`,
        undefined,
        signal ? { signal } : {}
      );

      applyListing(res);
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        return;
      }

      loadError = readErrorMessage(err, 'Failed loading workspace');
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

  function fileUrlFor(path: string) {
    return `/v1/assistant/sandbox/file?channel=${encodeURIComponent(activeChannel)}&path=${encodeURIComponent(path)}`;
  }

  async function togglePreview(item: WorkspaceFileItem) {
    const cls = classifyWorkspaceFile(item);

    if (item.path in openPreviews) {
      const next = { ...openPreviews };
      delete next[item.path];
      openPreviews = next;

      return;
    }

    if (cls.isImage) {
      openPreviews = { ...openPreviews, [item.path]: true };

      return;
    }

    openPreviews = { ...openPreviews, [item.path]: null };
    const nextErrs = { ...previewErrors };
    delete nextErrs[item.path];
    previewErrors = nextErrs;

    try {
      const resp = await fetch(fileUrlFor(item.path), {
        credentials: "same-origin",
        signal: signal ?? undefined,
      });

      if (!resp.ok) {
        throw new Error(`${resp.status} ${resp.statusText}`);
      }

      let text = await resp.text();

      if (text.length > 65_536) {
        text = `${text.slice(0, 65_536)}\n… [preview truncated at 64 KB; download for full file]`;
      }

      if (item.path in openPreviews) {
        openPreviews = { ...openPreviews, [item.path]: text };
      }
    } catch (err) {
      previewErrors = {
        ...previewErrors,
        [item.path]: err instanceof Error ? err.message : "Preview failed",
      };
    }
  }

  async function deleteFile(item: WorkspaceFileItem) {
    try {
      await api("DELETE", fileUrlFor(item.path));

      if (item.path in openPreviews) {
        const next = { ...openPreviews };
        delete next[item.path];
        openPreviews = next;
      }

      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Delete failed", "error");
    }
  }

  async function runCleanup(
    scope: string,
    extra: JsonObject = {},
    confirmTitle = '',
    confirmMsg = ''
  ) {
    if (confirmTitle) {
      const ok = await appStore.confirmDialog(confirmTitle, confirmMsg, "Clean Up", true);

      if (!ok) {
        return;
      }
    }

    try {
      const res = await api<{ removed_files?: number; removed_bytes?: number }>(
        "POST",
        "/v1/assistant/sandbox/cleanup",
        {
          channel: activeChannel,
          scope,
          ...extra,
        },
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
      appStore.toast(err instanceof Error ? err.message : "Cleanup failed", "error");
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
      await api("POST", "/v1/assistant/sandbox/reset", {
        channel: activeChannel,
        clear_output: true,
      });
      appStore.toast("Sandbox reset", "ok");
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Reset failed", "error");
    }
  }

  function handleUploadClick() {
    if (fileInput) {
      fileInput.click();

      return;
    }

    internalFileInput?.click();
  }

  async function uploadSingleWorkspaceFile(file: File) {
    const fd = new FormData();
    fd.append('channel', activeChannel);

    if (focusedTopicID) {
      fd.append('topic_id', focusedTopicID);
    }

    fd.append('file', file);

    const resp = await fetch('/v1/assistant/files', {
      method: 'POST',
      body: fd,
      credentials: 'same-origin',
      signal: signal ?? undefined,
    });

    const rawText = await resp.text().catch(() => '');
    const data = rawText ? parseJsonObject(rawText) : null;

    if (!resp.ok) {
      const errMsg = getStringProp(data, 'error');
      throw new Error(errMsg || `${resp.status} ${resp.statusText}`);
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
        await uploadSingleWorkspaceFile(file);
      }

      appStore.toast(`Uploaded ${files.length} file${files.length === 1 ? '' : 's'} to /work/in/`, 'ok');
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        return;
      }

      appStore.toast(readErrorMessage(err, 'Upload failed'), 'error');
    } finally {
      uploading = false;
      input.value = '';
    }
  }

  function topicToneAttr(topicID: string | undefined) {
    const idx = resolveTopicTone(topicID);

    return idx >= 0 ? String(idx) : undefined;
  }
</script>

{#snippet fileRow(item: WorkspaceFileItem, showTopicPill: boolean)}
  {@const cls = classifyWorkspaceFile(item)}
  {@const url = fileUrlFor(item.path)}
  {@const deletable = !item.is_dir && (cls.direction === "in" || cls.direction === "out")}
  {@const srcText = formatWorkspaceSourceLabel(item.source)}
  {@const contextParts = [cls.folder, item.label].filter(Boolean)}
  {@const canInlinePreview = !item.is_dir && (cls.isTextPreviewable || cls.isImage)}
  {@const previewOpen = item.path in openPreviews}
  {@const previewVal = openPreviews[item.path]}
  {@const previewErr = previewErrors[item.path]}
  <div
    class={[
      "ws-file-row",
      cls.direction === "out" ? "ws-file-out" : cls.direction === "in" ? "ws-file-in" : "",
      cls.isSpill ? "ws-file-spill" : "",
    ]
      .filter(Boolean)
      .join(" ")}
  >
    <div class="ws-file-main-row">
      {#if cls.isImage}
        <img class="file-thumb" src={`${url}&inline=1`} alt={cls.filename} />
      {:else}
        <div class={`ws-type-tile ws-kind-${cls.kind}`}>{cls.tileText}</div>
      {/if}
      <div class="file-card-meta">
        <div class="ws-file-title-line">
          <span class="ws-file-name" title={`/work/${item.path}`}>{cls.filename || item.path}</span>
          <Badge
            text={cls.direction === "out" ? "OUTPUT" : cls.direction === "in" ? "INPUT" : "WORK"}
            variant={cls.direction === "out" ? "ok" : cls.direction === "in" ? "info" : "neutral"}
          />
          {#if srcText}
            <Badge text={srcText} variant={cls.isSpill ? "neutral" : "info"} />
          {/if}
        </div>
        {#if contextParts.length > 0}
          <div class="ws-file-context small muted">{contextParts.join(" · ")}</div>
        {/if}
        <div class="ws-file-meta-line small muted">
          <span>
            {item.is_dir
              ? "directory"
              : `${formatBytes(item.size_bytes)} · ${item.modified_at ? relTime(item.modified_at) : "saved"} · ${cls.kindLabel}`}
          </span>
          {#if showTopicPill && item.topic_id}
            <button
              type="button"
              class="chip small ws-topic-pill"
              data-topic-tone={topicToneAttr(item.topic_id)}
              title={item.topic_title ? `Filter to topic: ${item.topic_title}` : "Filter to topic"}
              onclick={() => (selectedTopic = item.topic_id || "")}
            >
              {item.topic_slug ? `$${item.topic_slug}` : item.topic_title || item.topic_id}
            </button>
          {/if}
        </div>
      </div>
      {#if !item.is_dir}
        <div class="actions-row ws-file-actions">
          {#if canInlinePreview}
            <button
              type="button"
              class={`btn btn-sm${previewOpen ? " active" : ""}`}
              onclick={() => void togglePreview(item)}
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
              onclick={() => void deleteFile(item)}
            >
              ×
            </button>
          {/if}
        </div>
      {/if}
    </div>
    {#if previewOpen}
      <div class="ws-preview-box">
        {#if cls.isImage}
          <img class="workspace-preview-img" src={`${url}&inline=1`} alt={cls.filename} />
        {:else if previewErr}
          <div class="muted small">Preview error: {previewErr}</div>
        {:else if isString(previewVal)}
          <pre class="workspace-preview-pre">{previewVal || "(empty file)"}</pre>
        {:else}
          <div class="muted small">Loading preview…</div>
        {/if}
      </div>
    {/if}
  </div>
{/snippet}

<div class="workspace-shell">
  {#if loading}
    <div class="workspace-scroll muted small">Loading /work workspace…</div>
  {:else if loadError}
    <div class="workspace-scroll muted small">{loadError}</div>
  {:else if latestData}
    <input
      bind:this={internalFileInput}
      type="file"
      multiple
      class="hidden"
      onchange={(ev) => void handleInternalFileSelect(ev)}
    />
    <div class="workspace-header stack-sm">
      <div class="workspace-summary">
        <Badge
          text={`${allOut.length} output${allOut.length === 1 ? "" : "s"}`}
          variant={allOut.length > 0 ? "ok" : "neutral"}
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
        <div class="workspace-banner small">
          <span>
            Showing files for current topic{curMeta?.title ? ` (“${curMeta.title}”)` : ""}.
          </span>
          <button type="button" class="btn btn-sm" onclick={() => (selectedTopic = "")}>
            Show all topics
          </button>
        </div>
      {/if}

      <div class="workspace-toolbar">
        <fieldset class="seg-control" aria-label="Workspace view">
          <button
            type="button"
            class={`seg-btn${viewMode === "by_topic" ? " active" : ""}`}
            aria-pressed={viewMode === "by_topic" ? "true" : "false"}
            onclick={() => (viewMode = "by_topic")}
          >
            By Topic
          </button>
          <button
            type="button"
            class={`seg-btn${viewMode === "outputs" ? " active" : ""}`}
            aria-pressed={viewMode === "outputs" ? "true" : "false"}
            onclick={() => (viewMode = "outputs")}
          >
            Outputs ({allOut.length})
          </button>
          <button
            type="button"
            class={`seg-btn${viewMode === "inputs" ? " active" : ""}`}
            aria-pressed={viewMode === "inputs" ? "true" : "false"}
            onclick={() => (viewMode = "inputs")}
          >
            Inputs ({allIn.length})
          </button>
        </fieldset>

        <select aria-label="Filter by topic" bind:value={selectedTopic}>
          <option value="">All topics ({allCombined.length})</option>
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
          class="workspace-search-in"
          placeholder="Search files, topics, tools…"
          aria-label="Search workspace files"
          bind:value={searchQuery}
        />

        {#if spillCount > 0}
          <button
            type="button"
            class={`chip${showSpills ? " active" : ""}`}
            onclick={() => (showSpills = !showSpills)}
          >
            {showSpills ? "Hide" : "Show"} tool spills ({spillCount})
          </button>
        {/if}
      </div>

      <div class="actions-row">
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={uploading}
          onclick={handleUploadClick}
        >
          {uploading ? "Uploading…" : "Upload to /work/in/"}
        </button>
        {#if retentionDays > 0}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => void runCleanup("stale", { older_than_days: retentionDays })}
          >
            Clean Stale ({retentionDays}d+)
          </button>
        {/if}
        {#if selectedTopic && selectedTopic !== "__unassigned__"}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              void runCleanup(
                "topic",
                { topic_id: selectedTopic },
                "Clear Topic Files",
                "Delete all /work/in/ and /work/out/ files linked to this topic?",
              )}
          >
            Clear Topic Files
          </button>
        {/if}
        {#if !selectedTopic && allOut.length > 0}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              void runCleanup(
                "out",
                {},
                "Clear Outputs",
                `Delete all ${allOut.length} file(s) in /work/out/ for #${activeChannel}?`,
              )}
          >
            Clear Outputs
          </button>
        {/if}
        {#if !selectedTopic && allIn.length > 0}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              void runCleanup(
                "in",
                {},
                "Clear Inputs",
                `Delete all ${allIn.length} staged file(s) in /work/in/ for #${activeChannel}?`,
              )}
          >
            Clear Inputs
          </button>
        {/if}
        <button type="button" class="btn btn-sm" onclick={() => void resetVM()}>
          Reset VM
        </button>
      </div>
    </div>

    <div class="workspace-scroll stack">
      {#if allCombined.length === 0}
        <div class="muted small">
          Sandbox /work/ is empty. Upload files or run a sandbox task to stage inputs and deliverables.
        </div>
      {:else if filteredAll.length === 0}
        <div class="muted small">
          {!showSpills && spillCount > 0 && !searchQuery && !selectedTopic
            ? `Only ${spillCount} internal tool output spill(s) present. Click “Show tool spills” above to inspect them.`
            : "No files match the current filter."}
        </div>
      {:else if viewMode === "by_topic"}
        {#each topicGroups as g (g.key)}
          {@const isCurrent = Boolean(focusedTopicID && g.id && g.id === focusedTopicID)}
          {@const countParts = [
            g.outputs.length > 0 ? `${g.outputs.length} output${g.outputs.length === 1 ? "" : "s"}` : "",
            g.inputs.length > 0 ? `${g.inputs.length} input${g.inputs.length === 1 ? "" : "s"}` : "",
            g.other.length > 0 ? `${g.other.length} root` : "",
            formatBytes(g.totalBytes),
          ].filter(Boolean)}
          <section
            class={`workspace-topic-group${isCurrent ? " is-current" : ""}`}
            data-topic-tone={g.id ? topicToneAttr(g.id) : undefined}
          >
            <div class="workspace-topic-head">
              <div class="workspace-topic-title-wrap">
                {#if g.id}
                  <span class={topicDotClass(g.attention_state || (g.status === "archived" ? "done" : "open"))}></span>
                {/if}
                <strong class="workspace-topic-title">{g.title}</strong>
                {#if g.slug}
                  <code class="inline-code small">${g.slug}</code>
                {/if}
                {#if isCurrent}
                  <Badge text="Current" variant="ok" />
                {/if}
                {#if g.status && g.status !== "ongoing"}
                  <Badge text={g.status} variant="neutral" />
                {/if}
              </div>
              <div class="actions-row">
                <span class="small muted">{countParts.join(" · ")}</span>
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
                      void runCleanup(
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

            <div class="stack-sm">
              {#if g.outputs.length > 0}
                <div class="workspace-subhead small muted">
                  Outputs — deliverables &amp; generated files ({g.outputs.length})
                </div>
                <div class="file-card-list">
                  {#each g.outputs as item (item.path)}
                    {@render fileRow(item, false)}
                  {/each}
                </div>
              {/if}
              {#if g.inputs.length > 0}
                <div class="workspace-subhead small muted">
                  Inputs — uploads &amp; staged files ({g.inputs.length})
                </div>
                <div class="file-card-list">
                  {#each g.inputs as item (item.path)}
                    {@render fileRow(item, false)}
                  {/each}
                </div>
              {/if}
              {#if g.other.length > 0}
                <div class="workspace-subhead small muted">
                  Workspace Root ({g.other.length})
                </div>
                <div class="file-card-list">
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
          <div class="muted small">
            No {viewMode === "outputs" ? "output" : "input"} files match the current filter.
          </div>
        {:else}
          <div class="file-card-list">
            {#each flatItems as item (item.path)}
              {@render fileRow(item, true)}
            {/each}
          </div>
        {/if}
      {/if}
    </div>
  {/if}
</div>
