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

  import ChatComposerFastPath from './ChatComposerFastPath.svelte';

  interface Props {
    submitDisabled: boolean;
    assistState: ComposerAssistState;
    rawText: string;
    focusedTopicId: string;
    replyTarget: ComposerReplyTarget | null;
    channelTopics: readonly TopicRecord[];
    autocompleteOpen: boolean;
    preparingForm?: boolean;
    onSelectTopicOverride: (override: ComposerAssistTopicOverride | null) => void;
    onRunFastPath: (fp: ComposerFastPathHint) => void;
    onOpenForm?: (fp: ComposerFastPathHint) => void;
    onReviewOverlap: (peer: ComposerOption, task?: string) => void;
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
    submitDisabled,
    assistState,
    rawText,
    focusedTopicId,
    replyTarget,
    channelTopics,
    autocompleteOpen,
    preparingForm = false,
    onSelectTopicOverride,
    onRunFastPath,
    onOpenForm = undefined,
    onReviewOverlap,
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

  const canReviewOverlap = $derived(
    effectiveFastPath?.kind === 'spawn_session' &&
    !assistState.loading && !localSecretWarning &&
    !assistState.slotOverrides.repoPath && !assistState.slotOverrides.device
  );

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

  const CHIP_BASE = 'inline-flex items-center gap-1 min-h-[22px] max-md:min-h-[32px] px-2 rounded-md border text-xs font-medium max-w-full min-w-0';
  const CHIP_CLS = `${CHIP_BASE} border-border-strong bg-surface text-text cursor-pointer transition-colors hover:border-accent hover:bg-accent-soft max-md:relative max-md:after:absolute max-md:after:inset-x-0 max-md:after:-inset-y-[4px]`;
</script>

{#if showAny}
  <section class="relative flex flex-wrap items-center gap-1 max-md:gap-y-[6px] min-w-0" aria-label="Composer suggestions">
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
          {#if effectiveTopic?.mode !== 'new'}
            <span class="text-text-soft">→</span>
          {/if}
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
      <ChatComposerFastPath
        action={effectiveFastPath}
        {nudges}
        {autocompleteOpen}
        disabled={submitDisabled}
        {preparingForm}
        onRun={onRunFastPath}
        {onOpenForm}
        onDismiss={onDismissFastPath}
        {onPickSlotOption}
      />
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
      {#if nudge.kind === 'overlapping_session' && canReviewOverlap && nudge.options?.[0]}
        {@const peer = nudge.options[0]}
        <button
          type="button"
          class={CHIP_CLS}
          disabled={submitDisabled}
          title={nudge.detail}
          onclick={() => onReviewOverlap(peer, nudge.detail)}
        >
          <span class="text-text-soft shrink-0">Similar work</span>
          <span class="truncate text-accent-text">Follow up with @{peer.label}…</span>
        </button>
      {:else if nudge.kind === 'file_missing'}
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
          class={`${CHIP_BASE} border-warn bg-[var(--warn-bg)] text-[var(--warn-text)]`}
          title={nudge.detail || nudge.label}
        >
          <span>⚠</span>
          <span>{nudge.label}</span>
        </span>
      {:else if nudge.kind === 'pick_peer' && nudge.options}
        {#each nudge.options as opt (opt.value)}
          <button
            type="button"
            class={CHIP_CLS}
            onclick={() => onPickSlotOption(nudge.kind, opt)}
          >
            <span class="text-text-soft">@</span>
            <span class="truncate max-w-[140px]">{opt.label}</span>
          </button>
        {/each}
      {/if}
    {/each}
  </section>
{/if}
