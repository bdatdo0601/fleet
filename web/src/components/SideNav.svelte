<script lang="ts">
  import { appStore, NAV_ITEMS, type NavItem } from '../lib/stores/app.svelte';
  import SvgIcon from './SvgIcon.svelte';

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();

  const NAV_EXPANDED_KEY = 'fleet_nav_expanded';

  function loadNavExpanded() {
    if (typeof localStorage === 'undefined') {
      return false;
    }

    try {
      return localStorage.getItem(NAV_EXPANDED_KEY) === '1';
    } catch {
      return false;
    }
  }

  function saveNavExpanded(next: boolean) {
    if (typeof localStorage === 'undefined') {
      return;
    }

    try {
      localStorage.setItem(NAV_EXPANDED_KEY, next ? '1' : '0');
    } catch {
      return;
    }
  }

  let expanded = $state(loadNavExpanded());
  let controlsEl = $state<HTMLDivElement | null>(null);
  let toggleEl = $state<HTMLButtonElement | null>(null);

  const visibleItems = $derived<NavItem[]>(
    NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin)
  );

  const callerText = $derived(
    appStore.caller
      ? `${appStore.caller.name} · ${appStore.caller.ip} · ${appStore.caller.group}`
      : 'connecting…'
  );

  const themeLabel = $derived(
    appStore.themeMode === 'dark'
      ? 'Theme: Dark'
      : appStore.themeMode === 'light'
        ? 'Theme: Light'
        : 'Theme: Auto'
  );

  const themeIconPaths = $derived(
    appStore.themeMode === 'dark'
      ? ['M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z']
      : appStore.themeMode === 'light'
        ? [
            'M12 1v2M12 21v2M4.22 4.22l1.42 1.42M18.36 18.36l1.42 1.42M1 12h2M21 12h2M4.22 19.78l1.42-1.42M18.36 5.64l1.42-1.42',
            'M12 7a5 5 0 1 0 0 10 5 5 0 0 0 0-10z',
          ]
        : ['M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20z', 'M12 2v20']
  );

  const alertsLabel = $derived(appStore.alertsActive ? 'Alerts: On' : 'Alerts: Off');

  $effect(() => {
    const onDocClick = (ev: MouseEvent) => {
      if (
        appStore.controlsOpen &&
        controlsEl &&
        ev.target instanceof Node &&
        !controlsEl.contains(ev.target) &&
        !toggleEl?.contains(ev.target)
      ) {
        appStore.controlsOpen = false;
      }
    };

    document.addEventListener('click', onDocClick);

    return () => document.removeEventListener('click', onDocClick);
  });

  function toggleExpanded() {
    expanded = !expanded;
    saveNavExpanded(expanded);
  }

  const FOOTER_BTN_BASE =
    'flex h-8 w-full items-center rounded-[8px] border-0 bg-transparent text-text-muted transition-[background-color,color] duration-150 hover:bg-surface-alt hover:text-text cursor-pointer';
</script>

<aside
  id="side-nav"
  aria-label="Sidebar"
  class={`max-md:hidden sticky top-0 z-30 flex h-dvh view-chat:h-full shrink-0 flex-col overflow-visible border-r border-border-subtle bg-surface-glass pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)] pl-[env(safe-area-inset-left)] backdrop-blur-[10px] transition-[width] duration-150 motion-reduce:transition-none ${expanded ? 'w-[204px]' : 'w-[56px]'}`}
