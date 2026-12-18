<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import ActionsView from "./ActionsView.svelte";
  import MemoryView from "./MemoryView.svelte";
  import SkillsView from "./SkillsView.svelte";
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

  const pendingProposals = $derived(Number(appStore.overview?.memory?.pending_proposals ?? 0));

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
        Skills library, composer actions, directives, observational memory, and shared cross-harness memory
      {:else}
        Shared cross-harness memory store &amp; curator
      {/if}
    </p>
  </div>

  {#if appStore.isAdmin}
    <fieldset
      class="inline-flex items-center gap-0.5 rounded-[10px] border border-border-subtle bg-surface-alt p-[3px]"
      aria-label="Agent workspace sections"
    >
      <button
        type="button"
        class={`inline-flex cursor-pointer items-center gap-1.5 rounded-[7px] border-0 px-3 py-1.5 [font:inherit] text-[12.5px] transition-[background-color,color,box-shadow] duration-150 ${parsed.section === "skills" ? "bg-surface font-semibold text-text shadow-btn" : "bg-transparent font-medium text-text-muted hover:text-text"}`}
        aria-pressed={parsed.section === "skills" ? "true" : "false"}
        onclick={() => doNavigate("#agent/skills")}
      >
        Skills
      </button>
      <button
        type="button"
        class={`inline-flex cursor-pointer items-center gap-1.5 rounded-[7px] border-0 px-3 py-1.5 [font:inherit] text-[12.5px] transition-[background-color,color,box-shadow] duration-150 ${parsed.section === "actions" ? "bg-surface font-semibold text-text shadow-btn" : "bg-transparent font-medium text-text-muted hover:text-text"}`}
        aria-pressed={parsed.section === "actions" ? "true" : "false"}
        onclick={() => doNavigate("#agent/actions")}
      >
        Actions
      </button>
      <button
        type="button"
        class={`inline-flex cursor-pointer items-center gap-1.5 rounded-[7px] border-0 px-3 py-1.5 [font:inherit] text-[12.5px] transition-[background-color,color,box-shadow] duration-150 ${parsed.section === "triage" ? "bg-surface font-semibold text-text shadow-btn" : "bg-transparent font-medium text-text-muted hover:text-text"}`}
        aria-pressed={parsed.section === "triage" ? "true" : "false"}
        onclick={() => doNavigate("#agent/triage")}
      >
        Triage
      </button>
      <button
        type="button"
        class={`inline-flex cursor-pointer items-center gap-1.5 rounded-[7px] border-0 px-3 py-1.5 [font:inherit] text-[12.5px] transition-[background-color,color,box-shadow] duration-150 ${parsed.section === "memory" ? "bg-surface font-semibold text-text shadow-btn" : "bg-transparent font-medium text-text-muted hover:text-text"}`}
        aria-pressed={parsed.section === "memory" ? "true" : "false"}
        onclick={() => doNavigate("#agent/memory")}
      >
        <span>Memory</span>
        {#if pendingProposals > 0}
          <span class="inline-flex h-[17px] min-w-[17px] items-center justify-center rounded-full bg-accent-soft px-[5px] text-[10.5px] leading-none font-bold text-accent-text">
            {pendingProposals}
          </span>
        {/if}
      </button>
    </fieldset>
  {/if}
</header>

{#if parsed.section === "skills" && appStore.isAdmin}
  <SkillsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/skills" />
{:else if parsed.section === "actions" && appStore.isAdmin}
  <ActionsView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/actions" />
{:else if parsed.section === "triage" && appStore.isAdmin}
  <TriageView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/triage" />
{:else}
  <MemoryView {ctx} subRoute={parsed.childSub} embedded={true} hashPrefix="#agent/memory" />
{/if}
