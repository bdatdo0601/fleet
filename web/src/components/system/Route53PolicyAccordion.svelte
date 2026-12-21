<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../../lib/api';
  import type { JsonObject } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import { CODE_PRE_CLS } from '../../lib/uiClasses';
  import CopyButton from '../CopyButton.svelte';
  import Field from '../Field.svelte';

  interface Props {
    summary: string;
    endpoint: string;
    targetParam: string;
    targetLabel: string;
    targetPlaceholder: string;
    buttonLabel: string;
    initialZoneId?: string;
    initialTarget?: string;
  }

  let {
    summary,
    endpoint,
    targetParam,
    targetLabel,
    targetPlaceholder,
    buttonLabel,
    initialZoneId = '',
    initialTarget = '',
  }: Props = $props();

  let zoneId = $state('');
  let targetValue = $state('');
  let policyJson = $state('');
  let initialized = $state(false);

  $effect(() => {
    const z = initialZoneId;
    const t = initialTarget;

    untrack(() => {
      if (!initialized && (z || t)) {
        zoneId = z;
        targetValue = t;
        initialized = true;
      }
    });
  });

  async function generatePolicy() {
    try {
      const pol = await api<JsonObject>(
        'GET',
        `${endpoint}?zone_id=${encodeURIComponent(zoneId.trim())}&${targetParam}=${encodeURIComponent(targetValue.trim())}`
      );

      policyJson = JSON.stringify(pol, null, 2);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    }
  }
</script>

<details class="mt-3.5 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3">
  <summary class="cursor-pointer font-semibold text-[13px] text-text">
    {summary}
  </summary>
  <div class="grid gap-3 min-w-0 mt-2">
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
      <Field label="Route 53 Zone ID">
        {#snippet children(id)}
          <input {id} type="text" placeholder="Z1234567890ABC" bind:value={zoneId} />
        {/snippet}
      </Field>
      <Field label={targetLabel}>
        {#snippet children(id)}
          <input {id} type="text" placeholder={targetPlaceholder} bind:value={targetValue} />
        {/snippet}
      </Field>
    </div>
    <div class="flex flex-wrap items-center justify-end gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void generatePolicy()}>
        {buttonLabel}
      </button>
    </div>
  </div>
  {#if policyJson}
    <div class="mt-2">
      <div class="flex flex-wrap items-center justify-end gap-1.5 mb-2">
        <CopyButton text={policyJson} label="Copy Policy JSON" />
      </div>
      <pre class={CODE_PRE_CLS}>{policyJson}</pre>
    </div>
  {/if}
</details>
