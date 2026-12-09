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

<div class="form-grid">
  <div class="alert-banner alert-ok">
    {resp.name} approved at {resp.ip} (expires {shortDate(resp.not_after)}).
  </div>

  <div class="field">
    <div class="actions-row flex-between">
      <span class="field-label">Certificate (paste into Mobile Nebula)</span>
      <CopyButton text={resp.cert || ""} />
    </div>
    <pre class="code-block">{certText}</pre>
  </div>

  <div class="field">
    <div class="actions-row flex-between">
      <span class="field-label">CA Certificate</span>
      <CopyButton text={resp.ca || ""} />
    </div>
    <pre class="code-block">{caText}</pre>
  </div>

  <div class="card">
    <h3 class="card-title mb-2">Lighthouse Host Settings</h3>
    <dl class="kv-list">
      <dt class="kv-label">Mesh IP</dt>
      <dd class="kv-value mono">{lh.ip || "10.213.0.1"}</dd>
      <dt class="kv-label">Lighthouse</dt>
      <dd class="kv-value">yes</dd>
      <dt class="kv-label">Address</dt>
      <dd class="kv-value mono">{lh.address || "-"}</dd>
      <dt class="kv-label">Relay</dt>
      <dd class="kv-value mono">{lh.ip || "10.213.0.1"} (add under Relays in Mobile Nebula)</dd>
    </dl>
  </div>

  <div class="actions-row flex-end">
    <button type="button" class="btn btn-primary" onclick={handleDone}>Done</button>
  </div>
</div>
