<script lang="ts">
  import {
    AGENT_NOTIFY_OPTIONS,
    SETTINGS_DETAILS_CLS,
    SETTINGS_GRID_CLS,
    type SettingsDraft,
  } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Field from "../../Field.svelte";
  import SettingsToggleCard from "./SettingsToggleCard.svelte";
  import { syncDiscordChannelsAction, testDiscordAlertAction } from "./settingsActions";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
    onNavigateTo: (hash: string) => void;
    onSubmit?: () => void;
  }

  let { active, draft = $bindable(), onNavigateTo, onSubmit }: Props = $props();

  let syncingDiscord = $state(false);

  function toggleNotifyState(value: string, checked: boolean) {
    const cur = draft.events.proactive.agent_notify_states;

    draft.events.proactive.agent_notify_states = checked
      ? cur.includes(value)
        ? cur
        : [...cur, value]
      : cur.filter((s) => s !== value);
  }

  async function syncDiscordChannels() {
    syncingDiscord = true;

    try {
      await syncDiscordChannelsAction(draft);
    } finally {
      syncingDiscord = false;
    }
  }
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Deep Links</h4>
    <Field label="Fleet Console Base URL (shared by Discord Bot & Webhooks)">
      {#snippet children(id)}
        <input {id} type="text" placeholder="https://fleet.example.com" bind:value={draft.sharedBaseUrl} />
      {/snippet}
    </Field>
  </section>

  <SettingsToggleCard
    title="Events & Smart Alerting"
    description="Smart event routing from Event Bus (#events log always stays on)"
    bind:checked={draft.events.enabled}
  >
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Default Discord Notification Policy">
        {#snippet children(id)}
          <select {id} bind:value={draft.events.alerting.default_policy.discord_ping}>
            <option value="opt_in">Opt-in only (Sacred — Notify Jobs &amp; critical only)</option>
            <option value="smart">Smart (System-1 LLM gate)</option>
            <option value="action_only">Actionable items only</option>
            <option value="urgent_only">Urgent alerts only</option>
            <option value="always">Always notify</option>
            <option value="never">Never notify (always flags: 4096)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Default Channel Mirroring">
        {#snippet children(id)}
          <select {id} bind:value={draft.events.alerting.default_policy.channel_notify}>
            <option value="smart">Smart (in-channel flags: 4096 gating)</option>
            <option value="silent">Silent (always flags: 4096)</option>
            <option value="loud">Loud in channel</option>
            <option value="off">Off (no channel mirror)</option>
          </select>
        {/snippet}
      </Field>
    </div>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.events.alerting.smart_ping_gate} />
      <span>Smart Ping Gate (use System-1 LLM when policy is Smart)</span>
    </label>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Quiet Hours Start (HH:MM)">
        {#snippet children(id)}<input {id} type="text" placeholder="23:00" bind:value={draft.events.quiet_hours_start} />{/snippet}
      </Field>
      <Field label="Quiet Hours End (HH:MM)">
        {#snippet children(id)}<input {id} type="text" placeholder="07:00" bind:value={draft.events.quiet_hours_end} />{/snippet}
      </Field>
      <Field label="Timezone (Local, UTC, IANA)">
        {#snippet children(id)}<input {id} type="text" placeholder="Local" bind:value={draft.events.timezone} />{/snippet}
      </Field>
      <Field label="Waiting Dwell Alert (mins)">
        {#snippet children(id)}<input {id} type="number" min="1" bind:value={draft.events.waiting_dwell_minutes} />{/snippet}
      </Field>
      <Field label="Escalation Cooldown (mins)">
        {#snippet children(id)}<input {id} type="number" min="1" bind:value={draft.events.escalation_cooldown_minutes} />{/snippet}
      </Field>
    </div>
    <Field
      label="Agent Transition Notifications"
      hint="Actionable states for proactive triage and default watches. Explicit per-session watches override this list."
    >
      {#snippet children(_id)}
        <div class={SETTINGS_GRID_CLS}>
          {#each AGENT_NOTIFY_OPTIONS as opt (opt.value)}
            <label class="flex items-center gap-2 text-[13px]">
              <input
                type="checkbox"
                data-agent-notify-state={opt.value}
                checked={draft.events.proactive.agent_notify_states.includes(opt.value)}
                onchange={(ev) => toggleNotifyState(opt.value, ev.currentTarget.checked)}
              />
              <span>{opt.label}</span>
            </label>
          {/each}
        </div>
      {/snippet}
    </Field>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#agent/triage/digests")}>
        Open Triage Queue →
      </button>
    </div>
  </SettingsToggleCard>

  <SettingsToggleCard
    title="Discord Bot (Two-Way Sync & Approvals)"
    description="Interactive 1-to-1 channel mirroring & Approve / Deny buttons"
    bind:checked={draft.discord.enabled}
  >
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.discord.auto_sync_channels} />
      <span>Auto-manage Discord channels under category (requires Manage Channels)</span>
    </label>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.discord.allow_approvals} />
      <span>Allow interactive Approve / Deny buttons in Discord</span>
    </label>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.discord.auto_approve} />
      <span>Auto-approve Discord turns (bypass HITL for Discord messages)</span>
    </label>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.discord.mirror_web_turns} />
      <span>Mirror Fleet Console &amp; timer turns to Discord (keeps history synced)</span>
    </label>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.discord.silent_web_mirrors} />
      <span>Suppress notifications on Web mirrors (flags: 4096; notify in channel when async/done)</span>
    </label>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Bot Token 1Password Ref">
        {#snippet children(id)}<input {id} type="text" placeholder="op://Fleet-Agent/Discord/bot_token" bind:value={draft.discord.bot_token_op_ref} />{/snippet}
      </Field>
      <Field label="Authorized Discord User ID">
        {#snippet children(id)}<input {id} type="text" placeholder="18-digit Discord User ID" bind:value={draft.discord.authorized_user_id} />{/snippet}
      </Field>
      <Field label="Discord Server ID (optional if 1 server)">
        {#snippet children(id)}<input {id} type="text" placeholder="Auto-detected if in 1 server" bind:value={draft.discord.guild_id} />{/snippet}
      </Field>
      <Field label="Category Name">
        {#snippet children(id)}<input {id} type="text" placeholder="Fleet Assistant" bind:value={draft.discord.category_name} />{/snippet}
      </Field>
      <Field label="Async Done Ping Threshold (sec)">
        {#snippet children(id)}<input {id} type="number" min="5" max="3600" bind:value={draft.discord.async_ping_min_seconds} />{/snippet}
      </Field>
    </div>
    <details class={SETTINGS_DETAILS_CLS} data-details-key="discChannels">
      <summary>1-to-1 Channel Map (JSON override)</summary>
      <div class="mt-2">
        <Field label="Channel Map">
          {#snippet children(id)}
            <textarea
              {id}
              data-json-field="discChannelsJson"
              rows="4"
              class="font-mono text-xs"
              placeholder={`{"general":"123456789012345678"}`}
              bind:value={draft.discChannelsJson}
              onkeydown={(ev) => onSubmit && handleTextareaSubmitKeydown(ev, onSubmit)}
            ></textarea>
          {/snippet}
        </Field>
      </div>
    </details>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" disabled={syncingDiscord} onclick={() => void syncDiscordChannels()}>
        {syncingDiscord ? "Syncing…" : "Sync Discord Channels"}
      </button>
    </div>
  </SettingsToggleCard>

  <SettingsToggleCard
    title="Discord Webhooks (Read-Only Fallback)"
    description="Optional if Two-Way Discord Bot is enabled above"
    bind:checked={draft.notifications.enabled}
  >
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.notifications.notify_approvals} />
      <span>Notify immediately on pending HITL approvals</span>
    </label>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Discord Webhook 1Password Ref">
        {#snippet children(id)}<input {id} type="text" placeholder="op://Fleet-Agent/Discord/webhook" bind:value={draft.notifications.discord_webhook_op_ref} />{/snippet}
      </Field>
      <Field label="Minimum Outbox Priority">
        {#snippet children(id)}
          <select {id} bind:value={draft.notifications.min_priority}>
            <option value="low">low</option>
            <option value="normal">normal</option>
            <option value="urgent">urgent</option>
          </select>
        {/snippet}
      </Field>
    </div>
    <details class={SETTINGS_DETAILS_CLS} data-details-key="notifRefs">
      <summary>Per-Category / Channel Webhook Refs (optional JSON)</summary>
      <div class="mt-2">
        <Field label="Channel Webhook Refs">
          {#snippet children(id)}
            <textarea
              {id}
              data-json-field="notifChannelRefsJson"
              rows="3"
              class="font-mono text-xs"
              placeholder={`{"approvals":"op://Fleet-Agent/Discord-Approvals/webhook"}`}
              bind:value={draft.notifChannelRefsJson}
              onkeydown={(ev) => onSubmit && handleTextareaSubmitKeydown(ev, onSubmit)}
            ></textarea>
          {/snippet}
        </Field>
      </div>
    </details>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void testDiscordAlertAction()}>
        Test Discord Alert
      </button>
    </div>
  </SettingsToggleCard>
</div>
