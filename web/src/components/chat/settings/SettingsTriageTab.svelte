<script lang="ts">
  import { api } from "../../../lib/api";
  import type { SettingsFormState } from "../../../lib/chat/settings";
  import { isString, readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import type { AttentionFeed, MuteRule } from "../../../lib/types";
  import Field from "../../Field.svelte";
  import InboxMutesSection from "../../inbox/InboxMutesSection.svelte";
  import IngressRuleEditor from "./IngressRuleEditor.svelte";

  interface Props {
    active: boolean;
    form: SettingsFormState;
    onRefresh?: () => Promise<void> | void;
  }

  let { active, form = $bindable(), onRefresh }: Props = $props();

  let loadedOnce = $state(false);
  let loadingAux = $state(false);
  let savingPrefs = $state(false);
  let streamPrefs = $state("");
  let mutes = $state<MuteRule[]>([]);
  let auxError = $state("");

  async function loadAuxData() {
    loadingAux = true;
    auxError = "";

    try {
      const [prefsRes, attentionRes] = await Promise.all([
        api<{ content?: string }>("GET", "/v1/assistant/stream-prefs"),
        api<AttentionFeed>("GET", "/v1/assistant/attention"),
      ]);

      streamPrefs = prefsRes.content || "";
      mutes = Array.isArray(attentionRes.mutes) ? attentionRes.mutes : [];
    } catch (err) {
      auxError = readErrorMessage(err);
    } finally {
      loadingAux = false;
    }
  }

  async function saveStreamPreferences() {
    if (savingPrefs) {
      return;
    }

    savingPrefs = true;

    try {
      const res = await api<{ ok?: boolean; content?: string }>("PUT", "/v1/assistant/stream-prefs", {
        content: streamPrefs,
      });

      if (isString(res.content)) {
        streamPrefs = res.content;
      }

      appStore.toast("Saved STREAM_PREFS.md", "ok");
      await onRefresh?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      savingPrefs = false;
    }
  }

  $effect(() => {
    if (active && !loadedOnce) {
      loadedOnce = true;
      void loadAuxData();
    }
  });
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <div>
      <h4 class="m-0 text-[14px] font-semibold text-text">Triage Cadence &amp; Budgets</h4>
      <div class="text-xs text-text-soft">
        Triage periodically reviews unread Digest items in batches and either posts a zero-turn briefing or spawns an investigation thread. Click Save Settings below to apply changes here.
      </div>
    </div>

    <div class="flex flex-col gap-1.5 min-w-0">
      <label class="flex items-center gap-2 text-[13px] cursor-pointer">
        <input type="checkbox" bind:checked={form.evTriageEnabled} />
        <span>Enable cadenced Triage sweeps</span>
      </label>
      <label class="flex items-center gap-2 text-[13px] cursor-pointer">
        <input type="checkbox" bind:checked={form.evTriageRespectQuietHours} />
        <span>Respect quiet hours for non-urgent Triage escalations</span>
      </label>
    </div>

    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(210px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
      <Field label="Sweep Interval (minutes)">
        {#snippet children(id)}
          <input {id} type="number" min="1" max="1440" bind:value={form.evTriageIntervalMinutes} />
        {/snippet}
      </Field>
      <Field label="Max Escalations / Hour">
        {#snippet children(id)}
          <input {id} type="number" min="1" max="200" bind:value={form.evTriageMaxEscalationsPerHour} />
        {/snippet}
      </Field>
      <Field label="Early-Trigger Salience Threshold">
        {#snippet children(id)}
          <input {id} type="number" min="0.1" max="100" step="0.5" bind:value={form.evTriageMinSalience} />
        {/snippet}
      </Field>
      <Field label="Triage Model Override" hint="Blank uses configured fast model">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. openrouter/anthropic/claude-haiku-4.5" bind:value={form.evTriageModel} />
        {/snippet}
      </Field>
    </div>

    <Field label="Scheduled Briefing Times (comma-separated HH:MM)" hint="Triggers a full Triage briefing mode sweep at these times">
      {#snippet children(id)}
        <input {id} type="text" placeholder="08:30, 17:30" bind:value={form.evDigestTimes} />
      {/snippet}
    </Field>

    <Field label="Triage Guidance Notes">
      {#snippet children(id)}
        <textarea
          {id}
          rows="3"
          placeholder="Standing instructions for the Chief of Staff Triage sweep..."
          bind:value={form.evTriageNotes}
        ></textarea>
      {/snippet}
    </Field>
  </section>

  <IngressRuleEditor bind:rules={form.evIngressRules} />

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-2.5 min-w-0"
  >
    <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
      <div>
        <h4 class="m-0 text-[14px] font-semibold text-text">Stream Preferences (STREAM_PREFS.md)</h4>
        <div class="text-xs text-text-soft">
          Learned preferences and standing overrides injected into Triage decisions.
        </div>
      </div>
      <div class="flex items-center gap-1.5">
        <button type="button" class="btn btn-sm" disabled={loadingAux} onclick={() => void loadAuxData()}>
          {loadingAux ? "Loading..." : "Reload"}
        </button>
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={savingPrefs || loadingAux}
          onclick={() => void saveStreamPreferences()}
        >
          {savingPrefs ? "Saving..." : "Save Stream Preferences"}
        </button>
      </div>
    </div>

    {#if auxError}
      <div class="text-xs text-danger">{auxError}</div>
    {/if}

    <Field label="STREAM_PREFS.md Content">
      {#snippet children(id)}
        <textarea
          {id}
          rows="6"
          class="font-mono text-xs"
          placeholder="# Stream Preferences..."
          bind:value={streamPrefs}
        ></textarea>
      {/snippet}
    </Field>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-2 min-w-0"
  >
    <div class="flex items-center justify-between gap-2">
      <h4 class="m-0 text-[14px] font-semibold text-text">Active Mutes</h4>
      <button type="button" class="btn btn-sm" disabled={loadingAux} onclick={() => void loadAuxData()}>
        Refresh
      </button>
    </div>
    {#if mutes.length === 0 && !loadingAux}
      <div class="text-xs text-text-soft">No active mute rules.</div>
    {:else}
      <InboxMutesSection {mutes} onRefresh={loadAuxData} />
    {/if}
  </section>
</div>
