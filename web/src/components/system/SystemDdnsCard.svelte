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
  import { api } from "../../lib/api";
  import { isBoolean } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import KeyValueList, { type KeyValueItem } from "../ui/KeyValueList.svelte";
  import Route53PolicyAccordion from "./Route53PolicyAccordion.svelte";

  interface Props {
    ddnsData: DDNSData;
    defaultHost?: string;
  }

  let { ddnsData, defaultHost = "" }: Props = $props();

  let ddnsLive = $state<DDNSData | null>(null);
  let checkingDdns = $state(false);
  let syncingDdns = $state(false);

  const ddnsItems = $derived<KeyValueItem[]>([
    { label: "Record", value: ddnsData.name || "-", mono: true },
    { label: "Zone / Profile", value: `${ddnsData.zone_id || "-"} (${ddnsData.profile || "-"})`, mono: true },
    { label: "Nameservers", value: (ddnsData.nameservers || []).join(", ") || "-", mono: true },
  ]);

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

<Card as="article">
  <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
    <h3 class="m-0 text-[14px] font-semibold text-text">Route 53 Dynamic DNS</h3>
    <Badge
      text={ddnsData.configured ? "configured" : "not configured"}
      variant={ddnsData.configured ? "ok" : "neutral"}
    />
  </div>

  {#if ddnsData.configured}
    <KeyValueList items={ddnsItems} className="mb-2" />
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
      <AlertBanner variant={ddnsLive.in_sync ? "ok" : "warn"} className="mt-2">
        {ddnsLiveText(ddnsLive)}
      </AlertBanner>
    {/if}
  {:else}
    <p class="text-text-soft text-[12px] m-0">
      Route 53 DDNS is not configured. Run `fleet ddns setup --zone-id Z...` on the
      lighthouse after configuring AWS credentials.
    </p>
  {/if}

  <Route53PolicyAccordion
    summary="Route 53 Least-Privilege IAM Policy Generator"
    endpoint="/v1/ddns/policy"
    targetParam="name"
    targetLabel="DNS Record Name"
    targetPlaceholder="lighthouse.example.com"
    buttonLabel="Generate IAM Policy"
    initialZoneId={ddnsData.zone_id || ""}
    initialTarget={ddnsData.name || defaultHost || ""}
  />
</Card>
