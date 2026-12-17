<script lang="ts">
  import {
    type ComposerAssistState,
    type ComposerAssistTopicOverride,
    type ComposerFastPathHint,
    type ComposerOption,
    hasLikelySecretText,
    resolveEffectiveFastPath,
    resolveEffectiveTopic,
  } from '../../lib/chat/composerAssist';
  import type { ComposerReplyTarget } from '../../lib/chat/composerMedia';
  import { resolveTopicTone, type TopicRecord } from '../../lib/chat/topics';

  interface Props {
    assistState: ComposerAssistState;
    rawText: string;
    focusedTopicId: string;
    replyTarget: ComposerReplyTarget | null;
    channelTopics: readonly TopicRecord[];
    autocompleteOpen: boolean;
    onSelectTopicOverride: (override: ComposerAssistTopicOverride | null) => void;
    onRunFastPath: (fp: ComposerFastPathHint) => void;
    onDismissFastPath: () => void;
    onToggleModelTier: () => void;
    onAttachFile: () => void;
    onOpenLocation: () => void;
    onQuickGrant: () => void;
    onForceSandbox: () => void;
    onSwitchChannel: (channelId: string) => void;
    onPickSlotOption: (kind: string, option: ComposerOption) => void;
  }

  let {
    assistState,
    rawText,
    focusedTopicId,
    replyTarget,
    channelTopics,
    autocompleteOpen,
    onSelectTopicOverride,
    onRunFastPath,
    onDismissFastPath,
    onToggleModelTier,
    onAttachFile,
    onOpenLocation,
    onQuickGrant,
    onForceSandbox,
    onSwitchChannel,
    onPickSlotOption,
  }: Props = $props();

  let topicMenuOpen = $state(false);

  const trimmed = $derived(rawText.trim());
  const hasDraft = $derived(trimmed.length >= 6 && !trimmed.startsWith('/'));
  const showTopicPill = $derived(!(focusedTopicId || replyTarget) && hasDraft);
  const effectiveTopic = $derived(showTopicPill ? resolveEffectiveTopic(assistState) : null);
  const effectiveFastPath = $derived(resolveEffectiveFastPath(assistState));
  const tierHint = $derived(assistState.response?.model_tier ?? null);

  const activeTier = $derived(
    assistState.modelTierOverride ?? tierHint?.recommended_tier ?? 'balanced'
  );

  const showTierPill = $derived(
    Boolean(tierHint && (tierHint.recommended_tier === 'frontier' || tierHint.borderline || assistState.modelTierOverride))
  );

  const ongoingTopics = $derived.by(() => {
    const out: TopicRecord[] = [];

    for (const t of channelTopics) {
      if (!t.status || t.status === 'ongoing') {
        out.push(t);
      }
    }

    return out.slice(0, 8);
  });

  const localSecretWarning = $derived(hasLikelySecretText(trimmed));

  const nudges = $derived.by(() => {
    const serverNudges = assistState.response?.nudges ?? [];
    const out = serverNudges.slice();

    if (localSecretWarning && !out.some((n) => n.kind === 'sensitive_warning')) {
      out.push({
        kind: 'sensitive_warning',
        label: 'Check secret or token',
        detail: 'Draft matches an API key or private key pattern',
      });
    }

    return out;
  });

  const showAny = $derived(
    showTopicPill ||
      Boolean(effectiveFastPath) ||
      showTierPill ||
      nudges.length > 0
  );

  function topicLabel() {
    if (!effectiveTopic) {
      return assistState.loading ? 'Routing…' : 'Auto topic';
    }

    if (effectiveTopic.mode === 'new') {
      return '+ New topic';
    }

    if (effectiveTopic.mode === 'briefing') {
      return `Briefing: ${effectiveTopic.briefing_title || effectiveTopic.briefing_digest_id || 'item'}`;
    }

    if (effectiveTopic.mode === 'split') {
      return 'Split topics';
    }

    return effectiveTopic.topic_slug ? `$${effectiveTopic.topic_slug}` : effectiveTopic.topic_title || 'Topic';
  }

  function handleTopicButtonClick() {
    topicMenuOpen = !topicMenuOpen;
  }

  function pickTopicOverride(override: ComposerAssistTopicOverride | null) {
    topicMenuOpen = false;
    onSelectTopicOverride(override);
  }

  const CHIP_CLS =
    'inline-flex items-center gap-1.5 min-h-[28px] max-[768px]:min-h-[38px] px-2.5 py-0.5 rounded-full border border-border-strong bg-surface text-text text-xs font-medium cursor-pointer transition-colors hover:border-accent hover:bg-accent-soft max-w-full min-w-0';
