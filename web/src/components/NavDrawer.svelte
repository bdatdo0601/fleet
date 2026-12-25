<script lang="ts">
  import { tick } from "svelte";
  import { isAssistantAvailable } from "../lib/layers";
  import { appStore } from "../lib/stores/app.svelte";
  import { focusElementAfterTick, trapFocusInContainer } from "../lib/stores/appTypes";
  import HardReloadButton from "./HardReloadButton.svelte";
  import NavControls, { getVisibleNavItems } from "./NavControls.svelte";
  import SvgIcon from "./SvgIcon.svelte";

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();
  let drawerEl = $state<HTMLDivElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);
  let wasOpen = false;
  let returnFocusEl: HTMLElement | null = null;

  const assistantReady = $derived(!appStore.overview || isAssistantAvailable(appStore.overview));
  const visibleItems = $derived(getVisibleNavItems(appStore.isAdmin, assistantReady));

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
      <HardReloadButton className="btn btn-ghost size-[40px] shrink-0 p-0" />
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

    <NavControls
      variant="drawer"
      onCloseDrawer={() => {
        appStore.drawerOpen = false;
      }}
    />
  </div>
</div>
