<script lang="ts">
  import { AGENT_NOTIFY_OPTIONS, type SettingsFormState } from "../../../lib/chat/settings";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";
  import { syncDiscordChannelsAction, testDiscordAlertAction } from "./settingsActions";

  interface Props {
    active: boolean;
    form: SettingsFormState;
    discChannelsDetailsOpen: boolean;
    notifChannelRefsDetailsOpen: boolean;
    discChannelsTextareaEl: HTMLTextAreaElement | null;
    notifRefsTextareaEl: HTMLTextAreaElement | null;
    onNavigateTo: (hash: string) => void;
    onSubmit?: () => void;
  }

  let {
    active,
    form = $bindable(),
    discChannelsDetailsOpen = $bindable(),
    notifChannelRefsDetailsOpen = $bindable(),
    discChannelsTextareaEl = $bindable(),
    notifRefsTextareaEl = $bindable(),
    onNavigateTo,
    onSubmit,
  }: Props = $props();

  let syncingDiscord = $state(false);

  async function syncDiscordChannels() {
    syncingDiscord = true;

    try {
      await syncDiscordChannelsAction(form);
    } finally {
      syncingDiscord = false;
    }
  }
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Deep Links</h4>
    <Field label="Fleet Console Base URL (shared by Discord Bot & Webhooks)">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder="https://fleet.example.com"
          bind:value={form.sharedBaseUrl}
        />
      {/snippet}
    </Field>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.evEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Events &amp; Smart Alerting</strong>
          <div class="text-xs text-text-soft">Smart event routing from Event Bus (#events log always stays on)</div>
        </div>
      </label>
      <Badge text={form.evEnabled ? "On" : "Off"} variant={form.evEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.evEnabled ? "" : " hidden"}`}>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Default Discord Ping Policy">
          {#snippet children(id)}
            <select {id} bind:value={form.evDefaultPing}>
              <option value="opt_in">Opt-in only (Sacred — Notify Jobs &amp; critical only)</option>
              <option value="smart">Smart (System-1 LLM gate)</option>
              <option value="action_only">Actionable items only</option>
              <option value="urgent_only">Urgent alerts only</option>
              <option value="always">Always ping</option>
              <option value="never">Never ping</option>
            </select>
          {/snippet}
        </Field>
        <Field label="Default Channel Mirrors">
          {#snippet children(id)}
            <select {id} bind:value={form.evDefaultChannelNotify}>
              <option value="smart">Smart (quiet mirrors when #pings fires)</option>
              <option value="silent">Silent mirrors</option>
              <option value="loud">Loud mirrors</option>
              <option value="off">Off (no channel mirror)</option>
            </select>
          {/snippet}
        </Field>
      </div>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.evSmartPingGate} />
        <span>Smart Ping Gate (use System-1 LLM when policy is Smart)</span>
      </label>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Quiet Hours Start (HH:MM)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="23:00" bind:value={form.evQuietStart} />
          {/snippet}
        </Field>
        <Field label="Quiet Hours End (HH:MM)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="07:00" bind:value={form.evQuietEnd} />
          {/snippet}
        </Field>
        <Field label="Timezone (Local, UTC, IANA)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Local" bind:value={form.evTimezone} />
          {/snippet}
        </Field>
        <Field label="Waiting Dwell Alert (mins)">
          {#snippet children(id)}
            <input {id} type="number" min="1" bind:value={form.evDwellMinutes} />
          {/snippet}
        </Field>
        <Field label="Escalation Cooldown (mins)">
          {#snippet children(id)}
            <input {id} type="number" min="1" bind:value={form.evCooldownMinutes} />
          {/snippet}
        </Field>
      </div>
      <Field
        label="Agent Transition Notifications"
        hint="Actionable states for proactive triage and default watches. Explicit per-session watches override this list."
      >
        {#snippet children(_id)}
          <div class="flex flex-col gap-1.5 min-w-0">
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              {#each AGENT_NOTIFY_OPTIONS as opt (opt.value)}
                <label class="flex items-center gap-2 text-[13px]">
                  <input
                    type="checkbox"
                    data-agent-notify-state={opt.value}
                    bind:checked={form.evAgentNotifyStates[opt.value]}
                  />
                  <span>{opt.label}</span>
                </label>
              {/each}
            </div>
          </div>
        {/snippet}
      </Field>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#inbox/notify")}>
          Manage Notify Jobs →
        </button>
      </div>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.discEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Discord Bot (Two-Way Sync &amp; Approvals)</strong>
          <div class="text-xs text-text-soft">Interactive 1-to-1 channel mirroring &amp; Approve / Deny buttons</div>
        </div>
      </label>
      <Badge text={form.discEnabled ? "On" : "Off"} variant={form.discEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.discEnabled ? "" : " hidden"}`}>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.discAutoSync} />
        <span>Auto-manage Discord channels under category (requires Manage Channels)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.discAllowApprovals} />
        <span>Allow interactive Approve / Deny buttons in Discord</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.discAutoApprove} />
        <span>Auto-approve Discord turns (bypass HITL for Discord messages)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.discMirrorWeb} />
        <span>Mirror Fleet Console &amp; timer turns to Discord (keeps history synced)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.discSilentMirrors} />
        <span>Suppress notifications on Web mirrors (flags: 4096; ping #pings only when async/done)</span>
      </label>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Bot Token 1Password Ref">
          {#snippet children(id)}
            <input {id} type="text" placeholder="op://Fleet-Agent/Discord/bot_token" bind:value={form.discTokenRef} />
          {/snippet}
        </Field>
        <Field label="Authorized Discord User ID">
          {#snippet children(id)}
            <input {id} type="text" placeholder="18-digit Discord User ID" bind:value={form.discUserId} />
          {/snippet}
        </Field>
        <Field label="Discord Server ID (optional if 1 server)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Auto-detected if in 1 server" bind:value={form.discGuildId} />
          {/snippet}
        </Field>
        <Field label="Category Name">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Fleet Assistant" bind:value={form.discCategoryName} />
          {/snippet}
        </Field>
        <Field label="Ping Channel Name">
          {#snippet children(id)}
            <input {id} type="text" placeholder="pings" bind:value={form.discPingName} />
          {/snippet}
        </Field>
        <Field label="Ping Channel ID (auto-synced)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="Auto-synced #pings channel ID" bind:value={form.discPingId} />
          {/snippet}
        </Field>
        <Field label="Async Done Ping Threshold (sec)">
          {#snippet children(id)}
            <input {id} type="number" min="5" max="3600" bind:value={form.discAsyncPingSec} />
          {/snippet}
        </Field>
      </div>
      <details
        class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
        bind:open={discChannelsDetailsOpen}
      >
        <summary>1-to-1 Channel Map (JSON override)</summary>
        <div class="mt-2">
          <Field label="Channel Map">
            {#snippet children(id)}
              <textarea
                bind:this={discChannelsTextareaEl}
                {id}
                rows="4"
                class="font-mono text-xs"
                placeholder={`{"general":"123456789012345678","work":"234567890123456789"}`}
                bind:value={form.discChannelsJson}
                onkeydown={(ev) => {
                  if (onSubmit) {
                    handleTextareaSubmitKeydown(ev, onSubmit);
                  }
                }}
              ></textarea>
            {/snippet}
          </Field>
        </div>
      </details>
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-sm"
          disabled={syncingDiscord}
          onclick={() => void syncDiscordChannels()}
        >
          {syncingDiscord ? "Syncing…" : "Sync Discord Channels"}
        </button>
      </div>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.notifEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Discord Webhooks (Read-Only Fallback)</strong>
          <div class="text-xs text-text-soft">Optional if Two-Way Discord Bot is enabled above</div>
        </div>
      </label>
      <Badge text={form.notifEnabled ? "On" : "Off"} variant={form.notifEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.notifEnabled ? "" : " hidden"}`}>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.notifApprovals} />
        <span>Notify immediately on pending HITL approvals</span>
      </label>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Discord Webhook 1Password Ref">
          {#snippet children(id)}
            <input
              {id}
              type="text"
              placeholder="op://Fleet-Agent/Discord/webhook"
              bind:value={form.notifWebhookRef}
            />
          {/snippet}
        </Field>
        <Field label="Minimum Outbox Priority">
          {#snippet children(id)}
            <select {id} bind:value={form.notifMinPriority}>
              <option value="low">low</option>
              <option value="normal">normal</option>
              <option value="urgent">urgent</option>
            </select>
          {/snippet}
        </Field>
      </div>
      <details
        class="mt-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 [&_summary]:cursor-pointer [&_summary]:font-semibold [&_summary]:text-[13px] [&_summary]:text-text"
        bind:open={notifChannelRefsDetailsOpen}
      >
        <summary>Per-Category / Channel Webhook Refs (optional JSON)</summary>
        <div class="mt-2">
          <Field label="Channel Webhook Refs">
            {#snippet children(id)}
              <textarea
                bind:this={notifRefsTextareaEl}
                {id}
                rows="3"
                class="font-mono text-xs"
                placeholder={`{"approvals":"op://Fleet-Agent/Discord-Approvals/webhook"}`}
                bind:value={form.notifChannelRefsJson}
                onkeydown={(ev) => {
                  if (onSubmit) {
                    handleTextareaSubmitKeydown(ev, onSubmit);
                  }
                }}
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
    </div>
  </section>
</div>
