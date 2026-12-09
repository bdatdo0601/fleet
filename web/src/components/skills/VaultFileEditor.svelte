<script lang="ts">
  import type { Snippet } from "svelte";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";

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

  const isDirty = $derived(content !== savedContent);
  const lineCount = $derived(content ? content.split("\n").length : 0);

  $effect(() => {
    const pathToLoad = relPath;
    const ac = new AbortController();
    const externalSig = signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    loaded = false;
    loadError = "";

    void (async () => {
      try {
        const res = await api<{ content?: string }>(
          "GET",
          `/v1/assistant/vault/file?path=${encodeURIComponent(pathToLoad)}`,
          undefined,
          { signal: ac.signal },
        );

        if (ac.signal.aborted) {
          return;
        }

        const initial = res.content || "";
        content = initial;
        savedContent = initial;
        loaded = true;
      } catch (err) {
        if ((err instanceof Error && err.name === "AbortError") || ac.signal.aborted) {
          return;
        }

        loadError = err instanceof Error ? err.message : String(err);
      }
    })();

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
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
    }
  }
</script>

{#if loadError}
  <div class="alert-banner alert-danger">{loadError}</div>
{:else if !loaded}
  <div class="loading-box">Loading {relPath}…</div>
{:else}
  <article class="card vault-editor-card">
    <div class="card-header">
      <h3 class="card-title">{title}</h3>
      <span class="mono small muted">{relPath}</span>
    </div>
    {#if hint}
      <p class="vault-editor-hint">{hint}</p>
    {/if}
    <textarea
      rows={18}
      class="vault-editor-textarea"
      aria-label={`${title} (${relPath})`}
      placeholder={`Edit ${relPath}…`}
      bind:value={content}
      onkeydown={handleKeydown}
    ></textarea>
    <div class="vault-editor-footer">
      <div class="actions-row">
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
      <div class="vault-editor-meta">
        <span class={`vault-editor-dirty${isDirty ? "" : " hidden"}`}>Unsaved changes</span>
        <span class="mono">{lineCount} {lineCount === 1 ? "line" : "lines"}</span>
      </div>
    </div>
  </article>
{/if}
