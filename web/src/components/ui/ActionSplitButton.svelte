<script lang="ts">
  import type { Snippet } from "svelte";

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
    menuLabel?: string;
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
    items = [],
    onPrimary,
    icon,
    className = "",
  }: Props = $props();

  let open = $state(false);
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

  $effect(() => {
    if (disabled && open) {
      open = false;
    }
  });

  $effect(() => {
    if (!open || typeof document === "undefined") {
      return;
    }

    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target;

      if (rootEl && target instanceof Node && !rootEl.contains(target)) {
        open = false;
      }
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

    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  });

  function toggleMenu() {
    if (disabled) {
      return;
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
    class={`${baseBtnCls}${className ? ` ${className}` : ""}`}
    title={title || undefined}
    aria-pressed={ariaPressed}
    {disabled}
    onclick={() => void onPrimary()}
  >
    {#if icon}
      {@render icon()}
    {/if}
    <span>{label}</span>
  </button>
{:else}
  <div
    bind:this={rootEl}
    class={`relative inline-flex items-stretch max-w-full${className ? ` ${className}` : ""}`}
  >
    <button
      type="button"
      class={`${baseBtnCls} rounded-r-none`}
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
      <span>{label}</span>
    </button>
    <button
      bind:this={caretEl}
      type="button"
      class={`${baseBtnCls} rounded-l-none -ml-px px-1.5 min-w-[26px]`}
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
      <div
        bind:this={menuEl}
        role="menu"
        aria-label={resolvedMenuLabel}
        tabindex="-1"
        onkeydown={handleMenuKeydown}
        class={`absolute top-full z-30 mt-1 min-w-[210px] max-w-[300px] rounded-[10px] border border-border bg-surface shadow-lg p-1 flex flex-col gap-0.5 ${
          align === "right" ? "right-0" : "left-0"
        }`}
      >
        {#each items as item (item.id)}
          <button
            type="button"
            role="menuitem"
            title={item.title || undefined}
            disabled={disabled || item.disabled}
            class={`w-full text-left px-2.5 py-1.5 rounded-[7px] border-0 bg-transparent cursor-pointer flex flex-col gap-0.5 transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${itemToneCls(item.variant)}`}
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
