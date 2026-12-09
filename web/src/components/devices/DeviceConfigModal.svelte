<script lang="ts">
  import CopyButton from "../CopyButton.svelte";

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
  <pre class="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0">{config}</pre>
</div>
