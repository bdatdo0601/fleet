<script lang="ts">
  import {
    type AssistantConfig,
    formatMCPExposureBadge,
    formatMCPStatusDetail,
    type MCPServerConfig,
    type MCPServerStatus,
    type SettingsFormState,
  } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";
  import {
    connectMCPOAuthAction,
    disconnectMCPOAuthAction,
    restartMCPServerAction,
  } from "./settingsActions";

  interface Props {
    active: boolean;
    cfg: AssistantConfig;
    form: SettingsFormState;
    mcpServers: MCPServerConfig[];
    mcpStatusByName: Map<string, MCPServerStatus>;
    mcpLoadError: string;
    mcpDetailsOpen: boolean;
    extraVaultsDetailsOpen: boolean;
    credsDetailsOpen: boolean;
    mcpTextareaEl: HTMLTextAreaElement | null;
    extraVaultsTextareaEl: HTMLTextAreaElement | null;
    credsTextareaEl: HTMLTextAreaElement | null;
    onReloadMCPStatus: () => Promise<void>;
    onSubmit?: () => void;
  }

  let {
    active,
    cfg,
    form = $bindable(),
    mcpServers,
    mcpStatusByName,
    mcpLoadError,
    mcpDetailsOpen = $bindable(),
    extraVaultsDetailsOpen = $bindable(),
    credsDetailsOpen = $bindable(),
    mcpTextareaEl = $bindable(),
    extraVaultsTextareaEl = $bindable(),
    credsTextareaEl = $bindable(),
    onReloadMCPStatus,
    onSubmit,
  }: Props = $props();

  let mcpPopupUrls = $state<Record<string, string>>({});
  let mcpRestarting = $state<Record<string, boolean>>({});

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
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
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
          <div
            class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
          >
            <div
              class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
            >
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
              <div
                class="flex flex-wrap items-center gap-1.5 mt-1 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
              >
                {#if oauthOn}
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => void connectMCPOAuth(srv)}
                  >
                    {st.oauth_authorized ? "Reconnect OAuth" : "Connect OAuth"}
                  </button>
                  {#if popupUrl}
                    <a
                      class="btn btn-sm btn-primary"
                      href={popupUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      Open Sign-In Tab ↗
                    </a>
                  {/if}
                  {#if st.oauth_authorized}
                    <button
                      type="button"
                      class="btn btn-sm"
                      onclick={() => void disconnectMCPOAuth(srv.name)}
                    >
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
      class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
      bind:open={mcpDetailsOpen}
    >
      <summary>Edit MCP Servers JSON ({(cfg.mcp_servers || []).length})</summary>
      <div class="mt-2">
        <Field
          label="External stdio / HTTP MCP Servers (JSON)"
          hint='Use exposure: "tagged" with fleet_tags (e.g. ["laptop"]), optional require_personal: false, and fleet_repos.'
        >
          {#snippet children(id)}
            <textarea
              bind:this={mcpTextareaEl}
              {id}
              rows="5"
              class="font-mono text-xs"
              bind:value={form.mcpServersJson}
              onkeydown={(ev) => {
                if (onSubmit) {
                  handleTextareaSubmitKeydown(ev, onSubmit);
                }
              }}
            ></textarea>
          {/snippet}
        </Field>
      </div>
    </details>
  </section>

  <details
    class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
    bind:open={extraVaultsDetailsOpen}
  >
    <summary>Mounted Extra Vaults ({(cfg.extra_vaults || []).length})</summary>
    <div class="mt-2">
      <Field
        label="Extra Vaults (JSON)"
        hint="Extra vaults are never scaffolded; writes/deletes outside auto_write_dirs require approval."
      >
        {#snippet children(id)}
          <textarea
            bind:this={extraVaultsTextareaEl}
            {id}
            rows="4"
            class="font-mono text-xs"
            placeholder={`[{"name":"personal","path":"~/personal-vault","exposure":"assistant_only","read_only":false,"auto_write_dirs":["Inbox"]}]`}
            bind:value={form.extraVaultsJson}
            onkeydown={(ev) => {
              if (onSubmit) {
                handleTextareaSubmitKeydown(ev, onSubmit);
              }
            }}
          ></textarea>
        {/snippet}
      </Field>
    </div>
  </details>

  <details
    class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
    bind:open={credsDetailsOpen}
  >
    <summary>Replace 1Password Credential Aliases (JSON)</summary>
    <div class="mt-2">
      <Field label="Credential Aliases (optional JSON, replaces current list)">
        {#snippet children(id)}
          <textarea
            bind:this={credsTextareaEl}
            {id}
            rows="4"
            class="font-mono text-xs"
            placeholder={`[{"alias":"linear","op_ref":"op://Fleet-Agent/Linear/token","allowed_hosts":["api.linear.app"],"require_approval":true}]`}
            bind:value={form.credentialsJson}
            onkeydown={(ev) => {
              if (onSubmit) {
                handleTextareaSubmitKeydown(ev, onSubmit);
              }
            }}
          ></textarea>
        {/snippet}
      </Field>
    </div>
  </details>
</div>
