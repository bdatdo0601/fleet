<script lang="ts">
  import type { ChatViewState } from '../../lib/chat/chatActions';
  import { formatChannelOptionLabel } from '../../lib/chat/messages';
  import type { DrawerBadgeSummary } from '../../lib/chat/sessions';
  import { shortModelName } from '../../lib/chat/stream';
  import { resolveTopicTone, type TopicRecord, topicDotClass } from '../../lib/chat/topics';
  import { DETAIL_VISIBILITY_OPTIONS } from '../../lib/chat/work';
  import { getNumberProp, isJsonObject, isNumber, toJsonValue } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import SvgIcon from '../SvgIcon.svelte';

  interface Props {
    viewState: ChatViewState;
    drawerSummary: DrawerBadgeSummary;
    schedulesBadgeCount: number | undefined;
    sandboxEnabled: boolean;
    isEventsFeed: boolean;
    activeTopicObj: TopicRecord | null;
    moreWrapEl?: HTMLDivElement | null;
    moreBtnEl?: HTMLButtonElement | null;
    onOpenMenu?: () => void;
    onNavigate: (hash: string) => void;
    onNewChannel: () => void;
    onOpenInbox: () => void;
    onToggleDrawer: () => void;
    onToggleJobs: () => void;
    onOpenWorkspace: () => void;
    onResetChannel: () => void;
    onBeforeOpenMoreMenu: () => void;
    onApplyModel: (model: string) => void;
    onChangeDetailVisibility: (val: string) => void;
    onOpenPermissions: () => void;
    onOpenJobsTab: () => void;
    onOpenSettings: () => void;
    onRevokeFrontierGrant: () => void;
    onRevokeAuthGrant: () => void;
    onClearFocusedTopic: () => void;
    onToggleFocusedTopicDone: (topicId: string, nextStatus: string) => void;
  }

  let {
    viewState: s,
    drawerSummary,
    schedulesBadgeCount,
    sandboxEnabled,
    isEventsFeed,
    activeTopicObj,
    moreWrapEl = $bindable<HTMLDivElement | null>(null),
    moreBtnEl = $bindable<HTMLButtonElement | null>(null),
    onOpenMenu,
    onNavigate,
    onNewChannel,
    onOpenInbox,
    onToggleDrawer,
    onToggleJobs,
    onOpenWorkspace,
    onResetChannel,
    onBeforeOpenMoreMenu,
    onApplyModel,
    onChangeDetailVisibility,
    onOpenPermissions,
    onOpenJobsTab,
    onOpenSettings,
    onRevokeFrontierGrant,
    onRevokeAuthGrant,
    onClearFocusedTopic,
    onToggleFocusedTopicDone,
  }: Props = $props();

  const MODEL_CHOICES = [
    { value: '', label: 'Channel / Default' },
    { value: 'auto', label: 'Auto (Decision Router)' },
    { value: 'anthropic/claude-haiku-5.5', label: 'Claude Haiku 5.5 (Fast Daily)' },
    { value: 'thinkingmachines/inkling-2-mini', label: 'Inkling 2 Mini (Ultra-Cheap)' },
    { value: 'meta/muse-ember', label: 'Muse Ember (Fast Agent)' },
    { value: 'thinkingmachines/inkling-2-small', label: 'Inkling 2 Small (Coding/Agent)' },
    { value: 'deepseek/deepseek-v4.1-flash-1017', label: 'DeepSeek V4.1 Flash (Low TTFT)' },
    { value: 'openai/gpt-6-luna', label: 'GPT-6 Luna' },
    { value: 'openai/gpt-6.1-terra', label: 'GPT-6.1 Terra (Mid)' },
    { value: 'meta/muse-spark-open', label: 'Muse Spark Open' },
    { value: 'google/gemini-4-hydrogen', label: 'Gemini 4 Hydrogen' },
    { value: 'openai/gpt-6.2-sol', label: 'GPT-6.2 Sol (Frontier Value)' },
    { value: 'anthropic/claude-sonnet-5.5', label: 'Claude Sonnet 5.5' },
    { value: 'google/gemini-4-neon', label: 'Gemini 4 Neon (Top Coding)' },
    { value: 'anthropic/claude-opus-5.5', label: 'Claude Opus 5.5 (Peak)' },
    { value: 'openai/gpt-6.2-astra', label: 'GPT-6.2 Astra (Peak)' },
  ] as const;

  const activeChannelObj = $derived(s.channels.find((c) => c.id === s.activeChannel) ?? null);

  const defaultModelLabel = $derived.by(() => {
    if (activeChannelObj?.model) {
      return `Channel Default (${shortModelName(activeChannelObj.model)})`;
    }

    const mode = s.cfgView.routing?.mode || 'hybrid';

    if (mode === 'hybrid') {
      return 'Auto (Hybrid)';
    }

    if (mode === 'gate') {
      return 'Auto (HITL Gate)';
    }

    return mode === 'auto' ? 'Auto (Unattended)' : 'Channel / Default';
  });

  const modelOverrideLabel = $derived.by(() => {
    const v = isEventsFeed ? '' : s.selectedModel.trim();

    if (!v) {
      return '';
    }

    return v === 'auto' ? 'Auto (Router)' : shortModelName(v);
  });

  const attentionChannels = $derived(
    s.channels.filter((ch) => ch.id !== s.activeChannel && Number(ch.attention_count || 0) > 0)
  );

  const overviewInboxCount = $derived.by(() => {
    const asst = appStore.overview?.assistant;

    return asst ? Math.max(0, Number(asst.attention_count || 0) + Number(asst.unread_digest || 0)) : 0;
  });

  const effectiveJobsCount = $derived.by(() => {
    if (schedulesBadgeCount !== undefined) {
      return schedulesBadgeCount;
    }

    const asstVal = toJsonValue(appStore.overview?.assistant);
    const asstObj = isJsonObject(asstVal) ? asstVal : null;

    if (!asstObj) {
      return 0;
    }

    const fallback = isNumber(asstObj.active_schedules)
      ? asstObj.active_schedules
      : getNumberProp(asstObj, 'enabled_timers');

    return Math.max(0, Number(fallback || 0));
  });

  const hostGrantLabel = $derived.by(() => {
    if (s.activeAuthGrants.length === 0) {
      return '';
    }

    const primary = s.activeAuthGrants[0];
    let scopeLabel = primary.mode || 'session';

    if (scopeLabel === 'session') {
      scopeLabel = 'Session';
    } else if (scopeLabel === 'topic') {
      scopeLabel = 'Topic';
    } else if (primary.expires_at) {
      const remMin = Math.max(1, Math.ceil((Date.parse(primary.expires_at) - Date.now()) / 60_000));
      scopeLabel = Number.isFinite(remMin) ? `${remMin}m left` : scopeLabel.replace('ttl_', '');
    } else {
      scopeLabel = scopeLabel.replace('ttl_', '');
    }

    const domainTag =
      s.activeAuthGrants.length > 1
        ? `${s.activeAuthGrants.length} domains`
        : primary.domain || 'auth';

    return `Auth (${domainTag}) · ${scopeLabel} ×`;
  });

  const showStatusBar = $derived(
    Boolean(s.streamStatus.bannerText) ||
      attentionChannels.length > 0 ||
      Boolean(s.cfgView.auto_approve) ||
      Boolean(s.frontierGrant) ||
      s.activeAuthGrants.length > 0 ||
      Boolean(modelOverrideLabel)
  );

  const ACTION_BTN_CLS =
    'btn btn-sm btn-ghost whitespace-nowrap shrink-0 h-8 min-h-8 rounded-[7px] inline-flex items-center justify-center gap-[6px] max-[640px]:h-[34px] max-[640px]:min-h-[34px] max-[640px]:min-w-[34px] max-[640px]:px-[7px]';

  const MENU_ITEM_CLS =
    'flex items-center gap-2 w-full px-2 py-[7px] border-0 rounded-[6px] bg-transparent text-text [font:inherit] text-[13px] text-left cursor-pointer hover:bg-surface-alt';

  const MENU_SELECT_CLS =
    'px-2 h-[34px] min-h-[34px] rounded-[6px] border border-border-strong bg-surface text-text [font:inherit] text-xs w-full max-w-none min-w-0 text-ellipsis max-[768px]:text-[16px] max-[768px]:px-[6px] max-[768px]:leading-[1.2] max-[768px]:h-[38px] max-[768px]:min-h-[38px]';

  const BADGE_BTN_CLS = 'badge cursor-pointer border-0 [font-family:inherit] whitespace-nowrap';

  const COUNT_PILL_CLS =
    'inline-flex items-center justify-center min-w-[18px] h-[18px] px-[5px] rounded-full bg-accent-soft text-accent text-[11px] font-semibold font-mono';
