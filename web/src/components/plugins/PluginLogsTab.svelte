<script lang="ts">
  import LogTailViewer from '../ui/LogTailViewer.svelte';

  interface Props {
    pluginName: string;
  }

  let { pluginName }: Props = $props();
</script>

<LogTailViewer
  sourceName={`plugin:${pluginName}`}
  loadingText="Loading plugin logs…"
  filterAriaLabel="Filter plugin logs"
  copyFiltered={true}
/>
