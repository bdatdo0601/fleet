<script lang="ts">
  import SubTabs from "../components/ui/SubTabs.svelte";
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

  const parsed = $derived.by(() => {
    const isAdmin = appStore.isAdmin;

    if (isAdmin && (activeSub === "skills" || activeSub.startsWith("skills/"))) {
      return {
        section: "skills" as const,
        childSub: activeSub.slice("skills".length).replace(/^\//, ""),
      };
    }

    if (isAdmin && (activeSub === "tools" || activeSub.startsWith("tools/"))) {
      return {
        section: "tools" as const,
        childSub: activeSub.slice("tools".length).replace(/^\//, ""),
      };
    }

    if (isAdmin && (activeSub === "actions" || activeSub.startsWith("actions/"))) {
      return {
        section: "actions" as const,
        childSub: activeSub.slice("actions".length).replace(/^\//, ""),
      };
    }

    if (isAdmin && (activeSub === "triage" || activeSub.startsWith("triage/"))) {
      return {
        section: "triage" as const,
        childSub: activeSub.slice("triage".length).replace(/^\//, ""),
      };
    }

    if (activeSub === "memory" || activeSub.startsWith("memory/")) {
      return {
        section: "memory" as const,
        childSub: activeSub.slice("memory".length).replace(/^\//, ""),
      };
    }

    if (isAdmin) {
      return {
        section: "skills" as const,
        childSub: "",
      };
    }

    return {
      section: "memory" as const,
      childSub: "",
    };
  });

  const contradictionCount = $derived(Number(appStore.overview?.memory?.contradiction_count ?? 0));

  const workspaceTabs = $derived([
    { id: "skills" as const, label: "Skills" },
    { id: "tools" as const, label: "Tools" },
    { id: "actions" as const, label: "Actions" },
    { id: "triage" as const, label: "Triage" },
    { id: "memory" as const, label: "Memory", count: contradictionCount > 0 ? contradictionCount : null },
  ]);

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
  <SkillsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/skills" />
{:else if parsed.section === "tools" && appStore.isAdmin}
  <ToolsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/tools" />
{:else if parsed.section === "actions" && appStore.isAdmin}
  <ActionsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/actions" />
{:else if parsed.section === "triage" && appStore.isAdmin}
  <TriageView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/triage" />
{:else}
  <MemoryView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/memory" />
{/if}
