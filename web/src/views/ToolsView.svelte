<script lang="ts">
  import AccountsGrantsPanel from '../components/tools/AccountsGrantsPanel.svelte';
  import ApprovalsAuditPanel from '../components/tools/ApprovalsAuditPanel.svelte';
  import PackDetailPanel from '../components/tools/PackDetailPanel.svelte';
  import PolicySimulatorPanel from '../components/tools/PolicySimulatorPanel.svelte';
  import ToolPlayground from '../components/tools/ToolPlayground.svelte';
  import AlertBanner from '../components/ui/AlertBanner.svelte';
  import EmptyState from '../components/ui/EmptyState.svelte';
  import { listAdminPacks, migrateLegacyTools, type ToolPack } from '../lib/toolplaneApi';
  import type { NavContext } from '../lib/types';

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  let { subRoute = '' }: Props = $props();

  type Tab = 'packs' | 'playground' | 'policy' | 'accounts' | 'approvals';

  const initialApprovalId = $derived(subRoute.startsWith('approvals/') ? subRoute.slice('approvals/'.length) : '');
  let tab = $state<Tab>('packs');
  let packs = $state<ToolPack[]>([]);
  let selectedSlug = $state('');
  let playgroundTool = $state('');
  let errorMsg = $state('');
  let notice = $state('');

  $effect(() => {
    if (initialApprovalId) {
      tab = 'approvals';
    }
  });

  const selectedPack = $derived(packs.find((p) => p.slug === selectedSlug) ?? packs[0] ?? null);

  async function refresh() {
    errorMsg = '';

    try {
      packs = await listAdminPacks();

      if (!selectedSlug && packs.length > 0) {
        selectedSlug = packs[0].slug;
      }
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to load Tool Plane packs';
    }
  }

  $effect(() => {
    void refresh();
  });

  async function onMigrate() {
    errorMsg = '';

    try {
      const res = await migrateLegacyTools();
      notice = `Migration complete: ${JSON.stringify(res)}`;
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Migration failed';
    }
  }
</script>

<div class="mx-auto flex w-full max-w-[1200px] flex-col gap-4 p-4">
  <header class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-xl font-semibold text-text">Tools</h1>
      <p class="text-xs text-text-muted">Unified Skill Packs, Cedar Policy, Jev Guard, 1Password Accounts, Code Mode, and HITL Approvals.</p>
    </div>
    <div class="flex gap-2">
      <button type="button" class="btn btn-sm" onclick={() => void onMigrate()}>Migrate Legacy</button>
      <button type="button" class="btn btn-sm" onclick={() => void refresh()}>Refresh</button>
    </div>
  </header>

  <nav class="flex flex-wrap gap-1 border-b border-border pb-2" aria-label="Tools sections">
    {#each [['packs', 'Skill Packs'], ['playground', 'Playground & Code'], ['policy', 'Policy & Simulator'], ['accounts', 'Accounts & Grants'], ['approvals', 'Approvals & Audit']] as const as [id, label] (id)}
      <button
        type="button"
        class={`btn btn-sm ${tab === id ? 'btn-primary' : 'btn-ghost'}`}
        onclick={() => (tab = id)}
      >
        {label}
      </button>
    {/each}
  </nav>

  {#if errorMsg}<AlertBanner variant="danger">{errorMsg}</AlertBanner>{/if}
  {#if notice}<AlertBanner variant="ok">{notice}</AlertBanner>{/if}

  {#if tab === 'packs'}
    {#if packs.length === 0}
      <EmptyState title="No Skill Packs registered" description="Built-in packs and installed plugins appear here automatically." />
    {:else}
      <div class="grid gap-4 md:grid-cols-[280px_minmax(0,1fr)]">
        <div class="flex flex-col gap-1.5">
          {#each packs as pk (pk.slug)}
            <button
              type="button"
              class={`flex flex-col items-start rounded-[8px] border px-3 py-2 text-left transition ${selectedPack?.slug === pk.slug ? 'border-accent bg-accent/10' : 'border-border bg-surface hover:bg-surface-alt'}`}
              onclick={() => (selectedSlug = pk.slug)}
            >
              <span class="text-sm font-medium text-text">{pk.title || pk.slug}</span>
              <span class="text-[11px] text-text-muted">{pk.runtime} · {pk.tool_count} tools</span>
            </button>
          {/each}
        </div>
        {#if selectedPack}
          <PackDetailPanel
            pack={selectedPack}
            onSelectTool={(id) => {
              playgroundTool = id;
              tab = 'playground';
            }}
          />
        {/if}
      </div>
    {/if}
  {:else if tab === 'playground'}
    <ToolPlayground {packs} initialTool={playgroundTool} />
  {:else if tab === 'policy'}
    <PolicySimulatorPanel />
  {:else if tab === 'accounts'}
    <AccountsGrantsPanel />
  {:else if tab === 'approvals'}
    <ApprovalsAuditPanel highlightId={initialApprovalId} />
  {/if}
</div>
