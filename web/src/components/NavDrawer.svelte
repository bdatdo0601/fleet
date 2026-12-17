<script lang="ts">
  import { tick } from "svelte";
  import { appStore, NAV_ITEMS } from "../lib/stores/app.svelte";
  import { focusElementAfterTick, trapFocusInContainer } from "../lib/stores/appTypes";
  import SvgIcon from "./SvgIcon.svelte";

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();
  let drawerEl = $state<HTMLDivElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);
  let wasOpen = false;
  let returnFocusEl: HTMLElement | null = null;

  const visibleItems = $derived(NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin));

  const callerText = $derived(
    appStore.caller ? `${appStore.caller.name} · ${appStore.caller.ip} · ${appStore.caller.group}` : "connecting…",
  );

  const themeLabel = $derived(
    appStore.themeMode === "dark" ? "Theme: Dark" : appStore.themeMode === "light" ? "Theme: Light" : "Theme: Auto",
  );

  const alertsLabel = $derived(appStore.alertsActive ? "Alerts: On" : "Alerts: Off");

  $effect(() => {
    const isOpen = appStore.drawerOpen;

    if (isOpen && !wasOpen) {
      wasOpen = true;
      returnFocusEl =
        typeof document !== "undefined" && document.activeElement instanceof HTMLElement
          ? document.activeElement
          : null;
      void tick().then(() => {
        if (appStore.drawerOpen) {
          closeBtnEl?.focus();
        }
      });
    } else if (!isOpen && wasOpen) {
      wasOpen = false;
      const target = returnFocusEl;
      returnFocusEl = null;

      if (
        !appStore.modalOpen &&
        typeof document !== "undefined" &&
        (document.activeElement === document.body ||
          (drawerEl &&
            document.activeElement instanceof Node &&
            drawerEl.contains(document.activeElement)))
      ) {
        focusElementAfterTick(target);
      }
    }
  });
</script>

<div
  id="nav-drawer-backdrop"
  class={`${appStore.drawerOpen ? "flex" : "hidden"} fixed inset-0 z-60 justify-start bg-[rgba(8,14,19,0.60)]`}
  role="dialog"
  aria-modal="true"
  aria-label="Fleet Menu"
  aria-hidden={appStore.drawerOpen ? "false" : "true"}
  inert={!appStore.drawerOpen}
  tabindex="-1"
  onclick={(ev) => {
    if (ev.target === ev.currentTarget) {
      appStore.drawerOpen = false;
    }
  }}
  onkeydown={(ev) => {
    if (!appStore.drawerOpen) {
      return;
    }

    if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      appStore.drawerOpen = false;

      return;
    }

    if (ev.key === "Tab" && trapFocusInContainer(drawerEl, ev)) {
      ev.stopPropagation();
    }
  }}
>
  <div
    bind:this={drawerEl}
    id="nav-drawer"
    tabindex="-1"
    class="flex h-full w-[min(300px,84vw)] flex-col gap-3 overflow-y-auto border-r border-border bg-surface px-3 pt-[max(12px,env(safe-area-inset-top))] pb-[max(14px,env(safe-area-inset-bottom))] shadow-overlay"
  >
    <div class="flex items-center justify-between border-b border-border pb-2">
      <a
        href="#overview"
        class="inline-flex flex-none items-center gap-2 text-base font-bold tracking-[-0.02em] text-text hover:no-underline"
        onclick={() => {
          appStore.drawerOpen = false;
        }}
      >
        <img src="/assets/favicon.svg" alt="" class="size-[22px] rounded-[5px]" />
        <span class="fn-brand">fleet</span>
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

    <nav id="drawer-nav" class="flex flex-auto flex-col gap-1" aria-label="Fleet sections">
      {#each visibleItems as item (item.id)}
        {@const isActive = appStore.route === item.id}
        {@const badgeCount = badgeFor(item.id)}
        <a
          href={item.href}
          class={`flex items-center justify-between gap-2 rounded-[8px] px-2.5 py-[9px] hover:no-underline ${isActive ? "bg-accent-soft font-semibold text-accent-text" : "font-medium text-text-muted hover:bg-surface-alt hover:text-text"}`}
          aria-current={isActive ? "page" : undefined}
          onclick={() => {
            appStore.drawerOpen = false;
          }}
        >
          <span class="inline-flex items-center gap-2.5">
            <SvgIcon paths={item.icon} className="size-5" />
            <span>{item.label}</span>
          </span>
          {#if badgeCount > 0}
            <span class={`badge ${item.id === "agent" ? "badge-info" : "badge-warn"}`}>{badgeCount}</span>
          {/if}
        </a>
      {/each}
    </nav>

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
              appStore.drawerOpen = false;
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
          {appStore.refreshingApp ? "Refreshing…" : "Refresh Fleet"}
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
          class={`btn btn-sm flex-[1_1_200px]${appStore.isAdmin ? "" : " hidden"}`}
          onclick={() => {
            appStore.drawerOpen = false;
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
