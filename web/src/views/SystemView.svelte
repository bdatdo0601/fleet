<script lang="ts">
  import { tick } from "svelte";
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import Field from "../components/Field.svelte";
  import Section from "../components/Section.svelte";
  import {
    type ExtendedOverviewData,
    filterLogText,
    formatNebulaRestartSummary,
    formatWatchdogSummary,
    type LogTailResponse,
    type NebulaStatus,
    sanitizeHttpUrl,
  } from "../lib/adminViews";
  import { api, formatBytes, formatDuration, relTime, shortDate } from "../lib/api";
  import { isBoolean, type JsonObject } from "../lib/decode";
  import { appStore } from "../lib/stores/app.svelte";
  import type { BadgeVariant, NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
  }

  interface DDNSData {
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

  interface TLSCertInfo {
    exists?: boolean;
    needs_renewal?: boolean;
    days_remaining?: number;
    issuer?: string;
    not_after?: string;
    error?: string;
    domain?: string;
  }

  interface TLSData {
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
    private_dns_answer?: string;
    private_dns_ok?: boolean;
    live_error?: string;
  }

  let { ctx, subRoute }: Props = $props();

  const TAB_DEFS: ["status" | "logs", string, string][] = [
    ["status", "Status & Network", "#system"],
    ["logs", "Service Logs", "#system/logs"],
  ];

  const LOG_SOURCES = ["serve", "edge", "ddns", "slacker", "sync", "nebula"] as const;
  const LOG_LINE_COUNTS = [100, 150, 300, 500] as const;

  const activeSubRoute = $derived(subRoute ?? appStore.subRoute);
  let tab = $state<"status" | "logs">("status");

  $effect(() => {
    if (activeSubRoute === "logs") {
      tab = "logs";
    } else if (activeSubRoute === "status" || activeSubRoute === "") {
      tab = "status";
    }
  });

  // WARNING: /v1/overview returns ExtendedOverviewData fields when overview is present.
  const ov = $derived((appStore.overview || {}) as ExtendedOverviewData);

  let statusLoading = $state(true);
  let statusError = $state("");
  let ddnsData = $state<DDNSData>({});
  let tlsData = $state<TLSData>({});
  let nebStatus = $state<NebulaStatus | null>(null);
  let restartingNebula = $state(false);
  let restartTimer: ReturnType<typeof setTimeout> | null = null;

  let ddnsLive = $state<DDNSData | null>(null);
  let checkingDdns = $state(false);
  let syncingDdns = $state(false);
  let ddnsZoneId = $state("");
  let ddnsName = $state("");
  let ddnsPolicyJson = $state("");
  let ddnsPolicyInit = $state(false);

  let tlsLive = $state<TLSData | null>(null);
  let checkingTls = $state(false);
  let renewingTls = $state(false);
  let tlsZoneId = $state("");
  let tlsDomain = $state("");
  let tlsPolicyJson = $state("");
  let tlsPolicyInit = $state(false);

  let logName = $state("serve");
  let logLines = $state(150);
  let logFilter = $state("");
  let logRes = $state<LogTailResponse | null>(null);
  let logsLoading = $state(false);
  let logsError = $state("");
  let logReloadSeq = $state(0);
  let logPreEl = $state<HTMLPreElement | null>(null);

  const filteredLogText = $derived(filterLogText(logRes, logFilter));

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function initPolicyDefaults() {
    if (!ddnsPolicyInit) {
      ddnsZoneId = ddnsData.zone_id || "";
      ddnsName = ddnsData.name || ov.settings?.lighthouse_host || "";
      ddnsPolicyInit = true;
    }

    if (!tlsPolicyInit) {
      tlsZoneId = tlsData.zone_id || ov.ddns?.zone_id || "";
      tlsDomain = tlsData.domain || "";
      tlsPolicyInit = true;
    }
  }

  async function loadSystemStatus(signal: AbortSignal) {
    statusLoading = true;
    statusError = "";

    try {
      const [ddns, tls, neb] = await Promise.all([
        api<DDNSData>("GET", "/v1/ddns", undefined, { signal }),
        api<TLSData>("GET", "/v1/tls", undefined, { signal }),
        api<NebulaStatus>("GET", "/v1/nebula/status", undefined, { signal }),
      ]);

      if (signal.aborted) {
        return;
      }

      ddnsData = ddns || {};
      tlsData = tls || {};
      nebStatus = neb || null;
      initPolicyDefaults();
      statusLoading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      statusError = err instanceof Error ? err.message : String(err);
      statusLoading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const currentTab = tab;
    const _epoch = appStore.routeEpoch;
    void _epoch;

    if (!admin || currentTab !== "status") {
      return;
    }

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    void loadSystemStatus(ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);

      if (restartTimer) {
        clearTimeout(restartTimer);
        restartTimer = null;
      }
    };
  });

  $effect(() => {
    const admin = appStore.isAdmin;
    const currentTab = tab;
    const name = logName;
    const lines = logLines;
    const _seq = logReloadSeq;
    const _epoch = appStore.routeEpoch;
    void _seq;
    void _epoch;

    if (!admin || currentTab !== "logs") {
      return;
    }

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    logsLoading = true;
    logsError = "";
    void (async () => {
      try {
        const res = await api<LogTailResponse>(
          "GET",
          `/v1/logs?name=${encodeURIComponent(name)}&lines=${lines}`,
          undefined,
          { signal: ac.signal },
        );

        if (ac.signal.aborted) {
          return;
        }

        logRes = res;
        logsLoading = false;
      } catch (err) {
        if ((err instanceof Error && err.name === "AbortError") || ac.signal.aborted) {
          return;
        }

        logsError = err instanceof Error ? err.message : String(err);
        logsLoading = false;
      }
    })();

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  $effect(() => {
    const _text = filteredLogText;
    void _text;

    if (logPreEl) {
      void tick().then(() => {
        if (logPreEl) {
          logPreEl.scrollTop = logPreEl.scrollHeight;
        }
      });
    }
  });

  async function refreshNebula() {
    try {
      nebStatus = await api<NebulaStatus>("GET", "/v1/nebula/status");
    } catch {
      nebStatus = null;
    }
  }

  async function handleRestartNebula() {
    const ok = await appStore.confirmDialog(
      "Restart Nebula",
      "Restart the lighthouse Nebula daemon now? This flushes stale relay mappings; relayed peers will re-handshake for ~1–2 seconds.",
      "Restart Nebula",
      true,
    );

    if (!ok) {
      return;
    }

    restartingNebula = true;

    try {
      await api("POST", "/v1/nebula/restart", { reason: "manual (web ui)" });
      appStore.toast("Nebula restart queued on lighthouse", "ok");
      await refreshNebula();

      if (restartTimer) {
        clearTimeout(restartTimer);
      }

      restartTimer = setTimeout(() => {
        restartTimer = null;
        void refreshNebula();
      }, 2000);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      restartingNebula = false;
    }
  }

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
        {},
      );

      appStore.toast(
        res.changed
          ? `Updated DNS: ${res.before || "none"} -> ${res.after}`
          : `DNS already up to date (${res.after})`,
        "ok",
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
        `/v1/ddns/policy?zone_id=${encodeURIComponent(ddnsZoneId.trim())}&name=${encodeURIComponent(ddnsName.trim())}`,
      );

      ddnsPolicyJson = JSON.stringify(pol, null, 2);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    }
  }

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
        "ok",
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
        `/v1/tls/policy?zone_id=${encodeURIComponent(tlsZoneId.trim())}&domain=${encodeURIComponent(tlsDomain.trim())}`,
      );

      tlsPolicyJson = JSON.stringify(pol, null, 2);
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

  function tlsLiveText(d: TLSData) {
    const items: string[] = [];

    if (d.public_a) {
      items.push(
        `Public A: ${d.public_a_record || "missing"} (${d.public_a_in_sync ? "in sync" : "out of sync"})`,
      );
    }

    if (d.private_dns) {
      items.push(
        `Mesh DNS: ${d.private_dns_answer || "no reply"} (${d.private_dns_ok ? "ok" : "error"})`,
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
</script>

{#if !appStore.isAdmin}
  <div class="empty-state">
    Admin privileges required to inspect lighthouse system internals.
  </div>
{:else}
  <header class="page-header">
    <div>
      <h1 class="page-title">Lighthouse System</h1>
      <p class="page-subtitle">PKI, cross-compiled binaries, Route 53 DDNS, and service logs</p>
    </div>
  </header>

  <div class="sub-tabs" role="tablist" aria-label="System views">
    {#each TAB_DEFS as [id, label, hash] (id)}
      <button
        type="button"
        role="tab"
        aria-selected={tab === id ? "true" : "false"}
        class={`sub-tab${tab === id ? " active" : ""}`}
        onclick={() => {
          tab = id;
          doNavigate(hash);
        }}
      >
        {label}
      </button>
    {/each}
  </div>

  {#if tab === "logs"}
    <Section title="Lighthouse Logs" className="ui-section">
      {#if logsError}
        <div class="alert-banner alert-danger">{logsError}</div>
      {:else if logsLoading && !logRes}
        <div class="loading-box">Loading logs…</div>
      {:else if logRes}
        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Service Log Tail</h3>
            <span class="mono small muted">
              {logRes.path || ""} ({formatBytes(logRes.size || 0)}{logRes.updated_at
                ? `, ${relTime(logRes.updated_at)}`
                : ""})
            </span>
          </div>

          <div class="toolbar">
            <div class="chips-row">
              {#each LOG_SOURCES as name (name)}
                <button
                  type="button"
                  class={`chip${logName === name ? " active" : ""}`}
                  onclick={() => {
                    logName = name;
                  }}
                >
                  {name}
                </button>
              {/each}
            </div>

            <select aria-label="Log lines count" bind:value={logLines}>
              {#each LOG_LINE_COUNTS as n (n)}
                <option value={n}>{n} lines</option>
              {/each}
            </select>

            <input
              type="search"
              class="grow"
              aria-label="Filter log lines"
              placeholder="Filter log lines…"
              bind:value={logFilter}
            />

            <button
              type="button"
              class="btn btn-sm"
              onclick={() => {
                logReloadSeq += 1;
              }}
            >
              Refresh Log
            </button>
            <CopyButton text={(logRes.lines || []).join("\n")} label="Copy" />
          </div>

          {#if logRes.error}
            <div class="alert-banner alert-warn mb-2">{logRes.error}</div>
          {/if}

          <pre bind:this={logPreEl} class="log-box">{filteredLogText}</pre>
        </article>
      {/if}
    </Section>
  {:else if statusError}
    <div class="alert-banner alert-danger">{statusError}</div>
  {:else if statusLoading && !nebStatus && !ddnsData.name && !tlsData.domain}
    <div class="loading-box">Loading system status…</div>
  {:else}
    {@const s = ov.server || {}}
    {@const ca = ov.ca || {}}
    {@const cfg = ov.settings || {}}
    {@const manifest = ov.manifest}
    {@const binaries = manifest?.binaries ? Object.entries(manifest.binaries).sort(([a], [b]) => a.localeCompare(b)) : []}
    {@const tlsBadge = tlsStatusBadge(tlsData)}
    {@const tlsCert = tlsData.cert || {}}
    {@const safeTlsUrl = sanitizeHttpUrl(tlsData.url)}
    {@const tlsLiveOk = Boolean(tlsLive && (!tlsLive.public_a || tlsLive.public_a_in_sync) && (!tlsLive.private_dns || tlsLive.private_dns_ok))}

    <Section title="Infrastructure & Binaries" className="ui-section">
      <div class="split-grid">
        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Lighthouse &amp; PKI</h3>
            <div class="actions-row">
              <Badge text={`CA ${ca.ca_id || "-"}`} variant="info" />
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={Boolean(nebStatus?.pending) || restartingNebula}
                onclick={() => void handleRestartNebula()}
              >
                {nebStatus?.pending ? "Restart Queued…" : "Restart Nebula"}
              </button>
            </div>
          </div>
          <dl class="kv-list">
            <dt class="kv-label">Public Host</dt>
            <dd class="kv-value mono">
              {cfg.lighthouse_host || "-"}:{cfg.lighthouse_port || "443"}/udp
            </dd>
            <dt class="kv-label">LAN IP</dt>
            <dd class="kv-value mono">{cfg.lighthouse_lan_ip || "-"}</dd>
            <dt class="kv-label">Mesh Entry</dt>
            <dd class="kv-value mono">
              {s.lighthouse_ip ?? ""}:{s.api_port ?? ""} ({s.mesh_cidr ?? ""})
            </dd>
            <dt class="kv-label">CA Fingerprint</dt>
            <dd class="kv-value mono">{ca.fingerprint || "-"}</dd>
            <dt class="kv-label">CA Expires</dt>
            <dd class="kv-value">{shortDate(ca.not_after)}</dd>
            <dt class="kv-label">Server Version</dt>
            <dd class="kv-value mono">
              {s.version ?? ""} ({s.commit ?? ""}) · {s.os ?? ""}/{s.arch ?? ""}
            </dd>
            <dt class="kv-label">Built / Uptime</dt>
            <dd class="kv-value">
              {s.built_at || "dev"} · up {formatDuration(s.uptime_seconds)}
            </dd>
            <dt class="kv-label">Relay Watchdog</dt>
            <dd class="kv-value">{formatWatchdogSummary(nebStatus)}</dd>
            <dt class="kv-label">Last Nebula Restart</dt>
            <dd class="kv-value">{formatNebulaRestartSummary(nebStatus)}</dd>
          </dl>
        </article>

        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Published Binaries</h3>
            {#if manifest}
              <Badge
                text={String(manifest.commit || "").slice(0, 7) || manifest.version || ""}
                variant="ok"
              />
            {:else}
              <Badge text="none" variant="neutral" />
            {/if}
          </div>
          {#if !manifest || binaries.length === 0}
            <div class="muted small">
              No compiled binary manifest published in ~/.fleet/bin/.
            </div>
          {:else}
            <div class="small muted mb-2">
              Version {manifest.version ?? ""} · Built {manifest.built_at || "-"}
            </div>
            <div class="table-wrap">
              <table class="responsive-table">
                <thead>
                  <tr>
                    <th>Platform</th>
                    <th>File</th>
                    <th>Size</th>
                    <th>SHA-256</th>
                  </tr>
                </thead>
                <tbody>
                  {#each binaries as [platform, entry] (platform)}
                    <tr>
                      <td data-label="Platform" class="mono cell-primary">{platform}</td>
                      <td data-label="File" class="mono small">{entry.file}</td>
                      <td data-label="Size">{formatBytes(entry.size)}</td>
                      <td data-label="SHA-256" class="cell-actions">
                        <div class="actions-row">
                          <span class="mono small">{entry.sha256.slice(0, 12)}…</span>
                          <CopyButton text={entry.sha256} />
                        </div>
                      </td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {/if}
        </article>
      </div>
    </Section>

    <Section title="DNS & TLS" className="ui-section">
      <div class="split-grid">
        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Route 53 Dynamic DNS</h3>
            <Badge
              text={ddnsData.configured ? "configured" : "not configured"}
              variant={ddnsData.configured ? "ok" : "neutral"}
            />
          </div>

          {#if ddnsData.configured}
            <dl class="kv-list mb-2">
              <dt class="kv-label">Record</dt>
              <dd class="kv-value mono">{ddnsData.name || "-"}</dd>
              <dt class="kv-label">Zone / Profile</dt>
              <dd class="kv-value mono">
                {ddnsData.zone_id || "-"} ({ddnsData.profile || "-"})
              </dd>
              <dt class="kv-label">Nameservers</dt>
              <dd class="kv-value mono">{(ddnsData.nameservers || []).join(", ") || "-"}</dd>
            </dl>
            <div class="actions-row">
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
                <div class={`alert-banner ${ddnsLive.in_sync ? "alert-ok" : "alert-warn"}`}>
                  {ddnsLiveText(ddnsLive)}
                </div>
              </div>
            {/if}
          {:else}
            <p class="muted small m-0">
              Route 53 DDNS is not configured. Run `fleet ddns setup --zone-id Z...` on the
              lighthouse after configuring AWS credentials.
            </p>
          {/if}

          <details class="details-box">
            <summary>Route 53 Least-Privilege IAM Policy Generator</summary>
            <div class="form-grid mt-2">
              <div class="form-row-2">
                <Field label="Route 53 Zone ID">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Z1234567890ABC" bind:value={ddnsZoneId} />
                  {/snippet}
                </Field>
                <Field label="DNS Record Name">
                  {#snippet children(id)}
                    <input
                      {id}
                      type="text"
                      placeholder="lighthouse.example.com"
                      bind:value={ddnsName}
                    />
                  {/snippet}
                </Field>
              </div>
              <div class="actions-row flex-end">
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => void generateDdnsPolicy()}
                >
                  Generate IAM Policy
                </button>
              </div>
            </div>
            {#if ddnsPolicyJson}
              <div class="mt-2">
                <div class="actions-row flex-end mb-2">
                  <CopyButton text={ddnsPolicyJson} label="Copy Policy JSON" />
                </div>
                <pre class="code-block">{ddnsPolicyJson}</pre>
              </div>
            {/if}
          </details>
        </article>

        <article class="card">
          <div class="card-header">
            <h3 class="card-title">HTTPS &amp; Private Mesh DNS</h3>
            <Badge text={tlsBadge.text} variant={tlsBadge.variant} />
          </div>

          {#if tlsData.configured}
            <dl class="kv-list mb-2">
              <dt class="kv-label">Console URL</dt>
              <dd class="kv-value">
                {#if safeTlsUrl}
                  <a href={safeTlsUrl} class="mono">{safeTlsUrl}</a>
                {:else}
                  <span class="mono">{tlsData.domain || "-"}</span>
                {/if}
              </dd>
              <dt class="kv-label">Certificate</dt>
              <dd class="kv-value">
                {tlsCert.exists
                  ? `${tlsCert.issuer || "Let's Encrypt"} · expires ${shortDate(tlsCert.not_after)} (${tlsCert.days_remaining}d left)`
                  : tlsCert.error || "not issued"}
              </dd>
              <dt class="kv-label">Edge Daemon</dt>
              <dd class="kv-value mono">
                {tlsData.edge_loaded ? "loaded" : "not loaded"} (:{tlsData.https_port || 443} HTTPS, :{tlsData.dns_port || 53} DNS)
              </dd>
              <dt class="kv-label">DNS Modes</dt>
              <dd class="kv-value">
                Public A ({tlsData.public_a ? "on" : "off"}) · Mesh Split-DNS ({tlsData.private_dns
                  ? "on"
                  : "off"})
              </dd>
            </dl>
            <div class="actions-row">
              <button
                type="button"
                class="btn btn-sm"
                disabled={checkingTls}
                onclick={() => void checkLiveTls()}
              >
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
                <div class={`alert-banner ${tlsLiveOk ? "alert-ok" : "alert-warn"}`}>
                  {tlsLiveText(tlsLive)}
                </div>
              </div>
            {/if}
          {:else}
            <p class="muted small m-0">
              Run `fleet tls setup --domain fleet.example.com` on the lighthouse to enable Let's
              Encrypt HTTPS (:443) and private mesh DNS (:53) for PWA installation.
            </p>
          {/if}

          <details class="details-box">
            <summary>Route 53 TLS + DNS-01 IAM Policy Generator</summary>
            <div class="form-grid mt-2">
              <div class="form-row-2">
                <Field label="Route 53 Zone ID">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Z1234567890ABC" bind:value={tlsZoneId} />
                  {/snippet}
                </Field>
                <Field label="TLS / DNS Domain">
                  {#snippet children(id)}
                    <input
                      {id}
                      type="text"
                      placeholder="fleet.example.com"
                      bind:value={tlsDomain}
                    />
                  {/snippet}
                </Field>
              </div>
              <div class="actions-row flex-end">
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => void generateTlsPolicy()}
                >
                  Generate TLS IAM Policy
                </button>
              </div>
            </div>
            {#if tlsPolicyJson}
              <div class="mt-2">
                <div class="actions-row flex-end mb-2">
                  <CopyButton text={tlsPolicyJson} label="Copy Policy JSON" />
                </div>
                <pre class="code-block">{tlsPolicyJson}</pre>
              </div>
            {/if}
          </details>
        </article>
      </div>
    </Section>
  {/if}
{/if}
