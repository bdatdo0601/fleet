<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    title?: string;
    subtitle?: string;
    className?: string;
    ariaLabel?: string;
    actions?: Snippet;
    children: Snippet;
  }

  let { title = "", subtitle = "", className = "", ariaLabel = undefined, actions, children }: Props = $props();
  const uid = $props.id();
  const headingId = $derived(title ? `fleet-sec-${uid}` : undefined);
</script>

<section
  class={`mb-5 min-w-0 last:mb-0${className ? ` ${className}` : ""}`}
  aria-labelledby={headingId}
  aria-label={!headingId ? ariaLabel : undefined}
>
  {#if title}
    <header class="mb-2.5 flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
      <div class="min-w-0">
        <h2 id={headingId} class="m-0 text-[15px] font-bold tracking-[-0.01em] text-text">{title}</h2>
        {#if subtitle}
          <p class="mt-0.5 mb-0 text-xs text-text-soft">{subtitle}</p>
        {/if}
      </div>
      {#if actions}
        {@render actions()}
      {/if}
    </header>
  {/if}
  {@render children()}
</section>