>
  <div
    class={`flex h-[49px] flex-none items-center border-b border-border-subtle ${expanded ? 'px-3' : 'justify-center px-2'}`}
  >
    <a
      href="#overview"
      title="Fleet Overview"
      class="inline-flex min-w-0 items-center gap-2 text-base font-bold tracking-[-0.02em] text-text hover:no-underline"
    >
      <img src="/assets/favicon.svg" alt="" class="size-[22px] shrink-0 rounded-[5px]" />
      {#if expanded}
        <span class="fn-brand truncate">fleet</span>
      {:else}
        <span class="sr-only">fleet</span>
      {/if}
    </a>
  </div>

  <nav
    id="main-nav"
    aria-label="Primary"
    class="flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto px-2 py-2.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
  >
    {#each visibleItems as item (item.id)}
      {@const isActive = appStore.route === item.id}
      {@const count = badgeFor(item.id)}
      <a
        href={item.href}
        title={expanded ? undefined : item.label}
        aria-current={isActive ? 'page' : undefined}
        class={`relative flex h-9 shrink-0 items-center rounded-[8px] transition-[background-color,color] duration-150 hover:no-underline ${expanded ? 'gap-2.5 px-2.5' : 'justify-center px-0'} ${isActive ? 'bg-accent-soft font-semibold text-accent-text' : 'font-medium text-text-muted hover:bg-surface-alt hover:text-text'}`}
      >
        <SvgIcon paths={item.icon} className="size-[18px] shrink-0" />
        <span class={expanded ? 'min-w-0 flex-1 truncate text-[13px]' : 'sr-only'}>
          {item.label}
        </span>
        {#if count > 0}
          {#if expanded}
            <span
              class={`inline-flex h-[17px] min-w-[17px] shrink-0 items-center justify-center rounded-full px-[5px] text-[10.5px] leading-none font-bold ${item.id === 'agent' ? 'bg-accent-soft text-accent-text' : 'bg-warn-bg text-warn-text'}`}
            >
              {count > 99 ? '99+' : String(count)}
            </span>
          {:else}
            <span
              class={`absolute top-0.5 right-0.5 inline-flex h-[15px] min-w-[15px] items-center justify-center rounded-full px-1 text-[9.5px] leading-none font-bold ${item.id === 'agent' ? 'bg-accent text-accent-fg' : 'bg-warn-bg text-warn-text'}`}
            >
              {count > 99 ? '99+' : String(count)}
            </span>
          {/if}
        {/if}
      </a>
    {/each}
  </nav>

  <div class="relative flex flex-none flex-col gap-1 border-t border-border-subtle px-2 py-2">
    {#if appStore.installPrompt}
      <button
        id="install-btn"
        type="button"
        class={`btn btn-sm btn-primary w-full ${expanded ? 'justify-start px-2.5' : 'justify-center px-0'}`}
        aria-label="Install Fleet app"
        title="Install Fleet app"
        onclick={() => appStore.promptInstall()}
      >
        <SvgIcon
          paths={['M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4', 'M7 10l5 5 5-5', 'M12 15V3']}
          className="size-4 shrink-0"
        />
        {#if expanded}
          <span class="truncate text-xs">Install</span>
        {/if}
      </button>
    {/if}

    <button
      id="refresh-btn"
      type="button"
      class={`${FOOTER_BTN_BASE} ${expanded ? 'gap-2.5 px-2.5' : 'justify-center px-0'}`}
      aria-label="Refresh data"
      title="Refresh data"
      onclick={() => appStore.refresh()}
    >
      <SvgIcon
        paths={[
          'M23 4v6h-6',
          'M1 20v-6h6',
          'M3.51 9a9 9 0 0 1 14.85-3.36L23 10M1 14l4.64 4.36A9 9 0 0 0 20.49 15',
        ]}
        className="size-[17px] shrink-0"
      />
      {#if expanded}
        <span class="truncate text-[12.5px] font-medium">Refresh data</span>
      {/if}
    </button>

    <button
      id="theme-btn"
      type="button"
      class={`${FOOTER_BTN_BASE} ${expanded ? 'gap-2.5 px-2.5' : 'justify-center px-0'}`}
      title={themeLabel}
      aria-label={`${themeLabel}. Click to cycle theme.`}
      onclick={() => appStore.toggleTheme()}
    >
      <SvgIcon paths={themeIconPaths} className="size-[17px] shrink-0" />
      {#if expanded}
        <span class="truncate text-[12.5px] font-medium">{themeLabel}</span>
      {/if}
    </button>

    <button
      bind:this={toggleEl}
      id="controls-toggle"
      type="button"
      class={`${FOOTER_BTN_BASE} ${expanded ? 'gap-2.5 px-2.5' : 'justify-center px-0'} ${appStore.controlsOpen ? 'bg-accent-soft text-accent-text' : ''}`}
      aria-expanded={appStore.controlsOpen ? 'true' : 'false'}
      aria-controls="nav-controls"
      aria-label="Session info and preferences"
      title={appStore.caller ? callerText : 'Preferences'}
      onclick={(ev) => {
        ev.stopPropagation();
        appStore.controlsOpen = !appStore.controlsOpen;
      }}
    >
      <SvgIcon
        paths={[
          'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6z',
          'M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.77 1 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z',
        ]}
        className="size-[17px] shrink-0"
      />
      {#if expanded}
        <span class="truncate text-[12.5px] font-medium">
          {appStore.caller ? appStore.caller.name : 'Prefs'}
        </span>
      {/if}
    </button>

    <button
      id="nav-expand-btn"
      type="button"
      class={`${FOOTER_BTN_BASE} ${expanded ? 'gap-2.5 px-2.5' : 'justify-center px-0'}`}
      aria-label={expanded ? 'Collapse sidebar' : 'Expand sidebar'}
      aria-expanded={expanded ? 'true' : 'false'}
      title={expanded ? 'Collapse sidebar' : 'Expand sidebar'}
      onclick={toggleExpanded}
    >
      <SvgIcon
        paths={expanded ? ['M15 18l-6-6 6-6'] : ['M9 18l6-6-6-6']}
        className="size-[17px] shrink-0"
      />
      {#if expanded}
        <span class="truncate text-[12.5px] font-medium">Collapse</span>
      {/if}
    </button>

    {#if appStore.controlsOpen}
      <div
        bind:this={controlsEl}
        id="nav-controls"
        class="absolute bottom-2 left-[calc(100%+8px)] z-40 flex w-[252px] flex-col items-stretch gap-2 rounded-[10px] border border-border-strong bg-surface p-3 shadow-overlay"
      >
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
            onchange={(ev) => appStore.setAutoRefresh(Number.parseInt(ev.currentTarget.value, 10) || 0)}
          >
            <option value="0">Auto: Off</option>
            <option value="5000">Auto: 5s</option>
            <option value="15000">Auto: 15s</option>
            <option value="30000">Auto: 30s</option>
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
      </div>
    {/if}
  </div>
</aside>
