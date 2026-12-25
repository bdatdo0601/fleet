<script lang="ts">
  import {
    canControlSession,
    canRemoteApproveAgent,
    closeSession,
    formatLiveProgressSummary,
    formatRepoLabel,
    type RespondPayload,
    sessionCaps,
  } from "../../lib/agents";
  import { formatDuration, relTime } from "../../lib/api";
  import {
    detectClientPlatform,
    hostPrefixForPlatform,
    openRexAppNotice,
    type ResolvedSessionDeepLink,
    resolveSessionDeepLink,
  } from "../../lib/chat/sessionsDeepLink";
  import { sessionMetaAgeText, sessionStatusDotClass } from "../../lib/chat/sessionsFormat";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { SessionOwnerSummary } from "../../lib/triageTypes";
  import type { AgentSession } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import { openFollowUpModal } from "./AgentFollowUpModal.svelte";
  import { openAgentInspectModal } from "./AgentInspectModal.svelte";
  import SessionDiffStat from "./SessionDiffStat.svelte";
  import SessionOwnershipBar from "./SessionOwnershipBar.svelte";
  import SessionPendingActionButtons from "./SessionPendingActionButtons.svelte";

  interface Props {
    ag: AgentSession;
    owner?: SessionOwnerSummary;
    deviceIPMap?: Record<string, string>;
    resolvedPlatform?: string;
    layout?: "board" | "drawer";
    attachOpen?: boolean;
    respondBusy?: boolean;
    onToggleAttach?: () => void;
    onRespond?: (payload: Omit<RespondPayload, "action_id">) => void;
    onRefresh: () => Promise<void>;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
  }

  let {
    ag,
    owner,
    deviceIPMap = {},
    resolvedPlatform = "",
    layout = "board",
    attachOpen = false,
    respondBusy = false,
    onToggleAttach,
    onRespond,
    onRefresh,
    onAskInChat,
  }: Props = $props();

  const sid = $derived(ag.session_id);
  const pending = $derived(ag.pending_action || {});
  const pendingText = $derived([pending.tool, pending.detail].filter(Boolean).join(": "));
  const repoLabel = $derived(formatRepoLabel(ag));
  const waitStr = $derived(ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : "");
  const isWait = $derived(Boolean(ag.live && (ag.state === "waiting_permission" || ag.state === "waiting_question")));
  const isClosed = $derived(!ag.live || ag.state === "closed" || ag.state === "exited");
  const canControl = $derived(canControlSession(ag, appStore.isAdmin, appStore.caller?.name));
  const caps = $derived(sessionCaps(ag));
  const idleFU = $derived(caps.follow_up_idle);
  const summaryText = $derived(formatLiveProgressSummary(ag.live_progress) || ag.title || ag.summary || ag.last_assistant || "");
  const showCallout = $derived(Boolean(isWait || (ag.live && ag.state === "waiting_process") || pendingText));
  const waitLabel = $derived(waitStr ? `${ag.state} (${waitStr})` : ag.state);
  const remoteApproveOK = $derived(isWait && canRemoteApproveAgent(ag));
  const fallbackLinks = $derived((ag.fallback_links || []).filter((l) => Boolean(l.url && l.label)));
  const effectivePlatform = $derived(String(resolvedPlatform || detectClientPlatform()).trim().toLowerCase());
  const linkInfo = $derived(resolveSessionDeepLink(ag, deviceIPMap, { platform: effectivePlatform }));
  const hasDirectRexApp = $derived(Boolean(linkInfo.appUrl && (linkInfo.platform === "android" || linkInfo.platform === "ios" || linkInfo.platform === "macos")));
  const hasSecondaryAttach = $derived(Boolean(!isClosed && linkInfo.kind === "web" && linkInfo.rexTarget && onToggleAttach));
</script>

