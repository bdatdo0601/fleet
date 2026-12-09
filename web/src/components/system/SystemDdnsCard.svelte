<script module lang="ts">
  export interface DDNSData {
    configured?: boolean;
    name?: string;
    zone_id?: string;
    profile?: string;
    nameservers?: string[];
    public_ip?: string;
    dns_record?: string;
    in_sync?: boolean;
    live_error?: string;
  }
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { api } from "../../lib/api";
  import { isBoolean, type JsonObject } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { CARD_CLS, CODE_PRE_CLS, KV_DD_CLS, KV_DT_CLS, KV_GRID_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";

  interface Props {
    ddnsData: DDNSData;
    defaultHost?: string;
  }

  let { ddnsData, defaultHost = "" }: Props = $props();

  let ddnsLive = $state<DDNSData | null>(null);
  let checkingDdns = $state(false);
  let syncingDdns = $state(false);
  let ddnsZoneId = $state("");
  let ddnsName = $state("");
  let ddnsPolicyJson = $state("");
  let ddnsPolicyInit = $state(false);

  $effect(() => {
    const z = ddnsData.zone_id || "";
    const n = ddnsData.name || defaultHost || "";

    untrack(() => {
      if (!ddnsPolicyInit && (z || n)) {
        ddnsZoneId = z;
        ddnsName = n;
        ddnsPolicyInit = true;
      }
    });
  });

  async function checkLiveDdns() {
    checkingDdns = true;

    try {
      ddnsLive = await api<DDNSData>("GET", "/v1/ddns?live=true");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      checkingDdns = false;
    }
  }

  async function syncDdnsNow() {
    syncingDdns = true;

    try {
      const res = await api<{ changed?: boolean; before?: string; after?: string }>(
        "POST",
        "/v1/ddns/sync",
        {}
      );

      appStore.toast(
        res.changed
          ? `Updated DNS: ${res.before || "none"} -> ${res.after}`
          : `DNS already up to date (${res.after})`,
        "ok"
      );
      ddnsLive = await api<DDNSData>("GET", "/v1/ddns?live=true");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      syncingDdns = false;
    }
  }

  async function generateDdnsPolicy() {
    try {
      const pol = await api<JsonObject>(
        "GET",
        `/v1/ddns/policy?zone_id=${encodeURIComponent(ddnsZoneId.trim())}&name=${encodeURIComponent(ddnsName.trim())}`
      );

      ddnsPolicyJson = JSON.stringify(pol, null, 2);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  function ddnsLiveText(d: DDNSData) {
    const items: string[] = [];

    if (d.public_ip) {
      items.push(`Public IP: ${d.public_ip}`);
    }

    if (d.dns_record) {
      items.push(`DNS Answer: ${d.dns_record}`);
    }

    if (isBoolean(d.in_sync)) {
      items.push(d.in_sync ? "In Sync" : "Out of Sync");
    }

    if (d.live_error) {
      items.push(`Error: ${d.live_error}`);
    }

    return items.join(" · ");
  }
</script>

<article class={CARD_CLS}>
  <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
    <h3 class="m-0 text-[14px] font-semibold text-text">Route 53 Dynamic DNS</h3>
    <Badge
      text={ddnsData.configured ? "configured" : "not configured"}
      variant={ddnsData.configured ? "ok" : "neutral"}
    />
  </div>

  {#if ddnsData.configured}
    <dl class={`${KV_GRID_CLS} mb-2`}>
      <dt class={KV_DT_CLS}>Record</dt>
      <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>{ddnsData.name || "-"}</dd>
      <dt class={KV_DT_CLS}>Zone / Profile</dt>
      <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
        {ddnsData.zone_id || "-"} ({ddnsData.profile || "-"})
      </dd>
      <dt class={KV_DT_CLS}>Nameservers</dt>
      <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
        {(ddnsData.nameservers || []).join(", ") || "-"}
      </dd>
    </dl>
    <div class="flex flex-wrap items-center gap-1.5">
      <button
        type="button"
        class="btn btn-sm"
        disabled={checkingDdns}
        onclick={() => void checkLiveDdns()}
      >
        Check Live DNS
      </button>
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={syncingDdns}
        onclick={() => void syncDdnsNow()}
      >
        Sync DNS Now
      </button>
    </div>
    {#if ddnsLive}
      <div class="mt-2">
        <div
          class={`flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] ${
            ddnsLive.in_sync ? "bg-ok-bg text-ok-text" : "bg-warn-bg text-warn-text"
          }`}
        >
          {ddnsLiveText(ddnsLive)}
        </div>
      </div>
    {/if}
  {:else}
    <p class="text-text-soft text-[12px] m-0">
      Route 53 DDNS is not configured. Run `fleet ddns setup --zone-id Z...` on the
      lighthouse after configuring AWS credentials.
    </p>
  {/if}

  <details class="mt-3.5 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3">
    <summary class="cursor-pointer font-semibold text-[13px] text-text">
      Route 53 Least-Privilege IAM Policy Generator
    </summary>
    <div class="grid gap-3 min-w-0 mt-2">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
        <Field label="Route 53 Zone ID">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Z1234567890ABC" bind:value={ddnsZoneId} />
          {/snippet}
        </Field>
        <Field label="DNS Record Name">
          {#snippet children(id)}
            <input {id} type="text" placeholder="lighthouse.example.com" bind:value={ddnsName} />
          {/snippet}
        </Field>
      </div>
      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="button" class="btn btn-sm" onclick={() => void generateDdnsPolicy()}>
          Generate IAM Policy
        </button>
      </div>
    </div>
    {#if ddnsPolicyJson}
      <div class="mt-2">
        <div class="flex flex-wrap items-center justify-end gap-1.5 mb-2">
          <CopyButton text={ddnsPolicyJson} label="Copy Policy JSON" />
        </div>
        <pre class={CODE_PRE_CLS}>{ddnsPolicyJson}</pre>
      </div>
    {/if}
  </details>
</article>
