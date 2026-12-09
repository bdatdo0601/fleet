<script lang="ts">
  import { tick } from "svelte";
  import { appStore, NAV_ITEMS } from "../lib/stores/app.svelte";
  import SvgIcon from "./SvgIcon.svelte";

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();
  let closeBtnEl = $state<HTMLButtonElement | null>(null);

  const visibleItems = $derived(NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin));

  const callerText = $derived(
    appStore.caller ? `${appStore.caller.name} · ${appStore.caller.ip} · ${appStore.caller.group}` : "connecting…",
  );

  const themeLabel = $derived(
    appStore.themeMode === "dark" ? "Theme: Dark" : appStore.themeMode === "light" ? "Theme: Light" : "Theme: Auto",
  );

  const alertsLabel = $derived(appStore.alertsActive ? "Alerts: On" : "Alerts: Off");

  $effect(() => {
    if (appStore.drawerOpen) {
      void tick().then(() => closeBtnEl?.focus());
    }
  });
</script>

<div
  id="nav-drawer-backdrop"
  class={`nav-drawer-backdrop${appStore.drawerOpen ? "" : " hidden"}`}
  role="dialog"
  aria-modal="true"
  aria-label="Fleet Menu"
  aria-hidden={appStore.drawerOpen ? "false" : "true"}
  tabindex="-1"
  onclick={(ev) => {
    if (ev.target === ev.currentTarget) {
      appStore.drawerOpen = false;
    }
  }}
  onkeydown={(ev) => {
    if (ev.key === "Escape") {
      appStore.drawerOpen = false;
    }
  }}
>
  <div id="nav-drawer" class="nav-drawer">
    <div class="nav-drawer-header">
      <a
        href="#overview"
        class="brand"
        onclick={() => {
          appStore.drawerOpen = false;
        }}
      >
        <img src="/assets/favicon.svg" alt="" class="brand-icon" />
        <span>fleet</span>
      </a>
      <button
        bind:this={closeBtnEl}
        id="drawer-close"
        type="button"
        class="btn btn-sm btn-ghost"
        aria-label="Close menu"
        onclick={() => {
          appStore.drawerOpen = false;
        }}
      >
        Close
      </button>
    </div>

    <nav id="drawer-nav" class="drawer-nav" aria-label="Fleet sections">
      {#each visibleItems as item (item.id)}
        {@const isActive = appStore.route === item.id}
        {@const badgeCount = badgeFor(item.id)}
        <a
          href={item.href}
          class={`drawer-nav-link${isActive ? " active" : ""}`}
          aria-current={isActive ? "page" : undefined}
          onclick={() => {
            appStore.drawerOpen = false;
          }}
        >
          <span class="drawer-nav-left">
            <SvgIcon paths={item.icon} className="bottom-nav-icon" />
            <span>{item.label}</span>
          </span>
          {#if badgeCount > 0}
            <span class={`badge ${item.id === "memory" ? "badge-info" : "badge-warn"}`}>{badgeCount}</span>
          {/if}
        </a>
      {/each}
    </nav>

    <div class="drawer-controls">
      <div id="drawer-caller" class="caller-badge">{callerText}</div>
      <div class="actions-row">
        <button
          id="drawer-refresh"
          type="button"
          class="btn btn-sm grow"
          onclick={() => {
            appStore.drawerOpen = false;
            void appStore.refresh();
          }}
        >
          Refresh
        </button>
        <button
          id="drawer-theme"
          type="button"
          class="btn btn-sm grow"
          aria-label={`${themeLabel}. Click to cycle theme.`}
          onclick={() => appStore.toggleTheme()}
        >
          {themeLabel}
        </button>
        <button
          id="drawer-notify"
          type="button"
          class={`btn btn-sm grow${appStore.isAdmin ? "" : " hidden"}`}
          onclick={() => {
            appStore.drawerOpen = false;
            void appStore.toggleAlerts();
          }}
        >
          {alertsLabel}
        </button>
      </div>
      <label class="field">
        <span class="field-label">Auto-refresh</span>
        <select
          id="drawer-refresh-select"
          aria-label="Drawer auto refresh"
          value={String(appStore.refreshMs)}
          onchange={(ev) => appStore.setAutoRefresh(Number.parseInt(ev.currentTarget.value, 10) || 0)}
        >
          <option value="0">Auto: Off</option>
          <option value="5000">Auto: 5s</option>
          <option value="15000">Auto: 15s</option>
          <option value="30000">Auto: 30s</option>
        </select>
      </label>
    </div>
  </div>
</div>
