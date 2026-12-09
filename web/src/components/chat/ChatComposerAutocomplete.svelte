<script lang="ts">
  import {
    filterSlashCommands,
    findSlashTrigger,
    type SlashCommandDef,
    type SlashTrigger,
  } from '../../lib/chat/composer';
  import {
    filterTopicsForAutocomplete,
    findTopicTrigger,
    resolveTopicTone,
    type TopicRecord,
    type TopicTrigger,
    topicDotClass,
  } from '../../lib/chat/topics';

  interface Props {
    rawText: string;
    channelTopics: readonly TopicRecord[];
    isEventsFeed: boolean;
    getCaretPos: () => number;
    onApply: (nextText: string, caretPos: number) => void;
  }

  let { rawText, channelTopics, isEventsFeed, getCaretPos, onApply }: Props = $props();

  let acState = $state<SlashTrigger | TopicTrigger | null>(null);
  let acKind = $state<'' | 'slash' | 'topic'>('');
  let acIndex = $state(0);

  const slashItems = $derived<SlashCommandDef[]>(
    acKind === 'slash' && acState ? filterSlashCommands(acState.query) : []
  );

  const emptyTopicSplit: ReturnType<typeof filterTopicsForAutocomplete> = {
    ongoing: [],
    archived: [],
  };

  const topicSplit = $derived(
    acKind === 'topic' && acState
      ? filterTopicsForAutocomplete(channelTopics, acState.query)
      : emptyTopicSplit
  );

  const topicItems = $derived<TopicRecord[]>([
    ...topicSplit.ongoing.slice(0, 8),
    ...topicSplit.archived.slice(0, 4),
  ]);

  const firstArchivedTopicIndex = $derived(
    topicItems.findIndex((t) => Boolean(t.status && t.status !== 'ongoing'))
  );

  const open = $derived(
    Boolean(
      acState &&
        ((acKind === 'slash' && slashItems.length > 0) ||
          (acKind === 'topic' && topicItems.length > 0))
    )
  );

  export function isOpen() {
    return open;
  }

  export function hasTrigger() {
    return Boolean(acState);
  }

  export function hide() {
    acState = null;
    acKind = '';
    acIndex = 0;
  }

  export function updateFromCaret() {
    if (isEventsFeed) {
      hide();

      return;
    }

    const caretPos = getCaretPos();
    const slashTrig = findSlashTrigger(rawText, caretPos);

    if (slashTrig) {
      const matches = filterSlashCommands(slashTrig.query);

      if (matches.length === 0) {
        hide();

        return;
      }

      acState = slashTrig;
      acKind = 'slash';

      if (acIndex >= matches.length) {
        acIndex = 0;
      }

      return;
    }

    if (channelTopics.length === 0) {
      hide();

      return;
    }

    const trig = findTopicTrigger(rawText, caretPos);

    if (!trig) {
      hide();

      return;
    }

    const { ongoing, archived } = filterTopicsForAutocomplete(channelTopics, trig.query);
    const total = Math.min(ongoing.length, 8) + Math.min(archived.length, 4);

    if (total === 0) {
      hide();

      return;
    }

    acState = trig;
    acKind = 'topic';

    if (acIndex >= total) {
      acIndex = 0;
    }
  }

  export function step(delta: number) {
    const len = acKind === 'slash' ? slashItems.length : topicItems.length;

    if (len > 0) {
      acIndex = (acIndex + delta + len) % len;
    }
  }

  export function applyCurrent() {
    const item = acKind === 'slash' ? slashItems[acIndex] : topicItems[acIndex];
    applyItem(item);
  }

  function applyItem(item: SlashCommandDef | TopicRecord | undefined) {
    if (!(acState && item)) {
      return;
    }

    let insert = '';

    if (acKind === 'slash' && 'command' in item) {
      insert = `${item.command} `;
    } else if ('slug' in item) {
      insert = `$${item.slug || ''} `;
    }

    const nextVal = rawText.slice(0, acState.start) + insert + rawText.slice(acState.end);
    const caret = acState.start + insert.length;
    hide();
    onApply(nextVal, caret);
  }
</script>

{#if open}
  <div
    class="absolute left-0 right-0 bottom-full mb-[6px] max-h-[260px] overflow-y-auto bg-surface border border-border-strong rounded-[10px] shadow-[0_10px_30px_rgba(0,0,0,0.25)] p-1 z-[var(--z-overlay)]"
    role="listbox"
    aria-label="Suggestions"
  >
    {#if acKind === 'slash'}
      {#each slashItems as cmdItem, idx (cmdItem.command)}
        <button
          type="button"
          role="option"
          class={`flex items-center gap-2 w-full border-0 text-text px-2 py-[6px] rounded-[6px] cursor-pointer text-left hover:bg-accent-soft ${idx === acIndex ? 'bg-accent-soft' : 'bg-transparent'}`}
          aria-selected={idx === acIndex ? 'true' : 'false'}
          onmousedown={(ev) => {
            ev.preventDefault();
            applyItem(cmdItem);
          }}
        >
          <code class="inline-code text-xs">{cmdItem.command}</code>
          <span class="flex-1 min-w-0 truncate text-[13px]">{cmdItem.description}</span>
        </button>
      {/each}
    {:else}
      {#each topicItems as t, idx (t.id)}
        {@const tone = resolveTopicTone(t.id)}
        {#if idx === firstArchivedTopicIndex}
          <div class="px-2 py-1 border-t border-border mt-0.5 text-xs text-text-soft">
            Archived &amp; done (resurfaces on select)
          </div>
        {/if}
        <button
          type="button"
          role="option"
          class={`flex items-center gap-2 w-full border-0 text-text px-2 py-[6px] rounded-[6px] cursor-pointer text-left hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent ${idx === acIndex ? 'bg-accent-soft' : 'bg-transparent'}`}
          aria-selected={idx === acIndex ? 'true' : 'false'}
          data-topic-tone={tone >= 0 ? String(tone) : undefined}
          onmousedown={(ev) => {
            ev.preventDefault();
            applyItem(t);
          }}
        >
          <span class={topicDotClass(t.attention_state)}></span>
          <code class="inline-code text-xs">${t.slug}</code>
          <span class="flex-1 min-w-0 truncate text-[13px]">{t.title || ''}</span>
        </button>
      {/each}
    {/if}
  </div>
{/if}
