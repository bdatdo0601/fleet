<script lang="ts">
  import type { MobileApprovalResponse } from '../../lib/adminViews';
  import { shortDate } from '../../lib/api';
  import { appStore } from '../../lib/stores/app.svelte';
  import { CODE_PRE_CLS } from '../../lib/uiClasses';
  import CopyButton from '../CopyButton.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import KeyValueList, { type KeyValueItem } from '../ui/KeyValueList.svelte';

  interface Props {
    resp: MobileApprovalResponse;
    onDone?: () => void;
  }

  let { resp, onDone }: Props = $props();

  const lh = $derived(resp.lighthouse || {});
  const certText = $derived(String(resp.cert || '').trim());
  const caText = $derived(String(resp.ca || '').trim());
  const certQrSrc = $derived(String(resp.cert_qr_data_uri || '').trim());
  const caQrSrc = $derived(String(resp.ca_qr_data_uri || '').trim());

  const lighthouseItems = $derived<KeyValueItem[]>([
    { label: 'Mesh IP', value: lh.ip || '10.213.0.1', mono: true },
    { label: 'Lighthouse', value: 'yes' },
    { label: 'Address', value: lh.address || '-', mono: true },
    { label: 'Relay', value: `${lh.ip || '10.213.0.1'} (add under Relays in Mobile Nebula)`, mono: true },
  ]);

  function handleDone() {
    appStore.closeModal();
    onDone?.();
  }
</script>

<div class="grid gap-3 min-w-0">
  <AlertBanner variant="ok">
    {resp.name} approved at {resp.ip} (expires {shortDate(resp.not_after)}).
  </AlertBanner>

  {#if certQrSrc}
    <Card>
      <div class="grid gap-2 justify-items-start">
        <div class="grid gap-0.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">Certificate QR</h3>
          <p class="m-0 text-[12px] text-text-soft">
            Scan in Mobile Nebula -&gt; Site -&gt; Certificate -&gt; QR Code (keeps your existing key and CA).
          </p>
        </div>
        <div class="bg-white p-3 rounded-[8px] inline-block">
          <img src={certQrSrc} alt={`Nebula certificate QR code for ${resp.name}`} class="block w-[220px] h-[220px]" />
        </div>
      </div>
    </Card>
  {/if}

  {#if caQrSrc}
    <details class="rounded-[10px] border border-border-subtle bg-surface px-3 py-2">
      <summary class="cursor-pointer text-[12px] font-semibold text-text-muted">
        Show CA QR (only needed for new device setup)
      </summary>
      <div class="pt-2">
        <div class="bg-white p-3 rounded-[8px] inline-block">
          <img src={caQrSrc} alt={`Nebula CA QR code for ${resp.name}`} class="block w-[200px] h-[200px]" />
        </div>
      </div>
    </details>
  {/if}

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-[12px] font-semibold text-text-muted">Certificate (paste into Mobile Nebula)</span>
      <CopyButton text={resp.cert || ''} />
    </div>
    <pre class={CODE_PRE_CLS}>{certText}</pre>
  </div>

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-[12px] font-semibold text-text-muted">CA Certificate</span>
      <CopyButton text={resp.ca || ''} />
    </div>
    <pre class={CODE_PRE_CLS}>{caText}</pre>
  </div>

  <Card>
    <h3 class="m-0 text-[14px] font-semibold text-text mb-2">Lighthouse Host Settings</h3>
    <KeyValueList items={lighthouseItems} />
  </Card>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn btn-primary" onclick={handleDone}>Done</button>
  </div>
</div>
