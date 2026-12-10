<script lang="ts">
  import { appStore, NAV_ITEMS } from '../lib/stores/app.svelte';
  import SvgIcon from './SvgIcon.svelte';

  interface Props {
    badgeFor: (id: string) => number;
  }

  let { badgeFor }: Props = $props();

  const visibleItems = $derived(
    NAV_ITEMS.filter((item) => !item.adminOnly || appStore.isAdmin)
  );

  const activeItem = $derived(
    NAV_ITEMS.find((item) => item.id === appStore.route) ?? null
  );

  const otherBadgeCount = $derived(
    visibleItems.reduce(
      (sum, item) => (item.id === appStore.route ? sum : sum + badgeFor(item.id)),
      0
    )
  );
</script>

<header
  class="hidden max-md:sticky max-md:top-0 max-md:z-25 max-md:flex max-md:flex-none max-md:flex-nowrap max-md:items-center max-md:justify-between max-md:gap-2 max-md:border-b max-md:border-border-subtle max-md:bg-surface-glass max-md:pt-[max(6px,env(safe-area-inset-top))] max-md:pr-[max(10px,env(safe-area-inset-right))] max-md:pb-[6px] max-md:pl-[max(10px,env(safe-area-inset-left))] max-md:backdrop-blur-[10px]"
>
  <div class="flex min-w-0 flex-1 items-center gap-2">
    <button
      type="button"
      class="btn btn-sm btn-ghost relative inline-flex h-[34px] min-h-[34px] w-[34px] min-w-[34px] shrink-0 items-center justify-center rounded-[7px] p-0"
      aria-label="Open Fleet menu"
      title="Open Fleet menu"
      onclick={() => {
        appStore.drawerOpen = true;
      }}
    >
      <SvgIcon
        paths={['M4 6h16', 'M4 12h16', 'M4 18h16']}
        className="w-[15px] h-[15px] flex-none"
      />
      {#if otherBadgeCount > 0}
        <span
          class="absolute top-1.5 right-1.5 size-2 rounded-full bg-warn"
          aria-hidden="true"
        ></span>
      {/if}
    </button>

    <a
      href="#overview"
      class="inline-flex min-w-0 items-center gap-2 text-[15px] font-bold tracking-[-0.02em] text-text hover:no-underline"
    >
      <img src="/assets/favicon.svg" alt="" class="size-[20px] shrink-0 rounded-[5px]" />
      <span class="fn-brand shrink-0">fleet</span>
      {#if activeItem}
        <span class="font-normal text-text-soft">/</span>
        <span class="truncate text-[13.5px] font-semibold text-text-muted">
          {activeItem.label}
        </span>
      {/if}
    </a>
  </div>

  {#if appStore.installPrompt}
    <button
      type="button"
      class="btn btn-sm btn-primary shrink-0"
      aria-label="Install Fleet app"
      onclick={() => appStore.promptInstall()}
    >
      Install
    </button>
  {/if}
</header>
