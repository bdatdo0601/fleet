<script lang="ts">
  import { appStore, NAV_ITEMS, type NavItem } from "../lib/stores/app.svelte";

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();

  const visibleItems = $derived<NavItem[]>(NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin));

  const callerText = $derived(
    appStore.caller ? `${appStore.caller.name} · ${appStore.caller.ip} · ${appStore.caller.group}` : "connecting…",
  );

  const toggleText = $derived(appStore.caller ? `${appStore.caller.name} ▾` : "Prefs ▾");

  const themeLabel = $derived(
    appStore.themeMode === "dark" ? "Theme: Dark" : appStore.themeMode === "light" ? "Theme: Light" : "Theme: Auto",
  );

  const alertsLabel = $derived(appStore.alertsActive ? "Alerts: On" : "Alerts: Off");

  let controlsEl = $state<HTMLDivElement | null>(null);
  let toggleEl = $state<HTMLButtonElement | null>(null);

  $effect(() => {
    const onDocClick = (ev: MouseEvent) => {
      if (
        appStore.controlsOpen &&
        controlsEl &&
        ev.target instanceof Node &&
        !controlsEl.contains(ev.target) &&
        ev.target !== toggleEl
      ) {
        appStore.controlsOpen = false;
      }
    };

    document.addEventListener("click", onDocClick);

    return () => document.removeEventListener("click", onDocClick);
  });
</script>

<header
  class="sticky top-0 z-25 flex flex-nowrap items-center justify-between gap-x-3.5 gap-y-2.5 border-b border-border-subtle bg-surface-glass pt-[max(8px,env(safe-area-inset-top))] pr-[max(18px,env(safe-area-inset-right))] pb-2 pl-[max(18px,env(safe-area-inset-left))] backdrop-blur-[10px] max-md:gap-2 max-md:pr-[max(12px,env(safe-area-inset-right))] max-md:pl-[max(12px,env(safe-area-inset-left))] view-chat:hidden"
>
  <div class="flex min-w-0 flex-auto flex-nowrap items-center gap-x-3 gap-y-2 max-md:flex-none">
    <a
      href="#overview"
      class="inline-flex flex-none items-center gap-2 text-base font-bold tracking-[-0.02em] text-text hover:no-underline"
    >
      <img src="/assets/favicon.svg" alt="" class="size-[22px] rounded-[5px]" />
      <span>fleet</span>
    </a>
    <nav
      id="main-nav"
      class="flex min-w-0 flex-nowrap gap-0.5 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden max-md:hidden"
      aria-label="Primary"
    >
      {#each visibleItems as item (item.id)}
        {@const isActive = appStore.route === item.id}
        {@const count = badgeFor(item.id)}
        <a
          href={item.href}
          class={`inline-flex flex-none items-center gap-1.5 rounded-[8px] px-[11px] py-1.5 whitespace-nowrap transition-[background-color,color] duration-150 hover:no-underline ${isActive ? "bg-accent-soft font-semibold text-accent-text" : "font-medium text-text-muted hover:bg-surface-alt hover:text-text"}`}
          aria-current={isActive ? "page" : undefined}
        >
          <span>{item.label}</span>
          {#if count > 0}
            <span
              class={`inline-flex h-[17px] min-w-[17px] items-center justify-center rounded-full px-[5px] text-[10.5px] leading-none font-bold ${item.id === "memory" ? "bg-accent-soft text-accent-text" : "bg-warn-bg text-warn-text"}`}
            >
              {count > 99 ? "99+" : String(count)}
            </span>
          {/if}
        </a>
      {/each}
    </nav>
  </div>

  <div class="relative flex flex-none flex-nowrap items-center gap-2 max-md:static max-md:min-w-0 max-md:gap-1.5">
    <button
      id="install-btn"
      type="button"
      class={`btn btn-sm btn-primary${appStore.installPrompt ? "" : " hidden"}`}
      aria-label="Install Fleet app"
      onclick={() => appStore.promptInstall()}
    >
      Install
    </button>
    <button
      id="refresh-btn"
      type="button"
      class="btn btn-sm"
      aria-label="Refresh now"
      onclick={() => appStore.refresh()}
    >
      Refresh
    </button>
    <button
      bind:this={toggleEl}
      id="controls-toggle"
      type="button"
      class="btn btn-sm"
      aria-expanded={appStore.controlsOpen ? "true" : "false"}
      aria-controls="topbar-controls"
      aria-label="Session info and preferences"
      title={appStore.caller ? callerText : undefined}
      onclick={(ev) => {
        ev.stopPropagation();
        appStore.controlsOpen = !appStore.controlsOpen;
      }}
    >
      {toggleText}
    </button>

    <div
      bind:this={controlsEl}
      id="topbar-controls"
      class={`${appStore.controlsOpen ? "flex" : "hidden"} absolute top-[calc(100%+8px)] right-0 z-35 w-[260px] flex-col items-stretch gap-2 rounded-[10px] border border-border-strong bg-surface p-3 shadow-overlay max-md:top-full max-md:left-0 max-md:z-30 max-md:w-auto max-md:gap-2.5 max-md:rounded-none max-md:border-0 max-md:border-b max-md:border-border`}
    >
      <div
        id="caller-badge"
        class="max-w-full truncate rounded-[8px] border border-border-subtle bg-surface-alt px-[9px] py-1 font-mono text-xs text-text-muted max-md:text-center"
      >
        {callerText}
      </div>
      <label for="refresh-select" title="Auto-refresh interval">
        <span class="sr-only">Auto refresh</span>
        <select
          id="refresh-select"
          class="w-full rounded-[6px] border border-border-strong bg-surface px-2 py-[5px] text-xs text-text max-md:min-h-10 max-md:text-base"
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
      <button
        id="theme-btn"
        type="button"
        class="btn btn-sm w-full"
        title="Cycle theme (Auto / Light / Dark)"
        aria-label={`${themeLabel}. Click to cycle theme.`}
        onclick={() => appStore.toggleTheme()}
      >
        {themeLabel}
      </button>
      <button
        id="notify-btn"
        type="button"
        class={`btn btn-sm w-full${appStore.isAdmin ? "" : " hidden"}`}
        title="Toggle browser notifications for assistant alerts"
        onclick={() => appStore.toggleAlerts()}
      >
        {alertsLabel}
      </button>
    </div>
  </div>
</header>
