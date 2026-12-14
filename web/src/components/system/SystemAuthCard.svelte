<script module lang="ts">
  export interface AuthConfigView {
    enabled?: boolean;
    issuer?: string;
    client_id?: string;
    has_client_secret?: boolean;
    session_ttl_days?: number;
    cookie_domain?: string;
    require_cli_admin_session?: boolean;
    cli_admin_session_ttl_minutes?: number;
  }

  export interface AuthIdentityClaims {
    actor_type?: string;
    sub?: string;
    email?: string;
    groups?: string[];
  }

  export interface AuthPluginOverview {
    name: string;
    subdomain: string;
    exposure: string;
    auth_mode: string;
    cookie_scope: string;
    groups?: string[];
    machine_paths?: string[];
    issuer_exempt?: boolean;
  }

  export interface AuthStatusData {
    config?: AuthConfigView;
    jwks_kid?: string;
    ssh_ca_pub?: string;
    has_ssh_ca?: boolean;
    revocation_epoch?: number;
    device?: string;
    identity?: AuthIdentityClaims | null;
    mesh_domain?: string;
    callback_url?: string;
    active_devices?: number;
    revoked_devices?: number;
    plugins?: AuthPluginOverview[];
  }
</script>

<script lang="ts">
  import { sanitizeHttpUrl } from "../../lib/adminViews";
  import {
    CARD_CLS,
    KV_DD_CLS,
    KV_DT_CLS,
    KV_GRID_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";

  interface Props {
    authStatus: AuthStatusData | null;
  }

  let { authStatus }: Props = $props();

  const cfg = $derived(authStatus?.config ?? {});
  const enabled = $derived(Boolean(cfg.enabled));
  const issuerUrl = $derived(sanitizeHttpUrl(cfg.issuer || ""));
  const identity = $derived(authStatus?.identity ?? null);
  const isHumanSession = $derived(identity?.actor_type === "human");
  const userLabel = $derived(identity?.email || identity?.sub || "-");
  const pluginsList = $derived(authStatus?.plugins ?? []);
  const meshDomain = $derived(authStatus?.mesh_domain || "");
  const coreHost = $derived(meshDomain || "fleet");

  const groupsLabel = $derived(
    identity?.groups && identity.groups.length > 0 ? identity.groups.join(", ") : "-"
  );

  function pluginHost(sub: string) {
    return meshDomain ? `${sub}.${meshDomain}` : sub;
  }

  function formatList(vals?: string[], emptyText = "-") {
    return vals && vals.length > 0 ? vals.join(", ") : emptyText;
  }
</script>

<article class={CARD_CLS}>
  <div class="flex flex-wrap items-center justify-between gap-2 mb-3">
    <h3 class="m-0 text-[14px] font-semibold text-text">Auth &amp; Security Overview</h3>
    <div class="flex flex-wrap gap-1.5">
      <Badge text={enabled ? "OIDC Enabled" : "OIDC Disabled"} variant={enabled ? "ok" : "neutral"} />
      {#if authStatus?.has_ssh_ca}
        <Badge text="SSH CA Ready" variant="ok" />
      {/if}
      {#if authStatus}
        <Badge text={`Epoch #${authStatus.revocation_epoch ?? 0}`} variant="neutral" />
        {#if (authStatus.active_devices ?? 0) > 0}
          <Badge
            text={`${authStatus.active_devices} active · ${authStatus.revoked_devices ?? 0} revoked`}
            variant="neutral"
          />
        {/if}
      {/if}
    </div>
  </div>

  {#if !authStatus}
    <p class="m-0 text-[13px] text-text-soft">Core auth status unavailable.</p>
  {:else}
    <dl class={KV_GRID_CLS}>
      <dt class={KV_DT_CLS}>OIDC Issuer</dt>
      <dd class={KV_DD_CLS}>
        {#if issuerUrl}
          <a href={issuerUrl} target="_blank" rel="noopener">{cfg.issuer}</a>
        {:else}
          {cfg.issuer || "Not configured"}
        {/if}
      </dd>

      <dt class={KV_DT_CLS}>Client &amp; Cookie</dt>
      <dd class={KV_DD_CLS}>
        {cfg.client_id || "-"} · {cfg.cookie_domain || "host"} ({cfg.session_ttl_days ?? 7}d sliding)
      </dd>

      {#if authStatus.callback_url}
        <dt class={KV_DT_CLS}>OIDC Callback</dt>
        <dd class={`${KV_DD_CLS} flex items-center gap-2`}>
          <span class="truncate font-mono text-[12px]">{authStatus.callback_url}</span>
          <CopyButton text={authStatus.callback_url} label="Copy" />
        </dd>
      {/if}

      <dt class={KV_DT_CLS}>Session User</dt>
      <dd class={KV_DD_CLS}>
        {#if isHumanSession}
          {userLabel} (human · {groupsLabel})
        {:else if identity?.actor_type}
          {authStatus.device || "-"} ({identity.actor_type})
        {:else}
          {authStatus.device || "-"}
        {/if}
      </dd>

      <dt class={KV_DT_CLS}>JWKS Key ID</dt>
      <dd class={KV_DD_CLS}>{authStatus.jwks_kid || "-"}</dd>

      <dt class={KV_DT_CLS}>CLI Admin Guard</dt>
      <dd class={KV_DD_CLS}>
        {cfg.require_cli_admin_session
          ? `Required (${cfg.cli_admin_session_ttl_minutes ?? 60}m TTL)`
          : "Optional"}
      </dd>

      {#if authStatus.ssh_ca_pub}
        <dt class={KV_DT_CLS}>SSH User CA</dt>
        <dd class={`${KV_DD_CLS} flex items-center gap-2`}>
          <span class="truncate font-mono text-[12px]">{authStatus.ssh_ca_pub}</span>
          <CopyButton text={authStatus.ssh_ca_pub} label="Copy" />
        </dd>
      {/if}
    </dl>

    <div class="mt-3.5">
      <h4 class="m-0 mb-2 text-[12px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        Protected Edge Surfaces
      </h4>
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>App / Host</th>
              <th class={TABLE_TH_CLS}>Exposure</th>
              <th class={TABLE_TH_CLS}>Auth Mode</th>
              <th class={TABLE_TH_CLS}>Cookie</th>
              <th class={TABLE_TH_CLS}>Groups</th>
              <th class={TABLE_TH_CLS}>Machine Paths (No HITL)</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            <tr class={TABLE_TR_CLS}>
              <td class={TABLE_TD_CLS} data-label="App / Host">
                <span class="font-medium text-text">fleet</span>
                <span class="block text-[11.5px] font-mono text-text-soft">{coreHost}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Exposure">mesh_only</td>
              <td class={TABLE_TD_CLS} data-label="Auth Mode">{enabled ? "sso" : "device_pki"}</td>
              <td class={TABLE_TD_CLS} data-label="Cookie">{cfg.cookie_domain ? "parent" : "host"}</td>
              <td class={TABLE_TD_CLS} data-label="Groups">Any signed-in user</td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Machine Paths">
                /v1/* (CLI, MCP, agents)
              </td>
            </tr>
            {#each pluginsList as p (p.name)}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS} data-label="App / Host">
                  <span class="font-medium text-text">{p.name}</span>
                  <span class="block text-[11.5px] font-mono text-text-soft">{pluginHost(p.subdomain)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Exposure">{p.exposure}</td>
                <td class={TABLE_TD_CLS} data-label="Auth Mode">
                  <span>{p.auth_mode}</span>
                  {#if p.issuer_exempt}
                    <span class="ml-1.5 inline-block"><Badge text="IdP Exempt" variant="neutral" /></span>
                  {/if}
                </td>
                <td class={TABLE_TD_CLS} data-label="Cookie">{p.cookie_scope}</td>
                <td class={TABLE_TD_CLS} data-label="Groups">{formatList(p.groups, "Any")}</td>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Machine Paths">
                  {formatList(p.machine_paths, "-")}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>

    {#if enabled}
      <div class="mt-3 flex flex-wrap gap-2">
        {#if isHumanSession}
          <a class="btn btn-sm" href="/_fleet/auth/logout">Sign Out</a>
        {:else}
          <a class="btn btn-sm btn-primary" href="/_fleet/auth/login">Sign In with Passkey</a>
        {/if}
      </div>
    {/if}
  {/if}
</article>
