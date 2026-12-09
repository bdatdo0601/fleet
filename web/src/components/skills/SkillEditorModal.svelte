<script lang="ts">
  import type { SkillRecord } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  const DEFAULT_SKILL_TEMPLATE = `---
name: my-skill
description: Short 1-line summary for progressive skill discovery
tags: [assistant]
# fleet_tags: [laptop]
# fleet_delivery: mcp
# fleet_repos: [fleet]
# mcp_servers: [my-mcp]
# local_mcp_servers: [chrome]
---

# Instructions

Describe step-by-step how the assistant should execute this workflow using Fleet and Vault tools.
`;

  interface Props {
    existing?: SkillRecord | null;
    onSaved?: () => void | Promise<void>;
  }

  let { existing = null, onSaved }: Props = $props();

  const isNew = $derived(!existing);
  let name = $state("");
  let content = $state(DEFAULT_SKILL_TEMPLATE);
  let saving = $state(false);

  $effect(() => {
    name = existing ? existing.name : "";
    content = existing ? existing.content || "" : DEFAULT_SKILL_TEMPLATE;
  });

  async function saveSkill() {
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

<div class="stack">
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

  <Field label="SKILL.md Content">
    {#snippet children(id)}
      <textarea {id} rows={16} class="vault-editor-textarea" bind:value={content}></textarea>
    {/snippet}
  </Field>

  <div class="actions-row">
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
