<script lang="ts">
  import { CODE_PRE_CLS } from '../../lib/uiClasses';
  import CopyButton from '../CopyButton.svelte';

  interface Props {
    config: string;
  }

  let { config }: Props = $props();
</script>

<div class="grid gap-3 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-1.5">
    <span class="text-text-soft text-[12px]">Rendered Nebula configuration YAML</span>
    <CopyButton text={config} label="Copy YAML" />
  </div>
  <pre class={CODE_PRE_CLS}>{config}</pre>
</div>
