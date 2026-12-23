<script lang="ts">
  import { getArrayProp, getStringProp, isJsonObject, type JsonObject } from '../../../lib/decode';
  import { appStore } from '../../../lib/stores/app.svelte';
  import type { BriefingBlock } from '../../../lib/triageTypes';
  import type { BadgeVariant } from '../../../lib/types';
  import Badge from '../../Badge.svelte';
  import BriefingVaultNoteModal from './BriefingVaultNoteModal.svelte';

  interface Props {
    blocks: BriefingBlock[];
    compact?: boolean;
  }

  let { blocks, compact = false }: Props = $props();

  function toneVariant(raw?: string) {
    switch ((raw || '').trim().toLowerCase()) {
      case 'ok':
        return 'ok' satisfies BadgeVariant;
      case 'warn':
        return 'warn' satisfies BadgeVariant;
      case 'danger':
        return 'danger' satisfies BadgeVariant;
      case 'info':
        return 'info' satisfies BadgeVariant;
      default:
        return 'neutral' satisfies BadgeVariant;
    }
  }

  function safeHref(raw: string) {
    const clean = raw.trim();

    if (clean.startsWith('https://') || clean.startsWith('http://')) {
      return clean;
    }

    return '';
  }

  function openVaultNote(note: JsonObject) {
    const vault = getStringProp(note, 'vault', 'primary');
    const path = getStringProp(note, 'path');
    const title = getStringProp(note, 'title') || path;

    if (!path) {
      return;
    }

    appStore.openModal(title, BriefingVaultNoteModal, { vault, path, title }, { wide: true });
  }

  function fmtDateShort(iso: string) {
    const ms = Date.parse(iso);

    if (!Number.isFinite(ms)) {
      return iso;
    }

    return new Date(ms).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  }

  const compactBlocks = $derived(
    blocks.filter(
      (b) =>
        b.kind === 'vault_notes' ||
        b.kind === 'entity_list' ||
        b.kind === 'metrics' ||
        b.kind === 'conversation' ||
        b.kind === 'schedule'
    )
  );

  const shown = $derived(compact ? compactBlocks.slice(0, 2) : blocks);
</script>

