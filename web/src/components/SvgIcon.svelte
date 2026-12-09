<script lang="ts">
  interface Props {
    paths: string | string[];
    className?: string;
  }

  let { paths, className = "nav-icon" }: Props = $props();
  const pathList = $derived(Array.isArray(paths) ? paths : [paths]);
</script>

<svg
  viewBox="0 0 24 24"
  fill="none"
  stroke="currentColor"
  stroke-width="1.9"
  stroke-linecap="round"
  stroke-linejoin="round"
  aria-hidden="true"
  class={className}
>
  {#each pathList as d}
    <path {d} />
  {/each}
</svg>
