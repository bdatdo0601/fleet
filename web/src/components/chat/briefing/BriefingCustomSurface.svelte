<script lang="ts">
  import type { JsonObject } from '../../../lib/decode';
  import ChatA2UISurface from '../ChatA2UISurface.svelte';

  interface Props {
    surface: JsonObject;
    title?: string;
    onAction?: (prompt: string) => Promise<void> | void;
  }

  let { surface, title = '', onAction }: Props = $props();
</script>

<div class="min-w-0 rounded-[8px] border border-border-subtle bg-surface/60 p-2">
  <ChatA2UISurface
    surfaceData={surface}
    {title}
    embedded={true}
    onAction={(prompt) => {
      if (prompt) {
        void onAction?.(prompt);
      }
    }}
  />
</div>
