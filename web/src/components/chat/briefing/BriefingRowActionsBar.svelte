<script lang="ts">
  import { type BriefingActionOptions, openCreateBriefingRuleModal } from "../../../lib/chat/briefingActions";
  import type { BriefingItem } from "../../../lib/chat/briefingGroups";
  import { type MergeTargetOption, mergeBriefings } from "../../../lib/chat/briefingTracks";
  import { generateBriefingSurface } from "../../../lib/chat/briefingWorkstreamsApi";
  import { readErrorMessage } from "../../../lib/decode";
  import type { DigestActionKind } from "../../../lib/inboxDigestHelpers";
  import { appStore } from "../../../lib/stores/app.svelte";
  import type { BriefingWorkstream } from "../../../lib/triageTypes";
  import BriefingFullTextModal from "../BriefingFullTextModal.svelte";
  import BriefingItemMenu from "../BriefingItemMenu.svelte";
  import BriefingRankModal from "../BriefingRankModal.svelte";
  import BriefingMoveWorkstreamModal from "./BriefingMoveWorkstreamModal.svelte";

  interface Props {
    item: BriefingItem;
    timestamp?: string;
    busy?: boolean;
    urgent?: boolean;
    hasOngoingTopics?: boolean;
    workstreams?: BriefingWorkstream[];
    mergeTargets?: MergeTargetOption[];
    onRefreshBoard?: () => Promise<void> | void;
    onAction: (
      item: BriefingItem,
      action: DigestActionKind,
      opts?: BriefingActionOptions,
    ) => Promise<void> | void;
  }

  let {
    item,
    timestamp = "",
    busy = false,
    urgent = false,
    hasOngoingTopics = false,
    workstreams = [],
    mergeTargets = [],
    onRefreshBoard,
    onAction,
  }: Props = $props();

  let menuOpen = $state(false);
  let generatingSurface = $state(false);
  let wrapEl = $state<HTMLDivElement | null>(null);

  function closeMenu() {
    menuOpen = false;
  }

  function openRuleModal() {
    closeMenu();
    openCreateBriefingRuleModal(
      item,
      `Filter ${item.group_label || item.category || item.subject}`,
    );
  }

  function openMoveWorkstreamModal() {
    closeMenu();
    appStore.openModal("Move to Workstream", BriefingMoveWorkstreamModal, {
      briefingId: item.digest_id,
      currentKey: item.workstream_key,
      workstreams,
      onDone: onRefreshBoard,
    });
  }

  function openFullText(initialTab: "details" | "trace" = "details") {
    closeMenu();
    appStore.openModal(
      initialTab === "trace" ? "Briefing Trace" : "Briefing",
      BriefingFullTextModal,
      { item, timestamp, initialTab },
      { wide: true },
    );
  }

  function openRankModal() {
    closeMenu();
    appStore.openModal("Rank & Teach Triage", BriefingRankModal, {
      item,
      onDone: onRefreshBoard,
    });
  }

  async function triggerGenerateSurface() {
    if (generatingSurface || busy) {
      return;
    }

    generatingSurface = true;

    try {
      await generateBriefingSurface(item.digest_id);
      appStore.toast("Visual view ready", "ok");
      await onRefreshBoard?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      generatingSurface = false;
    }
  }

  async function handleMergeInto(target: MergeTargetOption) {
    closeMenu();

    try {
      await mergeBriefings(target.id, item.digest_id, "Merged from briefing card menu");
      appStore.toast(`Merged into "${target.title}"`, "ok");
      await onRefreshBoard?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    }
  }

  $effect(() => {
    if (!menuOpen || typeof document === "undefined") {
      return;
    }

    const onDocClick = (ev: MouseEvent) => {
      if (wrapEl && ev.target instanceof Node && !wrapEl.contains(ev.target)) {
        menuOpen = false;
      }
    };

    const onDocKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        menuOpen = false;
      }
    };

    document.addEventListener("click", onDocClick);
    document.addEventListener("keydown", onDocKey);

    return () => {
      document.removeEventListener("click", onDocClick);
      document.removeEventListener("keydown", onDocKey);
    };
  });
</script>

<div bind:this={wrapEl} class="relative flex flex-wrap items-center gap-1.5 pt-0.5">
  <button
    type="button"
    class={`btn px-2 py-[2px] text-[11px] ${urgent ? "" : "btn-primary"}`}
    disabled={busy}
    onclick={() => void onAction(item, "open_thread")}
  >
    {urgent ? "Open Thread" : "Thread"}
  </button>

  {#if hasOngoingTopics}
    <button
      type="button"
      class="btn px-2 py-[2px] text-[11px]"
      disabled={busy}
      onclick={() => void onAction(item, "open_thread", { forceNewTopic: true })}
    >
      New thread
    </button>
  {/if}

  {#if !urgent}
    <button
      type="button"
      class="btn px-2 py-[2px] text-[11px]"
      disabled={busy}
      onclick={() => void onAction(item, "investigate")}
    >
      Investigate
    </button>
  {/if}

  <button type="button" class="btn px-2 py-[2px] text-[11px]" onclick={() => openFullText("details")}>
    Full text
  </button>

  {#if !item.ui_surface}
    <button
      type="button"
      class="btn px-2 py-[2px] text-[11px]"
      disabled={busy || generatingSurface}
      onclick={() => void triggerGenerateSurface()}
    >
      {generatingSurface ? "Building…" : "Visual view"}
    </button>
  {/if}

  <button type="button" class="btn px-2 py-[2px] text-[11px]" onclick={() => openFullText("trace")}>
    Trace
  </button>

  <button
    type="button"
    class="btn px-2 py-[2px] text-[11px]"
    disabled={busy}
    onclick={openRankModal}
  >
    Rank
  </button>

  <button
    type="button"
    class={`btn px-1.5 py-[2px] text-[11px]${menuOpen ? " bg-accent-soft text-accent-text" : ""}`}
    aria-label="More briefing actions"
    aria-haspopup="menu"
    aria-expanded={menuOpen ? "true" : "false"}
    disabled={busy}
    onclick={(ev) => {
      ev.stopPropagation();
      menuOpen = !menuOpen;
    }}
  >
    ⋯
  </button>

  {#if menuOpen}
    <BriefingItemMenu
      {item}
      {mergeTargets}
      onClose={closeMenu}
      {onAction}
      onMergeInto={handleMergeInto}
      onMoveWorkstream={openMoveWorkstreamModal}
      onOpenRank={openRankModal}
      onOpenRule={openRuleModal}
    />
  {/if}
</div>
