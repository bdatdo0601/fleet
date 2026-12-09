<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import SkillEditorModal from "../components/skills/SkillEditorModal.svelte";
  import SkillRegistryModal from "../components/skills/SkillRegistryModal.svelte";
  import VaultFileEditor from "../components/skills/VaultFileEditor.svelte";
  import VaultTextModal from "../components/skills/VaultTextModal.svelte";
  import { filterSkills, type SkillRecord } from "../lib/adminViews";
  import { api } from "../lib/api";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  interface ExtraVault {
    name: string;
    read_only?: boolean;
  }

  interface VaultSearchHit {
    vault?: string;
    title?: string;
    path: string;
    snippet?: string;
  }

  interface VaultCommit {
    sha: string;
    short_sha: string;
    message: string;
    date: string;
  }

  let { ctx, subRoute }: Props = $props();

  const TAB_DEFS: [string, string, string][] = [
    ["library", "Skills Library", "#skills/library"],
    ["agent", "SOUL & Heartbeat", "#skills/agent"],
    ["memory", "Observational Memory", "#skills/memory"],
    ["vault", "Vault Search", "#skills/vault"],
    ["history", "History", "#skills/history"],
  ];

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state("library");

  $effect(() => {
    tab = (activeSubRoute || "").trim() || "library";
  });

  let skills = $state<SkillRecord[]>([]);
  let skillsLoading = $state(false);
  let skillsError = $state("");
  let skillQuery = $state("");
  const visibleSkills = $derived(filterSkills(skills, skillQuery));

  let extraVaults = $state<ExtraVault[]>([]);
  let selectedVault = $state("all");
  let vaultQuery = $state("");
  let vaultHits = $state<VaultSearchHit[]>([]);
  let vaultSearched = $state(false);
  let vaultError = $state("");

  let commits = $state<VaultCommit[]>([]);
  let historyLoading = $state(false);
  let historyError = $state("");

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function switchTab(ev: MouseEvent, id: string, hash: string) {
    if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) {
      return;
    }

    ev.preventDefault();
    tab = id;
    doNavigate(hash);
  }

  async function runVaultSearch(signal?: AbortSignal) {
    vaultError = "";

    try {
      const res = await api<{ hits?: VaultSearchHit[] }>(
        "GET",
        `/v1/assistant/vault/search?vault=${encodeURIComponent(selectedVault)}&q=${encodeURIComponent(vaultQuery.trim())}&limit=25`,
        undefined,
        signal ? { signal } : {},
      );

      if (signal?.aborted) {
        return;
      }

      vaultHits = res.hits || [];
      vaultSearched = true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      const msg = err instanceof Error ? err.message : String(err);
      vaultError = msg;
      appStore.toast(msg, "error");
    }
  }

  async function loadLibraryTab(signal: AbortSignal) {
    skillsLoading = true;
    skillsError = "";

    try {
      const res = await api<{ skills?: SkillRecord[] }>(
        "GET",
        "/v1/assistant/skills",
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      skills = res.skills || [];
      skillsLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      skillsError = err instanceof Error ? err.message : String(err);
      skillsLoading = false;
    }
  }

  async function loadVaultTab(signal: AbortSignal) {
    try {
      const cfgRes = await api<{ config?: { extra_vaults?: ExtraVault[] } }>(
        "GET",
        "/v1/assistant/config",
        undefined,
        { signal },
      );

      if (!signal.aborted) {
        extraVaults = cfgRes.config?.extra_vaults || [];
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }
    }

    if (!signal.aborted) {
      await runVaultSearch(signal);
    }
  }

  async function loadHistoryTab(signal: AbortSignal) {
    historyLoading = true;
    historyError = "";

    try {
      const res = await api<{ commits?: VaultCommit[] }>(
        "GET",
        "/v1/assistant/vault/history?vault=agent&limit=25",
        undefined,
        { signal },
      );

      if (signal.aborted) {
        return;
      }

      commits = res.commits || [];
      historyLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      historyError = err instanceof Error ? err.message : String(err);
      historyLoading = false;
    }
  }

  $effect(() => {
    const currentTab = tab;
    const _epoch = appStore.routeEpoch;
    void _epoch;

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    if (currentTab === "library") {
      void loadLibraryTab(ac.signal);
    } else if (currentTab === "vault") {
      void loadVaultTab(ac.signal);
    } else if (currentTab === "history") {
      void loadHistoryTab(ac.signal);
    }

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  function openNewSkill() {
    appStore.openModal("New SKILL.md", SkillEditorModal, {
      existing: null,
      onSaved: doRefresh,
    });
  }

  function openRegistry() {
    appStore.openModal("Install Skill from Registry", SkillRegistryModal, {
      onInstalled: doRefresh,
    });
  }

  async function editSkill(name: string) {
    try {
      const detail = await api<{ skill: SkillRecord }>(
        "GET",
        `/v1/assistant/skills/${encodeURIComponent(name)}`,
      );

      appStore.openModal(`Edit ${detail.skill.name}`, SkillEditorModal, {
        existing: detail.skill,
        onSaved: doRefresh,
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function deleteSkill(name: string) {
    const ok = await appStore.confirmDialog(
      "Delete Skill?",
      `Delete skill "${name}" from _skills/?`,
      "Delete",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("DELETE", `/v1/assistant/skills/${encodeURIComponent(name)}`);
      appStore.toast(`Deleted ${name}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function runObserver() {
    try {
      const res = await api<{ observed?: number }>("POST", "/v1/assistant/memory/observe", {
        reflect: false,
      });

      appStore.toast(`Observed ${res.observed || 0} messages`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function runReflector() {
    try {
      await api("POST", "/v1/assistant/memory/observe", { reflect: true });
      appStore.toast("Reflector compaction complete", "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function openNote(hitVault: string, path: string) {
    try {
      const file = await api<{ content?: string }>(
        "GET",
        `/v1/assistant/vault/file?vault=${encodeURIComponent(hitVault)}&path=${encodeURIComponent(path)}`,
      );

      appStore.openModal(`${hitVault}:${path}`, VaultTextModal, {
        content: file.content || "",
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function viewCommitDiff(c: VaultCommit) {
    try {
      const res = await api<{ diff?: string }>(
        "GET",
        `/v1/assistant/vault/diff?vault=agent&sha=${encodeURIComponent(c.sha)}`,
      );

      appStore.openModal(`Commit ${c.short_sha}`, VaultTextModal, {
        content: res.diff || "(empty diff)",
      });
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  async function rollbackCommit(c: VaultCommit) {
    const ok = await appStore.confirmDialog(
      "Rollback Vault",
      `Restore agent vault files to commit ${c.short_sha} (${c.message})?`,
      "Rollback",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/assistant/vault/rollback", { vault: "agent", sha: c.sha });
      appStore.toast(`Rolled back vault to ${c.short_sha}`, "ok");
      doRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }
</script>

<Section
  title="Skills & Second Brain"
  subtitle="Obsidian-backed SKILL.md library, agent directives, and Observational Memory"
>
  {#snippet actions()}
    {#if tab === "library"}
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" onclick={openRegistry}>
          Install from Registry
        </button>
        <button type="button" class="btn btn-sm btn-primary" onclick={openNewSkill}>
          New Skill
        </button>
      </div>
    {/if}
  {/snippet}

  <div
    class="flex flex-wrap gap-1.5 mb-4 border-b border-border-subtle pb-2 max-md:flex-nowrap max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden max-md:gap-1"
    role="tablist"
    aria-label="Skills views"
  >
    {#each TAB_DEFS as [id, label, hash] (id)}
      {@const active = tab === id}
      <a
        href={hash}
        role="tab"
        aria-selected={active ? "true" : "false"}
        class={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-[background-color,color,border-color] duration-150 hover:no-underline max-md:flex-none max-md:whitespace-nowrap ${
          active
            ? "bg-accent-soft text-accent-text border-[color-mix(in_srgb,var(--accent)_28%,transparent)] font-semibold"
            : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface-alt hover:text-text"
        }`}
        onclick={(ev) => switchTab(ev, id, hash)}
      >
        {label}
      </a>
    {/each}
  </div>

  <div class="flex flex-col gap-3 min-w-0">
    {#if tab === "agent"}
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(360px,100%),1fr))] gap-3.5 [&>*]:min-w-0">
        <div class="flex flex-col min-w-0">
          <VaultFileEditor
            relPath="_agent/SOUL.md"
            title="SOUL.md"
            hint="Static system directives cached at the top of every run."
            signal={ctx?.signal}
          />
        </div>
        <div class="flex flex-col min-w-0">
          <VaultFileEditor
            relPath="_agent/HEARTBEAT.md"
            title="HEARTBEAT.md"
            hint="Periodic autonomous checklist evaluated on the heartbeat timer."
            signal={ctx?.signal}
          />
        </div>
      </div>
      <div class="flex flex-col min-w-0">
        <VaultFileEditor
          relPath="_agent/STYLE.md"
          title="STYLE.md"
          hint="Fleet-wide communication style guide (installed on Macs via `fleet style install` and used by the Assistant)."
          signal={ctx?.signal}
        />
      </div>
    {:else if tab === "memory"}
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(360px,100%),1fr))] gap-3.5 [&>*]:min-w-0">
        <div class="flex flex-col min-w-0">
          <VaultFileEditor
            relPath="_agent/memory/REFLECTIONS.md"
            title="REFLECTIONS.md"
            hint="Condensed long-term context kept in the cached prompt prefix."
            signal={ctx?.signal}
          >
            {#snippet extraActions()}
              <div class="flex flex-wrap items-center gap-1.5">
                <button type="button" class="btn btn-sm" onclick={() => void runObserver()}>
                  Run Observer Now
                </button>
                <button type="button" class="btn btn-sm" onclick={() => void runReflector()}>
                  Run Reflector Now
                </button>
              </div>
            {/snippet}
          </VaultFileEditor>
        </div>
        <div class="flex flex-col min-w-0">
          <VaultFileEditor
            relPath="_agent/memory/OBSERVATIONS.md"
            title="OBSERVATIONS.md"
            hint="Append-only dated observations distilled by the background Observer."
            signal={ctx?.signal}
          />
        </div>
      </div>
    {:else if tab === "vault"}
      <div class="flex flex-wrap items-center gap-1.5">
        <select
          aria-label="Target vault"
          bind:value={selectedVault}
          onchange={() => void runVaultSearch()}
        >
          <option value="all">All vaults</option>
          <option value="agent">agent (primary)</option>
          {#each extraVaults as m (m.name)}
            <option value={m.name}>{m.name}{m.read_only ? " (read-only)" : ""}</option>
          {/each}
        </select>
        <input
          type="search"
          placeholder="Search Obsidian Markdown notes…"
          bind:value={vaultQuery}
          onkeydown={(ev) => {
            if (ev.key === "Enter") {
              void runVaultSearch();
            }
          }}
        />
        <button type="button" class="btn btn-sm btn-primary" onclick={() => void runVaultSearch()}>
          Search
        </button>
      </div>

      <div class="flex flex-col gap-3 min-w-0">
        {#if vaultError}
          <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text">{vaultError}</div>
        {:else if vaultSearched && vaultHits.length === 0}
          <div class="text-[12px] text-text-soft">No matching notes found.</div>
        {:else}
          {#each vaultHits as h (`${h.vault || "agent"}:${h.path}`)}
            {@const hitVault = h.vault || "agent"}
            <article class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
              <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
                <div class="flex flex-wrap items-center gap-1.5">
                  <Badge text={hitVault} variant={hitVault === "agent" ? "neutral" : "info"} />
                  <strong>{h.title || h.path}</strong>
                </div>
                <span class="font-mono text-[12px] text-text-soft">{h.path}</span>
              </div>
              <div class="text-[12px] text-text-soft mb-2">{h.snippet || ""}</div>
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => void openNote(hitVault, h.path)}
              >
                Open Note
              </button>
            </article>
          {/each}
        {/if}
      </div>
    {:else if tab === "history"}
      {#if historyError}
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text">{historyError}</div>
      {:else if historyLoading && commits.length === 0}
        <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">Loading history…</div>
      {:else if commits.length === 0}
        <div class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
          <div class="text-[12px] text-text-soft">No git commit history found in the primary agent vault.</div>
        </div>
      {:else}
        {#each commits as c (c.sha)}
          <article class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
            <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge text={c.short_sha} variant="info" />
                <strong>{c.message}</strong>
              </div>
              <span class="font-mono text-[12px] text-text-soft">{c.date}</span>
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => void viewCommitDiff(c)}>
                View Diff
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                onclick={() => void rollbackCommit(c)}
              >
                Rollback
              </button>
            </div>
          </article>
        {/each}
      {/if}
    {:else}
      {#if skillsError}
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text">{skillsError}</div>
      {:else if skillsLoading && skills.length === 0}
        <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">Loading skills…</div>
      {:else if skills.length === 0}
        <div class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
          <div class="text-[12px] text-text-soft">
            No skills yet in _skills/. Create one or ask the assistant in #chat to draft a SKILL.md.
          </div>
        </div>
      {:else}
        {#if skills.length > 3}
          <div class="flex flex-wrap items-center gap-2 m-0">
            <input
              type="search"
              class="flex-[1_1_200px] max-md:flex-[1_1_100%]"
              aria-label="Filter skills"
              placeholder="Filter skills by name, tag, or description…"
              bind:value={skillQuery}
            />
          </div>
        {/if}

        <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
          {#if visibleSkills.length === 0}
            <div class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]">No skills match that filter.</div>
          {:else}
            {#each visibleSkills as sk (sk.name)}
              {@const hasMetaBadges =
                Boolean(sk.sync_to_fleet) ||
                Boolean(sk.fleet_delivery) ||
                Boolean(sk.fleet_tags && sk.fleet_tags.length > 0) ||
                Boolean(sk.fleet_repos && sk.fleet_repos.length > 0) ||
                Boolean(sk.local_mcp_servers && sk.local_mcp_servers.length > 0) ||
                Boolean(sk.source?.source) ||
                Boolean(sk.files && sk.files.length > 0) ||
                Boolean(sk.model) ||
                Boolean(sk.mcp_servers && sk.mcp_servers.length > 0) ||
                Boolean(sk.tags && sk.tags.length > 0)}
              <article class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
                <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
                  <h3 class="m-0 text-[14px] font-semibold text-text">{sk.name}</h3>
                  <div class="flex flex-wrap items-center gap-1.5">
                    <button type="button" class="btn btn-sm" onclick={() => void editSkill(sk.name)}>
                      Edit
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      onclick={() => void deleteSkill(sk.name)}
                    >
                      Delete
                    </button>
                  </div>
                </div>
                <div class="text-[12px] text-text-soft mb-2">{sk.description || "(no description)"}</div>
                {#if hasMetaBadges}
                  <div class="flex flex-wrap items-center gap-1.5">
                    {#if sk.sync_to_fleet}
                      <Badge text="sync_to_fleet" variant="ok" />
                    {/if}
                    {#if sk.fleet_delivery}
                      <Badge text={`delivery:${sk.fleet_delivery}`} variant="info" />
                    {/if}
                    {#each sk.fleet_tags || [] as t (t)}
                      <Badge text={`tag:${t}`} variant="ok" />
                    {/each}
                    {#each sk.fleet_repos || [] as r (r)}
                      <Badge text={`repo:${r}`} variant="neutral" />
                    {/each}
                    {#if sk.source?.source}
                      <Badge text={sk.source.source} variant="info" />
                    {/if}
                    {#if sk.files && sk.files.length > 0}
                      <Badge text={`+${sk.files.length} files`} variant="neutral" />
                    {/if}
                    {#if sk.model}
                      <Badge text={sk.model} variant="info" />
                    {/if}
                    {#each sk.mcp_servers || [] as m (m)}
                      <Badge text={`mcp:${m}`} variant="info" />
                    {/each}
                    {#each sk.local_mcp_servers || [] as lm (lm)}
                      <Badge text={`local-mcp:${lm}`} variant="warn" />
                    {/each}
                    {#each sk.tags || [] as t (t)}
                      <Badge text={t} variant="neutral" />
                    {/each}
                  </div>
                {/if}
              </article>
            {/each}
          {/if}
        </div>
      {/if}
    {/if}
  </div>
</Section>
