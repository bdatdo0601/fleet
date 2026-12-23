<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import AgentRolesSection from "../components/skills/AgentRolesSection.svelte";
  import SkillEditorModal from "../components/skills/SkillEditorModal.svelte";
  import SkillRegistryModal from "../components/skills/SkillRegistryModal.svelte";
  import SkillsHealthSection from "../components/skills/SkillsHealthSection.svelte";
  import VaultFileEditor from "../components/skills/VaultFileEditor.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { filterSkills, type SkillRecord } from "../lib/adminViews";
  import { api, createAbortScope } from "../lib/api";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import { listAdminPacks, type ToolPack } from "../lib/toolplaneApi";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { ctx, subRoute, embedded = false, hashPrefix = "#skills" }: Props = $props();

  type SkillsTabId = "library" | "roles" | "agent" | "memory" | "vault" | "history";

  const skillTabs: readonly { id: SkillsTabId; label: string }[] = [
    { id: "library", label: "Skills Library" },
    { id: "roles", label: "Agent Roles" },
    { id: "agent", label: "SOUL & Style" },
    { id: "memory", label: "Memory" },
    { id: "vault", label: "Vault Search" },
    { id: "history", label: "History" },
  ];

  const activeSubRoute = $derived(
    (subRoute ?? appStore.subRoute ?? "").trim().replace(/^skills(?:\/|$)/, "")
  );

  function parseSkillsTab(raw: string) {
    const clean = raw.trim();

    if (clean.startsWith("edit/") || clean.startsWith("library/") || clean.startsWith("new/")) {
      return "library" satisfies SkillsTabId;
    }

    switch (clean) {
      case "roles":
      case "agent":
      case "memory":
      case "vault":
      case "history":
        return clean satisfies SkillsTabId;
      default:
        return "library" satisfies SkillsTabId;
    }
  }

  let tab = $state<SkillsTabId>("library");

  $effect(() => {
    tab = parseSkillsTab(activeSubRoute);
  });

  let skills = $state<SkillRecord[]>([]);
  let packs = $state<ToolPack[]>([]);
  let skillsLoadedOnce = $state(false);
  let skillsLoading = $state(false);
  let skillsError = $state("");
  let skillQuery = $state("");
  let deepLinkHandled = $state("");

  const visibleSkills = $derived(filterSkills(skills, skillQuery));

  function linkedPacksForSkill(sk: SkillRecord) {
    const skName = sk.name.toLowerCase();

    const refs = new Set([
      ...(sk.tool_packs ?? []).map((p) => p.toLowerCase()),
      ...(sk.mcp_servers ?? []).map((m) => m.toLowerCase()),
    ]);

    return packs.filter((pk) => {
      const pkSlug = pk.slug.toLowerCase();
      const pkSkill = (pk.skill_name ?? "").toLowerCase();

      return pkSlug === skName || (pkSkill !== "" && pkSkill === skName) || refs.has(pkSlug);
    });
  }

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

  function switchTab(id: SkillsTabId) {
    tab = id;
    doNavigate(`${hashPrefix}/${id}`);
  }

  async function loadLibraryTab(signal: AbortSignal) {
    skillsLoading = !skillsLoadedOnce;

    skillsError = "";

    const emptyPacks: ToolPack[] = [];

    try {
      const [res, loadedPacks] = await Promise.all([
        api<{ skills?: SkillRecord[] }>("GET", "/v1/assistant/skills", undefined, { signal }),
        listAdminPacks().catch(() => emptyPacks),
      ]);

      if (signal.aborted) {
        return;
      }

      skills = reconcileKeyedArray(skills, res.skills || [], (sk) => sk.name);
      packs = loadedPacks;
      skillsError = "";
      skillsLoadedOnce = true;
      skillsLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      skillsError = err instanceof Error ? err.message : String(err);
      skillsLoading = false;
    }
  }

  $effect(() => {
    const currentTab = tab;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    if (currentTab !== "library") {
      return;
    }

    const scope = createAbortScope(ctx?.signal);

    if (!scope.signal.aborted) {
      void loadLibraryTab(scope.signal);
    }

    return scope.dispose;
  });

  $effect(() => {
    const raw = activeSubRoute.trim();

    if (!raw || deepLinkHandled === raw) {
      return;
    }

    if (raw.startsWith("edit/")) {
      const slug = decodeURIComponent(raw.slice("edit/".length));

      if (slug) {
        deepLinkHandled = raw;
        void editSkill(slug);
      }
    } else if (raw.startsWith("library/")) {
      const slug = decodeURIComponent(raw.slice("library/".length));

      if (slug) {
        deepLinkHandled = raw;
        skillQuery = slug;
      }
    } else if (raw.startsWith("new/")) {
      const packSlug = decodeURIComponent(raw.slice("new/".length));

      if (packSlug) {
        deepLinkHandled = raw;
        appStore.openModal(`New Skill for ${packSlug}`, SkillEditorModal, {
          existing: null,
          initialPackSlug: packSlug,
          onSaved: doRefresh,
          onNavigate: doNavigate,
        });
      }
    }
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
        `/v1/assistant/skills/${encodeURIComponent(name)}`
      );

      appStore.openModal(`Edit ${detail.skill.name}`, SkillEditorModal, {
        existing: detail.skill,
        onSaved: doRefresh,
        onNavigate: doNavigate,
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
      true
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
</script>

{#snippet skillsBody()}
  <div class="flex flex-wrap items-center justify-between gap-2 mb-4">
    <SubTabs
      tabs={skillTabs}
      active={tab}
      ariaLabel="Skills views"
      className="mb-0 flex-1"
      onSelect={switchTab}
    />

    {#if embedded && tab === "library"}
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" onclick={openRegistry}>
          Install from Registry
        </button>
        <button type="button" class="btn btn-sm btn-primary" onclick={openNewSkill}>
          New Skill
        </button>
      </div>
    {/if}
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
            relPath="_agent/STYLE.md"
            title="STYLE.md"
            hint="Fleet-wide communication style guide (installed on Macs via `fleet style install` and used by the Assistant)."
            signal={ctx?.signal}
          />
        </div>
      </div>
    {:else if tab === "roles"}
      <AgentRolesSection />
    {:else if tab === "memory"}
      <Card className="grid gap-2">
        <h3 class="m-0 text-[14px] font-semibold">Moved to Unified Memory</h3>
        <p class="m-0 text-xs text-text-soft">
          Legacy flat-file REFLECTIONS.md and OBSERVATIONS.md have been retired and migrated into Fleet's unified memory database with compaction, recall FTS, and evidence tracking.
        </p>
        <div>
          <a href="#memory" class="btn btn-sm btn-primary" onclick={(ev) => { ev.preventDefault(); doNavigate("#memory"); }}>
            Open Unified Memory
          </a>
        </div>
      </Card>
    {:else if tab === "vault" || tab === "history"}
      <SkillsHealthSection tab={tab} signal={ctx?.signal} onRefresh={doRefresh} />
    {:else if skillsError && !skillsLoadedOnce}
      <AlertBanner variant="danger" role="alert">{skillsError}</AlertBanner>
    {:else if skillsLoading && skills.length === 0}
      <EmptyState description="Loading skills…" />
    {:else if skills.length === 0}
      {#if skillsError}
        <AlertBanner variant="danger" role="alert" className="mb-3">{skillsError}</AlertBanner>
      {/if}
      <EmptyState description="No skills yet in _skills/. Create one or ask the assistant in #chat to draft a SKILL.md." />
    {:else}
      {#if skillsError}
        <AlertBanner variant="danger" role="alert" className="mb-3">{skillsError}</AlertBanner>
      {/if}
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
          <EmptyState description="No skills match that filter." />
        {:else}
          {#each visibleSkills as sk (sk.name)}
            {@const linkedPacks = linkedPacksForSkill(sk)}
            {@const hasMetaBadges =
              Boolean(sk.plugin_name) ||
              Boolean(sk.exposure) ||
              Boolean(sk.sync_to_fleet) ||
              Boolean(sk.fleet_delivery) ||
              Boolean(sk.fleet_tags && sk.fleet_tags.length > 0) ||
              Boolean(sk.fleet_repos && sk.fleet_repos.length > 0) ||
              Boolean(sk.local_mcp_servers && sk.local_mcp_servers.length > 0) ||
              Boolean(sk.source?.source) ||
              Boolean(sk.files && sk.files.length > 0) ||
              Boolean(sk.model) ||
              Boolean(sk.tool_packs && sk.tool_packs.length > 0) ||
              Boolean(sk.mcp_servers && sk.mcp_servers.length > 0) ||
              linkedPacks.length > 0 ||
              Boolean(sk.tags && sk.tags.length > 0)}
            <Card as="article">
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
                  {#if sk.plugin_name}
                    <Badge text={`plugin:${sk.plugin_name}`} variant="info" />
                  {/if}
                  {#if sk.exposure}
                    <Badge text={`scope:${sk.exposure}`} variant="neutral" />
                  {/if}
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
                  {#each linkedPacks as pk (pk.slug)}
                    <button
                      type="button"
                      class="rounded border border-accent/40 bg-accent/10 px-1.5 py-0.5 text-[11px] font-medium text-accent hover:bg-accent/20"
                      onclick={() => doNavigate(`#agent/tools/packs/${encodeURIComponent(pk.slug)}`)}
                    >
                      pack:{pk.slug} ({pk.tool_count}) →
                    </button>
                  {/each}
                  {#each (sk.tool_packs || []).filter((tp) => !linkedPacks.some((pk) => pk.slug === tp)) as tp (tp)}
                    <button
                      type="button"
                      class="rounded border border-border px-1.5 py-0.5 text-[11px] font-medium text-text-muted hover:bg-surface-alt"
                      onclick={() => doNavigate(`#agent/tools/packs/${encodeURIComponent(tp)}`)}
                    >
                      pack:{tp} →
                    </button>
                  {/each}
                  {#each (sk.mcp_servers || []).filter((m) => !(linkedPacks.some((pk) => pk.slug === m) || (sk.tool_packs || []).includes(m))) as m (m)}
                    <button
                      type="button"
                      class="rounded border border-border px-1.5 py-0.5 text-[11px] font-medium text-info hover:bg-surface-alt"
                      onclick={() => doNavigate(`#agent/tools/packs/${encodeURIComponent(m)}`)}
                    >
                      mcp:{m} →
                    </button>
                  {/each}
                  {#each sk.local_mcp_servers || [] as lm (lm)}
                    <Badge text={`local-mcp:${lm}`} variant="warn" />
                  {/each}
                  {#each sk.tags || [] as t (t)}
                    <Badge text={t} variant="neutral" />
                  {/each}
                </div>
              {/if}
            </Card>
          {/each}
        {/if}
      </div>
    {/if}
  </div>
{/snippet}

{#if embedded}
  {@render skillsBody()}
{:else}
  <Section
    title="Skills & Second Brain"
    subtitle="Markdown vault SKILL.md library, frozen agent roles, and directives"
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
    {@render skillsBody()}
  </Section>
{/if}
