<script lang="ts">
  import SvgIcon from './SvgIcon.svelte';

  interface Props {
    className: string;
    expanded?: boolean;
  }

  let { className, expanded = false }: Props = $props();
</script>

<button
  type="button"
  class={`${className} pointer-coarse:min-h-[40px]`}
  aria-label="Hard reload"
  title="Hard reload"
  onclick={() => window.location.reload()}
>
  <SvgIcon
    paths={['M21 12a9 9 0 1 1-2.64-6.36L21 8', 'M21 3v5h-5']}
    className="size-[17px] shrink-0"
  />
  {#if expanded}
    <span class="truncate text-[12.5px] font-medium">Hard reload</span>
  {/if}
</button>
