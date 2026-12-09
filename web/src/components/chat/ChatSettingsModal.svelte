<script module lang="ts">
  import type { SettingsTabId } from "../../lib/chat/settings";
  import { appStore } from "../../lib/stores/app.svelte";
  import ChatSettingsModalSelf from "./ChatSettingsModal.svelte";

  export interface OpenAssistantSettingsOptions {
    initialTab?: SettingsTabId;
  }

  export function openAssistantSettingsModal(
    onSaved?: () => Promise<void> | void,
    onNavigate?: (hash: string) => void,
    opts: OpenAssistantSettingsOptions = {},
  ) {
    appStore.openModal(
      "Assistant Settings",
      ChatSettingsModalSelf,
      {
        initialTab: opts.initialTab || "general",
        onSaved,
        onNavigate,
      },
      { wide: true },
    );
  }
</script>

<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import { api } from "../../lib/api";
  import { subscribeMCPOAuthDone } from "../../lib/chat/oauth";
  import {
    type AssistantConfig,
    buildAssistantConfigPayload,
    createSettingsFormState,
    type MCPServerConfig,
    type MCPServerStatus,
    SETTINGS_TABS,
    type SettingsFormState,
    type SettingsJsonFieldKey,
    type TimerRecord,
    validateSettingsJsonFields,
  } from "../../lib/chat/settings";
  import { readErrorMessage } from "../../lib/decode";
  import { ALERT_DANGER_CLS } from "../../lib/uiClasses";
  import SettingsDiscordTab from "./settings/SettingsDiscordTab.svelte";
  import SettingsGeneralTab from "./settings/SettingsGeneralTab.svelte";
  import SettingsMcpTab from "./settings/SettingsMcpTab.svelte";
  import SettingsModelsTab from "./settings/SettingsModelsTab.svelte";
  import SettingsSandboxTab from "./settings/SettingsSandboxTab.svelte";
  import SettingsTimersTab from "./settings/SettingsTimersTab.svelte";
  import { loadMCPStatusData } from "./settings/settingsActions";

  interface Props {
    initialTab?: SettingsTabId;
    initialConfig?: AssistantConfig;
    initialTimers?: TimerRecord[];
    onSaved?: () => Promise<void> | void;
    onNavigate?: (hash: string) => void;
    onOpenTimerModal?: (opts: {
      timer?: TimerRecord | null;
      defaultChannel: string;
      onSaved: () => Promise<void>;
    }) => void;
  }

  let {
    initialTab = "general",
    initialConfig = undefined,
    initialTimers = undefined,
    onSaved = undefined,
    onNavigate = undefined,
    onOpenTimerModal = undefined,
  }: Props = $props();

  let loading = $state(true);
  let loadError = $state("");
  let cfg = $state<AssistantConfig>({});
  let form = $state<SettingsFormState>(createSettingsFormState({}));
  let activeTab = $state<SettingsTabId>("general");

  let mcpServers = $state<MCPServerConfig[]>([]);
  let mcpStatusByName = $state<Map<string, MCPServerStatus>>(new Map());
  let mcpLoadError = $state("");

  let timers = $state<TimerRecord[]>([]);
  let saving = $state(false);

  let mcpDetailsOpen = $state(false);
  let extraVaultsDetailsOpen = $state(false);
  let credsDetailsOpen = $state(false);
  let discChannelsDetailsOpen = $state(false);
  let notifChannelRefsDetailsOpen = $state(false);

  let mcpTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let extraVaultsTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let haPathsTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let credsTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let notifRefsTextareaEl = $state<HTMLTextAreaElement | null>(null);
  let discChannelsTextareaEl = $state<HTMLTextAreaElement | null>(null);

  let unsubOAuth: (() => void) | null = null;

  $effect(() => {
    if (SETTINGS_TABS.some((t) => t.id === initialTab)) {
      activeTab = initialTab;
    }
  });

  function applyLoadedConfig(loadedCfg: AssistantConfig, loadedTimers: TimerRecord[]) {
    cfg = loadedCfg || {};
    form = createSettingsFormState(cfg);
    timers = Array.isArray(loadedTimers) ? loadedTimers : [];
    mcpDetailsOpen = (cfg.mcp_servers || []).length === 0;
    extraVaultsDetailsOpen = (cfg.extra_vaults || []).length > 0;
  }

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

  async function reloadTimers() {
    try {
      const next = await api<{ timers?: TimerRecord[] }>("GET", "/v1/assistant/timers");
      timers = Array.isArray(next?.timers) ? next.timers : [];
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed loading timers"), "error");
    }
  }

  onMount(() => {
    unsubOAuth = subscribeMCPOAuthDone(
      () => {
        void loadMCPStatus();
      },
      { toastFn: (msg, kind) => appStore.toast(msg, kind) },
    );

    if (initialConfig !== undefined) {
      applyLoadedConfig(initialConfig, initialTimers || []);
      loading = false;
      void loadMCPStatus();

      return;
    }

    void (async () => {
      try {
        const [cfgData, timersData] = await Promise.all([
          api<{ config?: AssistantConfig }>("GET", "/v1/assistant/config"),
          api<{ timers?: TimerRecord[] }>("GET", "/v1/assistant/timers"),
        ]);

        applyLoadedConfig(cfgData?.config || {}, timersData?.timers || []);
        void loadMCPStatus();
      } catch (err) {
        loadError = err instanceof Error ? err.message : "Failed loading settings";
      } finally {
        loading = false;
      }
    })();
  });

  onDestroy(() => {
    unsubOAuth?.();
    unsubOAuth = null;
  });

  function navigateTo(hash: string) {
    appStore.closeModal();

    if (onNavigate) {
      onNavigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function getFieldEl(key: SettingsJsonFieldKey) {
    switch (key) {
      case "mcpServersJson":
        return mcpTextareaEl;
      case "extraVaultsJson":
        return extraVaultsTextareaEl;
      case "haPathsJson":
        return haPathsTextareaEl;
      case "credentialsJson":
        return credsTextareaEl;
      case "notifChannelRefsJson":
        return notifRefsTextareaEl;
      case "discChannelsJson":
        return discChannelsTextareaEl;
    }
  }

  function expandDetailsSection(detailsKey: string | undefined) {
    if (detailsKey === "mcp") {
      mcpDetailsOpen = true;
    } else if (detailsKey === "extraVaults") {
      extraVaultsDetailsOpen = true;
    } else if (detailsKey === "creds") {
      credsDetailsOpen = true;
    } else if (detailsKey === "notifRefs") {
      notifChannelRefsDetailsOpen = true;
    } else if (detailsKey === "discChannels") {
      discChannelsDetailsOpen = true;
    }
  }

  async function handleSave() {
    if (saving) {
      return;
    }

    const res = validateSettingsJsonFields(form);

    if (!res.ok) {
      activeTab = res.tab;
      expandDetailsSection(res.detailsKey);
      appStore.toast(res.message, "error");
      await tick();
      getFieldEl(res.field)?.focus();

      return;
    }

    const payload = buildAssistantConfigPayload(cfg, form, res.data);
    saving = true;

    try {
      await api("POST", "/v1/assistant/config", payload);
      appStore.toast("Assistant configuration saved", "ok");
      appStore.closeModal();

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Save failed", "error");
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col flex-auto min-h-0">
  {#if loading}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      Loading settings…
    </div>
  {:else if loadError}
    <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
      <div class={ALERT_DANGER_CLS}>
        {loadError}
      </div>
    </div>
  {:else}
    <div class="flex flex-auto min-h-0 overflow-hidden max-md:flex-col">
      <div
        class="flex-[0_0_185px] max-md:flex-none flex flex-col max-md:flex-row max-md:flex-nowrap max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden gap-1 p-3 max-md:px-2.5 max-md:py-2 border-r max-md:border-r-0 max-md:border-b border-border-subtle max-md:border-border bg-surface-alt overflow-y-auto"
        role="tablist"
        aria-label="Assistant settings sections"
      >
        {#each SETTINGS_TABS as tab (tab.id)}
          <button
            type="button"
            role="tab"
            class={`flex items-center justify-between w-full max-md:w-auto max-md:flex-none max-md:whitespace-nowrap text-left px-[11px] py-2 max-md:px-2.5 max-md:py-1.5 rounded-[8px] border font-[inherit] text-[13px] cursor-pointer transition-[background-color,color,border-color] duration-150 ${activeTab === tab.id ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_28%,transparent)] text-accent-text font-semibold" : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface hover:text-text"}`}
            data-settings-tab={tab.id}
            aria-selected={activeTab === tab.id ? "true" : "false"}
            onclick={() => (activeTab = tab.id)}
          >
            {tab.label}
          </button>
        {/each}
      </div>

      <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
        <SettingsGeneralTab active={activeTab === "general"} {cfg} bind:form onNavigateTo={navigateTo} />
        <SettingsModelsTab active={activeTab === "models"} bind:form />
        <SettingsMcpTab
          active={activeTab === "integrations"}
          {cfg}
          bind:form
          {mcpServers}
          {mcpStatusByName}
          {mcpLoadError}
          bind:mcpDetailsOpen
          bind:extraVaultsDetailsOpen
          bind:credsDetailsOpen
          bind:mcpTextareaEl
          bind:extraVaultsTextareaEl
          bind:credsTextareaEl
          onReloadMCPStatus={loadMCPStatus}
          onSubmit={() => void handleSave()}
        />
        <SettingsSandboxTab
          active={activeTab === "sandbox"}
          bind:form
          bind:haPathsTextareaEl
          {onSaved}
          onSubmit={() => void handleSave()}
        />
        <SettingsDiscordTab
          active={activeTab === "alerts"}
          bind:form
          bind:discChannelsDetailsOpen
          bind:notifChannelRefsDetailsOpen
          bind:discChannelsTextareaEl
          bind:notifRefsTextareaEl
          onNavigateTo={navigateTo}
          onSubmit={() => void handleSave()}
        />
        <SettingsTimersTab
          active={activeTab === "timers"}
          {timers}
          onReloadTimers={reloadTimers}
          {onOpenTimerModal}
        />
      </div>
    </div>

    <div
      class="flex-none flex items-center justify-end gap-2 px-4 py-3 max-md:px-3.5 max-md:pt-2.5 max-md:pb-[calc(12px+env(safe-area-inset-bottom))] border-t border-border-subtle bg-surface"
    >
      <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
      <button
        type="button"
        class="btn btn-primary"
        disabled={saving}
        onclick={() => void handleSave()}
      >
        Save Settings
      </button>
    </div>
  {/if}
</div>
