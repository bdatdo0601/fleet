<script lang="ts">
  import CopyButton from "../CopyButton.svelte";

  interface Props {
    config: string;
  }

  let { config }: Props = $props();
</script>

<div class="form-grid">
  <div class="actions-row flex-between">
    <span class="muted small">Rendered Nebula configuration YAML</span>
    <CopyButton text={config} label="Copy YAML" />
  </div>
  <pre class="code-block">{config}</pre>
</div>
