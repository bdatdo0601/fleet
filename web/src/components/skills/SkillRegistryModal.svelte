<script lang="ts">
  import { sanitizeHttpUrl } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";

  interface RegistryResultItem {
    name?: string;
    skill_id?: string;
    source?: string;
    install_spec?: string;
    installs?: number | string;
    url?: string;
  }

  interface Props {
    onInstalled?: () => void | Promise<void>;
  }

  let { onInstalled }: Props = $props();

  let source = $state("");
  let overwrite = $state(false);
  let installStatus = $state("");
  let installing = $state(false);
  let query = $state("");
  let searching = $state(false);
  let searchError = $state("");
  let hasSearched = $state(false);
  let results = $state<RegistryResultItem[]>([]);

  async function doInstall(srcRaw: string, skill = "") {
    const src = String(srcRaw || "").trim();

    if (!src) {
      appStore.toast("Skill source is required", "warn");

      return;
    }

    installStatus = `Installing ${src}…`;
    installing = true;

    try {
      const res = await api<{ skill?: { name?: string }; has_scripts?: boolean }>(
        "POST",
        "/v1/assistant/skills/install",
        {
          source: src,
          skill,
          overwrite,
        },
      );

      const sk = res.skill || {};
      const extra = res.has_scripts ? " (includes scripts — sandbox only)" : "";
      appStore.toast(`Installed skill ${sk.name || src}${extra}`, "ok");
      appStore.closeModal();

      if (onInstalled) {
        await onInstalled();
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      installStatus = msg;
      appStore.toast(msg, "error");
    } finally {
      installing = false;
    }
  }

  async function doSearch() {
    const q = query.trim();

    if (!q) {
      appStore.toast("Enter a search query", "warn");

      return;
    }

    searching = true;
    searchError = "";
    hasSearched = true;

    try {
      const res = await api<{ results?: RegistryResultItem[] }>(
        "GET",
        `/v1/assistant/skills/search?q=${encodeURIComponent(q)}&limit=10`,
      );

      results = res.results || [];
    } catch (err) {
      searchError = err instanceof Error ? err.message : String(err);
      results = [];
    } finally {
      searching = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  <Field label="Direct Source (GitHub owner/repo@skill, skills.sh URL, or HTTPS SKILL.md)">
    {#snippet children(id)}
      <input
        {id}
        type="text"
        placeholder="e.g. anthropics/skills@pdf or https://github.com/owner/repo"
        bind:value={source}
      />
    {/snippet}
  </Field>

  <div class="flex flex-wrap items-center gap-1.5">
    <label class="flex flex-wrap items-center gap-1.5 text-[12px]">
      <input type="checkbox" bind:checked={overwrite} />
      Overwrite if exists
    </label>
    <button
      type="button"
      class="btn btn-primary btn-sm"
      disabled={installing}
      onclick={() => void doInstall(source)}
    >
      Install
    </button>
  </div>

  {#if installStatus}
    <div class="text-[12px] text-text-soft">{installStatus}</div>
  {/if}

  <hr />

  <div class="flex flex-wrap items-center gap-1.5">
    <input
      type="search"
      aria-label="Search skills.sh"
      placeholder="Search skills.sh (e.g. pdf, code review, postgres)…"
      bind:value={query}
      onkeydown={(ev) => {
        if (ev.key === "Enter") {
          void doSearch();
        }
      }}
    />
    <button type="button" class="btn btn-sm" onclick={() => void doSearch()}>
      Search skills.sh
    </button>
  </div>

  <div class="flex flex-col gap-3 min-w-0">
    {#if searching}
      <div class="text-[12px] text-text-soft">Searching skills.sh…</div>
    {:else if searchError}
      <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text">{searchError}</div>
    {:else if hasSearched && results.length === 0}
      <div class="text-[12px] text-text-soft">No skills matched that query.</div>
    {:else}
      {#each results as item (item.install_spec || item.skill_id || item.name || "")}
        {@const spec = item.install_spec || item.source || ""}
        {@const safeUrl = sanitizeHttpUrl(item.url)}
        <article class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <div class="flex flex-wrap items-center gap-1.5">
              <strong>{item.name || item.skill_id || ""}</strong>
              <Badge text={item.source || "registry"} variant="neutral" />
              {#if item.installs}
                <Badge text={`${item.installs} installs`} variant="info" />
              {/if}
            </div>
            {#if safeUrl}
              <a href={safeUrl} target="_blank" rel="noopener noreferrer" class="text-[12px]">
                skills.sh
              </a>
            {/if}
          </div>
          <div class="flex flex-wrap items-center gap-1.5">
            <span class="font-mono text-[12px] text-text-soft">{spec}</span>
            <button
              type="button"
              class="btn btn-sm btn-primary"
              disabled={installing}
              onclick={() => void doInstall(spec)}
            >
              Install
            </button>
          </div>
        </article>
      {/each}
    {/if}
  </div>
</div>
