<script lang="ts">
  interface Props {
    content: string;
  }

  let { content }: Props = $props();
</script>

<pre class="code-block"><code>{content}</code></pre>
