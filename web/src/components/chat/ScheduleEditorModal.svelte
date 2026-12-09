<script module lang="ts">
  import type { RawTimerRecord } from "../../lib/chat/schedules";
  import type { TopicRecord } from "../../lib/chat/topics";
  import { appStore } from "../../lib/stores/app.svelte";
  import ScheduleEditorModalSelf from "./ScheduleEditorModal.svelte";

  export interface OpenTimerModalOptions {
    timer?: RawTimerRecord | null;
    defaultChannel?: string;
    defaultTopicId?: string;
    topics?: readonly TopicRecord[];
    onSaved?: (() => Promise<void> | void) | null;
  }

  /**
   * Open the scheduled timer create/edit modal via appStore.
   */
  export function openTimerModal({
    timer = null,
    defaultChannel = 'general',
    defaultTopicId = '',
    topics = [],
    onSaved = null,
  }: OpenTimerModalOptions = {}) {
    const isEdit = Boolean(timer?.id);
    const title = isEdit ? `Edit Timer · ${timer?.name || timer?.id}` : "New Scheduled Timer";
    appStore.openModal(title, ScheduleEditorModalSelf, {
      timer,
      defaultChannel,
      defaultTopicId,
      topics,
      onSaved: onSaved || undefined,
    });
  }
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { api } from "../../lib/api";
  import {
    buildCronFromPreset,
    type CronPresetFrequency,
    describeCronExpr,
  } from "../../lib/chat/schedules";
  import { readErrorMessage } from "../../lib/decode";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import Field from "../Field.svelte";
  import ScheduleRecurrenceFields from "./schedules/ScheduleRecurrenceFields.svelte";
  import {
    buildInitialScheduleState,
    buildTimerSavePayload,
    type IntervalUnit,
    type ScheduleKind,
  } from "./schedules/scheduleEditorHelpers";

  interface Props {
    timer?: RawTimerRecord | null;
    defaultChannel?: string;
    defaultTopicId?: string;
    topics?: readonly TopicRecord[];
    onSaved?: () => Promise<void> | void;
    onClose?: () => void;
  }

  let {
    timer = null,
    defaultChannel = "general",
    defaultTopicId = "",
    topics = [],
    onSaved,
    onClose,
  }: Props = $props();

  const init = untrack(() => buildInitialScheduleState(timer, defaultChannel, defaultTopicId));

  const isEdit = init.isEdit;

  let name = $state(init.name);
  let channelId = $state(init.channelId);
  let topicId = $state(init.topicId);
  let scheduleKind = $state<ScheduleKind>(init.kind);

  let frequency = $state<CronPresetFrequency>(init.frequency);
  let timeHHMM = $state(init.timeHHMM);
  let selectedDays = $state<number[]>(init.weekdays);
  let customCron = $state(init.customCron);

  let intervalVal = $state(init.intervalVal);
  let intervalUnit = $state<IntervalUnit>(init.intervalUnit);

  let fireAt = $state(init.fireAt);
  let prompt = $state(init.prompt);
  let model = $state(init.model);
  let maxRuns = $state(init.maxRuns);
  let expiresAt = $state(init.expiresAt);

  let saving = $state(false);

  const currentCron = $derived(
    buildCronFromPreset({
      frequency,
      timeHHMM,
      weekdays: selectedDays,
      customCron,
    }),
  );

  const cronPreviewText = $derived(
    currentCron
      ? `Schedule: ${describeCronExpr(currentCron)} (${currentCron})`
      : "Enter a 5-field cron expression.",
  );

  const channelTopics = $derived(
    topics.filter((t) => t && (!t.channel_id || t.channel_id === channelId.trim())),
  );

  function closeSelf() {
    if (onClose) {
      onClose();
    } else {
      appStore.closeModal();
    }
  }

  async function handleSave() {
    if (saving) {
      return;
    }

    const cleanName = name.trim();
    const cleanPrompt = prompt.trim();

    if (!(cleanName && cleanPrompt)) {
      appStore.toast("Name and prompt are required", "error");

      return;
    }

    const result = buildTimerSavePayload({
      isEdit,
      cleanName,
      cleanPrompt,
      channelId,
      topicId,
      scheduleKind,
      currentCron,
      intervalVal,
      intervalUnit,
      fireAt,
      model,
      maxRuns,
      expiresAt,
    });

    if (result.error || !result.payload) {
      if (result.error) {
        appStore.toast(result.error, "error");
      }

      return;
    }

    saving = true;

    try {
      if (isEdit && timer?.id) {
        await api("PATCH", `/v1/assistant/timers/${encodeURIComponent(timer.id)}`, result.payload);
        appStore.toast(`Updated timer "${cleanName}"`, "ok");
      } else {
        await api("POST", "/v1/assistant/timers", result.payload);
        appStore.toast(`Scheduled timer "${cleanName}"`, "ok");
      }

      closeSelf();

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to save timer"), "error");
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
    <Field label="Job Name">
      {#snippet children(controlId)}
        <input id={controlId} type="text" bind:value={name} placeholder="e.g. weekly-brag" />
      {/snippet}
    </Field>
    <Field label="Target Channel">
      {#snippet children(controlId)}
        <input
          id={controlId}
          type="text"
          bind:value={channelId}
          placeholder="general"
          disabled={Boolean(isEdit && timer?.topic_id)}
        />
      {/snippet}
    </Field>
  </div>

  {#if channelTopics.length > 0 && !isEdit}
    <Field label="Target Topic (optional)">
      {#snippet children(controlId)}
        <select id={controlId} bind:value={topicId}>
          <option value="">Channel default (auto topic)</option>
          {#each channelTopics as t (t.id)}
            <option value={t.id}>{t.title || t.slug} (${t.slug})</option>
          {/each}
        </select>
      {/snippet}
    </Field>
  {:else if isEdit && timer?.topic_id}
    <div class="text-xs text-text-soft">
      Bound topic: <code class="inline-code">${timer.topic_slug || timer.topic_id}</code>
      {#if timer.topic_title}
        · {timer.topic_title}
      {/if}
    </div>
  {/if}

  <ScheduleRecurrenceFields
    bind:scheduleKind
    bind:frequency
    bind:timeHHMM
    bind:selectedDays
    bind:customCron
    {cronPreviewText}
    bind:intervalVal
    bind:intervalUnit
    bind:fireAt
  />

  <Field label="Task Prompt">
    {#snippet children(controlId)}
      <textarea
        id={controlId}
        rows={4}
        bind:value={prompt}
        placeholder="Instructions for the assistant when this job fires..."
        onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void handleSave())}
      ></textarea>
    {/snippet}
  </Field>

  <details class="border border-border-subtle rounded-[8px] px-2.5 py-2 bg-surface-alt">
    <summary class="text-xs text-text-soft cursor-pointer select-none">
      Advanced options (model, max runs, expiry)
    </summary>
    <div class="flex flex-col gap-1.5 min-w-0 mt-2">
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Model Override">
          {#snippet children(controlId)}
            <input
              id={controlId}
              type="text"
              bind:value={model}
              placeholder="Optional model slug (blank = channel default)"
            />
          {/snippet}
        </Field>
        <Field label="Max Runs">
          {#snippet children(controlId)}
            <input
              id={controlId}
              type="number"
              min="0"
              bind:value={maxRuns}
              placeholder="0 or blank = unlimited"
            />
          {/snippet}
        </Field>
      </div>
      <Field label="Expires At (optional)">
        {#snippet children(controlId)}
          <input id={controlId} type="datetime-local" bind:value={expiresAt} />
        {/snippet}
      </Field>
    </div>
  </details>

  <div class="flex flex-wrap items-center gap-1.5">
    <button type="button" class="btn" disabled={saving} onclick={closeSelf}>Cancel</button>
    <button type="button" class="btn btn-primary" disabled={saving} onclick={() => void handleSave()}>
      {isEdit ? "Save Changes" : "Create Timer"}
    </button>
  </div>
</div>
