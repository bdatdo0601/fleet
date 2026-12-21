<script lang="ts">
  import {
    formatMCPExposureBadge,
    formatMCPStatusDetail,
    type MCPServerConfig,
    type MCPServerStatus,
    SETTINGS_DETAILS_CLS,
    type SettingsDraft,
  } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";
  import {
    connectMCPOAuthAction,
    disconnectMCPOAuthAction,
    restartMCPServerAction,
  } from "./settingsActions";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
    mcpServers: MCPServerConfig[];
    mcpStatusByName: Map<string, MCPServerStatus>;
    mcpLoadError: string;
    onReloadMCPStatus: () => Promise<void>;
    onSubmit?: () => void;
  }

  let {
    active,
    draft = $bindable(),
    mcpServers,
    mcpStatusByName,
    mcpLoadError,
    onReloadMCPStatus,
    onSubmit,
  }: Props = $props();

  let mcpPopupUrls = $state<{ [name: string]: string }>({});
  let mcpRestarting = $state<{ [name: string]: boolean }>({});

  async function connectMCPOAuth(srv: MCPServerConfig) {
    const authUrl = await connectMCPOAuthAction(srv);

    if (authUrl) {
      mcpPopupUrls = { ...mcpPopupUrls, [srv.name]: authUrl };
    }
  }

  async function disconnectMCPOAuth(srvName: string) {
    if (await disconnectMCPOAuthAction(srvName)) {
      await onReloadMCPStatus();
    }
  }

  async function restartMCP(srvName: string) {
    mcpRestarting = { ...mcpRestarting, [srvName]: true };

    try {
      await restartMCPServerAction(srvName);
    } finally {
      mcpRestarting = { ...mcpRestarting, [srvName]: false };
      await onReloadMCPStatus();
    }
  }
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">MCP Servers &amp; OAuth</h4>
    <div class="flex flex-col gap-1.5 min-w-0">
      {#if mcpLoadError}
        <div class="text-xs text-text-soft">Failed to load MCP status: {mcpLoadError}</div>
      {:else if mcpServers.length === 0}
        <div class="text-xs text-text-soft">No MCP servers configured yet.</div>
      {:else}
        {#each mcpServers as srv (srv.name)}
          {@const st: Partial<MCPServerStatus> = mcpStatusByName.get(srv.name) || {}}
          {@const oauthOn = Boolean(srv.oauth?.enabled)}
          {@const { loadMode, detail } = formatMCPStatusDetail(srv, st)}
          {@const expBadge = formatMCPExposureBadge(srv)}
          {@const popupUrl = mcpPopupUrls[srv.name] || ""}
          <div class={`${CARD_CLS} mt-2.5 max-w-full wrap-anywhere break-words`}>
            <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0">
              <strong>{srv.name}</strong>
              <Badge text={srv.transport || "stdio"} variant="neutral" />
              <Badge text={loadMode} variant={loadMode === "on_demand" ? "info" : "neutral"} />
              <Badge text={expBadge.text} variant={expBadge.variant} />
              {#each srv.fleet_repos || [] as repo (repo)}
                <Badge text={`repo:${repo}`} variant="info" />
              {/each}
              {#if oauthOn}
                <Badge
                  text={st.oauth_authorized ? "OAuth: Authorized" : "OAuth: Not connected"}
                  variant={st.oauth_authorized ? "ok" : "warn"}
                />
              {/if}
            </div>
            <div class="text-xs text-text-soft">{detail}</div>
            {#if oauthOn || srv.enabled}
              <div class="flex flex-wrap items-center gap-1.5 mt-1">
                {#if oauthOn}
                  <button type="button" class="btn btn-sm" onclick={() => void connectMCPOAuth(srv)}>
                    {st.oauth_authorized ? "Reconnect OAuth" : "Connect OAuth"}
                  </button>
                  {#if popupUrl}
                    <a class="btn btn-sm btn-primary" href={popupUrl} target="_blank" rel="noopener noreferrer">
                      Open Sign-In Tab ↗
                    </a>
                  {/if}
                  {#if st.oauth_authorized}
                    <button type="button" class="btn btn-sm" onclick={() => void disconnectMCPOAuth(srv.name)}>
                      Disconnect
                    </button>
                  {/if}
                {/if}
                {#if srv.enabled}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={Boolean(mcpRestarting[srv.name])}
                    onclick={() => void restartMCP(srv.name)}
                  >
                    {mcpRestarting[srv.name] ? "Restarting..." : "Restart"}
                  </button>
                {/if}
              </div>
            {/if}
          </div>
        {/each}
      {/if}
    </div>

    <details
      class={SETTINGS_DETAILS_CLS}
      data-details-key="mcp"
      open={(draft.cfg.mcp_servers || []).length === 0}
    >
      <summary>Edit MCP Servers JSON ({(draft.cfg.mcp_servers || []).length})</summary>
      <div class="mt-2">
        <Field
          label="External stdio / HTTP MCP Servers (JSON)"
          hint='Use exposure: "tagged" with fleet_tags (e.g. ["laptop"]), optional require_personal: false, and fleet_repos.'
        >
          {#snippet children(id)}
            <textarea
              {id}
              data-json-field="mcpServersJson"
              rows="5"
              class="font-mono text-xs"
              bind:value={draft.mcpServersJson}
              onkeydown={(ev) => onSubmit && handleTextareaSubmitKeydown(ev, onSubmit)}
            ></textarea>
          {/snippet}
        </Field>
      </div>
    </details>
  </section>

  <details class={SETTINGS_DETAILS_CLS} data-details-key="creds">
    <summary>Replace 1Password Credential Aliases (JSON)</summary>
    <div class="mt-2">
      <Field label="Credential Aliases (optional JSON, replaces current list)">
        {#snippet children(id)}
          <textarea
            {id}
            data-json-field="credentialsJson"
            rows="4"
            class="font-mono text-xs"
            placeholder={`[{"alias":"linear","op_ref":"op://Fleet-Agent/Linear/token","allowed_hosts":["api.linear.app"],"require_approval":true}]`}
            bind:value={draft.credentialsJson}
            onkeydown={(ev) => onSubmit && handleTextareaSubmitKeydown(ev, onSubmit)}
          ></textarea>
        {/snippet}
      </Field>
    </div>
  </details>
</div>
