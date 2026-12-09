<script lang="ts">
  import type { MobileApprovalResponse } from "../../lib/adminViews";
  import { shortDate } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import CopyButton from "../CopyButton.svelte";

  interface Props {
    resp: MobileApprovalResponse;
    onDone?: () => void;
  }

  let { resp, onDone }: Props = $props();

  const lh = $derived(resp.lighthouse || {});
  const certText = $derived(String(resp.cert || "").trim());
  const caText = $derived(String(resp.ca || "").trim());

  function handleDone() {
    appStore.closeModal();
    onDone?.();
  }
</script>

<div class="grid gap-3 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-ok-bg text-ok-text">
    {resp.name} approved at {resp.ip} (expires {shortDate(resp.not_after)}).
  </div>

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-[12px] font-semibold text-text-muted">Certificate (paste into Mobile Nebula)</span>
      <CopyButton text={resp.cert || ""} />
    </div>
    <pre class="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0">{certText}</pre>
  </div>

  <div class="flex flex-col gap-[5px] min-w-0">
    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-[12px] font-semibold text-text-muted">CA Certificate</span>
      <CopyButton text={resp.ca || ""} />
    </div>
    <pre class="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0">{caText}</pre>
  </div>

  <div class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3">
    <h3 class="m-0 text-[14px] font-semibold text-text mb-2">Lighthouse Host Settings</h3>
    <dl class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-3.5 gap-y-1.5 text-[13px] m-0 max-md:grid-cols-1 max-md:gap-x-0 max-md:gap-y-0.5">
      <dt class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]">Mesh IP</dt>
      <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-[12px]">{lh.ip || "10.213.0.1"}</dd>
      <dt class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]">Lighthouse</dt>
      <dd class="text-text min-w-0 wrap-anywhere break-words m-0">yes</dd>
      <dt class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]">Address</dt>
      <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-[12px]">{lh.address || "-"}</dd>
      <dt class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]">Relay</dt>
      <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-[12px]">{lh.ip || "10.213.0.1"} (add under Relays in Mobile Nebula)</dd>
    </dl>
  </div>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn btn-primary" onclick={handleDone}>Done</button>
  </div>
</div>
