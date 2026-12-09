<script lang="ts">
  import {
    type CronPresetFrequency,
    DAY_NAMES_SHORT,
  } from "../../../lib/chat/schedules";
  import Field from "../../Field.svelte";

  interface Props {
    scheduleKind: "cron" | "interval" | "once";
    frequency: CronPresetFrequency;
    timeHHMM: string;
    selectedDays: number[];
    customCron: string;
    cronPreviewText: string;
    intervalVal: string;
    intervalUnit: "minutes" | "hours";
    fireAt: string;
  }

  let {
    scheduleKind = $bindable(),
    frequency = $bindable(),
    timeHHMM = $bindable(),
    selectedDays = $bindable(),
    customCron = $bindable(),
    cronPreviewText,
    intervalVal = $bindable(),
    intervalUnit = $bindable(),
    fireAt = $bindable(),
  }: Props = $props();

  function toggleWeekday(idx: number) {
    if (selectedDays.includes(idx)) {
      if (selectedDays.length > 1) {
        selectedDays = selectedDays.filter((d) => d !== idx);
      }
    } else {
      selectedDays = [...selectedDays, idx].sort((a, b) => a - b);
    }
  }
</script>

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
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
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
          <input
            id={controlId}
            type="text"
            class="font-mono text-xs"
            bind:value={customCron}
            placeholder="min hour dom mon dow (e.g. 0 16 * * 5)"
          />
        {/snippet}
      </Field>
    {/if}

    <div class="text-xs text-text-soft">{cronPreviewText}</div>
  </div>
{:else if scheduleKind === "interval"}
  <div
    class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
  >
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
