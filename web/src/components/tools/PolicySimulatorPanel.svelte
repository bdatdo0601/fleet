<script lang="ts">
  import {
    deletePolicy,
    getJevConfig,
    type JevConfig,
    listPolicies,
    type PolicyRule,
    type SimulateResult,
    saveJevConfig,
    savePolicy,
    simulateAccess,
  } from '../../lib/toolplaneApi';
  import { INPUT_CLS } from '../../lib/uiClasses';
  import AlertBanner from '../ui/AlertBanner.svelte';

  let policies = $state<PolicyRule[]>([]);
  let floorText = $state('');

  let jev = $state<JevConfig>({
    enabled: false,
    model: 'typesafe/jev-1.16',
    guarded_tools: ['fleet.spawn', 'fleet.message', 'code_exec'],
    safe_threshold: 0.9,
    suspicious_threshold: 0.7,
    timeout_ms: 1500,
  });

  let ruleId = $state('');
  let ruleDesc = $state('');
  let ruleCedar = $state('permit (principal is Fleet::Session, action == Fleet::Action::"invoke", resource == Fleet::Tool::"fleet.spawn") when { principal.profile == "personal" };');
  let simTool = $state('fleet.spawn');
  let simProfile = $state<'personal' | 'work'>('personal');
  let simGrant = $state('');
  let simResult = $state<SimulateResult | null>(null);
  let errorMsg = $state('');
  let notice = $state('');

  async function refresh() {
    errorMsg = '';

    try {
      const [polRes, jevRes] = await Promise.all([listPolicies(), getJevConfig()]);
      policies = polRes.policies ?? [];
      floorText = polRes.floor ?? '';
      jev = jevRes;
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to load policy state';
    }
  }

  $effect(() => {
    void refresh();
  });

  async function onSavePolicy() {
    errorMsg = '';
    notice = '';

    try {
      await savePolicy({ id: ruleId.trim(), description: ruleDesc.trim(), cedar: ruleCedar, enabled: true });
      notice = `Saved Cedar policy "${ruleId.trim()}".`;
      ruleId = '';
      ruleDesc = '';
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to save policy';
    }
  }

  async function onRemovePolicy(id: string) {
    errorMsg = '';

    try {
      await deletePolicy(id);
      await refresh();
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to remove policy';
    }
  }

  async function onToggleJev() {
    errorMsg = '';

    try {
      jev = await saveJevConfig({ ...jev, enabled: !jev.enabled });
      notice = `Jev risk guard ${jev.enabled ? 'enabled' : 'disabled'}.`;
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Failed to update Jev config';
    }
  }

  async function onSimulate() {
    errorMsg = '';

    try {
      simResult = await simulateAccess({
        tool_id: simTool,
        principal: { kind: 'session', id: 'sim', profile: simProfile, grant: simGrant },
      });
    } catch (err) {
      errorMsg = err instanceof Error ? err.message : 'Simulation failed';
    }
  }
</script>

<div class="flex flex-col gap-4">
  {#if errorMsg}<AlertBanner variant="danger">{errorMsg}</AlertBanner>{/if}
  {#if notice}<AlertBanner variant="ok">{notice}</AlertBanner>{/if}

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h3 class="text-sm font-semibold text-text">Fast Jev Risk Guard</h3>
        <p class="text-xs text-text-muted">Model: {jev.model} · Guarded: {jev.guarded_tools.join(', ')}</p>
      </div>
      <button type="button" class={`btn btn-sm ${jev.enabled ? 'btn-primary' : ''}`} onclick={() => void onToggleJev()}>
        {jev.enabled ? 'Enabled' : 'Disabled'}
      </button>
    </div>
  </div>

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <h3 class="mb-2 text-sm font-semibold text-text">Access Simulator</h3>
    <div class="grid gap-2 sm:grid-cols-4">
      <input class={INPUT_CLS} placeholder="Tool ID (e.g. fleet.spawn)" bind:value={simTool} />
      <select class={INPUT_CLS} bind:value={simProfile}>
        <option value="personal">profile: personal</option>
        <option value="work">profile: work</option>
      </select>
      <input class={INPUT_CLS} placeholder="Optional grant ID" bind:value={simGrant} />
      <button type="button" class="btn btn-primary btn-sm" onclick={() => void onSimulate()}>Simulate</button>
    </div>
    {#if simResult}
      <div class="mt-3 rounded-[6px] border border-border-subtle bg-surface-alt p-2.5 text-xs">
        <strong>Decision: {simResult.decision.toUpperCase()}</strong>
        <span class="ml-2 text-text-muted">{simResult.reason}</span>
        {#if simResult.matched_policies?.length}
          <div class="mt-1 text-text-muted">Matched: {simResult.matched_policies.join(', ')}</div>
        {/if}
      </div>
    {/if}
  </div>

  <div class="rounded-[10px] border border-border bg-surface p-4">
    <h3 class="mb-2 text-sm font-semibold text-text">Custom Cedar Policies ({policies.length})</h3>
    <div class="mb-3 flex flex-col gap-2">
      <div class="grid gap-2 sm:grid-cols-2">
        <input class={INPUT_CLS} placeholder="policy-id" bind:value={ruleId} />
        <input class={INPUT_CLS} placeholder="Short description" bind:value={ruleDesc} />
      </div>
      <textarea rows="4" class={`${INPUT_CLS} font-mono text-xs`} bind:value={ruleCedar}></textarea>
      <div>
        <button type="button" class="btn btn-primary btn-sm" disabled={!ruleId.trim()} onclick={() => void onSavePolicy()}>
          Save Policy
        </button>
      </div>
    </div>
    {#each policies as pol (pol.id)}
      <div class="mb-2 rounded-[6px] border border-border-subtle bg-surface-alt p-2.5">
        <div class="flex items-center justify-between gap-2">
          <code class="text-xs font-semibold text-text">{pol.id}</code>
          <button type="button" class="btn btn-sm btn-ghost" onclick={() => void onRemovePolicy(pol.id)}>Delete</button>
        </div>
        <pre class="mt-1 overflow-auto text-[11px] text-text-muted">{pol.cedar}</pre>
      </div>
    {/each}
    {#if floorText}
      <details class="mt-2">
        <summary class="cursor-pointer text-xs text-text-muted">View built-in safety floor (default.cedar)</summary>
        <pre class="mt-1 max-h-60 overflow-auto rounded border border-border-subtle bg-surface-alt p-2 text-[11px] text-text-muted">{floorText}</pre>
      </details>
    {/if}
  </div>
</div>
