<script lang="ts">
  import type { SkillRecord } from "../../lib/adminViews";
  import { readPackDetail, type ToolPack } from "../../lib/toolplaneApi";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    pack: ToolPack;
    skills?: SkillRecord[];
    onSelectTool?: (toolId: string) => void;
    onNavigate?: (hash: string) => void;
    onCreateLinkedSkill?: (packSlug: string) => void;
  }

  let { pack, skills = [], onSelectTool, onNavigate, onCreateLinkedSkill }: Props = $props();
  let skillContent = $state("");
  let loadError = $state("");

  const linkedSkills = $derived.by(() => {
    const slug = pack.slug.toLowerCase();
    const skillName = (pack.skill_name ?? "").toLowerCase();

    return skills.filter((sk) => {
      const skName = sk.name.toLowerCase();

      if (skName === slug || (skillName !== "" && skName === skillName)) {
        return true;
      }

      const packRefs = (sk.tool_packs ?? []).map((p) => p.toLowerCase());
      const mcpRefs = (sk.mcp_servers ?? []).map((m) => m.toLowerCase());

      return packRefs.includes(slug) || mcpRefs.includes(slug);
    });
  });

  async function loadPack(slug: string) {
    loadError = "";
    skillContent = "";

    try {
      const res = await readPackDetail(slug);
      skillContent = res.content ?? "";
    } catch (err) {
      loadError = err instanceof Error ? err.message : "Failed to load pack details";
    }
  }

  $effect(() => {
    void loadPack(pack.slug);
  });

  function nav(hash: string) {
    onNavigate?.(hash);
  }
</script>

<div class="flex flex-col gap-3 rounded-[10px] border border-border bg-surface p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h3 class="text-base font-semibold text-text">{pack.title || pack.slug}</h3>
      <p class="text-xs text-text-muted">{pack.description || "No description provided."}</p>
    </div>
    <div class="flex flex-wrap gap-1.5 text-[11px] font-medium">
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">{pack.runtime}</span>
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">
        profile: {pack.exposure?.profile || "personal"}
      </span>
      <span class="rounded border border-border px-2 py-0.5 text-text-muted">
        approval: {pack.approval?.default || "writes_only"}
      </span>
      {#if pack.has_sqlite}
        <span class="rounded border border-border px-2 py-0.5 text-text-muted">SQLite</span>
      {/if}
    </div>
  </div>

  <div class="flex flex-wrap items-center justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs">
    <div class="flex flex-wrap items-center gap-2">
      <span class="font-semibold text-text">Associated Skill Configuration</span>
      {#if linkedSkills.length > 0}
        {#each linkedSkills as sk (sk.name)}
          <span class="rounded border border-border px-1.5 py-0.5 font-mono text-[11px] text-text">
            {sk.name}
          </span>
        {/each}
      {:else if pack.skill_name}
        <span class="rounded border border-border px-1.5 py-0.5 font-mono text-[11px] text-text-muted">
          {pack.skill_name} (bundled)
        </span>
      {:else}
        <span class="text-text-muted">No skill linked to this pack yet.</span>
      {/if}
    </div>
    <div class="flex flex-wrap gap-1.5">
      {#if linkedSkills.length > 0}
        {#each linkedSkills as sk (sk.name)}
          <button
            type="button"
            class="btn btn-sm btn-primary"
            onclick={() => nav(`#agent/skills/edit/${encodeURIComponent(sk.name)}`)}
          >
            Configure Skill →
          </button>
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => nav(`#agent/skills/library/${encodeURIComponent(sk.name)}`)}
          >
            View in Library
          </button>
        {/each}
      {:else if onCreateLinkedSkill}
        <button
          type="button"
          class="btn btn-sm btn-primary"
          onclick={() => onCreateLinkedSkill(pack.slug)}
        >
          Create Linked Skill
        </button>
      {/if}
    </div>
  </div>

  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  {#if pack.tools && pack.tools.length > 0}
    <div class="flex flex-col gap-1.5">
      <h4 class="text-xs font-semibold uppercase tracking-wide text-text-muted">
        Tools ({pack.tools.length})
      </h4>
      <div class="flex flex-col gap-1">
        {#each pack.tools as t (t.id)}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface-alt px-2.5 py-1.5">
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <code class="text-xs font-medium text-text">{t.id}</code>
                <span class={`rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase ${t.effect === "query" ? "bg-surface text-text-muted" : "bg-amber-500/15 text-amber-600 dark:text-amber-300"}`}>
                  {t.effect}
                </span>
              </div>
              {#if t.description}
                <p class="truncate text-xs text-text-muted">{t.description}</p>
              {/if}
            </div>
            {#if onSelectTool}
              <button type="button" class="btn btn-sm" onclick={() => onSelectTool(t.id)}>
                Run
              </button>
            {/if}
          </div>
        {/each}
      </div>
    </div>
  {/if}

  {#if skillContent}
    <div class="flex flex-col gap-1">
      <h4 class="text-xs font-semibold uppercase tracking-wide text-text-muted">SKILL.md</h4>
      <pre class="max-h-72 overflow-auto rounded-[6px] border border-border-subtle bg-surface-alt p-3 text-xs text-text">{skillContent}</pre>
    </div>
  {/if}
</div>
