<script lang="ts">
  interface Props {
    content: string;
  }

  let { content }: Props = $props();
</script>

<pre class="font-mono text-[12px] leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0"><code class="wrap-anywhere break-words">{content}</code></pre>
