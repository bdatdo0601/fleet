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

  export interface AuthStatusData {
    config?: AuthConfigView;
    jwks_kid?: string;
    ssh_ca_pub?: string;
    has_ssh_ca?: boolean;
    revocation_epoch?: number;
    device?: string;
    identity?: AuthIdentityClaims | null;
  }
</script>

<script lang="ts">
  import { sanitizeHttpUrl } from "../../lib/adminViews";
  import { CARD_CLS, KV_DD_CLS, KV_DT_CLS, KV_GRID_CLS } from "../../lib/uiClasses";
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

  const groupsLabel = $derived(
    identity?.groups && identity.groups.length > 0 ? identity.groups.join(", ") : "-"
  );
</script>

<article class={CARD_CLS}>
  <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
    <h3 class="m-0 text-[14px] font-semibold text-text">Edge OIDC SSO &amp; SSH CA</h3>
    <div class="flex flex-wrap gap-1.5">
      <Badge text={enabled ? "OIDC Enabled" : "OIDC Disabled"} variant={enabled ? "ok" : "neutral"} />
      {#if authStatus?.has_ssh_ca}
        <Badge text="SSH CA Ready" variant="ok" />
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

      <dt class={KV_DT_CLS}>Revocation Epoch</dt>
      <dd class={KV_DD_CLS}>{authStatus.revocation_epoch ?? 0}</dd>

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
