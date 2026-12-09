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

<nav id="mobile-nav" class="bottom-nav" aria-label="Mobile navigation">
  {#each barItems as item (item.id)}
    {@const isActive = appStore.route === item.id}
    {@const count = badgeFor(item.id)}
    <a
      href={item.href}
      class={`bottom-nav-link${isActive ? " active" : ""}`}
      aria-current={isActive ? "page" : undefined}
    >
      <span class="bottom-nav-icon-wrap">
        <SvgIcon paths={item.icon} className="bottom-nav-icon" />
        {#if count > 0}
          <span class={`bottom-nav-dot ${item.id === "memory" ? "dot-info" : "dot-warn"}`}>
            {count > 9 ? "9+" : String(count)}
          </span>
        {/if}
      </span>
      <span class="bottom-nav-label">{item.label}</span>
    </a>
  {/each}

  {#if overflowItems.length > 0}
    <button
      type="button"
      class={`bottom-nav-link bottom-nav-btn${overflowActive ? " active" : ""}`}
      aria-label="More sections"
      onclick={() => {
        appStore.drawerOpen = true;
      }}
    >
      <span class="bottom-nav-icon-wrap">
        <SvgIcon paths={["M4 6h16", "M4 12h16", "M4 18h16"]} className="bottom-nav-icon" />
        {#if overflowAttention}
          <span class="bottom-nav-dot dot-warn">!</span>
        {/if}
      </span>
      <span class="bottom-nav-label">More</span>
    </button>
  {/if}
</nav>
