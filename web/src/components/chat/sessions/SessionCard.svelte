<script lang="ts">
  import { closeSession, parseQuestionOptions } from "../../../lib/agents";
  import {
    formatFollowUpHint,
    type ResolvedSessionDeepLink,
    resolveSessionDeepLink,
    sessionMetaAgeText,
    sessionStatusDotClass,
  } from "../../../lib/chat/sessions";
  import {
    type ArtifactEntry,
    hostPrefixForPlatform,
    resizeReplyTextarea,
  } from "../../../lib/chat/sessionsDrawerHelpers";
  import { canRemoteApproveAgent, formatAttentionStateBadge, formatSessionLatestText } from "../../../lib/inbox";
  import { appStore } from "../../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import type { SessionOwnerSummary } from "../../../lib/triageTypes";
  import type { AgentSession } from "../../../lib/types";
  import { openAgentInspectModal } from "../../agents/AgentInspectModal.svelte";
  import CapErrorBanner from "../../agents/CapErrorBanner.svelte";
  import SessionDiffStat from "../../agents/SessionDiffStat.svelte";
  import Badge from "../../Badge.svelte";
  import CopyButton from "../../CopyButton.svelte";
  import ExternalLinkChips from "../../ui/ExternalLinkChips.svelte";
  import ChatMarkdown from "../ChatMarkdown.svelte";
  import SessionOwnershipBar from "./SessionOwnershipBar.svelte";

  interface Props {
    ag: AgentSession;
    owner?: SessionOwnerSummary;
    deviceIPMap: Record<string, string>;
    resolvedPlatform: string;
    attachOpen: boolean;
    detailsOpen: boolean;
    respondBusy: boolean;
    replyBusy: boolean;
    replyErr: Error | undefined;
    draftText: string;
    artLoading: boolean;
    artErr: Error | undefined;
    artEntry: ArtifactEntry | undefined;
    onToggleAttach: () => void;
    onToggleDetails: () => void;
    onOpenRexAppNotice: (linkInfo: ResolvedSessionDeepLink) => void;
    onRespond: (payload: {
      decision: "approve" | "deny" | "answer";
      option_index?: number;
      answer?: string;
    }) => void;
    onSetDraft: (val: string) => void;
    onSubmitQuestionAnswer: () => Promise<void>;
    onSubmitFollowUp: () => Promise<void>;
    onReadArtifact: (query: string, kind: "markdown" | "diff") => void;
    onRefresh: () => Promise<void>;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
  }

  let {
    ag,
    owner,
    deviceIPMap,
    resolvedPlatform,
    attachOpen,
    detailsOpen,
    respondBusy,
    replyBusy,
    replyErr,
    draftText,
    artLoading,
    artErr,
    artEntry,
    onToggleAttach,
    onToggleDetails,
    onOpenRexAppNotice,
    onRespond,
    onSetDraft,
    onSubmitQuestionAnswer,
    onSubmitFollowUp,
    onReadArtifact,
    onRefresh,
    onAskInChat,
  }: Props = $props();

  function initReplyTextarea(node: HTMLTextAreaElement, hasDraft: boolean) {
    if (hasDraft) {
      resizeReplyTextarea(node);
    }

    return {};
  }

  const sid = $derived(ag.session_id);
  const isWait = $derived(ag.state === "waiting_permission" || ag.state === "waiting_question");
  const isClosed = $derived(!ag.live || ag.state === "closed" || ag.state === "exited");
  const stBadge = $derived(formatAttentionStateBadge(ag.state));

  const repoLabel = $derived(
    ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : ag.cwd || "",
  );

  const preview = $derived(formatSessionLatestText(ag));
  const linkInfo = $derived(resolveSessionDeepLink(ag, deviceIPMap, { platform: resolvedPlatform }));
  const fuHint = $derived(formatFollowUpHint(ag));
  const remoteApproveOK = $derived(isWait && canRemoteApproveAgent(ag));

  const qOpts = $derived(
    remoteApproveOK && ag.state === "waiting_question"
      ? parseQuestionOptions(ag.pending_action?.options)
      : [],
  );

  const hasDirectRexApp = $derived(
    Boolean(
      linkInfo.appUrl &&
        (linkInfo.platform === "android" ||
          linkInfo.platform === "ios" ||
          linkInfo.platform === "macos"),
    ),
  );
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
            onOpenRexAppNotice(link);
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
        <a
          href={link.url}
          class="btn btn-sm"
          onclick={(ev) => ev.stopPropagation()}
        >
          ssh:// ↗
        </a>
      {/if}
    </div>
  </div>
{/snippet}

