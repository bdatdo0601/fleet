<script lang="ts">
  import { untrack } from "svelte";
  import { api } from "../../lib/api";
  import {
    type AssistantConfig,
    buildAssistantConfigPayload,
    createSettingsFormState,
    type SettingsFormState,
    validateSettingsJsonFields,
  } from "../../lib/chat/settings";
  import { isString, readErrorMessage } from "../../lib/decode";
  import type { InboxTriageSectionId } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AttentionFeed, MuteRule } from "../../lib/types";
  import Field from "../Field.svelte";
  import ActionSplitButton from "../ui/ActionSplitButton.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import SubTabs from "../ui/SubTabs.svelte";
  import IngressRuleEditor from "./IngressRuleEditor.svelte";
  import TriageToolbar from "./TriageToolbar.svelte";

  interface Props {
    initialSection?: InboxTriageSectionId;
    mutes?: MuteRule[];
    onNavigate?: (hash: string) => void;
    onChanged?: () => Promise<void> | void;
    onBackToInbox?: () => void;
  }

  let {
    initialSection = "cadence",
    mutes = undefined,
    onNavigate = undefined,
    onChanged = undefined,
    onBackToInbox = undefined,
  }: Props = $props();

  let activeSection = $state<InboxTriageSectionId>(untrack(() => initialSection));
  let lastInitialSection = untrack(() => initialSection);

  let loading = $state(true);
  let loadError = $state("");
  let cfg = $state<AssistantConfig>({});
  let form = $state<SettingsFormState>(createSettingsFormState({}));
  let streamPrefs = $state("");
  let localMutes = $state<MuteRule[]>([]);
  let auxError = $state("");
  let savingSettings = $state(false);
  let savingPrefs = $state(false);
  let unmutingId = $state("");

  const effectiveMutes = $derived(mutes !== undefined ? mutes : localMutes);

  const settingsTabs = $derived([
    { id: "cadence" as const, label: "Cadence & Rules" },
    {
      id: "prefs" as const,
      label: "Preferences & Mutes",
      count: effectiveMutes.length > 0 ? effectiveMutes.length : null,
    },
  ]);

  $effect(() => {
    if (initialSection !== lastInitialSection) {
      lastInitialSection = initialSection;
      activeSection = initialSection;
    }
  });

  async function loadAll() {
    loading = true;
    loadError = "";
    auxError = "";

    try {
      const cfgPromise = api<{ config?: AssistantConfig }>("GET", "/v1/assistant/config");
      const prefsPromise = api<{ content?: string }>("GET", "/v1/assistant/stream-prefs");

      const mutesPromise =
        mutes === undefined ? api<AttentionFeed>("GET", "/v1/assistant/attention") : Promise.resolve(null);

      const [cfgRes, prefsRes, attentionRes] = await Promise.all([
        cfgPromise,
        prefsPromise,
        mutesPromise,
      ]);

      cfg = cfgRes?.config || {};
      form = createSettingsFormState(cfg);
      streamPrefs = prefsRes?.content || "";

      if (attentionRes) {
        localMutes = Array.isArray(attentionRes.mutes) ? attentionRes.mutes : [];
      }
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  async function refreshAux() {
    auxError = "";

    try {
      const prefsPromise = api<{ content?: string }>("GET", "/v1/assistant/stream-prefs");

      const mutesPromise =
        mutes === undefined ? api<AttentionFeed>("GET", "/v1/assistant/attention") : Promise.resolve(null);

      const [prefsRes, attentionRes] = await Promise.all([prefsPromise, mutesPromise]);

      streamPrefs = prefsRes?.content || "";

      if (attentionRes) {
        localMutes = Array.isArray(attentionRes.mutes) ? attentionRes.mutes : [];
      }

      if (mutes !== undefined) {
        await onChanged?.();
      }
    } catch (err) {
      auxError = readErrorMessage(err);
    }
  }

  async function saveTriageSettings() {
    if (savingSettings) {
      return;
    }

    const res = validateSettingsJsonFields(form);

    if (!res.ok) {
      appStore.toast(res.message, "error");

      return;
    }

    const payload = buildAssistantConfigPayload(cfg, form, res.data);
    savingSettings = true;

    try {
      const updated = await api<{ config?: AssistantConfig }>(
        "POST",
        "/v1/assistant/config",
        payload,
      );

      if (updated?.config) {
        cfg = updated.config;
        form = createSettingsFormState(updated.config);
      }

      appStore.toast("Triage settings saved", "ok");
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      savingSettings = false;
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
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      savingPrefs = false;
    }
  }

  async function removeMuteRule(id: string) {
    if (!id || unmutingId === id) {
      return;
    }

    unmutingId = id;

    try {
      await api("DELETE", `/v1/assistant/mutes/${encodeURIComponent(id)}`);
      appStore.toast("Mute removed", "ok");
      await refreshAux();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to remove mute rule"), "error");
    } finally {
      unmutingId = "";
    }
  }

  async function handleToolbarRefresh() {
    await onChanged?.();
  }

  $effect(() => {
    untrack(() => {
      void loadAll();
    });
  });
</script>

<div class="flex flex-col gap-3 min-w-0">
  <div
    class="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 rounded-[12px] border border-border-subtle bg-surface-alt/70"
  >
    <div class="flex flex-wrap items-center gap-2 min-w-0">
      {#if onBackToInbox}
        <button type="button" class="btn btn-sm" onclick={onBackToInbox}>
          ← Back to Inbox
        </button>
      {/if}
      <div class="flex flex-col gap-0.5 min-w-0">
        <h3 class="m-0 text-[15px] font-semibold text-text">Triage Settings</h3>
        <span class="text-xs text-text-soft">
          Configure sweep cadence, ingress rules, sacred notify jobs, and mute preferences
        </span>
      </div>
    </div>
  </div>

  <TriageToolbar
    onRefresh={handleToolbarRefresh}
    {onNavigate}
    showConfigure={false}
  />

  <SubTabs
    tabs={settingsTabs}
    active={activeSection}
    ariaLabel="Triage settings sections"
    onSelect={(id) => {
      activeSection = id;
    }}
  />

  {#if loading}
    <EmptyState description="Loading Triage settings…" />
  {:else if loadError}
    <AlertBanner variant="danger" role="alert">
      Unable to load Triage settings: {loadError}
    </AlertBanner>
  {:else if activeSection === "cadence"}
    <section
      class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
        <div>
          <h4 class="m-0 text-[14px] font-semibold text-text">Triage Cadence &amp; Budgets</h4>
          <div class="text-xs text-text-soft">
            EDF Triage reviews open Digest items in priority-debounced batches and either resolves them, surfaces a briefing or topic update, or spawns an investigation thread.
          </div>
        </div>
        <ActionSplitButton
          label={savingSettings ? "Saving..." : "Save Triage Settings"}
          variant="primary"
          align="right"
          disabled={loading || savingSettings}
          items={[
            {
              id: "reload-settings",
              label: "Reload from server",
              onSelect: () => loadAll(),
            },
          ]}
          onPrimary={() => saveTriageSettings()}
        />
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
        <Field label="Max Pending Digests (early flush)" hint="Triggers triage early when open unreviewed digests reach this count">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="100" bind:value={form.evTriageMaxPendingDigests} />
          {/snippet}
        </Field>
        <Field label="Fast Debounce (seconds)" hint="PRs, emails, Slack DMs/@mentions">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="600" bind:value={form.evTriageFastDebounceSec} />
          {/snippet}
        </Field>
        <Field label="Fast Max Wait (seconds)">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="1800" bind:value={form.evTriageFastMaxWaitSec} />
          {/snippet}
        </Field>
        <Field label="Bursty Debounce (seconds)" hint="Signal, iMessage, Slack channels">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="600" bind:value={form.evTriageBurstyDebounceSec} />
          {/snippet}
        </Field>
        <Field label="Bursty Max Wait (seconds)">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="3600" bind:value={form.evTriageBurstyMaxWaitSec} />
          {/snippet}
        </Field>
        <Field label="Low-Tier Debounce (seconds)" hint="RSS syncs, routine status, low-priority updates">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="1800" bind:value={form.evTriageLowDebounceSec} />
          {/snippet}
        </Field>
        <Field label="Low-Tier Max Wait (seconds)">
          {#snippet children(id)}
            <input {id} type="number" min="1" max="3600" bind:value={form.evTriageLowMaxWaitSec} />
          {/snippet}
        </Field>
        <Field label="Briefing Merge Window (minutes)" hint="0 disables in-place briefing merge">
          {#snippet children(id)}
            <input {id} type="number" min="0" max="120" bind:value={form.evTriageBriefingMergeMins} />
          {/snippet}
        </Field>
        <Field
          label="Digest Synthesizer Model"
          hint="Blank auto-uses local/default when Local LLM is enabled, else observer; use local/qwen3:8b or off"
        >
          {#snippet children(id)}
            <input {id} type="text" placeholder="auto (local/default if enabled, else observer)" bind:value={form.evTriageDigestModel} />
          {/snippet}
        </Field>
        <Field label="Triage Model Override" hint="Blank defaults to deepseek/deepseek-v4.1-flash-1214">
          {#snippet children(id)}
            <input {id} type="text" placeholder="e.g. deepseek/deepseek-v4.1-flash-1214" bind:value={form.evTriageModel} />
          {/snippet}
        </Field>
        <Field label="Briefing Model" hint="Blank defaults to deepseek/deepseek-v4.1-flash-1214">
          {#snippet children(id)}
            <input {id} type="text" placeholder="deepseek/deepseek-v4.1-flash-1214" bind:value={form.evTriageBriefingModel} />
          {/snippet}
        </Field>
        <Field
          label="Briefing Synthesis Model"
          hint="Optional override for scheduled or high-priority briefings; blank defaults to anthropic/claude-sonnet-5.5, or 'off'"
        >
          {#snippet children(id)}
            <input {id} type="text" placeholder="anthropic/claude-sonnet-5.5" bind:value={form.evTriageBriefingSynthesisModel} />
          {/snippet}
        </Field>
      </div>

      <label class="flex items-center gap-2 text-[13px] cursor-pointer">
        <input type="checkbox" bind:checked={form.evTriageJevScoringEnabled} />
        <span>Enable batched Jev priority scoring &amp; noise fast-drop before synthesis</span>
      </label>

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
            placeholder="Standing instructions for the Triage sweep..."
            bind:value={form.evTriageNotes}
          ></textarea>
        {/snippet}
      </Field>
    </section>

    <IngressRuleEditor bind:rules={form.evIngressRules} />
  {:else}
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
        <ActionSplitButton
          label={savingPrefs ? "Saving..." : "Save Stream Preferences"}
          variant="primary"
          align="right"
          disabled={savingPrefs}
          items={[
            {
              id: "reload-prefs",
              label: "Reload from server",
              onSelect: () => refreshAux(),
            },
          ]}
          onPrimary={() => saveStreamPreferences()}
        />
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
        <h4 class="m-0 text-[14px] font-semibold text-text">
          {effectiveMutes.length > 0 ? `Active Mutes (${effectiveMutes.length})` : "Active Mutes"}
        </h4>
        <button type="button" class="btn btn-sm" onclick={() => void refreshAux()}>
          Refresh
        </button>
      </div>
      {#if effectiveMutes.length === 0}
        <div class="text-xs text-text-soft">No active mute rules.</div>
      {:else}
        <ul class="m-0 p-0 list-none flex flex-col gap-1.5 min-w-0">
          {#each effectiveMutes as rule (rule.id)}
            <li class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-bg px-2.5 py-2 text-xs min-w-0 overflow-hidden">
              <div class="min-w-0 flex-1 flex flex-col gap-0.5">
                <span class="font-mono text-text truncate">
                  {rule.pattern
                    ? `pattern:${rule.pattern}`
                    : rule.subject
                      ? `subject:${rule.subject}`
                      : rule.actor || rule.source || rule.id}
                </span>
                {#if rule.reason || rule.until}
                  <span class="text-text-soft min-w-0 wrap-anywhere break-words">
                    {[rule.reason, rule.until ? `until ${rule.until}` : ""].filter(Boolean).join(" · ")}
                  </span>
                {/if}
              </div>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={unmutingId === rule.id}
                onclick={() => void removeMuteRule(rule.id)}
              >
                Unmute
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </section>
  {/if}
</div>
