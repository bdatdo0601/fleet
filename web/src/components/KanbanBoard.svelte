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
    card: Snippet<[T, KanbanColumn<T>]>;
  }

  let { columns, className = "", card }: Props = $props();

  const boardClass = $derived(
    [
      "kanban-board",
      columns.length >= 5 ? "kanban-board-5" : columns.length === 4 ? "kanban-board-4" : "",
      className,
    ]
      .filter(Boolean)
      .join(" "),
  );
</script>

<div class={boardClass}>
  {#each columns as col (col.id || col.title)}
    {@const variant = col.variant || "neutral"}
    {@const count = col.count != null ? col.count : col.items.length}
    <section class={`kanban-col${col.highlight ? " kanban-col-highlight" : ""}`} data-column={col.id || undefined}>
      <header class="kanban-col-head">
        <div class="kanban-col-title-wrap">
          <span class={`status-dot dot-${variant}`} aria-hidden="true"></span>
          <h3 class="kanban-col-title">{col.title}</h3>
          <Badge text={String(count)} {variant} />
        </div>
        {#if col.headerActions}
          {@render col.headerActions()}
        {/if}
      </header>
      <div class="kanban-col-body">
        {#if col.items.length === 0}
          <div class="kanban-empty">{col.emptyText || "None"}</div>
        {:else}
          {#each col.items as item}
            {@render card(item, col)}
          {/each}
        {/if}
      </div>
    </section>
  {/each}
</div>
