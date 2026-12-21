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
  import { sanitizeHttpUrl } from "../../lib/adminViews";
  import { api, shortDate } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import KeyValueList, { type KeyValueItem } from "../ui/KeyValueList.svelte";
  import Route53PolicyAccordion from "./Route53PolicyAccordion.svelte";

  interface Props {
    tlsData: TLSData;
    defaultZoneId?: string;
  }

  let { tlsData, defaultZoneId = "" }: Props = $props();

  let tlsLive = $state<TLSData | null>(null);
  let checkingTls = $state(false);
  let renewingTls = $state(false);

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

  const tlsKvItems = $derived<KeyValueItem[]>([
    { label: "Console URL", content: consoleUrlValue },
    {
      label: "Certificate",
      value: tlsCert.exists
        ? `${tlsCert.issuer || "Let's Encrypt"} · expires ${shortDate(tlsCert.not_after)} (${tlsCert.days_remaining}d left)`
        : tlsCert.error || "not issued",
    },
    {
      label: "Edge Daemon",
      value: `${tlsData.edge_loaded ? "loaded" : "not loaded"} (:${tlsData.https_port || 443} HTTPS, :${tlsData.dns_port || 53} DNS)`,
      mono: true,
    },
    {
      label: "DNS Modes",
      value: `Public A (${tlsData.public_a ? "on" : "off"}) · Mesh Split-DNS (${tlsData.private_dns ? "on" : "off"})`,
    },
  ]);
</script>

{#snippet consoleUrlValue()}
  {#if safeTlsUrl}
    <a href={safeTlsUrl} class="font-mono text-[12px]">{safeTlsUrl}</a>
  {:else}
    <span class="font-mono text-[12px]">{tlsData.domain || "-"}</span>
  {/if}
{/snippet}

<Card as="article">
  <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
    <h3 class="m-0 text-[14px] font-semibold text-text">HTTPS &amp; Private Mesh DNS</h3>
    <Badge text={tlsBadge.text} variant={tlsBadge.variant} />
  </div>

  {#if tlsData.configured}
    <KeyValueList items={tlsKvItems} className="mb-2" />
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
      <AlertBanner variant={tlsLiveOk ? "ok" : "warn"} className="mt-2">
        {tlsLiveText(tlsLive)}
      </AlertBanner>
    {/if}
  {:else}
    <p class="text-text-soft text-[12px] m-0">
      Run `fleet tls setup --domain fleet.example.com` on the lighthouse to enable Let's
      Encrypt HTTPS (:443) and private mesh DNS (:53) for PWA installation.
    </p>
  {/if}

  <Route53PolicyAccordion
    summary="Route 53 TLS + DNS-01 IAM Policy Generator"
    endpoint="/v1/tls/policy"
    targetParam="domain"
    targetLabel="TLS / DNS Domain"
    targetPlaceholder="fleet.example.com"
    buttonLabel="Generate TLS IAM Policy"
    initialZoneId={tlsData.zone_id || defaultZoneId || ""}
    initialTarget={tlsData.domain || ""}
  />
</Card>
