<script lang="ts">
  import { isRenderableBriefingSurface } from '../../../lib/chat/briefingDimensions';
  import type { JsonObject } from '../../../lib/decode';
  import ChatA2UISurface from '../ChatA2UISurface.svelte';

  interface Props {
    surface: JsonObject | null | undefined;
    title?: string;
    onAction?: (prompt: string) => Promise<void> | void;
    onSubmitEvent?: (
      eventName: string,
      data: JsonObject,
      meta?: { label?: string; button_id?: string },
    ) => Promise<void> | void;
  }

  let { surface, title = '', onAction, onSubmitEvent }: Props = $props();

  const renderable = $derived(isRenderableBriefingSurface(surface));
</script>

{#if renderable && surface}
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
      onSubmitData={onSubmitEvent
        ? (eventName, data, meta) => {
            void onSubmitEvent(eventName, data, meta);
          }
        : undefined}
    />
  </div>
{/if}
