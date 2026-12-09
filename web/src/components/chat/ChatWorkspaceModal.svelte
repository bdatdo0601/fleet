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
        focusedTopicID: opts.focusedTopicID || "",
        channelTopics: opts.channelTopics || [],
        fileInput: opts.fileInput ?? null,
        signal: opts.signal ?? null,
        onMutated: opts.onMutated,
        onFocusTopic: opts.onFocusTopic,
      },
      { wide: true },
    );
  }
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import { api, formatBytes } from "../../lib/api";
  import {
    classifyWorkspaceFile,
    collectWorkspaceTopics,
    filterWorkspaceItems,
    groupWorkspaceByTopic,
    type WorkspaceFileItem,
    type WorkspaceListing,
  } from "../../lib/chat/workspace";
  import { type JsonObject, readErrorMessage } from "../../lib/decode";
  import WorkspaceFileList from "./workspace/WorkspaceFileList.svelte";
  import WorkspaceToolbar from "./workspace/WorkspaceToolbar.svelte";
  import {
    fetchWorkspaceFilePreview,
    fileUrlFor,
    uploadSingleWorkspaceFile,
  } from "./workspace/workspaceHelpers";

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
    if (viewMode === "by_topic") {
      return [];
    }

    const targetDir = viewMode === "outputs" ? "out" : "in";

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

    if (
      selectedTopic &&
      selectedTopic !== "__unassigned__" &&
      !nextTopics.some((t) => t.id === selectedTopic)
    ) {
      selectedTopic = "";
    }
  }

  async function loadWorkspace() {
    loading = latestData === null;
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
      const text = await fetchWorkspaceFilePreview(activeChannel, item.path, signal);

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
      await api("DELETE", fileUrlFor(activeChannel, item.path));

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
    confirmTitle = "",
    confirmMsg = "",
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
        count > 0
          ? `Removed ${count} file${count === 1 ? "" : "s"} (${freed})`
          : "Workspace is already clean",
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

      appStore.toast(
        `Uploaded ${files.length} file${files.length === 1 ? "" : "s"} to /work/in/`,
        "ok",
      );
      await loadWorkspace();
      onMutated?.();
    } catch (err) {
      if (err instanceof Error && err.name === "AbortError") {
        return;
      }

      appStore.toast(readErrorMessage(err, "Upload failed"), "error");
    } finally {
      uploading = false;
      input.value = "";
    }
  }
</script>

<div class="flex flex-col h-full min-h-0">
  {#if loading}
    <div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 text-text-soft text-xs">
      Loading /work workspace…
    </div>
  {:else if loadError}
    <div class="flex-auto min-h-0 overflow-y-auto px-4 py-3.5 text-text-soft text-xs">{loadError}</div>
  {:else if latestData}
    <input
      bind:this={internalFileInput}
      type="file"
      multiple
      class="hidden"
      onchange={(ev) => void handleInternalFileSelect(ev)}
    />
    <WorkspaceToolbar
      {activeChannel}
      {focusedTopicID}
      allOutCount={allOut.length}
      allInCount={allIn.length}
      {nonSpillInCount}
      allCombinedCount={allCombined.length}
      {spillCount}
      {totalBytes}
      {retentionDays}
      {topics}
      {unassignedCount}
      bind:viewMode
      bind:selectedTopic
      bind:searchQuery
      bind:showSpills
      {uploading}
      onUploadClick={handleUploadClick}
      onRunCleanup={(scope, extra, confirmTitle, confirmMsg) =>
        void runCleanup(scope, extra, confirmTitle, confirmMsg)}
      onResetVM={() => void resetVM()}
    />

    <WorkspaceFileList
      {activeChannel}
      {focusedTopicID}
      {viewMode}
      allCombinedCount={allCombined.length}
      filteredCount={filteredAll.length}
      {showSpills}
      {spillCount}
      {searchQuery}
      {selectedTopic}
      {topicGroups}
      {flatItems}
      {openPreviews}
      {previewErrors}
      onSelectTopic={(id) => {
        selectedTopic = id;
      }}
      {onFocusTopic}
      onTogglePreview={(item) => void togglePreview(item)}
      onDeleteFile={(item) => void deleteFile(item)}
      onRunCleanup={(scope, extra, confirmTitle, confirmMsg) =>
        void runCleanup(scope, extra, confirmTitle, confirmMsg)}
    />
  {/if}
</div>
