<script module lang="ts">
  import type { Snippet } from "svelte";
  import type { BadgeVariant } from "../lib/types";

  export interface KanbanColumn<T> {
    id?: string;
    title: string;
    variant?: BadgeVariant;
    count?: number;
    emptyText?: string;
    highlight?: boolean;
    items: T[];
    headerActions?: Snippet;
  }
</script>

<script lang="ts" generics="T">
  import Badge from "./Badge.svelte";

  interface Props {
    columns: KanbanColumn<T>[];
    className?: string;
    getItemKey?: (item: T) => string | number;
    card: Snippet<[T, KanbanColumn<T>]>;
  }

  let { columns, className = "", getItemKey, card }: Props = $props();

  const boardClass = $derived(
    [
      "grid items-start gap-3 max-lg:grid-cols-2 max-md:grid-cols-1",
      columns.length >= 5 ? "grid-cols-5" : columns.length === 4 ? "grid-cols-4" : "grid-cols-3",
      className,
    ]
      .filter(Boolean)
      .join(" "),
  );

  function dotClass(variant: BadgeVariant) {
    if (variant === "ok") {
      return "bg-ok-text";
    }

    if (variant === "info") {
      return "bg-accent";
    }

    if (variant === "warn") {
      return "bg-warn-text";
    }

    if (variant === "danger") {
      return "bg-danger";
    }

    return "bg-text-soft";
  }
</script>

<div class={boardClass}>
  {#each columns as col (col.id || col.title)}
    {@const variant = col.variant || "neutral"}
    {@const count = col.count != null ? col.count : col.items.length}
    <section
      class={`flex max-h-[70vh] min-w-0 flex-col rounded-[12px] border bg-surface-alt max-md:max-h-none ${col.highlight ? "border-warn-text shadow-[0_0_0_1px_var(--warn-bg)]" : "border-border-subtle"}`}
      data-column={col.id || undefined}
    >
      <header class="flex flex-none flex-wrap items-center justify-between gap-x-2 gap-y-1.5 border-b border-border px-3 py-2.5">
        <div class="flex min-w-0 items-center gap-[7px]">
          <span class={`size-2 flex-none rounded-full ${dotClass(variant)}`} aria-hidden="true"></span>
          <h3 class="m-0 text-[13px] font-bold text-text">{col.title}</h3>
          <Badge text={String(count)} {variant} />
        </div>
        {#if col.headerActions}
          {@render col.headerActions()}
        {/if}
      </header>
      <div class="flex min-h-[64px] min-w-0 flex-col gap-2 overflow-y-auto p-2.5">
        {#if col.items.length === 0}
          <div class="px-2 py-3.5 text-center text-xs text-text-soft">{col.emptyText || "None"}</div>
        {:else}
          {#each col.items as item (getItemKey ? getItemKey(item) : item)}
            {@render card(item, col)}
          {/each}
        {/if}
      </div>
    </section>
  {/each}
</div>
