<script lang="ts">
  import { type Snippet, tick } from "svelte";
  import { computeFloatingMenuPosition, isMobileMenuViewport } from "../../lib/floatingMenu";

  export interface ActionSplitItem {
    id: string;
    label: string;
    description?: string;
    title?: string;
    variant?: "default" | "primary" | "danger";
    disabled?: boolean;
    onSelect: () => void | Promise<void>;
  }

  interface Props {
    label: string;
    title?: string;
    variant?: "default" | "primary" | "danger";
    size?: "sm" | "xs";
    active?: boolean;
    disabled?: boolean;
    align?: "left" | "right";
    mobileSheet?: boolean;
    menuLabel?: string;
    menuHeader?: string;
    items?: ActionSplitItem[];
    onPrimary: () => void | Promise<void>;
    icon?: Snippet;
    className?: string;
  }

  let {
    label,
    title = "",
    variant = "default",
    size = "sm",
    active = undefined,
    disabled = false,
    align = "left",
    menuLabel = "",
    mobileSheet = undefined,
    menuHeader = "",
    items = [],
    onPrimary,
    icon,
    className = "",
  }: Props = $props();

  let open = $state(false);
  let isMobileSheet = $state(false);
  let menuPos = $state<{ top: number; left: number; maxHeight: number } | null>(null);
  let rootEl = $state<HTMLDivElement | null>(null);
  let caretEl = $state<HTMLButtonElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);

  const sizeCls = $derived(size === "xs" ? "px-2 py-[3px] text-[11px]" : "btn-sm");

  const variantCls = $derived.by(() => {
    if (variant === "primary") {
      return "btn-primary";
    }

    if (variant === "danger") {
      return "btn-danger";
    }

    return "";
  });

  const activeCls = $derived(
    active === true
      ? "border-accent/60 bg-accent-soft text-accent-text"
      : ""
  );

  const baseBtnCls = $derived(
    `btn ${sizeCls} ${variantCls} ${activeCls}`.trim()
  );

  const ariaPressed = $derived(active === undefined ? undefined : active);

  const resolvedMenuLabel = $derived(menuLabel || `More ${label} actions`);

  function resolveMobileSheet() {
    return mobileSheet ?? isMobileMenuViewport();
  }

  function updateMenuLayout() {
    if (!('window' in globalThis)) {
      return;
    }

    const mobile = resolveMobileSheet();

    isMobileSheet = mobile;

    if (mobile || !rootEl || !menuEl) {
      menuPos = null;

      return;
    }

    const anchorRect = rootEl.getBoundingClientRect();
    const menuRect = menuEl.getBoundingClientRect();

    const pos = computeFloatingMenuPosition(
      anchorRect,
      {
        width: menuRect.width || 240,
        height: menuRect.height || 200,
      },
      {
        width: window.innerWidth,
        height: window.innerHeight,
      },
      align,
    );

    menuPos = { top: pos.top, left: pos.left, maxHeight: pos.maxHeight };
  }

  $effect(() => {
    if (disabled && open) {
      open = false;
    }
  });

  $effect(() => {
    if (!(open && 'document' in globalThis)) {
      menuPos = null;

      return;
    }

    isMobileSheet = resolveMobileSheet();

    let rafId = 0;

    const syncLayout = () => {
      updateMenuLayout();
    };

    void tick().then(() => {
      syncLayout();

      if ('requestAnimationFrame' in globalThis) {
        rafId = requestAnimationFrame(syncLayout);
      }
    });

    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target;

      if (!(target instanceof Node)) {
        return;
      }

      if (rootEl?.contains(target) || menuEl?.contains(target)) {
        return;
      }

      open = false;
    };

    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        ev.preventDefault();
        open = false;
        caretEl?.focus();
      }
    };

    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    window.addEventListener("resize", syncLayout);
    window.addEventListener("scroll", syncLayout, true);

    return () => {
      if (rafId && 'cancelAnimationFrame' in globalThis) {
        cancelAnimationFrame(rafId);
      }

      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("resize", syncLayout);
      window.removeEventListener("scroll", syncLayout, true);
    };
  });

  function toggleMenu() {
    if (disabled) {
      return;
    }

    if (!open) {
      isMobileSheet = resolveMobileSheet();
    }

    open = !open;
  }

  function handleMenuKeydown(ev: KeyboardEvent) {
    if (!menuEl) {
      return;
    }

    const menuButtons = Array.from(
      menuEl.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)')
    );

    if (menuButtons.length === 0) {
      return;
    }

    const activeEl = document.activeElement;
    const idx = activeEl instanceof HTMLButtonElement ? menuButtons.indexOf(activeEl) : -1;

    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      const next = idx >= 0 ? (idx + 1) % menuButtons.length : 0;
      menuButtons[next]?.focus();
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      const prev = idx >= 0 ? (idx - 1 + menuButtons.length) % menuButtons.length : menuButtons.length - 1;
      menuButtons[prev]?.focus();
    }
  }

  function handleSelectItem(item: ActionSplitItem) {
    if (disabled || item.disabled) {
      return;
    }

    open = false;
    void item.onSelect();
  }

  function itemToneCls(itemVariant?: "default" | "primary" | "danger") {
    if (itemVariant === "danger") {
      return "text-danger-text hover:bg-danger-bg/60";
    }

    if (itemVariant === "primary") {
      return "text-accent-text hover:bg-accent-soft";
    }

    return "text-text hover:bg-surface-alt";
  }