<article
  class={`border rounded-[10px] px-[11px] py-[9px] bg-bg flex flex-col gap-[5px] shrink-0 min-w-0 overflow-hidden ${isWait ? "border-warn" : "border-border-subtle"}`}
  data-session-id={sid}
  tabindex="-1"
>
  <div class="flex flex-wrap items-center gap-[6px] min-w-0">
    <div class="flex flex-[1_1_8rem] items-center gap-[6px] min-w-0">
      <span class={sessionStatusDotClass(ag)}></span>
      <strong class="min-w-0 font-semibold text-[13px] truncate">{ag.name || ag.title || sid}</strong>
    </div>
    <SessionDiffStat stat={ag.git_diff_stat} />
    <span class="flex-none text-[11px] text-text-soft">{sessionMetaAgeText(ag)}</span>
  </div>

  <div class="text-xs text-text-soft font-mono min-w-0 max-w-full wrap-anywhere break-words">
    <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" className="flex-none" />
    <span>{[ag.device, repoLabel].filter(Boolean).join(" · ")}</span>
    {#if isWait}
      <span> · <Badge text={stBadge.label} variant={stBadge.variant} /></span>
    {/if}
  </div>

  {#if ag.external_links && ag.external_links.length > 0}
    <ExternalLinkChips links={ag.external_links} compact={true} max={3} />
  {/if}

  <SessionOwnershipBar
    sessionId={sid}
    sessionName={ag.name || ag.title || ""}
    {owner}
    {isClosed}
    onOwnerChanged={onRefresh}
  />

  {#if preview}
    <div class="text-text line-clamp-2 min-w-0 max-w-full wrap-anywhere break-words text-xs">{preview}</div>
  {/if}

  <div class="flex flex-wrap items-center gap-[5px] max-[768px]:[&_.btn]:min-h-[38px]">
    {#if remoteApproveOK && ag.state === "waiting_permission"}
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={respondBusy}
        onclick={(ev) => {
          ev.stopPropagation();
          onRespond({ decision: "approve" });
        }}
      >
        Approve
      </button>
      <button
        type="button"
        class="btn btn-sm btn-danger"
        disabled={respondBusy}
        onclick={(ev) => {
          ev.stopPropagation();
          onRespond({ decision: "deny" });
        }}
      >
        Deny
      </button>
    {:else if remoteApproveOK && ag.state === "waiting_question"}
      {#each qOpts as opt, idx}
        <button
          type="button"
          class="btn btn-sm btn-primary max-w-full whitespace-normal text-left wrap-anywhere"
          disabled={respondBusy}
          onclick={(ev) => {
            ev.stopPropagation();
            onRespond({
              decision: "answer",
              option_index: idx + 1,
              answer: String(opt),
            });
          }}
        >
          {String(opt)}
        </button>
      {/each}
    {/if}

    {#if linkInfo.kind === "web" && linkInfo.url}
      <a
        href={linkInfo.url}
        target="_blank"
        rel="noopener noreferrer"
        class={`btn btn-sm${isWait && !remoteApproveOK ? " btn-primary" : ""}`}
        title={linkInfo.hint}
        onclick={(ev) => {
          ev.stopPropagation();

          if (linkInfo.copyText && linkInfo.url === "https://antigravity.google.com" && !linkInfo.rexTarget) {
            void appStore.copyText(linkInfo.copyText);
          }
        }}
      >
        {linkInfo.label}
      </a>
    {:else if !isClosed}
      {#if hasDirectRexApp}
        <a
          href={linkInfo.appUrl}
          class="btn btn-sm"
          title={linkInfo.hint}
          onclick={(ev) => {
            ev.stopPropagation();
            onOpenRexAppNotice(linkInfo);
          }}
        >
          {linkInfo.appLabel || linkInfo.label}
        </a>
      {:else}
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
      class={`btn btn-sm${detailsOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`}
      aria-expanded={detailsOpen}
      onclick={(ev) => {
        ev.stopPropagation();
        onToggleDetails();
      }}
    >
      {detailsOpen ? "Details ▴" : "Details ▾"}
    </button>
  </div>

  {#if remoteApproveOK && ag.state === "waiting_question"}
    <form
      class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0"
      onsubmit={(ev) => {
        ev.preventDefault();
        void onSubmitQuestionAnswer();
      }}
    >
      <div class="flex flex-col items-stretch gap-[6px] w-full min-w-0">
        <textarea
          rows={2}
          class="w-full min-w-0 min-h-[54px] max-h-[140px] px-[11px] py-2 font-sans text-[13px] leading-[1.45] rounded-[9px] resize-y overflow-y-auto box-border max-[768px]:text-[16px] max-[768px]:leading-[1.4] max-[768px]:min-h-[62px] max-[768px]:px-3 max-[768px]:py-[10px]"
          value={draftText}
          disabled={replyBusy}
          placeholder="Type answer…"
          aria-label="Answer question"
          use:initReplyTextarea={Boolean(draftText)}
          onclick={(ev) => ev.stopPropagation()}
          oninput={(ev) => {
            const ta = ev.currentTarget;
            onSetDraft(ta.value);
            resizeReplyTextarea(ta);
          }}
          onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void onSubmitQuestionAnswer())}
        ></textarea>
        <div class="flex items-center justify-between gap-2 min-w-0">
          <button
            type="submit"
            class="btn btn-sm btn-primary flex-none ml-auto min-h-[30px] px-3 py-[5px] max-[768px]:min-h-10 max-[768px]:px-4 max-[768px]:py-2 max-[768px]:text-[13.5px]"
            disabled={replyBusy}
          >
            Send
          </button>
        </div>
      </div>
      <div></div>
    </form>
  {:else if !isWait && fuHint.canReply}
    <form
      class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0"
      onsubmit={(ev) => {
        ev.preventDefault();
        void onSubmitFollowUp();
      }}
    >
      <div class="flex flex-col items-stretch gap-[6px] w-full min-w-0">
        <textarea
          rows={2}
          class="w-full min-w-0 min-h-[54px] max-h-[140px] px-[11px] py-2 font-sans text-[13px] leading-[1.45] rounded-[9px] resize-y overflow-y-auto box-border max-[768px]:text-[16px] max-[768px]:leading-[1.4] max-[768px]:min-h-[62px] max-[768px]:px-3 max-[768px]:py-[10px]"
          value={draftText}
          disabled={replyBusy}
          placeholder="Reply to session…"
          aria-label={`Follow-up prompt for ${ag.name || sid}`}
          use:initReplyTextarea={Boolean(draftText)}
          onclick={(ev) => ev.stopPropagation()}
          oninput={(ev) => {
            const ta = ev.currentTarget;
            onSetDraft(ta.value);
            resizeReplyTextarea(ta);
          }}
          onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void onSubmitFollowUp())}
        ></textarea>
        <div class="flex items-center justify-between gap-2 min-w-0">
          {#if fuHint.modeLabel}
            <span class="min-w-0 truncate text-[11px] text-text-soft" title={fuHint.modeLabel}>
              {fuHint.modeLabel}
            </span>
          {/if}
          <button
            type="submit"
            class="btn btn-sm btn-primary flex-none ml-auto min-h-[30px] px-3 py-[5px] max-[768px]:min-h-10 max-[768px]:px-4 max-[768px]:py-2 max-[768px]:text-[13.5px]"
            disabled={replyBusy}
          >
            Send
          </button>
        </div>
      </div>
      <div>
        {#if replyErr}
          <CapErrorBanner error={replyErr} />
        {/if}
      </div>
    </form>
  {/if}

  {#if attachOpen}
    {@render attachBox(linkInfo)}
  {/if}

  {#if detailsOpen}
    {@const lastText = ag.last_digest?.final_assistant || ""}
    <div class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0">
      {#if !isClosed && (linkInfo.rexTarget || linkInfo.kind === "terminal")}
        {@render attachBox(linkInfo)}
      {/if}

      {#if lastText}
        <div class="min-w-0 max-w-full px-[11px] py-[9px] rounded-[8px] border border-border-subtle bg-surface text-[13px] leading-[1.5] wrap-anywhere [&_.chat-h1]:text-[15px] [&_.chat-h2]:text-[14px] [&_.chat-h3]:text-[13px] [&_.chat-h4]:text-[13px] [&_.chat-h5]:text-[13px] [&_.chat-h6]:text-[13px] [&_.chat-code-wrap_.code-block]:text-[11.5px] [&_.chat-code-wrap_.code-block]:px-[10px] [&_.chat-code-wrap_.code-block]:py-2 max-[768px]:px-3 max-[768px]:py-[10px] max-[768px]:text-[13.5px] max-[768px]:leading-[1.55] mt-1">
          <ChatMarkdown content={lastText} />
        </div>
      {/if}

      <div class="flex flex-wrap items-center gap-[6px] mt-1">
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onReadArtifact("kind=transcript&final_only=1", "markdown")}
        >
          Final Reply
        </button>
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onReadArtifact("kind=git_diff", "diff")}
        >
          Git Diff
        </button>
        {#if onAskInChat}
          <button
            type="button"
            class="btn btn-sm btn-primary"
            onclick={() => void onAskInChat(ag)}
          >
            Ask in Chat
          </button>
        {/if}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => void openAgentInspectModal(sid, onRefresh)}
        >
          Inspect
        </button>
        {#if !isClosed}
          <button
            type="button"
            class="btn btn-sm btn-danger"
            onclick={() => void closeSession(ag, onRefresh)}
          >
            Close
          </button>
        {/if}
      </div>

      <div class="mt-1">
        {#if artLoading}
          <div class="text-xs text-text-soft">Reading from node…</div>
        {:else if artErr}
          <CapErrorBanner error={artErr} />
        {:else if artEntry}
          {#if artEntry.kind === "markdown"}
            <div class="min-w-0 max-w-full px-[11px] py-[9px] rounded-[8px] border border-border-subtle bg-surface text-[13px] leading-[1.5] wrap-anywhere [&_.chat-h1]:text-[15px] [&_.chat-h2]:text-[14px] [&_.chat-h3]:text-[13px] [&_.chat-h4]:text-[13px] [&_.chat-h5]:text-[13px] [&_.chat-h6]:text-[13px] [&_.chat-code-wrap_.code-block]:text-[11.5px] [&_.chat-code-wrap_.code-block]:px-[10px] [&_.chat-code-wrap_.code-block]:py-2 max-[768px]:px-3 max-[768px]:py-[10px] max-[768px]:text-[13.5px] max-[768px]:leading-[1.55]">
              <ChatMarkdown content={artEntry.text} />
            </div>
          {:else}
            <pre
              class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-[10px] whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0"
            >{artEntry.text}</pre>
          {/if}
        {/if}
      </div>
    </div>
  {/if}
</article>
