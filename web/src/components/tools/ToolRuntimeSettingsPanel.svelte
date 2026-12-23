<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import { api } from "../../lib/api";
  import { subscribeMCPOAuthDone } from "../../lib/chat/oauth";
  import {
    type AssistantConfig,
    buildSettingsPayload,
    createSettingsDraft,
    type MCPServerConfig,
    type MCPServerStatus,
    type SettingsDraft,
  } from "../../lib/chat/settings";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import SettingsMcpTab from "../chat/settings/SettingsMcpTab.svelte";
  import SettingsSandboxTab from "../chat/settings/SettingsSandboxTab.svelte";
  import { loadMCPStatusData } from "../chat/settings/settingsActions";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    section: "integrations" | "sandbox";
    onSaved?: () => Promise<void> | void;
  }

  let { section, onSaved }: Props = $props();

  let loading = $state(true);
  let saving = $state(false);
  let loadError = $state("");
  let saveError = $state("");
  let notice = $state("");
  let draft = $state<SettingsDraft>(createSettingsDraft({}));
  let rootEl = $state<HTMLDivElement | null>(null);

  let mcpServers = $state<MCPServerConfig[]>([]);
  let mcpStatusByName = $state<Map<string, MCPServerStatus>>(new Map());
  let mcpLoadError = $state("");
  let unsubOAuth: (() => void) | null = null;

  async function loadMCPStatus() {
    mcpLoadError = "";

    try {
      const res = await loadMCPStatusData();
      mcpServers = res.servers;
      mcpStatusByName = res.statusByName;
    } catch (err) {
      mcpLoadError = readErrorMessage(err, "Failed to load MCP status");
    }
  }

  async function loadConfig() {
    loading = true;
    loadError = "";

    try {
      const cfgData = await api<{ config?: AssistantConfig }>("GET", "/v1/assistant/config");
      draft = createSettingsDraft(cfgData.config || {});
      void loadMCPStatus();
    } catch (err) {
      loadError = readErrorMessage(err, "Failed to load Tool Plane runtime settings");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    unsubOAuth = subscribeMCPOAuthDone(
      () => {
        void loadMCPStatus();
      },
      { toastFn: (msg, kind) => appStore.toast(msg, kind) },
    );
    void loadConfig();
  });

  onDestroy(() => {
    unsubOAuth?.();
    unsubOAuth = null;
  });

  async function handleSave() {
    if (saving) {
      return;
    }

    saveError = "";
    notice = "";
    const res = buildSettingsPayload(draft);

    if (!res.ok) {
      saveError = res.message;
      await tick();

      if (res.detailsKey) {
        const detailsEl = rootEl?.querySelector<HTMLDetailsElement>(
          `details[data-details-key="${res.detailsKey}"]`,
        );

        if (detailsEl) {
          detailsEl.open = true;
        }
      }

      rootEl?.querySelector<HTMLTextAreaElement>(`[data-json-field="${res.field}"]`)?.focus();

      return;
    }

    saving = true;

    try {
      await api("POST", "/v1/assistant/config", res.payload);
      notice =
        section === "integrations"
          ? "MCP integrations and credentials saved."
          : "Sandbox and host access settings saved.";
      appStore.toast(notice, "ok");

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      saveError = readErrorMessage(err, "Failed to save settings");
    } finally {
      saving = false;
    }
  }
</script>

<div bind:this={rootEl} class="flex flex-col gap-3 min-w-0">
  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}
  {#if saveError}
    <AlertBanner variant="danger">{saveError}</AlertBanner>
  {/if}
  {#if notice}
    <AlertBanner variant="ok">{notice}</AlertBanner>
  {/if}

  {#if loading}
    <p class="text-xs text-text-muted">Loading runtime settings…</p>
  {:else if section === "integrations"}
    <SettingsMcpTab
      active={true}
      bind:draft
      {mcpServers}
      {mcpStatusByName}
      {mcpLoadError}
      onReloadMCPStatus={loadMCPStatus}
      onSubmit={() => void handleSave()}
    />
  {:else}
    <SettingsSandboxTab
      active={true}
      bind:draft
      {onSaved}
      onSubmit={() => void handleSave()}
    />
  {/if}

  <div class="flex flex-wrap items-center gap-2 pt-1">
    <button
      type="button"
      class="btn btn-primary btn-sm"
      disabled={loading || saving}
      onclick={() => void handleSave()}
    >
      {saving ? "Saving…" : "Save Settings"}
    </button>
    <button
      type="button"
      class="btn btn-sm"
      disabled={loading || saving}
      onclick={() => void loadConfig()}
    >
      Reload
    </button>
  </div>
</div>
