<script lang="ts">
  import { untrack } from "svelte";
  import { capabilityBadgeItems, type FollowUpResponse, sessionCaps } from "../../lib/agents";
  import { api } from "../../lib/api";
  import { isString } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import type { AgentSession } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";

  interface Props {
    target: AgentSession | string;
    initialMessage?: string;
    sessionObj?: AgentSession | null;
    onSent?: (res: FollowUpResponse) => void;
  }

  let { target, initialMessage = "", sessionObj = null, onSent }: Props = $props();

  const sid = $derived(isString(target) ? target : target.session_id);
  const label = $derived(isString(target) ? target : target.name || target.session_id);
  const caps = $derived(sessionObj ? sessionCaps(sessionObj) : null);
  const capBadges = $derived(caps && Object.keys(caps).length > 0 ? capabilityBadgeItems(caps) : []);

  let mode = $state("auto");

  let message = $state(untrack(() => initialMessage));

  let sending = $state(false);
  let deliveredMsg = $state("");
  let errorVal = $state<unknown>(null);

  function handleMessageInput() {
    appStore.editing = Boolean(message.trim());
  }

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (sending) {
      return;
    }

    const trimmed = message.trim();

    if (!trimmed) {
      appStore.toast("Follow-up message is required", "warn");

      return;
    }

    const modal = appStore.activeModal;

    if (modal) {
      modal.busy = true;
    }

    sending = true;
    deliveredMsg = "";
    errorVal = null;

    try {
      const res = await api<FollowUpResponse>("POST", `/v1/sessions/${encodeURIComponent(sid)}/follow-up`, {
        message: trimmed,
        mode,
      });

      message = "";
      appStore.editing = false;
      deliveredMsg = `Delivered to ${res.session_id} via ${res.via} (mode=${res.mode})`;
      appStore.toast(`Follow-up delivered via ${res.via}`, "ok");
      onSent?.(res);
    } catch (err) {
      errorVal = err;
      appStore.toast(err instanceof Error ? err.message : "Failed to send follow-up", "warn");
    } finally {
      if (modal) {
        modal.busy = false;
      }

      sending = false;
    }
  }
</script>

<form class="grid gap-3 min-w-0" onsubmit={handleSubmit}>
  {#if capBadges.length > 0}
    <div class="flex flex-wrap items-center gap-1.5">
      {#each capBadges as item (item.label)}
        <Badge text={item.text} variant={item.variant} title={item.title} />
      {/each}
    </div>
  {/if}

  <Field label="Delivery Mode">
    {#snippet children(controlId)}
      <select id={controlId} aria-label="Delivery mode" disabled={sending} bind:value={mode}>
        <option value="auto">Auto (best supported path)</option>
        <option value="wake_idle">wake_idle (idle prompt)</option>
        <option value="queue_next">queue_next (while busy)</option>
        <option value="steer">steer (mid-turn)</option>
      </select>
    {/snippet}
  </Field>

  <Field label="Follow-Up Prompt">
    {#snippet children(controlId)}
      <textarea
        id={controlId}
        rows={initialMessage ? 6 : 3}
        readonly={sending}
        placeholder={`Send follow-up instruction to ${label}…`}
        bind:value={message}
        oninput={handleMessageInput}
        onkeydown={handleFormTextareaKeydown}
      ></textarea>
    {/snippet}
  </Field>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="submit" class="btn btn-primary" disabled={sending}>{sending ? "Sending…" : "Send Follow-Up"}</button>
  </div>

  {#if deliveredMsg}
    <div
      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-ok-bg text-ok-text"
    >
      {deliveredMsg}
    </div>
  {/if}
  {#if errorVal}
    <CapErrorBanner error={errorVal} />
  {/if}
</form>
