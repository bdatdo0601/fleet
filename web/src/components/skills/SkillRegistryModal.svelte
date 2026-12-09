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

<div class="stack">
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

  <div class="actions-row">
    <label class="actions-row small">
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
    <div class="small muted">{installStatus}</div>
  {/if}

  <hr />

  <div class="actions-row">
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

  <div class="stack">
    {#if searching}
      <div class="small muted">Searching skills.sh…</div>
    {:else if searchError}
      <div class="alert-banner alert-danger">{searchError}</div>
    {:else if hasSearched && results.length === 0}
      <div class="small muted">No skills matched that query.</div>
    {:else}
      {#each results as item (item.install_spec || item.skill_id || item.name || "")}
        {@const spec = item.install_spec || item.source || ""}
        {@const safeUrl = sanitizeHttpUrl(item.url)}
        <article class="card">
          <div class="card-header">
            <div class="actions-row">
              <strong>{item.name || item.skill_id || ""}</strong>
              <Badge text={item.source || "registry"} variant="neutral" />
              {#if item.installs}
                <Badge text={`${item.installs} installs`} variant="info" />
              {/if}
            </div>
            {#if safeUrl}
              <a href={safeUrl} target="_blank" rel="noopener noreferrer" class="small">
                skills.sh
              </a>
            {/if}
          </div>
          <div class="actions-row">
            <span class="mono small muted">{spec}</span>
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
