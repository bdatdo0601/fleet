<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";

  interface AgentRoleItem {
    slug: string;
    name: string;
    description?: string;
    source: string;
    role_sha256: string;
    raw_markdown?: string;
  }

  let roles = $state<AgentRoleItem[]>([]);
  let loading = $state(true);
  let editingSlug = $state("");
  let editingContent = $state("");
  let saving = $state(false);

  async function loadRoles() {
    loading = true;

    try {
      const res = await api<{ roles?: AgentRoleItem[] }>("GET", "/v1/assistant/roles");
      roles = res.roles || [];
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to load roles", "error");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void loadRoles();
  });

  async function selectRole(slug: string) {
    try {
      const res = await api<{ role: AgentRoleItem }>("GET", `/v1/assistant/roles/${encodeURIComponent(slug)}`);
      editingSlug = res.role.slug;
      editingContent = res.role.raw_markdown || "";
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to read role", "error");
    }
  }

  function startNewRole() {
    editingSlug = "";
    editingContent = `---\nname: New Role\ndescription: Focused agent instructions\nmode: read_only\n---\nYou are a focused specialist.\n`;
  }

  async function saveRole(ev: SubmitEvent) {
    ev.preventDefault();
    const slug = editingSlug.trim().toLowerCase();

    if (!slug || saving) {
      return;
    }

    saving = true;

    try {
      await api("PUT", `/v1/assistant/roles/${encodeURIComponent(slug)}`, { content: editingContent });
      appStore.toast(`Saved role ${slug}`, "ok");
      await loadRoles();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save role", "error");
    } finally {
      saving = false;
    }
  }

  async function deleteRole(slug: string) {
    const ok = await appStore.confirmDialog("Delete Role?", `Delete Vault role _agents/${slug}.md?`, "Delete", true);

    if (!ok) {
      return;
    }

    try {
      await api("DELETE", `/v1/assistant/roles/${encodeURIComponent(slug)}`);
      appStore.toast(`Deleted role ${slug}`, "ok");

      if (editingSlug === slug) {
        editingSlug = "";
        editingContent = "";
      }

      await loadRoles();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to delete role", "error");
    }
  }
</script>

<div class="grid gap-3">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <span class="text-xs text-text-soft">Precedence: repo .fleet/agents -&gt; .agents/agents -&gt; Vault _agents</span>
    <button type="button" class="btn btn-sm btn-primary" onclick={startNewRole}>+ New Role</button>
  </div>

  {#if loading && roles.length === 0}
    <EmptyState description="Loading agent roles…" />
  {:else if roles.length === 0 && !editingContent}
    <EmptyState description="No agent roles defined yet in _agents/." />
  {:else}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-2.5">
      {#each roles as r (r.slug)}
        <Card className="grid gap-1.5">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <strong class="text-xs font-mono">{r.slug}</strong>
            <Badge text={r.source} variant="info" />
          </div>
          <div class="text-xs text-text-soft">{r.description || r.name}</div>
          <div class="font-mono text-[10.5px] text-text-soft">{`sha256: ${r.role_sha256.slice(0, 12)}`}</div>
          <div class="flex gap-1.5">
            <button type="button" class="btn btn-sm" onclick={() => void selectRole(r.slug)}>Edit</button>
            {#if r.source === "vault:_agents"}
              <button type="button" class="btn btn-sm btn-danger" onclick={() => void deleteRole(r.slug)}>Delete</button>
            {/if}
          </div>
        </Card>
      {/each}
    </div>
  {/if}

  {#if editingContent}
    <Card>
      <form class="grid gap-3" onsubmit={saveRole}>
        <Field label="Role Slug">
          {#snippet children(id)}
            <input {id} type="text" placeholder="reviewer" bind:value={editingSlug} />
          {/snippet}
        </Field>
        <Field label="Markdown Definition">
          {#snippet children(id)}
            <textarea {id} rows={10} class="font-mono text-xs" bind:value={editingContent}></textarea>
          {/snippet}
        </Field>
        <div class="flex justify-end gap-1.5">
          <button type="button" class="btn btn-sm" onclick={() => { editingContent = ""; }}>Close</button>
          <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>Save to _agents/</button>
        </div>
      </form>
    </Card>
  {/if}
</div>
