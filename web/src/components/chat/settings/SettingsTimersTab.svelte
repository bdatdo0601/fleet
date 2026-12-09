<script lang="ts">
  import { api } from "../../../lib/api";
  import {
    buildCronFromPreset,
    DAY_NAMES_SHORT,
    describeCronExpr,
    formatNextRun,
  } from "../../../lib/chat/schedules";
  import type { DoctorCheckResult, TimerRecord } from "../../../lib/chat/settings";
  import { readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../../lib/textareaSubmit";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";
  import {
    addMorningBriefingTimerAction,
    buildEditTimerState,
    buildInlineTimerPayload,
    buildNewTimerState,
    deleteTimerAction,
    type InlineTimerFormState,
    runDoctorAction,
    testOpenRouterAction,
  } from "./settingsActions";

  interface Props {
    active: boolean;
    timers: TimerRecord[];
    onReloadTimers: () => Promise<void>;
    onOpenTimerModal?: (opts: {
      timer?: TimerRecord | null;
      defaultChannel: string;
      onSaved: () => Promise<void>;
    }) => void;
  }

  let { active, timers, onReloadTimers, onOpenTimerModal }: Props = $props();

  let doctorChecks = $state<DoctorCheckResult[]>([]);
  let timerEditorOpen = $state(false);
  let timerSaving = $state(false);
  let timerForm = $state<InlineTimerFormState>(buildNewTimerState());

  const currentTimerCronExpr = $derived(
    buildCronFromPreset({
      frequency: timerForm.timerFreq,
      timeHHMM: timerForm.timerTime,
      weekdays: timerForm.timerWeekdays,
      customCron: timerForm.timerCustomCron,
    }),
  );

  function openTimerEditor(timer: TimerRecord | null) {
    if (onOpenTimerModal) {
      onOpenTimerModal({
        timer,
        defaultChannel: timer?.channel_id || "briefing",
        onSaved: onReloadTimers,
      });

      return;
    }

    timerForm = timer?.id ? buildEditTimerState(timer) : buildNewTimerState();
    timerEditorOpen = true;
  }

  function toggleTimerWeekday(dayIdx: number) {
    if (timerForm.timerWeekdays.includes(dayIdx)) {
      if (timerForm.timerWeekdays.length > 1) {
        timerForm.timerWeekdays = timerForm.timerWeekdays.filter((d) => d !== dayIdx);
      }
    } else {
      timerForm.timerWeekdays = [...timerForm.timerWeekdays, dayIdx].sort((a, b) => a - b);
    }
  }

  async function saveInlineTimer() {
    if (timerSaving) {
      return;
    }

    const result = buildInlineTimerPayload(timerForm, currentTimerCronExpr);

    if (result.error || !result.payload) {
      appStore.toast(result.error || "Invalid timer settings", "error");

      return;
    }

    const editId = timerForm.editingTimer?.id;
    timerSaving = true;

    try {
      if (editId) {
        await api("PATCH", `/v1/assistant/timers/${encodeURIComponent(editId)}`, result.payload);
        appStore.toast(`Updated timer "${result.name}"`, "ok");
      } else {
        await api("POST", "/v1/assistant/timers", result.payload);
        appStore.toast(`Scheduled timer "${result.name}"`, "ok");
      }

      timerEditorOpen = false;
      timerForm.editingTimer = null;
      await onReloadTimers();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to save timer"), "error");
    } finally {
      timerSaving = false;
    }
  }

  async function addMorningBriefingTimer() {
    if (await addMorningBriefingTimerAction()) {
      await onReloadTimers();
    }
  }

  async function deleteTimer(t: TimerRecord) {
    if (await deleteTimerAction(t)) {
      await onReloadTimers();
    }
  }

  async function runDoctor() {
    const checks = await runDoctorAction();

    if (checks !== null) {
      doctorChecks = checks;
    }
  }
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <div class="flex flex-wrap items-center justify-between gap-2 m-0">
      <h4 class="m-0 text-[14px] font-semibold text-text">Scheduled Timers ({timers.length})</h4>
      <div class="flex flex-wrap items-center gap-1.5">
        <button
          type="button"
          class="btn btn-sm btn-primary"
          onclick={() => openTimerEditor(null)}
        >
          + New Timer
        </button>
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => void addMorningBriefingTimer()}
        >
          + Weekday Morning Briefing (8am)
        </button>
      </div>
    </div>

    {#if timerEditorOpen}
      <div
        class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-1.5 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
      >
        <div
          class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
        >
          <strong>
            {timerForm.editingTimer?.id ? `Edit Timer · ${timerForm.editingTimer.name}` : "New Scheduled Timer"}
          </strong>
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => {
              timerEditorOpen = false;
              timerForm.editingTimer = null;
            }}
          >
            Close
          </button>
        </div>
        <div
          class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
        >
          <Field label="Job Name">
            {#snippet children(id)}
              <input {id} type="text" placeholder="e.g. weekly-brag" bind:value={timerForm.timerName} />
            {/snippet}
          </Field>
          <Field label="Target Channel">
            {#snippet children(id)}
              <input
                {id}
                type="text"
                placeholder="general"
                disabled={Boolean(timerForm.editingTimer?.id && timerForm.editingTimer.topic_id)}
                bind:value={timerForm.timerChannel}
              />
            {/snippet}
          </Field>
        </div>
        <Field label="Schedule Type">
          {#snippet children(id)}
            <select {id} bind:value={timerForm.timerKind}>
              <option value="cron">Recurring (Cron)</option>
              <option value="interval">Interval</option>
              <option value="once">One-shot</option>
            </select>
          {/snippet}
        </Field>
        {#if timerForm.timerKind === "cron"}
          <div class="flex flex-col gap-1.5 min-w-0">
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="Frequency">
                {#snippet children(id)}
                  <select {id} bind:value={timerForm.timerFreq}>
                    <option value="daily">Daily</option>
                    <option value="weekdays">Weekdays (Mon–Fri)</option>
                    <option value="weekly">Weekly (pick days)</option>
                    <option value="custom">Custom cron expression</option>
                  </select>
                {/snippet}
              </Field>
              {#if timerForm.timerFreq !== "custom"}
                <Field label="Time (server local)">
                  {#snippet children(id)}
                    <input {id} type="time" bind:value={timerForm.timerTime} />
                  {/snippet}
                </Field>
              {/if}
            </div>
            {#if timerForm.timerFreq === "weekly"}
              <Field label="Days of week">
                {#snippet children(_id)}
                  <div class="flex flex-wrap gap-[5px]">
                    {#each DAY_NAMES_SHORT as lbl, idx}
                      {@const isDayActive = timerForm.timerWeekdays.includes(idx)}
                      <button
                        type="button"
                        class={`rounded-full px-[9px] py-1 font-[inherit] text-xs cursor-pointer border ${isDayActive ? "border-accent bg-accent-soft text-accent font-semibold" : "border-border-strong bg-bg text-text-muted font-medium"}`}
                        aria-pressed={isDayActive ? "true" : "false"}
                        onclick={() => toggleTimerWeekday(idx)}
                      >
                        {lbl}
                      </button>
                    {/each}
                  </div>
                {/snippet}
              </Field>
            {/if}
            {#if timerForm.timerFreq === "custom"}
              <Field label="5-field Cron Expression">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    class="font-mono text-xs"
                    placeholder="min hour dom mon dow (e.g. 0 16 * * 5)"
                    bind:value={timerForm.timerCustomCron}
                  />
                {/snippet}
              </Field>
            {/if}
            <div class="text-xs text-text-soft">
              {currentTimerCronExpr
                ? `Schedule: ${describeCronExpr(currentTimerCronExpr)} (${currentTimerCronExpr})`
                : "Enter a 5-field cron expression."}
            </div>
          </div>
        {:else if timerForm.timerKind === "interval"}
          <div
            class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
          >
            <Field label="Repeat Every">
              {#snippet children(id)}
                <input {id} type="number" min="1" bind:value={timerForm.timerIntervalVal} />
              {/snippet}
            </Field>
            <Field label="Unit">
              {#snippet children(id)}
                <select {id} bind:value={timerForm.timerIntervalUnit}>
                  <option value="minutes">Minutes</option>
                  <option value="hours">Hours</option>
                </select>
              {/snippet}
            </Field>
          </div>
        {:else}
          <Field label="Run At (local time)">
            {#snippet children(id)}
              <input {id} type="datetime-local" bind:value={timerForm.timerFireAt} />
            {/snippet}
          </Field>
        {/if}
        <Field label="Task Prompt">
          {#snippet children(id)}
            <textarea
              {id}
              rows="3"
              placeholder="Instructions for the assistant when this job fires..."
              bind:value={timerForm.timerPrompt}
              onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void saveInlineTimer())}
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
                {#snippet children(id)}
                  <input {id} type="text" placeholder="Optional model slug" bind:value={timerForm.timerModel} />
                {/snippet}
              </Field>
              <Field label="Max Runs">
                {#snippet children(id)}
                  <input {id} type="number" min="0" placeholder="0 or blank = unlimited" bind:value={timerForm.timerMaxRuns} />
                {/snippet}
              </Field>
            </div>
            <Field label="Expires At (optional)">
              {#snippet children(id)}
                <input {id} type="datetime-local" bind:value={timerForm.timerExpiresAt} />
              {/snippet}
            </Field>
          </div>
        </details>
        <div
          class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere max-[480px]:[&>.btn]:flex-auto"
        >
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => {
              timerEditorOpen = false;
              timerForm.editingTimer = null;
            }}
          >
            Cancel
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            disabled={timerSaving}
            onclick={() => void saveInlineTimer()}
          >
            {timerForm.editingTimer?.id ? "Save Changes" : "Create Timer"}
          </button>
        </div>
      </div>
    {/if}

    <div class="flex flex-col gap-1.5 min-w-0">
      {#if timers.length === 0}
        <div class="text-xs text-text-soft">No timers scheduled yet.</div>
      {:else}
        {#each timers as t (t.id)}
          {@const nextInfo = t.enabled !== false && t.next_run_at ? formatNextRun(t.next_run_at) : null}
          <div
            class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
          >
            <div class="flex flex-wrap items-center gap-1.5">
              <strong class="text-xs">{t.name}</strong>
              <Badge text={`#${t.channel_id || "general"}`} variant="neutral" />
              {#if t.topic_id}
                <Badge text="topic" variant="neutral" />
              {/if}
              {#if Number(t.max_runs) > 0}
                <Badge text={`${t.run_count || 0}/${t.max_runs}`} variant="neutral" />
              {/if}
              {#if t.enabled === false}
                <Badge text="done" variant="neutral" />
              {/if}
              {#if t.schedule_kind === "cron" && t.cron_expr}
                <span class="text-xs text-text-soft">{describeCronExpr(t.cron_expr)}</span>
              {/if}
              <span class="text-xs text-text-soft">
                {nextInfo ? `next ${nextInfo.primary}` : `next ${t.next_run_at || "-"}`}
              </span>
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => openTimerEditor(t)}>
                Edit
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                onclick={() => void deleteTimer(t)}
              >
                Delete
              </button>
            </div>
          </div>
        {/each}
      {/if}
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Diagnostics &amp; Doctor</h4>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm btn-primary" onclick={() => void runDoctor()}>
        Run Doctor
      </button>
      <button type="button" class="btn btn-sm" onclick={() => void testOpenRouterAction()}>
        Test OpenRouter
      </button>
    </div>
    {#if doctorChecks.length > 0}
      <div class="flex flex-col gap-1.5 min-w-0 mt-2">
        {#each doctorChecks as c}
          {@const variant =
            c.status === "ok"
              ? "ok"
              : c.status === "fail"
                ? "danger"
                : c.status === "warn"
                  ? "warn"
                  : "neutral"}
          <div
            class="mt-2.5 px-[17px] py-[15px] max-sm:p-3 rounded-[14px] max-sm:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
          >
            <div
              class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0 [&>*]:min-w-0 [&>*]:wrap-anywhere [&>*]:break-words [&>.badge]:flex-none [&>.btn]:flex-none"
            >
              <strong>{c.name}</strong>
              <Badge text={c.status} {variant} />
            </div>
            <div class="text-xs">{c.detail || ""}</div>
            {#if c.hint}
              <div class="text-xs text-text-soft font-mono mt-1">{c.hint}</div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>
