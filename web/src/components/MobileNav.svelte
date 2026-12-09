<script lang="ts">
  import { appStore, NAV_ITEMS } from "../lib/stores/app.svelte";
  import SvgIcon from "./SvgIcon.svelte";

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();

  const primaryMobileIDs = new Set(["chat", "inbox", "agents", "overview"]);
  const visibleItems = $derived(NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin));
  const useOverflow = $derived(visibleItems.length > 5);
  const barItems = $derived(useOverflow ? visibleItems.filter((item) => primaryMobileIDs.has(item.id)) : visibleItems);
  const overflowItems = $derived(useOverflow ? visibleItems.filter((item) => !primaryMobileIDs.has(item.id)) : []);
  const overflowActive = $derived(overflowItems.some((item) => item.id === appStore.route));

  const overflowAttention = $derived(
    Boolean(
      appStore.overview &&
        (((appStore.overview.devices?.expiring_soon || 0) > 0 || (appStore.overview.devices?.outdated || 0) > 0) ||
          (appStore.overview.slacker?.failed_jobs || 0) > 0),
    ),
  );
</script>

<nav
  id="mobile-nav"
  class="hidden max-md:fixed max-md:inset-x-0 max-md:bottom-0 max-md:z-30 max-md:flex max-md:items-stretch max-md:justify-around max-md:gap-0.5 max-md:overflow-x-auto max-md:border-t max-md:border-border-subtle max-md:bg-surface-glass max-md:pt-1 max-md:pr-[max(4px,env(safe-area-inset-right))] max-md:pb-[calc(4px+env(safe-area-inset-bottom))] max-md:pl-[max(4px,env(safe-area-inset-left))] max-md:backdrop-blur-[10px] max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden view-chat:hidden"
  aria-label="Mobile navigation"
>
  {#each barItems as item (item.id)}
    {@const isActive = appStore.route === item.id}
    {@const count = badgeFor(item.id)}
    <a
      href={item.href}
      class={`flex min-w-[52px] flex-1 flex-col items-center justify-center gap-0.5 rounded-[8px] px-0.5 py-1.5 text-[10.5px] no-underline hover:no-underline ${isActive ? "bg-accent-soft font-semibold text-accent-text" : "font-medium text-text-soft hover:text-text"}`}
      aria-current={isActive ? "page" : undefined}
    >
      <span class="relative inline-flex items-center justify-center">
        <SvgIcon paths={item.icon} className="size-5" />
        {#if count > 0}
          <span
            class={`absolute -top-1 -right-2 inline-flex h-[15px] min-w-[15px] items-center justify-center rounded-full px-1 text-[9px] leading-none font-bold ${item.id === "memory" ? "bg-accent text-accent-fg" : "bg-warn-bg text-warn-text"}`}
          >
            {count > 9 ? "9+" : String(count)}
          </span>
        {/if}
      </span>
      <span class="max-w-full truncate">{item.label}</span>
    </a>
  {/each}

  {#if overflowItems.length > 0}
    <button
      type="button"
      class={`flex min-w-[52px] flex-1 cursor-pointer flex-col items-center justify-center gap-0.5 rounded-[8px] border-0 px-0.5 py-1.5 [font-family:inherit] text-[10.5px] ${overflowActive ? "bg-accent-soft font-semibold text-accent-text" : "bg-transparent font-medium text-text-soft hover:text-text"}`}
      aria-label="More sections"
      onclick={() => {
        appStore.drawerOpen = true;
      }}
    >
      <span class="relative inline-flex items-center justify-center">
        <SvgIcon paths={["M4 6h16", "M4 12h16", "M4 18h16"]} className="size-5" />
        {#if overflowAttention}
          <span
            class="absolute -top-1 -right-2 inline-flex h-[15px] min-w-[15px] items-center justify-center rounded-full bg-warn-bg px-1 text-[9px] leading-none font-bold text-warn-text"
          >
            !
          </span>
        {/if}
      </span>
      <span class="max-w-full truncate">More</span>
    </button>
  {/if}
</nav>
