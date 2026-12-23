<script lang="ts">
  import {
    checkAccountHealth,
    deleteGrant,
    listAccounts,
    listGrants,
    listProviders,
    type SessionGrant,
    saveGrant,
    type ToolAccount,
    type ToolProvider,
  } from '../../lib/toolplaneApi';
  import { INPUT_CLS } from '../../lib/uiClasses';
  import AlertBanner from '../ui/AlertBanner.svelte';

  let providers = $state<ToolProvider[]>([]);
  let accounts = $state<ToolAccount[]>([]);
  let grants = $state<SessionGrant[]>([]);
  let grantId = $state('');
  let grantDesc = $state('');
  let grantPacks = $state('');
  let grantAllowCode = $state(false);
  let errorMsg = $state('');
  let notice = $state('');

  async function refresh() {
    errorMsg = '';

    try {
      const [p, a, g] = await Promise.all([listProviders(), listAccounts(), listGrants()]);
      providers = p;
      accounts = a;
      grants = g;
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to load accounts and grants';
    }
  }

  $effect(() => {
    void refresh();
  });

  async function onCheckHealth(id: string) {
    errorMsg = '';

    try {
      const updated = await checkAccountHealth(id);
      notice = `${updated.id}: ${updated.status || 'checked'}`;
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Health probe failed';
    }
  }

  async function onSaveGrant() {
    errorMsg = '';

    try {
      const packs = grantPacks
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);

      await saveGrant({
        id: grantId.trim(),
        description: grantDesc.trim(),
        packs,
        effects: ['query'],
        allow_code_exec: grantAllowCode,
      });
      notice = `Saved grant "${grantId.trim()}".`;
      grantId = '';
      grantDesc = '';
      grantPacks = '';
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to save grant';
    }
  }

  async function onDeleteGrant(id: string) {
    errorMsg = '';

    try {
      await deleteGrant(id);
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to delete grant';
    }
  }
</script>

<div class="flex flex-col gap-4">
  {#if errorMsg}<AlertBanner variant="danger">{errorMsg}</AlertBanner>{/if}
  {#if notice}<AlertBanner variant="ok">{notice}</AlertBanner>{/if}

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <h3 class="mb-2 text-sm font-semibold text-text">Providers ({providers.length}) & Accounts ({accounts.length})</h3>
    {#if accounts.length === 0}
      <p class="text-xs text-text-muted">No accounts bound yet. Bind 1Password refs via <code>fleet tools</code> or <code>op.bind_account</code>.</p>
    {:else}
      <div class="flex flex-col gap-2">
        {#each accounts as acc (acc.id)}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs">
            <div>
              <code class="font-semibold text-text">{acc.id}</code>
              <span class="ml-2 text-text-muted">{acc.provider_id} · {acc.status || 'unverified'}</span>
              {#if acc.op_ref}
                <div class="text-[11px] text-text-muted">{acc.op_ref}</div>
              {/if}
            </div>
            <button type="button" class="btn btn-sm" onclick={() => void onCheckHealth(acc.id)}>Dual-Probe</button>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <h3 class="mb-2 text-sm font-semibold text-text">Session Grants ({grants.length})</h3>
    <div class="mb-3 grid gap-2 sm:grid-cols-4">
      <input class={INPUT_CLS} placeholder="grant-id (e.g. ro-triage)" bind:value={grantId} />
      <input class={INPUT_CLS} placeholder="Description" bind:value={grantDesc} />
      <input class={INPUT_CLS} placeholder="packs (comma-separated)" bind:value={grantPacks} />
      <div class="flex items-center gap-2">
        <label class="flex items-center gap-1 text-xs text-text-muted">
          <input type="checkbox" bind:checked={grantAllowCode} />
          code_exec
        </label>
        <button type="button" class="btn btn-primary btn-sm" disabled={!grantId.trim()} onclick={() => void onSaveGrant()}>
          Save
        </button>
      </div>
    </div>
    {#each grants as g (g.id)}
      <div class="mb-1.5 flex flex-wrap items-center justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs">
        <div>
          <code class="font-semibold text-text">{g.id}</code>
          <span class="ml-2 text-text-muted">{g.description || 'Narrowing grant'}</span>
          {#if g.packs?.length}
            <span class="ml-2 text-[11px] text-text-muted">packs: {g.packs.join(', ')}</span>
          {/if}
        </div>
        <button type="button" class="btn btn-sm btn-ghost" onclick={() => void onDeleteGrant(g.id)}>Revoke</button>
      </div>
    {/each}
  </div>
</div>
