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
    opts: OpenAssistantSettingsOptions = {}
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
  import { startMCPOAuth, subscribeMCPOAuthDone } from "../../lib/chat/oauth";
  import {
    buildCronFromPreset,
    DAY_NAMES_SHORT,
    describeCronExpr,
    formatNextRun,
    parseCronToPreset,
    toDatetimeLocalValue,
  } from "../../lib/chat/schedules";
  import {
    AGENT_NOTIFY_OPTIONS,
    type AssistantConfig,
    buildAssistantConfigPayload,
    createSettingsFormState,
    type DoctorCheckResult,
    type DoctorReport,
    formatMCPExposureBadge,
    formatMCPStatusDetail,
    type MCPServerConfig,
    type MCPServerStatus,
    SETTINGS_TABS,
    type SettingsFormState,
    type SettingsJsonFieldKey,
    type TimerRecord,
    validateSettingsJsonFields,
  } from "../../lib/chat/settings";
  import { isNumber, type JsonObject, readErrorMessage } from '../../lib/decode';
  import Badge from '../Badge.svelte';
  import Field from "../Field.svelte";
  import { openAssistantPermissionsModal } from "./ChatPermissionsModal.svelte";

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
  let mcpLoadError = $state('');
  let mcpPopupUrls = $state<Record<string, string>>({});
  let mcpRestarting = $state<Record<string, boolean>>({});

  let timers = $state<TimerRecord[]>([]);
  let doctorChecks = $state<DoctorCheckResult[]>([]);
  let syncingDiscord = $state(false);
  let saving = $state(false);

  let editingTimer = $state<TimerRecord | null>(null);
  let timerEditorOpen = $state(false);
  let timerName = $state('');
  let timerChannel = $state('briefing');
  let timerKind = $state<'cron' | 'interval' | 'once'>('cron');
  let timerFreq = $state('weekly');
  let timerTime = $state('16:00');
  let timerWeekdays = $state<number[]>([5]);
  let timerCustomCron = $state('0 16 * * 5');
  let timerIntervalVal = $state('30');
  let timerIntervalUnit = $state<'minutes' | 'hours'>('minutes');
  let timerFireAt = $state('');
  let timerPrompt = $state('');
  let timerModel = $state('');
  let timerMaxRuns = $state('');
  let timerExpiresAt = $state('');
  let timerSaving = $state(false);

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
    mcpLoadError = '';

    try {
      const res = await api<{ servers?: MCPServerConfig[]; statuses?: MCPServerStatus[] }>(
        'GET',
        '/v1/assistant/mcp'
      );

      mcpServers = Array.isArray(res?.servers) ? res.servers : [];
      const map = new Map<string, MCPServerStatus>();

      for (const st of res?.statuses || []) {
        if (st?.name) {
          map.set(st.name, st);
        }
      }

      mcpStatusByName = map;
    } catch (err) {
      mcpLoadError = readErrorMessage(err, 'Failed to load MCP status');
    }
  }

  async function reloadTimers() {
    try {
      const next = await api<{ timers?: TimerRecord[] }>('GET', '/v1/assistant/timers');
      timers = Array.isArray(next?.timers) ? next.timers : [];
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Failed loading timers'), 'error');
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

  async function testOpenRouter() {
    try {
      await api("POST", "/v1/assistant/test");
      appStore.toast("OpenRouter connection OK", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Connection test failed", "error");
    }
  }

  async function clearCachedServerLocation() {
    try {
      await api("DELETE", "/v1/assistant/location");
      appStore.toast("Cleared cached server location", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed clearing location", "error");
    }
  }

  async function connectMCPOAuth(srv: MCPServerConfig) {
    try {
      const { startRes, popupBlocked } = await startMCPOAuth(srv.name, {
        explicitRedirectURI: srv.oauth?.redirect_uri,
        preferOriginRedirect: true,
        warnIfInsecure: true,
        toastFn: (msg, kind) => appStore.toast(msg, kind),
      });

      if (popupBlocked && startRes?.authorize_url) {
        mcpPopupUrls = { ...mcpPopupUrls, [srv.name]: startRes.authorize_url };
        appStore.toast("Popup blocked — tap Open Sign-In Tab to continue", "warn");
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "OAuth start failed", "error");
    }
  }

  async function disconnectMCPOAuth(srvName: string) {
    try {
      await api("DELETE", `/v1/assistant/mcp/${encodeURIComponent(srvName)}/oauth`);
      appStore.toast(`Disconnected OAuth for ${srvName}`, "ok");
      await loadMCPStatus();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "OAuth disconnect failed", "error");
    }
  }

  function notifyRestartResult(
    srvName: string,
    r: {
      status?: string;
      next_step?: string;
      tool_count?: number;
      added_tools?: unknown[];
      removed_tools?: unknown[];
    } | null
  ) {
    if (r?.status === 'oauth_required') {
      appStore.toast(r.next_step || `${srvName} requires OAuth sign-in`, 'warn');

      return;
    }

    const count = isNumber(r?.tool_count) ? r.tool_count : 0;
    const added = Array.isArray(r?.added_tools) ? r.added_tools.length : 0;
    const removed = Array.isArray(r?.removed_tools) ? r.removed_tools.length : 0;
    const diff = added || removed ? ` (+${added}/-${removed})` : '';
    appStore.toast(`Restarted ${srvName} (${count} tool(s)${diff})`, 'ok');
  }

  async function restartMCP(srvName: string) {
    mcpRestarting = { ...mcpRestarting, [srvName]: true };

    try {
      const r = await api<{
        status?: string;
        next_step?: string;
        tool_count?: number;
        added_tools?: unknown[];
        removed_tools?: unknown[];
      }>('POST', `/v1/assistant/mcp/${encodeURIComponent(srvName)}/restart`);

      notifyRestartResult(srvName, r);
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Restart failed'), 'error');
    } finally {
      mcpRestarting = { ...mcpRestarting, [srvName]: false };
      await loadMCPStatus();
    }
  }

  async function resetSandbox() {
    const channel =
      (typeof localStorage !== "undefined" ? localStorage.getItem("fleet_chat_channel") : null) || "general";

    try {
      await api("POST", "/v1/assistant/sandbox/reset", { channel, clear_output: true });
      appStore.toast("Sandbox reset", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Reset failed", "error");
    }
  }

  async function syncDiscordChannels() {
    syncingDiscord = true;

    try {
      const res = await api<{
        sync?: {
          guild_id?: string;
          ping_channel_id?: string;
          channels?: Record<string, string>;
          created_in_discord?: unknown[];
          adopted_in_discord?: unknown[];
        };
      }>("POST", "/v1/assistant/discord/sync");

      const s = res?.sync || {};

      if (s.guild_id) {
        form.discGuildId = s.guild_id;
      }

      if (s.ping_channel_id) {
        form.discPingId = s.ping_channel_id;
      }

      if (s.channels) {
        form.discChannelsJson = JSON.stringify(s.channels, null, 2);
      }

      appStore.toast(
        `Synced ${Object.keys(s.channels || {}).length} Discord channel(s) (created: ${(s.created_in_discord || []).length}, adopted: ${(s.adopted_in_discord || []).length})`,
        "ok",
      );
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Sync failed", "error");
    } finally {
      syncingDiscord = false;
    }
  }

  async function testDiscordAlert() {
    try {
      await api("POST", "/v1/assistant/notifications/test");
      appStore.toast("Test Discord alert sent", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Test alert failed", "error");
    }
  }

  async function addMorningBriefingTimer() {
    try {
      await api("POST", "/v1/assistant/timers", {
        channel_id: "briefing",
        name: "morning-briefing",
        schedule_kind: "cron",
        cron_expr: "0 8 * * 1-5",
        prompt:
          "Morning briefing: check waiting Fleet agents, unread Slack channels, and today's calendar/vault tasks, then send a concise summary.",
      });
      appStore.toast("Added 8:00 AM weekday briefing timer", "ok");
      await reloadTimers();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed adding timer", "error");
    }
  }

  async function deleteTimer(t: TimerRecord) {
    try {
      await api("DELETE", `/v1/assistant/timers/${encodeURIComponent(t.id)}`);
      appStore.toast(`Deleted timer ${t.name || t.id}`, "ok");
      await reloadTimers();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed deleting timer", "error");
    }
  }

  function applyEditTimerInterval(timer: TimerRecord) {
    const initSec = Number(timer.interval_seconds || 1800);
    const useHours = initSec >= 3600 && initSec % 3600 === 0;

    const unitVal = useHours
      ? Math.max(1, Math.round(initSec / 3600))
      : Math.max(1, Math.round(initSec / 60));

    timerIntervalVal = String(unitVal);
    timerIntervalUnit = useHours ? 'hours' : 'minutes';
  }

  function applyEditTimerFields(timer: TimerRecord) {
    const kind = String(timer.schedule_kind || 'cron').toLowerCase();

    const preset =
      kind === 'cron'
        ? parseCronToPreset(timer.cron_expr)
        : { frequency: 'weekly' as const, timeHHMM: '16:00', weekdays: [5], customCron: '0 16 * * 5' };

    editingTimer = timer;
    timerName = timer.name || '';
    timerChannel = timer.channel_id || 'general';
    timerKind = kind === 'interval' ? 'interval' : kind === 'once' ? 'once' : 'cron';
    timerFreq = preset.frequency;
    timerTime = preset.timeHHMM || '09:00';
    timerWeekdays = preset.weekdays.length > 0 ? [...preset.weekdays] : [5];
    timerCustomCron = preset.customCron || '0 16 * * 5';
    applyEditTimerInterval(timer);
    timerFireAt = timer.fire_at ? toDatetimeLocalValue(timer.fire_at) : '';
    timerPrompt = timer.prompt || '';
    timerModel = timer.model || '';
    timerMaxRuns = Number(timer.max_runs) > 0 ? String(timer.max_runs) : '';
    timerExpiresAt = timer.expires_at ? toDatetimeLocalValue(timer.expires_at) : '';
  }

  function applyNewTimerDefaults() {
    editingTimer = null;
    timerName = '';
    timerChannel = 'briefing';
    timerKind = 'cron';
    timerFreq = 'weekly';
    timerTime = '16:00';
    timerWeekdays = [5];
    timerCustomCron = '0 16 * * 5';
    timerIntervalVal = '30';
    timerIntervalUnit = 'minutes';
    timerFireAt = '';
    timerPrompt = '';
    timerModel = '';
    timerMaxRuns = '';
    timerExpiresAt = '';
  }

  function openTimerEditor(timer: TimerRecord | null) {
    if (onOpenTimerModal) {
      onOpenTimerModal({
        timer,
        defaultChannel: timer?.channel_id || 'briefing',
        onSaved: reloadTimers,
      });

      return;
    }

    if (timer?.id) {
      applyEditTimerFields(timer);
    } else {
      applyNewTimerDefaults();
    }

    timerEditorOpen = true;
  }

  function toggleTimerWeekday(dayIdx: number) {
    if (timerWeekdays.includes(dayIdx)) {
      if (timerWeekdays.length > 1) {
        timerWeekdays = timerWeekdays.filter((d) => d !== dayIdx);
      }
    } else {
      timerWeekdays = [...timerWeekdays, dayIdx].sort((a, b) => a - b);
    }
  }

  const currentTimerCronExpr = $derived(
    buildCronFromPreset({
      frequency: timerFreq,
      timeHHMM: timerTime,
      weekdays: timerWeekdays,
      customCron: timerCustomCron,
    })
  );

  function applyInlineTimerExpiry(payload: JsonObject, isEdit: boolean) {
    if (timerExpiresAt) {
      const expMs = Date.parse(timerExpiresAt);

      if (!Number.isNaN(expMs)) {
        payload.expires_at = new Date(expMs).toISOString();
      }
    } else if (isEdit) {
      payload.expires_at = '';
    }
  }

  function buildInlineTimerScheduleFields(payload: JsonObject, isEdit: boolean) {
    applyInlineTimerExpiry(payload, isEdit);

    if (timerKind === 'cron') {
      const expr = currentTimerCronExpr;

      if (expr?.split(/\s+/).length !== 5) {
        return 'Enter a valid 5-field cron expression';
      }

      payload.cron_expr = expr;

      return '';
    }

    if (timerKind === 'interval') {
      const rawN = Number.parseFloat(timerIntervalVal || '0');

      if (!Number.isFinite(rawN) || rawN <= 0) {
        return 'Interval must be > 0';
      }

      payload.interval_seconds = Math.max(60, Math.round(rawN * (timerIntervalUnit === 'hours' ? 3600 : 60)));

      return '';
    }

    if (!timerFireAt) {
      return 'Run time is required for one-shot timers';
    }

    const fireMs = Date.parse(timerFireAt);

    if (Number.isNaN(fireMs)) {
      return 'Invalid run timestamp';
    }

    payload.fire_at = new Date(fireMs).toISOString();

    return '';
  }

  async function saveInlineTimer() {
    const name = timerName.trim();
    const prompt = timerPrompt.trim();

    if (!(name && prompt)) {
      appStore.toast('Name and prompt are required', 'error');

      return;
    }

    const isEdit = Boolean(editingTimer?.id);

    const payload: JsonObject = {
      name,
      prompt,
      channel_id: timerChannel.trim() || 'general',
      schedule_kind: timerKind,
      model: timerModel.trim(),
      max_runs: Number.parseInt(timerMaxRuns || '0', 10) || 0,
    };

    const validationError = buildInlineTimerScheduleFields(payload, isEdit);

    if (validationError) {
      appStore.toast(validationError, 'error');

      return;
    }

    timerSaving = true;

    try {
      if (isEdit && editingTimer?.id) {
        await api('PATCH', `/v1/assistant/timers/${encodeURIComponent(editingTimer.id)}`, payload);
        appStore.toast(`Updated timer "${name}"`, 'ok');
      } else {
        await api('POST', '/v1/assistant/timers', payload);
        appStore.toast(`Scheduled timer "${name}"`, 'ok');
      }

      timerEditorOpen = false;
      editingTimer = null;
      await reloadTimers();
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Failed to save timer'), 'error');
    } finally {
      timerSaving = false;
    }
  }

  async function runDoctor() {
    try {
      const rep = await api<DoctorReport>('GET', '/v1/assistant/doctor');
      doctorChecks = Array.isArray(rep?.checks) ? rep.checks : [];
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Doctor check failed'), 'error');
    }
  }

  function getFieldEl(key: SettingsJsonFieldKey) {
    switch (key) {
      case 'mcpServersJson':
        return mcpTextareaEl;
      case 'extraVaultsJson':
        return extraVaultsTextareaEl;
      case 'haPathsJson':
        return haPathsTextareaEl;
      case 'credentialsJson':
        return credsTextareaEl;
      case 'notifChannelRefsJson':
        return notifRefsTextareaEl;
      case 'discChannelsJson':
        return discChannelsTextareaEl;
    }
  }

  function expandDetailsSection(detailsKey: string | undefined) {
    if (detailsKey === 'mcp') {
      mcpDetailsOpen = true;
    } else if (detailsKey === 'extraVaults') {
      extraVaultsDetailsOpen = true;
    } else if (detailsKey === 'creds') {
      credsDetailsOpen = true;
    } else if (detailsKey === 'notifRefs') {
      notifChannelRefsDetailsOpen = true;
    } else if (detailsKey === 'discChannels') {
      discChannelsDetailsOpen = true;
    }
  }

  async function handleSave() {
    const res = validateSettingsJsonFields(form);

    if (!res.ok) {
      activeTab = res.tab;
      expandDetailsSection(res.detailsKey);
      appStore.toast(res.message, 'error');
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
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text"
      >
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
        <!-- Tab 1: General -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "general" ? "" : " hidden"}`}>
          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <h4 class="m-0 text-[14px] font-semibold text-text mb-2">Core Assistant</h4>
            <div class="flex flex-col gap-1.5 min-w-0">
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.enabled} />
                <span>Enable always-on scheduler &amp; heartbeat</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.zdr} />
                <span>Enforce OpenRouter Zero Data Retention (ZDR)</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.autoApprove} />
                <span>Auto-approve all tool calls &amp; frontier escalations (bypass HITL)</span>
              </label>
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">API &amp; Heartbeat</h4>
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="OpenRouter API Key (blank = keep current)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="password"
                    placeholder={cfg.api_key_hint ? `Current: ${cfg.api_key_hint}` : "sk-or-v1-..."}
                    bind:value={form.apiKey}
                  />
                {/snippet}
              </Field>
              <Field label="Heartbeat Interval (mins, 0=off)">
                {#snippet children(id)}
                  <input {id} type="number" min="0" bind:value={form.heartbeatIntervalMinutes} />
                {/snippet}
              </Field>
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => void testOpenRouter()}>
                Test Connection
              </button>
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Primary Obsidian Vault</h4>
            <Field label="Obsidian Vault Path on Lighthouse" hint={`Active: ${cfg.effective_vault_path || ""}`}>
              {#snippet children(id)}
                <input
                  {id}
                  type="text"
                  placeholder={cfg.effective_vault_path || ""}
                  bind:value={form.vaultPath}
                />
              {/snippet}
            </Field>
            <Field label="Primary Vault Exposure (MCP Profile)">
              {#snippet children(id)}
                <select {id} bind:value={form.vaultExposure}>
                  <option value="assistant_only">assistant_only (default)</option>
                  <option value="personal_devices">personal_devices (personal MCP profile)</option>
                </select>
              {/snippet}
            </Field>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => navigateTo("#skills/memory")}>
                Open Observational Memory
              </button>
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Location &amp; Travel Defaults</h4>
            <div class="text-xs text-text-soft">
              Location sharing is opt-in per device. Used by Maps, Flights, and personal MCP tools.
            </div>
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="Precision">
                {#snippet children(id)}
                  <select {id} bind:value={form.locPrecision}>
                    <option value="coarse">Coarse (~1 km, recommended)</option>
                    <option value="exact">Exact (~11 m)</option>
                  </select>
                {/snippet}
              </Field>
              <Field label="Cache TTL (minutes)">
                {#snippet children(id)}
                  <input {id} type="number" min="5" max="10080" bind:value={form.locTtlMinutes} />
                {/snippet}
              </Field>
              <Field label="Home City / Label (fallback)">
                {#snippet children(id)}
                  <input {id} type="text" placeholder="e.g. Boston, MA" bind:value={form.locHomeLabel} />
                {/snippet}
              </Field>
              <Field label="Home Airports (IATA/ICAO, comma-separated)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    placeholder="e.g. BOS or SFO, OAK, SJC"
                    bind:value={form.locHomeAirports}
                  />
                {/snippet}
              </Field>
              <Field label="Default Timezone (IANA)">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    placeholder="e.g. America/New_York"
                    bind:value={form.locDefaultTimezone}
                  />
                {/snippet}
              </Field>
            </div>
            <label class="flex items-center gap-2 text-[13px]">
              <input type="checkbox" bind:checked={form.locReverseGeocode} />
              <span>Reverse-geocode coarse coordinates to city/region (cached)</span>
            </label>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => void clearCachedServerLocation()}>
                Clear Cached Location
              </button>
            </div>
          </section>
        </div>

        <!-- Tab 2: Models & AI -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "models" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Cloud Models &amp; Observer</h4>
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="Default Chat Model">
                {#snippet children(id)}
                  <input {id} type="text" bind:value={form.defaultChatModel} />
                {/snippet}
              </Field>
              <Field label="Fast / Heartbeat Model">
                {#snippet children(id)}
                  <input {id} type="text" bind:value={form.fastModel} />
                {/snippet}
              </Field>
              <Field label="Frontier Model">
                {#snippet children(id)}
                  <input {id} type="text" bind:value={form.frontierModel} />
                {/snippet}
              </Field>
              <Field label="Decision Model">
                {#snippet children(id)}
                  <input {id} type="text" bind:value={form.decisionModel} />
                {/snippet}
              </Field>
              <Field label="Observer / Reflector Model">
                {#snippet children(id)}
                  <input {id} type="text" bind:value={form.observerModel} />
                {/snippet}
              </Field>
              <Field label="Observer Threshold (tokens)">
                {#snippet children(id)}
                  <input {id} type="number" min="500" step="250" bind:value={form.observerThresholdTokens} />
                {/snippet}
              </Field>
              <Field label="Observer Idle Flush (mins, 0=off)">
                {#snippet children(id)}
                  <input {id} type="number" min="0" bind:value={form.observerIdleMinutes} />
                {/snippet}
              </Field>
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Frontier Auto-Routing &amp; Topic Grants</h4>
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="Routing Mode">
                {#snippet children(id)}
                  <select {id} bind:value={form.routingMode}>
                    <option value="hybrid">Hybrid (Auto + 1-tap Retry + HITL)</option>
                    <option value="gate">HITL Gate Only (Complex asks first)</option>
                    <option value="auto">Unattended Auto (No HITL)</option>
                    <option value="off">Off (Always Default Chat Model)</option>
                  </select>
                {/snippet}
              </Field>
              <Field label="Topic Grant Max Turns">
                {#snippet children(id)}
                  <input {id} type="number" min="1" max="50" bind:value={form.grantMaxTurns} />
                {/snippet}
              </Field>
              <Field label="Topic Grant Budget ($)">
                {#snippet children(id)}
                  <input {id} type="number" step="0.05" min="0.05" bind:value={form.grantMaxCostUsd} />
                {/snippet}
              </Field>
              <Field label="Topic Grant Idle Timeout (mins)">
                {#snippet children(id)}
                  <input {id} type="number" min="1" max="240" bind:value={form.grantIdleMinutes} />
                {/snippet}
              </Field>
              <Field label="Daily Spend Soft Cap ($, 0=off)">
                {#snippet children(id)}
                  <input {id} type="number" step="0.25" min="0" bind:value={form.dailySoftCapUsd} />
                {/snippet}
              </Field>
              <Field label="Topic Auto-Archive Idle (mins, 0=off)">
                {#snippet children(id)}
                  <input {id} type="number" min="0" max="10080" bind:value={form.topicAutoArchiveMinutes} />
                {/snippet}
              </Field>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.localEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Local LLM (Ollama / MLX)</strong>
                  <div class="text-xs text-text-soft">
                    Routing for local/&lt;model&gt; alias &amp; private Observer/Reflector
                  </div>
                </div>
              </label>
              <Badge text={form.localEnabled ? "On" : "Off"} variant={form.localEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.localEnabled ? "" : " hidden"}`}>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Base URL">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="http://127.0.0.1:11434/v1" bind:value={form.localBaseUrl} />
                  {/snippet}
                </Field>
                <Field label="Default Model">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="qwen3:8b" bind:value={form.localModel} />
                  {/snippet}
                </Field>
                <Field label="Keep Alive">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="2m" bind:value={form.localKeepAlive} />
                  {/snippet}
                </Field>
                <Field label="Num Context (tokens)">
                  {#snippet children(id)}
                    <input {id} type="number" min="2048" max="65536" step="1024" bind:value={form.localNumCtx} />
                  {/snippet}
                </Field>
              </div>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.embedEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Vault Semantic Search (Embeddings)</strong>
                  <div class="text-xs text-text-soft">Hybrid FTS5 + cosine vector search for Obsidian vaults</div>
                </div>
              </label>
              <Badge text={form.embedEnabled ? "On" : "Off"} variant={form.embedEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.embedEnabled ? "" : " hidden"}`}>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Provider">
                  {#snippet children(id)}
                    <select {id} bind:value={form.embedProvider}>
                      <option value="ollama">ollama</option>
                      <option value="openai">openai</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Base URL">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="http://127.0.0.1:11434" bind:value={form.embedBaseUrl} />
                  {/snippet}
                </Field>
                <Field label="Model">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="nomic-embed-text" bind:value={form.embedModel} />
                  {/snippet}
                </Field>
                <Field label="Keep Alive">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="5m" bind:value={form.embedKeepAlive} />
                  {/snippet}
                </Field>
              </div>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.transEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Local Voice Transcription (Whisper)</strong>
                  <div class="text-xs text-text-soft">Local whisper-cli + ffmpeg transcription</div>
                </div>
              </label>
              <Badge text={form.transEnabled ? "On" : "Off"} variant={form.transEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.transEnabled ? "" : " hidden"}`}>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.transAutoTranscribe} />
                <span>Auto-transcribe uploaded voice/audio attachments on arrival</span>
              </label>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Whisper Model Path (optional auto-detect)">
                  {#snippet children(id)}
                    <input
                      {id}
                      type="text"
                      placeholder="~/.fleet/models/ggml-small.en.bin"
                      bind:value={form.transModelPath}
                    />
                  {/snippet}
                </Field>
                <Field label="Language (auto or ISO code)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="auto" bind:value={form.transLanguage} />
                  {/snippet}
                </Field>
              </div>
            </div>
          </section>
        </div>

        <!-- Tab 3: Integrations -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "integrations" ? "" : " hidden"}`}>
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
                  ></textarea>
                {/snippet}
              </Field>
            </div>
          </details>
        </div>

        <!-- Tab 4: Sandbox & Host -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "sandbox" ? "" : " hidden"}`}>
          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.sbEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>OS User Space &amp; Native Seatbelt Code Mode</strong>
                  <div class="text-xs text-text-soft">
                    Runs inside isolated fleet-assistant OS user space; trusted turns run online, untrusted events use offline ephemeral dirs by default.
                  </div>
                </div>
              </label>
              <Badge text={form.sbEnabled ? "On" : "Off"} variant={form.sbEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.sbEnabled ? "" : " hidden"}`}>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Tool Calling Mode">
                  {#snippet children(id)}
                    <select {id} bind:value={form.sbCodeMode}>
                      <option value="code_only">Code Only (Default)</option>
                      <option value="hybrid">Hybrid (Direct + Code)</option>
                      <option value="off">Off (Direct Tools Only)</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Live Approval Wait Timeout (s, 15-600)">
                  {#snippet children(id)}
                    <input {id} type="number" min="15" max="600" bind:value={form.sbCodeAprTimeout} />
                  {/snippet}
                </Field>
                <Field label="Workspace Auto-Cleanup (days, 0 = off)">
                  {#snippet children(id)}
                    <input {id} type="number" min="0" max="365" bind:value={form.sbRetentionDays} />
                  {/snippet}
                </Field>
                <Field label="Max File Size (MB)">
                  {#snippet children(id)}
                    <input {id} type="number" min="1" max="100" bind:value={form.sbMaxFileMb} />
                  {/snippet}
                </Field>
              </div>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.sbUntrustedNet} />
                <span>Allow outbound network during untrusted event runs (default off)</span>
              </label>
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => void openAssistantPermissionsModal(() => { void onSaved?.(); })}
                >
                  Open Permissions &amp; Trust
                </button>
                <button type="button" class="btn btn-sm" onclick={() => void resetSandbox()}>
                  Reset Sandbox
                </button>
              </div>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.haEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Owner Host Access &amp; POSIX ACLs</strong>
                  <div class="text-xs text-text-soft">
                    Rare owner-side host_exec over fleet-rpc.sock (requires Web/CLI once-only approval) and agent-proposed macOS POSIX ACL directory grants. Secret stores are kernel-denied.
                  </div>
                </div>
              </label>
              <Badge text={form.haEnabled ? "On" : "Off"} variant={form.haEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.haEnabled ? "" : " hidden"}`}>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.haAllowExec} />
                <span>Enable Seatbelt-sandboxed host_exec (direct chat only)</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.haAutoReadExec} />
                <span>Auto-allow safe read-only argv commands in host_exec (ls, rg, git status/diff/log, brew list, launchctl list)</span>
              </label>
              <Field label="host_exec Timeout (seconds, 1-120)">
                {#snippet children(id)}
                  <input {id} type="number" min="1" max="120" bind:value={form.haTimeoutSec} />
                {/snippet}
              </Field>
              <Field label="Allowed Host Paths (JSON array)">
                {#snippet children(id)}
                  <textarea
                    bind:this={haPathsTextareaEl}
                    {id}
                    rows="4"
                    class="font-mono text-xs"
                    placeholder={`[{"name":"dotfiles","path":"~/.config","mode":"read_write"},{"name":"logs","path":"~/.fleet","mode":"read_only","include":["*.log"]}]`}
                    bind:value={form.haPathsJson}
                  ></textarea>
                {/snippet}
              </Field>
            </div>
          </section>
        </div>

        <!-- Tab 5: Alerts & Discord -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "alerts" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Deep Links</h4>
            <Field label="Fleet Console Base URL (shared by Discord Bot & Webhooks)">
              {#snippet children(id)}
                <input
                  {id}
                  type="text"
                  placeholder="https://fleet.example.com"
                  bind:value={form.sharedBaseUrl}
                />
              {/snippet}
            </Field>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.evEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Events &amp; Smart Alerting</strong>
                  <div class="text-xs text-text-soft">Smart event routing from Event Bus (#events log always stays on)</div>
                </div>
              </label>
              <Badge text={form.evEnabled ? "On" : "Off"} variant={form.evEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.evEnabled ? "" : " hidden"}`}>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Default Discord Ping Policy">
                  {#snippet children(id)}
                    <select {id} bind:value={form.evDefaultPing}>
                      <option value="opt_in">Opt-in only (Sacred — Notify Jobs &amp; critical only)</option>
                      <option value="smart">Smart (System-1 LLM gate)</option>
                      <option value="action_only">Actionable items only</option>
                      <option value="urgent_only">Urgent alerts only</option>
                      <option value="always">Always ping</option>
                      <option value="never">Never ping</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Default Channel Mirrors">
                  {#snippet children(id)}
                    <select {id} bind:value={form.evDefaultChannelNotify}>
                      <option value="smart">Smart (quiet mirrors when #pings fires)</option>
                      <option value="silent">Silent mirrors</option>
                      <option value="loud">Loud mirrors</option>
                      <option value="off">Off (no channel mirror)</option>
                    </select>
                  {/snippet}
                </Field>
              </div>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.evSmartPingGate} />
                <span>Smart Ping Gate (use System-1 LLM when policy is Smart)</span>
              </label>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Quiet Hours Start (HH:MM)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="23:00" bind:value={form.evQuietStart} />
                  {/snippet}
                </Field>
                <Field label="Quiet Hours End (HH:MM)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="07:00" bind:value={form.evQuietEnd} />
                  {/snippet}
                </Field>
                <Field label="Timezone (Local, UTC, IANA)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Local" bind:value={form.evTimezone} />
                  {/snippet}
                </Field>
                <Field label="Waiting Dwell Alert (mins)">
                  {#snippet children(id)}
                    <input {id} type="number" min="1" bind:value={form.evDwellMinutes} />
                  {/snippet}
                </Field>
                <Field label="Escalation Cooldown (mins)">
                  {#snippet children(id)}
                    <input {id} type="number" min="1" bind:value={form.evCooldownMinutes} />
                  {/snippet}
                </Field>
              </div>
              <Field
                label="Agent Transition Notifications"
                hint="Actionable states for proactive triage and default watches. Explicit per-session watches override this list."
              >
                {#snippet children(_id)}
                  <div class="flex flex-col gap-1.5 min-w-0">
                    <div
                      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                    >
                      {#each AGENT_NOTIFY_OPTIONS as opt (opt.value)}
                        <label class="flex items-center gap-2 text-[13px]">
                          <input
                            type="checkbox"
                            data-agent-notify-state={opt.value}
                            bind:checked={form.evAgentNotifyStates[opt.value]}
                          />
                          <span>{opt.label}</span>
                        </label>
                      {/each}
                    </div>
                  </div>
                {/snippet}
              </Field>
              <div class="flex flex-wrap items-center gap-1.5">
                <button type="button" class="btn btn-sm" onclick={() => navigateTo("#inbox/notify")}>
                  Manage Notify Jobs →
                </button>
              </div>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.discEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Discord Bot (Two-Way Sync &amp; Approvals)</strong>
                  <div class="text-xs text-text-soft">Interactive 1-to-1 channel mirroring &amp; Approve / Deny buttons</div>
                </div>
              </label>
              <Badge text={form.discEnabled ? "On" : "Off"} variant={form.discEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.discEnabled ? "" : " hidden"}`}>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.discAutoSync} />
                <span>Auto-manage Discord channels under category (requires Manage Channels)</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.discAllowApprovals} />
                <span>Allow interactive Approve / Deny buttons in Discord</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.discAutoApprove} />
                <span>Auto-approve Discord turns (bypass HITL for Discord messages)</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.discMirrorWeb} />
                <span>Mirror Fleet Console &amp; timer turns to Discord (keeps history synced)</span>
              </label>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.discSilentMirrors} />
                <span>Suppress notifications on Web mirrors (flags: 4096; ping #pings only when async/done)</span>
              </label>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Bot Token 1Password Ref">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="op://Fleet-Agent/Discord/bot_token" bind:value={form.discTokenRef} />
                  {/snippet}
                </Field>
                <Field label="Authorized Discord User ID">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="18-digit Discord User ID" bind:value={form.discUserId} />
                  {/snippet}
                </Field>
                <Field label="Discord Server ID (optional if 1 server)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Auto-detected if in 1 server" bind:value={form.discGuildId} />
                  {/snippet}
                </Field>
                <Field label="Category Name">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Fleet Assistant" bind:value={form.discCategoryName} />
                  {/snippet}
                </Field>
                <Field label="Ping Channel Name">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="pings" bind:value={form.discPingName} />
                  {/snippet}
                </Field>
                <Field label="Ping Channel ID (auto-synced)">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="Auto-synced #pings channel ID" bind:value={form.discPingId} />
                  {/snippet}
                </Field>
                <Field label="Async Done Ping Threshold (sec)">
                  {#snippet children(id)}
                    <input {id} type="number" min="5" max="3600" bind:value={form.discAsyncPingSec} />
                  {/snippet}
                </Field>
              </div>
              <details
                class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
                bind:open={discChannelsDetailsOpen}
              >
                <summary>1-to-1 Channel Map (JSON override)</summary>
                <div class="mt-2">
                  <Field label="Channel Map">
                    {#snippet children(id)}
                      <textarea
                        bind:this={discChannelsTextareaEl}
                        {id}
                        rows="4"
                        class="font-mono text-xs"
                        placeholder={`{"general":"123456789012345678","work":"234567890123456789"}`}
                        bind:value={form.discChannelsJson}
                      ></textarea>
                    {/snippet}
                  </Field>
                </div>
              </details>
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={syncingDiscord}
                  onclick={() => void syncDiscordChannels()}
                >
                  {syncingDiscord ? "Syncing…" : "Sync Discord Channels"}
                </button>
              </div>
            </div>
          </section>

          <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input type="checkbox" bind:checked={form.notifEnabled} />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Discord Webhooks (Read-Only Fallback)</strong>
                  <div class="text-xs text-text-soft">Optional if Two-Way Discord Bot is enabled above</div>
                </div>
              </label>
              <Badge text={form.notifEnabled ? "On" : "Off"} variant={form.notifEnabled ? "ok" : "neutral"} />
            </div>
            <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.notifEnabled ? "" : " hidden"}`}>
              <label class="flex items-center gap-2 text-[13px]">
                <input type="checkbox" bind:checked={form.notifApprovals} />
                <span>Notify immediately on pending HITL approvals</span>
              </label>
              <div
                class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
              >
                <Field label="Discord Webhook 1Password Ref">
                  {#snippet children(id)}
                    <input
                      {id}
                      type="text"
                      placeholder="op://Fleet-Agent/Discord/webhook"
                      bind:value={form.notifWebhookRef}
                    />
                  {/snippet}
                </Field>
                <Field label="Minimum Outbox Priority">
                  {#snippet children(id)}
                    <select {id} bind:value={form.notifMinPriority}>
                      <option value="low">low</option>
                      <option value="normal">normal</option>
                      <option value="urgent">urgent</option>
                    </select>
                  {/snippet}
                </Field>
              </div>
              <details
                class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
                bind:open={notifChannelRefsDetailsOpen}
              >
                <summary>Per-Category / Channel Webhook Refs (optional JSON)</summary>
                <div class="mt-2">
                  <Field label="Channel Webhook Refs">
                    {#snippet children(id)}
                      <textarea
                        bind:this={notifRefsTextareaEl}
                        {id}
                        rows="3"
                        class="font-mono text-xs"
                        placeholder={`{"approvals":"op://Fleet-Agent/Discord-Approvals/webhook"}`}
                        bind:value={form.notifChannelRefsJson}
                      ></textarea>
                    {/snippet}
                  </Field>
                </div>
              </details>
              <div class="flex flex-wrap items-center gap-1.5">
                <button type="button" class="btn btn-sm" onclick={() => void testDiscordAlert()}>
                  Test Discord Alert
                </button>
              </div>
            </div>
          </section>
        </div>

        <!-- Tab 6: Timers & Health -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "timers" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <div class="flex flex-wrap items-center justify-between gap-2 m-0">
              <h4 class="m-0 text-[14px] font-semibold text-text">Scheduled Timers ({timers.length})</h4>
              <div class="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => openTimerEditor(null)}
                >
                  + New Timer
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => void addMorningBriefingTimer()}
                >
                  + Weekday Morning Briefing (8am)
                </button>
              </div>
            </div>

            {#if timerEditorOpen}
              <div
                class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-1.5 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
              >
                <div
                  class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
                >
                  <strong>{editingTimer?.id ? `Edit Timer · ${editingTimer.name}` : "New Scheduled Timer"}</strong>
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => {
                      timerEditorOpen = false;
                      editingTimer = null;
                    }}
                  >
                    Close
                  </button>
                </div>
                <div
                  class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                >
                  <Field label="Job Name">
                    {#snippet children(id)}
                      <input {id} type="text" placeholder="e.g. weekly-brag" bind:value={timerName} />
                    {/snippet}
                  </Field>
                  <Field label="Target Channel">
                    {#snippet children(id)}
                      <input
                        {id}
                        type="text"
                        placeholder="general"
                        disabled={Boolean(editingTimer?.id && editingTimer.topic_id)}
                        bind:value={timerChannel}
                      />
                    {/snippet}
                  </Field>
                </div>
                <Field label="Schedule Type">
                  {#snippet children(id)}
                    <select {id} bind:value={timerKind}>
                      <option value="cron">Recurring (Cron)</option>
                      <option value="interval">Interval</option>
                      <option value="once">One-shot</option>
                    </select>
                  {/snippet}
                </Field>
                {#if timerKind === "cron"}
                  <div class="flex flex-col gap-1.5 min-w-0">
                    <div
                      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                    >
                      <Field label="Frequency">
                        {#snippet children(id)}
                          <select {id} bind:value={timerFreq}>
                            <option value="daily">Daily</option>
                            <option value="weekdays">Weekdays (Mon–Fri)</option>
                            <option value="weekly">Weekly (pick days)</option>
                            <option value="custom">Custom cron expression</option>
                          </select>
                        {/snippet}
                      </Field>
                      {#if timerFreq !== "custom"}
                        <Field label="Time (server local)">
                          {#snippet children(id)}
                            <input {id} type="time" bind:value={timerTime} />
                          {/snippet}
                        </Field>
                      {/if}
                    </div>
                    {#if timerFreq === "weekly"}
                      <Field label="Days of week">
                        {#snippet children(_id)}
                          <div class="flex flex-wrap gap-[5px]">
                            {#each DAY_NAMES_SHORT as lbl, idx}
                              {@const active = timerWeekdays.includes(idx)}
                              <button
                                type="button"
                                class={`rounded-full px-[9px] py-1 font-[inherit] text-xs cursor-pointer border ${active ? "border-accent bg-accent-soft text-accent font-semibold" : "border-border-strong bg-bg text-text-muted font-medium"}`}
                                aria-pressed={active ? "true" : "false"}
                                onclick={() => toggleTimerWeekday(idx)}
                              >
                                {lbl}
                              </button>
                            {/each}
                          </div>
                        {/snippet}
                      </Field>
                    {/if}
                    {#if timerFreq === "custom"}
                      <Field label="5-field Cron Expression">
                        {#snippet children(id)}
                          <input
                            {id}
                            type="text"
                            class="font-mono text-xs"
                            placeholder="min hour dom mon dow (e.g. 0 16 * * 5)"
                            bind:value={timerCustomCron}
                          />
                        {/snippet}
                      </Field>
                    {/if}
                    <div class="text-xs text-text-soft">
                      {currentTimerCronExpr
                        ? `Schedule: ${describeCronExpr(currentTimerCronExpr)} (${currentTimerCronExpr})`
                        : "Enter a 5-field cron expression."}
                    </div>
                  </div>
                {:else if timerKind === "interval"}
                  <div
                    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                  >
                    <Field label="Repeat Every">
                      {#snippet children(id)}
                        <input {id} type="number" min="1" bind:value={timerIntervalVal} />
                      {/snippet}
                    </Field>
                    <Field label="Unit">
                      {#snippet children(id)}
                        <select {id} bind:value={timerIntervalUnit}>
                          <option value="minutes">Minutes</option>
                          <option value="hours">Hours</option>
                        </select>
                      {/snippet}
                    </Field>
                  </div>
                {:else}
                  <Field label="Run At (local time)">
                    {#snippet children(id)}
                      <input {id} type="datetime-local" bind:value={timerFireAt} />
                    {/snippet}
                  </Field>
                {/if}
                <Field label="Task Prompt">
                  {#snippet children(id)}
                    <textarea
                      {id}
                      rows="3"
                      placeholder="Instructions for the assistant when this job fires..."
                      bind:value={timerPrompt}
                    ></textarea>
                  {/snippet}
                </Field>
                <details class="border border-border-subtle rounded-[8px] px-2.5 py-2 bg-surface-alt">
                  <summary class="text-xs text-text-soft cursor-pointer select-none">
                    Advanced options (model, max runs, expiry)
                  </summary>
                  <div class="flex flex-col gap-1.5 min-w-0 mt-2">
                    <div
                      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                    >
                      <Field label="Model Override">
                        {#snippet children(id)}
                          <input {id} type="text" placeholder="Optional model slug" bind:value={timerModel} />
                        {/snippet}
                      </Field>
                      <Field label="Max Runs">
                        {#snippet children(id)}
                          <input {id} type="number" min="0" placeholder="0 or blank = unlimited" bind:value={timerMaxRuns} />
                        {/snippet}
                      </Field>
                    </div>
                    <Field label="Expires At (optional)">
                      {#snippet children(id)}
                        <input {id} type="datetime-local" bind:value={timerExpiresAt} />
                      {/snippet}
                    </Field>
                  </div>
                </details>
                <div
                  class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
                >
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => {
                      timerEditorOpen = false;
                      editingTimer = null;
                    }}
                  >
                    Cancel
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={timerSaving}
                    onclick={() => void saveInlineTimer()}
                  >
                    {editingTimer?.id ? "Save Changes" : "Create Timer"}
                  </button>
                </div>
              </div>
            {/if}

            <div class="flex flex-col gap-1.5 min-w-0">
              {#if timers.length === 0}
                <div class="text-xs text-text-soft">No timers scheduled yet.</div>
              {:else}
                {#each timers as t (t.id)}
                  {@const nextInfo = t.enabled !== false && t.next_run_at ? formatNextRun(t.next_run_at) : null}
                  <div
                    class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
                  >
                    <div class="flex flex-wrap items-center gap-1.5">
                      <strong class="text-xs">{t.name}</strong>
                      <Badge text={`#${t.channel_id || "general"}`} variant="neutral" />
                      {#if t.topic_id}
                        <Badge text="topic" variant="neutral" />
                      {/if}
                      {#if Number(t.max_runs) > 0}
                        <Badge text={`${t.run_count || 0}/${t.max_runs}`} variant="neutral" />
                      {/if}
                      {#if t.enabled === false}
                        <Badge text="done" variant="neutral" />
                      {/if}
                      {#if t.schedule_kind === "cron" && t.cron_expr}
                        <span class="text-xs text-text-soft">{describeCronExpr(t.cron_expr)}</span>
                      {/if}
                      <span class="text-xs text-text-soft">
                        {nextInfo ? `next ${nextInfo.primary}` : `next ${t.next_run_at || "-"}`}
                      </span>
                    </div>
                    <div class="flex flex-wrap items-center gap-1.5">
                      <button type="button" class="btn btn-sm" onclick={() => openTimerEditor(t)}>
                        Edit
                      </button>
                      <button
                        type="button"
                        class="btn btn-sm btn-danger"
                        onclick={() => void deleteTimer(t)}
                      >
                        Delete
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Diagnostics &amp; Doctor</h4>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm btn-primary" onclick={() => void runDoctor()}>
                Run Doctor
              </button>
              <button type="button" class="btn btn-sm" onclick={() => void testOpenRouter()}>
                Test OpenRouter
              </button>
            </div>
            {#if doctorChecks.length > 0}
              <div class="flex flex-col gap-1.5 min-w-0 mt-2">
                {#each doctorChecks as c}
                  {@const variant =
                    c.status === "ok"
                      ? "ok"
                      : c.status === "fail"
                        ? "danger"
                        : c.status === "warn"
                          ? "warn"
                          : "neutral"}
                  <div
                    class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
                  >
                    <div
                      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
                    >
                      <strong>{c.name}</strong>
                      <Badge text={c.status} {variant} />
                    </div>
                    <div class="text-xs">{c.detail || ""}</div>
                    {#if c.hint}
                      <div class="text-xs text-text-soft font-mono mt-1">{c.hint}</div>
                    {/if}
                  </div>
                {/each}
              </div>
            {/if}
          </section>
        </div>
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
