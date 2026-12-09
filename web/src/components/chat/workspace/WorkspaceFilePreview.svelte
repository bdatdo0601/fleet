<script lang="ts">
  import { isString } from "../../../lib/decode";

  interface Props {
    isImage: boolean;
    url: string;
    filename: string;
    previewErr?: string;
    previewVal?: string | true | null;
  }

  let { isImage, url, filename, previewErr = "", previewVal = null }: Props = $props();
</script>

<div class="border-t border-border pt-2">
  {#if isImage}
    <img
      class="block max-w-full max-h-[320px] rounded-[6px] border border-border"
      src={`${url}&inline=1`}
      alt={filename}
    />
  {:else if previewErr}
    <div class="text-text-soft text-xs">Preview error: {previewErr}</div>
  {:else if isString(previewVal)}
    <pre
      class="m-0 px-2.5 py-2 rounded-[6px] bg-code-bg border border-border font-mono text-xs leading-[1.45] max-h-[240px] overflow-auto whitespace-pre-wrap break-words"
    >{previewVal || "(empty file)"}</pre>
  {:else}
    <div class="text-text-soft text-xs">Loading preview…</div>
  {/if}
</div>
