<script lang="ts">
  import type { SkillRecord } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import Field from "../Field.svelte";

  function buildSkillTemplate(packSlug = "") {
    const clean = packSlug.trim();

    if (clean) {
      return `---
name: ${clean}
description: Guidance for using the ${clean} Tool Pack
tags: [assistant]
tool_packs: [${clean}]
mcp_servers: [${clean}]
---

# Instructions

Describe step-by-step how the assistant should use tools in the \`${clean}\` pack.
`;
    }

    return `---
name: my-skill
description: Short 1-line summary for progressive skill discovery
tags: [assistant]
# fleet_tags: [laptop]
# fleet_delivery: mcp
# exposure: personal_devices
# fleet_repos: [fleet]
# tool_packs: [my-pack]
# mcp_servers: [my-mcp]
# local_mcp_servers: [chrome]
---

# Instructions

Describe step-by-step how the assistant should execute this workflow using Fleet and Vault tools.
`;
  }

  interface Props {
    existing?: SkillRecord | null;
    initialPackSlug?: string;
    onSaved?: () => void | Promise<void>;
    onNavigate?: (hash: string) => void;
  }

  let { existing = null, initialPackSlug = "", onSaved, onNavigate }: Props = $props();

  const isNew = $derived(!existing);
  let name = $state("");
  let content = $state(buildSkillTemplate());
  let saving = $state(false);

  const linkedPacks = $derived.by(() => {
    const seen = new Set<string>();

    for (const item of existing?.tool_packs ?? []) {
      if (item.trim()) {
        seen.add(item.trim());
      }
    }

    for (const item of existing?.mcp_servers ?? []) {
      if (item.trim()) {
        seen.add(item.trim());
      }
    }

    return [...seen].sort();
  });

  $effect(() => {
    if (existing) {
      name = existing.name;
      content = existing.content || "";
    } else if (initialPackSlug) {
      name = initialPackSlug.trim();
      content = buildSkillTemplate(initialPackSlug);
    } else {
      name = "";
      content = buildSkillTemplate();
    }
  });

  function openPack(slug: string) {
    const target = `#agent/tools/packs/${encodeURIComponent(slug)}`;
    appStore.closeModal();

    if (onNavigate) {
      onNavigate(target);
    } else {
      appStore.navigate(target);
    }
  }

  async function saveSkill() {
    if (saving) {
      return;
    }

    const slug = name.trim();

    if (!slug) {
      appStore.toast("Skill name is required", "warn");

      return;
    }

    saving = true;

    try {
      await api("PUT", `/v1/assistant/skills/${encodeURIComponent(slug)}`, { content });
      appStore.toast(`Saved skill ${slug}`, "ok");
      appStore.closeModal();

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  <Field label="Skill Slug">
    {#snippet children(id)}
      <input
        {id}
        type="text"
        disabled={!isNew}
        placeholder="e.g. morning-briefing"
        bind:value={name}
      />
    {/snippet}
  </Field>

  {#if linkedPacks.length > 0}
    <div class="flex flex-wrap items-center gap-1.5 text-xs">
      <span class="text-text-muted">Associated Tool Packs / MCP:</span>
      {#each linkedPacks as slug (slug)}
        <button type="button" class="btn btn-sm" onclick={() => openPack(slug)}>
          pack:{slug} →
        </button>
      {/each}
    </div>
  {/if}

  <Field label="SKILL.md Content">
    {#snippet children(id)}
      <textarea
        {id}
        rows={16}
        class="block w-full flex-auto min-h-[320px] px-3.5 py-3 rounded-[8px] border border-border bg-code-bg text-text font-mono text-[12.5px] leading-[1.55] [tab-size:2] whitespace-pre-wrap wrap-break-word resize-y hover:border-border-strong max-md:text-[16px] max-md:min-h-[240px] max-md:px-3 max-md:py-2.5"
        bind:value={content}
        onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void saveSkill())}
      ></textarea>
    {/snippet}
  </Field>

  <div class="flex flex-wrap items-center gap-1.5">
    <button
      type="button"
      class="btn btn-primary"
      disabled={saving}
      onclick={() => void saveSkill()}
    >
      {saving ? "Saving…" : "Save Skill"}
    </button>
  </div>
</div>
