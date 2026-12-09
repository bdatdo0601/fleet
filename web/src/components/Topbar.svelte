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

<header class="topbar">
  <div class="topbar-left">
    <a href="#overview" class="brand">
      <img src="/assets/favicon.svg" alt="" class="brand-icon" />
      <span>fleet</span>
    </a>
    <nav id="main-nav" class="main-nav" aria-label="Primary">
      {#each visibleItems as item (item.id)}
        {@const isActive = appStore.route === item.id}
        {@const count = badgeFor(item.id)}
        <a
          href={item.href}
          class={`nav-link${isActive ? " active" : ""}`}
          aria-current={isActive ? "page" : undefined}
        >
          <span>{item.label}</span>
          {#if count > 0}
            <span class={`nav-badge ${item.id === "memory" ? "badge-info" : "badge-warn"}`}>
              {count > 99 ? "99+" : String(count)}
            </span>
          {/if}
        </a>
      {/each}
    </nav>
  </div>

  <div class="topbar-right">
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

    <div bind:this={controlsEl} id="topbar-controls" class={`topbar-controls${appStore.controlsOpen ? " open" : ""}`}>
      <div id="caller-badge" class="caller-badge">{callerText}</div>
      <label class="refresh-control" for="refresh-select" title="Auto-refresh interval">
        <span class="sr-only">Auto refresh</span>
        <select
          id="refresh-select"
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
        class="btn btn-sm"
        title="Cycle theme (Auto / Light / Dark)"
        aria-label={`${themeLabel}. Click to cycle theme.`}
        onclick={() => appStore.toggleTheme()}
      >
        {themeLabel}
      </button>
      <button
        id="notify-btn"
        type="button"
        class={`btn btn-sm${appStore.isAdmin ? "" : " hidden"}`}
        title="Toggle browser notifications for assistant alerts"
        onclick={() => appStore.toggleAlerts()}
      >
        {alertsLabel}
      </button>
    </div>
  </div>
</header>
