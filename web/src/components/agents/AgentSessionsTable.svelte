<script lang="ts">
  import {
    agentStateVariant,
    canControlSession,
    closeSession,
    formatRepoLabel,
    type RespondPayload,
    sessionCaps,
  } from "../../lib/agents";
  import { relTime } from "../../lib/api";
  import { resolveSessionDeepLink } from "../../lib/chat/sessionsDeepLink";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession } from "../../lib/types";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import { openFollowUpModal } from "./AgentFollowUpModal.svelte";
  import { openAgentInspectModal } from "./AgentInspectModal.svelte";
  import SessionDiffStat from "./SessionDiffStat.svelte";
  import SessionPendingActionButtons from "./SessionPendingActionButtons.svelte";

  interface Props {
    sessions: AgentSession[];
    deviceIPMap?: Record<string, string>;
    respondBusyByID: Record<string, boolean>;
    onRespond: (ag: AgentSession, payload: Omit<RespondPayload, "action_id">) => void;
    onRefresh: () => Promise<void>;
  }

  let { sessions, deviceIPMap = {}, respondBusyByID, onRespond, onRefresh }: Props = $props();

  const trClickableCls =
    "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5 cursor-pointer hover:[&_td]:bg-surface-alt";

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const tdActionsCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:text-left max-md:px-0 max-md:pt-2 max-md:pb-0.5 max-md:border-b-0 max-md:text-[12.5px] max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:mb-0.5";
</script>

<div class={TABLE_WRAP_CLS}>
  <table class={TABLE_CLS}>
    <thead class={THEAD_CLS}>
      <tr>
        <th class={TABLE_TH_CLS}>Session</th>
        <th class={TABLE_TH_CLS}>State</th>
        <th class={TABLE_TH_CLS}>Follow-Up Idle</th>
        <th class={TABLE_TH_CLS}>Updated</th>
        <th class={TABLE_TH_CLS}>Actions</th>
      </tr>
    </thead>
    <tbody class={TBODY_CLS}>
      {#each sessions as ag (ag.session_id)}
        {@const repoLabel = formatRepoLabel(ag, "-")}
        {@const idleFU = sessionCaps(ag).follow_up_idle}
        {@const linkInfo = resolveSessionDeepLink(ag, deviceIPMap)}
        {@const canControl = canControlSession(ag, appStore.isAdmin, appStore.caller?.name)}
        {@const isClosed = !ag.live || ag.state === "closed" || ag.state === "exited"}
        {@const respondBusy = Boolean(respondBusyByID[ag.session_id])}
        <tr
          class={trClickableCls}
          tabindex="0"
          onclick={() => void openAgentInspectModal(ag.session_id, onRefresh)}
          onkeydown={(ev) => {
            if (ev.key === "Enter" || ev.key === " ") {
              ev.preventDefault();
              void openAgentInspectModal(ag.session_id, onRefresh);
            }
          }}
        >
          <td data-label="Session" class={tdPrimaryCls}>
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-semibold">{ag.name || ag.session_id}</span>
              <SessionDiffStat stat={ag.git_diff_stat} />
            </div>
            <div class="text-xs text-text-soft font-mono">
              {`${ag.device || ""} · ${ag.harness || ""}:${ag.backend || "rex"} · ${repoLabel}`}
            </div>
            {#if ag.external_links && ag.external_links.length > 0}
              <div class="mt-1">
                <ExternalLinkChips links={ag.external_links} compact={true} max={3} />
              </div>
            {/if}
          </td>
          <td data-label="State" class={TABLE_TD_CLS}>
            <Badge text={ag.state} variant={agentStateVariant(ag.state, ag.live)} />
          </td>
          <td data-label="Follow-Up Idle" class={TABLE_TD_CLS}>
            {#if idleFU?.ok}
              <Badge text={idleFU.via || "ok"} variant="ok" />
            {:else}
              <Badge text="no" variant="neutral" />
            {/if}
          </td>
          <td data-label="Updated" class={`${TABLE_TD_CLS} text-xs text-text-soft`}>{relTime(ag.updated_at)}</td>
          <td data-label="Actions" class={tdActionsCls}>
            <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
              {#if canControl && ag.live && ag.state === "waiting_permission"}
                <SessionPendingActionButtons
                  {ag}
                  busy={respondBusy}
                  stopPropagation={true}
                  onRespond={(payload) => onRespond(ag, payload)}
                />
              {/if}
              {#if linkInfo.kind === "web" && linkInfo.url}
                <a
                  href={linkInfo.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  class="btn btn-sm"
                  title={linkInfo.hint}
                  onclick={(ev) => ev.stopPropagation()}
                >
                  {linkInfo.label}
                </a>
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
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>
