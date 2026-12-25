<script lang="ts">
  import {
    canRemoteApproveAgent,
    parseQuestionOptions,
    type RespondPayload,
    sessionCaps,
  } from "../../lib/agents";
  import type { AgentSession } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    ag: AgentSession;
    busy?: boolean;
    stopPropagation?: boolean;
    showFallbackBadge?: boolean;
    optionClassName?: string;
    onRespond: (payload: Omit<RespondPayload, "action_id">) => void;
  }

  let {
    ag,
    busy = false,
    stopPropagation = false,
    showFallbackBadge = false,
    optionClassName = "",
    onRespond,
  }: Props = $props();

  const caps = $derived(sessionCaps(ag));
  const isWait = $derived(ag.state === "waiting_permission" || ag.state === "waiting_question");
  const remoteApproveOK = $derived(isWait && canRemoteApproveAgent(ag));
  const fallbackLinks = $derived((ag.fallback_links || []).filter((l) => Boolean(l.url && l.label)));

  const questionOptions = $derived(
    remoteApproveOK && ag.state === "waiting_question"
      ? parseQuestionOptions(ag.pending_action?.options)
      : []
  );

  function trigger(ev: MouseEvent, payload: Omit<RespondPayload, "action_id">) {
    if (stopPropagation) {
      ev.stopPropagation();
    }

    onRespond(payload);
  }
</script>

{#if remoteApproveOK && ag.state === "waiting_permission"}
  <button
    type="button"
    class="btn btn-sm btn-primary"
    disabled={busy}
    onclick={(ev) => trigger(ev, { decision: "approve" })}
  >
    Approve
  </button>
  <button
    type="button"
    class="btn btn-sm btn-danger"
    disabled={busy}
    onclick={(ev) => trigger(ev, { decision: "deny" })}
  >
    Deny
  </button>
{:else if remoteApproveOK && ag.state === "waiting_question"}
  {#each questionOptions as opt, idx}
    <button
      type="button"
      class={`btn btn-sm btn-primary${optionClassName ? ` ${optionClassName}` : ""}`}
      disabled={busy}
      onclick={(ev) =>
        trigger(ev, {
          decision: "answer",
          option_index: idx + 1,
          answer: String(opt),
        })}
    >
      {String(opt)}
    </button>
  {/each}
{:else if showFallbackBadge && isWait}
  {#if fallbackLinks.length > 0}
    {#each fallbackLinks as fl}
      <a
        href={fl.url}
        target="_blank"
        rel="noopener noreferrer"
        class="btn btn-sm btn-primary"
        onclick={(ev) => {
          if (stopPropagation) {
            ev.stopPropagation();
          }
        }}
      >
        {fl.label} ↗
      </a>
    {/each}
  {:else}
    {@const uiHint = String(caps.remote_ui || "provider app").replace(/_/g, " ")}
    <Badge text={`Approve in ${uiHint}`} variant="neutral" />
  {/if}
{/if}