{#if shown.length > 0}
  <div class={compact ? 'flex flex-col gap-1 min-w-0' : 'flex flex-col gap-1.5 min-w-0'}>
    {#each shown as block, bIdx (`${bIdx}:${block.kind}:${block.title || ''}`)}
      {#if block.kind === 'vault_notes'}
        {@const notes = getArrayProp(block.data, 'notes').filter(isJsonObject)}
        {#if notes.length > 0}
          <div class="flex flex-wrap items-center gap-1 min-w-0">
            {#each notes as note, nIdx (`${nIdx}:${getStringProp(note, 'path')}`)}
              {@const noteTitle = getStringProp(note, 'title') || getStringProp(note, 'path')}
              <button
                type="button"
                class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded-[5px] border border-border-subtle bg-surface-alt/60 text-[10.5px] text-text-muted hover:text-text hover:border-border-strong cursor-pointer max-w-full truncate"
                title={getStringProp(note, 'snippet') || getStringProp(note, 'path')}
                onclick={(ev) => {
                  ev.stopPropagation();
                  openVaultNote(note);
                }}
              >
                <span aria-hidden="true">📄</span>
                <span class="truncate">{noteTitle}</span>
              </button>
            {/each}
          </div>
        {/if}
      {:else if block.kind === 'metrics'}
        {@const items = getArrayProp(block.data, 'items').filter(isJsonObject)}
        {#if items.length > 0}
          <div class="flex flex-wrap items-center gap-1.5 min-w-0">
            {#each items.slice(0, compact ? 3 : 8) as m, mIdx (`${mIdx}:${getStringProp(m, 'label')}`)}
              <div class="inline-flex items-baseline gap-1 rounded-[6px] border border-border-subtle bg-surface-alt/40 px-2 py-0.5 text-[10.5px]">
                <span class="text-text-soft">{getStringProp(m, 'label')}</span>
                <span class="font-mono font-semibold text-text tabular-nums">{getStringProp(m, 'value')}</span>
                {#if getStringProp(m, 'delta')}
                  <span class={getStringProp(m, 'tone') === 'ok' ? 'text-ok-text font-mono' : getStringProp(m, 'tone') === 'danger' ? 'text-danger-text font-mono' : 'text-text-muted font-mono'}>
                    {getStringProp(m, 'delta')}
                  </span>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      {:else if block.kind === 'entity_list'}
        {@const items = getArrayProp(block.data, 'items').filter(isJsonObject)}
        {#if items.length > 0}
          <div class="flex flex-col gap-0.5 min-w-0">
            {#if !compact && block.title}
              <div class="text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">{block.title}</div>
            {/if}
            {#each items.slice(0, compact ? 2 : 12) as ent, eIdx (`${eIdx}:${getStringProp(ent, 'id') || getStringProp(ent, 'label')}`)}
              {@const href = safeHref(getStringProp(ent, 'url'))}
              <div class="flex items-center justify-between gap-2 text-[11px] min-w-0">
                <div class="flex items-center gap-1.5 min-w-0 flex-1">
                  <span class={`w-1.5 h-1.5 rounded-full shrink-0 ${getStringProp(ent, 'tone') === 'ok' ? 'bg-ok-text' : getStringProp(ent, 'tone') === 'danger' ? 'bg-danger-text' : getStringProp(ent, 'tone') === 'info' ? 'bg-info-text' : 'bg-text-soft'}`} aria-hidden="true"></span>
                  {#if href}
                    <a
                      class="text-text hover:underline truncate"
                      {href}
                      target="_blank"
                      rel="noopener noreferrer"
                      onclick={(ev) => ev.stopPropagation()}
                    >
                      {getStringProp(ent, 'label')}
                    </a>
                  {:else}
                    <span class="text-text truncate">{getStringProp(ent, 'label')}</span>
                  {/if}
                  {#if getStringProp(ent, 'sublabel')}
                    <span class="text-[10.5px] text-text-soft truncate">{getStringProp(ent, 'sublabel')}</span>
                  {/if}
                </div>
                {#if getStringProp(ent, 'status')}
                  <Badge text={getStringProp(ent, 'status')} variant={toneVariant(getStringProp(ent, 'tone'))} />
                {/if}
              </div>
            {/each}
            {#if compact && items.length > 2}
              <div class="text-[10.5px] text-text-soft">+{items.length - 2} more</div>
            {/if}
          </div>
        {/if}
      {:else if block.kind === 'schedule'}
        {@const startAt = getStringProp(block.data, 'start_at')}
        {@const loc = getStringProp(block.data, 'location_or_link')}
        {@const locHref = safeHref(loc)}
        {@const attendees = getArrayProp(block.data, 'attendees').map((a) => String(a ?? '')).filter(Boolean)}
        <div class="flex flex-wrap items-center gap-1.5 text-[10.5px] text-text-muted min-w-0">
          {#if startAt}
            <Badge text={fmtDateShort(startAt)} variant="info" />
          {/if}
          {#if locHref}
            <a
              class="text-accent-text hover:underline"
              href={locHref}
              target="_blank"
              rel="noopener noreferrer"
              onclick={(ev) => ev.stopPropagation()}
            >
              Join ↗
            </a>
          {:else if loc && !compact}
            <span class="truncate">{loc}</span>
          {/if}
          {#if !compact && attendees.length > 0}
            <span class="text-text-soft truncate">· {attendees.join(', ')}</span>
          {/if}
        </div>
      {:else if block.kind === 'conversation'}
        {@const awaiting = getStringProp(block.data, 'awaiting_from')}
        {@const room = getStringProp(block.data, 'room')}
        {@const preview = getStringProp(block.data, 'preview')}
        <div class="flex flex-wrap items-center gap-1.5 text-[10.5px] min-w-0">
          {#if awaiting === 'other'}
            <Badge text="You replied · waiting" variant="neutral" />
          {:else if awaiting === 'user'}
            <Badge text="Awaiting your reply" variant="warn" />
          {/if}
          {#if room && !compact}
            <span class="text-text-soft truncate">{room}</span>
          {/if}
          {#if preview && !compact}
            <span class="text-text-muted wrap-anywhere">{preview}</span>
          {/if}
        </div>
      {:else if !compact && block.kind === 'status_strip'}
        <div class="flex flex-wrap items-center gap-1.5 text-[11px]">
          <Badge text={getStringProp(block.data, 'label') || 'Active'} variant={toneVariant(getStringProp(block.data, 'tone') || block.tone)} />
          {#if getStringProp(block.data, 'detail')}
            <span class="text-text-muted wrap-anywhere">{getStringProp(block.data, 'detail')}</span>
          {/if}
        </div>
      {:else if !compact && block.kind === 'checklist'}
        {@const items = getArrayProp(block.data, 'items').filter(isJsonObject)}
        <ul class="m-0 pl-0 list-none flex flex-col gap-0.5 text-[11px]">
          {#each items as item, cIdx (`${cIdx}:${getStringProp(item, 'label')}`)}
            <li class="flex items-center gap-1.5">
              <span aria-hidden="true">{item.done ? '☑' : '☐'}</span>
              <span class={item.done ? 'line-through text-text-soft' : 'text-text'}>{getStringProp(item, 'label')}</span>
              {#if getStringProp(item, 'owner')}
                <span class="text-text-soft">· {getStringProp(item, 'owner')}</span>
              {/if}
            </li>
          {/each}
        </ul>
      {:else if !compact && block.kind === 'key_values'}
        {@const items = getArrayProp(block.data, 'items').filter(isJsonObject)}
        <div class="flex flex-wrap gap-x-3 gap-y-0.5 text-[10.5px]">
          {#each items as kv, kIdx (`${kIdx}:${getStringProp(kv, 'key')}`)}
            <span class="text-text-soft">
              {getStringProp(kv, 'key')}: <span class="font-mono text-text-muted">{getStringProp(kv, 'value')}</span>
            </span>
          {/each}
        </div>
      {:else if !compact && block.kind === 'callout'}
        <div class="rounded-[6px] border border-border-subtle bg-surface-alt/50 px-2 py-1 text-[11px] flex flex-col gap-0.5">
          {#if getStringProp(block.data, 'title') || block.title}
            <div class="font-semibold text-text">{getStringProp(block.data, 'title') || block.title}</div>
          {/if}
          <div class="text-text-muted wrap-anywhere">{getStringProp(block.data, 'body')}</div>
        </div>
      {/if}
    {/each}
  </div>
{/if}
