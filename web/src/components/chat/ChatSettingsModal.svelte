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
    SETTINGS_TABS,
    type SettingsDraft,
    type SettingsTabId,
    type TimerRecord,
  } from "../../lib/chat/settings";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import ModalSidebarNav from "./ModalSidebarNav.svelte";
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
  let draft = $state<SettingsDraft>(createSettingsDraft({}));
  let activeTab = $state<SettingsTabId>("general");
  let rootEl = $state<HTMLDivElement | null>(null);

  let mcpServers = $state<MCPServerConfig[]>([]);
  let mcpStatusByName = $state<Map<string, MCPServerStatus>>(new Map());
  let mcpLoadError = $state("");

  let timers = $state<TimerRecord[]>([]);
  let saving = $state(false);
  let unsubOAuth: (() => void) | null = null;

  $effect(() => {
    if (SETTINGS_TABS.some((t) => t.id === initialTab)) {
      activeTab = initialTab;
    }
  });

  function applyLoadedConfig(loadedCfg: AssistantConfig, loadedTimers: TimerRecord[]) {
    draft = createSettingsDraft(loadedCfg || {});
    timers = Array.isArray(loadedTimers) ? loadedTimers : [];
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
      timers = Array.isArray(next.timers) ? next.timers : [];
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

        applyLoadedConfig(cfgData.config || {}, timersData.timers || []);
        void loadMCPStatus();
      } catch (err) {
        loadError = readErrorMessage(err, "Failed loading settings");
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

  async function handleSave() {
    if (saving) {
      return;
    }

    const res = buildSettingsPayload(draft);

    if (!res.ok) {
      activeTab = res.tab;
      appStore.toast(res.message, "error");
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
      appStore.toast("Assistant configuration saved", "ok");
      appStore.closeModal();

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Save failed"), "error");
    } finally {
      saving = false;
    }
  }
</script>

<ModalSidebarNav
  {loading}
  loadingText="Loading settings…"
  {loadError}
  tabs={SETTINGS_TABS}
  bind:activeTab
  bind:rootEl
  navLabel="Assistant settings sections"
>
  <SettingsGeneralTab active={activeTab === "general"} bind:draft onNavigateTo={navigateTo} />
  <SettingsModelsTab active={activeTab === "models"} bind:draft />
  <SettingsMcpTab
    active={activeTab === "integrations"}
    bind:draft
    {mcpServers}
    {mcpStatusByName}
    {mcpLoadError}
    onReloadMCPStatus={loadMCPStatus}
    onSubmit={() => void handleSave()}
  />
  <SettingsSandboxTab
    active={activeTab === "sandbox"}
    bind:draft
    {onSaved}
    onSubmit={() => void handleSave()}
  />
  <SettingsDiscordTab
    active={activeTab === "alerts"}
    bind:draft
    onNavigateTo={navigateTo}
    onSubmit={() => void handleSave()}
  />
  <SettingsTimersTab
    active={activeTab === "timers"}
    {timers}
    onReloadTimers={reloadTimers}
    {onOpenTimerModal}
  />

  {#snippet footer()}
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="button" class="btn btn-primary" disabled={saving} onclick={() => void handleSave()}>
      Save Settings
    </button>
  {/snippet}
</ModalSidebarNav>
