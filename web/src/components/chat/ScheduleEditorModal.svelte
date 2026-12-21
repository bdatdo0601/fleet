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

  export function openTimerModal({
    timer = null,
    defaultChannel = "general",
    defaultTopicId = "",
    topics = [],
    onSaved = null,
  }: OpenTimerModalOptions = {}) {
    const title = timer?.id ? `Edit Timer · ${timer.name || timer.id}` : "New Scheduled Timer";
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
    DAY_NAMES_SHORT,
    describeCronExpr,
    parseCronToPreset,
    toDatetimeLocalValue,
  } from "../../lib/chat/schedules";
  import { type JsonObject, readErrorMessage } from "../../lib/decode";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import Field from "../Field.svelte";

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

  function parseTimerTiming(t: RawTimerRecord) {
    const rawKind = (t.schedule_kind || "cron").toLowerCase();

    const kind: "cron" | "interval" | "once" =
      rawKind === "interval" ? "interval" : rawKind === "once" ? "once" : "cron";

    const fallbackFreq: CronPresetFrequency = "weekly";

    const preset =
      kind === "cron"
        ? parseCronToPreset(t.cron_expr)
        : {
            frequency: fallbackFreq,
            timeHHMM: "16:00",
            weekdays: [5],
            customCron: "0 16 * * 5",
          };

    const sec = t.interval_seconds || 1800;
    const useHours = sec >= 3600 && sec % 3600 === 0;
    const intervalUnit: "minutes" | "hours" = useHours ? "hours" : "minutes";

    return {
      kind,
      frequency: preset.frequency,
      timeHHMM: preset.timeHHMM || "09:00",
      weekdays: preset.weekdays.length > 0 ? preset.weekdays : [5],
      customCron: preset.customCron || "0 16 * * 5",
      intervalVal: String(Math.max(1, Math.round(sec / (useHours ? 3600 : 60)))),
      intervalUnit,
    };
  }

  function resolveInitialState() {
    if (!timer?.id) {
      const fallbackFreq: CronPresetFrequency = "weekly";
      const fallbackUnit: "minutes" | "hours" = "minutes";

      return {
        isEdit: false,
        kind: "cron" as const,
        name: "",
        channelId: defaultChannel || "general",
        topicId: defaultTopicId || "",
        frequency: fallbackFreq,
        timeHHMM: "16:00",
        weekdays: [5],
        customCron: "0 16 * * 5",
        intervalVal: "30",
        intervalUnit: fallbackUnit,
        fireAt: "",
        prompt: "",
        model: "",
        maxRuns: "",
        expiresAt: "",
      };
    }

    return {
      isEdit: true,
      ...parseTimerTiming(timer),
      name: timer.name || "",
      channelId: timer.channel_id || "general",
      topicId: timer.topic_id || "",
      fireAt: toDatetimeLocalValue(timer.fire_at),
      prompt: timer.prompt || "",
      model: timer.model || "",
      maxRuns: (timer.max_runs || 0) > 0 ? String(timer.max_runs) : "",
      expiresAt: toDatetimeLocalValue(timer.expires_at),
    };
  }

  const init = untrack(resolveInitialState);

  const isEdit = init.isEdit;

  let name = $state(init.name);
  let channelId = $state(init.channelId);
  let topicId = $state(init.topicId);
  let scheduleKind = $state<"cron" | "interval" | "once">(init.kind);
  let frequency = $state<CronPresetFrequency>(init.frequency);
  let timeHHMM = $state(init.timeHHMM);
  let selectedDays = $state<number[]>(init.weekdays);
  let customCron = $state(init.customCron);
  let intervalVal = $state(init.intervalVal);
  let intervalUnit = $state<"minutes" | "hours">(init.intervalUnit);
  let fireAt = $state(init.fireAt);
  let prompt = $state(init.prompt);
  let model = $state(init.model);
  let maxRuns = $state(init.maxRuns);
  let expiresAt = $state(init.expiresAt);
  let saving = $state(false);

  const currentCron = $derived(
    buildCronFromPreset({ frequency, timeHHMM, weekdays: selectedDays, customCron }),
  );

  const cronPreviewText = $derived(
    currentCron ? `Schedule: ${describeCronExpr(currentCron)} (${currentCron})` : "Enter a 5-field cron expression.",
  );

  const channelTopics = $derived(
    topics.filter((t) => !t.channel_id || t.channel_id === channelId.trim()),
  );

  const closeSelf = () => (onClose ? onClose() : appStore.closeModal());

  function toggleWeekday(idx: number) {
    if (selectedDays.includes(idx)) {
      if (selectedDays.length > 1) {
        selectedDays = selectedDays.filter((d) => d !== idx);
      }
    } else {
      selectedDays = [...selectedDays, idx].sort((a, b) => a - b);
    }
  }

  function applySchedulePayload(payload: JsonObject) {
    if (scheduleKind === "cron") {
      if (currentCron.split(/\s+/).length !== 5) {
        return "Enter a valid 5-field cron expression";
      }

      payload.cron_expr = currentCron;

      return "";
    }

    if (scheduleKind === "interval") {
      const rawN = Number.parseFloat(intervalVal || "0");

      if (!Number.isFinite(rawN) || rawN <= 0) {
        return "Interval must be > 0";
      }

      payload.interval_seconds = Math.max(60, Math.round(rawN * (intervalUnit === "hours" ? 3600 : 60)));

      return "";
    }

    if (!fireAt) {
      return "Run time is required for one-shot timers";
    }

    const fireMs = Date.parse(fireAt);

    if (Number.isNaN(fireMs)) {
      return "Invalid run timestamp";
    }

    payload.fire_at = new Date(fireMs).toISOString();

    return "";
  }

  function buildPayload(cleanName: string, cleanPrompt: string) {
    const payload: JsonObject = {
      name: cleanName,
      prompt: cleanPrompt,
      channel_id: channelId.trim() || "general",
      schedule_kind: scheduleKind,
      model: model.trim(),
      max_runs: Number.parseInt(maxRuns || "0", 10) || 0,
    };

    if (!isEdit && topicId.trim()) {
      payload.topic_id = topicId.trim();
    }

    if (expiresAt) {
      const expMs = Date.parse(expiresAt);

      if (!Number.isNaN(expMs)) {
        payload.expires_at = new Date(expMs).toISOString();
      }
    } else if (isEdit) {
      payload.expires_at = "";
    }

    const err = applySchedulePayload(payload);

    return err ? { error: err, payload: null } : { error: "", payload };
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

    const { error, payload } = buildPayload(cleanName, cleanPrompt);

    if (error || !payload) {
      appStore.toast(error || "Invalid schedule", "error");

      return;
    }

    saving = true;

    try {
      if (isEdit && timer?.id) {
        await api("PATCH", `/v1/assistant/timers/${encodeURIComponent(timer.id)}`, payload);
        appStore.toast(`Updated timer "${cleanName}"`, "ok");
      } else {
        await api("POST", "/v1/assistant/timers", payload);
        appStore.toast(`Scheduled timer "${cleanName}"`, "ok");
      }

      closeSelf();
      await onSaved?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to save timer"), "error");
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
    <Field label="Job Name">
      {#snippet children(controlId)}
        <input id={controlId} type="text" bind:value={name} placeholder="e.g. weekly-brag" />
      {/snippet}
    </Field>
    <Field label="Target Channel">
      {#snippet children(controlId)}
        <input id={controlId} type="text" bind:value={channelId} placeholder="general" disabled={Boolean(isEdit && timer?.topic_id)} />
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
      {#if timer.topic_title} · {timer.topic_title}{/if}
    </div>
  {/if}

  <Field label="Schedule Type">
    {#snippet children(controlId)}
      <select id={controlId} bind:value={scheduleKind}>
        <option value="cron">Recurring (Cron)</option>
        <option value="interval">Interval</option>
        <option value="once">One-shot</option>
      </select>
    {/snippet}
  </Field>

  {#if scheduleKind === "cron"}
    <div class="flex flex-col gap-1.5 min-w-0">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
        <Field label="Frequency">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={frequency}>
              <option value="daily">Daily</option>
              <option value="weekdays">Weekdays (Mon–Fri)</option>
              <option value="weekly">Weekly (pick days)</option>
              <option value="custom">Custom cron expression</option>
            </select>
          {/snippet}
        </Field>
        {#if frequency !== "custom"}
          <Field label="Time (server local)">
            {#snippet children(controlId)}
              <input id={controlId} type="time" bind:value={timeHHMM} />
            {/snippet}
          </Field>
        {/if}
      </div>

      {#if frequency === "weekly"}
        <Field label="Days of week">
          {#snippet children()}
            <div class="flex flex-wrap gap-[5px]">
              {#each DAY_NAMES_SHORT as lbl, idx (idx)}
                {@const active = selectedDays.includes(idx)}
                <button
                  type="button"
                  class={`rounded-full px-[9px] py-1 font-[inherit] text-xs cursor-pointer border ${active ? "border-accent bg-accent-soft text-accent font-semibold" : "border-border-strong bg-bg text-text-muted font-medium"}`}
                  aria-pressed={active ? "true" : "false"}
                  onclick={() => toggleWeekday(idx)}
                >
                  {lbl}
                </button>
              {/each}
            </div>
          {/snippet}
        </Field>
      {/if}

      {#if frequency === "custom"}
        <Field label="5-field Cron Expression">
          {#snippet children(controlId)}
            <input id={controlId} type="text" class="font-mono text-xs" bind:value={customCron} placeholder="min hour dom mon dow (e.g. 0 16 * * 5)" />
          {/snippet}
        </Field>
      {/if}

      <div class="text-xs text-text-soft">{cronPreviewText}</div>
    </div>
  {:else if scheduleKind === "interval"}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
      <Field label="Repeat Every">
        {#snippet children(controlId)}
          <input id={controlId} type="number" min="1" bind:value={intervalVal} />
        {/snippet}
      </Field>
      <Field label="Unit">
        {#snippet children(controlId)}
          <select id={controlId} bind:value={intervalUnit}>
            <option value="minutes">Minutes</option>
            <option value="hours">Hours</option>
          </select>
        {/snippet}
      </Field>
    </div>
  {:else}
    <div class="flex flex-col gap-1.5 min-w-0">
      <Field label="Run At (local time)">
        {#snippet children(controlId)}
          <input id={controlId} type="datetime-local" bind:value={fireAt} />
        {/snippet}
      </Field>
    </div>
  {/if}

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
    <summary class="text-xs text-text-soft cursor-pointer select-none">Advanced options (model, max runs, expiry)</summary>
    <div class="flex flex-col gap-1.5 min-w-0 mt-2">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0">
        <Field label="Model Override">
          {#snippet children(controlId)}
            <input id={controlId} type="text" bind:value={model} placeholder="Optional model slug (blank = channel default)" />
          {/snippet}
        </Field>
        <Field label="Max Runs">
          {#snippet children(controlId)}
            <input id={controlId} type="number" min="0" bind:value={maxRuns} placeholder="0 or blank = unlimited" />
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
