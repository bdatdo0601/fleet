<script module lang="ts">
  import { NAV_ITEMS } from '../lib/stores/app.svelte';
  import type { CallerInfo } from '../lib/types';

  export const AUTO_REFRESH_OPTIONS: readonly { value: string; label: string }[] = [
    { value: '0', label: 'Auto: Off' },
    { value: '5000', label: 'Auto: 5s' },
    { value: '15000', label: 'Auto: 15s' },
    { value: '30000', label: 'Auto: 30s' },
  ];

  export function getVisibleNavItems(isAdmin: boolean, assistantAvailable = true) {
    return NAV_ITEMS.filter(
      (item) => (!item.adminOnly || isAdmin) && (item.id !== 'chat' || assistantAvailable)
    );
  }

  export function formatCallerText(caller: CallerInfo | null) {
    return caller ? `${caller.name} · ${caller.ip} · ${caller.group}` : 'connecting…';
  }

  export function formatThemeLabel(mode: string) {
    if (mode === 'dark') {
      return 'Theme: Dark';
    }

    if (mode === 'light') {
      return 'Theme: Light';
    }

    return 'Theme: Auto';
  }

  export function formatAlertsLabel(active: boolean) {
    return active ? 'Alerts: On' : 'Alerts: Off';
  }
</script>

<script lang="ts">
  import { appStore } from '../lib/stores/app.svelte';

  interface Props {
    variant: 'popover' | 'drawer';
    onCloseDrawer?: () => void;
  }

  let { variant, onCloseDrawer }: Props = $props();

  const callerText = $derived(formatCallerText(appStore.caller));
  const themeLabel = $derived(formatThemeLabel(appStore.themeMode));
  const alertsLabel = $derived(formatAlertsLabel(appStore.alertsActive));

  function handleAutoRefreshChange(ev: Event) {
    if (ev.currentTarget instanceof HTMLSelectElement) {
      appStore.setAutoRefresh(Number.parseInt(ev.currentTarget.value, 10) || 0);
    }
  }
</script>

{#if variant === 'popover'}
  <div
    id="caller-badge"
    class="max-w-full truncate rounded-[8px] border border-border-subtle bg-surface-alt px-[9px] py-1 font-mono text-xs text-text-muted"
  >
    {callerText}
  </div>
  <button
    type="button"
    class="btn btn-sm w-full max-lg:min-h-[38px]"
    disabled={appStore.refreshingApp}
    onclick={() => appStore.refreshApp()}
  >
    {appStore.refreshingApp ? 'Refreshing…' : 'Refresh Fleet'}
  </button>
  <label for="refresh-select" title="Auto-refresh interval">
    <span class="sr-only">Auto refresh</span>
    <select
      id="refresh-select"
      class="w-full rounded-[6px] border border-border-strong bg-surface px-2 py-[5px] text-xs text-text"
      aria-label="Auto refresh"
      value={String(appStore.refreshMs)}
      onchange={handleAutoRefreshChange}
    >
      {#each AUTO_REFRESH_OPTIONS as opt (opt.value)}
        <option value={opt.value}>{opt.label}</option>
      {/each}
    </select>
  </label>
  {#if appStore.isAdmin}
    <button
      id="notify-btn"
      type="button"
      class="btn btn-sm w-full"
      title="Toggle browser notifications for assistant alerts"
      onclick={() => appStore.toggleAlerts()}
    >
      {alertsLabel}
    </button>
  {/if}
{:else}
  <div class="flex flex-col gap-2 border-t border-border pt-2.5">
    <div
      id="drawer-caller"
      class="max-w-full truncate rounded-[8px] border border-border-subtle bg-surface-alt px-[9px] py-1 font-mono text-xs text-text-muted"
    >
      {callerText}
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      {#if appStore.installPrompt}
        <button
          id="drawer-install"
          type="button"
          class="btn btn-sm btn-primary flex-[1_1_200px]"
          onclick={() => {
            onCloseDrawer?.();
            void appStore.promptInstall();
          }}
        >
          Install Fleet app
        </button>
      {/if}
      <button
        id="drawer-refresh"
        type="button"
        class="btn btn-sm flex-[1_1_200px]"
        disabled={appStore.refreshingApp}
        onclick={() => appStore.refreshApp()}
      >
        {appStore.refreshingApp ? 'Refreshing…' : 'Refresh Fleet'}
      </button>
      <button
        id="drawer-theme"
        type="button"
        class="btn btn-sm flex-[1_1_200px]"
        aria-label={`${themeLabel}. Click to cycle theme.`}
        onclick={() => appStore.toggleTheme()}
      >
        {themeLabel}
      </button>
      <button
        id="drawer-notify"
        type="button"
        class={`btn btn-sm flex-[1_1_200px]${appStore.isAdmin ? '' : ' hidden'}`}
        onclick={() => {
          onCloseDrawer?.();
          void appStore.toggleAlerts();
        }}
      >
        {alertsLabel}
      </button>
    </div>
    <label class="flex min-w-0 flex-col gap-[5px]">
      <span class="text-xs font-semibold text-text-muted">Auto-refresh</span>
      <select
        id="drawer-refresh-select"
        class="max-md:min-h-10 max-md:text-base"
        aria-label="Drawer auto refresh"
        value={String(appStore.refreshMs)}
        onchange={handleAutoRefreshChange}
      >
        {#each AUTO_REFRESH_OPTIONS as opt (opt.value)}
          <option value={opt.value}>{opt.label}</option>
        {/each}
      </select>
    </label>
  </div>
{/if}
