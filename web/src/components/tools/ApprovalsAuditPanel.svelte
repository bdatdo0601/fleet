<script lang="ts">
  import {
    type AuditEntry,
    decideApproval,
    listApprovals,
    listAudit,
    type ToolApproval,
  } from '../../lib/toolplaneApi';
  import AlertBanner from '../ui/AlertBanner.svelte';

  interface Props {
    highlightId?: string;
  }

  let { highlightId = '' }: Props = $props();
  let approvals = $state<ToolApproval[]>([]);
  let audit = $state<AuditEntry[]>([]);
  let errorMsg = $state('');
  let busyId = $state('');

  async function refresh() {
    errorMsg = '';

    try {
      const [aprs, aud] = await Promise.all([listApprovals(), listAudit(50)]);
      approvals = aprs;
      audit = aud;
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to load approvals and audit log';
    }
  }

  $effect(() => {
    void refresh();
  });

  async function decide(id: string, status: 'approved' | 'denied') {
    busyId = id;
    errorMsg = '';

    try {
      await decideApproval(id, status);
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to record decision';
    } finally {
      busyId = '';
    }
  }
</script>

<div class="flex flex-col gap-4">
  {#if errorMsg}<AlertBanner variant="danger">{errorMsg}</AlertBanner>{/if}

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <div class="mb-2 flex items-center justify-between">
      <h3 class="text-sm font-semibold text-text">Unified Approvals ({approvals.length})</h3>
      <button type="button" class="btn btn-sm" onclick={() => void refresh()}>Refresh</button>
    </div>
    {#if approvals.length === 0}
      <p class="text-xs text-text-muted">No pending or recent approvals.</p>
    {:else}
      <div class="flex flex-col gap-2">
        {#each approvals as apr (apr.id)}
          <div class={`rounded-[6px] border p-3 text-xs ${highlightId === apr.id ? 'border-accent bg-accent/5' : 'border-border-subtle bg-surface-alt'}`}>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <code class="font-semibold text-text">{apr.tool_id}</code>
                <span class="rounded border border-border px-1.5 py-0.5 text-[10px] uppercase text-text-muted">{apr.status}</span>
                {#if apr.web_only}
                  <span class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-600 dark:text-amber-300">web-only</span>
                {/if}
              </div>
              <span class="text-text-muted">{apr.principal_kind}:{apr.principal_id}</span>
            </div>
            <p class="mt-1 text-text">{apr.summary}</p>
            {#if apr.reason}
              <p class="mt-0.5 text-text-muted">{apr.reason}</p>
            {/if}
            {#if apr.status === 'pending'}
              <div class="mt-2 flex gap-2">
                <button type="button" class="btn btn-primary btn-sm" disabled={busyId === apr.id} onclick={() => void decide(apr.id, 'approved')}>
                  Approve
                </button>
                <button type="button" class="btn btn-sm" disabled={busyId === apr.id} onclick={() => void decide(apr.id, 'denied')}>
                  Deny
                </button>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <h3 class="mb-2 text-sm font-semibold text-text">Audit Log ({audit.length})</h3>
    {#if audit.length === 0}
      <p class="text-xs text-text-muted">No recorded invocations yet.</p>
    {:else}
      <div class="overflow-x-auto">
        <table class="w-full text-left text-xs">
          <thead>
            <tr class="border-b border-border-subtle text-text-muted">
              <th class="py-1 pr-3">Tool</th>
              <th class="py-1 pr-3">Caller</th>
              <th class="py-1 pr-3">Decision</th>
              <th class="py-1 pr-3">Latency</th>
            </tr>
          </thead>
          <tbody>
            {#each audit as row (row.id)}
              <tr class="border-b border-border-subtle/60">
                <td class="py-1 pr-3 font-mono">{row.tool_id}</td>
                <td class="py-1 pr-3 text-text-muted">{row.principal_kind}:{row.principal_id}</td>
                <td class="py-1 pr-3 uppercase">{row.decision}</td>
                <td class="py-1 pr-3 text-text-muted">{row.duration_ms}ms</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </div>
</div>
