<script lang="ts">
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import SkillEditorModal from "../components/skills/SkillEditorModal.svelte";
  import SkillRegistryModal from "../components/skills/SkillRegistryModal.svelte";
  import SkillsHealthSection from "../components/skills/SkillsHealthSection.svelte";
  import VaultFileEditor from "../components/skills/VaultFileEditor.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import { filterSkills, type SkillRecord } from "../lib/adminViews";
  import { api } from "../lib/api";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import { subtabCls } from "../lib/uiClasses";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { ctx, subRoute, embedded = false, hashPrefix = "#skills" }: Props = $props();

  const tabDefs = $derived<[string, string, string][]>([
    ["library", "Skills Library", `${hashPrefix}/library`],
    ["agent", "SOUL & Heartbeat", `${hashPrefix}/agent`],
    ["memory", "Observational Memory", `${hashPrefix}/memory`],
    ["vault", "Vault Search", `${hashPrefix}/vault`],
    ["history", "History", `${hashPrefix}/history`],
  ]);

  const activeSubRoute = $derived(
    (subRoute ?? appStore.subRoute ?? "").trim().replace(/^skills(?:\/|$)/, "")
  );

  let tab = $state("library");

  $effect(() => {
    tab = (activeSubRoute || "").trim() || "library";
  });

  let skills = $state<SkillRecord[]>([]);
  let skillsLoadedOnce = $state(false);
  let skillsLoading = $state(false);
  let skillsError = $state("");
  let skillQuery = $state("");
  const visibleSkills = $derived(filterSkills(skills, skillQuery));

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

  async function loadLibraryTab(signal: AbortSignal) {
    skillsLoading = !skillsLoadedOnce;

    skillsError = "";

    try {
      const res = await api<{ skills?: SkillRecord[] }>(
        "GET",
        "/v1/assistant/skills",
        undefined,
        { signal }
      );

      if (signal.aborted) {
        return;
      }

      skills = reconcileKeyedArray(skills, res.skills || [], (sk) => sk.name);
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

    void loadLibraryTab(ac.signal);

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
        `/v1/assistant/skills/${encodeURIComponent(name)}`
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
</script>

{#snippet skillsBody()}
  <div
    class="flex flex-wrap items-center justify-between gap-2 mb-4 border-b border-border-subtle pb-2"
  >
    <div
      class="flex flex-wrap gap-1.5 max-md:flex-nowrap max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden max-md:gap-1"
      role="tablist"
      aria-label="Skills views"
    >
      {#each tabDefs as [id, label, hash] (id)}
        <a
          href={hash}
          role="tab"
          aria-selected={tab === id ? "true" : "false"}
          class={subtabCls(tab === id)}
          onclick={(ev) => switchTab(ev, id, hash)}
        >
          {label}
        </a>
      {/each}
    </div>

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
              Boolean(sk.mcp_servers && sk.mcp_servers.length > 0) ||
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
    {@render skillsBody()}
  </Section>
{/if}
