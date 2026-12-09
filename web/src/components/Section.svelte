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
  class={className ? `ui-section ${className}` : "ui-section"}
  aria-labelledby={headingId}
  aria-label={!headingId ? ariaLabel : undefined}
>
  {#if title}
    <header class="section-head">
      <div class="section-head-text">
        <h2 id={headingId} class="section-title">{title}</h2>
        {#if subtitle}
          <p class="section-subtitle">{subtitle}</p>
        {/if}
      </div>
      {#if actions}
        {@render actions()}
      {/if}
    </header>
  {/if}
  {@render children()}
</section>