{#snippet attachBox(link: ResolvedSessionDeepLink)}
  {@const rex = link.rexTarget}
  <div class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0">
    <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words">{link.hint}</div>
    {#if rex}
      <div class="font-mono text-xs mt-1 min-w-0 wrap-anywhere break-words">
        {hostPrefixForPlatform(link.platform)}: {rex.host || "-"}{rex.session
          ? ` · session: ${rex.session}`
          : ""}{rex.block ? ` · block: ${rex.block}` : ""}
      </div>
    {/if}
    <pre
      class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-[10px] whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-1"
    >{link.copyText}</pre>
    <div class="flex flex-wrap items-center gap-[6px] mt-1">
      {#if link.appUrl}
        <a
          href={link.appUrl}
          class="btn btn-sm btn-primary"
          title={link.hint}
          onclick={(ev) => {
            ev.stopPropagation();
            openRexAppNotice(link);
          }}
        >
          {link.appLabel || "Open ↗"}
        </a>
      {/if}
      {#if rex?.session}
        <CopyButton text={rex.session} label="Copy Session" className="btn btn-sm" />
      {/if}
      <CopyButton
        text={link.copyText}
        label="Copy SSH"
        className={link.appUrl ? "btn btn-sm" : "btn btn-sm btn-primary"}
      />
      {#if link.url}
        <a href={link.url} class="btn btn-sm" onclick={(ev) => ev.stopPropagation()}>
          ssh:// ↗
        </a>
      {/if}
    </div>
  </div>
{/snippet}

<article
  class={`flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border shadow-btn shrink-0 min-w-0 overflow-hidden transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong ${layout === "drawer" ? "bg-bg" : "bg-surface"} ${isWait ? "border-warn" : "border-border-subtle"}`}
  data-session-id={sid}
  tabindex="-1"
>
  <button
    type="button"
    class="w-full min-w-0 max-w-full text-left flex flex-col gap-1.5 border-0 bg-transparent p-0 cursor-pointer"
    onclick={() => void openAgentInspectModal(sid, onRefresh)}
  >
    <div class="flex items-start justify-between gap-2 min-w-0 w-full">
      <div class="flex items-center gap-1.5 min-w-0">
        <span class={`${sessionStatusDotClass(ag)} flex-none`}></span>
        <strong class="text-[13px] leading-[1.3] min-w-0 wrap-anywhere break-words">{ag.name || ag.title || sid}</strong>
      </div>
      <div class="flex items-center gap-1.5 flex-none">
        <SessionDiffStat stat={ag.git_diff_stat} />
        <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" className="flex-none" />
      </div>
    </div>
    <div class="flex flex-wrap gap-1 w-full min-w-0 text-[11.5px] text-text-soft wrap-anywhere break-words font-mono">
      <span>{ag.device || ""}</span>
      {#if repoLabel}
        <span>{`· ${repoLabel}`}</span>
      {/if}
      {#if layout === "drawer"}
        <span>{`· ${sessionMetaAgeText(ag)}`}</span>
      {/if}
    </div>
    {#if summaryText}
      <div class="w-full min-w-0 text-xs text-text-muted line-clamp-2 wrap-anywhere break-words">{summaryText}</div>
    {/if}
    {#if showCallout}
      <div class="w-full min-w-0 max-w-full px-2 py-[5px] rounded-[6px] bg-warn-bg text-warn-text text-[11.5px] leading-[1.35] wrap-anywhere break-words font-mono flex flex-wrap gap-x-1">
        <span>{waitLabel}</span>
        {#if pendingText}
          <span aria-hidden="true">—</span>
          <span>{pendingText}</span>
        {/if}
      </div>
    {/if}
  </button>

  {#if ag.external_links && ag.external_links.length > 0}
    <ExternalLinkChips links={ag.external_links} compact={true} max={3} />
  {/if}

  {#if appStore.isAdmin}
    <SessionOwnershipBar
      sessionId={sid}
      sessionName={ag.name || ag.title || ""}
      {owner}
      {isClosed}
      onOwnerChanged={onRefresh}
    />
  {/if}

  {#if remoteApproveOK && canControl && onRespond}
    <div class="flex flex-wrap items-center gap-1.5 max-md:[&_.btn]:min-h-[38px]">
      <SessionPendingActionButtons
        {ag}
        busy={respondBusy}
        stopPropagation={true}
        optionClassName="max-w-full whitespace-normal text-left wrap-anywhere"
        {onRespond}
      />
      {#if ag.state === "waiting_question"}
        <button
          type="button"
          class="btn btn-sm"
          disabled={respondBusy}
          onclick={(ev) => {
            ev.stopPropagation();
            void openAgentInspectModal(sid, onRefresh);
          }}
        >
          Answer…
        </button>
      {/if}
    </div>
  {:else if isWait && fallbackLinks.length > 0}
    <div class="flex flex-wrap items-center gap-1.5 max-md:[&_.btn]:min-h-[38px]">
      {#each fallbackLinks as fl}
        <a
          href={fl.url}
          target="_blank"
          rel="noopener noreferrer"
          class="btn btn-sm btn-primary"
          onclick={(ev) => ev.stopPropagation()}
        >
          {fl.label} ↗
        </a>
      {/each}
    </div>
  {/if}

  <div class="flex flex-wrap items-center justify-between gap-1.5 pt-1 border-t border-border mt-0.5 max-md:[&_.btn]:min-h-[38px]">
    {#if layout === "board"}
      <div class="flex flex-wrap items-center gap-1.5">
        <span class="text-xs text-text-soft">{relTime(ag.updated_at)}</span>
        {#if idleFU?.ok}
          <Badge text={`idle:${idleFU.via || "ok"}`} variant="ok" />
        {:else}
          <Badge text="no idle FU" variant="neutral" />
        {/if}
      </div>
    {/if}
    <div class="flex flex-wrap items-center gap-1.5">
      {#if linkInfo.kind === "web" && linkInfo.url}
        <a
          href={linkInfo.url}
          target="_blank"
          rel="noopener noreferrer"
          class={`btn btn-sm${isWait && !remoteApproveOK ? " btn-primary" : ""}`}
          title={linkInfo.hint}
          onclick={(ev) => {
            ev.stopPropagation();

            if (linkInfo.copyText && linkInfo.url === "https://antigravity.google.com") {
              void appStore.copyText(linkInfo.copyText);
            }
          }}
        >
          {linkInfo.label}
        </a>
        {#if hasSecondaryAttach && onToggleAttach}
          <button
            type="button"
            class={`btn btn-sm${attachOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`}
            aria-expanded={attachOpen}
            title="Show Rex and SSH attach details"
            onclick={(ev) => {
              ev.stopPropagation();
              onToggleAttach();
            }}
          >
            Rex / SSH
          </button>
        {/if}
      {:else if !isClosed}
        {#if hasDirectRexApp}
          <a
            href={linkInfo.appUrl}
            class="btn btn-sm"
            title={linkInfo.hint}
            onclick={(ev) => {
              ev.stopPropagation();
              openRexAppNotice(linkInfo);
            }}
          >
            {linkInfo.appLabel || linkInfo.label}
          </a>
        {:else if onToggleAttach}
          <button
            type="button"
            class={`btn btn-sm${attachOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`}
            aria-expanded={attachOpen}
            title={linkInfo.hint}
            onclick={(ev) => {
              ev.stopPropagation();
              onToggleAttach();
            }}
          >
            {linkInfo.label}
          </button>
        {/if}
      {/if}
      <button
        type="button"
        class="btn btn-sm"
        onclick={(ev) => {
          ev.stopPropagation();
          openFollowUpModal(ag, () => void onRefresh());
        }}
      >
        Follow-Up
      </button>
      {#if onAskInChat}
        <button
          type="button"
          class="btn btn-sm btn-primary"
          onclick={(ev) => {
            ev.stopPropagation();
            void onAskInChat(ag);
          }}
        >
          Ask in Chat
        </button>
      {/if}
      {#if canControl && !isClosed}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={(ev) => {
            ev.stopPropagation();
            void closeSession(ag, onRefresh);
          }}
        >
          Close
        </button>
      {/if}
    </div>
  </div>

  {#if attachOpen}
    {@render attachBox(linkInfo)}
  {/if}
</article>