</script>

{#if items.length === 0}
  <button
    type="button"
    class={`${baseBtnCls} max-sm:min-h-[38px] min-w-0${className ? ` ${className}` : ""}`}
    title={title || undefined}
    aria-pressed={ariaPressed}
    {disabled}
    onclick={() => void onPrimary()}
  >
    {#if icon}
      {@render icon()}
    {/if}
    <span class="truncate">{label}</span>
  </button>
{:else}
  <div
    bind:this={rootEl}
    class={`relative inline-flex items-stretch max-w-full min-w-0${className ? ` ${className}` : ""}`}
  >
    <button
      type="button"
      class={`${baseBtnCls} rounded-r-none min-w-0 max-sm:min-h-[38px]`}
      title={title || undefined}
      aria-pressed={ariaPressed}
      {disabled}
      onclick={() => {
        open = false;
        void onPrimary();
      }}
    >
      {#if icon}
        {@render icon()}
      {/if}
      <span class="truncate">{label}</span>
    </button>
    <button
      bind:this={caretEl}
      type="button"
      class={`${baseBtnCls} rounded-l-none -ml-px px-1.5 min-w-[28px] max-sm:min-w-[38px] max-sm:min-h-[38px] max-sm:px-2.5 shrink-0`}
      aria-haspopup="menu"
      aria-expanded={open}
      aria-label={resolvedMenuLabel}
      title={resolvedMenuLabel}
      {disabled}
      onclick={toggleMenu}
    >
      <svg
        width="12"
        height="12"
        viewBox="0 0 12 12"
        fill="none"
        stroke="currentColor"
        stroke-width="1.6"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
      >
        <path d="M3 4.5 6 7.5 9 4.5" />
      </svg>
    </button>

    {#if open}
      {#if isMobileSheet}
        <button
          type="button"
          aria-label="Close menu"
          class="fixed inset-0 z-[70] bg-black/45 border-0 p-0 cursor-default"
          onclick={() => {
            open = false;
            caretEl?.focus();
          }}
        ></button>
      {/if}
      <div
        bind:this={menuEl}
        role="menu"
        aria-label={resolvedMenuLabel}
        tabindex="-1"
        onkeydown={handleMenuKeydown}
        style:top={!isMobileSheet && menuPos ? `${menuPos.top}px` : undefined}
        style:left={!isMobileSheet && menuPos ? `${menuPos.left}px` : undefined}
        style:max-height={!isMobileSheet && menuPos ? `${menuPos.maxHeight}px` : undefined}
        class={isMobileSheet
          ? "fixed inset-x-0 bottom-0 z-[75] max-h-[75dvh] overflow-y-auto rounded-t-[16px] border-t border-border bg-surface shadow-2xl p-3 pb-[max(14px,env(safe-area-inset-bottom))] flex flex-col gap-1"
          : "fixed z-[75] overflow-y-auto min-w-[220px] max-w-[min(320px,calc(100vw-16px))] rounded-[10px] border border-border bg-surface shadow-lg p-1 flex flex-col gap-0.5"}
      >
        {#if isMobileSheet}
          <div class="flex items-center justify-between gap-2 px-1 pb-2 mb-1 border-b border-border-subtle">
            <span class="text-xs font-semibold text-text break-words min-w-0">
              {menuHeader || resolvedMenuLabel}
            </span>
            <button
              type="button"
              class="btn btn-sm min-h-[36px] px-2.5 shrink-0"
              onclick={() => {
                open = false;
                caretEl?.focus();
              }}
            >
              Close
            </button>
          </div>
        {:else if menuHeader}
          <div class="px-2.5 py-1 text-[11px] font-medium text-text-soft border-b border-border-subtle mb-0.5 break-all">
            {menuHeader}
          </div>
        {/if}
        {#each items as item (item.id)}
          <button
            type="button"
            role="menuitem"
            title={item.title || undefined}
            disabled={disabled || item.disabled}
            class={`w-full text-left ${isMobileSheet ? "min-h-[44px] py-2.5 px-3" : "px-2.5 py-1.5"} rounded-[7px] border-0 bg-transparent cursor-pointer flex flex-col gap-0.5 transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${itemToneCls(item.variant)}`}
            onclick={() => handleSelectItem(item)}
          >
            <span class="text-xs font-medium leading-[1.3]">{item.label}</span>
            {#if item.description}
              <span class="text-[11px] text-text-soft leading-[1.3]">{item.description}</span>
            {/if}
          </button>
        {/each}
      </div>
    {/if}
  </div>
{/if}
