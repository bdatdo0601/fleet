<script lang="ts">
  import LayerSetupCard from "../components/LayerSetupCard.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { isAssistantAvailable } from "../lib/layers";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import ActionsView from "./ActionsView.svelte";
  import MemoryView from "./MemoryView.svelte";
  import SkillsView from "./SkillsView.svelte";
  import ToolsView from "./ToolsView.svelte";
  import TriageView from "./TriageView.svelte";

  interface Props {
    ctx?: NavContext;
    subRoute?: string;
  }

  let { ctx, subRoute = "" }: Props = $props();

  const activeSub = $derived((subRoute || appStore.subRoute || "").trim());
  const assistantReady = $derived(!appStore.overview || isAssistantAvailable(appStore.overview));

  const ADMIN_SECTIONS = ["skills", "tools", "actions", "triage"] as const;

  function parseAdminSubRoute(raw: string) {
    for (const section of ADMIN_SECTIONS) {
      if (raw === section || raw.startsWith(`${section}/`)) {
        return {
          section,
          childSub: raw.slice(section.length).replace(/^\//, ""),
        };
      }
    }

    return null;
  }

  const parsed = $derived.by(() => {
    if (activeSub === "memory" || activeSub.startsWith("memory/")) {
      return {
        section: "memory" as const,
        childSub: activeSub.slice("memory".length).replace(/^\//, ""),
      };
    }

    if (!appStore.isAdmin) {
      return {
        section: "memory" as const,
        childSub: "",
      };
    }

    const matched = parseAdminSubRoute(activeSub);

    if (matched) {
      return matched;
    }

    return assistantReady
      ? { section: "skills" as const, childSub: "" }
      : { section: "tools" as const, childSub: "" };
  });

  const contradictionCount = $derived(Number(appStore.overview?.memory?.contradiction_count ?? 0));

  const workspaceTabs = $derived(
    assistantReady
      ? [
          { id: "skills" as const, label: "Skills" },
          { id: "tools" as const, label: "Tools" },
          { id: "actions" as const, label: "Actions" },
          { id: "triage" as const, label: "Triage" },
          { id: "memory" as const, label: "Memory", count: contradictionCount > 0 ? contradictionCount : null },
        ]
      : [
          { id: "tools" as const, label: "Tools" },
          { id: "memory" as const, label: "Memory", count: contradictionCount > 0 ? contradictionCount : null },
        ]
  );

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }
</script>

<header class="mb-4 flex flex-wrap items-center justify-between gap-x-[14px] gap-y-[10px] max-md:items-start">
  <div>
    <h1 class="fn-heading m-0 text-[20px] font-bold">Agent</h1>
    <p class="m-0 mt-0.5 text-[13px] text-text-soft">
      {#if appStore.isAdmin}
        Skills library, Tool Packs, MCP integrations, sandbox &amp; host policy, actions, triage, and shared memory graph
      {:else}
        Shared cross-harness memory graph &amp; reflector
      {/if}
    </p>
  </div>
</header>

{#if appStore.isAdmin}
  <SubTabs
    tabs={workspaceTabs}
    active={parsed.section}
    ariaLabel="Agent workspace sections"
    className="mb-4"
    onSelect={(id) => doNavigate(`#agent/${id}`)}
  />
{/if}

{#if parsed.section === "skills" && appStore.isAdmin}
  {#if assistantReady}
    <SkillsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/skills" />
  {:else}
    <LayerSetupCard
      badge="Layer 2 · Assistant"
      title="Assistant Skills require Layer 2"
      description="Enable the Fleet Assistant layer on your lighthouse to manage assistant vault skills and roles."
      command="fleet setup assistant"
      onNavigateOverview={() => doNavigate("#overview")}
    />
  {/if}
{:else if parsed.section === "tools" && appStore.isAdmin}
  <ToolsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/tools" />
{:else if parsed.section === "actions" && appStore.isAdmin}
  {#if assistantReady}
    <ActionsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/actions" />
  {:else}
    <LayerSetupCard
      badge="Layer 2 · Assistant"
      title="Composer Actions require Layer 2"
      description="Enable the Fleet Assistant layer on your lighthouse to configure chat actions and extraction pipelines."
      command="fleet setup assistant"
      onNavigateOverview={() => doNavigate("#overview")}
    />
  {/if}
{:else if parsed.section === "triage" && appStore.isAdmin}
  {#if assistantReady}
    <TriageView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/triage" />
  {:else}
    <LayerSetupCard
      badge="Layer 2 · Assistant"
      title="Event Triage requires Layer 2"
      description="Enable the Fleet Assistant layer on your lighthouse to run digesting, briefings, and event triage."
      command="fleet setup assistant"
      onNavigateOverview={() => doNavigate("#overview")}
    />
  {/if}
{:else}
  <MemoryView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/memory" />
{/if}
