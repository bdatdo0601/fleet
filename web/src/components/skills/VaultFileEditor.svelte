<script lang="ts">
  import type { Snippet } from "svelte";
  import { api, createAbortScope } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface Props {
    relPath: string;
    title: string;
    hint?: string;
    signal?: AbortSignal;
    extraActions?: Snippet;
  }

  let { relPath, title, hint = "", signal, extraActions }: Props = $props();

  let content = $state("");
  let savedContent = $state("");
  let saving = $state(false);
  let loaded = $state(false);
  let loadError = $state("");
  let lastLoadedPath = "";

  const isDirty = $derived(content !== savedContent);
  const lineCount = $derived(content ? content.split("\n").length : 0);

  function applyLoadedVaultContent(pathToLoad: string, initial: string, isPathSwitch: boolean) {
    const keepUnsaved = !isPathSwitch && loaded && content !== savedContent;
    lastLoadedPath = pathToLoad;

    if (!keepUnsaved) {
      content = initial;
      savedContent = initial;
    }

    loadError = "";
    loaded = true;
  }

  async function loadVaultFile(pathToLoad: string, reqSignal: AbortSignal) {
    const isPathSwitch = pathToLoad !== lastLoadedPath;

    if (isPathSwitch) {
      loaded = false;
      loadError = "";
    }

    try {
      const res = await api<{ content?: string }>(
        "GET",
        `/v1/assistant/vault/file?path=${encodeURIComponent(pathToLoad)}`,
        undefined,
        { signal: reqSignal },
      );

      if (!reqSignal.aborted) {
        applyLoadedVaultContent(pathToLoad, res.content || "", isPathSwitch);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || reqSignal.aborted) {
        return;
      }

      if (isPathSwitch || !loaded) {
        loadError = err instanceof Error ? err.message : String(err);
      }
    }
  }

  $effect(() => {
    const pathToLoad = relPath;
    const scope = createAbortScope(signal);

    if (!scope.signal.aborted) {
      void loadVaultFile(pathToLoad, scope.signal);
    }

    return scope.dispose;
  });

  async function saveFile() {
    if (saving) {
      return;
    }

    saving = true;

    try {
      await api("PUT", "/v1/assistant/vault/file", { path: relPath, content });
      savedContent = content;
      appStore.toast(`Saved ${relPath}`, "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      saving = false;
    }
  }

  function handleKeydown(ev: KeyboardEvent) {
    if ((ev.metaKey || ev.ctrlKey) && String(ev.key || "").toLowerCase() === "s") {
      ev.preventDefault();
      void saveFile();

      return;
    }

    handleTextareaSubmitKeydown(ev, () => void saveFile());
  }
</script>

{#if loadError}
  <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
{:else if !loaded}
  <EmptyState description={`Loading ${relPath}…`} />
{:else}
  <Card as="article" className="flex flex-col gap-2.5 flex-auto">
    <div class="flex flex-wrap items-center justify-between gap-2 mb-0">
      <h3 class="m-0 text-[14px] font-semibold text-text">{title}</h3>
      <span class="font-mono text-[12px] text-text-soft">{relPath}</span>
    </div>
    {#if hint}
      <p class="m-0 text-[12px] leading-[1.45] text-text-soft">{hint}</p>
    {/if}
    <textarea
      rows={18}
      class="block w-full flex-auto min-h-[320px] px-3.5 py-3 rounded-[8px] border border-border bg-code-bg text-text font-mono text-[12.5px] leading-[1.55] [tab-size:2] whitespace-pre-wrap wrap-break-word resize-y hover:border-border-strong max-md:text-[16px] max-md:min-h-[240px] max-md:px-3 max-md:py-2.5"
      aria-label={`${title} (${relPath})`}
      placeholder={`Edit ${relPath}…`}
      bind:value={content}
      onkeydown={handleKeydown}
    ></textarea>
    <div class="flex flex-wrap items-center justify-between gap-2 mt-0.5">
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-primary btn-sm"
          disabled={saving}
          onclick={() => void saveFile()}
        >
          {saving ? "Saving…" : "Save File"}
        </button>
        {#if extraActions}
          {@render extraActions()}
        {/if}
      </div>
      <div class="text-[11.5px] text-text-soft inline-flex items-center gap-2">
        <span class={`text-warn-text font-semibold${isDirty ? "" : " hidden"}`}>Unsaved changes</span>
        <span class="font-mono text-[12px]">{lineCount} {lineCount === 1 ? "line" : "lines"}</span>
      </div>
    </div>
  </Card>
{/if}
