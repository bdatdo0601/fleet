<script module lang="ts">
  export interface TLSCertInfo {
    exists?: boolean;
    needs_renewal?: boolean;
    days_remaining?: number;
    issuer?: string;
    not_after?: string;
    error?: string;
    domain?: string;
  }

  export interface TLSData {
    configured?: boolean;
    url?: string;
    domain?: string;
    zone_id?: string;
    cert?: TLSCertInfo;
    edge_loaded?: boolean;
    https_port?: number;
    dns_port?: number;
    public_a?: boolean;
    private_dns?: boolean;
    public_a_record?: string;
    public_a_in_sync?: boolean;
    public_wildcard_a_record?: string;
    public_wildcard_a_in_sync?: boolean;
    private_dns_answer?: string;
    private_dns_ok?: boolean;
    live_error?: string;
  }
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { sanitizeHttpUrl } from "../../lib/adminViews";
  import { api, shortDate } from "../../lib/api";
  import type { JsonObject } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BadgeVariant } from "../../lib/types";
  import { CARD_CLS, CODE_PRE_CLS, KV_DD_CLS, KV_DT_CLS, KV_GRID_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";

  interface Props {
    tlsData: TLSData;
    defaultZoneId?: string;
  }

  let { tlsData, defaultZoneId = "" }: Props = $props();

  let tlsLive = $state<TLSData | null>(null);
  let checkingTls = $state(false);
  let renewingTls = $state(false);
  let tlsZoneId = $state("");
  let tlsDomain = $state("");
  let tlsPolicyJson = $state("");
  let tlsPolicyInit = $state(false);

  $effect(() => {
    const z = tlsData.zone_id || defaultZoneId || "";
    const d = tlsData.domain || "";

    untrack(() => {
      if (!tlsPolicyInit && (z || d)) {
        tlsZoneId = z;
        tlsDomain = d;
        tlsPolicyInit = true;
      }
    });
  });

  async function checkLiveTls() {
    checkingTls = true;

    try {
      tlsLive = await api<TLSData>("GET", "/v1/tls?live=true");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      checkingTls = false;
    }
  }

  async function renewTlsCert() {
    renewingTls = true;

    try {
      const res = await api<{
        renewed?: boolean;
        cert?: { domain?: string; days_remaining?: number };
      }>("POST", "/v1/tls/renew", { force: false });

      appStore.toast(
        res.renewed
          ? `Renewed cert for ${res.cert?.domain}`
          : `Cert healthy (${res.cert?.days_remaining}d remaining)`,
        "ok"
      );
      tlsLive = await api<TLSData>("GET", "/v1/tls?live=true");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      renewingTls = false;
    }
  }

  async function generateTlsPolicy() {
    try {
      const pol = await api<JsonObject>(
        "GET",
        `/v1/tls/policy?zone_id=${encodeURIComponent(tlsZoneId.trim())}&domain=${encodeURIComponent(tlsDomain.trim())}`
      );

      tlsPolicyJson = JSON.stringify(pol, null, 2);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

  function tlsLiveText(d: TLSData) {
    const items: string[] = [];

    if (d.public_a) {
      const apex = d.public_a_record || "missing";
      const sync = d.public_a_in_sync ? "in sync" : "out of sync";

      if (d.public_wildcard_a_record !== undefined || d.public_wildcard_a_in_sync !== undefined) {
        const wc = d.public_wildcard_a_record || "missing";
        const host = `*.${d.domain || "domain"}`;

        items.push(`Public A: ${apex}, ${host}: ${wc} (${sync})`);
      } else {
        items.push(`Public A: ${apex} (${sync})`);
      }
    }

    if (d.private_dns) {
      items.push(
        `Mesh DNS: ${d.private_dns_answer || "no reply"} (${d.private_dns_ok ? "ok" : "error"})`
      );
    }

    if (d.live_error) {
      items.push(d.live_error);
    }

    return items.join(" · ");
  }

  function tlsStatusBadge(data: TLSData) {
    if (!data.configured) {
      const variant: BadgeVariant = "neutral";

      return { text: "not configured", variant };
    }

    const cert = data.cert || {};

    if (cert.exists && !cert.needs_renewal) {
      const variant: BadgeVariant = "ok";

      return { text: `${cert.days_remaining}d left`, variant };
    }

    if (cert.exists) {
      const variant: BadgeVariant = "warn";

      return { text: `renew soon (${cert.days_remaining}d)`, variant };
    }

    const variant: BadgeVariant = "danger";

    return { text: "missing cert", variant };
  }

  const tlsBadge = $derived(tlsStatusBadge(tlsData));
  const tlsCert = $derived(tlsData.cert || {});
  const safeTlsUrl = $derived(sanitizeHttpUrl(tlsData.url));

  const tlsLiveOk = $derived(
    Boolean(
      tlsLive &&
        (!tlsLive.public_a || tlsLive.public_a_in_sync) &&
        (!tlsLive.private_dns || tlsLive.private_dns_ok)
    )
  );
</script>

<article class={CARD_CLS}>
  <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
    <h3 class="m-0 text-[14px] font-semibold text-text">HTTPS &amp; Private Mesh DNS</h3>
    <Badge text={tlsBadge.text} variant={tlsBadge.variant} />
  </div>

  {#if tlsData.configured}
    <dl class={`${KV_GRID_CLS} mb-2`}>
      <dt class={KV_DT_CLS}>Console URL</dt>
      <dd class={KV_DD_CLS}>
        {#if safeTlsUrl}
          <a href={safeTlsUrl} class="font-mono text-[12px]">{safeTlsUrl}</a>
        {:else}
          <span class="font-mono text-[12px]">{tlsData.domain || "-"}</span>
        {/if}
      </dd>
      <dt class={KV_DT_CLS}>Certificate</dt>
      <dd class={KV_DD_CLS}>
        {tlsCert.exists
          ? `${tlsCert.issuer || "Let's Encrypt"} · expires ${shortDate(tlsCert.not_after)} (${tlsCert.days_remaining}d left)`
          : tlsCert.error || "not issued"}
      </dd>
      <dt class={KV_DT_CLS}>Edge Daemon</dt>
      <dd class={`${KV_DD_CLS} font-mono text-[12px]`}>
        {tlsData.edge_loaded ? "loaded" : "not loaded"} (:{tlsData.https_port || 443} HTTPS, :{tlsData.dns_port || 53} DNS)
      </dd>
      <dt class={KV_DT_CLS}>DNS Modes</dt>
      <dd class={KV_DD_CLS}>
        Public A ({tlsData.public_a ? "on" : "off"}) · Mesh Split-DNS ({tlsData.private_dns ? "on" : "off"})
      </dd>
    </dl>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" disabled={checkingTls} onclick={() => void checkLiveTls()}>
        Check Live
      </button>
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={renewingTls}
        onclick={() => void renewTlsCert()}
      >
        Renew Cert
      </button>
    </div>
    {#if tlsLive}
      <div class="mt-2">
        <div
          class={`flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] ${
            tlsLiveOk ? "bg-ok-bg text-ok-text" : "bg-warn-bg text-warn-text"
          }`}
        >
          {tlsLiveText(tlsLive)}
        </div>
      </div>
    {/if}
  {:else}
    <p class="text-text-soft text-[12px] m-0">
      Run `fleet tls setup --domain fleet.example.com` on the lighthouse to enable Let's
      Encrypt HTTPS (:443) and private mesh DNS (:53) for PWA installation.
    </p>
  {/if}

  <details class="mt-3.5 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3">
    <summary class="cursor-pointer font-semibold text-[13px] text-text">
      Route 53 TLS + DNS-01 IAM Policy Generator
    </summary>
    <div class="grid gap-3 min-w-0 mt-2">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
        <Field label="Route 53 Zone ID">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Z1234567890ABC" bind:value={tlsZoneId} />
          {/snippet}
        </Field>
        <Field label="TLS / DNS Domain">
          {#snippet children(id)}
            <input {id} type="text" placeholder="fleet.example.com" bind:value={tlsDomain} />
          {/snippet}
        </Field>
      </div>
      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="button" class="btn btn-sm" onclick={() => void generateTlsPolicy()}>
          Generate TLS IAM Policy
        </button>
      </div>
    </div>
    {#if tlsPolicyJson}
      <div class="mt-2">
        <div class="flex flex-wrap items-center justify-end gap-1.5 mb-2">
          <CopyButton text={tlsPolicyJson} label="Copy Policy JSON" />
        </div>
        <pre class={CODE_PRE_CLS}>{tlsPolicyJson}</pre>
      </div>
    {/if}
  </details>
</article>