</script>

{#if showAny}
  <section class="relative flex flex-wrap items-center gap-1.5 min-w-0" aria-label="Composer suggestions">
    {#if showTopicPill}
      {@const tone = effectiveTopic?.topic_id ? resolveTopicTone(effectiveTopic.topic_id) : -1}
      <div class="relative">
        <button
          type="button"
          class={`${CHIP_CLS}${tone >= 0 ? ' border-l-[3px] border-l-topic-accent' : ''}`}
          data-topic-tone={tone >= 0 ? String(tone) : undefined}
          title="Verify or switch destination topic before sending"
          aria-expanded={topicMenuOpen ? 'true' : 'false'}
          onclick={handleTopicButtonClick}
        >
          <span class="text-text-soft">→</span>
          <span class="truncate max-w-[180px]">{topicLabel()}</span>
          {#if assistState.topicOverride}
            <span class="text-[10px] text-accent-text font-semibold">pinned</span>
          {/if}
        </button>

        {#if topicMenuOpen}
          <div
            class="absolute left-0 bottom-full mb-1.5 min-w-[240px] max-w-[320px] max-h-[240px] overflow-y-auto rounded-[10px] border border-border-strong bg-surface shadow-[0_10px_28px_rgba(0,0,0,0.22)] p-1 z-[var(--z-popover)]"
            role="menu"
            aria-label="Choose target topic"
          >
            <button
              type="button"
              role="menuitem"
              class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-2 py-1.5 text-xs cursor-pointer hover:bg-accent-soft"
              onclick={() => pickTopicOverride({ mode: 'new' })}
            >
              <span class="font-semibold text-accent-text">+ New topic</span>
            </button>
            {#if assistState.response?.topic?.briefing_digest_id}
              <button
                type="button"
                role="menuitem"
                class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-2 py-1.5 text-xs cursor-pointer hover:bg-accent-soft"
                onclick={() =>
                  pickTopicOverride({
                    mode: 'briefing',
                    briefingDigestId: assistState.response?.topic?.briefing_digest_id,
                    briefingTitle: assistState.response?.topic?.briefing_title,
                  })}
              >
                <span class="truncate">Briefing: {assistState.response.topic.briefing_title || 'Matched item'}</span>
              </button>
            {/if}
            {#if assistState.response?.topic?.is_compound_split}
              <button
                type="button"
                role="menuitem"
                class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-2 py-1.5 text-xs cursor-pointer hover:bg-accent-soft"
                onclick={() => pickTopicOverride({ mode: 'split' })}
              >
                <span>⚡ Split into separate topics</span>
              </button>
            {/if}
            {#each ongoingTopics as t (t.id)}
              {@const tTone = resolveTopicTone(t.id)}
              {@const isPredicted = assistState.response?.topic?.topic_id === t.id}
              <button
                type="button"
                role="menuitem"
                class="flex items-center gap-2 w-full text-left border-0 rounded-[6px] bg-transparent text-text px-2 py-1.5 text-xs cursor-pointer hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent"
                data-topic-tone={tTone >= 0 ? String(tTone) : undefined}
                onclick={() =>
                  pickTopicOverride({
                    mode: 'existing',
                    topicId: t.id,
                    topicSlug: t.slug,
                    topicTitle: t.title,
                  })}
              >
                <code class="inline-code text-[11px]">${t.slug}</code>
                <span class="flex-1 min-w-0 truncate">{t.title}</span>
                {#if isPredicted}
                  <span class="text-[10px] text-accent-text">auto</span>
                {/if}
              </button>
            {/each}
            {#if assistState.topicOverride}
              <button
                type="button"
                role="menuitem"
                class="flex items-center gap-2 w-full text-left border-0 border-t border-border mt-0.5 rounded-[6px] bg-transparent text-text-soft px-2 py-1.5 text-xs cursor-pointer hover:bg-surface-alt"
                onclick={() => pickTopicOverride(null)}
              >
                Reset to Jev auto-route
              </button>
            {/if}
          </div>
        {/if}
      </div>
    {/if}

    {#if effectiveFastPath}
      <div class="inline-flex items-center rounded-full border border-accent bg-[color-mix(in_srgb,var(--accent)_14%,var(--surface))] text-accent-text min-h-[28px] max-[768px]:min-h-[38px] overflow-hidden max-w-full min-w-0">
        <button
          type="button"
          class="inline-flex items-center gap-1.5 border-0 bg-transparent text-inherit px-2.5 py-0.5 text-xs font-semibold cursor-pointer hover:bg-accent-soft min-w-0"
          title="Execute fast-path directly without waking the chat LLM"
          onclick={() => onRunFastPath(effectiveFastPath)}
        >
          <span>⚡</span>
          <span class="truncate max-w-[200px]">{effectiveFastPath.label}</span>
          {#if !autocompleteOpen}
            <kbd class="hidden sm:inline-block px-1 py-0 text-[10px] rounded bg-surface border border-border-strong text-text-soft">Tab</kbd>
          {/if}
        </button>
        <button
          type="button"
          class="border-0 border-l border-accent/30 bg-transparent text-inherit px-2 py-0.5 text-xs leading-none cursor-pointer hover:bg-accent-soft"
          aria-label="Use normal chat instead"
          title="Dismiss fast-path and send to chat"
          onclick={onDismissFastPath}
        >
          ×
        </button>
      </div>
    {/if}

    {#if showTierPill}
      <button
        type="button"
        class={CHIP_CLS}
        title="Toggle Balanced vs Frontier model before sending"
        onclick={onToggleModelTier}
      >
        {#if activeTier === 'frontier'}
          <span class="text-accent-text font-semibold">Frontier ↑</span>
        {:else}
          <span class="text-text-soft">Balanced · Frontier?</span>
        {/if}
      </button>
    {/if}

    {#each nudges as nudge (nudge.kind)}
      {#if nudge.kind === 'file_missing'}
        <button type="button" class={CHIP_CLS} title={nudge.detail || nudge.label} onclick={onAttachFile}>
          <span>📎</span>
          <span>{nudge.label}</span>
        </button>
      {:else if nudge.kind === 'needs_location'}
        <button type="button" class={CHIP_CLS} onclick={onOpenLocation}>
          <span>📍</span>
          <span>{nudge.label}</span>
        </button>
      {:else if nudge.kind === 'needs_vault_grant'}
        <button type="button" class={CHIP_CLS} onclick={onQuickGrant}>
          <span>🔓</span>
          <span>{nudge.label}</span>
        </button>
      {:else if nudge.kind === 'needs_sandbox'}
        <button type="button" class={CHIP_CLS} onclick={onForceSandbox}>
          <span>🧪</span>
          <span>{nudge.label}</span>
        </button>
      {:else if nudge.kind === 'wrong_channel' && nudge.target_channel}
        <button
          type="button"
          class={CHIP_CLS}
          onclick={() => {
            if (nudge.target_channel) {
              onSwitchChannel(nudge.target_channel);
            }
          }}
        >
          <span>↪</span>
          <span>{nudge.label}</span>
        </button>
      {:else if nudge.kind === 'sensitive_warning'}
        <span
          class="inline-flex items-center gap-1 min-h-[28px] max-[768px]:min-h-[38px] px-2.5 py-0.5 rounded-full border border-warn bg-[var(--warn-bg)] text-[var(--warn-text)] text-xs font-medium"
          title={nudge.detail || nudge.label}
        >
          <span>⚠</span>
          <span>{nudge.label}</span>
        </span>
      {:else if (nudge.kind === 'pick_repo' || nudge.kind === 'pick_device' || nudge.kind === 'pick_peer') && nudge.options}
        {#each nudge.options as opt (opt.value)}
          <button
            type="button"
            class={CHIP_CLS}
            onclick={() => onPickSlotOption(nudge.kind, opt)}
          >
            <span class="text-text-soft">{nudge.kind === 'pick_repo' ? 'Repo:' : nudge.kind === 'pick_device' ? 'Device:' : '@'}</span>
            <span class="truncate max-w-[140px]">{opt.label}</span>
          </button>
        {/each}
      {/if}
    {/each}
  </section>
{/if}
