<script lang="ts">
  import {
    AGENT_NOTIFY_OPTIONS,
    SETTINGS_DETAILS_CLS,
    SETTINGS_GRID_CLS,
    type SettingsDraft,
  } from "../../../lib/chat/settings";
  import { readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import {
    deletePushSubscriptionById,
    isIOSNonStandalone,
    isWebPushSupported,
    listPushSubscriptions,
    type PushSubscriptionView,
  } from "../../../lib/stores/appPush";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Field from "../../Field.svelte";
  import SettingsToggleCard from "./SettingsToggleCard.svelte";
  import { syncDiscordChannelsAction, testPushAlertAction } from "./settingsActions";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
    onNavigateTo: (hash: string) => void;
    onSubmit?: () => void;
  }

  let { active, draft = $bindable(), onNavigateTo, onSubmit }: Props = $props();

  let syncingDiscord = $state(false);
  let pushSubs = $state<PushSubscriptionView[]>([]);
  let loadingSubs = $state(false);
  let subsError = $state("");
  let togglingPush = $state(false);

  const pushSupported = isWebPushSupported();
  const iosNeedsInstall = isIOSNonStandalone();

  async function refreshPushSubs() {
    loadingSubs = true;
    subsError = "";

    try {
      const res = await listPushSubscriptions();
      pushSubs = Array.isArray(res.subscriptions) ? res.subscriptions : [];
    } catch (err) {
      subsError = readErrorMessage(err, "Failed loading push subscriptions");
    } finally {
      loadingSubs = false;
    }
  }

  $effect(() => {
    if (active) {
      void refreshPushSubs();
    }
  });

  function toggleNotifyState(value: string, checked: boolean) {
    const cur = draft.events.proactive.agent_notify_states;

    draft.events.proactive.agent_notify_states = checked
      ? cur.includes(value)
        ? cur
        : [...cur, value]
      : cur.filter((s) => s !== value);
  }

  async function toggleThisDevicePush() {
    togglingPush = true;

    try {
      await appStore.toggleAlerts();
      await refreshPushSubs();
    } finally {
      togglingPush = false;
    }
  }

  async function removePushSub(id: string) {
    try {
      await deletePushSubscriptionById(id);
      appStore.toast("Removed push device", "ok");
      await refreshPushSubs();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed removing push device"), "error");
    }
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
  <SettingsToggleCard
    title="Web Push Notifications (PWA)"
    description="End-to-end encrypted VAPID push alerts delivered directly to subscribed browsers and Home Screen PWAs"
    bind:checked={draft.notifications.enabled}
  >
    {#if iosNeedsInstall}
      <p class="m-0 text-xs text-warn">
        On iOS/iPadOS, add Fleet to your Home Screen first, then open it there to enable Web Push.
      </p>
    {:else if !pushSupported}
      <p class="m-0 text-xs text-text-muted">
        Web Push requires HTTPS (configure <code>fleet tls</code>) and a browser with PushManager support.
      </p>
    {/if}
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.notifications.notify_approvals} />
      <span>Notify immediately on pending HITL approvals</span>
    </label>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Minimum Outbox Priority">
        {#snippet children(id)}
          <select {id} bind:value={draft.notifications.min_priority}>
            <option value="low">low</option>
            <option value="normal">normal</option>
            <option value="urgent">urgent</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Async Done Notify Threshold (sec)">
        {#snippet children(id)}
          <input
            {id}
            type="number"
            min="5"
            max="3600"
            bind:value={draft.notifications.async_notify_min_seconds}
          />
        {/snippet}
      </Field>
      <Field label="Outbox Batch Window (min)">
        {#snippet children(id)}
          <input
            {id}
            type="number"
            min="0"
            max="60"
            title="Batch non-urgent outbox alerts into one push (0 = immediate; urgent alerts always send immediately)"
            bind:value={draft.notifications.outbox_batch_minutes}
          />
        {/snippet}
      </Field>
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={togglingPush}
        onclick={() => void toggleThisDevicePush()}
      >
        {appStore.webPushSubscribed ? "Disable on This Device" : "Enable on This Device"}
      </button>
      <button
        type="button"
        class="btn btn-sm"
        disabled={pushSubs.length === 0}
        onclick={() => void testPushAlertAction()}
      >
        Send Test Push
      </button>
      <button type="button" class="btn btn-sm" disabled={loadingSubs} onclick={() => void refreshPushSubs()}>
        {loadingSubs ? "Refreshing…" : "Refresh Devices"}
      </button>
    </div>
    <div class="flex flex-col gap-1.5 border-t border-border-subtle pt-2">
      <div class="text-xs font-semibold text-text-muted">
        Subscribed Devices ({pushSubs.length})
      </div>
      {#if subsError}
        <p class="m-0 text-xs text-danger">{subsError}</p>
      {:else if pushSubs.length === 0}
        <p class="m-0 text-xs text-text-muted">
          No devices subscribed yet. Click "Enable on This Device" over HTTPS.
        </p>
      {:else}
        <ul class="m-0 flex list-none flex-col gap-1.5 p-0">
          {#each pushSubs as sub (sub.id)}
            <li class="flex items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-2.5 py-1.5 text-xs">
              <div class="min-w-0 flex-1">
                <div class="truncate font-medium text-text">
                  {sub.label || sub.device_name || sub.endpoint_host || sub.id}
                </div>
                <div class="truncate text-text-muted">
                  {sub.endpoint_host}
                  {#if sub.last_success_at}
                    · last ok {sub.last_success_at}
                  {/if}
                  {#if sub.last_error}
                    · err: {sub.last_error}
                  {/if}
                </div>
              </div>
              <button type="button" class="btn btn-sm" onclick={() => void removePushSub(sub.id)}>
                Remove
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  </SettingsToggleCard>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Deep Links &amp; VAPID Subject</h4>
    <Field label="Fleet Console Base URL (used for Discord deep links and VAPID subject)">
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
      <Field label="Default Notification Policy">
        {#snippet children(id)}
          <select {id} bind:value={draft.events.alerting.default_policy.notify_mode}>
            <option value="opt_in">Opt-in only (Notify Jobs &amp; critical only)</option>
            <option value="smart">Smart (System-1 LLM gate)</option>
            <option value="action_only">Actionable items only</option>
            <option value="urgent_only">Urgent alerts only</option>
            <option value="always">Always notify</option>
            <option value="never">Never notify</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Default Channel Delivery">
        {#snippet children(id)}
          <select {id} bind:value={draft.events.alerting.default_policy.channel_notify}>
            <option value="smart">Smart (presence &amp; policy gated)</option>
            <option value="silent">Silent (no push alerts)</option>
            <option value="loud">Loud in channel</option>
            <option value="off">Off</option>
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
    title="Discord Bot Integration"
    description="Direct Discord chat, slash commands, channel sync, and approvals for Discord-originated turns"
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
</div>