</script>

<header
  class={`relative z-[var(--z-sticky)] flex-none flex flex-nowrap items-center justify-between gap-2 max-[768px]:gap-[6px] pt-[max(8px,env(safe-area-inset-top))] pr-[max(12px,env(safe-area-inset-right))] pb-2 pl-[max(12px,env(safe-area-inset-left))] max-[768px]:pt-[max(6px,env(safe-area-inset-top))] max-[768px]:pr-[max(10px,env(safe-area-inset-right))] max-[768px]:pb-[6px] max-[768px]:pl-[max(10px,env(safe-area-inset-left))] max-[640px]:pr-[max(8px,env(safe-area-inset-right))] max-[640px]:pl-[max(8px,env(safe-area-inset-left))] bg-surface-glass backdrop-blur-[10px] border-b border-border-subtle overflow-visible${s.drawerOpen ? ' min-[1100px]:mr-[360px]' : ''}`}
>
  <div class="flex flex-nowrap items-center min-w-0 flex-1 gap-[6px]">
    <button
      type="button"
      class="btn btn-sm btn-ghost whitespace-nowrap shrink-0 h-8 min-h-8 w-8 min-w-8 p-0 rounded-[7px] inline-flex items-center justify-center max-[640px]:w-[34px] max-[640px]:min-w-[34px] max-[640px]:h-[34px] max-[640px]:min-h-[34px]"
      aria-label="Open Fleet menu"
      title="Open Fleet menu"
      onclick={() => onOpenMenu?.()}
    >
      <SvgIcon paths={['M4 6h16', 'M4 12h16', 'M4 18h16']} className="w-[15px] h-[15px] flex-none" />
    </button>

    <select
      class="px-2 h-8 min-h-8 font-semibold border border-border bg-transparent rounded-[7px] max-w-[195px] min-w-0 flex-[0_1_auto] text-ellipsis hover:bg-surface-alt focus:bg-surface-alt hover:border-border-strong focus:border-border-strong max-[768px]:text-[16px] max-[768px]:px-[6px] max-[768px]:leading-[1.2] max-[640px]:h-[34px] max-[640px]:min-h-[34px] max-[640px]:max-w-full max-[640px]:flex-[0_1_180px]"
      aria-label="Channel"
      value={s.activeChannel}
      onchange={(ev) => {
        const val = ev.currentTarget.value;

        if (val === '__new__') {
          ev.currentTarget.value = s.activeChannel;
          onNewChannel();

          return;
        }

        onNavigate(`#chat/${encodeURIComponent(val)}`);
      }}
    >
      {#each s.channels as ch (ch.id)}
        <option value={ch.id}>{formatChannelOptionLabel(ch)}</option>
      {/each}
      <option value="__new__">+ New Channel…</option>
    </select>

    <span
      class={s.streamStatus.dotClass}
      role="status"
      title={s.streamStatus.title}
      aria-label={s.streamStatus.ariaLabel}
    ></span>
  </div>

  <div class="flex flex-nowrap items-center min-w-0 flex-none justify-end gap-1">
    <button
      type="button"
      class={ACTION_BTN_CLS}
      title="Attention Inbox & Digest (⌘⇧I / Ctrl+Shift+I)"
      aria-label="Inbox & Digest"
      onclick={onOpenInbox}
    >
      <SvgIcon paths={['M4 4h16v12H5.17L4 17.17V4z', 'M8 10h8', 'M8 14h5']} className="w-[15px] h-[15px] flex-none" />
      <span class="max-[640px]:hidden">Inbox</span>
      <span class={overviewInboxCount > 0 ? COUNT_PILL_CLS : 'hidden'}>
        {overviewInboxCount > 0 ? String(overviewInboxCount) : ''}
      </span>
    </button>

    <button
      type="button"
      class={`${ACTION_BTN_CLS}${s.drawerOpen ? ' bg-accent-soft text-accent-text' : ''}`}
      title="Toggle Topics, Sessions & Scheduled Jobs drawer (⌘J / Ctrl+J)"
      aria-label="Topics and Sessions drawer"
      aria-expanded={s.drawerOpen ? 'true' : 'false'}
      onclick={onToggleDrawer}
    >
      <span
        class={drawerSummary.tone === 'needs'
          ? 'topic-dot topic-dot-needs'
          : drawerSummary.tone === 'running'
            ? 'topic-dot topic-dot-running'
            : drawerSummary.tone === 'open'
              ? 'topic-dot topic-dot-open'
              : 'hidden'}
      ></span>
      <SvgIcon paths={['M8 6h13', 'M8 12h13', 'M8 18h13', 'M3 6h.01', 'M3 12h.01', 'M3 18h.01']} className="w-[15px] h-[15px] flex-none" />
      <span class="max-[640px]:hidden">Drawer</span>
      <span
        class={drawerSummary.count > 0
          ? 'inline-flex items-center justify-center min-w-4 h-4 px-1 rounded-full bg-surface-alt border border-border text-text-muted text-[10px] font-semibold leading-none'
          : 'hidden'}
      >
        {drawerSummary.count > 0 ? String(drawerSummary.count) : ''}
      </span>
    </button>

    <button
      type="button"
      class={`${ACTION_BTN_CLS}${s.drawerOpen && s.drawerTab === 'jobs' ? ' bg-accent-soft text-accent-text' : ''}`}
      title="Scheduled & recurring jobs (⌘⇧J / Ctrl+Shift+J)"
      aria-label="Scheduled Jobs"
      aria-expanded={s.drawerOpen && s.drawerTab === 'jobs' ? 'true' : 'false'}
      onclick={onToggleJobs}
    >
      <SvgIcon paths={['M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z', 'M12 6v6l4 2']} className="w-[15px] h-[15px] flex-none" />
      <span class="max-[640px]:hidden">Jobs</span>
      <span class={effectiveJobsCount > 0 ? COUNT_PILL_CLS : 'hidden'}>
        {effectiveJobsCount > 0 ? String(effectiveJobsCount) : ''}
      </span>
    </button>

    <button
      type="button"
      class={sandboxEnabled && !isEventsFeed
        ? 'btn btn-sm btn-ghost whitespace-nowrap shrink-0 h-8 min-h-8 rounded-[7px] inline-flex items-center justify-center gap-[5px] max-[640px]:hidden'
        : 'hidden'}
      title="Inspect /work sandbox files"
      aria-label="Sandbox Work Files"
      onclick={onOpenWorkspace}
    >
      <SvgIcon paths={['M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z']} className="w-[15px] h-[15px] flex-none" />
      <span class="max-[640px]:hidden">Work</span>
      <span class={s.workCount > 0 ? 'inline-flex items-center justify-center min-w-4 h-4 px-1 rounded-full bg-accent text-white text-[10px] font-semibold leading-none' : 'hidden'}>
        {s.workCount > 0 ? String(s.workCount) : ''}
      </span>
    </button>

    <button
      type="button"
      class="btn btn-sm btn-ghost whitespace-nowrap shrink-0 h-8 min-h-8 rounded-[7px] inline-flex items-center justify-center gap-[5px] max-[640px]:w-[34px] max-[640px]:min-w-[34px] max-[640px]:h-[34px] max-[640px]:min-h-[34px] max-[640px]:p-0"
      title="Clear this chat thread & start fresh context (long-term memory stays intact)"
      aria-label="New Chat"
      onclick={onResetChannel}
    >
      <SvgIcon paths={['M12 5v14', 'M5 12h14']} className="w-[15px] h-[15px] flex-none" />
      <span class="max-[640px]:hidden">New Chat</span>
    </button>

    <div bind:this={moreWrapEl} class="relative flex-none">
      <button
        bind:this={moreBtnEl}
        type="button"
        class={`btn btn-sm btn-ghost relative whitespace-nowrap shrink-0 h-8 min-h-8 w-8 min-w-8 p-0 rounded-[7px] inline-flex items-center justify-center max-[640px]:w-[34px] max-[640px]:min-w-[34px] max-[640px]:h-[34px] max-[640px]:min-h-[34px]${s.moreMenuOpen ? ' bg-accent-soft text-accent-text' : ''}`}
        title="Model & settings"
        aria-label="More chat options"
        aria-haspopup="menu"
        aria-expanded={s.moreMenuOpen ? 'true' : 'false'}
        onclick={(ev) => {
          ev.stopPropagation();
          onBeforeOpenMoreMenu();
          s.moreMenuOpen = !s.moreMenuOpen;
        }}
      >
        <SvgIcon paths={['M5 12h.01', 'M12 12h.01', 'M19 12h.01']} className="w-[15px] h-[15px] flex-none stroke-[2.6]" />
        <span class={modelOverrideLabel ? 'absolute top-[5px] right-[5px] w-[6px] h-[6px] rounded-full bg-accent' : 'hidden'}></span>
      </button>

      <div
        class={s.moreMenuOpen
          ? 'flex flex-col gap-1 absolute top-[calc(100%+6px)] right-0 z-[var(--z-overlay)] w-[min(260px,calc(100vw-20px))] p-2 rounded-[10px] border border-border-strong bg-surface shadow-overlay'
          : 'hidden'}
        role="menu"
        aria-label="Chat options"
      >
        <div class={isEventsFeed ? 'hidden' : 'flex flex-col gap-1 pt-0.5 px-1 pb-1'}>
          <div class="text-[11px] font-semibold text-text-muted uppercase tracking-[0.04em]">
            {s.focusedTopicID ? 'Topic Model' : 'Model'}
          </div>
          <select
            class={MENU_SELECT_CLS}
            aria-label="Model override"
            value={s.selectedModel}
            onchange={(ev) => {
              s.moreMenuOpen = false;
              onApplyModel(ev.currentTarget.value);
            }}
          >
            {#each MODEL_CHOICES as m, idx (m.value)}
              <option value={m.value}>{idx === 0 ? defaultModelLabel : m.label}</option>
            {/each}
            {#if s.selectedModel && !MODEL_CHOICES.some((m) => m.value === s.selectedModel)}
              <option value={s.selectedModel}>{shortModelName(s.selectedModel)}</option>
            {/if}
          </select>
        </div>

        <div class={isEventsFeed ? 'hidden' : 'flex flex-col gap-1 pt-0.5 px-1 pb-1'}>
          <div class="text-[11px] font-semibold text-text-muted uppercase tracking-[0.04em]">Details</div>
          <select
            class={MENU_SELECT_CLS}
            aria-label="Assistant details visibility"
            value={s.detailVisibility}
            onchange={(ev) => {
              onChangeDetailVisibility(ev.currentTarget.value);
              s.moreMenuOpen = false;
            }}
          >
            {#each DETAIL_VISIBILITY_OPTIONS as opt (opt.value)}
              <option value={opt.value}>{opt.label}</option>
            {/each}
          </select>
        </div>

        <div class={isEventsFeed ? 'hidden' : 'h-px bg-border my-0.5'}></div>

        <button
          type="button"
          class={sandboxEnabled && !isEventsFeed ? `${MENU_ITEM_CLS} min-[641px]:hidden` : 'hidden'}
          role="menuitem"
          onclick={() => {
            s.moreMenuOpen = false;
            onOpenWorkspace();
          }}
        >
          <SvgIcon paths={['M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z']} className="w-[15px] h-[15px] flex-none" />
          <span>Work Files</span>
          <span class={s.workCount > 0 ? 'inline-flex items-center justify-center min-w-4 h-4 px-1 rounded-full bg-accent text-white text-[10px] font-semibold leading-none ml-auto' : 'hidden'}>
            {s.workCount > 0 ? String(s.workCount) : ''}
          </span>
        </button>

        <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={() => { s.moreMenuOpen = false; onOpenPermissions(); }}>
          <SvgIcon paths={['M12 2l7 4v6c0 5-3.5 9.7-7 11-3.5-1.3-7-6-7-11V6l7-4z']} className="w-[15px] h-[15px] flex-none" />
          <span>Permissions &amp; Trust</span>
        </button>

        <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={() => { s.moreMenuOpen = false; onOpenInbox(); }}>
          <SvgIcon paths={['M4 4h16v12H5.17L4 17.17V4z', 'M8 10h8', 'M8 14h5']} className="w-[15px] h-[15px] flex-none" />
          <span>Inbox &amp; Digest</span>
        </button>

        <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={() => { s.moreMenuOpen = false; onOpenJobsTab(); }}>
          <SvgIcon paths={['M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z', 'M12 6v6l4 2']} className="w-[15px] h-[15px] flex-none" />
          <span>Scheduled Jobs</span>
        </button>

        <button type="button" class={MENU_ITEM_CLS} role="menuitem" onclick={() => { s.moreMenuOpen = false; onOpenSettings(); }}>
          <SvgIcon
            paths={['M12 3v3M12 18v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M3 12h3M18 12h3M4.9 19.1L7 17M17 7l2.1-2.1', 'M12 8.5a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z']}
            className="w-[15px] h-[15px] flex-none"
          />
          <span>Assistant Settings</span>
        </button>
      </div>
    </div>
  </div>
</header>

<section
  class={showStatusBar
    ? `flex-none flex flex-nowrap items-center gap-[6px] py-[5px] pr-[max(12px,env(safe-area-inset-right))] pl-[max(12px,env(safe-area-inset-left))] max-[640px]:pr-[max(8px,env(safe-area-inset-right))] max-[640px]:pl-[max(8px,env(safe-area-inset-left))] bg-surface-alt border-b border-border overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden [&>*]:shrink-0 [&_.badge]:shrink-0${s.drawerOpen ? ' min-[1100px]:mr-[360px]' : ''}`
    : 'hidden'}
  aria-label="Chat status"
>
  <span class={`badge${s.streamStatus.bannerVariant ? ` badge-${s.streamStatus.bannerVariant}` : ''}${s.streamStatus.bannerText ? '' : ' hidden'}`}>
    {s.streamStatus.bannerText}
  </span>

  <section class={attentionChannels.length > 0 ? 'inline-flex items-center gap-[6px]' : 'hidden'} aria-label="Channels awaiting action">
    {#each attentionChannels as ch (ch.id)}
      <button type="button" class={`${BADGE_BTN_CLS} badge-warn`} title={`Open #${ch.id} (${ch.attention_count} awaiting action)`} onclick={() => onNavigate(`#chat/${encodeURIComponent(ch.id)}`)}>
        #{ch.id} · {ch.attention_count}
      </button>
    {/each}
  </section>

  <button type="button" class={`${BADGE_BTN_CLS} badge-warn${s.cfgView.auto_approve ? '' : ' hidden'}`} title="HITL approvals are bypassed — click to configure" onclick={onOpenSettings}>
    Auto-Approve
  </button>

  <button type="button" class={`${BADGE_BTN_CLS} badge-info max-w-[min(260px,100%)] overflow-hidden text-ellipsis${s.frontierGrant ? '' : ' hidden'}`} title="Active frontier topic grant — click to revoke" onclick={onRevokeFrontierGrant}>
    {s.frontierGrant ? `Frontier topic (${s.frontierGrant.turns_used || 0}/${s.frontierGrant.max_turns || 5} · $${Number(s.frontierGrant.cost_usd || 0).toFixed(2)}) ×` : ''}
  </button>

  <button type="button" class={`${BADGE_BTN_CLS} badge-warn max-w-[min(260px,100%)] overflow-hidden text-ellipsis${hostGrantLabel ? '' : ' hidden'}`} title="Active authorization grant — click to revoke" onclick={onRevokeAuthGrant}>
    {hostGrantLabel}
  </button>

  <button
    type="button"
    class={`${BADGE_BTN_CLS} badge-info${modelOverrideLabel ? '' : ' hidden'}`}
    title={s.focusedTopicID ? 'Saved model for this topic — click to reset to default' : 'Active model override — click to reset to default'}
    onclick={() => onApplyModel('')}
  >
    {modelOverrideLabel ? `Model: ${modelOverrideLabel} ×` : ''}
  </button>
</section>

{#if activeTopicObj}
  {@const isArchived = activeTopicObj.status === 'archived' || activeTopicObj.status === 'done'}
  <div
    class={`flex-none flex flex-nowrap items-center justify-between gap-2 max-[640px]:gap-[6px] min-w-0 py-[6px] px-[14px] max-[640px]:pr-[max(8px,env(safe-area-inset-right))] max-[640px]:pl-[max(8px,env(safe-area-inset-left))] bg-accent-soft border-b border-border overflow-hidden [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_11%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_14%,var(--surface))] [&[data-topic-tone]]:border-l-4 [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:border-b-[color-mix(in_srgb,var(--topic-accent)_32%,var(--border))]${s.drawerOpen ? ' min-[1100px]:mr-[360px]' : ''}`}
    data-topic-tone={String(resolveTopicTone(activeTopicObj.id))}
  >
    <div class="flex flex-nowrap items-center gap-[6px] flex-1 min-w-0 overflow-hidden">
      <span class={topicDotClass(activeTopicObj.attention_state)}></span>
      <strong class="text-xs min-w-0 truncate" title={activeTopicObj.title}>{activeTopicObj.title}</strong>
      <code class="inline-code text-xs flex-[0_1_auto] max-w-[40%] truncate max-[640px]:hidden in-data-[topic-tone]:text-topic-text in-data-[topic-tone]:border-[color-mix(in_srgb,var(--topic-accent)_34%,var(--border))] in-data-[topic-tone]:bg-[color-mix(in_srgb,var(--topic-accent)_10%,var(--surface))]">
        ${activeTopicObj.slug}
      </code>
    </div>
    <div class="flex items-center gap-[6px] flex-nowrap flex-none">
      <button type="button" class="btn btn-sm" onclick={onClearFocusedTopic}>All messages</button>
      <button type="button" class="btn btn-sm" onclick={() => onToggleFocusedTopicDone(activeTopicObj.id, isArchived ? 'ongoing' : 'done')}>
        {isArchived ? 'Reopen' : '✓ Done'}
      </button>
    </div>
  </div>
{:else}
  <div class="hidden"></div>
{/if}
